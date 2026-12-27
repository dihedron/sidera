package sched

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"sync"
	"time"

	"github.com/dihedron/sidera/internal/durability"
	"github.com/dihedron/sidera/internal/fleet"
)

// Threshold is a failure allowance (max_fail): a number of failures, or a
// percentage of the whole (rounded down). The zero value allows none.
type Threshold struct {
	Count   int
	Percent int
}

// Allowed is the number of failures allowed out of total.
func (m Threshold) Allowed(total int) (int, error) {
	switch {
	case m.Count < 0, m.Percent < 0, m.Percent > 100, m.Count > 0 && m.Percent > 0:
		return 0, fmt.Errorf("invalid max_fail %+v: a count of 0 or more, or a percentage from 0 to 100", m)
	case m.Percent > 0:
		return total * m.Percent / 100, nil
	default:
		return m.Count, nil
	}
}

// State is how a body ended.
type State int

// The states of an Outcome.
const (
	// StateOK: the body returned a value.
	StateOK State = iota
	// StateFailed: the body returned an error.
	StateFailed
	// StateCancelled: a failure policy stopped the body before it ended.
	StateCancelled
	// StateSkipped: the body never started.
	StateSkipped
)

// String is the state as Result.state and the events have it.
func (s State) String() string {
	switch s {
	case StateOK:
		return "ok"
	case StateFailed:
		return "failed"
	case StateCancelled:
		return "cancelled"
	default:
		return "skipped"
	}
}

// stateOf is the state of a branch that ended with err. One that the policy
// or the end of the run stopped is cancelled, not failed, and does not count
// among the failures.
func stateOf(err error) State {
	switch {
	case err == nil:
		return StateOK
	case errors.Is(err, ErrStopped):
		return StateCancelled
	default:
		return StateFailed
	}
}

// Outcome is the end of one body: per host in a fan-out, per future in a
// join.
type Outcome struct {
	Task  string
	Host  *fleet.Host
	State State
	Value any
	Err   error
}

// OK tells whether the body returned a value.
func (o Outcome) OK() bool { return o.State == StateOK }

// Fanout holds the outcome of every host of a fan-out, in fleet order.
// Failed, cancelled and skipped hosts are there too: none is dropped.
type Fanout struct {
	outcomes []Outcome
}

// Outcomes returns every outcome, in fleet order.
func (f Fanout) Outcomes() []Outcome { return slices.Clone(f.outcomes) }

// Len is the number of hosts.
func (f Fanout) Len() int { return len(f.outcomes) }

// Get returns the outcome of host h.
func (f Fanout) Get(h *fleet.Host) (Outcome, bool) {
	for _, o := range f.outcomes {
		if o.Host == h {
			return o, true
		}
	}
	return Outcome{}, false
}

// Hosts returns the hosts whose outcome is in one of states.
func (f Fanout) Hosts(states ...State) fleet.HostSet {
	var hs []*fleet.Host
	for _, o := range f.outcomes {
		if slices.Contains(states, o.State) {
			hs = append(hs, o.Host)
		}
	}
	return fleet.NewHostSet(hs...)
}

// OK returns the hosts whose body returned a value.
func (f Fanout) OK() fleet.HostSet { return f.Hosts(StateOK) }

// Failed returns the hosts whose body returned an error.
func (f Fanout) Failed() fleet.HostSet { return f.Hosts(StateFailed) }

// Values returns the values of the successful hosts, in fleet order.
func (f Fanout) Values() []any {
	var vs []any
	for _, o := range f.outcomes {
		if o.OK() {
			vs = append(vs, o.Value)
		}
	}
	return vs
}

// Count is the number of outcomes in state s.
func (f Fanout) Count(s State) int {
	n := 0
	for _, o := range f.outcomes {
		if o.State == s {
			n++
		}
	}
	return n
}

// FailError is a breach of a failure policy. It is returned after the
// running bodies have finished, with their errors.
type FailError struct {
	TaskID  string
	Batch   int // serial only, from 1
	Failed  int
	Allowed int
	Total   int
	Errs    []error
}

// Error says how many branches failed and how many could, with the first
// error.
func (e *FailError) Error() string {
	var b []byte
	b = fmt.Appendf(b, "task %s: ", e.TaskID)
	if e.Batch > 0 {
		b = fmt.Appendf(b, "batch %d: ", e.Batch)
	}
	b = fmt.Appendf(b, "%d of %d failed, %d allowed", e.Failed, e.Total, e.Allowed)
	if len(e.Errs) > 0 {
		b = fmt.Appendf(b, ": %v", e.Errs[0])
		if len(e.Errs) > 1 {
			b = fmt.Appendf(b, " (and %d more)", len(e.Errs)-1)
		}
	}
	return string(b)
}

// Unwrap returns the errors of the failed bodies.
func (e *FailError) Unwrap() []error { return e.Errs }

// failures are the errors of the branches that failed, in the order of the
// branches.
func failures(out []Outcome) []error {
	var errs []error
	for _, o := range out {
		if o.State == StateFailed {
			errs = append(errs, o.Err)
		}
	}
	return errs
}

// Policy is the failure policy of parallel.
type Policy struct {
	// Limit caps bodies running at once; 0 is no cap.
	Limit int
	// MaxFail is how many hosts may fail before the fan-out fails.
	MaxFail Threshold
	// FailFast stops starting bodies, and cancels running ones, as soon as
	// MaxFail is exceeded.
	FailFast bool
}

// Parallel runs body once per host, all at once (capped by Limit). It returns
// once every started body has ended; if more hosts failed than MaxFail
// allows, the error is a *FailError.
func (t *Task) Parallel(ctx context.Context, site string, hosts fleet.HostSet, body Body, p Policy) (Fanout, error) {
	base, err := t.child("parallel", site)
	if err != nil {
		return Fanout{}, err
	}
	allowed, err := p.MaxFail.Allowed(hosts.Len())
	if err != nil {
		return Fanout{}, fmt.Errorf("task %s: %w", base, err)
	}
	if p.Limit < 0 {
		return Fanout{}, fmt.Errorf("task %s: invalid limit %d", base, p.Limit)
	}
	var f Fanout
	attrs := map[string]any{"site": site, "hosts": hosts.Len(), "limit": p.Limit, "max_fail": allowed, "fail_fast": p.FailFast}
	_, err = t.s.runTask(ctx, t.s.newTask(base, t.id), attrs, false, func(c context.Context) (any, error) {
		out, failed, err := t.runHosts(c, base, hosts.Hosts(), body, p.Limit, p.FailFast, allowed)
		f = Fanout{outcomes: out}
		if err != nil {
			return nil, err
		}
		if failed > allowed {
			return nil, &FailError{TaskID: base, Failed: failed, Allowed: allowed, Total: len(out), Errs: failures(out)}
		}
		if c.Err() != nil {
			return nil, fmt.Errorf("task %s: %w", base, context.Cause(c))
		}
		return nil, nil
	})
	return f, err
}

// Sleep waits for d as a step: a resumed run does not wait again.
func (t *Task) Sleep(ctx context.Context, d time.Duration) error {
	_, err := t.Record(ctx, Call{Op: "sleep"}, func(ctx context.Context) (any, error) { return nil, t.s.sleep(ctx, d) })
	return err
}

// runHosts runs the bodies of a fan-out of t, or of one batch of it, and
// records how each host ended. A resumed run that finds that record starts
// the hosts that were started and stops none: at another speed, a failure
// policy would stop other ones, and the course would go another way.
func (t *Task) runHosts(ctx context.Context, base string, hosts []*fleet.Host, body Body, limit int, failFast bool, allowed int) ([]Outcome, int, error) {
	call := Call{Op: "fan-out", Codec: endings{}}
	switch t.s.dur.State(t.Next()) {
	case durability.StepBeyond:
		out := make([]Outcome, len(hosts))
		for i, h := range hosts {
			out[i] = Outcome{Task: base + "/" + h.Name, Host: h, State: StateSkipped}
		}
		return out, 0, fmt.Errorf("task %s: %w", base, ErrStopped)
	case durability.StepNew:
		out, failed := t.s.runHosts(ctx, base, hosts, body, limit, failFast, allowed)
		if t.s.hard.Err() != nil {
			// not an end to record: the callers report the cancelled context
			return out, failed, nil
		}
		_, err := t.Record(ctx, call, func(context.Context) (any, error) {
			ended := make([]State, len(out))
			for i, o := range out {
				ended[i] = o.State
			}
			return ended, nil
		})
		return out, failed, err
	}
	v, err := t.Record(ctx, call, nil)
	if err != nil {
		return nil, 0, err
	}
	ended := v.([]State)
	if len(ended) != len(hosts) {
		return nil, 0, fmt.Errorf("task %s: %d hosts, and %d recorded", base, len(hosts), len(ended))
	}
	var again []*fleet.Host
	for i, h := range hosts {
		if ended[i] != StateSkipped {
			again = append(again, h)
		}
	}
	ran, failed := t.s.runHosts(ctx, base, again, body, limit, false, 0)
	out := make([]Outcome, len(hosts))
	for i, h := range hosts {
		if ended[i] == StateSkipped {
			out[i] = Outcome{Task: base + "/" + h.Name, Host: h, State: StateSkipped}
			continue
		}
		out[i], ran = ran[0], ran[1:]
		if ended[i] == StateCancelled && out[i].State != StateCancelled {
			// it was stopped between two steps, which leaves no record of its own
			if out[i].State == StateFailed {
				failed--
			}
			out[i] = Outcome{Task: out[i].Task, Host: h, State: StateCancelled, Err: fmt.Errorf("task %s: %w", out[i].Task, ErrStopped)}
		}
	}
	return out, failed, nil
}

// endings records how the hosts of a fan-out ended, in its order.
type endings struct{}

func (endings) Encode(v any) ([]byte, error) { return json.Marshal(v) }

// Decode reads the states of the branches that a run recorded.
func (endings) Decode(b []byte) (any, error) {
	var v []State
	err := json.Unmarshal(b, &v)
	return v, err
}

// runHosts runs body for each host under base; failFast cancels the rest on
// the first failure beyond allowed. Outcomes are in the order of hosts.
func (s *Scheduler) runHosts(ctx context.Context, base string, hosts []*fleet.Host, body Body, limit int, failFast bool, allowed int) ([]Outcome, int) {
	out := make([]Outcome, len(hosts))
	fctx, stop := context.WithCancelCause(ctx)
	defer stop(nil)
	var (
		mu     sync.Mutex
		failed int
		wg     sync.WaitGroup
		slots  chan struct{}
	)
	if limit > 0 {
		slots = make(chan struct{}, limit)
	}
	for i, h := range hosts {
		id := base + "/" + h.Name
		out[i] = Outcome{Task: id, Host: h, State: StateSkipped}
		if slots != nil {
			select {
			case slots <- struct{}{}:
			case <-fctx.Done():
				continue
			}
		}
		if fctx.Err() != nil {
			if slots != nil {
				<-slots
			}
			continue
		}
		ct := s.newTask(id, base)
		wg.Add(1)
		go func() {
			defer wg.Done()
			v, err := s.runTask(fctx, ct, map[string]any{"host": h.Name}, true, func(c context.Context) (any, error) {
				return body(c, ct, h)
			})
			out[i].Value, out[i].Err, out[i].State = v, err, stateOf(err)
			mu.Lock()
			if out[i].State == StateFailed {
				failed++
				if failFast && failed > allowed {
					stop(ErrStopped)
				}
			}
			mu.Unlock()
			if slots != nil {
				<-slots
			}
		}()
	}
	wg.Wait()
	return out, failed
}

// SerialPolicy is the failure policy of serial.
type SerialPolicy struct {
	// Batch sizes, the last repeating; none is one batch of every host.
	Batch []fleet.Size
	// MaxFail applies to each batch and to the hosts so far: a breach of
	// either stops further batches.
	MaxFail Threshold
	// Pause waits between batches.
	Pause time.Duration
}

// Serial splits hosts into batches and runs them one after another, the hosts
// of a batch in parallel. A breach of MaxFail ends it after the current
// batch, with the later hosts skipped and a *FailError.
func (t *Task) Serial(ctx context.Context, site string, hosts fleet.HostSet, body Body, p SerialPolicy) (Fanout, error) {
	base, err := t.child("serial", site)
	if err != nil {
		return Fanout{}, err
	}
	batches, err := hosts.Batches(p.Batch...)
	if err != nil {
		return Fanout{}, fmt.Errorf("task %s: %w", base, err)
	}
	total, err := p.MaxFail.Allowed(hosts.Len())
	if err != nil {
		return Fanout{}, fmt.Errorf("task %s: %w", base, err)
	}
	if p.Pause < 0 {
		return Fanout{}, fmt.Errorf("task %s: invalid pause %s", base, p.Pause)
	}
	var f Fanout
	attrs := map[string]any{"site": site, "hosts": hosts.Len(), "batches": len(batches), "max_fail": total, "pause": p.Pause.String()}
	_, err = t.s.runTask(ctx, t.s.newTask(base, t.id), attrs, false, func(c context.Context) (any, error) {
		out := make([]Outcome, 0, hosts.Len())
		skip := func(from int) {
			for _, b := range batches[from:] {
				for _, h := range b.Hosts() {
					out = append(out, Outcome{Task: base + "/" + h.Name, Host: h, State: StateSkipped})
				}
			}
			f = Fanout{outcomes: out}
		}
		failed := 0
		for i, b := range batches {
			if i > 0 && p.Pause > 0 {
				if err := t.Sleep(c, p.Pause); err != nil {
					skip(i)
					return nil, fmt.Errorf("task %s: pause before batch %d: %w", base, i+1, err)
				}
			}
			if c.Err() != nil {
				skip(i)
				return nil, fmt.Errorf("task %s: %w", base, context.Cause(c))
			}
			res, n, err := t.runHosts(c, base, b.Hosts(), body, 0, false, 0)
			out = append(out, res...)
			failed += n
			if err != nil {
				skip(i + 1)
				return nil, err
			}
			perBatch, _ := p.MaxFail.Allowed(b.Len()) // valid: checked above
			if n > perBatch || failed > total {
				skip(i + 1)
				return nil, &FailError{TaskID: base, Batch: i + 1, Failed: failed, Allowed: total, Total: hosts.Len(), Errs: failures(out)}
			}
		}
		f = Fanout{outcomes: out}
		if c.Err() != nil {
			return nil, fmt.Errorf("task %s: %w", base, context.Cause(c))
		}
		return nil, nil
	})
	return f, err
}

// Future is a task started by Spawn. It must be joined by the task that
// spawned it.
type Future struct {
	owner  *Task
	done   chan struct{}
	out    Outcome
	joined bool
}

// ID is the spawned task's ID.
func (f *Future) ID() string { return f.out.Task }

// Spawn starts fn as a new task, concurrently with the caller.
func (t *Task) Spawn(ctx context.Context, site string, fn Func) (*Future, error) {
	id, err := t.child("spawn", site)
	if err != nil {
		return nil, err
	}
	// a step, so that a resumed task which never got here does not start it
	if _, err := t.Record(ctx, Call{Op: "spawn", Site: site}, func(context.Context) (any, error) { return nil, nil }); err != nil {
		return nil, err
	}
	ct := t.s.newTask(id, t.id)
	f := &Future{owner: t, done: make(chan struct{}), out: Outcome{Task: id}}
	t.futures = append(t.futures, f)
	go func() {
		v, err := t.s.runTask(ctx, ct, map[string]any{"site": site}, true, func(c context.Context) (any, error) {
			return fn(c, ct)
		})
		f.out.Value, f.out.Err, f.out.State = v, err, stateOf(err)
		close(f.done)
	}()
	return f, nil
}

// Join waits for every future and returns their outcomes in the order given.
// If more failed than maxFail allows, the error is a *FailError.
func (t *Task) Join(futures []*Future, maxFail Threshold) ([]Outcome, error) {
	allowed, err := maxFail.Allowed(len(futures))
	if err != nil {
		return nil, fmt.Errorf("task %s: join: %w", t.id, err)
	}
	for _, f := range futures {
		switch {
		case f == nil:
			return nil, fmt.Errorf("task %s: join: no future", t.id)
		case f.owner != t:
			return nil, fmt.Errorf("task %s: join: future %s belongs to task %s", t.id, f.out.Task, f.owner.id)
		}
	}
	out := make([]Outcome, len(futures))
	for i, f := range futures {
		f.joined = true
		<-f.done
		out[i] = f.out
	}
	if errs := failures(out); len(errs) > allowed {
		return out, &FailError{TaskID: t.id + "/join", Failed: len(errs), Allowed: allowed, Total: len(out), Errs: errs}
	}
	return out, nil
}
