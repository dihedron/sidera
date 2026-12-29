package web

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/dihedron/sidera/internal/durability/dbos/dbostest"
	"github.com/dihedron/sidera/internal/serve/signin"
	"github.com/dihedron/sidera/internal/serve/store"
)

// corp is a provider whose people the test changes.
type corp struct {
	mu     sync.Mutex
	groups map[string][]string // of each person, whose password is "pw"
	broken bool
	asked  int
}

func (c *corp) Name() string    { return "corp" }
func (c *corp) Title() string   { return "Example account" }
func (c *corp) Allow() []string { return []string{"staff"} }

func (c *corp) SignIn(ctx context.Context, name, password string) (store.Identity, []byte, error) {
	if password != "pw" {
		return store.Identity{}, nil, signin.ErrDenied
	}
	return c.Again(ctx, []byte(name))
}

func (c *corp) Again(_ context.Context, state []byte) (store.Identity, []byte, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.asked++
	name := string(state)
	if c.broken {
		return store.Identity{}, nil, errors.New("connection refused by 192.0.2.1")
	}
	groups, ok := c.groups[name]
	if !ok {
		return store.Identity{}, nil, signin.ErrDenied
	}
	return store.Identity{Provider: "corp", Subject: "s-" + name, Name: name, Groups: groups}, state, nil
}

func (c *corp) set(f func()) {
	c.mu.Lock()
	defer c.mu.Unlock()
	f()
}

// later makes the next request of every session ask its provider.
func (w *site) later() {
	w.t.Helper()
	db, err := pgx.Connect(w.t.Context(), dbostest.Shared(w.t).URL())
	w.do(err)
	defer func() { _ = db.Close(context.Background()) }()
	_, err = db.Exec(w.t.Context(), `UPDATE sidera_serve.sessions SET asked_at = now() - interval '6 minutes' WHERE account = $1`, w.account)
	w.do(err)
}

// with is the same site served with other options.
func (w *site) with(change func(*Options)) *site {
	w.t.Helper()
	o := Options{Store: w.s, Account: w.account, Development: true, Log: slog.New(slog.NewTextHandler(io.Discard, nil))}
	change(&o)
	h, err := New(o)
	w.do(err)
	server := httptest.NewServer(h)
	w.t.Cleanup(server.Close)
	other := &site{t: w.t, s: w.s, account: w.account, url: server.URL, first: w.first, dir: w.dir}
	return other
}

func TestProvider(t *testing.T) {
	c := &corp{groups: map[string][]string{"alice": {"staff", "ops"}, "eve": {"others"}}}
	plain := newSite(t)
	plain.signIn("admin", plain.first)
	w := plain.with(func(o *Options) { o.Providers = []signin.Provider{c} })
	w.do(w.s.KnowGroups(t.Context(), w.account, "corp", c.Allow()))

	admin := w.visitor()
	admin.want("the choice", 200, `<option value="corp">Example account</option><option value="local">User of sidera</option>`)(admin.get("/login"))
	admin.want("a local user", 200, "Latest runs")(admin.post("/login", "provider", "local", "name", "admin", "password", password))
	admin.want("the group that may", 200, "staff (corp)")(admin.get("/people"))
	admin.want("a group of nobody", 422, "choose where")(admin.post("/groups", "provider", "nobody", "name", "ops"))
	admin.want("another group", 200, "ops (corp)")(admin.post("/groups", "provider", "corp", "name", "ops"))
	group := admin.find("/people", `<option value="(group \d+)">group ops \(corp\)<`)

	alice := w.visitor()
	for what, x := range map[string][]string{
		"a wrong password":       {"alice", "nonsense"},
		"no name":                {"a password (or so)", "pw"},
		"a local one, elsewhere": {"admin", password},
	} {
		alice.want(what, 403, "the name or the password is wrong")(alice.post("/login", "provider", "corp", "name", x[0], "password", x[1]))
	}
	alice.want("in no group", 403, "may not use sidera")(alice.post("/login", "provider", "corp", "name", "eve", "password", "pw"))
	alice.want("no such way", 422, "choose how")(alice.post("/login", "provider", "x", "name", "alice", "password", "pw"))
	c.set(func() { c.broken = true })
	code, body := alice.post("/login", "provider", "corp", "name", "alice", "password", "pw")
	alice.want("broken", 503, "Example account does not answer")(code, body)
	if strings.Contains(body, "192.0.2.1") {
		t.Error("the page tells strangers of the inside")
	}
	c.set(func() { c.broken = false })
	alice.want("sign in, the first way by default", 200, "alice (corp)")(alice.post("/login", "name", " alice ", "password", "pw"))
	if _, body := alice.get("/"); strings.Contains(body, "/password") {
		t.Error("she can change a password that is not here")
	}
	alice.want("no password here", 404, "no such thing")(alice.get("/password"))
	alice.want("nor to change", 404, "no such thing")(alice.post("/password", "new", password, "again", password))
	alice.want("no role yet", 403, "not allowed")(alice.get("/audit"))
	admin.want("grant", 200, "Take back")(admin.post("/grants/add", "who", group, "role", "administrator", "on", "account 0"))
	alice.want("through her group", 200, "alice (corp)")(alice.get("/audit"))

	// what the provider says counts within minutes
	n := c.asked
	alice.want("again", 200, "")(alice.get("/"))
	if c.asked != n {
		t.Error("it is asked at every request")
	}
	c.set(func() { c.groups["alice"] = []string{"staff"} })
	w.later()
	alice.want("no longer in ops", 403, "not allowed")(alice.get("/audit"))
	c.set(func() { c.broken = true })
	w.later()
	alice.want("while the provider is down", 200, "Latest runs")(alice.get("/"))
	c.set(func() { c.broken = false; delete(c.groups, "alice") })
	w.later()
	alice.want("gone", 200, "Sign in to sidera")(alice.get("/"))
	admin.want("the log has no password", 200, "? (corp)")(admin.get("/audit"))
	if _, body := admin.get("/audit"); strings.Contains(body, "a password (or so)") {
		t.Error("what may be a password is in the audit log")
	}
}

func TestLocalUsersKeptOut(t *testing.T) {
	plain := newSite(t)
	admin := plain.signIn("admin", plain.first)
	bob := admin.signInAs("bob")
	c := &corp{groups: map[string][]string{"alice": {"staff"}}}
	// the sessions go on elsewhere, as after a restart with another configuration
	move := func(v *visitor, to *site) *visitor {
		from, err := url.Parse(v.url)
		v.do(err)
		at, err := url.Parse(to.url)
		v.do(err)
		n := to.visitor()
		n.c.Jar.SetCookies(at, v.c.Jar.Cookies(from))
		return n
	}
	emergency := plain.with(func(o *Options) { o.Providers, o.Emergency = []signin.Provider{c}, "admin" })
	alice := emergency.visitor()
	alice.want("alice", 200, "alice (corp)")(alice.post("/login", "name", "alice", "password", "pw"))
	a := move(admin, emergency)
	a.want("the emergency user", 200, "emergency</span>")(a.get("/people"))
	a.want("the way in", 200, "Emergency user")(emergency.visitor().get("/login"))
	b := move(bob, emergency)
	b.want("another local user", 200, "Sign in to sidera")(b.get("/"))

	none := plain.with(func(o *Options) { o.Providers, o.NoLocal = []signin.Provider{c}, true })
	a = move(admin, none)
	a.want("nobody local", 200, "With the account of: Example account")(a.get("/"))
	a.want("nor by hand", 422, "choose how")(a.post("/login", "provider", "local", "name", "admin", "password", password))
	alice = move(alice, plain)
	alice.want("the provider is gone from the configuration", 200, "Sign in to sidera")(alice.get("/"))
	if _, err := New(Options{NoLocal: true}); err == nil {
		t.Error("a server that lets nobody in")
	}
}

// away is a provider that people sign in at. It believes whatever the browser
// comes back with, if the cookie is there.
type away struct{ at corp }

func (a *away) Name() string    { return "sso" }
func (a *away) Title() string   { return "Single sign-on" }
func (a *away) Allow() []string { return a.at.Allow() }

func (a *away) Begin(_ context.Context, callback string) (to, cookie string, err error) {
	if a.at.broken {
		return "", "", errors.New("no route to 192.0.2.1")
	}
	return callback + "?who=alice", "begun", nil
}

func (a *away) Finish(ctx context.Context, callback, cookie string, back url.Values) (store.Identity, []byte, string, error) {
	if cookie != "begun" || !strings.HasSuffix(callback, "/login/sso/callback") {
		return store.Identity{}, nil, "", signin.ErrDenied
	}
	if back.Get("who") == "nobody" {
		return store.Identity{}, nil, "", errors.New("a claim is missing")
	}
	id, state, err := a.Again(ctx, []byte(back.Get("who")))
	return id, state, "s-1", err
}

func (a *away) Again(ctx context.Context, state []byte) (store.Identity, []byte, error) {
	id, state, err := a.at.Again(ctx, state)
	id.Provider = "sso"
	return id, state, err
}

func (a *away) Ended(_ context.Context, message string) (subject, session string, err error) {
	if message != "signed" {
		return "", "", signin.ErrDenied
	}
	return "s-alice", "s-1", nil
}

func TestBrowserProvider(t *testing.T) {
	a := &away{at: corp{groups: map[string][]string{"alice": {"staff"}, "eve": {"others"}}}}
	plain := newSite(t)
	w := plain.with(func(o *Options) { o.Providers, o.NoLocal = []signin.Provider{a}, true })
	v := w.visitor()
	status, body := v.get("/")
	v.want("the way there", 200, `<a class="button" href="/login/sso">Single sign-on</a>`)(status, body)
	if strings.Contains(body, "password") {
		t.Error("a form that nobody can use")
	}
	v.want("a password for it", 422, "choose how")(v.post("/login", "provider", "sso", "name", "alice", "password", "x"))
	v.want("nobody's", 404, "no such thing")(v.get("/login/nobody"))
	v.want("nobody's callback", 404, "no such thing")(v.get("/login/nobody/callback"))
	v.want("out of the blue", 403, "did not succeed")(v.get("/login/sso/callback?who=alice"))
	v.want("there and back", 200, "alice (sso)")(v.get("/login/sso"))
	v.want("the cookie counts once", 403, "did not succeed")(w.visitor().get("/login/sso/callback?who=alice"))

	o := w.visitor()
	o.want("a sign-out of anybody's making", 400, "not a logout token")(o.post("/login/sso/ended", "logout_token", "x"))
	o.want("for nobody", 404, "")(o.post("/login/nobody/ended", "logout_token", "signed"))
	v.want("she goes on", 200, "alice (sso)")(v.get("/"))
	o.want("signed out at the provider", 200, "")(o.post("/login/sso/ended", "logout_token", "signed"))
	v.want("and here", 200, "Sign in to sidera")(v.get("/"))

	a.at.set(func() { a.at.broken = true })
	status, body = v.get("/login/sso")
	v.want("down", 503, "Single sign-on does not answer")(status, body)
	if strings.Contains(body, "192.0.2.1") {
		t.Error("the page tells strangers of the inside")
	}
	a.at.set(func() { a.at.broken = false })

	// between the two, the browser does not go where Begin says
	v.c.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	for who, status := range map[string]int{"eve": 403, "nobody": 503} {
		v.want("the way there", 303, "")(v.get("/login/sso"))
		v.want(who, status, "Sign in to sidera")(v.get("/login/sso/callback?who=" + who))
	}
}

// The form of the emergency user does not look like the way in for those who
// have an account at the provider.
func TestFormAside(t *testing.T) {
	a := &away{at: corp{groups: map[string][]string{"alice": {"staff"}}}}
	plain := newSite(t)
	w := plain.with(func(o *Options) { o.Providers, o.Emergency = []signin.Provider{a}, "admin" })
	v := w.visitor()
	v.want("folded away", 200, "<details><summary>Emergency user</summary>")(v.get("/login"))
	v.want("open with what was wrong", 403, "<details open>")(v.post("/login", "provider", "local", "name", "alice", "password", "x"))
	both := plain.with(func(o *Options) { o.Providers = []signin.Provider{a, &corp{}} }).visitor()
	if _, body := both.get("/login"); strings.Contains(body, "<details") {
		t.Error("the form is for people of a directory too")
	}
	if _, body := plain.visitor().get("/login"); strings.Contains(body, "<details") {
		t.Error("there is no other way in")
	}
}
