package worker

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/dihedron/sidera/internal/durability/dbos"
	"github.com/dihedron/sidera/internal/durability/dbos/dbostest"
	"github.com/dihedron/sidera/internal/plugin"
	"github.com/dihedron/sidera/internal/serve/store"
	"github.com/jackc/pgx/v5"
)

// The test binary is its own child, as sidera is.
func TestMain(m *testing.M) {
	switch os.Getenv("SERVE_TEST_CHILD") {
	case "run":
		if err := Child(os.Stdin, os.Stdout); err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(1)
		}
		os.Exit(0)
	case "die":
		_, _ = fmt.Println(`{"event": {"seq": 1}}`)
		os.Exit(7)
	}
	code := m.Run()
	dbostest.Remove()
	os.Exit(code)
}

var accounts atomic.Int64

// world is a project whose course asks for /one, then for /two, which answers
// once it may.
type world struct {
	t       *testing.T
	s       *store.Store
	account string
	admin   store.Actor
	voyage  int64
	dir     string
	o       Options

	mu    sync.Mutex
	count map[string]int
	two   chan struct{} // closed: /two answers
	asked chan struct{} // /two was asked for
}

func newWorld(t *testing.T) *world {
	t.Helper()
	pg := dbostest.Shared(t)
	t.Setenv("SERVE_TEST_CHILD", "run")
	t.Setenv("SERVE_TOKEN", "a-long-secret-token")
	w := &world{t: t, account: fmt.Sprintf("w%d", accounts.Add(1)), dir: t.TempDir(), count: map[string]int{}, two: make(chan struct{}), asked: make(chan struct{}, 100)}
	server := httptest.NewServer(http.HandlerFunc(w.answer))
	t.Cleanup(server.Close)
	if err := os.CopyFS(w.dir, os.DirFS("testdata")); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(w.dir, "sidera.yaml"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	s, err := store.Open(t.Context(), pg.URL(), "", store.Options{})
	w.do(err)
	t.Cleanup(s.Close)
	w.s, w.admin = s, store.Server()
	project, err := s.AddProject(t.Context(), w.account, w.admin, "ops", w.dir)
	w.do(err)
	fleet, err := s.AddFleet(t.Context(), w.account, w.admin, "web")
	w.do(err)
	for _, h := range []string{"a", "b"} {
		w.do(s.PutHost(t.Context(), w.account, w.admin, fleet, fmt.Appendf(nil, `{"name": %q, "address": "192.0.2.1"}`, h)))
	}
	// the worker checks the rights of a person
	first, err := s.FirstUser(t.Context(), w.account, "admin")
	w.do(err)
	u, err := s.SignIn(t.Context(), w.account, "admin", first, "test")
	w.do(err)
	w.admin = store.Actor{ID: u.ID, Name: u.Name, Source: "test"}
	w.voyage, err = s.AddVoyage(t.Context(), w.account, w.admin, store.Voyage{Name: "deploy", Project: project, File: "main.star", Fleet: fleet, Params: map[string]string{"url": server.URL}})
	w.do(err)
	w.o = Options{
		Store: s, Account: w.account, Command: []string{os.Args[0]}, AtOnce: 2, State: pg.URL(), Key: bytes.Repeat([]byte{7}, 32),
		Log: slog.New(slog.NewTextHandler(t.Output(), nil)), Stderr: t.Output(),
	}
	return w
}

func (w *world) do(err error) {
	w.t.Helper()
	if err != nil {
		w.t.Fatal(err)
	}
}

func (w *world) answer(rw http.ResponseWriter, r *http.Request) {
	w.mu.Lock()
	w.count[r.URL.Path]++
	w.mu.Unlock()
	if r.URL.Path == "/two" {
		w.asked <- struct{}{}
		select {
		case <-w.two:
		case <-r.Context().Done():
			return
		}
	}
	_, _ = io.WriteString(rw, "answer")
}

// work starts a worker; stop waits for its end.
func (w *world) work() (stop func()) {
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		defer close(done)
		if err := Run(ctx, w.o); err != nil {
			w.t.Error(err)
		}
	}()
	stop = func() { cancel(); <-done }
	w.t.Cleanup(stop)
	return stop
}

func (w *world) ask(mode string, params map[string]string) int64 {
	w.t.Helper()
	id, err := w.s.Ask(w.t.Context(), w.account, w.admin, w.voyage, mode, params)
	w.do(err)
	return id
}

// until waits for a run to be in a state.
func (w *world) until(id int64, state string) *store.Run {
	w.t.Helper()
	for end := time.Now().Add(20 * time.Second); ; time.Sleep(50 * time.Millisecond) {
		r, err := w.s.Run(w.t.Context(), w.account, w.admin, id)
		w.do(err)
		if r.State == state {
			return r
		}
		if time.Now().After(end) || r.EndedAt != nil && r.State != store.Interrupted {
			w.t.Fatalf("want %s: %+v", state, r)
		}
	}
}

// reached waits until a run asks for /two.
func (w *world) reached() {
	w.t.Helper()
	select {
	case <-w.asked:
	case <-time.After(20 * time.Second):
		w.t.Fatal("the run does not ask for /two")
	}
}

func (w *world) counted(path string) int {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.count[path]
}

// types are the types of the events of a run, by part.
func (w *world) types(id int64) map[int][]string {
	w.t.Helper()
	events, err := w.s.Events(w.t.Context(), w.account, w.admin, id, 0, 0, 1000)
	w.do(err)
	out := map[int][]string{}
	for _, e := range events {
		var x struct{ Type string }
		w.do(json.Unmarshal(e.Event, &x))
		out[e.Part] = append(out[e.Part], x.Type)
		if strings.Contains(string(e.Event), "a-long-secret-token") {
			w.t.Errorf("a secret in the database: %s", e.Event)
		}
	}
	return out
}

func (w *world) files() []string {
	entries, err := os.ReadDir(filepath.Join(w.dir, ".sidera", "serve"))
	w.do(err)
	out := []string{}
	for _, e := range entries {
		out = append(out, e.Name())
	}
	return out
}

func TestRuns(t *testing.T) {
	w := newWorld(t)
	close(w.two)
	stop := w.work()
	apply, simulate, refused := w.ask(store.Apply, nil), w.ask(store.Simulate, nil), w.ask(store.Apply, map[string]string{"colour": "red"})
	w.until(apply, store.Succeeded)
	w.until(simulate, store.Succeeded)
	if r := w.until(refused, store.Refused); !strings.Contains(r.Message, "colour") {
		t.Errorf("%+v", r)
	}
	for _, id := range []int64{apply, simulate} {
		if e := w.types(id)[1]; len(e) == 0 || e[0] != "run.start" || e[len(e)-1] != "run.end" || !slices.Contains(e, "log") {
			t.Errorf("events: %v", e)
		}
	}
	stop() // which waits for the files to be gone
	if f := w.files(); len(f) != 0 {
		t.Errorf("files that stay: %v", f)
	}
}

func TestCancelAndResume(t *testing.T) {
	w := newWorld(t)
	w.work()
	id := w.ask(store.Apply, nil)
	w.reached()
	w.do(w.s.Cancel(t.Context(), w.account, w.admin, id))
	first := w.until(id, store.Interrupted)
	if len(w.files()) == 0 {
		t.Error("the files of a run that can be resumed are gone")
	}
	close(w.two)
	w.do(w.s.Resume(t.Context(), w.account, w.admin, id, false))
	if r := w.until(id, store.Succeeded); r.RunID != first.RunID || r.Part != 2 {
		t.Errorf("%+v", r)
	}
	if n := w.counted("/one"); n != 2 {
		t.Errorf("/one, of two hosts, was asked for %d times", n)
	}
	if e := w.types(id); len(e[1]) == 0 || len(e[2]) == 0 {
		t.Errorf("%v", e)
	}
	simulated := w.ask(store.Simulate, nil)
	w.until(simulated, store.Succeeded)
}

// A worker that stops, or that loses its database, leaves its runs to the
// next.
func TestAnotherWorker(t *testing.T) {
	for name, lose := range map[string]func(w *world, stop func()){
		"stopped": func(w *world, stop func()) {
			stop()
			w.work()
		},
		"lost": func(w *world, _ func()) {
			dbostest.Shared(t).SQL(t, "SELECT pg_terminate_backend(l.pid) FROM pg_locks l JOIN sidera_serve.runs r ON l.locktype = 'advisory' AND ((l.classid::bigint << 32) | l.objid::bigint) = r.worker WHERE r.account = '"+w.account+"'")
		},
	} {
		t.Run(name, func(t *testing.T) {
			w := newWorld(t)
			stop := w.work()
			id := w.ask(store.Apply, nil)
			w.reached()
			lose(w, stop)
			w.reached()
			close(w.two)
			if r := w.until(id, store.Succeeded); r.Part != 2 {
				t.Errorf("%+v", r)
			}
			if n := w.counted("/one"); n != 2 {
				t.Errorf("/one, of two hosts, was asked for %d times", n)
			}
		})
	}
}

// A run whose database does not answer when it starts waits for it, and does
// not end; not for ever, though.
func TestDatabaseAway(t *testing.T) {
	w := newWorld(t)
	close(w.two)
	u, err := url.Parse(w.o.State)
	w.do(err)
	q := u.Query()
	real := q.Get("host")
	link := filepath.Join(t.TempDir(), "pg") // the way to the server, which is not there yet
	q.Set("host", link)
	u.RawQuery = q.Encode()
	w.o.State = u.String()
	w.work()
	apply, simulate := w.ask(store.Apply, nil), w.ask(store.Simulate, nil)
	w.do(waitFor(func() bool { // the first try has failed, however slow the machine
		r, err := w.s.Run(t.Context(), w.account, w.admin, apply)
		return err == nil && r.Part > 1
	}))
	w.do(os.Symlink(real, link))
	if r := w.until(apply, store.Succeeded); r.Part < 2 {
		t.Errorf("%+v", r)
	}
	w.until(simulate, store.Succeeded)
	if n := w.counted("/one"); n != 4 {
		t.Errorf("/one, of two hosts in two runs, was asked for %d times", n)
	}
	w.do(os.Remove(link))
	if r := w.until(w.ask(store.Apply, nil), store.Interrupted); r.Part != 5 || !strings.Contains(r.Message, "does not answer") {
		t.Errorf("%+v", r)
	}
}

// A run whose worker stops while it gets ready goes to the next one; one that
// a person cancels then has ended.
func TestStoppedWhileStarting(t *testing.T) {
	for name, cancel := range map[string]bool{"worker stopped": false, "cancelled": true} {
		t.Run(name, func(t *testing.T) {
			w := newWorld(t)
			close(w.two)
			// a run waits for this lock before it makes its tables
			sum := sha256.Sum256([]byte("sidera run /migrate"))
			lock, err := pgx.Connect(t.Context(), w.o.State)
			w.do(err)
			defer func() { _ = lock.Close(context.Background()) }()
			_, err = lock.Exec(t.Context(), "SELECT pg_advisory_lock($1)", int64(binary.BigEndian.Uint64(sum[:8]))) //nolint:gosec // any 64 bits
			w.do(err)
			stop := w.work()
			id := w.ask(store.Apply, nil)
			w.do(waitFor(func() bool { return len(w.types(id)[1]) > 0 }))
			if cancel {
				w.do(w.s.Cancel(t.Context(), w.account, w.admin, id))
				w.until(id, store.Aborted)
				return
			}
			stop()
			w.do(lock.Close(t.Context()))
			w.work()
			if r := w.until(id, store.Succeeded); r.Part != 2 {
				t.Errorf("%+v", r)
			}
		})
	}
}

func waitFor(f func() bool) error {
	for end := time.Now().Add(20 * time.Second); !f(); time.Sleep(20 * time.Millisecond) {
		if time.Now().After(end) {
			return errors.New("it did not happen in 20 seconds")
		}
	}
	return nil
}

func TestChildDies(t *testing.T) {
	w := newWorld(t)
	t.Setenv("SERVE_TEST_CHILD", "die")
	w.work()
	if r := w.until(w.ask(store.Apply, nil), store.Interrupted); !strings.Contains(r.Message, "exit status 7") {
		t.Errorf("%+v", r)
	}
	w.until(w.ask(store.Simulate, nil), store.Failed)
}

func TestChildNotStarted(t *testing.T) {
	w := newWorld(t)
	w.o.Command = []string{filepath.Join(w.dir, "missing")}
	w.work()
	if r := w.until(w.ask(store.Apply, nil), store.Failed); !strings.Contains(r.Message, "did not start") {
		t.Errorf("%+v", r)
	}
}

func TestCourse(t *testing.T) {
	w := newWorld(t)
	w.work()
	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
	defer cancel()
	c, err := w.s.Course(ctx, w.account, w.admin, w.voyage)
	w.do(err)
	if len(c.Params) != 2 || c.Params[0].Name != "url" || !c.Params[0].Required || c.Params[1].Default != "env:SERVE_TOKEN" {
		t.Errorf("%+v", c)
	}
	// each question is answered anew
	w.do(os.WriteFile(filepath.Join(w.dir, "main.star"), []byte("def main(ctx):\n    return 1\n"), 0o600))
	_, err = w.s.Course(ctx, w.account, w.admin, w.voyage)
	if e := (*store.CourseError)(nil); !errors.As(err, &e) || !strings.Contains(e.Text, "REQUIRES") {
		t.Errorf("%v", err)
	}
	if _, err := w.s.Course(ctx, w.account, store.Actor{ID: 999}, w.voyage); !errors.Is(err, store.ErrDenied) {
		t.Errorf("a stranger: %v", err)
	}
}

// A project that pins a plugin that is not allowed starts nothing: neither a
// run nor the reading of its courses.
func TestPluginsAllowed(t *testing.T) {
	w := newWorld(t)
	close(w.two)
	w.do(os.WriteFile(filepath.Join(w.dir, plugin.Lockfile), []byte(`{"version": 1, "plugins": [{"name": "x", "version": "1.0.0", "sha256": {"linux_amd64": "`+strings.Repeat("a", 64)+`"}}]}`), 0o600))
	w.o.Allow = func(p plugin.Pin) error { return fmt.Errorf("%s is not allowed", p.Name) }
	w.work()
	if r := w.until(w.ask(store.Apply, nil), store.Failed); !strings.Contains(r.Message, "x is not allowed") {
		t.Errorf("%+v", r)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
	defer cancel()
	_, err := w.s.Course(ctx, w.account, w.admin, w.voyage)
	if e := (*store.CourseError)(nil); !errors.As(err, &e) || !strings.Contains(e.Text, "x is not allowed") {
		t.Errorf("%v", err)
	}
	w.do(os.WriteFile(filepath.Join(w.dir, plugin.Lockfile), []byte(`{`), 0o600))
	w.until(w.ask(store.Apply, nil), store.Failed)
	w.do(os.Remove(filepath.Join(w.dir, plugin.Lockfile)))
	w.until(w.ask(store.Apply, nil), store.Succeeded)
}

// A worker deletes old events, and what a resume would need, as soon as it starts.
func TestEventsExpire(t *testing.T) {
	w := newWorld(t)
	close(w.two)
	stop := w.work()
	id := w.ask(store.Apply, nil)
	w.until(id, store.Succeeded)
	stop()
	run, err := w.s.Run(t.Context(), w.account, w.admin, id)
	w.do(err)
	cfg := dbos.Config{URL: w.o.State, Password: w.o.Password}
	recorded := func() bool {
		runs, err := dbos.List(t.Context(), cfg)
		w.do(err)
		return slices.ContainsFunc(runs, func(r dbos.RunInfo) bool { return r.RunID == run.RunID })
	}
	if !recorded() {
		t.Error("the run has no records")
	}
	w.o.Keep, w.o.Records = time.Nanosecond, time.Nanosecond
	w.work()
	for range 200 {
		r, err := w.s.Run(t.Context(), w.account, w.admin, id)
		w.do(err)
		if r.Expired && !recorded() {
			return
		}
		time.Sleep(50 * time.Millisecond)
	}
	t.Error("the events or the records are still there")
}

// A schedule whose time has come starts a run, with the rights of its program.
func TestSchedule(t *testing.T) {
	w := newWorld(t)
	close(w.two)
	program, err := w.s.AddProgram(t.Context(), w.account, w.admin, "clock")
	w.do(err)
	w.do(w.s.Grant(t.Context(), w.account, w.admin, store.Subject{User: program}, store.Operator, store.Account))
	schedule, err := w.s.AddSchedule(t.Context(), w.account, w.admin, store.Schedule{Voyage: w.voyage, Name: "yearly", Spec: "0 0 1 1 *", Zone: "UTC", Mode: store.Apply, Program: program, Late: 60})
	w.do(err)
	db, err := pgx.Connect(t.Context(), dbostest.Shared(t).URL())
	w.do(err)
	defer func() { _ = db.Close(context.Background()) }()
	came := func() store.Schedule {
		_, err := db.Exec(t.Context(), `UPDATE sidera_serve.schedules SET next_at = now() WHERE account = $1`, w.account)
		w.do(err)
		var c store.Schedule
		if err := waitFor(func() bool {
			c, err = w.s.ScheduleOf(t.Context(), w.account, w.admin, schedule)
			w.do(err)
			return c.LastAt != nil && c.NextAt.After(time.Now())
		}); err != nil {
			t.Fatal(err)
		}
		return c
	}
	w.work()
	c := came()
	if c.LastRun == nil {
		t.Fatalf("%+v", c)
	}
	if r := w.until(*c.LastRun, store.Succeeded); r.Schedule != "yearly" || r.AskedName != "clock" {
		t.Errorf("%+v", r)
	}
	w.do(w.s.SetDisabled(t.Context(), w.account, w.admin, program, true))
	if c := came(); c.LastRun != nil || !strings.Contains(c.LastNote, "disabled") {
		t.Errorf("%+v", c)
	}
}
