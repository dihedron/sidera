package web

import (
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/dihedron/sidera/internal/serve/store"
)

// actor is a user of the site.
func (w *site) actor(name string) store.Actor {
	w.t.Helper()
	users, err := w.s.Users(w.t.Context(), w.account, store.Server())
	w.do(err)
	for _, u := range users {
		if u.Name == name {
			return store.Actor{ID: u.ID, Name: u.Name, Source: "test"}
		}
	}
	w.t.Fatalf("no user %s", name)
	return store.Actor{}
}

// asks adds a voyage whose course asks a person; furnish comes first.
func (w *site) asks(second bool) int64 {
	w.t.Helper()
	voyages, err := w.s.Voyages(w.t.Context(), w.account, store.Server())
	w.do(err)
	id, err := w.s.AddVoyage(w.t.Context(), w.account, store.Server(), store.Voyage{Name: "ask", Project: voyages[0].Project, File: "ask.star", Fleet: voyages[0].Fleet, Params: map[string]string{"second": strconv.FormatBool(second)}})
	w.do(err)
	return id
}

// wait is for a run to be in a state.
func (w *site) wait(run int64, state string) *store.Run {
	w.t.Helper()
	for end := time.Now().Add(20 * time.Second); ; time.Sleep(50 * time.Millisecond) {
		r, err := w.s.Run(w.t.Context(), w.account, store.Server(), run)
		w.do(err)
		if r.State == state {
			return r
		}
		if time.Now().After(end) {
			w.t.Fatalf("want %s: %+v", state, r)
		}
	}
}

// The page of a run that waits, for those who may answer and those who may
// not.
func TestQuestion(t *testing.T) {
	w := newSite(t)
	admin := w.signIn("admin", w.first)
	admin.furnish()
	voyage := w.asks(true)
	admin.want("add bob", 200, "bob")(admin.post("/users", "name", "bob", "password", "a first password"))
	bob := w.signIn("bob", "a first password")
	grant := func(role store.Role) {
		t.Helper()
		w.do(w.s.Grant(t.Context(), w.account, store.Server(), store.Subject{User: w.actor("bob").ID}, role, store.Object{Kind: store.OfVoyage, ID: voyage}))
	}
	grant(store.Viewer)
	id, err := w.s.Ask(t.Context(), w.account, w.actor("admin"), voyage, store.Apply, nil)
	w.do(err)
	step := w.wait(id, store.Waiting).Question.Step
	run := "/runs/" + strconv.FormatInt(id, 10)
	for name, v := range map[string]*visitor{"the asker": admin, "a viewer": bob} {
		status, page := v.get(run)
		if status != 200 || !strings.Contains(page, "&lt;img src=x onerror=alert(1)&gt;\u241b[31m go on?") || strings.Contains(page, `action="/answer`) || strings.Contains(page, run+"/answer") {
			t.Errorf("%s: %d\n%s", name, status, page)
		}
		if _, first := v.get("/"); strings.Contains(first, "for your answer") {
			t.Errorf("it waits for %s:\n%s", name, first)
		}
	}
	admin.want("answer their own", 403, "another person")(admin.post(run+"/answer", "step", step, "answer", "yes"))
	bob.want("without the role", 403, "")(bob.post(run+"/answer", "step", step, "answer", "yes"))
	grant(store.Approver)
	bob.want("the first page", 200, "One run is waiting for your approval")(bob.get("/"))
	bob.want("the list", 200, `href="`+run+`"`)(bob.get("/runs?state=waiting"))
	bob.want("the page", 200, run+"/answer")(bob.get(run))
	bob.want("neither yes nor no", 422, "want yes or no")(bob.post(run+"/answer", "step", step, "answer", "maybe"))
	bob.want("another question", 409, "any more")(bob.post(run+"/answer", "step", "0", "answer", "yes"))
	bob.want("no", 200, `<section id="state"`)(bob.post(run+"/answer", "step", step, "answer", "no", "comment", "not <now>"))
	w.wait(id, store.Failed)
	live := bob.live(strconv.FormatInt(id, 10))
	for _, text := range []string{"question", "go on?", "waiting", "not &lt;now&gt;"} {
		if !strings.Contains(live, text) {
			t.Errorf("no %q in\n%s", text, live)
		}
	}
	bob.want("twice", 409, "any more")(bob.post(run+"/answer", "step", step, "answer", "yes"))
	admin.want("the log", 200, "not &lt;now&gt;")(admin.get("/audit"))
}
