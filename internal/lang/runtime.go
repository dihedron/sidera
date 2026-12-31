package lang

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"log/slog"
	"sync"
	"sync/atomic"
	"time"

	"go.starlark.net/starlark"

	"github.com/dihedron/sidera/internal/durability"
	"github.com/dihedron/sidera/internal/event"
	"github.com/dihedron/sidera/internal/fleet"
	"github.com/dihedron/sidera/internal/sched"
	"github.com/dihedron/sidera/internal/secret"
)

// DefaultMaxSteps is the step budget of one Starlark thread (spec §3).
const DefaultMaxSteps = 10_000_000

// Events receives the events the runtime emits; *event.Bus implements it.
type Events = sched.Events

// Thread-local keys.
const (
	localRuntime = "sr.runtime"
	localTask    = "sr.task"
	localContext = "sr.context"
	localSteps   = "sr.steps"
	localFiles   = "sr.files"
)

// runtime is what the builtins of one run share. It holds no program state:
// only the engine's handles.
type runtime struct {
	events   Events
	log      *slog.Logger
	maxSteps uint64
	sleep    func(context.Context, time.Duration) error
	inv      *fleet.Fleet
	secret   []byte // of the keys of calls

	mu    sync.Mutex
	hosts hostCache

	budget atomic.Bool // a thread ran out of steps

	resolve  func(context.Context, secret.Ref) ([]byte, error)
	protect  func(string)
	reach    func(context.Context, *fleet.Host, Condition) error
	approve  func(context.Context, Question) (Answer, error)
	replayed func(*fleet.Host)

	lastEndpoint atomic.Int64
	endpoints    []*Endpoint // opened ones, under mu

	// check mode (.specs/sidera-simulate.md); set before the run
	mode  string
	token string
	// under mu
	patterns     *patternCache          // re's compiled patterns, under mu
	origins      []string               // of the Unknowns, by ID - 1
	trappedAt    string                 // the first Unknown a truth test met
	unknownHosts map[*fleet.Host]string // hosts made from an Unknown

	// moduleDir maps a position's file to the directory of its module from
	// Git, for project_file inputs (.specs/sidera-git-modules.md §3)
	moduleDir func(filename string) (string, bool)

	// TOOLS (.specs/sidera-module-tools.md): each module's, the files of the
	// project scripts are read from, and the probe of hosts
	moduleTools func(filename string) *Tools
	readFile    func(rel string) ([]byte, error)
	readFrom    func(from, rel string) ([]byte, error) // for template.render
	features    func(context.Context, *fleet.Host, []string) (map[string]string, error)
	scripts     map[string][]byte // under mu
	probed      map[string]bool   // module and host whose required tools are there, under mu

	// test mode (.specs/sidera-course-test.md); mocks and calls under mu
	registry *Registry
	mocks    map[string]*mock
	calls    map[string][]starlark.Value
	unmocked string // the first call with no mock: it fails the test
	// answering holds a value while the answer of a mock runs
	answering chan struct{}
}

// reveal returns the value of a secret, registered with the redactor first.
func (r *runtime) reveal(ctx context.Context, s *Secret) ([]byte, error) {
	v := s.value
	if s.tmpl != nil {
		return r.render(ctx, s.tmpl)
	}
	if v == nil {
		if r.resolve == nil {
			return nil, fmt.Errorf("secret %s: no secret store", s.ref)
		}
		var err error
		if v, err = r.resolve(ctx, s.ref); err != nil {
			return nil, err
		}
	}
	r.hide(v)
	return v, nil
}

// render renders a template whose data holds secrets, each revealed (and so
// registered with the redactor) first; the result is registered too.
func (r *runtime) render(ctx context.Context, st *secretTemplate) ([]byte, error) {
	var failed error
	data, _ := withSecrets(st.data, func(s *Secret) (any, error) {
		v, err := r.reveal(ctx, s)
		if err != nil && failed == nil {
			failed = err
		}
		return string(v), err
	})
	if failed != nil {
		return nil, failed
	}
	var (
		out string
		err error
	)
	if st.t == nil {
		out, err = encodeYAML(data.(map[string]any)["v"], st.yamlIndent)
		if err != nil {
			return nil, fmt.Errorf("yaml.encode: %w", err)
		}
	} else if out, err = execute(st.t, data.(map[string]any)); err != nil {
		return nil, fmt.Errorf("template.render: %w", err)
	}
	r.hide([]byte(out))
	return []byte(out), nil
}

// hide gives the value of a secret to the redactor.
func (r *runtime) hide(v []byte) {
	if r.protect != nil {
		r.protect(string(v))
	}
}

// newRuntime makes the state of one run of a program. No log, no steps and no
// sleep mean the defaults: a log that nobody reads, DefaultMaxSteps and a
// real wait.
func newRuntime(events Events, log *slog.Logger, maxSteps uint64, sleep func(context.Context, time.Duration) error) *runtime {
	if log == nil {
		log = slog.New(slog.DiscardHandler)
	}
	if maxSteps == 0 {
		maxSteps = DefaultMaxSteps
	}
	if sleep == nil {
		sleep = sleepCtx
	}
	return &runtime{events: events, log: log, maxSteps: maxSteps, sleep: sleep, hosts: hostCache{}, mode: "apply", unknownHosts: map[*fleet.Host]string{}, mocks: map[string]*mock{}, calls: map[string][]starlark.Value{}, answering: make(chan struct{}, 1)}
}

// sleepCtx waits for d, or until ctx ends: then the error is the cause.
func sleepCtx(ctx context.Context, d time.Duration) error {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-t.C:
		return nil
	case <-ctx.Done():
		return context.Cause(ctx)
	}
}

// emit adds an event to the run. One that cannot be written is logged, and
// does not stop the course.
func (r *runtime) emit(taskID string, typ event.Type, attrs map[string]any) {
	if r.events == nil {
		return
	}
	if err := r.events.Emit(taskID, typ, attrs); err != nil {
		r.log.Error("cannot emit event", "task_id", taskID, "type", string(typ), "err", err)
	}
}

// stepsExceeded is set in a thread that ran out of its step budget.
type stepsExceeded struct{ hit bool }

// ErrBudget marks a run in which a thread ran out of its step budget.
var ErrBudget = errors.New("step budget exhausted")

var errBudget = ErrBudget

// thread returns a new Starlark thread for task tk: its own step budget,
// print as a log event, and cancellation when ctx ends. stop releases it.
func (r *runtime) thread(ctx context.Context, tk *sched.Task, name string) (thr *starlark.Thread, stop func()) {
	thr = &starlark.Thread{Name: name}
	thr.SetLocal(localRuntime, r)
	thr.SetLocal(localTask, tk)
	thr.SetLocal(localFiles, r.readFrom)
	thr.SetLocal(localContext, ctx)
	flag := &stepsExceeded{}
	thr.SetLocal(localSteps, flag)
	thr.SetMaxExecutionSteps(r.maxSteps)
	thr.OnMaxSteps = func(t *starlark.Thread) {
		flag.hit = true
		r.budget.Store(true)
		t.Cancel(fmt.Sprintf("%v (%d steps)", errBudget, r.maxSteps))
	}
	thr.Print = func(t *starlark.Thread, msg string) {
		r.emit(taskID(t), event.Log, map[string]any{"level": "info", "msg": msg, "site": site(t, 1)})
	}
	if ctx == nil {
		return thr, func() {}
	}
	release := context.AfterFunc(ctx, func() { thr.Cancel(context.Cause(ctx).Error()) })
	return thr, func() { release() }
}

// interrupted tells whether thr can no longer run: out of steps or
// cancelled. attempt and retry never hide that.
func interrupted(thr *starlark.Thread) error {
	if f, _ := thr.Local(localSteps).(*stepsExceeded); f != nil && f.hit {
		return errBudget
	}
	if ctx, _ := thr.Local(localContext).(context.Context); ctx != nil && ctx.Err() != nil {
		return context.Cause(ctx)
	}
	return nil
}

func runtimeOf(thr *starlark.Thread) *runtime {
	r, _ := thr.Local(localRuntime).(*runtime)
	return r
}

// taskOf is the task that thr runs, with its context. A module that is being
// loaded has none, and so cannot run operations.
func taskOf(thr *starlark.Thread) (*sched.Task, context.Context, error) {
	tk, _ := thr.Local(localTask).(*sched.Task)
	ctx, _ := thr.Local(localContext).(context.Context)
	if tk == nil || ctx == nil {
		return nil, nil, errors.New("only available while a course is applied, not when a module loads")
	}
	return tk, ctx, nil
}

// taskID is the ID of the task that thr runs, or "" outside one.
func taskID(thr *starlark.Thread) string {
	if tk, _ := thr.Local(localTask).(*sched.Task); tk != nil {
		return tk.ID()
	}
	return ""
}

// site is the call site depth frames up: "lib/web.star:42".
func site(thr *starlark.Thread, depth int) string {
	if thr.CallStackDepth() <= depth {
		return "?"
	}
	pos := thr.CallFrame(depth).Pos
	return fmt.Sprintf("%s:%d", pos.Filename(), pos.Line)
}

// call runs fn in a new thread for task tk and freezes what it returns:
// values cross task boundaries frozen (spec §4).
func (r *runtime) call(ctx context.Context, tk *sched.Task, fn starlark.Callable, args starlark.Tuple, kwargs []starlark.Tuple) (starlark.Value, error) {
	thr, stop := r.thread(ctx, tk, tk.ID())
	defer stop()
	v, err := starlark.Call(thr, fn, args, kwargs)
	if err != nil {
		return nil, located(err)
	}
	v.Freeze()
	return v, nil
}

// located prefixes a Starlark error with the innermost position of the
// program it happened at: "lib/web.star:12: ...".
func located(err error) error {
	var ev *starlark.EvalError
	if !errors.As(err, &ev) {
		return err
	}
	for i := len(ev.CallStack) - 1; i >= 0; i-- {
		if pos := ev.CallStack[i].Pos; pos.Line > 0 {
			return &locError{at: fmt.Sprintf("%s:%d", pos.Filename(), pos.Line), err: err}
		}
	}
	return err
}

type locError struct {
	at  string
	err error
}

func (e *locError) Error() string { return e.at + ": " + e.err.Error() }
func (e *locError) Unwrap() error { return e.err }

// callKey is the key of a call: the same in a resumed run, and unknown to
// whoever does not have the run's secret (.specs/sidera-durability.md §4.5).
func (r *runtime) callKey(k durability.StepKey) string {
	h := hmac.New(sha256.New, r.secret)
	_, _ = h.Write([]byte(k.String())) // a hash never fails
	return hex.EncodeToString(h.Sum(nil)[:16])
}
