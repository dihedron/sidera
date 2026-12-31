package web

import (
	"context"
	"net/url"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/dihedron/sidera/internal/durability/dbos/dbostest"
	"github.com/dihedron/sidera/internal/serve/store"
)

func TestRules(t *testing.T) {
	w := newSite(t)
	v := w.signIn("admin", w.first)
	v.furnish()
	voyage := v.find("/", `href="/voyages/(\d+)"`)
	project := v.find("/voyages/new", `<option value="(\d+)">ops<`)
	for end := time.Now().Add(20 * time.Second); ; time.Sleep(50 * time.Millisecond) {
		if _, body := v.get("/notices"); strings.Contains(body, "limited to example.org") {
			break
		}
		if time.Now().After(end) {
			t.Fatal("the worker does not offer its channels")
		}
	}
	on := "voyage " + voyage
	form := "/rules/new?on=" + url.QueryEscape(on)
	if status, body := v.get(form); status != 200 || strings.Contains(body, `value="commit"`) || strings.Count(body, " checked") != 5 || !strings.Contains(body, "New rule for the voyage deploy") {
		t.Errorf("the form: %d\n%s", status, body)
	}
	v.want("of a project", 200, `value="commit" checked`)(v.get("/rules/new?on=project+" + project))
	v.want("of all", 200, "New rule for everything")(v.get("/rules/new?on=account"))
	for _, path := range []string{"/rules/new", "/rules/new?on=voyage+x", "/rules/new?on=fleet+1", "/rules/new?on=voyage+0", "/rules/new?on=project+0", "/rules?on=voyage+0", "/rules/0/edit", "/rules/x/edit"} {
		v.want(path, 404, "no such thing")(v.get(path))
	}

	add := func(on string, more url.Values) (int, string) {
		f := url.Values{"on": {on}, "event": {"failed", "waiting"}, "channel": {"mail"}, "addresses": {"ops@example.org,\nboss@example.org"}}
		for k, x := range more {
			f[k] = x
		}
		return v.read(v.c.PostForm(v.url+"/rules", f))
	}
	v.want("nothing to tell", 422, "at least one event")(add(on, url.Values{"event": nil}))
	v.want("no channel", 422, "choose a channel")(add(on, url.Values{"channel": {""}}))
	v.want("another domain", 422, "sends to example.org only")(add(on, url.Values{"addresses": {"a@evil.example"}}))
	v.want("no address", 422, "want 1 to 10 addresses")(add(on, url.Values{"addresses": {" "}}))
	v.want("nonsense", 404, "no such thing")(add("nonsense", nil))
	v.want("a rule", 200, "boss@example.org")(add(on, nil))
	v.want("of its project", 200, "this project")(add("project "+project, url.Values{"channel": {"chat"}, "addresses": nil}))
	v.want("of all", 200, "<h1>Notifications</h1>")(add("account", url.Values{"channel": {"chat"}, "addresses": nil, "event": {"succeeded"}}))
	status, body := v.get("/voyages/" + voyage)
	if status != 200 || !strings.Contains(body, "this voyage") || !strings.Contains(body, "its project</a>") || !strings.Contains(body, ">all voyages and projects</a>") {
		t.Errorf("the rules from above: %d\n%s", status, body)
	}

	n := v.find("/voyages/"+voyage, `href="/rules/(\d+)/edit"`) // its own comes first
	v.want("the form has its values", 200, "boss@example.org\nops@example.org</textarea>")(v.get("/rules/" + n + "/edit"))
	v.want("change", 200, "drift")(v.post("/rules/"+n, "event", "drift", "channel", "chat"))
	w.deaf.Store(true)
	v.want("a test", 200, "this voyage")(v.post("/rules/" + n + "/test"))
	failed := func() string {
		_, body := v.get("/rules?on=" + url.QueryEscape(on))
		return body
	}
	for end := time.Now().Add(20 * time.Second); !strings.Contains(failed(), "it did not answer in time"); time.Sleep(50 * time.Millisecond) {
		if time.Now().After(end) {
			t.Fatalf("the test is not said to fail:\n%s", failed())
		}
	}
	if body := failed(); !strings.Contains(body, `hx-trigger="every 3s"`) || strings.Contains(body, "<html") {
		t.Errorf("it is not looked at again:\n%s", body)
	}
	if _, body := v.get("/"); strings.Contains(body, "could not be sent") {
		t.Error("it is given up too soon")
	}
	db, err := pgx.Connect(t.Context(), dbostest.Shared(t).URL())
	w.do(err)
	defer func() { _ = db.Close(context.Background()) }()
	_, err = db.Exec(t.Context(), `UPDATE sidera_serve.notices SET state = 'given up' WHERE account = $1`, w.account)
	w.do(err)
	v.want("the first page", 200, "One notification could not be sent")(v.get("/"))
	v.want("what was not sent", 200, "Not delivered in the last 24 hours")(v.get("/notices"))
	v.want("nonsense", 404, "no such thing")(v.post("/rules/" + n + "/explode"))
	v.want("not a number", 404, "no such thing")(v.post("/rules/x/test"))

	// who sees the voyage sees who is told, and no way to change it
	id, err := w.s.AddUser(t.Context(), w.account, store.Server(), "bob", "first of bob's passwords")
	w.do(err)
	w.do(w.s.Grant(t.Context(), w.account, store.Server(), store.Subject{User: id}, store.Viewer, store.Account))
	bob := w.signIn("bob", "first of bob's passwords")
	if status, body := bob.get("/voyages/" + voyage); status != 200 || !strings.Contains(body, "this voyage") || strings.Contains(body, `"/rules/`) || strings.Contains(body, "/notices") {
		t.Errorf("a viewer sees: %d\n%s", status, body)
	}
	if _, body := bob.get("/"); strings.Contains(body, "could not be sent") {
		t.Error("a viewer hears of what was not sent")
	}
	for _, path := range []string{form, "/rules/" + n + "/edit", "/notices", "/rules?on=account"} {
		bob.want(path, 403, "not allowed")(bob.get(path))
	}
	for _, path := range []string{"/rules", "/rules/" + n, "/rules/" + n + "/test", "/rules/" + n + "/remove"} {
		bob.want(path, 403, "not allowed")(bob.post(path, "on", on, "event", "failed", "channel", "chat"))
	}
	audit, err := w.s.Audit(t.Context(), w.account, store.Server(), 0, 100)
	w.do(err)
	for _, action := range []string{"add rule", "change rule", "test rule", "remove rule"} {
		if !slices.ContainsFunc(audit, func(e store.Entry) bool { return e.Action == action && e.Result == "denied" }) {
			t.Errorf("the audit log does not have that bob may not %s", action)
		}
	}
	v.want("remove", 200, "its project</a>")(v.post("/rules/" + n + "/remove"))
	if _, body := v.get("/voyages/" + voyage); strings.Contains(body, `">this voyage`) {
		t.Errorf("it is still there:\n%s", body)
	}
}
