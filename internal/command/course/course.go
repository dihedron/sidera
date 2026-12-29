// Package course is the course object of the command line (spec §13):
// sidera course apply | resume | simulate | show | preflight | test. A course is an entry module and the function it
// names (main unless given after a colon).
package course

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"maps"
	"os"
	"os/signal"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/dihedron/sidera/internal/config"
	"github.com/dihedron/sidera/internal/event"
	"github.com/dihedron/sidera/internal/exitcode"
	"github.com/dihedron/sidera/internal/fleet"
	"github.com/dihedron/sidera/internal/lang"
	"github.com/dihedron/sidera/internal/logbook"
	"github.com/dihedron/sidera/internal/module"
	"github.com/dihedron/sidera/internal/output"
	"github.com/dihedron/sidera/internal/plugin"
	"github.com/dihedron/sidera/internal/project"
	"github.com/dihedron/sidera/internal/secret"
	"github.com/dihedron/sidera/internal/state"
	"github.com/dihedron/sidera/internal/std"
	"github.com/dihedron/sidera/pkg/engine"
)

// Stdout is where the commands print; tests replace it.
var Stdout io.Writer = os.Stdout

// Course groups the verbs on courses.
type Course struct {
	Apply     Apply     `command:"apply" description:"Apply a course"`
	Resume    Resume    `command:"resume" description:"Go on with a run that stopped before its end"`
	Simulate  Simulate  `command:"simulate" description:"Show what applying a course would change, changing nothing"`
	Show      Show      `command:"show" description:"Print the parameters of a course and what it needs"`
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

// identifier tells whether s can be the name of a function in Starlark. It
// decides whether what follows the last colon of an argument is an entry
// function or a part of the path.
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
	Fleet    []string `short:"f" long:"fleet" description:"Fleet file (Starlark, or data if it ends in .json), or plugin:NAME for a fleet plugin; repeatable, merged in order (default: those of sidera.yaml, or fleet.star in the project root)" value-name:"SOURCE"`
	Limit    string   `long:"limit" description:"Selection that narrows every selection the course makes" value-name:"EXPR"`
	MaxSteps uint64   `long:"max-steps" value-name:"N" description:"Step budget of each Starlark thread" default:"10000000"`
}

// Modules is how a course gets its modules from Git.
type Modules struct {
	Offline bool `long:"offline" description:"Fetch no module from Git: use the vendored copies and the cache only"`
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

	simulate bool
}

// Simulate runs a course in check mode (spec sidera-simulate.md): each
// operation's Check only, never Apply. It takes no lease and records no host
// key.
type Simulate struct {
	Apply
}

// Execute simulates the course; the exit status follows spec §11.
func (c *Simulate) Execute(args []string) error {
	c.simulate = true
	return c.Apply.Execute(args)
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
	r := engine.Run{
		Mode: engine.Apply, Params: params, Fleet: c.Fleet, Limit: c.Limit, AcceptNewHostKeys: c.AcceptNew, NoLease: c.NoLease,
		Dir: c.Dir, SSHAgent: os.Getenv("SSH_AUTH_SOCK"),
	}
	if c.simulate {
		r.Mode = engine.Simulate
	}
	r.File, r.Entry = c.split()
	for _, d := range []struct {
		option, value string
		to            *time.Duration
	}{{"--timeout", c.Timeout, &r.Timeout}, {"--op-timeout", c.OpTimeout, &r.OpTimeout}} {
		if d.value == "" {
			continue
		}
		if *d.to, err = lang.ParseDuration(d.value); err != nil {
			return usage(fmt.Errorf("%s: %w", d.option, err))
		}
	}
	if c.Forks != nil {
		if *c.Forks < 1 {
			return usage(fmt.Errorf("--forks %d: must be 1 or more", *c.Forks))
		}
		r.Forks = *c.Forks
	}
	p, err := engine.Open(filepath.Dir(r.File), engine.Options{Offline: c.Offline, MaxSteps: c.MaxSteps, State: c.State})
	if err != nil {
		return exit(err)
	}
	return follow(c.Output, c.Detailed, c.Dir, c.State, func(ctx context.Context, a *asker) (*engine.Result, error) {
		r.Events, r.EventTimeout, r.Approve = a.Events, untimed, a.Approve
		return p.Run(ctx, r)
	})
}

// untimed is the EventTimeout of the output: a terminal that is paused, or a
// pager, holds it up for as long as its reader likes.
const untimed = -1

// follow shows a run as it goes, and turns what became of it into an exit
// status. Ctrl-C and SIGTERM stop the run.
func follow(rendering string, detailed bool, dir, state string, run func(context.Context, *asker) (*engine.Result, error)) error {
	sink, err := output.New(rendering, Stdout)
	if err != nil {
		return usage(err)
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	r, err := run(ctx, newAsker(sink))
	if cerr := sink.Close(); err == nil && cerr != nil {
		return cerr
	}
	var e *engine.Error
	switch {
	case err == nil && detailed && r.Changed > 0:
		return exitcode.With(exitcode.Changed, nil)
	case errors.As(err, &e) && e.Kind == engine.Interrupted:
		more := ""
		if dir != logbook.DefaultRoot {
			more = " --dir " + dir
		}
		if state != "" {
			more += " --state URL"
		}
		if q := r.Waiting; q != nil {
			// the question may quote a host
			text := fmt.Sprintf("the run waits for an answer, until %s:\n  %s\nanswer it with: sidera course resume %s%s --approve (or --refuse), and --comment TEXT to say why",
				q.Until.Local().Format(time.DateTime), strings.ReplaceAll(output.Safe(q.Message), "\n", "\n  "), r.RunID, more)
			return exit(&engine.Error{Kind: e.Kind, Err: errors.New(text)})
		}
		err = &engine.Error{Kind: e.Kind, Err: fmt.Errorf("%w\nresume it with: sidera course resume %s%s", err, r.RunID, more)}
	}
	return exit(err)
}

// exit gives an error of the engine its exit status.
func exit(err error) error {
	if e := (*engine.Error)(nil); errors.As(err, &e) {
		return exitcode.With(e.Kind.ExitCode(), err)
	}
	return err
}

// parseParams reads the -p NAME=VALUE options. The values stay text: the
// course's PARAMS give them their types. A name given twice is an error,
// since either value could be the one that was meant.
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

// load loads the course and checks it, printing its warnings.
func (c *Preflight) load() (*engine.Course, error) {
	file, entry := c.split()
	p, err := engine.Open(filepath.Dir(file), engine.Options{Offline: c.Offline, MaxSteps: c.MaxSteps})
	if err != nil {
		return nil, exit(err)
	}
	found, err := p.Course(context.Background(), file, entry)
	if found != nil {
		for _, msg := range found.Warnings {
			warn(msg)
		}
	}
	if err != nil {
		return nil, exit(err)
	}
	return found, nil
}

// Execute loads the course and prints what it found.
func (c *Preflight) Execute([]string) error {
	found, err := c.load()
	if err != nil {
		return err
	}
	var labels []string
	for _, m := range found.Modules {
		labels = append(labels, m.Label)
	}
	var b strings.Builder
	fmt.Fprintf(&b, "%s:%s: ok\nmodules: %s\neffects: %s\n", found.Label, found.Entry, strings.Join(labels, ", "), found.Effects())
	params(&b, found.Params)
	_, err = io.WriteString(Stdout, b.String())
	return err
}

// Show prints what a course says of itself, after the checks of Preflight.
type Show struct {
	Preflight
	Output string `long:"output" short:"o" description:"Rendering: plain or json" default:"plain" choice:"plain" choice:"json"`
}

// Execute prints the parameters of the course, and what each of its modules
// declares that it needs and may do.
func (c *Show) Execute([]string) error {
	found, err := c.load()
	if err != nil {
		return err
	}
	if c.Output == "json" {
		enc := json.NewEncoder(Stdout)
		enc.SetIndent("", "  ")
		return enc.Encode(found)
	}
	var b strings.Builder
	fmt.Fprintf(&b, "%s:%s\n", found.Label, found.Entry)
	params(&b, found.Params)
	for _, m := range found.Modules {
		var needs []string
		if m.Sidera != "" {
			needs = append(needs, "sidera "+m.Sidera)
		}
		for _, of := range []struct {
			name   string
			ranges map[string]string
		}{{"plugin ", m.Plugins}, {"module ", m.Modules}} {
			for _, n := range slices.Sorted(maps.Keys(of.ranges)) {
				needs = append(needs, of.name+n+" "+of.ranges[n])
			}
		}
		for _, of := range []struct {
			name  string
			names []string
		}{{"tools ", m.Tools}, {"optional tools ", m.Optional}, {"installs ", m.Packages}} {
			if len(of.names) > 0 {
				needs = append(needs, of.name+strings.Join(of.names, " "))
			}
		}
		if len(needs) > 0 {
			fmt.Fprintf(&b, "%s needs: %s\n", m.Label, strings.Join(needs, "; "))
		}
		if len(m.Operations) > 0 {
			fmt.Fprintf(&b, "%s: %s\n", m.Label, m.Effects())
		}
	}
	_, err = io.WriteString(Stdout, b.String())
	return err
}

// params writes a line for each parameter: its name, type, default and doc.
func params(b *strings.Builder, ps []engine.Param) {
	for _, d := range ps {
		def := "required"
		if !d.Required {
			def = "default " + d.Source()
		}
		fmt.Fprintf(b, "param %s: %s, %s", d.Name, d.Type, def)
		if d.Doc != "" {
			fmt.Fprintf(b, " (%s)", d.Doc)
		}
		b.WriteByte('\n')
	}
}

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
	git, err := project.Git(ctx, root, cfg, c.Offline)
	if err != nil {
		return usage(err)
	}
	var plugins *plugin.Set
	l, err := lang.NewLoader(lang.LoaderOptions{Root: root, Ops: project.Ops(&plugins), MaxSteps: c.MaxSteps, Git: git})
	if err != nil {
		return usage(err)
	}
	defer func() { _ = l.Close() }()
	// std only is configured: local.read reads the project in a test
	plugins, err = plugin.Open(ctx, plugin.Options{Root: root, Manifests: true, Configure: []string{std.Name}, Config: cfg, Check: project.Check(l, files...), Warn: warn})
	if err != nil {
		return usage(err)
	}
	defer plugins.Close()
	var inv *fleet.Fleet
	if len(c.Fleet) > 0 {
		if inv, _, err = project.Fleet(ctx, cfg, plugins, c.Fleet, c.Limit, c.MaxSteps); err != nil {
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

// Emit keeps a line for each operation that ends and for each print, to show
// with the test that made them; every other event is dropped. Tasks of a test
// emit at the same time.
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
