package store

import (
	"encoding/json"
	"testing"

	"github.com/dihedron/sidera/pkg/engine"
)

// The list of voyages has what their courses say of themselves. It has the
// workers read those that nobody has read, once, and after what a person
// waits for.
func TestSummaries(t *testing.T) {
	w := newWorld(t)
	ctx, s, k := t.Context(), w.s, w.worker(t)
	voyages := must[[]Voyage](t)(s.Voyages(ctx, w.account, w.admin))
	summaries := func() string {
		t.Helper()
		return must[map[int64]string](t)(s.Summaries(ctx, w.account, voyages))[w.voyage]
	}
	last := func() *engine.Course {
		t.Helper()
		return must[*engine.Course](t)(s.LastCourse(ctx, w.account, voyages[0]))
	}
	question := func() *Question {
		t.Helper()
		return must[*Question](t)(k.Question(ctx, w.account))
	}
	answer := func(q *Question, course, text string) {
		t.Helper()
		want(t, "answer", k.Answer(ctx, w.account, q, json.RawMessage(course), text), nil)
	}
	if got := summaries(); got != "" || last() != nil {
		t.Errorf("before anybody read it: %q", got)
	}
	if _, err := s.pool.Exec(ctx, `INSERT INTO courses (account, project_id, file, entry, asked_at) VALUES ($1, $2, 'other.star', 'main', clock_timestamp())`, w.account, w.project); err != nil {
		t.Fatal(err)
	}
	q := question()
	if q == nil || q.File != "other.star" {
		t.Fatalf("not the last one that was asked for: %+v", q)
	}
	answer(q, `{}`, "")
	q = question()
	if q == nil || q.File != "main.star" {
		t.Fatalf("%+v", q)
	}

	// what an older version recorded has no summary, and is read again
	answer(q, `{"label": "//main.star"}`, "")
	summaries()
	if q = question(); q == nil {
		t.Fatal("not read again")
	}
	answer(q, `{"summary": "Deploys.", "doc": "Deploys.\n\nAll of it."}`, "")
	if got := summaries(); got != "Deploys." || question() != nil {
		t.Errorf("%q, or it is read again", got)
	}
	if c := last(); c == nil || c.Doc != "Deploys.\n\nAll of it." {
		t.Errorf("%+v", c)
	}

	// neither is one read again and again that says nothing, or cannot be read
	want(t, "ask", second(s.pool.Exec(ctx, `UPDATE courses SET asked_at = clock_timestamp() WHERE account = $1`, w.account)), nil)
	for q := question(); q != nil; q = question() {
		answer(q, `{"summary": "", "doc": ""}`, map[bool]string{true: "it does not parse"}[q.File == "main.star"])
	}
	if got := summaries(); got != "" || question() != nil || last() != nil {
		t.Errorf("a course that cannot be read: %q", got)
	}
}
