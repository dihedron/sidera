// Package durability is the one interface through which the scheduler and the
// operation layer reach durable execution (spec §12). Direct keeps no state:
// every function is called as it comes. internal/durability/dbos records runs
// in PostgreSQL.
package durability

import (
	"context"
	"errors"
	"fmt"
)

// Value is what a run or a task returns. It is opaque here: the language
// runtime gives it its type.
type Value = any

// Result is what an operation call returns. It is opaque here: the operation
// layer gives it its type.
type Result = any

// RunSpec identifies a run to the durability layer.
type RunSpec struct {
	RunID string
	// Check runs change nothing and are never durable.
	Check bool
}

// StepKey identifies an operation call within a run: the task that made it
// and the position of the call within that task, counted from 0. It does not
// depend on goroutine scheduling, so a replay finds the same keys.
type StepKey struct {
	TaskID   string
	Position int
}

func (k StepKey) String() string { return fmt.Sprintf("%s:%d", k.TaskID, k.Position) }

// StepSpec is a step: something a task does once, whose outcome a store may
// record.
type StepSpec struct {
	Key StepKey
	// Name says what the step does; Host is the target's name, if any, and
	// Site the place in the course. A store shows them.
	Name, Host, Site string
	// Found: a call that was cut short can find what it had begun. Such a step
	// is made again by a resumed run, in the state StepStarted.
	Found bool
	// Encode turns the outcome of a step into bytes; Decode turns them back
	// into the result and the step's own error. Its last error says that the
	// bytes are no outcome.
	Encode func(Result, error) ([]byte, error)
	Decode func([]byte) (r Result, stepErr, err error)
}

// StepState is what a store knows of a step.
type StepState int

// The states of a step.
const (
	// StepNew: nothing is recorded; Step calls its function.
	StepNew StepState = iota
	// StepRecorded: Step returns the recorded outcome and calls nothing.
	StepRecorded
	// StepStarted: its start is recorded and not its outcome, and it can be
	// found again. Step calls its function, which goes on with it or returns
	// ErrInDoubt.
	StepStarted
	// StepBeyond: the task ended before it; Step returns ErrEnded.
	StepBeyond
)

// ErrEnded is what Step returns, on replay, for a step that a task never got
// to: the task ended before it, because a failure policy stopped it.
var ErrEnded = errors.New("the task ended before this step")

// ErrInDoubt is in the error of a step that started before and cannot be found
// again: whether it was done is not known. A store that keeps state ends the
// run as interrupted, and a person decides.
var ErrInDoubt = errors.New("it is not known whether it was done")

// Durability runs a run, its tasks and their steps. An implementation that
// keeps state returns recorded outcomes on replay instead of calling the
// function.
type Durability interface {
	// Run calls main with a context that ends with ctx, or earlier if the
	// store is lost: nothing a cancelled run does is recorded.
	Run(ctx context.Context, run RunSpec, main func(context.Context) (Value, error)) (Value, error)
	Task(ctx context.Context, taskID string, body func(context.Context) (Value, error)) (Value, error)
	Step(ctx context.Context, step StepSpec, call func(context.Context) (Result, error)) (Result, error)
	// Begin is called within the call of a step that must not run twice, right
	// before it acts: a store records it, so that a step cut short is found
	// when the run is resumed. After an error, the step must not act.
	Begin(step StepSpec) error
	// State tells what is recorded of a step, before it is made.
	State(key StepKey) StepState
	// Name is the tier, as the run header and run.start name it.
	Name() string
}

// Direct keeps no state: it calls each function as it comes, and a run that
// stops is run again from the start.
type Direct struct{}

// Run calls main.
func (Direct) Run(ctx context.Context, _ RunSpec, main func(context.Context) (Value, error)) (Value, error) {
	return main(ctx)
}

// Task calls body.
func (Direct) Task(ctx context.Context, _ string, body func(context.Context) (Value, error)) (Value, error) {
	return body(ctx)
}

// Step calls call.
func (Direct) Step(ctx context.Context, _ StepSpec, call func(context.Context) (Result, error)) (Result, error) {
	return call(ctx)
}

// Begin does nothing.
func (Direct) Begin(StepSpec) error { return nil }

// State is always StepNew.
func (Direct) State(StepKey) StepState { return StepNew }

// Name is "none".
func (Direct) Name() string { return "none" }
