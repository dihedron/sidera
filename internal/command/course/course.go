// Package course is the course object of the command line (spec §13):
// sidera course apply | resume | simulate | preflight | test. A course is an entry module and the function it
// names (main unless given after a colon).
package course

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"os/signal"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"sync"
	"syscall"
	"time"

	"go.starlark.net/starlark"

	"github.com/dihedron/sidera/internal/command/state"
	"github.com/dihedron/sidera/internal/config"
	"github.com/dihedron/sidera/internal/durability/dbos"
	"github.com/dihedron/sidera/internal/event"
	"github.com/dihedron/sidera/internal/exitcode"
	"github.com/dihedron/sidera/internal/fleet"
	"github.com/dihedron/sidera/internal/lang"
	"github.com/dihedron/sidera/internal/logbook"
	"github.com/dihedron/sidera/internal/module"
	"github.com/dihedron/sidera/internal/output"
	"github.com/dihedron/sidera/internal/plugin"
	"github.com/dihedron/sidera/internal/redact"
	"github.com/dihedron/sidera/internal/remote"
	"github.com/dihedron/sidera/internal/sched"
	"github.com/dihedron/sidera/internal/secret"
	"github.com/dihedron/sidera/internal/std"
	"github.com/dihedron/sidera/pkg/metadata"
)

// Stdout is where the commands print; tests replace it.
var Stdout io.Writer = os.Stdout

// Course groups the verbs on courses.
type Course struct {
	Apply     Apply     `command:"apply" description:"Apply a course"`
	Resume    Resume    `command:"resume" description:"Go on with a run that stopped before its end"`
	Simulate  Simulate  `command:"simulate" description:"Show what applying a course would change, changing nothing"`
	Preflight Preflight `command:"preflight" description:"Load a course and check it without running it"`
	Test      Test      `command:"test" description:"Run the tests of *_test.star files against mocked operations"`
}

// Target is the course a verb acts on.
type Target struct {
	Args struct {
		Course string `positional-arg-name:"FILE[:ENTRY]" description:"Entry module, and the function to run (default main)" required:"yes"`
	} `positional-args:"yes" required:"yes"`
}

// split separates FILE[:ENTRY]: the entry follows the last colon when it is
// an identifier.
func (t Target) split() (string, string) {
	s := t.Args.Course
	if i := strings.LastIndexByte(s, ':'); i > 0 && identifier(s[i+1:]) {
		return s[:i], s[i+1:]
	}
	return s, lang.DefaultEntry
}

func identifier(s string) bool {
	if s == "" {
		return false
	}
	for i, c := range s {
		if c != '_' && (c < 'a' || c > 'z') && (c < 'A' || c > 'Z') && (i == 0 || c < '0' || c > '9') {
			return false
		}
	}
	return true
}

// Sources are the options that build the fleet.
type Sources struct {
	Fleet    []string `short:"f" long:"fleet" description:"Fleet file, or plugin:NAME for a fleet plugin; repeatable, merged in order (default: those of sidera.yaml, or fleet.star in the project root)" value-name:"SOURCE"`
	Limit    string   `long:"limit" description:"Selection that narrows every selection the course makes" value-name:"EXPR"`
	MaxSteps uint64   `long:"max-steps" value-name:"N" description:"Step budget of each Starlark thread" default:"10000000"`
}

// build loads the fleet of a project.
func (s Sources) build(ctx context.Context, cfg *config.Config, plugins *plugin.Set) (*fleet.Fleet, []string, error) {
	files := cfg.Sources(s.Fleet)
	inv, err := lang.LoadFleetSources(files, s.MaxSteps, func(b *fleet.Builder, name string) error {
		return plugins.List(ctx, b, name)
	})
	if err != nil {
		return nil, nil, err
	}
	if s.Limit != "" {
		if inv, err = inv.Limit(s.Limit); err != nil {
			return nil, nil, err
		}
	}
	return inv, files, nil
}

// Modules is how a course gets its modules from Git.
type Modules struct {
	Offline bool `long:"offline" description:"Fetch no module from Git: use the vendored copies and the cache only"`
}

// git is the loader's callback for @git// loads, from sidera.lock.
func (m Modules) git(ctx context.Context, root string, cfg *config.Config) (func(repo, ref string) (string, error), error) {
	s, err := module.Open(root, cfg, m.Offline, nil)
	if err != nil {
		return nil, err
	}
	return s.Git(ctx), nil
}

// Apply applies a course.
type Apply struct {
	Target
	Sources
	Modules
	state.Option
	Params    []string `short:"p" long:"param" description:"Parameter of the course; repeatable" value-name:"NAME=VALUE"`
	Forks     *int     `long:"forks" value-name:"N" description:"Operations running at once, across the run (default: sidera.yaml, or 50)"`
	Timeout   string   `long:"timeout" value-name:"DURATION" description:"Deadline of the run (default: sidera.yaml, or 4h)"`
	OpTimeout string   `long:"op-timeout" value-name:"DURATION" description:"Deadline of an operation that sets none (default: sidera.yaml, or 10m)"`
	AcceptNew bool     `long:"accept-new-hostkeys" description:"Accept and record the SSH key of a host that has none in known_hosts yet"`
	NoLease   bool     `long:"no-lease" description:"Do not take the lease that keeps other runs off the hosts"`
	Dir       string   `long:"dir" value-name:"DIR" description:"Directory of the logbook" default:".sidera/runs"`
	Output    string   `long:"output" short:"o" description:"Rendering: human, plain or json (default: human on a terminal, plain elsewhere)" choice:"human" choice:"plain" choice:"json"`
	Detailed  bool     `long:"detailed-exitcode" description:"Exit 2 when the run succeeded and changed something (simulate: would change or run something)"`

	mode     string // apply, or check for simulate
	now      time.Time
	secret   []byte       // of the keys of calls
	database *dbos.Config // nil: the run is not recorded
	resumed  *resumed     // the earlier part, of a resumed run
}

// Simulate runs a course in check mode (spec sidera-simulate.md): each
// operation's Check only, never Apply. It takes no lease and records no host
// key.
type Simulate struct {
	Apply
}

// Execute simulates the course; the exit status follows spec §11.
func (c *Simulate) Execute(args []string) error {
	c.mode, c.NoLease = "check", true
	return c.Apply.Execute(args)
}

// opsOf resolves the operation namespaces of plugins that start after the
// loader is made, as the loader checks their versions first.
func opsOf(plugins **plugin.Set) lang.Ops {
	return func(ns string) (starlark.StringDict, error) { return (*plugins).Ops(ns) }
}

// checkOf checks the versions that all the files load declare, before the
// plugins get their settings and before any host is reached.
func checkOf(l *lang.Loader, files ...string) func(lang.Versions) error {
	return func(v lang.Versions) error { return l.CheckVersions(files, v) }
}

// Stderr is where the commands warn; tests replace it.
var Stderr io.Writer = os.Stderr

func warn(msg string) { _, _ = fmt.Fprintln(Stderr, "warning: "+msg) }

// usage makes err an exit with status 3.
func usage(err error) error { return exitcode.With(exitcode.Usage, err) }

// Execute applies the course; the exit status follows spec §11.
func (c *Apply) Execute([]string) error {
	params, err := parseParams(c.Params)
	if err != nil {
		return usage(err)
	}
	file, entry := c.split()
	root, err := plugin.Root(filepath.Dir(file))
	if err != nil {
		return usage(err)
	}
	cfg, err := config.Load(root)
	if err != nil {
		return usage(err)
	}
	if err := c.override(cfg); err != nil {
		return usage(err)
	}
	if c.mode == "" {
		c.mode = "apply"
	}
	if c.mode == "apply" {
		switch d, err := c.Resolve(context.Background(), root, cfg, true); {
		case err == nil:
			c.database = &d
		case !errors.Is(err, state.ErrNone):
			return usage(err)
		}
	}
	c.now, c.secret = time.Now(), lang.NewSecret()
	runID, err := event.NewRunID(c.now)
	if err != nil {
		return err
	}
	rec, err := logbook.Create(c.Dir, runID)
	if err != nil {
		return err
	}
	return c.start(cfg, rec, root, runID, file, entry, params)
}

// start runs the course from its beginning, for a new run and for one that
// goes on.
func (c *Apply) start(cfg *config.Config, rec *logbook.Writer, root, runID, file, entry string, params map[string]string) error {
	sink, err := output.New(c.Output, Stdout)
	if err != nil {
		return usage(errors.Join(err, rec.Close()))
	}
	if c.mode == "" {
		c.mode = "apply"
	}
	tier := "none"
	if c.database != nil {
		tier = "postgres"
	}
	start := time.Now()
	red := redact.New()
	changes := &changes{}
	bus := event.NewBus(runID, red, time.Now, rec, sink, changes)
	begin := map[string]any{
		"course":     file + ":" + entry,
		"mode":       c.mode,
		"params":     params,
		"limit":      c.Limit,
		"state":      tier,
		"forks":      cfg.Forks,
		"engine":     version(),
		"timeout":    cfg.Timeout.String(),
		"op_timeout": cfg.OpTimeout.String(),
	}
	if c.resumed != nil {
		begin["resumed"] = true
	}
	_ = bus.Emit("", event.RunStart, begin)
	code, value, runErr := c.run(bus, red, rec, cfg, root, runID, file, entry, params)
	end := map[string]any{"exit_code": code, "duration_ms": time.Since(start).Milliseconds()}
	if value != nil {
		end["main"] = value
	}
	if runErr != nil {
		end["error"] = runErr.Error()
		if in := (*lang.Incompatible)(nil); errors.As(runErr, &in) {
			end["error_kind"] = lang.KindIncompatible
		}
	}
	_ = bus.Emit("", event.RunEnd, end)
	if err := bus.Close(); err != nil {
		return err
	}
	if code == exitcode.OK {
		if c.Detailed && changes.n > 0 {
			return exitcode.With(exitcode.Changed, nil)
		}
		return nil
	}
	// main prints it: a plugin's message may quote a secret
	return exitcode.With(code, errors.New(red.String(runErr.Error())))
}

// override puts the options given in place of the settings of the project.
func (c *Apply) override(cfg *config.Config) error {
	for _, d := range []struct {
		option, value string
		to            *time.Duration
	}{{"--timeout", c.Timeout, &cfg.Timeout}, {"--op-timeout", c.OpTimeout, &cfg.OpTimeout}} {
		if d.value == "" {
			continue
		}
		v, err := lang.ParseDuration(d.value)
		if err != nil {
			return fmt.Errorf("%s: %w", d.option, err)
		}
		*d.to = v
	}
	if c.Forks != nil {
		if *c.Forks < 1 {
			return fmt.Errorf("--forks %d: must be 1 or more", *c.Forks)
		}
		cfg.Forks = *c.Forks
	}
	return nil
}

func (c *Apply) run(bus *event.Bus, red *redact.Redactor, rec *logbook.Writer, cfg *config.Config, root, runID, file, entry string, params map[string]string) (code int, result any, runErr error) {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	ctx, cancel := context.WithTimeout(ctx, cfg.Timeout)
	defer cancel()
	// every secret the engine reads is masked before anything uses it, and
	// read once per run (.specs/sidera-secret-sources.md §3)
	secrets := &secret.Run{Builtin: secret.Resolver{Root: root}, Protect: red.Add}
	reveal := secrets.Resolve
	hosts, err := remote.New(remote.Options{
		RunID: runID, User: cfg.SSH.User, Identities: cfg.SSH.Identities, KnownHosts: cfg.SSH.KnownHosts,
		ConnectTimeout: cfg.SSH.ConnectTimeout, AcceptNew: c.AcceptNew, NoLease: c.NoLease, NoRecord: c.mode == "check",
		Agent: os.Getenv("SSH_AUTH_SOCK"), Secret: reveal, Events: bus,
	})
	if err != nil {
		return exitcode.Usage, nil, err
	}
	defer hosts.Close()
	git, err := c.git(ctx, root, cfg)
	if err != nil {
		return exitcode.Usage, nil, err
	}
	var plugins *plugin.Set
	l, err := lang.NewLoader(lang.LoaderOptions{Root: root, Ops: opsOf(&plugins), MaxSteps: c.MaxSteps, Git: git, Print: func(label, msg string) {
		_ = bus.Emit("", event.Log, map[string]any{"level": "info", "msg": msg, "module": label})
	}})
	if err != nil {
		return exitcode.Usage, nil, err
	}
	defer func() { _ = l.Close() }()
	plugins, err = plugin.Open(ctx, plugin.Options{
		Root: root, RunDir: filepath.Join(c.Dir, runID), RunID: runID, Events: bus, Transport: hosts, Config: cfg, Secret: secrets.Settings,
		Check: checkOf(l, file), Warn: func(msg string) { _ = bus.Emit("", event.Warn, map[string]any{"msg": msg}) },
	})
	if err != nil {
		return exitcode.Usage, nil, err
	}
	defer plugins.Close()
	secrets.Source = func(ctx context.Context, r secret.Ref) ([]byte, string, error) {
		start := time.Now()
		v, lease, err := plugins.ResolveSecret(ctx, r)
		_ = bus.Emit("", event.Log, map[string]any{"level": "debug", "msg": "secret.resolve", "backend": r.Backend, "ref": r.String(), "ms": time.Since(start).Milliseconds()})
		return v, lease, err
	}
	// before the plugins stop, however the run ends
	defer func() { plugins.ReleaseSecrets(secrets.Leases()) }()
	inv, sources, err := c.build(ctx, cfg, plugins)
	if err != nil {
		return exitcode.Usage, nil, err
	}
	_ = bus.Emit("", event.FleetBuilt, map[string]any{"hosts": inv.All().Len(), "groups": inv.Groups(), "sources": sources, "limit": inv.LimitExpr()})
	// Wait for runtime secret registration before writing any snapshot.
	defer func() {
		if err := snapshot(rec, red, inv, params, plugins.Info()); err != nil {
			if runErr == nil {
				code, result = exitcode.Failed, nil
			}
			runErr = errors.Join(runErr, err)
		}
	}()
	p, err := lang.Load(l, file, entry)
	if err != nil {
		return exitcode.Usage, nil, err
	}
	if _, err := p.Params.Bind(params); err != nil {
		return exitcode.Usage, nil, fmt.Errorf("%w: %w", lang.ErrParams, err)
	}
	so := sched.Options{Forks: cfg.Forks, OpTimeout: cfg.OpTimeout}
	store, err := c.durable(ctx, red, l, inv, cfg, root, runID, file, entry, params)
	if err != nil {
		return exitcode.Usage, nil, err
	}
	if store != nil {
		so.Durability = whole{store, plugins.Finish}
	}
	v, err := p.Run(ctx, lang.RunOptions{
		RunID:    runID,
		Mode:     c.mode,
		Now:      c.now,
		Secret:   c.secret,
		Params:   params,
		Fleet:    inv,
		Events:   bus,
		MaxSteps: c.MaxSteps,
		Resolve:  reveal,
		Reach:    hosts.Wait,
		Features: hosts.Features,
		Protect:  red.Add,
		Sched:    so,
	})
	if store != nil {
		stopped := store.Interrupted()
		if cerr := store.Close(); cerr != nil {
			_ = bus.Emit("", event.Warn, map[string]any{"msg": "closing the database of runs", "error": cerr.Error()})
		}
		if stopped {
			// what the run made for itself is still needed
			plugins.Leave()
			return exitcode.Aborted, nil, c.interrupted(runID, err)
		}
	}
	switch {
	case err == nil:
		return exitcode.OK, lang.Plain(v), nil
	case errors.Is(err, lang.ErrParams):
		return exitcode.Usage, nil, err
	case errors.Is(err, lang.ErrBudget):
		return exitcode.Aborted, nil, err
	case ctx.Err() != nil:
		return exitcode.Aborted, nil, fmt.Errorf("run stopped (%v): %w", context.Cause(ctx), err)
	default:
		return exitcode.Failed, nil, err
	}
}

// snapshot keeps the redacted fleet, parameters and plugins in the run record.
func snapshot(rec *logbook.Writer, red *redact.Redactor, inv *fleet.Fleet, params map[string]string, plugins []plugin.Info) error {
	cleanParams := make(map[string]string, len(params))
	for k, v := range params {
		cleanParams[k] = red.Field(k, v)
	}
	hosts := inv.Describe()
	for i := range hosts {
		for k, v := range hosts[i].Vars {
			v.Value = redactValue(red, k, v.Value)
			hosts[i].Vars[k] = v
		}
	}
	for name, v := range map[string]any{"fleet.json": hosts, "params.json": cleanParams, "plugins.json": plugins} {
		b, err := json.MarshalIndent(v, "", "  ")
		if err != nil {
			return err
		}
		if err := rec.WriteFile(name, append(b, '\n')); err != nil {
			return err
		}
	}
	return nil
}

func redactValue(red *redact.Redactor, key string, v any) any {
	if _, isRef := v.(secret.Ref); isRef {
		return v
	}
	if red.Sensitive(key) {
		return redact.Mask
	}
	switch x := v.(type) {
	case string:
		return red.String(x)
	case []any:
		out := make([]any, len(x))
		for i, e := range x {
			out[i] = redactValue(red, key, e)
		}
		return out
	case map[string]any:
		out := make(map[string]any, len(x))
		for k, e := range x {
			out[k] = redactValue(red, k, e)
		}
		return out
	default:
		return v
	}
}

func version() string {
	if metadata.GitTag != "" {
		return metadata.GitTag
	}
	return "dev"
}

func parseParams(kvs []string) (map[string]string, error) {
	out := map[string]string{}
	for _, kv := range kvs {
		k, v, ok := strings.Cut(kv, "=")
		if !ok || k == "" {
			return nil, fmt.Errorf("-p %q: want name=value", kv)
		}
		if _, dup := out[k]; dup {
			return nil, fmt.Errorf("-p %s given twice", k)
		}
		out[k] = v
	}
	return out, nil
}

// Preflight loads a course and checks it without running it: the load graph, the
// entry function, the parameter declarations, and the static checks of
// .specs/sidera-preflight.md (operation calls against the manifests, futures
// that escape without join, the files named by src).
type Preflight struct {
	Target
	Modules
	MaxSteps uint64 `long:"max-steps" value-name:"N" description:"Step budget of each module's top level" default:"10000000"`
}

// Execute loads the course and prints what it found.
func (c *Preflight) Execute([]string) error {
	file, entry := c.split()
	root, err := plugin.Root(filepath.Dir(file))
	if err != nil {
		return usage(err)
	}
	cfg, err := config.Load(root)
	if err != nil {
		return usage(err)
	}
	ctx := context.Background()
	git, err := c.git(ctx, root, cfg)
	if err != nil {
		return usage(err)
	}
	var plugins *plugin.Set
	l, err := lang.NewLoader(lang.LoaderOptions{Root: root, Ops: opsOf(&plugins), MaxSteps: c.MaxSteps, Git: git})
	if err != nil {
		return usage(err)
	}
	defer func() { _ = l.Close() }()
	plugins, err = plugin.Open(ctx, plugin.Options{Root: root, Manifests: true, Check: checkOf(l, file), Warn: warn})
	if err != nil {
		return usage(err)
	}
	defer plugins.Close()
	p, err := lang.Lint(l, file, entry, plugins.Registry)
	if err != nil {
		return usage(err)
	}
	var b strings.Builder
	for _, msg := range p.Warnings {
		warn(msg)
	}
	fmt.Fprintf(&b, "%s:%s: ok\n", p.Label, p.Entry)
	mods := l.Modules()
	sort.Strings(mods)
	fmt.Fprintf(&b, "modules: %s\n", strings.Join(mods, ", "))
	if p.Params != nil {
		for _, d := range p.Params.Describe() {
			def := "required"
			if d[2] != "" {
				def = "default " + d[2]
			}
			fmt.Fprintf(&b, "param %s: %s, %s", d[0], d[1], def)
			if d[3] != "" {
				fmt.Fprintf(&b, " (%s)", d[3])
			}
			b.WriteByte('\n')
		}
	}
	_, err = io.WriteString(Stdout, b.String())
	return err
}

// changes counts the calls that changed something, or in check mode would
// change or run (skipped: their inputs or host are unknown until apply), for
// --detailed-exitcode.
type changes struct{ n int }

func (c *changes) Write(e event.Event) error {
	if e.Type == event.OpEnd && (e.Attrs["changed"] == true || e.Attrs["skipped"] == true) {
		c.n++
	}
	return nil
}

func (c *changes) Close() error { return nil }

// Test runs the tests of test files against mocked operations
// (.specs/sidera-course-test.md): no host, no plugin call, no secret.
type Test struct {
	Args struct {
		Paths []string `positional-arg-name:"PATH" description:"Test files or directories (default: the project)"`
	} `positional-args:"yes"`
	Sources
	Modules
	Run     string   `long:"run" description:"Run the tests whose FILE:TEST matches" value-name:"REGEX"`
	Params  []string `short:"p" long:"param" description:"Parameter of the tests; repeatable" value-name:"NAME=VALUE"`
	Verbose bool     `short:"v" long:"verbose" description:"Show each operation call and print output, of every test"`
	Timeout string   `long:"timeout" value-name:"DURATION" description:"Deadline of each test" default:"1m"`
}

// Execute runs the tests; it exits 1 when one fails.
func (c *Test) Execute([]string) error {
	params, err := parseParams(c.Params)
	if err != nil {
		return usage(err)
	}
	timeout, err := lang.ParseDuration(c.Timeout)
	if err != nil {
		return usage(fmt.Errorf("--timeout: %w", err))
	}
	var match *regexp.Regexp
	if c.Run != "" {
		if match, err = regexp.Compile(c.Run); err != nil {
			return usage(fmt.Errorf("--run: %w", err))
		}
	}
	paths := c.Args.Paths
	if len(paths) == 0 {
		paths = []string{"."}
	}
	first := paths[0]
	if fi, err := os.Stat(first); err == nil && !fi.IsDir() {
		first = filepath.Dir(first)
	}
	root, err := plugin.Root(first)
	if err != nil {
		return usage(err)
	}
	files, err := testFiles(paths)
	if err != nil {
		return usage(err)
	}
	ctx := context.Background()
	cfg, err := config.Load(root)
	if err != nil {
		return usage(err)
	}
	git, err := c.git(ctx, root, cfg)
	if err != nil {
		return usage(err)
	}
	var plugins *plugin.Set
	l, err := lang.NewLoader(lang.LoaderOptions{Root: root, Ops: opsOf(&plugins), MaxSteps: c.MaxSteps, Git: git})
	if err != nil {
		return usage(err)
	}
	defer func() { _ = l.Close() }()
	// std only is configured: local.read reads the project in a test
	plugins, err = plugin.Open(ctx, plugin.Options{Root: root, Manifests: true, Configure: []string{std.Name}, Config: cfg, Check: checkOf(l, files...), Warn: warn})
	if err != nil {
		return usage(err)
	}
	defer plugins.Close()
	var inv *fleet.Fleet
	if len(c.Fleet) > 0 {
		if inv, _, err = c.build(ctx, cfg, plugins); err != nil {
			return usage(err)
		}
	}
	var b strings.Builder
	n, failed := 0, 0
	for _, file := range files {
		names, err := lang.Tests(l, file)
		if err != nil {
			return usage(err)
		}
		rel, _ := filepath.Rel(root, file)
		rel = filepath.ToSlash(rel)
		for _, name := range names {
			id := rel + ":" + name
			if match != nil && !match.MatchString(id) {
				continue
			}
			n++
			log := &testLog{}
			start := time.Now()
			err := c.one(ctx, l, file, name, timeout, params, inv, plugins.Registry, log)
			took := time.Since(start).Round(time.Millisecond)
			if err == nil {
				fmt.Fprintf(&b, "ok    %s  (%s)\n", id, took)
			} else {
				failed++
				fmt.Fprintf(&b, "FAIL  %s\n", id)
				for _, line := range strings.Split(err.Error(), "\n") {
					fmt.Fprintf(&b, "      %s\n", line)
				}
			}
			if c.Verbose || err != nil {
				for _, line := range log.lines {
					if c.Verbose || strings.HasPrefix(line, "print: ") {
						fmt.Fprintf(&b, "      %s\n", line)
					}
				}
			}
		}
	}
	if n == 0 {
		return usage(errors.New("no test found"))
	}
	fmt.Fprintf(&b, "%d tests, %d failed\n", n, failed)
	if _, err := io.WriteString(Stdout, b.String()); err != nil {
		return err
	}
	if failed > 0 {
		return exitcode.With(exitcode.Failed, fmt.Errorf("%d of %d tests failed", failed, n))
	}
	return nil
}

// one runs a test as the entry of its own run, in test mode.
func (c *Test) one(ctx context.Context, l *lang.Loader, file, name string, timeout time.Duration, params map[string]string, inv *fleet.Fleet, reg *lang.Registry, log *testLog) error {
	p, err := lang.Load(l, file, name)
	if err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	_, err = p.Run(ctx, lang.RunOptions{
		RunID:    "test",
		Mode:     lang.TestMode,
		Now:      lang.TestNow,
		Params:   params,
		Fleet:    inv,
		Events:   log,
		MaxSteps: c.MaxSteps,
		Registry: reg,
		// nothing is resolved, and nothing is reached
		Resolve: func(_ context.Context, r secret.Ref) ([]byte, error) { return []byte("test-secret:" + r.String()), nil },
		Reach:   func(context.Context, *fleet.Host, lang.Condition) error { return nil },
		Sleep:   func(context.Context, time.Duration) error { return nil },
	})
	return err
}

// testFiles are the test files of paths: files as given, directories walked
// for *_test.star outside dot-directories.
func testFiles(paths []string) ([]string, error) {
	var files []string
	for _, p := range paths {
		p, err := filepath.Abs(p)
		if err != nil {
			return nil, err
		}
		fi, err := os.Stat(p)
		if err != nil {
			return nil, err
		}
		if !fi.IsDir() {
			files = append(files, p)
			continue
		}
		err = filepath.WalkDir(p, func(path string, d fs.DirEntry, err error) error {
			if err != nil {
				return err
			}
			// the cache and the vendored modules from Git are not the project's
			if d.IsDir() && path != p && (strings.HasPrefix(d.Name(), ".") || strings.HasSuffix(filepath.ToSlash(path), "/"+module.VendorDir)) {
				return filepath.SkipDir
			}
			if !d.IsDir() && strings.HasSuffix(d.Name(), "_test.star") {
				files = append(files, path)
			}
			return nil
		})
		if err != nil {
			return nil, err
		}
	}
	return files, nil
}

// testLog keeps what a test did, for -v and for a failed test.
type testLog struct {
	mu    sync.Mutex
	lines []string
}

func (t *testLog) Emit(_ string, typ event.Type, attrs map[string]any) error {
	var line string
	switch typ {
	case event.OpEnd:
		state := "ok"
		switch {
		case attrs["ok"] != true:
			state = fmt.Sprintf("failed (%v): %v", attrs["error_kind"], attrs["error"])
		case attrs["changed"] == true:
			state = "changed"
		}
		line = fmt.Sprintf("%v  %v  %s", attrs["host"], attrs["op"], state)
	case event.Log:
		line = fmt.Sprintf("print: %v", attrs["msg"])
	default:
		return nil
	}
	t.mu.Lock()
	t.lines = append(t.lines, line)
	t.mu.Unlock()
	return nil
}
