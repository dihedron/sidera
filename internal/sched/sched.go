// Package sched is the scheduler of spec §7: tasks, fan-outs over host sets
// (parallel, serial), futures (spawn, join), failure policies, the global
// --forks limit, the per-host operation lock, cooperative cancellation and
// the deadlines per operation and per run. Every task and every operation
// call goes through the Durability interface (spec §12), and every task has
// a stable hierarchical ID (spec §11).
//
// A Task is used by the goroutine that runs its body, and only by it: the
// body of a task is sequential, which is what keeps task IDs and step
// positions independent of goroutine scheduling.
package sched

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/dihedron/sidera/internal/durability"
	"github.com/dihedron/sidera/internal/event"
	"github.com/dihedron/sidera/internal/fleet"
)

// DefaultForks is the default cap on concurrently executing operations.
const DefaultForks = 50

// MainTask is the ID of the root task.
const MainTask = "main"

// ErrStopped is the cause of the cancellation a fail_fast fan-out sends to
// its running bodies: their operations in flight finish, the next ones are
// not started.
var ErrStopped = errors.New("stopped by the failure policy")

// errOpDeadline is the cause of an operation's own deadline.
var errOpDeadline = errors.New("operation deadline")

// Events receives task.start and task.end; *event.Bus implements it.
type Events interface {
	Emit(taskID string, t event.Type, attrs map[string]any) error
}

// Options configure a Scheduler. The zero value is usable.
type Options struct {
	// Forks caps operations executing at once across the run (--forks);
	// 0 means DefaultForks.
	Forks int
	// OpTimeout is the deadline of an operation that sets none; 0 is none.
	OpTimeout time.Duration
	// RunTimeout is the deadline of the whole run; 0 is none.
	RunTimeout time.Duration
	// Durability defaults to durability.Direct.
	Durability durability.Durability
	// Events, if set, receives task.start and task.end.
	Events Events
	// Logger receives what cannot go anywhere else (a failing event sink).
	Logger *slog.Logger
	// Sleep waits between serial batches; tests replace it.
	Sleep func(ctx context.Context, d time.Duration) error
}

// Scheduler runs one run.
type Scheduler struct {
	forks     chan struct{}
	dur       durability.Durability
	events    Events
	log       *slog.Logger
	sleep     func(context.Context, time.Duration) error
	opTimeout time.Duration
	runTime   time.Duration

	mu    sync.Mutex
	hosts map[string]chan struct{}

	started atomic.Bool
	hard    context.Context // the run's context: cancelled on abort and at the run deadline
}

// New returns a Scheduler.
func New(o Options) (*Scheduler, error) {
	switch {
	case o.Forks < 0:
		return nil, fmt.Errorf("forks %d: must be 1 or more", o.Forks)
	case o.OpTimeout < 0, o.RunTimeout < 0:
		return nil, fmt.Errorf("deadlines cannot be negative (operation %s, run %s)", o.OpTimeout, o.RunTimeout)
	}
	s := &Scheduler{
		forks:     make(chan struct{}, orDefault(o.Forks, DefaultForks)),
		dur:       o.Durability,
		events:    o.Events,
		log:       o.Logger,
		sleep:     o.Sleep,
		opTimeout: o.OpTimeout,
		runTime:   o.RunTimeout,
		hosts:     map[string]chan struct{}{},
	}
	if s.dur == nil {
		s.dur = durability.Direct{}
	}
	if s.log == nil {
		s.log = slog.New(slog.DiscardHandler)
	}
	if s.sleep == nil {
		s.sleep = sleep
	}
	return s, nil
}

// orDefault is v, or def if v was not set.
func orDefault(v, def int) int {
	if v == 0 {
		return def
	}
	return v
}

// Func is the body of a task.
type Func func(ctx context.Context, t *Task) (any, error)

// Body is the body of a fan-out, run once per host.
type Body func(ctx context.Context, t *Task, h *fleet.Host) (any, error)

// Run runs main as the root task. A Scheduler runs one run.
func (s *Scheduler) Run(ctx context.Context, spec durability.RunSpec, main Func) (any, error) {
	if !s.started.CompareAndSwap(false, true) {
		return nil, errors.New("scheduler: a scheduler runs one run")
	}
	hard, cancel := ctx, context.CancelFunc(func() {})
	if s.runTime > 0 {
		hard, cancel = context.WithTimeout(ctx, s.runTime)
	}
	defer cancel()
	t := s.newTask(MainTask, "")
	return s.dur.Run(hard, spec, func(c context.Context) (any, error) {
		s.hard = c
		return s.runTask(c, t, nil, false, func(c context.Context) (any, error) { return main(c, t) })
	})
}

// Task is a unit of sequential work with a stable ID.
type Task struct {
	s       *Scheduler
	id      string
	parent  string
	steps   int
	sites   map[string]int
	futures []*Future
}

func (s *Scheduler) newTask(id, parent string) *Task {
	return &Task{s: s, id: id, parent: parent, sites: map[string]int{}}
}

// ID is the task's stable ID, e.g. main/parallel@main.star:42/web-01.
func (t *Task) ID() string { return t.id }

// Parent is the ID of the task above, empty for main.
func (t *Task) Parent() string { return t.parent }

// Alone tells whether nothing else of the run goes on: t is the main task, and
// has joined every future. The error says what does.
func (t *Task) Alone() error {
	if t.id != MainTask {
		return fmt.Errorf("called in the task %s, and not in the main one", t.id)
	}
	for _, f := range t.futures {
		if !f.joined {
			return fmt.Errorf("called before join of the future %s", f.out.Task)
		}
	}
	return nil
}

// child names the next child of kind at site: spawns are always numbered
// (spawn@a.star:3#1), fan-outs only from their second occurrence in the
// task (parallel@a.star:9, parallel@a.star:9#2).
func (t *Task) child(kind, site string) (string, error) {
	if site == "" || strings.ContainsAny(site, "#\n") {
		return "", fmt.Errorf("task %s: %s: invalid call site %q", t.id, kind, site)
	}
	key := kind + "@" + site
	t.sites[key]++
	id := t.id + "/" + key
	if n := t.sites[key]; kind == "spawn" || n > 1 {
		id += "#" + strconv.Itoa(n)
	}
	return id, nil
}

// runTask runs fn as task t: events around it, a recovered panic turned into
// an error, and the futures it left unjoined waited for and reported.
// durable wraps it in Durability.Task (bodies and spawns are; main and the
// fan-out nodes are not, spec §12).
func (s *Scheduler) runTask(ctx context.Context, t *Task, attrs map[string]any, durable bool, fn func(context.Context) (any, error)) (any, error) {
	start := map[string]any{"parent": t.parent}
	for k, v := range attrs {
		start[k] = v
	}
	s.emit(t.id, event.TaskStart, start)
	call := func(c context.Context) (v any, err error) {
		func() {
			defer func() {
				if r := recover(); r != nil {
					err = fmt.Errorf("task %s: internal error: %v", t.id, r)
				}
			}()
			v, err = fn(c)
		}()
		return v, errors.Join(err, t.reap())
	}
	var (
		v   any
		err error
	)
	if durable {
		v, err = s.dur.Task(ctx, t.id, call)
	} else {
		v, err = call(ctx)
	}
	end := map[string]any{"status": stateOf(err).String()}
	if err != nil {
		end["error"] = err.Error()
	}
	s.emit(t.id, event.TaskEnd, end)
	return v, err
}

// emit adds an event to the run. One that cannot be written is
// logged, and does not stop the task.
func (s *Scheduler) emit(taskID string, typ event.Type, attrs map[string]any) {
	if s.events == nil {
		return
	}
	if err := s.events.Emit(taskID, typ, attrs); err != nil {
		s.log.Error("cannot emit event", "task_id", taskID, "type", string(typ), "err", err)
	}
}

// reap waits for the futures the task spawned and never joined: a task does
// not end before its children, and leaving one unjoined is an error.
func (t *Task) reap() error {
	var errs []error
	for _, f := range t.futures {
		if f.joined {
			continue
		}
		<-f.done
		f.joined = true
		errs = append(errs, fmt.Errorf("task %s: future %s was never joined", t.id, f.out.Task))
	}
	t.futures = nil
	return errors.Join(errs...)
}

// Call describes an operation call to the scheduler.
type Call struct {
	// Host is the target; nil for operations that touch no host.
	Host *fleet.Host
	// Op is namespace.name, for errors and events.
	Op string
	// Shared opts out of the per-host lock (host_concurrent: true).
	Shared bool
	// Timeout overrides Options.OpTimeout; 0 keeps it.
	Timeout time.Duration
	// Site is where the course makes the call.
	Site string
	// Once marks an operation that is not idempotent (Durability.Begin).
	Once bool
	// Found marks one that can be found again (StepSpec.Found).
	Found bool
	// Codec records the result; nil for calls that return nothing.
	Codec Codec
}

// Op runs one operation call through Durability.Step, with the task's next
// step key: it takes the host's lock (unless the call is shared) and one of
// the --forks slots, then calls fn. Cancelling ctx stops the call from
// starting; once started, it runs to its end, and only the run's context
// (abort, run deadline) or the operation's own deadline cut it short. A call
// cut by its own deadline returns a *TimeoutError. A recorded call takes
// neither lock nor slot.
func (t *Task) Op(ctx context.Context, c Call, fn func(context.Context) (any, error)) (any, error) {
	st := t.spec(c)
	return t.step(ctx, c, st, func(ctx context.Context) (any, error) {
		return t.op(ctx, c, func(ctx context.Context) (any, error) {
			if c.Once {
				if err := t.s.dur.Begin(st); err != nil {
					return nil, err
				}
			}
			return fn(ctx)
		})
	})
}

// Record runs fn as a step that is no operation: something whose outcome
// depends on more than the course, so that a resumed run must not do it
// again. It takes no lock and no slot, and ends with ctx.
func (t *Task) Record(ctx context.Context, c Call, fn func(context.Context) (any, error)) (any, error) {
	return t.step(ctx, c, t.spec(c), fn)
}

// spec describes a call as the task's next step.
func (t *Task) spec(c Call) durability.StepSpec {
	st := durability.StepSpec{Key: t.Next(), Name: c.Op, Site: c.Site, Found: c.Found}
	if c.Host != nil {
		st.Host = c.Host.Name
	}
	st.Encode = func(v any, err error) ([]byte, error) { return encodeOutcome(c.Codec, v, err) }
	st.Decode = func(b []byte) (any, error, error) { return decodeOutcome(c.Codec, b) }
	return st
}

// step runs fn as the next step of the task: in a run that can be resumed,
// one that is recorded already gives its result again and fn is not called.
// Steps are numbered within their task, so a task must ask for them in the
// same order in each run.
func (t *Task) step(ctx context.Context, c Call, st durability.StepSpec, fn func(context.Context) (any, error)) (any, error) {
	if t.s.hard == nil {
		return nil, t.opErr(c, errors.New("operation outside a run"))
	}
	t.steps++
	v, err := t.s.dur.Step(ctx, st, fn)
	if errors.Is(err, durability.ErrEnded) {
		err = t.opErr(c, fmt.Errorf("not started: %w", ErrStopped))
	}
	return v, err
}

// Again says whether the task's next step started before, and is to be found
// again. Ask before the call of Op.
func (t *Task) Again() bool { return t.s.dur.State(t.Next()) == durability.StepStarted }

// Next is the key of the task's next step.
func (t *Task) Next() durability.StepKey { return durability.StepKey{TaskID: t.id, Position: t.steps} }

// op runs fn when it may: when no other operation works on the host, unless
// both can be shared, and when one of the forks is free, in that order, so
// that nobody holds a fork while waiting for a host.
//
// Once fn has started, the end of ctx does not stop it, as cutting an
// operation short may leave a host half changed. Only its own deadline does,
// and s.hard, the end of the run itself. What has not started when ctx ends
// does not start, and says so.
func (t *Task) op(ctx context.Context, c Call, fn func(context.Context) (any, error)) (any, error) {
	s := t.s
	if ctx.Err() != nil {
		return nil, t.opErr(c, fmt.Errorf("not started: %w", context.Cause(ctx)))
	}
	if c.Host != nil && !c.Shared {
		unlock, err := s.lockHost(ctx, c.Host.Name)
		if err != nil {
			return nil, t.opErr(c, fmt.Errorf("not started: %w", err))
		}
		defer unlock()
	}
	select {
	case s.forks <- struct{}{}:
		defer func() { <-s.forks }()
	case <-ctx.Done():
		return nil, t.opErr(c, fmt.Errorf("not started: %w", context.Cause(ctx)))
	}

	call, cancel := context.WithCancelCause(context.WithoutCancel(ctx))
	defer cancel(nil)
	stop := context.AfterFunc(s.hard, func() { cancel(context.Cause(s.hard)) })
	defer stop()
	timeout := c.Timeout
	if timeout <= 0 {
		timeout = s.opTimeout
	}
	if timeout > 0 {
		var cancelT context.CancelFunc
		call, cancelT = context.WithTimeoutCause(call, timeout, errOpDeadline)
		defer cancelT()
	}
	v, err := fn(call)
	if err != nil {
		if errors.Is(context.Cause(call), errOpDeadline) {
			return nil, &TimeoutError{TaskID: t.id, Host: hostName(c.Host), Op: c.Op, After: timeout, Err: err}
		}
		return nil, t.opErr(c, err)
	}
	return v, nil
}

func (t *Task) opErr(c Call, err error) error {
	return fmt.Errorf("task %s: host %s: %s: %w", t.id, hostName(c.Host), c.Op, err)
}

// hostName is the host in events and errors; "-" for the controller.
func hostName(h *fleet.Host) string {
	if h == nil {
		return "-"
	}
	return h.Name
}

// lockHost waits until no other operation works on the host, and gives the
// function that lets the next one in. It gives up when ctx ends.
func (s *Scheduler) lockHost(ctx context.Context, name string) (func(), error) {
	s.mu.Lock()
	l, ok := s.hosts[name]
	if !ok {
		l = make(chan struct{}, 1)
		s.hosts[name] = l
	}
	s.mu.Unlock()
	select {
	case l <- struct{}{}:
		return func() { <-l }, nil
	case <-ctx.Done():
		return nil, context.Cause(ctx)
	}
}

// sleep waits for d, or until ctx ends, whose cause it returns.
func sleep(ctx context.Context, d time.Duration) error {
	tm := time.NewTimer(d)
	defer tm.Stop()
	select {
	case <-tm.C:
		return nil
	case <-ctx.Done():
		return context.Cause(ctx)
	}
}

// TimeoutError is an operation cut short by its own deadline: the session
// was closed midway, so the host's state is unknown.
type TimeoutError struct {
	TaskID string
	Host   string
	Op     string
	After  time.Duration
	Err    error
}

func (e *TimeoutError) Error() string {
	return fmt.Sprintf("task %s: host %s: %s: timed out after %s; the host's state is unknown", e.TaskID, e.Host, e.Op, e.After)
}

// Unwrap returns the operation's own error.
func (e *TimeoutError) Unwrap() error { return e.Err }

// Kind is the error kind of spec §6.
func (e *TimeoutError) Kind() string { return "timeout" }

// StateUnknown is always true: the operation may have changed the host.
func (e *TimeoutError) StateUnknown() bool { return true }
