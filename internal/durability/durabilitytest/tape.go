// Package durabilitytest has a Durability that records in memory, for tests of
// what a resumed run does.
package durabilitytest

import (
	"context"
	"errors"
	"fmt"
	"sync"

	"github.com/dihedron/sidera/internal/durability"
)

// ErrCut is the cause of a run that a Tape cut.
var ErrCut = errors.New("the tape was cut")

type entry struct {
	name    string
	outcome []byte
}

// Tape records a run. Run again on it, a course finds what was recorded.
type Tape struct {
	// Cut, if positive, ends the run when as many steps have been recorded;
	// nothing is recorded afterwards, as after a crash.
	Cut int

	mu       sync.Mutex
	steps    map[durability.StepKey]entry
	ended    map[string]bool // tasks that ended, main among them
	recorded int             // in this run
	replayed int             // in this run
	bad      error
	run      context.Context
	cancel   context.CancelCauseFunc
}

// New returns an empty Tape.
func New(cut int) *Tape {
	return &Tape{Cut: cut, steps: map[durability.StepKey]entry{}, ended: map[string]bool{}}
}

// Run runs main and records it.
func (t *Tape) Run(ctx context.Context, _ durability.RunSpec, main func(context.Context) (durability.Value, error)) (durability.Value, error) {
	t.run, t.cancel = context.WithCancelCause(ctx)
	defer t.cancel(nil)
	t.recorded, t.replayed = 0, 0
	v, err := main(t.run)
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.bad != nil {
		return nil, t.bad
	}
	if c := context.Cause(t.run); c != nil {
		// main may report a failure that came first
		return nil, errors.Join(c, err)
	}
	return v, err
}

// Task runs body.
func (t *Tape) Task(ctx context.Context, id string, body func(context.Context) (durability.Value, error)) (durability.Value, error) {
	v, err := body(ctx)
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.run.Err() == nil {
		t.ended[id] = true
	}
	return v, err
}

// State tells whether key is on the tape.
func (t *Tape) State(key durability.StepKey) durability.StepState {
	t.mu.Lock()
	defer t.mu.Unlock()
	if _, ok := t.steps[key]; ok {
		return durability.StepRecorded
	}
	if t.ended[key.TaskID] {
		return durability.StepBeyond
	}
	return durability.StepNew
}

// Step returns what is on the tape, or calls call and records its outcome.
func (t *Tape) Step(ctx context.Context, s durability.StepSpec, call func(context.Context) (durability.Result, error)) (durability.Result, error) {
	t.mu.Lock()
	e, ok := t.steps[s.Key]
	ended := t.ended[s.Key.TaskID]
	if ok {
		t.replayed++
		if e.name != s.Name+"@"+s.Host {
			t.bad = fmt.Errorf("%s: recorded %s, now %s@%s", s.Key, e.name, s.Name, s.Host)
			t.cancel(t.bad)
		}
	}
	t.mu.Unlock()
	switch {
	case ok:
		v, stepErr, err := s.Decode(e.outcome)
		return v, errors.Join(stepErr, err)
	case ended:
		return nil, durability.ErrEnded
	}
	v, err := call(ctx)
	b, encErr := s.Encode(v, err)
	if encErr != nil {
		return nil, encErr
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.run.Err() == nil {
		t.steps[s.Key] = entry{s.Name + "@" + s.Host, b}
		if t.recorded++; t.recorded == t.Cut {
			t.cancel(ErrCut)
		}
	}
	return v, err
}

// Begin does nothing: a tape has no steps cut short.
func (t *Tape) Begin(durability.StepSpec) error { return nil }

// Name is "tape".
func (t *Tape) Name() string { return "tape" }

// Counts is how many steps the last run recorded, and how many it replayed.
func (t *Tape) Counts() (recorded, replayed int) {
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.recorded, t.replayed
}
