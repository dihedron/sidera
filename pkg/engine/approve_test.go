package engine

import (
	"bytes"
	"context"
	"errors"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/dihedron/sidera/internal/durability/dbos"
	"github.com/dihedron/sidera/internal/durability/dbos/dbostest"
)

// A program answers while the run waits, whose own time stands still.
func TestApprove(t *testing.T) {
	p := open(t)
	run := Run{File: filepath.Join(p.Root(), "ask.star"), Params: map[string]string{"who": "you"}, Timeout: 2 * time.Second}
	run.Approve = func(_ context.Context, q Question) (Answer, error) {
		if q.Step == "main:1" {
			if q.Message != "greet you?" || q.Until.Sub(q.Asked) != time.Hour {
				t.Errorf("asked %+v", q)
			}
			time.Sleep(3 * time.Second)
		}
		return Answer{Yes: true, By: "ann", Comment: "fine"}, nil
	}
	if r, err := p.Run(t.Context(), run); err != nil || r.Value != "ann: fine, ann" || r.Waiting != nil {
		t.Errorf("%+v, %v", r, err)
	}
	for name, approve := range map[string]func(context.Context, Question) (Answer, error){
		"without a function": nil,
		"without an answer":  func(context.Context, Question) (Answer, error) { return Answer{}, ErrNoAnswer },
	} {
		run.Approve = approve
		if r, err := p.Run(t.Context(), run); kindOf(err) != Failed || !strings.Contains(err.Error(), "nobody can answer now") || r.Waiting != nil {
			t.Errorf("%s: %+v, %v", name, r, err)
		}
	}
	run.Mode = Simulate
	if r, err := p.Run(t.Context(), run); err != nil || r.Changed != 0 {
		t.Errorf("a simulation: %+v, %v", r, err)
	}
}

// The time that a run may take still ends it.
func TestAllowance(t *testing.T) {
	over := make(chan struct{})
	a := &allowance{left: 30 * time.Millisecond, over: func() { close(over) }}
	a.run()
	a.hold()
	select {
	case <-over:
		t.Fatal("it goes on while it is held")
	case <-time.After(100 * time.Millisecond):
	}
	a.run()
	a.run()
	<-over
}

// A recorded run ends to wait, asks again while there is no answer, and goes
// on with one, which is only for the question that it was given to.
func TestApproveLater(t *testing.T) {
	p := open(t)
	p, err := Open(p.Root(), Options{State: dbostest.Shared(t).URL(), StateKey: bytes.Repeat([]byte{7}, dbos.KeySize)})
	if err != nil {
		t.Fatal(err)
	}
	start := func(entry string) string {
		t.Helper()
		r, err := p.Run(t.Context(), Run{File: filepath.Join(p.Root(), "ask.star"), Entry: entry})
		if kindOf(err) != Interrupted || r.Waiting == nil || !strings.Contains(err.Error(), "waits for an answer") {
			t.Fatalf("%+v, %v", r, err)
		}
		return r.RunID
	}
	id := start("main")
	resume := func(a *Answer) (*Result, error) { return p.Resume(t.Context(), Resume{RunID: id, Answer: a}) }
	r, err := resume(nil)
	if kindOf(err) != Interrupted || r.Waiting == nil || r.Waiting.Step != "main:1" || r.Waiting.Message != "greet x?" {
		t.Fatalf("asked again: %+v, %v", r, err)
	}
	first := &Answer{Yes: true, By: "ann", Comment: "fine", Step: "main:1"}
	for range 2 { // the second time the run is past it, as after a crash
		if r, err = resume(first); kindOf(err) != Interrupted || r.Waiting == nil || r.Waiting.Message != "and again?" {
			t.Fatalf("the second question: %+v, %v", r, err)
		}
	}
	if r, err = resume(&Answer{Yes: true, By: "bob"}); err != nil || r.Value != "ann: fine, bob" {
		t.Errorf("%+v, %v", r, err)
	}

	for name, c := range map[string]struct {
		entry string
		a     Answer
		want  string
	}{
		"no":              {"main", Answer{By: "ann", Comment: "not today"}, "refused by ann: not today"},
		"after the time":  {"main", Answer{Yes: true, By: "ann", At: time.Now().Add(2 * time.Hour)}, "nobody answered"},
		"no other person": {"second", Answer{Yes: true, By: "ann"}, "another person"},
	} {
		id = start(c.entry)
		if r, err := resume(&c.a); kindOf(err) != Failed || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%s: %+v, %v", name, r, err)
		}
	}
}

// Nobody answers a run that asks nothing.
func TestAnswerNotAsked(t *testing.T) {
	p := open(t)
	p, err := Open(p.Root(), Options{State: dbostest.Shared(t).URL(), StateKey: bytes.Repeat([]byte{7}, dbos.KeySize)})
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	r, err := p.Run(ctx, Run{File: filepath.Join(p.Root(), "ask.star"), Events: func(_ context.Context, e Event) error {
		if e.Type == OpEnd {
			cancel()
		}
		return nil
	}})
	if kindOf(err) != Interrupted {
		t.Fatalf("%+v, %v", r, err)
	}
	if r.Waiting != nil {
		t.Skip("the run came to its question before it was stopped")
	}
	if _, err := p.Resume(t.Context(), Resume{RunID: r.RunID, Answer: &Answer{Yes: true}}); !errors.Is(err, ErrNotWaiting) {
		t.Errorf("an answer to nothing: %v", err)
	}
}
