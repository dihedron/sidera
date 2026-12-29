package lang

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/dihedron/sidera/internal/durability"
	"github.com/dihedron/sidera/internal/durability/durabilitytest"
	"github.com/dihedron/sidera/internal/event"
	"github.com/dihedron/sidera/internal/sched"
)

// asks runs an entry function of approve.star.
func asks(t *testing.T, entry string, o RunOptions) (string, *world, *recEvents, error) {
	t.Helper()
	w := &world{calls: map[string]int{}}
	reg, err := NewRegistry(w)
	if err != nil {
		t.Fatal(err)
	}
	o.Fleet = testInv(t)
	v, ev, err := course(t, runCase{files: courseFiles(testFile("approve.star")), entry: entry, loader: LoaderOptions{Ops: reg.Ops}, opts: o})
	if err != nil {
		return "", w, ev, err
	}
	return v.String(), w, ev, nil
}

// says answers every question with a.
func says(a Answer) func(context.Context, Question) (Answer, error) {
	return func(context.Context, Question) (Answer, error) { return a, nil }
}

func TestApprove(t *testing.T) {
	late := time.Now().Add(25 * time.Hour)
	for name, c := range map[string]struct {
		entry     string
		approve   func(context.Context, Question) (Answer, error)
		want, err string
	}{
		"yes":                  {"after_join", says(Answer{Yes: true, By: "ann"}), `"ann"`, ""},
		"no":                   {"caught", says(Answer{By: "ann", Comment: "not today"}), `[False, "approval_refused", "approve", "approve: refused by ann: not today"]`, ""},
		"no, without a word":   {"after_join", says(Answer{By: "ann"}), "", "refused by ann"},
		"too late":             {"caught", says(Answer{Yes: true, By: "ann", At: late}), `"approval_timeout"`, ""},
		"nobody can answer":    {"after_join", nil, "", "nobody can answer"},
		"the answer fails":     {"after_join", func(context.Context, Question) (Answer, error) { return Answer{}, errors.New("no line") }, "", "no line"},
		"a second person":      {"second", says(Answer{Yes: true, By: "bob", Second: true}), `"bob"`, ""},
		"perhaps not a second": {"second", says(Answer{Yes: true, By: "ann"}), "", "another person"},
		"in parallel":          {"in_parallel", says(Answer{Yes: true}), "", "not in the main one"},
		"in spawn":             {"in_spawn", says(Answer{Yes: true}), "", "not in the main one"},
		"before join":          {"before_join", says(Answer{Yes: true}), "", "before join"},
		"a message too long":   {"too_long", says(Answer{Yes: true}), "", "1001 characters"},
		"no message":           {"empty", says(Answer{Yes: true}), "", "0 characters"},
		"a timeout too short":  {"too_short", says(Answer{Yes: true}), "", "want one minute at least"},
		"a timeout too long":   {"too_late", says(Answer{Yes: true}), "", "at most 720h"},
	} {
		t.Run(name, func(t *testing.T) {
			got, _, _, err := asks(t, c.entry, RunOptions{Approve: c.approve})
			if c.err != "" {
				wantErr(t, err, c.err)
				return
			}
			if err != nil || !strings.Contains(got, c.want) {
				t.Errorf("got %s, %v; want %s", got, err, c.want)
			}
		})
	}
}

// A simulation asks nobody, shows the question and does not know the answer.
func TestApproveSimulated(t *testing.T) {
	nobody := func(context.Context, Question) (Answer, error) {
		t.Error("a simulation asked")
		return Answer{}, nil
	}
	got, _, ev, err := asks(t, "unknown_question", RunOptions{Mode: "check", Approve: nobody})
	if err != nil || got != "False" {
		t.Fatalf("got %s, %v", got, err)
	}
	ends := ev.of(event.OpEnd)
	if len(ends) != 2 || ends[0].Attrs["reason"] != "would_ask" || ends[0].Attrs["name"] != "first?" || ends[1].Attrs["name"] != "so says ⟨unknown: approve().out.by⟩: go on?" {
		t.Errorf("events %+v", ends)
	}
	if _, _, _, err := asks(t, "in_parallel", RunOptions{Mode: "check"}); err == nil {
		t.Error("a simulation lets a question pass that a run refuses")
	}
}

// A run that ends to wait asks the same question when it is resumed, with the
// time that is left, and does nothing twice. A run that has its answer asks
// no more.
func TestApproveResumed(t *testing.T) {
	leave := errors.New("it waits")
	tape := durabilitytest.New(0)
	var asked []Question
	part := func(answer *Answer) (string, *world, *recEvents, error) {
		ctx, end := context.WithCancelCause(t.Context())
		defer end(nil)
		o := RunOptions{Sched: sched.Options{Durability: boundTape{tape, ctx}}, Approve: func(_ context.Context, q Question) (Answer, error) {
			asked = append(asked, q)
			if answer == nil {
				end(leave)
				return Answer{}, leave
			}
			return *answer, nil
		}}
		return asks(t, "main", o)
	}
	for range 2 {
		_, w, ev, err := part(nil)
		if !errors.Is(err, leave) || w.calls["main t.on"] != 0 {
			t.Fatalf("%v, calls %v", err, w.calls)
		}
		if ends := ev.of(event.OpEnd); len(ends) != 1 {
			t.Errorf("a question without an answer has an end: %+v", ends)
		}
	}
	yes := &Answer{Yes: true, By: "ann", Comment: "fine"}
	got, w, _, err := part(yes)
	if err != nil || got != `["ann", "fine"]` || w.calls["main t.all"] != 0 || w.calls["main t.on"] != 1 {
		t.Fatalf("got %s, %v, calls %v", got, err, w.calls)
	}
	if len(asked) != 3 || asked[0] != asked[1] || asked[1] != asked[2] || asked[0].Step != "main:1" || asked[0].Until.Sub(asked[0].Asked) != time.Hour {
		t.Errorf("asked %+v", asked)
	}
	got, w, ev, err := part(nil)
	if err != nil || got != `["ann", "fine"]` || len(asked) != 3 || len(w.calls) != 0 {
		t.Errorf("replayed: got %s, %v, asked %d times, calls %v", got, err, len(asked), w.calls)
	}
	if ends := ev.of(event.OpEnd); len(ends) != 3 || ends[1].Attrs["replayed"] != true || ends[1].Attrs["op"] != "approve" {
		t.Errorf("replayed: %+v", ends)
	}
}

// boundTape ends a tape's run with ctx too.
type boundTape struct {
	*durabilitytest.Tape
	ctx context.Context
}

func (w boundTape) Run(_ context.Context, s durability.RunSpec, main func(context.Context) (durability.Value, error)) (durability.Value, error) {
	return w.Tape.Run(w.ctx, s, main)
}
