package store

import (
	_ "embed"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"
)

// world is an account with a project, two fleets and a voyage.
type world struct {
	s              *Store
	account        string
	admin, bob     Actor
	project, fleet int64
	voyage         int64
	w              *Worker
}

// worker is the one worker of the world.
func (w *world) worker(t *testing.T) *Worker {
	t.Helper()
	if w.w == nil {
		w.w = must[*Worker](t)(w.s.Worker(t.Context()))
		t.Cleanup(w.w.Close)
	}
	return w.w
}

func must[T any](t *testing.T) func(T, error) T {
	return func(v T, err error) T {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
		return v
	}
}

func newWorld(t *testing.T) *world {
	t.Helper()
	s, account, admin := fresh(t)
	w := &world{s: s, account: account, admin: admin, bob: add(t, s, account, admin, "bob")}
	id := must[int64](t)
	ctx := t.Context()
	w.project = id(s.AddProject(ctx, account, admin, "ops", "/srv/ops"))
	w.fleet = id(s.AddFleet(ctx, account, admin, "web"))
	w.voyage = id(s.AddVoyage(ctx, account, admin, Voyage{Name: "deploy", Project: w.project, File: "main.star", Fleet: w.fleet, Params: map[string]string{"env": "prod"}, Limit: "group:web"}))
	return w
}

func (w *world) grant(t *testing.T, role Role, o Object) {
	t.Helper()
	want(t, "grant", w.s.Grant(t.Context(), w.account, w.admin, Subject{User: w.bob.ID}, role, o), nil)
}

func TestFleetInTheDatabase(t *testing.T) {
	w := newWorld(t)
	ctx, s := t.Context(), w.s
	want(t, "bob", s.PutHost(ctx, w.account, w.bob, w.fleet, []byte(`{"name": "a"}`)), ErrDenied)
	w.grant(t, FleetManager, Object{Kind: OfFleet, ID: w.fleet})
	want(t, "group", s.PutGroup(ctx, w.account, w.bob, w.fleet, []byte(`{"name": "web", "vars": {"port": 80}}`)), nil)
	want(t, "host", s.PutHost(ctx, w.account, w.bob, w.fleet, []byte(`{"name": "a", "groups": ["web"], "address": "192.0.2.1"}`)), nil)
	want(t, "again", s.PutHost(ctx, w.account, w.bob, w.fleet, []byte(`{"name": "a", "groups": ["web"], "address": "192.0.2.2"}`)), nil)
	for spec, text := range map[string]string{
		`{"name": "b", "groups": ["db"]}`:      `"db"`,
		`{"name": "b", "password": "hunter2"}`: "want a reference",
		`{"name": "b", "adress": "192.0.2.1"}`: "adress",
		`{"name": "b", "jump": "nobody"}`:      "jump",
		`{"address": "192.0.2.1"}`:             "invalid host name",
		`[1]`:                                  "the host",
	} {
		if err := s.PutHost(ctx, w.account, w.bob, w.fleet, []byte(spec)); err == nil || !strings.Contains(err.Error(), text) || strings.Contains(err.Error(), "hunter2") {
			t.Errorf("%s: %v", spec, err)
		}
	}
	if err := s.RemoveGroup(ctx, w.account, w.bob, w.fleet, "web"); err == nil {
		t.Error("a group with a host is removed")
	}
	raw, err := s.FleetJSON(ctx, w.account, w.bob, w.fleet)
	if err != nil {
		t.Fatal(err)
	}
	var doc struct{ Hosts, Groups []map[string]any }
	if err := json.Unmarshal(raw, &doc); err != nil || len(doc.Hosts) != 1 || len(doc.Groups) != 1 || doc.Hosts[0]["address"] != "192.0.2.2" {
		t.Errorf("%s, %v", raw, err)
	}
	want(t, "no such host", s.RemoveHost(ctx, w.account, w.bob, w.fleet, "zz"), ErrNotFound)
	want(t, "remove the host", s.RemoveHost(ctx, w.account, w.bob, w.fleet, "a"), nil)
	want(t, "remove the group", s.RemoveGroup(ctx, w.account, w.bob, w.fleet, "web"), nil)

	other := must[int64](t)(s.AddProjectFleet(ctx, w.account, w.admin, "of-project", w.project, "fleets/prod.star"))
	if err := s.PutHost(ctx, w.account, w.admin, other, []byte(`{"name": "a"}`)); err == nil || !strings.Contains(err.Error(), "belongs to a project") {
		t.Errorf("a fleet of a project: %v", err)
	}
	// its administrator may grant and change, and nobody else's fleet
	want(t, "another fleet", s.RemoveHost(ctx, w.account, w.bob, other, "a"), ErrDenied)
}

func TestObjects(t *testing.T) {
	w := newWorld(t)
	ctx, s, id := t.Context(), w.s, must[int64](t)
	for _, f := range []func() (int64, error){
		func() (int64, error) { return s.AddProject(ctx, w.account, w.admin, "x", "relative") },
		func() (int64, error) { return s.AddProject(ctx, w.account, w.admin, "X Y", "/x") },
		func() (int64, error) { return s.AddFleet(ctx, w.account, w.admin, "") },
		func() (int64, error) { return s.AddProjectFleet(ctx, w.account, w.admin, "x", w.project, "../x.star") },
		func() (int64, error) {
			return s.AddProjectFleet(ctx, w.account, w.admin, "x", w.project, "/etc/x.star")
		},
		func() (int64, error) {
			return s.AddProjectFleet(ctx, w.account, w.admin, "x", w.project, "plugin:../x")
		},
		func() (int64, error) { return s.AddProjectFleet(ctx, w.account, w.admin, "x", 1<<40, "x.star") },
		func() (int64, error) { return s.AddProject(ctx, w.account, w.admin, "ops", "/x") },
		func() (int64, error) { return s.AddProject(ctx, w.account, w.bob, "y", "/x") },
		func() (int64, error) { return s.AddFleet(ctx, w.account, w.bob, "y") },
	} {
		if n, err := f(); err == nil {
			t.Errorf("%d was added", n)
		}
	}
	for _, v := range []Voyage{
		{Name: "a", Project: w.project, File: "a/../../x.star", Fleet: w.fleet},
		{Name: "a", Project: w.project, File: "x.star", Fleet: w.fleet, Limit: "group:"},
		{Name: "a", Project: w.project, File: "x.star", Fleet: 1 << 40},
		{Name: "a", Project: w.project, File: "x.star", Fleet: w.fleet, Params: map[string]string{"db_password": "hunter2"}},
	} {
		if _, err := s.AddVoyage(ctx, w.account, w.admin, v); err == nil || strings.Contains(err.Error(), "hunter2") {
			t.Errorf("%+v: %v", v, err)
		}
	}
	id(s.AddProjectFleet(ctx, w.account, w.admin, "lxd", w.project, "plugin:lxd"))

	// who sees what
	sees := func(what string, projects, fleets, voyages int) {
		t.Helper()
		p := must[[]Project](t)(s.Projects(ctx, w.account, w.bob))
		f := must[[]Fleet](t)(s.Fleets(ctx, w.account, w.bob))
		v := must[[]Voyage](t)(s.Voyages(ctx, w.account, w.bob))
		if len(p) != projects || len(f) != fleets || len(v) != voyages {
			t.Errorf("%s: %d projects, %d fleets, %d voyages", what, len(p), len(f), len(v))
		}
	}
	sees("nothing granted", 0, 0, 0)
	w.grant(t, Viewer, Object{Kind: OfProject, ID: w.project})
	sees("the project", 1, 0, 0)
	w.grant(t, Viewer, Object{Kind: OfFleet, ID: w.fleet})
	sees("project and fleet", 1, 1, 1)
	w.grant(t, Viewer, Account)
	sees("the account", 1, 2, 1)

	want(t, "a project in use", s.RemoveProject(ctx, w.account, w.admin, w.project), ErrInUse)
	want(t, "a fleet in use", s.RemoveFleet(ctx, w.account, w.admin, w.fleet), ErrInUse)
	want(t, "bob removes", s.RemoveVoyage(ctx, w.account, w.bob, w.voyage), ErrDenied)
	want(t, "the voyage", s.RemoveVoyage(ctx, w.account, w.admin, w.voyage), nil)
	want(t, "again", s.RemoveVoyage(ctx, w.account, w.admin, w.voyage), ErrNotFound)
	want(t, "the fleet", s.RemoveFleet(ctx, w.account, w.admin, w.fleet), nil)
	grants := must[[]Grant](t)(s.Grants(ctx, w.account, w.bob.ID))
	if slices.ContainsFunc(grants, func(g Grant) bool { return g.Kind == OfFleet }) {
		t.Errorf("grants on a fleet that is gone: %v", grants)
	}
}

func TestRuns(t *testing.T) {
	w := newWorld(t)
	ctx, s := t.Context(), w.s
	_, err := s.Ask(ctx, w.account, w.bob, w.voyage, Apply, nil)
	want(t, "bob may not", err, ErrDenied)
	w.grant(t, Operator, Object{Kind: OfVoyage, ID: w.voyage})
	for _, params := range []map[string]string{{"env": "test"}, {"api_token": "hunter2"}} {
		if _, err := s.Ask(ctx, w.account, w.bob, w.voyage, Apply, params); err == nil || strings.Contains(err.Error(), "hunter2") {
			t.Errorf("%v: %v", params, err)
		}
	}
	if _, err := s.Ask(ctx, w.account, w.bob, w.voyage, "destroy", nil); err == nil {
		t.Error("an unknown mode")
	}
	run := must[int64](t)(s.Ask(ctx, w.account, w.bob, w.voyage, Apply, map[string]string{"release": "1.4", "api_token": "env:TOKEN"}))
	want(t, "group", s.PutGroup(ctx, w.account, w.admin, w.fleet, []byte(`{"name": "web"}`)), nil)
	j, err := w.worker(t).Take(ctx, w.account)
	if err != nil {
		t.Fatal(err)
	}
	if j.ID != run || j.Params["env"] != "prod" || j.Params["release"] != "1.4" || j.Directory != "/srv/ops" || j.Course.File != "main.star" || j.Course.Entry != "main" ||
		j.Course.Limit != "group:web" || !strings.Contains(string(j.Hosts), `"web"`) || j.Part != 1 || j.State != Running {
		t.Errorf("%+v", j)
	}
	first := j.RunID
	if other, err := w.worker(t).Take(ctx, w.account); other != nil || err != nil {
		t.Errorf("a second job: %+v, %v", other, err)
	}
	event := func(part int, seq int64) Event {
		return Event{part, seq, json.RawMessage(fmt.Sprintf(`{"seq": %d}`, seq))}
	}
	if stop, err := w.worker(t).Append(ctx, w.account, run, []Event{event(1, 1), event(1, 2)}); stop || err != nil {
		t.Errorf("append: %v, %v", stop, err)
	}
	want(t, "resume a run that goes on", s.Resume(ctx, w.account, w.bob, run, false), ErrState)
	want(t, "cancel", s.Cancel(ctx, w.account, w.bob, run), nil)
	if stop, err := w.worker(t).Append(ctx, w.account, run, []Event{event(1, 3)}); !stop || err != nil {
		t.Errorf("append after a cancel: %v, %v", stop, err)
	}
	want(t, "interrupted", w.worker(t).Finish(ctx, w.account, run, Interrupted, "stopped", 0, nil), nil)
	want(t, "ended twice", w.worker(t).Finish(ctx, w.account, run, Failed, "", 0, nil), ErrState)
	_, err = w.worker(t).Append(ctx, w.account, run, nil)
	want(t, "an event after the end", err, ErrState)
	want(t, "cancel an ended one", s.Cancel(ctx, w.account, w.bob, run), ErrState)

	want(t, "resume", s.Resume(ctx, w.account, w.admin, run, true), nil)
	if j, err = w.worker(t).Take(ctx, w.account); err != nil || !j.Resume || !j.Rerun || j.RunID != first || j.Part != 2 || j.AskedBy != w.admin.ID || j.Cancel {
		t.Fatalf("%+v, %v", j, err)
	}
	if _, err := w.worker(t).Append(ctx, w.account, run, []Event{event(2, 1)}); err != nil {
		t.Error(err)
	}
	want(t, "succeeded", w.worker(t).Finish(ctx, w.account, run, Succeeded, "", 7, nil), nil)
	events := must[[]Event](t)(s.Events(ctx, w.account, w.bob, run, 1, 2, 10))
	if len(events) != 2 || events[0].Seq != 3 || events[1].Part != 2 {
		t.Errorf("%v", events)
	}
	if r, err := s.Run(ctx, w.account, w.bob, run); err != nil || r.State != Succeeded || r.Changed != 7 || r.EndedAt == nil {
		t.Errorf("%+v, %v", r, err)
	}

	// what waits is aborted at once
	waits := must[int64](t)(s.Ask(ctx, w.account, w.bob, w.voyage, Simulate, nil))
	want(t, "cancel what waits", s.Cancel(ctx, w.account, w.bob, waits), nil)
	if r, _ := s.Run(ctx, w.account, w.bob, waits); r.State != Aborted || r.EndedAt == nil {
		t.Errorf("%+v", r)
	}

	// without the voyage, its runs are the account's
	want(t, "the voyage goes", s.RemoveVoyage(ctx, w.account, w.admin, w.voyage), nil)
	_, err = s.Run(ctx, w.account, w.bob, run)
	want(t, "bob", err, ErrDenied)
	if rs, err := s.Runs(ctx, w.account, w.bob, RunFilter{Limit: 10}); len(rs) != 0 || err != nil {
		t.Errorf("%v, %v", rs, err)
	}
	if rs, err := s.Runs(ctx, w.account, w.admin, RunFilter{Before: waits, Limit: 10}); len(rs) != 1 || rs[0].Voyage != "deploy" || err != nil {
		t.Errorf("%v, %v", rs, err)
	}
	_, err = s.Run(ctx, "another", w.admin, run)
	want(t, "another account", err, ErrNotFound)
}

// A right that is taken back between the request and the start stops the run.
func TestRightsAtTheStart(t *testing.T) {
	w := newWorld(t)
	ctx, s := t.Context(), w.s
	on := Object{Kind: OfVoyage, ID: w.voyage}
	w.grant(t, Operator, on)
	first := must[int64](t)(s.Ask(ctx, w.account, w.bob, w.voyage, Apply, nil))
	second := must[int64](t)(s.Ask(ctx, w.account, w.admin, w.voyage, Apply, nil))
	want(t, "revoke", s.Revoke(ctx, w.account, w.admin, Subject{User: w.bob.ID}, Operator, on), nil)
	j, err := w.worker(t).Take(ctx, w.account)
	if err != nil || j.ID != second {
		t.Fatalf("%+v, %v", j, err)
	}
	if r, err := s.Run(ctx, w.account, w.admin, first); err != nil || r.State != Refused || !strings.Contains(r.Message, "not allowed") {
		t.Errorf("%+v, %v", r, err)
	}
	if log := must[[]Entry](t)(s.Audit(ctx, w.account, w.admin, 0, 1)); log[0].Actor != "bob" || log[0].Action != "start" || log[0].Result != "denied" {
		t.Errorf("%+v", log)
	}
}

// Workers that ask at once each get another run, and each run once.
func TestTakeAtOnce(t *testing.T) {
	w := newWorld(t)
	const n = 20
	for range n {
		must[int64](t)(w.s.Ask(t.Context(), w.account, w.admin, w.voyage, Simulate, nil))
	}
	w.worker(t)
	var mu sync.Mutex
	got := map[int64]int{}
	var wg sync.WaitGroup
	for range 6 {
		wg.Go(func() {
			for {
				j, err := w.worker(t).Take(t.Context(), w.account)
				if err != nil {
					t.Error(err)
				}
				if j == nil {
					return
				}
				mu.Lock()
				got[j.ID]++
				mu.Unlock()
			}
		})
	}
	wg.Wait()
	if len(got) != n || slices.Max(slices.Collect(func(yield func(int) bool) {
		for _, c := range got {
			if !yield(c) {
				return
			}
		}
	})) != 1 {
		t.Errorf("%v", got)
	}
}

// recovered waits for the runs of a worker that was closed: PostgreSQL gives
// up its lock a moment after the connection is gone.
func recovered(t *testing.T, w *Worker, account string) int {
	t.Helper()
	for end := time.Now().Add(10 * time.Second); ; time.Sleep(10 * time.Millisecond) {
		if n := must[int](t)(w.Recover(t.Context(), account)); n > 0 {
			return n
		}
		if time.Now().After(end) {
			t.Fatal("the runs of the closed worker were not found")
		}
	}
}

// The runs of a worker that is gone go back to the queue, and those of one
// that lives do not.
func TestRecover(t *testing.T) {
	w := newWorld(t)
	ctx, s := t.Context(), w.s
	take := func(of *Worker) *Job { return must[*Job](t)(of.Take(ctx, w.account)) }
	apply := must[int64](t)(s.Ask(ctx, w.account, w.admin, w.voyage, Apply, nil))
	simulate := must[int64](t)(s.Ask(ctx, w.account, w.admin, w.voyage, Simulate, nil))
	cancelled := must[int64](t)(s.Ask(ctx, w.account, w.admin, w.voyage, Apply, nil))
	gone, lives := must[*Worker](t)(s.Worker(ctx)), w.worker(t)
	id := take(gone).RunID
	take(gone)
	take(gone)
	want(t, "cancel", s.Cancel(ctx, w.account, w.admin, cancelled), nil)
	if n, err := lives.Recover(ctx, w.account); n != 0 || err != nil {
		t.Errorf("the worker lives: %d, %v", n, err)
	}
	gone.Close()
	if n := recovered(t, lives, w.account); n != 3 {
		t.Errorf("the worker is gone: %d", n)
	}
	if j := take(lives); j.ID != apply || !j.Resume || j.RunID != id || j.Part != 2 {
		t.Errorf("%+v", j)
	}
	if j := take(lives); j.ID != simulate || j.Resume || j.Part != 2 {
		t.Errorf("%+v", j)
	}
	if r := must[*Run](t)(s.Run(ctx, w.account, w.admin, cancelled)); r.State != Interrupted || r.EndedAt == nil {
		t.Errorf("%+v", r)
	}
	_, err := gone.Append(ctx, w.account, apply, nil)
	want(t, "events of the worker that lost it", err, ErrState)
	want(t, "its end", gone.Finish(ctx, w.account, apply, Failed, "", 0, nil), ErrState)

	// a run that ends its workers does not go on for ever
	for part := 2; part < maxParts; part++ {
		w.w.Close()
		w.w = must[*Worker](t)(s.Worker(ctx))
		recovered(t, w.w, w.account)
		take(w.w)
		take(w.w)
	}
	w.w.Close()
	w.w = must[*Worker](t)(s.Worker(ctx))
	recovered(t, w.w, w.account)
	for id, state := range map[int64]string{apply: Interrupted, simulate: Aborted} {
		if r := must[*Run](t)(s.Run(ctx, w.account, w.admin, id)); r.State != state || !strings.Contains(r.Message, "too often") {
			t.Errorf("%+v", r)
		}
	}
}

// PostgreSQL refuses a NUL in text, and hosts print what they like.
func TestNUL(t *testing.T) {
	w := newWorld(t)
	ctx := t.Context()
	run := must[int64](t)(w.s.Ask(ctx, w.account, w.admin, w.voyage, Apply, nil))
	_ = must[*Job](t)(w.worker(t).Take(ctx, w.account))
	raw := json.RawMessage(`{"seq":1,"out":"a\u0000b\ud800"}`)
	want(t, "finish", w.w.Finish(ctx, w.account, run, Failed, "a\x00b\xff", 0, []Event{{1, 1, raw}}), nil)
	if e := must[[]Event](t)(w.s.Events(ctx, w.account, w.admin, run, 0, 0, 9)); len(e) != 1 || string(e[0].Event) != string(raw) {
		t.Errorf("%v", e)
	}
	if r := must[*Run](t)(w.s.Run(ctx, w.account, w.admin, run)); r.Message != "a\uFFFDb\uFFFD" {
		t.Errorf("%q", r.Message)
	}
}

// Events of runs that ended long ago go; the runs, and the events of those
// that can still go on, stay.
func TestExpire(t *testing.T) {
	w := newWorld(t)
	ctx, wk := t.Context(), w.worker(t)
	ids := map[string]int64{}
	for _, state := range []string{Succeeded, Interrupted, ""} { // "" goes on
		id := must[int64](t)(w.s.Ask(ctx, w.account, w.admin, w.voyage, Apply, nil))
		ids[state] = id
		_ = must[*Job](t)(wk.Take(ctx, w.account))
		_, err := wk.Append(ctx, w.account, id, []Event{{1, 1, json.RawMessage(`{}`)}})
		want(t, "append", err, nil)
		if state != "" {
			want(t, "finish", wk.Finish(ctx, w.account, id, state, "", 0, nil), nil)
		}
	}
	if n := must[int64](t)(wk.Expire(ctx, w.account, time.Now().Add(-time.Hour))); n != 0 {
		t.Errorf("%d are not old", n)
	}
	later := time.Now().Add(time.Hour)
	names, over := []string{"unknown"}, ""
	for state, id := range ids {
		r := must[*Run](t)(w.s.Run(ctx, w.account, w.admin, id))
		names = append(names, r.RunID)
		if state == Succeeded {
			over = r.RunID
		}
	}
	if got := must[[]string](t)(wk.Over(ctx, w.account, names, later)); len(got) != 1 || got[0] != over {
		t.Errorf("over: %v, want %s", got, over)
	}
	if got := must[[]string](t)(wk.Over(ctx, w.account, names, time.Now().Add(-time.Hour))); len(got) != 0 {
		t.Errorf("over already: %v", got)
	}
	if n := must[int64](t)(wk.Expire(ctx, w.account, later)); n != 1 {
		t.Errorf("%d expired, want 1", n)
	}
	if n := must[int64](t)(wk.Expire(ctx, w.account, later)); n != 0 {
		t.Errorf("%d again", n)
	}
	for state, id := range ids {
		r := must[*Run](t)(w.s.Run(ctx, w.account, w.admin, id))
		events := must[[]Event](t)(w.s.Events(ctx, w.account, w.admin, id, 0, 0, 9))
		if gone := state == Succeeded; r.Expired != gone || (len(events) == 0) != gone {
			t.Errorf("%q: expired %v, %d events", state, r.Expired, len(events))
		}
	}
}

// A server in production has only projects from Git, also when its database
// comes from the development mode.
func TestGitOnly(t *testing.T) {
	w := newWorld(t)
	ctx := t.Context()
	run := must[int64](t)(w.s.Ask(ctx, w.account, w.admin, w.voyage, Apply, nil))
	w.s.o.GitOnly = true
	if _, err := w.s.AddProject(ctx, w.account, w.admin, "other", t.TempDir()); err == nil {
		t.Error("a directory is taken")
	}
	if j := must[*Job](t)(w.worker(t).Take(ctx, w.account)); j != nil {
		t.Errorf("%+v", j)
	}
	if r := must[*Run](t)(w.s.Run(ctx, w.account, w.admin, run)); r.State != Refused || !strings.Contains(r.Message, "development mode only") {
		t.Errorf("%+v", r)
	}
	_, _ = w.s.pool.Exec(ctx, `INSERT INTO courses (account, project_id, file, entry) SELECT $1, id, 'main.star', 'main' FROM projects WHERE account = $1`, w.account)
	if q := must[*Question](t)(w.worker(t).Question(ctx, w.account)); q == nil || q.Refused == "" {
		t.Errorf("%+v", q)
	}
}

// A voyage can be changed. Its runs of before do what it was, and a simulation
// of what it was is not applied to what it is.
func TestChangeVoyage(t *testing.T) {
	w := newWorld(t)
	ctx, s := t.Context(), w.s
	w.grant(t, Administrator, Object{Kind: OfVoyage, ID: w.voyage})
	v := must[Voyage](t)(s.VoyageOf(ctx, w.account, w.admin, w.voyage))
	want(t, "a role on the voyage only", s.ChangeVoyage(ctx, w.account, w.bob, v), ErrDenied)

	simulated := must[int64](t)(s.Ask(ctx, w.account, w.admin, w.voyage, Simulate, nil))
	j := must[*Job](t)(w.worker(t).Take(ctx, w.account))
	want(t, "finish", w.worker(t).Finish(ctx, w.account, j.ID, Succeeded, "", 0, nil), nil)
	waits := must[int64](t)(s.Ask(ctx, w.account, w.admin, w.voyage, Apply, nil))

	v.Name = "release"
	want(t, "another name", s.ChangeVoyage(ctx, w.account, w.admin, v), nil)
	want(t, "apply with another name", second(s.AskAgain(ctx, w.account, w.admin, must[*Run](t)(s.Run(ctx, w.account, w.admin, simulated)))), nil)

	other := must[int64](t)(s.AddFleet(ctx, w.account, w.admin, "db"))
	v.File, v.Entry, v.Fleet, v.Limit, v.Params = "db.star", "", other, "", nil
	want(t, "all of it", s.ChangeVoyage(ctx, w.account, w.admin, v), nil)
	v.Entry, v.Params = "main", map[string]string{}
	if got := must[Voyage](t)(s.VoyageOf(ctx, w.account, w.admin, w.voyage)); fmt.Sprint(got) != fmt.Sprint(v) {
		t.Errorf("%+v, want %+v", got, v)
	}
	want(t, "apply what it was", second(s.AskAgain(ctx, w.account, w.admin, must[*Run](t)(s.Run(ctx, w.account, w.admin, simulated)))), ErrChanged)
	if j = must[*Job](t)(w.worker(t).Take(ctx, w.account)); j.ID != waits || j.Course.File != "main.star" || j.Course.Limit != "group:web" || j.Fleet.ID != w.fleet {
		t.Errorf("the run of before: %+v", j)
	}

	for what, bad := range map[string]func(*Voyage){
		"a name":   func(v *Voyage) { v.Name = "a b" },
		"a file":   func(v *Voyage) { v.File = "../x.star" },
		"a limit":  func(v *Voyage) { v.Limit = "group:" },
		"a secret": func(v *Voyage) { v.Params = map[string]string{"password": "hunter2"} },
	} {
		b := v
		if bad(&b); s.ChangeVoyage(ctx, w.account, w.admin, b) == nil {
			t.Errorf("%s: no error", what)
		}
	}
	v.Fleet = 0
	want(t, "no such fleet", s.ChangeVoyage(ctx, w.account, w.admin, v), ErrNotFound)
	v.Fleet, v.ID = other, 0
	want(t, "no such voyage", s.ChangeVoyage(ctx, w.account, w.admin, v), ErrNotFound)
}

func TestSearchRuns(t *testing.T) {
	w := newWorld(t)
	ctx, s := t.Context(), w.s
	w.grant(t, Operator, Object{Kind: OfVoyage, ID: w.voyage})
	a := must[int64](t)(s.Ask(ctx, w.account, w.bob, w.voyage, Apply, map[string]string{"release": "1.4%_Beta"}))
	b := must[int64](t)(s.Ask(ctx, w.account, w.admin, w.voyage, Simulate, nil))
	for text, want := range map[string][]int64{"": {b, a}, "DEPLOY": {b, a}, "bob": {a}, "4%_beta": {a}, "release": nil, "1%4": nil, "\x00\xff": {b, a}} {
		var got []int64
		for _, r := range must[[]Run](t)(s.Runs(ctx, w.account, w.admin, RunFilter{Text: text, Limit: 10})) {
			got = append(got, r.ID)
		}
		if !slices.Equal(got, want) {
			t.Errorf("%q: %v, want %v", text, got, want)
		}
	}
}

//go:embed testdata/outcome.jsonl
var outcome string

func TestOutcome(t *testing.T) {
	w := newWorld(t)
	ctx, s := t.Context(), w.s
	run := must[int64](t)(s.Ask(ctx, w.account, w.admin, w.voyage, Apply, nil))
	must[*Job](t)(w.worker(t).Take(ctx, w.account))
	if hosts, returned, err := s.Outcome(ctx, w.account, w.admin, run); len(hosts) > 0 || returned != nil || err != nil {
		t.Errorf("before its end: %v, %s, %v", hosts, returned, err)
	}
	var events []Event
	for line := range strings.Lines(outcome) {
		var e Event
		if err := json.Unmarshal([]byte(line), &e); err != nil {
			t.Fatal(err)
		}
		events = append(events, e)
	}
	want(t, "finish", w.worker(t).Finish(ctx, w.account, run, Succeeded, "", 0, events), nil)
	hosts, returned, err := s.Outcome(ctx, w.account, w.admin, run)
	if got := fmt.Sprint(hosts); err != nil || got != "[{- 1 0 0} {db1 1 1 0} {web1 2 1 1}]" || string(returned) != `{"b":1, "a":"\ufffd \\u0000"}` {
		t.Errorf("%s, %s, %v", got, returned, err)
	}
	_, _, err = s.Outcome(ctx, w.account, w.bob, run)
	want(t, "bob", err, ErrDenied)
}
