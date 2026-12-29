package api

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/dihedron/sidera/internal/serve/store"
)

// furnished is a site with a project, a fleet and a voyage, and a worker that
// does nothing by itself.
type furnished struct {
	*site
	doc           map[string]any
	worker        *store.Worker
	voyage, fleet int64
}

func furnish(t *testing.T) *furnished {
	t.Helper()
	w := &furnished{site: newSite(t), doc: document(t)}
	ctx := t.Context()
	project, err := w.s.AddProject(ctx, t.Name(), w.admin, "ops", "/srv/ops")
	w.do(err)
	w.fleet, err = w.s.AddFleet(ctx, t.Name(), w.admin, "web")
	w.do(err)
	w.voyage, err = w.s.AddVoyage(ctx, t.Name(), w.admin, store.Voyage{Name: "deploy", Project: project, File: "main.star", Fleet: w.fleet, Params: map[string]string{"env": "prod"}})
	w.do(err)
	w.worker, err = w.s.Worker(ctx)
	w.do(err)
	t.Cleanup(w.worker.Close)
	return w
}

func (w *furnished) do(err error) {
	w.t.Helper()
	if err != nil {
		w.t.Fatal(err)
	}
}

func (w *furnished) grant(role store.Role) {
	w.t.Helper()
	w.do(w.s.Grant(w.t.Context(), w.t.Name(), w.admin, store.Subject{User: w.program}, role, store.Object{Kind: store.OfVoyage, ID: w.voyage}))
}

// ask sends a request, holds the answer against the description, and gives its
// status with the code of its error, or "".
func (w *furnished) ask(method, path, body string, header ...string) (status int, code string, out run) {
	w.t.Helper()
	r := httptest.NewRequestWithContext(w.t.Context(), method, path, strings.NewReader(body))
	r.Header.Set("Authorization", "Bearer "+w.token)
	if body != "" {
		r.Header.Set("Content-Type", "application/json")
	}
	for i := 0; i < len(header); i += 2 {
		r.Header.Set(header[i], header[i+1])
	}
	var a *http.Response
	for { // the tests ask faster than a program may
		rec := httptest.NewRecorder()
		w.h.ServeHTTP(rec, r)
		a = rec.Result()
		if a.StatusCode != 429 || !strings.Contains(rec.Body.String(), "too_many_requests") {
			break
		}
		time.Sleep(50 * time.Millisecond)
		r.Body = io.NopCloser(strings.NewReader(body))
	}
	b, err := io.ReadAll(a.Body)
	w.do(err)
	described(w.t, w.doc, method, path, a, b)
	if a.StatusCode >= 400 {
		var p problem
		w.do(json.Unmarshal(b, &p))
		return a.StatusCode, p.Code, out
	}
	_ = json.Unmarshal(b, &out) // it may be something else than a run
	if a.StatusCode == 201 && a.Header.Get("Location") != fmt.Sprintf("/api/v1/runs/%d", out.ID) {
		w.t.Errorf("Location: %s", a.Header.Get("Location"))
	}
	return a.StatusCode, "", out
}

func (w *furnished) want(what string, status int, code string) func(int, string, run) run {
	w.t.Helper()
	return func(s int, c string, out run) run {
		w.t.Helper()
		if s != status || c != code {
			w.t.Errorf("%s: %d %s, want %d %s", what, s, c, status, code)
		}
		return out
	}
}

// Each request with each role that a program can have on the voyage.
func TestRoles(t *testing.T) {
	w := furnish(t)
	id, err := w.s.Ask(t.Context(), t.Name(), w.admin, w.voyage, store.Simulate, nil)
	w.do(err)
	voyage, one := fmt.Sprintf("/api/v1/voyages/%d", w.voyage), fmt.Sprintf("/api/v1/runs/%d", id)
	requests := [][3]string{
		{"GET", voyage}, {"GET", one}, {"GET", "/api/v1/runs?voyage=" + fmt.Sprint(w.voyage)},
		{"POST", voyage + "/runs", `{"mode": "destroy"}`}, {"POST", one + "/apply"}, {"POST", one + "/resume"},
	}
	for _, c := range []struct {
		role store.Role
		want string
	}{
		{"", "[404 404 404 404 404 404]"},
		{store.Viewer, "[200 200 200 422 403 403]"},
		{store.Operator, "[200 200 200 422 409 409]"},
	} {
		if c.role != "" {
			w.grant(c.role)
		}
		var got []int
		for _, r := range requests {
			status, _, _ := w.ask(r[0], r[1], r[2])
			got = append(got, status)
		}
		// a simulation that has not ended cannot be applied, whoever asks
		if c.role == store.Viewer {
			got[4] = map[int]int{409: 403}[got[4]]
		}
		if fmt.Sprint(got) != c.want {
			t.Errorf("%q: %v, want %s", c.role, got, c.want)
		}
	}
	w.want("a viewer's run", 201, "")(w.ask("POST", voyage+"/runs", `{"mode": "simulate"}`))
	w.want("cancel", 200, "")(w.ask("POST", one+"/cancel", ""))
}

func TestVoyages(t *testing.T) {
	w := furnish(t)
	ctx := t.Context()
	w.do(w.s.Grant(ctx, t.Name(), w.admin, store.Subject{User: w.program}, store.Operator, store.Account))
	project, err := w.s.VoyageOf(ctx, t.Name(), w.admin, w.voyage)
	w.do(err)
	for _, name := range []string{"backup", "restore"} {
		_, err := w.s.AddVoyage(ctx, t.Name(), w.admin, store.Voyage{Name: name, Project: project.Project, File: "main.star", Fleet: w.fleet, Limit: "host:web1"})
		w.do(err)
	}
	var names []string
	path := "/api/v1/voyages?limit=2"
	for after := ""; ; {
		a := w.call("GET", path+after, "Bearer "+w.token)
		b, _ := io.ReadAll(a.Body)
		described(t, w.doc, "GET", path, a, b)
		var l list[voyage]
		w.do(json.Unmarshal(b, &l))
		for _, v := range l.Items {
			names = append(names, v.Name)
		}
		if after = "&after=" + l.Next; l.Next == "" {
			break
		}
	}
	if fmt.Sprint(names) != "[backup deploy restore]" {
		t.Errorf("%v", names)
	}
	for _, q := range []string{"limit=0", "limit=201", "limit=x", "after=0", "name=x", "limit=1&limit=2", "%zz"} {
		w.want(q, 400, "invalid_query")(w.ask("GET", "/api/v1/voyages?"+q, ""))
	}
	w.want("no number", 404, "not_found")(w.ask("GET", "/api/v1/voyages/deploy", ""))

	// the course, as a worker reads it
	course := fmt.Sprintf("/api/v1/voyages/%d/course", w.voyage)
	answer := func(raw, text string) {
		for {
			q, err := w.worker.Question(ctx, t.Name())
			if q != nil {
				err = w.worker.Answer(ctx, t.Name(), q, json.RawMessage(raw), text)
			}
			if q != nil || err != nil {
				w.do(err)
				return
			}
			time.Sleep(10 * time.Millisecond)
		}
	}
	var wg sync.WaitGroup
	wg.Go(func() { answer("", "main.star:3: no\u009b such thing") })
	w.want("a course that does not load", 422, "course_does_not_load")(w.ask("GET", course, ""))
	wg.Wait()
	wg.Go(func() {
		answer(`{"params": [{"name": "env", "type": "string", "required": true}, {"name": "size", "type": "int", "required": false, "default": 3, "doc": "How many."}]}`, "")
	})
	a := w.call("GET", course, "Bearer "+w.token)
	wg.Wait()
	b, _ := io.ReadAll(a.Body)
	described(t, w.doc, "GET", course, a, b)
	if a.StatusCode != 200 || strings.Contains(string(b), `"env"`) || !strings.Contains(string(b), `"default":3`) {
		t.Errorf("%d %s", a.StatusCode, b)
	}
}

func TestStart(t *testing.T) {
	w := furnish(t)
	ctx := t.Context()
	w.grant(store.Operator)
	path := fmt.Sprintf("/api/v1/voyages/%d/runs", w.voyage)
	for body, code := range map[string]string{
		``: "400 invalid_body", `{`: "400 invalid_body", `[]`: "400 invalid_body", `{"mode": "apply"} x`: "400 invalid_body", `{"mode": "apply", "limit": "web1"}`: "400 invalid_body",
		`{"mode": "apply", "params": {"size": null}}`: "400 invalid_body",
		`{"mode": "go"}`: "422 invalid",
		`{"mode": "apply", "params": {"env": "test"}}`:                               "422 voyage_sets_parameter",
		`{"mode": "apply", "params": {"db_password": "hunter2"}}`:                    "422 plain_secret",
		`{"mode": "apply", "params": {"note": "a\u0000b"}}`:                          "422 invalid",
		`{"mode": "apply", "params": {"n": "` + strings.Repeat("x", maxBody) + `"}}`: "413 too_large",
	} {
		status, got, _ := w.ask("POST", path, body, "Content-Type", "application/json")
		if fmt.Sprint(status, " ", got) != code {
			t.Errorf("%.60s: %d %s, want %s", body, status, got, code)
		}
	}
	w.want("a form", 415, "not_json")(w.ask("POST", path, `mode=apply`, "Content-Type", "application/x-www-form-urlencoded"))

	first := w.want("start", 201, "")(w.ask("POST", path, `{"mode": "simulate", "params": {"release": "1.4", "size": 3, "hosts": ["a", "b"], "fast": true, "note": "\"3\""}}`))
	if fmt.Sprint(first.Params) != `map[env:prod fast:true hosts:["a", "b"] note:"3" release:1.4 size:3]` || first.State != store.Queued || first.Voyage.ID != w.voyage ||
		first.AskedBy != "ci-shop/build-server" || first.URL != fmt.Sprintf("http://example.com/runs/%d", first.ID) {
		t.Errorf("%+v", first)
	}

	// it is waited for while a worker does it
	one := fmt.Sprintf("/api/v1/runs/%d", first.ID)
	began := time.Now()
	if x := w.want("wait in vain", 200, "")(w.ask("GET", one+"?wait=1", "")); x.State != store.Queued || time.Since(began) < time.Second {
		t.Errorf("%+v after %s", x, time.Since(began))
	}
	var wg sync.WaitGroup
	wg.Go(func() {
		time.Sleep(200 * time.Millisecond)
		if _, err := w.worker.Take(ctx, t.Name()); err != nil {
			t.Error(err)
		}
		if err := w.worker.Finish(ctx, t.Name(), first.ID, store.Succeeded, "", 2, nil); err != nil {
			t.Error(err)
		}
	})
	if x := w.want("wait", 200, "")(w.ask("GET", one+"?wait=60", "")); x.State != store.Succeeded || x.Changes != 2 || x.EndedAt == nil {
		t.Errorf("%+v", x)
	}
	wg.Wait()
	w.want("wait too long", 400, "invalid_query")(w.ask("GET", one+"?wait=61", ""))

	// what was simulated is applied, once for a key
	apply := w.want("apply", 201, "")(w.ask("POST", one+"/apply", "", "Idempotency-Key", "k"))
	if x := w.want("apply again", 200, "")(w.ask("POST", one+"/apply", "", "Idempotency-Key", "k")); x.ID != apply.ID || x.Mode != store.Apply || x.Params["size"] != "3" {
		t.Errorf("%+v, %+v", apply, x)
	}
	w.want("resume what waits", 409, "wrong_state")(w.ask("POST", fmt.Sprintf("/api/v1/runs/%d/resume", apply.ID), `{"rerun": true}`))
	if _, err := w.worker.Take(ctx, t.Name()); err != nil {
		t.Fatal(err)
	}
	w.do(w.worker.Finish(ctx, t.Name(), apply.ID, store.Interrupted, "stopped", 0, nil))
	if x := w.want("resume", 200, "")(w.ask("POST", fmt.Sprintf("/api/v1/runs/%d/resume", apply.ID), "")); x.State != store.Queued {
		t.Errorf("%+v", x)
	}
	w.do(w.s.RemoveVoyage(ctx, t.Name(), w.admin, w.voyage))
	w.want("a run without its voyage", 404, "not_found")(w.ask("GET", one, ""))
}

// The same request at once and again gives one run, and the key is of its
// program.
func TestKeys(t *testing.T) {
	w := furnish(t)
	w.grant(store.Operator)
	path, body := fmt.Sprintf("/api/v1/voyages/%d/runs", w.voyage), `{"mode": "apply"}`
	var wg sync.WaitGroup
	ids := make([]int64, 8)
	for i := range ids {
		wg.Go(func() {
			_, _, x := w.ask("POST", path, body, "Idempotency-Key", "build-4711")
			ids[i] = x.ID
		})
	}
	wg.Wait()
	for _, id := range ids {
		if id == 0 || id != ids[0] {
			t.Errorf("runs %v", ids)
			break
		}
	}
	runs, err := w.s.Runs(t.Context(), t.Name(), w.admin, store.RunFilter{Limit: 9})
	if err != nil || len(runs) != 1 {
		t.Errorf("%d runs, %v", len(runs), err)
	}
	w.want("another request", 422, "key_reused")(w.ask("POST", path, `{"mode": "simulate"}`, "Idempotency-Key", "build-4711"))
	for _, key := range []string{"", "a\tb", "\u00e9", strings.Repeat("x", 201)} {
		w.want("the key "+key, 400, "invalid_key")(w.ask("POST", path, body, "Idempotency-Key", key))
	}
	// an entry for the run, and none for what was repeated
	log, err := w.s.Audit(t.Context(), t.Name(), w.admin, 0, 100)
	w.do(err)
	n := 0
	for _, e := range log {
		if e.Action == store.Apply {
			n++
		}
	}
	if n != 1 {
		t.Errorf("%d entries", n)
	}
}

func TestRuns(t *testing.T) {
	w := furnish(t)
	w.grant(store.Operator)
	path := fmt.Sprintf("/api/v1/voyages/%d/runs", w.voyage)
	for range 3 {
		w.want("start", 201, "")(w.ask("POST", path, `{"mode": "simulate"}`))
	}
	get := func(q string) (l list[run]) {
		t.Helper()
		a := w.call("GET", "/api/v1/runs?"+q, "Bearer "+w.token)
		b, _ := io.ReadAll(a.Body)
		described(t, w.doc, "GET", "/api/v1/runs", a, b)
		w.do(json.Unmarshal(b, &l))
		return l
	}
	first := get("limit=2")
	second := get("limit=2&after=" + first.Next)
	if len(first.Items) != 2 || len(second.Items) != 1 || second.Next != "" || first.Items[0].ID <= first.Items[1].ID || first.Items[1].ID <= second.Items[0].ID {
		t.Errorf("%+v\n%+v", first, second)
	}
	w.want("cancel", 200, "")(w.ask("POST", fmt.Sprintf("/api/v1/runs/%d/cancel", second.Items[0].ID), "{}"))
	if l := get("state=aborted&voyage=" + fmt.Sprint(w.voyage)); len(l.Items) != 1 || l.Items[0].ID != second.Items[0].ID || l.Items[0].EndedAt == nil {
		t.Errorf("%+v", l)
	}
	w.want("a state that is none", 400, "invalid_query")(w.ask("GET", "/api/v1/runs?state=done", ""))
	w.want("no voyage", 404, "not_found")(w.ask("GET", "/api/v1/runs?voyage=0", ""))

	// as many as may wait, and one more
	for range store.MaxQueued - 2 {
		_, err := w.s.Ask(t.Context(), t.Name(), store.Actor{ID: w.program, Name: "x"}, w.voyage, store.Simulate, nil)
		w.do(err)
	}
	w.want("too many", 429, "too_many_queued")(w.ask("POST", path, `{"mode": "simulate"}`))
}

// A program sees what a run waits for, and cannot answer.
func TestWaiting(t *testing.T) {
	w := furnish(t)
	w.grant(store.Operator)
	id := w.want("start", 201, "")(w.ask("POST", fmt.Sprintf("/api/v1/voyages/%d/runs", w.voyage), `{"mode": "apply"}`)).ID
	_, err := w.worker.Take(t.Context(), t.Name())
	w.do(err)
	now := time.Now().Truncate(time.Second)
	w.do(w.worker.Wait(t.Context(), t.Name(), id, store.RunQuestion{Step: "s1", Message: "go on?", SecondPerson: true, Asked: now, Until: now.Add(time.Hour)}, 1, nil))
	one := fmt.Sprintf("/api/v1/runs/%d", id)
	r := w.want("look", 200, "")(w.ask("GET", one, ""))
	if q := r.Question; r.State != store.Waiting || q == nil || q.Message != "go on?" || !q.SecondPerson || !q.AskedAt.Equal(now) || !q.Until.Equal(now.Add(time.Hour)) {
		t.Errorf("%+v", r)
	}
	if a := w.call("POST", one+"/answer", "Bearer "+w.token); a.StatusCode != 404 {
		t.Errorf("answer: %d", a.StatusCode)
	}
	w.want("resume", 409, "wrong_state")(w.ask("POST", one+"/resume", "{}"))
	if r := w.want("cancel", 200, "")(w.ask("POST", one+"/cancel", "")); r.State != store.Aborted || r.Question != nil {
		t.Errorf("%+v", r)
	}
}

func TestMeter(t *testing.T) {
	var m meter
	now := time.Now()
	for i := range perSecond + 1 {
		if m.call(1, now) != (i < perSecond) {
			t.Errorf("request %d", i)
		}
	}
	if !m.call(2, now) || !m.call(1, now.Add(time.Second)) {
		t.Error("another program, or a second later")
	}
	var done func()
	for range following {
		if done = m.follow(1); done == nil {
			t.Fatal("too few")
		}
	}
	if m.follow(1) != nil || m.follow(2) == nil {
		t.Error("one too many, or another program")
	}
	done()
	if m.follow(1) == nil {
		t.Error("one has ended")
	}
}

// What a terminal acts on is escaped, and the text stays the same.
func FuzzEscaped(f *testing.F) {
	for _, x := range []string{"plain", "a\u009b31mb", "\u202eabc", "\x7f\x00\n", "\xff\u061c"} {
		f.Add(x)
	}
	f.Fuzz(func(t *testing.T, text string) {
		b, err := json.Marshal(text)
		if err != nil {
			t.Skip()
		}
		var before, after string
		out := escaped(b)
		if json.Unmarshal(b, &before) != nil || json.Unmarshal(out, &after) != nil || before != after || strings.ContainsAny(string(out), "\x7f\u009b\u202e\u061c\u2066") {
			t.Errorf("%q: %s", text, out)
		}
	})
}

// No body and no key makes the server panic, or gives a parameter that is not
// what was sent.
func FuzzRequest(f *testing.F) {
	for _, x := range []string{`{"mode": "apply", "params": {"a": 1, "b": "x", "c": [1, {"d": null}]}}`, `{"params": {"a": null}}`, `{}`, `{} {}`, `{"params": {"a": "\ud800"}}`} {
		f.Add(x, "build-1")
	}
	f.Fuzz(func(t *testing.T, body, key string) {
		r := httptest.NewRequest("POST", "/api/v1/voyages/1/runs", strings.NewReader(body))
		r.Header.Set("Content-Type", "application/json")
		r.Header["Idempotency-Key"] = []string{key}
		var in struct {
			Mode   string                     `json:"mode"`
			Params map[string]json.RawMessage `json:"params"`
		}
		b, err := read(r, &in, false)
		if err != nil {
			return
		}
		params, err := texts(in.Params)
		if err == nil && len(params) != len(in.Params) {
			t.Errorf("%s: %v", body, params)
		}
		var a store.Asking
		if err := once(r, b, &a); err == nil && (a.Key != key || len(a.Hash) != 32) {
			t.Errorf("%q: %+v", key, a)
		}
	})
}
