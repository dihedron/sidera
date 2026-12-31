package engine

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"path/filepath"
	"runtime/debug"
	"strings"
	"time"

	"github.com/dihedron/sidera/internal/config"
	"github.com/dihedron/sidera/internal/durability/dbos"
	"github.com/dihedron/sidera/internal/event"
	"github.com/dihedron/sidera/internal/fleet"
	"github.com/dihedron/sidera/internal/lang"
	"github.com/dihedron/sidera/internal/logbook"
	"github.com/dihedron/sidera/internal/plugin"
	"github.com/dihedron/sidera/internal/project"
	"github.com/dihedron/sidera/internal/redact"
	"github.com/dihedron/sidera/internal/remote"
	"github.com/dihedron/sidera/internal/sched"
	"github.com/dihedron/sidera/internal/secret"
	"github.com/dihedron/sidera/internal/state"
	"github.com/dihedron/sidera/pkg/metadata"
	pluginv1 "github.com/dihedron/sidera/pkg/plugin/v1"
)

// Mode is what a run does.
type Mode string

// The modes of a run.
const (
	Apply    Mode = "apply"
	Simulate Mode = "check" // it predicts the changes, and makes none
)

// Run is a run of a course.
type Run struct {
	// ID names the run, as NewRunID makes it; empty for a new one. A program
	// that records it first can resume the run whatever happens to it.
	ID     string
	File   string
	Entry  string // empty: "main"
	Mode   Mode   // empty: Apply
	Params map[string]string
	// Fleet names fleet files, or plugin:NAME; empty for the project's own.
	Fleet []string
	Limit string // a selection that narrows every selection of the course
	// What is 0 is as sidera.yaml says.
	Forks              int
	Timeout, OpTimeout time.Duration
	// AcceptNewHostKeys accepts and records the key of a host that has none.
	AcceptNewHostKeys bool
	// NoLease does not keep other runs off the hosts.
	NoLease bool
	// Logbook keeps the record of the run; nil for files in Dir.
	Logbook Logbook
	// Dir is the directory of the logbook, where a run also keeps the files
	// it fetches from hosts; empty for .sidera/runs in the project.
	Dir      string
	SSHAgent string // the socket of an agent, if one is to be used
	// Events receives each event in order, one at a time, in a goroutine of
	// its own: a slow one holds up the run only when 1024 events wait for it.
	// Run returns after its last call. After an error it gets no more; the
	// run goes on, and returns the error at its end.
	//
	// A call that outlives EventTimeout counts as an error. Its context ends
	// then, and only then: not when the run is cancelled, which has events to
	// tell of still. A call that ignores its context is left behind, and may
	// go on after Run has returned.
	Events func(context.Context, Event) error
	// EventTimeout is how long one call of Events may take; 0 for
	// DefaultEventTimeout, negative for no limit.
	EventTimeout time.Duration
	// Approve answers the questions of the course (approve), and may take as
	// long as its context lets it: the run's own deadline stands still
	// meanwhile. With ErrNoAnswer, or without Approve, a run with a database
	// ends as Interrupted, with its question in Result.Waiting; without a
	// database the question fails. Any other error fails the question.
	Approve func(context.Context, Question) (Answer, error)
}

// Logbook keeps the record of a run, for a program that does not want files.
// All that it gets has its secrets masked. An error does not stop the run,
// which returns it at its end.
type Logbook interface {
	// Write receives each event in order, one at a time: the first is
	// run.start and the last run.end.
	Write(Event) error
	// WriteFile receives fleet.json, params.json and plugins.json, once each,
	// before the last event.
	WriteFile(name string, data []byte) error
	// Close comes after the last event.
	Close() error
}

// Result is what a run did, as far as it came.
type Result struct {
	RunID string
	Value any // what the course returned, in plain Go types, its secrets masked
	// Changed counts the operations that changed something; in a simulation,
	// those that would, or that cannot be told.
	Changed int
	// Waiting is the question that the run ended to wait for, with the error
	// Interrupted; nil if it does not wait. Resume.Answer goes on.
	Waiting *Question
}

// running is a run that starts, or goes on.
type running struct {
	*Project
	cfg      *config.Config
	spec     Run
	id       string
	now      time.Time
	secret   []byte       // of the keys of calls
	database *dbos.Config // nil: the run is not recorded
	resumed  *resumed     // the earlier part, of a resumed run
	answer   *Answer      // to the question that a resumed run waits with
	left     *allowance
	waiting  *Question // set when the run ends to wait
}

// Run runs a course, until it ends or ctx does. The error is an *Error; the
// result is nil only if nothing was started.
func (p *Project) Run(ctx context.Context, spec Run) (*Result, error) {
	cfg, err := p.config()
	if err != nil {
		return nil, err
	}
	switch {
	case spec.Mode == "":
		spec.Mode = Apply
	case spec.Mode != Apply && spec.Mode != Simulate:
		return nil, usage(fmt.Errorf("unknown mode %q", spec.Mode))
	}
	if spec.Forks < 0 || spec.Timeout < 0 || spec.OpTimeout < 0 {
		return nil, usage(errors.New("forks and deadlines cannot be negative"))
	}
	if spec.Forks > 0 {
		cfg.Forks = spec.Forks
	}
	if spec.Timeout > 0 {
		cfg.Timeout = spec.Timeout
	}
	if spec.OpTimeout > 0 {
		cfg.OpTimeout = spec.OpTimeout
	}
	r := &running{Project: p, cfg: cfg, spec: spec, now: time.Now(), secret: lang.NewSecret()}
	r.defaults()
	if spec.Mode == Apply {
		switch d, err := p.database(ctx, cfg); {
		case err == nil:
			r.database = &d
		case !errors.Is(err, state.ErrNone):
			return nil, usage(err)
		}
	}
	if spec.ID != "" {
		if !event.ValidRunID(spec.ID) {
			return nil, usage(fmt.Errorf("invalid run ID %q", spec.ID))
		}
		r.id = spec.ID
		return r.start(ctx, logbook.Resume) // which makes one, if there is none
	}
	if r.id, err = NewRunID(); err != nil {
		return nil, &Error{Kind: Failed, Err: err}
	}
	return r.start(ctx, logbook.Create)
}

// NewRunID makes an ID for a run.
func NewRunID() (string, error) { return event.NewRunID(time.Now()) }

// defaults fills in the entry function and the directory of the logbooks
// where the caller gave none.
func (r *running) defaults() {
	if r.spec.Entry == "" {
		r.spec.Entry = lang.DefaultEntry
	}
	if r.spec.Dir == "" {
		r.spec.Dir = filepath.Join(r.root, filepath.FromSlash(logbook.DefaultRoot))
	}
}

// start runs the course from its beginning, for a new run and for one that
// goes on.
func (r *running) start(ctx context.Context, files func(dir, runID string) (*logbook.Writer, error)) (*Result, error) {
	rec := r.spec.Logbook
	if rec == nil {
		w, err := files(r.spec.Dir, r.id)
		if err != nil {
			return nil, &Error{Kind: Failed, Err: err}
		}
		rec = w
	}
	tier := "none"
	if r.database != nil {
		tier = "postgres"
	}
	start := time.Now()
	red := redact.New()
	res := &Result{RunID: r.id}
	sinks := []event.Sink{rec, sink(res.count)}
	if r.spec.Events != nil {
		sinks = append(sinks, handle(ctx, r.spec.EventTimeout, r.spec.Events))
	}
	bus := event.NewBus(r.id, red, time.Now, sinks...)
	begin := map[string]any{
		"course":     r.spec.File + ":" + r.spec.Entry,
		"mode":       string(r.spec.Mode),
		"params":     r.spec.Params,
		"limit":      r.spec.Limit,
		"state":      tier,
		"forks":      r.cfg.Forks,
		"engine":     version(),
		"timeout":    r.cfg.Timeout.String(),
		"op_timeout": r.cfg.OpTimeout.String(),
	}
	if r.resumed != nil {
		begin["resumed"] = true
	}
	_ = bus.Emit("", event.RunStart, begin)
	ctx, cancel := context.WithCancelCause(ctx)
	defer cancel(nil)
	r.left = &allowance{left: r.cfg.Timeout, over: func() { cancel(context.DeadlineExceeded) }}
	r.left.run()
	defer r.left.hold()
	kind, value, runErr := r.run(ctx, bus, red, rec)
	res.Waiting = r.waiting
	switch {
	case kind == Usage && ctx.Err() != nil: // it was stopped while it was made ready
		kind, runErr = Aborted, fmt.Errorf("run stopped (%v): %w", context.Cause(ctx), runErr)
	case kind == Usage:
		kind = refused(runErr)
	}
	end := map[string]any{"exit_code": kind.ExitCode(), "duration_ms": time.Since(start).Milliseconds()}
	if value != nil {
		end["main"] = value
	}
	if runErr != nil {
		end["error"] = runErr.Error()
		if r.waiting != nil {
			end["waiting"] = true
		}
		if kind == Incompatible {
			end["error_kind"] = lang.KindIncompatible
		}
	}
	_ = bus.Emit("", event.RunEnd, end)
	res.Value = redactValue(red, "", value) // it may quote a secret, as an error may
	if err := bus.Close(); err != nil {
		return res, &Error{Kind: Failed, Err: err}
	}
	if runErr != nil {
		// a plugin's message may quote a secret
		return res, &Error{Kind: kind, Err: errors.New(red.String(runErr.Error()))}
	}
	return res, nil
}

// count counts the calls that changed something, or in check mode would
// change or run (skipped: their inputs or host are unknown until apply).
func (r *Result) count(e Event) error {
	if e.Type == event.OpEnd && e.Attrs["reason"] != "would_ask" && (e.Attrs["changed"] == true || e.Attrs["skipped"] == true) {
		r.Changed++
	}
	return nil
}

// sink makes a sink of a function.
type sink func(Event) error

func (s sink) Write(e Event) error { return s(e) }
func (sink) Close() error          { return nil }

// run is the run between its first event and its last.
func (r *running) run(ctx context.Context, bus *event.Bus, red *redact.Redactor, rec Logbook) (kind Kind, result any, runErr error) {
	cfg, root := r.cfg, r.root
	// every secret the engine reads is masked before anything uses it, and
	// read once per run (.specs/sidera-secret-sources.md §3)
	token := r.o.Token
	if token == nil {
		token = cfg.Identity.Source()
	}
	secrets := &secret.Run{Builtin: secret.Resolver{Root: root, Token: token}, Protect: red.Add}
	reveal := secrets.Resolve
	var plugins *plugin.Set // set before the first connection
	rules := make([]remote.CertificateRule, len(cfg.SSH.Certificates))
	for i, c := range cfg.SSH.Certificates {
		rules[i] = remote.CertificateRule(c)
	}
	hosts, err := remote.New(remote.Options{
		Certificates: rules, KeyID: strings.TrimSpace("sidera " + r.id + " " + r.o.Purpose),
		Sign:  func(ctx context.Context, q *pluginv1.SignRequest) (string, error) { return plugins.Sign(ctx, q) },
		RunID: r.id, User: cfg.SSH.User, Identities: cfg.SSH.Identities, KnownHosts: cfg.SSH.KnownHosts,
		ConnectTimeout: cfg.SSH.ConnectTimeout, PostQuantum: cfg.SSH.PostQuantum, AcceptNew: r.spec.AcceptNewHostKeys, NoLease: r.spec.NoLease || r.spec.Mode == Simulate, NoRecord: r.spec.Mode == Simulate,
		Agent: r.spec.SSHAgent, Secret: reveal, Events: bus,
	})
	if err != nil {
		return Usage, nil, err
	}
	defer hosts.Close()
	git, err := project.Git(ctx, root, cfg, r.o.Offline)
	if err != nil {
		return Usage, nil, err
	}
	l, err := lang.NewLoader(lang.LoaderOptions{Root: root, Ops: project.Ops(&plugins), MaxSteps: r.o.MaxSteps, Git: git, Print: func(label, msg string) {
		_ = bus.Emit("", event.Log, map[string]any{"level": "info", "msg": msg, "module": label})
	}})
	if err != nil {
		return Usage, nil, err
	}
	defer func() { _ = l.Close() }()
	plugins, err = plugin.Open(ctx, plugin.Options{
		Root: root, RunDir: filepath.Join(r.spec.Dir, r.id), RunID: r.id, Events: bus, Transport: hosts, Redactor: red, Config: cfg, Secret: secrets.Settings,
		Check: project.Check(l, r.spec.File), Warn: func(msg string) { _ = bus.Emit("", event.Warn, map[string]any{"msg": msg}) },
	})
	if err != nil {
		return Usage, nil, err
	}
	defer plugins.Close()
	for i, c := range cfg.SSH.Certificates {
		if err := plugins.CheckSigner(c.Signer.Backend); err != nil {
			return Usage, nil, fmt.Errorf("ssh.certificates[%d]: %w", i, err)
		}
	}
	secrets.Source = func(ctx context.Context, r secret.Ref) ([]byte, string, error) {
		start := time.Now()
		v, lease, err := plugins.ResolveSecret(ctx, r)
		_ = bus.Emit("", event.Log, map[string]any{"level": "debug", "msg": "secret.resolve", "backend": r.Backend, "ref": r.String(), "ms": time.Since(start).Milliseconds()})
		return v, lease, err
	}
	// before the plugins stop, however the run ends
	defer func() { plugins.ReleaseSecrets(secrets.Leases()) }()
	inv, sources, err := project.Fleet(ctx, cfg, plugins, r.spec.Fleet, r.spec.Limit, r.o.MaxSteps)
	if err != nil {
		return Usage, nil, err
	}
	_ = bus.Emit("", event.FleetBuilt, map[string]any{"hosts": inv.All().Len(), "groups": inv.Groups(), "sources": sources, "limit": inv.LimitExpr()})
	// Wait for runtime secret registration before writing any snapshot.
	defer func() {
		if err := snapshot(rec, red, inv, r.spec.Params, plugins.Info()); err != nil {
			if runErr == nil {
				kind, result = Failed, nil
			}
			runErr = errors.Join(runErr, err)
		}
	}()
	p, err := lang.Load(l, r.spec.File, r.spec.Entry)
	if err != nil {
		return Usage, nil, err
	}
	if _, err := p.Params.Bind(r.spec.Params); err != nil {
		return Usage, nil, fmt.Errorf("%w: %w", lang.ErrParams, err)
	}
	so := sched.Options{Forks: cfg.Forks, OpTimeout: cfg.OpTimeout}
	store, err := r.durable(ctx, red, l, inv)
	if err != nil {
		return Usage, nil, err
	}
	if store != nil {
		so.Durability = whole{store, plugins.Finish}
	}
	ctx, leave := context.WithCancelCause(ctx)
	defer leave(nil)
	v, err := p.Run(ctx, lang.RunOptions{
		RunID:    r.id,
		Mode:     string(r.spec.Mode),
		Now:      r.now,
		Secret:   r.secret,
		Params:   r.spec.Params,
		Fleet:    inv,
		Events:   bus,
		MaxSteps: r.o.MaxSteps,
		Resolve:  reveal,
		Reach:    hosts.Wait,
		Features: hosts.Features,
		Replayed: hosts.Hold,
		Protect:  red.Add,
		Approve:  r.approver(red, store != nil, leave),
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
			if q := r.waiting; q != nil {
				return Interrupted, nil, fmt.Errorf("the run waits for an answer, until %s, to: %s", q.Until.Format(time.RFC3339), q.Message)
			}
			return Interrupted, nil, fmt.Errorf("the run stopped before its end: %w", err)
		}
	}
	switch {
	case err == nil:
		return "", lang.Plain(v), nil
	case errors.Is(err, lang.ErrParams):
		return Usage, nil, err
	case errors.Is(err, lang.ErrBudget):
		return Aborted, nil, err
	case ctx.Err() != nil:
		return Aborted, nil, fmt.Errorf("run stopped (%v): %w", context.Cause(ctx), err)
	default:
		return Failed, nil, err
	}
}

// snapshot keeps the redacted fleet, parameters and plugins in the run record.
func snapshot(rec Logbook, red *redact.Redactor, inv *fleet.Fleet, params map[string]string, plugins []plugin.Info) error {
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

// redactValue is v without secrets: strings are redacted, and the value of a
// key with a sensitive name is masked whole. A reference to a secret stays,
// as it says where the secret is and not what it is.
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

// The linker stamps the sidera command only. In another program the version of
// the engine is that of the module it was built with.
func init() {
	if bi, ok := debug.ReadBuildInfo(); ok && metadata.GitTag == "" && !lang.Released() {
		if v := embedded(bi.Deps); v != "" {
			metadata.GitTag, metadata.Version = v, v
		}
	}
}

// embedded is the version of sidera among the modules of a program; "" if it
// is not there, or is a local copy.
func embedded(deps []*debug.Module) string {
	for _, m := range deps {
		if m.Path == "github.com/dihedron/sidera" && m.Replace == nil {
			return m.Version
		}
	}
	return ""
}

// version is the tag that this binary was built from, or "dev".
func version() string {
	if metadata.GitTag != "" {
		return metadata.GitTag
	}
	return "dev"
}
