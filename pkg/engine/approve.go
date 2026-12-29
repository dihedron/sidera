package engine

import (
	"context"
	"errors"
	"sync"
	"time"

	"github.com/dihedron/sidera/internal/lang"
	"github.com/dihedron/sidera/internal/redact"
)

// Question is what a course asks a person with approve, its secrets masked.
type Question struct {
	// Step names the question within its run, also when the run is resumed.
	Step    string
	Message string
	// SecondPerson wants another person than the one who asked for the run: see
	// Answer.Second.
	SecondPerson bool
	Asked, Until time.Time
}

// Answer is what a person says to a Question.
type Answer struct {
	Yes         bool
	By, Comment string
	// Step is the question that Resume.Answer is for; Run.Approve leaves it.
	Step string
	// At is when it was given; now, if zero. One after Question.Until is none.
	At time.Time
	// Second says that By is not who asked for the run, which the program has
	// to know. Without it, a question with SecondPerson fails.
	Second bool
}

// ErrNoAnswer is what Run.Approve returns when nobody can answer now.
var ErrNoAnswer = errors.New("nobody can answer now, and without a database (state in sidera.yaml) the run cannot wait")

// ErrNotWaiting refuses an answer for a run that asks nothing.
var ErrNotWaiting = errors.New("the run does not wait for an answer")

// errWaiting ends a run that waits for its answer without a process.
var errWaiting = errors.New("the run waits for an answer")

// approver answers the questions of the course: with the answer that a resumed
// run brings, then with what the program says. If neither has one, and the
// run is recorded, leave ends the run before the answer is, so that a resumed
// run asks again.
func (r *running) approver(red *redact.Redactor, recorded bool, leave context.CancelCauseFunc) func(context.Context, lang.Question) (lang.Answer, error) {
	return func(ctx context.Context, asked lang.Question) (lang.Answer, error) {
		q := Question{Step: asked.Step, Message: red.String(asked.Message), SecondPerson: asked.SecondPerson, Asked: asked.Asked, Until: asked.Until}
		if a := r.answer; a != nil && a.Step == q.Step {
			return a.plain(), nil
		}
		if err := ctx.Err(); err != nil {
			return lang.Answer{}, err
		}
		a, err := Answer{}, ErrNoAnswer
		if r.spec.Approve != nil {
			r.left.hold()
			a, err = r.spec.Approve(ctx, q)
			r.left.run()
		}
		if errors.Is(err, ErrNoAnswer) && recorded && ctx.Err() == nil {
			r.waiting = &q
			leave(errWaiting)
		}
		return a.plain(), err
	}
}

// plain is the answer as the language takes it.
func (a Answer) plain() lang.Answer {
	return lang.Answer{Yes: a.Yes, By: a.By, Comment: a.Comment, At: a.At, Second: a.Second}
}

// allowance is the time that a run may take, which stands still while a
// person thinks about an answer. A context with a deadline cannot do that.
type allowance struct {
	over func() // called once the time is used up

	mu    sync.Mutex
	left  time.Duration
	since time.Time
	timer *time.Timer // nil while it stands still
}

// run lets the time go on.
func (a *allowance) run() {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.timer == nil {
		a.since, a.timer = time.Now(), time.AfterFunc(a.left, a.over)
	}
}

// hold stops the time.
func (a *allowance) hold() {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.timer != nil {
		a.timer.Stop()
		a.left -= time.Since(a.since)
		a.timer = nil
	}
}
