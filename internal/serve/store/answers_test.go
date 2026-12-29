package store

import (
	"errors"
	"strings"
	"testing"
	"time"
)

// asking is a world with a run of the administrator that waits.
type asking struct {
	*world
	t   *testing.T
	run int64
}

func newAsking(t *testing.T) *asking {
	t.Helper()
	w := &asking{world: newWorld(t), t: t}
	w.run = must[int64](t)(w.s.Ask(t.Context(), w.account, w.admin, w.voyage, Apply, nil))
	w.asks("s1", false, time.Hour)
	return w
}

// asks has the worker take the run, which then waits with a question.
func (w *asking) asks(step string, second bool, long time.Duration) {
	w.t.Helper()
	if j := w.take(); j == nil || j.ID != w.run {
		w.t.Fatalf("the run is not in the queue: %+v", j)
	}
	q := RunQuestion{Step: step, Message: "go on\x00?", SecondPerson: second, Asked: time.Now(), Until: time.Now().Add(long)}
	want(w.t, "wait", w.worker(w.t).Wait(w.t.Context(), w.account, w.run, q, 3, nil), nil)
}

func (w *asking) take() *Job {
	w.t.Helper()
	return must[*Job](w.t)(w.worker(w.t).Take(w.t.Context(), w.account))
}

func (w *asking) now() *Run {
	w.t.Helper()
	return must[*Run](w.t)(w.s.Run(w.t.Context(), w.account, w.admin, w.run))
}

func (w *asking) answer(by Actor, step string, yes bool) error {
	return w.s.Answer(w.t.Context(), w.account, by, w.run, step, yes, " looks good ")
}

func (w *asking) last() Entry {
	w.t.Helper()
	return must[[]Entry](w.t)(w.s.Audit(w.t.Context(), w.account, w.admin, 0, 1))[0]
}

func TestAnswer(t *testing.T) {
	w := newAsking(t)
	ctx, s := t.Context(), w.s
	r := w.now()
	if r.State != Waiting || r.Over() || r.EndedAt != nil || r.Changed != 3 || r.Question == nil || r.Question.Message != "go on\uFFFD?" || r.Reply != nil {
		t.Fatalf("%+v", r)
	}
	if n := must[int](t)(s.WaitingFor(ctx, w.account, w.admin)); n != 1 {
		t.Errorf("%d wait for the administrator", n)
	}
	if j := w.take(); j != nil {
		t.Errorf("a worker takes a run that waits: %+v", j)
	}
	want(t, "resume", s.Resume(ctx, w.account, w.admin, w.run, false), ErrState)
	want(t, "another question", w.answer(w.admin, "s0", true), ErrNotAsked)
	if err := s.Answer(ctx, w.account, w.admin, w.run, "s1", true, strings.Repeat("é", MaxComment+1)); err == nil {
		t.Error("a comment without an end")
	}
	want(t, "yes", w.answer(w.admin, "s1", true), nil)
	want(t, "twice", w.answer(w.admin, "s1", false), ErrNotAsked)
	for _, text := range []string{"voyage deploy", "s1", "go on", "comment: looks good"} {
		if e := must[[]Entry](t)(s.Audit(ctx, w.account, w.admin, 0, 2))[1]; e.Action != "approve" || e.Actor != "admin" || e.Result != "ok" || !strings.Contains(e.Object, text) {
			t.Errorf("no %q in %+v", text, e)
		}
	}
	j := w.take()
	if j == nil || !j.Resume || j.Rerun || j.Reply == nil || !j.Reply.Yes || j.Reply.By != w.admin.ID || j.Reply.Name != "admin" || j.Reply.Comment != "looks good" || j.Reply.Second || j.Reply.At.IsZero() {
		t.Fatalf("%+v", j)
	}
	want(t, "while it runs", w.answer(w.admin, "s1", false), ErrNotAsked)

	// the next question has no reply yet
	want(t, "wait again", w.worker(t).Wait(ctx, w.account, w.run, RunQuestion{Step: "s2", Until: time.Now().Add(time.Hour)}, 4, nil), nil)
	if r := w.now(); r.Reply != nil || r.Question.Step != "s2" || r.Changed != 4 {
		t.Errorf("%+v", r)
	}
	want(t, "no", w.answer(w.admin, "s2", false), nil)
	if e := w.last(); e.Action != "refuse" {
		t.Errorf("%+v", e)
	}
	if j := w.take(); j.Reply.Yes {
		t.Errorf("%+v", j.Reply)
	}
	want(t, "finish", w.worker(t).Finish(ctx, w.account, w.run, Failed, "", 4, nil), nil)
	want(t, "of a run that ended", w.answer(w.admin, "s2", true), ErrNotAsked)
	if n := must[int](t)(s.WaitingFor(ctx, w.account, w.admin)); n != 0 {
		t.Errorf("%d wait", n)
	}
}

// Who may answer: every role on every object, and no program.
func TestWhoAnswers(t *testing.T) {
	w := newAsking(t)
	ctx, s := t.Context(), w.s
	program := must[int64](t)(s.AddProgram(ctx, w.account, w.admin, "ci"))
	machine := Actor{ID: program, Name: "ci", Source: "test", program: true}
	want(t, "a program with a role", s.Grant(ctx, w.account, w.admin, Subject{User: program}, Operator, Account), nil)
	if w.answer(machine, "s1", true) == nil {
		t.Error("a program answers")
	}
	if may, err := s.CanAnswer(ctx, w.account, machine, w.now()); may || err != nil {
		t.Errorf("a program may answer: %v", err)
	}
	if n := must[int](t)(s.WaitingFor(ctx, w.account, machine)); n != 0 {
		t.Errorf("%d wait for a program", n)
	}
	voyage, project, fleet := Object{Kind: OfVoyage, ID: w.voyage}, Object{Kind: OfProject, ID: w.project}, Object{Kind: OfFleet, ID: w.fleet}
	type held struct {
		role Role
		on   Object
	}
	for _, c := range []struct {
		holds []held
		may   bool
	}{
		{nil, false},
		{[]held{{Viewer, Account}}, false},
		{[]held{{Operator, Account}}, false},
		{[]held{{FleetManager, Account}}, false},
		{[]held{{Approver, Account}}, true},
		{[]held{{Administrator, Account}}, true},
		{[]held{{Approver, voyage}}, true},
		{[]held{{Operator, voyage}}, false},
		{[]held{{Approver, project}}, false}, // which does not show the run
		{[]held{{Approver, project}, {Viewer, fleet}}, true},
		{[]held{{Approver, project}, {Operator, voyage}}, true},
	} {
		for _, h := range c.holds {
			w.grant(t, h.role, h.on)
		}
		if may := must[bool](t)(s.CanAnswer(ctx, w.account, w.bob, w.now())); may != c.may {
			t.Errorf("%v: may answer: %v", c.holds, may)
		}
		if n := must[int](t)(s.WaitingFor(ctx, w.account, w.bob)); (n == 1) != c.may {
			t.Errorf("%v: %d wait", c.holds, n)
		}
		err := w.answer(w.bob, "s1", true)
		if (err == nil) != c.may || err != nil && !errors.Is(err, ErrDenied) && !errors.Is(err, ErrNotFound) {
			t.Errorf("%v: %v", c.holds, err)
		}
		for _, h := range c.holds {
			want(t, "revoke", s.Revoke(ctx, w.account, w.admin, Subject{User: w.bob.ID}, h.role, h.on), nil)
		}
		if c.may { // lost with the role: the run waits again
			if j := w.take(); j != nil {
				t.Errorf("%v: the answer counts: %+v", c.holds, j)
			}
			if r := w.now(); r.State != Waiting || r.Reply != nil || r.Question.Step != "s1" {
				t.Errorf("%v: %+v", c.holds, r)
			}
			if e := w.last(); e.Action != "answer" || e.Actor != "bob" || e.Result != "denied" {
				t.Errorf("%+v", e)
			}
		}
	}
}

// Somebody else than whoever asked for the run, or resumed it.
func TestSecondPerson(t *testing.T) {
	w := newAsking(t)
	ctx, s := t.Context(), w.s
	w.grant(t, Administrator, Account)
	want(t, "yes", w.answer(w.bob, "s1", true), nil)
	w.asks("s2", true, time.Hour)
	want(t, "the asker", w.answer(w.admin, "s2", true), ErrOwnRun)
	want(t, "is denied", ErrOwnRun, ErrDenied)
	if n := must[int](t)(s.WaitingFor(ctx, w.account, w.admin)); n != 0 {
		t.Errorf("%d wait for the asker", n)
	}
	want(t, "another", w.answer(w.bob, "s2", true), nil)
	if j := w.take(); !j.Reply.Second {
		t.Errorf("%+v", j.Reply)
	}
	_, err := w.worker(t).Append(ctx, w.account, w.run, []Event{{3, 1, []byte(`{"type": "op.end", "attrs": {"question": "s2"}}`)}})
	want(t, "the course has the answer", err, nil)
	// who resumes a run asks for it too, and who asked for it before still did
	want(t, "interrupted", w.worker(t).Finish(ctx, w.account, w.run, Interrupted, "", 0, nil), nil)
	want(t, "resume", s.Resume(ctx, w.account, w.bob, w.run, false), nil)
	w.asks("s3", true, time.Hour)
	want(t, "who asked first", w.answer(w.admin, "s3", true), ErrOwnRun)
	want(t, "who resumed it", w.answer(w.bob, "s3", true), ErrOwnRun)
	carol := add(t, s, w.account, w.admin, "carol")
	want(t, "grant", s.Grant(ctx, w.account, w.admin, Subject{User: carol.ID}, Approver, Account), nil)
	want(t, "a third", w.answer(carol, "s3", true), nil)
	want(t, "disable", s.SetDisabled(ctx, w.account, w.admin, carol.ID, true), nil)
	if j := w.take(); j != nil {
		t.Errorf("the answer of somebody who is disabled counts: %+v", j)
	}
}

// Once the course has the answer, it does not matter that its giver lost the
// role.
func TestAnswerUsed(t *testing.T) {
	w := newAsking(t)
	ctx, s := t.Context(), w.s
	w.grant(t, Approver, Account)
	want(t, "yes", w.answer(w.bob, "s1", true), nil)
	_ = w.take()
	_, err := w.worker(t).Append(ctx, w.account, w.run, []Event{{2, 1, []byte(`{"type": "op.end", "attrs": {"question": "s1"}}`)}})
	want(t, "events", err, nil)
	want(t, "interrupted", w.worker(t).Finish(ctx, w.account, w.run, Interrupted, "", 0, nil), nil)
	want(t, "revoke", s.Revoke(ctx, w.account, w.admin, Subject{User: w.bob.ID}, Approver, Account), nil)
	want(t, "resume", s.Resume(ctx, w.account, w.admin, w.run, false), nil)
	if j := w.take(); j == nil || j.Reply == nil {
		t.Errorf("%+v", j)
	}
}

func TestOverdue(t *testing.T) {
	w := newAsking(t)
	ctx := t.Context()
	if n := must[int64](t)(w.worker(t).Overdue(ctx, w.account)); n != 0 {
		t.Errorf("%d are late", n)
	}
	want(t, "yes", w.answer(w.admin, "s1", true), nil)
	w.asks("s2", false, -time.Second)
	want(t, "too late", w.answer(w.admin, "s2", true), ErrNotAsked)
	if n := must[int64](t)(w.worker(t).Overdue(ctx, w.account)); n != 1 {
		t.Errorf("%d are late", n)
	}
	if j := w.take(); j == nil || !j.Resume || j.Reply != nil {
		t.Errorf("%+v", j)
	}
}

func TestCancelWaiting(t *testing.T) {
	w := newAsking(t)
	ctx, s := t.Context(), w.s
	want(t, "cancel", s.Cancel(ctx, w.account, w.admin, w.run), nil)
	if r := w.now(); r.State != Aborted || r.EndedAt == nil {
		t.Errorf("%+v", r)
	}
	want(t, "too late", w.answer(w.admin, "s1", true), ErrNotAsked)

	// cancelled while the question is on its way
	w.run = must[int64](t)(s.Ask(ctx, w.account, w.admin, w.voyage, Apply, nil))
	_ = w.take()
	want(t, "cancel", s.Cancel(ctx, w.account, w.admin, w.run), nil)
	want(t, "wait", w.worker(t).Wait(ctx, w.account, w.run, RunQuestion{Step: "s1", Until: time.Now().Add(time.Hour)}, 0, nil), nil)
	if r := w.now(); r.State != Interrupted || r.EndedAt == nil || r.Message != "cancelled" {
		t.Errorf("%+v", r)
	}
}

// A run that asks many times is not taken for one that ends its workers, and
// keeps the hosts that it began with.
func TestManyQuestions(t *testing.T) {
	w := newAsking(t)
	ctx, s := t.Context(), w.s
	want(t, "a new host", s.PutHost(ctx, w.account, w.admin, w.fleet, []byte(`{"name": "later"}`)), nil)
	for range maxParts + 1 {
		want(t, "yes", w.answer(w.admin, "s1", true), nil)
		w.asks("s1", false, time.Hour)
	}
	want(t, "yes", w.answer(w.admin, "s1", true), nil)
	j := w.take()
	if strings.Contains(string(j.Hosts), "later") {
		t.Errorf("the fleet changed under the run: %s", j.Hosts)
	}
	w.w.Close()
	w.w = must[*Worker](t)(s.Worker(ctx))
	recovered(t, w.w, w.account)
	if j := w.take(); j == nil || j.ID != w.run {
		t.Fatalf("%+v", j)
	}
	want(t, "finish", w.w.Finish(ctx, w.account, w.run, Succeeded, "", 0, nil), nil)
	_ = must[int64](t)(s.Ask(ctx, w.account, w.admin, w.voyage, Apply, nil))
	if j := w.take(); !strings.Contains(string(j.Hosts), "later") {
		t.Errorf("another run has old hosts: %s", j.Hosts)
	}
}
