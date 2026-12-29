package worker

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/dihedron/sidera/internal/durability/dbos/dbostest"
	"github.com/dihedron/sidera/internal/serve/store"
	"github.com/jackc/pgx/v5"
)

// asking is a world with a voyage that asks a person between two requests,
// each of which waits until the test lets it go on.
type asking struct {
	*world
	reach, let chan string
}

func newAsking(t *testing.T) *asking {
	t.Helper()
	w := &asking{newWorld(t), make(chan string, 10), make(chan string)}
	server := httptest.NewServer(http.HandlerFunc(func(rw http.ResponseWriter, r *http.Request) {
		w.reach <- r.URL.Path
		select {
		case <-w.let:
			_, _ = io.WriteString(rw, "ok")
		case <-r.Context().Done():
		}
	}))
	t.Cleanup(server.Close)
	v, err := w.s.VoyageOf(t.Context(), w.account, w.admin, w.voyage)
	w.do(err)
	w.voyage, err = w.s.AddVoyage(t.Context(), w.account, w.admin, store.Voyage{Name: "ask", Project: v.Project, File: "ask.star", Fleet: v.Fleet, Params: map[string]string{"url": server.URL}})
	w.do(err)
	return w
}

// at waits until a run asks for a path, which is the next that any asks for.
func (w *asking) at(path string) {
	w.t.Helper()
	select {
	case got := <-w.reach:
		if got != path {
			w.t.Fatalf("a run asks for %s, want %s", got, path)
		}
	case <-time.After(20 * time.Second):
		w.t.Fatalf("no run asks for %s", path)
	}
}

func (w *asking) pass(path string) {
	w.t.Helper()
	w.at(path)
	w.let <- path
}

func (w *asking) answered(r *store.Run, yes bool) {
	w.t.Helper()
	w.do(w.s.Answer(w.t.Context(), w.account, w.admin, r.ID, r.Question.Step, yes, "fine"))
}

func (w *asking) returned(id int64, want string) {
	w.t.Helper()
	w.until(id, store.Succeeded)
	if _, out, err := w.s.Outcome(w.t.Context(), w.account, w.admin, id); err != nil || !strings.Contains(string(out), want) {
		w.t.Errorf("it returned %s, want %s: %v", out, want, err)
	}
}

func TestQuestion(t *testing.T) {
	for name, c := range map[string]struct {
		yes  bool
		want string
	}{"yes": {true, "admin: fine"}, "no": {false, "approval_refused: "}} {
		t.Run(name, func(t *testing.T) {
			w := newAsking(t)
			stop := w.work()
			id := w.ask(store.Apply, nil)
			w.pass("/before")
			r := w.until(id, store.Waiting)
			if m := r.Question.Message; strings.Contains(m, "a-long-secret-token") || !strings.Contains(m, "go on") || r.Question.SecondPerson {
				t.Errorf("%+v", r.Question)
			}
			if e := w.types(id)[1]; e[len(e)-1] != "run.end" {
				t.Errorf("%v", e)
			}
			// another worker, which has none of the files of the first
			stop()
			w.o.Dir = t.TempDir()
			w.work()
			w.answered(r, c.yes)
			if c.yes {
				w.pass("/after")
			}
			w.returned(id, c.want)
		})
	}
}

// A simulation does not wait for anybody.
func TestQuestionSimulated(t *testing.T) {
	w := newAsking(t)
	w.work()
	id := w.ask(store.Simulate, nil)
	w.pass("/before")
	w.pass("/after")
	w.until(id, store.Succeeded)
}

// Workers that are lost before the question is known, while it is open, and
// after the answer: the person is asked once, and nothing is done twice.
func TestQuestionAndLostWorkers(t *testing.T) {
	w := newAsking(t)
	stop := w.work()
	id := w.ask(store.Apply, nil)
	w.at("/before")
	db, err := pgx.Connect(t.Context(), dbostest.Shared(t).URL())
	w.do(err)
	defer func() { _ = db.Close(context.Background()) }()
	tx, err := db.Begin(t.Context())
	w.do(err)
	// nobody can change the run, so that its worker cannot say that it waits; it
	// can still write events, which share the lock
	_, err = tx.Exec(t.Context(), `SELECT 1 FROM sidera_serve.runs WHERE account = $1 AND id = $2 FOR SHARE`, w.account, id)
	w.do(err)
	w.let <- ""
	pool := dbostest.Shared(t)
	var waits bool
	w.do(waitFor(func() bool {
		other, err := pgx.Connect(t.Context(), pool.URL())
		w.do(err)
		defer func() { _ = other.Close(context.Background()) }()
		w.do(other.QueryRow(t.Context(), `SELECT EXISTS (SELECT 1 FROM pg_stat_activity WHERE wait_event_type = 'Lock' AND query LIKE '%question = $3%')`).Scan(&waits))
		return waits
	}))
	pool.SQL(t, "SELECT pg_terminate_backend(l.pid) FROM pg_locks l JOIN sidera_serve.runs r ON l.locktype = 'advisory' AND ((l.classid::bigint << 32) | l.objid::bigint) = r.worker WHERE r.account = '"+w.account+"'")
	w.do(tx.Rollback(t.Context()))

	r := w.until(id, store.Waiting)
	stop()
	stop = w.work()
	if again := w.until(id, store.Waiting); *again.Question != *r.Question {
		t.Errorf("%+v, want %+v", again.Question, r.Question)
	}
	w.answered(r, true)
	w.at("/after")
	stop()
	w.work()
	w.pass("/after")
	w.returned(id, "admin: fine")
	events, err := w.s.Events(t.Context(), w.account, w.admin, id, 0, 0, 1000)
	w.do(err)
	answers := 0
	for _, e := range events {
		if text := string(e.Event); strings.Contains(text, `"type":"op.end"`) && strings.Contains(text, `"question"`) {
			answers++
		}
	}
	if answers != 1 {
		t.Errorf("%d answers", answers)
	}
}
