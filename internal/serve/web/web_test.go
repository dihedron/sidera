package web

import (
	"bufio"
	"bytes"
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/cookiejar"
	"net/http/httptest"
	"net/url"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"regexp"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/dihedron/sidera/internal/durability/dbos/dbostest"
	"github.com/dihedron/sidera/internal/module"
	"github.com/dihedron/sidera/internal/serve/store"
	"github.com/dihedron/sidera/internal/serve/worker"
)

// The test binary is the worker's child, as sidera is.
func TestMain(m *testing.M) {
	if os.Getenv("SERVE_TEST_CHILD") != "" {
		if err := worker.Child(os.Stdin, os.Stdout); err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(1)
		}
		os.Exit(0)
	}
	code := m.Run()
	dbostest.Remove()
	os.Exit(code)
}

const (
	password = "correct horse battery"
	token    = "a-long-secret-token"
)

var accounts atomic.Int64

// site is a server with a worker and a project.
type site struct {
	t       *testing.T
	s       *store.Store
	account string
	url     string
	first   string // the password of admin
	dir     string
	hold    atomic.Bool   // what the course asks for waits
	asked   chan struct{} // it waits
	answer  chan struct{} // closed: it waits no longer
	courses string        // the address that it asks
	deaf    atomic.Bool   // the channels take nothing
}

// Known are the channels of the worker: the site is its worker.Notifier.
func (w *site) Known() []store.Channel {
	return []store.Channel{{Name: "chat", Kind: "slack"}, {Name: "mail", Kind: store.SMTP, Domains: []string{"example.org"}}}
}

func (w *site) Send(context.Context, *store.Notice) (string, error) {
	if w.deaf.Load() {
		return "it did not answer in time", errors.New("timeout")
	}
	return "", nil
}

func newSite(t *testing.T) *site {
	t.Helper()
	pg := dbostest.Shared(t)
	t.Setenv("SERVE_TEST_CHILD", "1")
	t.Setenv("SERVE_TOKEN", token)
	w := &site{t: t, account: fmt.Sprintf("p%d", accounts.Add(1)), dir: t.TempDir(), asked: make(chan struct{}, 10), answer: make(chan struct{})}
	asked := httptest.NewServer(http.HandlerFunc(func(rw http.ResponseWriter, r *http.Request) {
		if w.hold.Load() {
			w.asked <- struct{}{}
			select {
			case <-w.answer:
			case <-r.Context().Done():
				return
			}
		}
		_, _ = io.WriteString(rw, "served "+r.URL.Path)
	}))
	t.Cleanup(asked.Close)
	w.courses = asked.URL
	w.do(os.CopyFS(w.dir, os.DirFS("testdata")))
	w.do(os.WriteFile(filepath.Join(w.dir, "sidera.yaml"), nil, 0o600))
	s, err := store.Open(t.Context(), pg.URL(), "", store.Options{})
	w.do(err)
	t.Cleanup(s.Close)
	w.s = s
	w.first, err = s.FirstUser(t.Context(), w.account, "admin")
	w.do(err)
	log := w.log()
	h, err := New(Options{Store: s, Account: w.account, Development: true, Version: "v0.0.0", Source: "https://example.org/source", Identity: true, Log: log})
	w.do(err)
	server := httptest.NewServer(h)
	t.Cleanup(server.Close)
	w.url = server.URL
	ctx, stop := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		defer close(done)
		_ = worker.Run(ctx, worker.Options{Store: s, Account: w.account, Command: []string{os.Args[0]}, AtOnce: 2, Dir: t.TempDir(), Git: &module.Git{AllowFile: true}, State: pg.URL(), Key: bytes.Repeat([]byte{7}, 32), Log: log, Stderr: t.Output(), Notices: w})
	}()
	t.Cleanup(func() { stop(); <-done })
	return w
}

func (w *site) log() *slog.Logger { return slog.New(slog.NewTextHandler(w.t.Output(), nil)) }

func (w *site) do(err error) {
	w.t.Helper()
	if err != nil {
		w.t.Fatal(err)
	}
}

// visitor is a browser without scripts.
type visitor struct {
	*site
	c *http.Client
}

func (w *site) visitor() *visitor {
	jar, err := cookiejar.New(nil)
	w.do(err)
	return &visitor{w, &http.Client{Jar: jar, Timeout: 30 * time.Second}}
}

func (v *visitor) read(r *http.Response, err error) (int, string) {
	v.t.Helper()
	v.do(err)
	defer func() { _ = r.Body.Close() }()
	b, err := io.ReadAll(r.Body)
	v.do(err)
	return r.StatusCode, string(b)
}

func (v *visitor) get(path string) (int, string) {
	v.t.Helper()
	return v.read(v.c.Get(v.url + path))
}

// post sends a form of name, value, ...
func (v *visitor) post(path string, fields ...string) (int, string) {
	v.t.Helper()
	form := url.Values{}
	for i := 0; i < len(fields); i += 2 {
		form.Set(fields[i], fields[i+1])
	}
	return v.read(v.c.PostForm(v.url+path, form))
}

// want is for the answer to a request.
func (v *visitor) want(what string, status int, text string) func(int, string) {
	v.t.Helper()
	return func(got int, body string) {
		v.t.Helper()
		if got != status || !strings.Contains(body, text) {
			v.t.Fatalf("%s: %d, want %d with %q:\n%s", what, got, status, text, body)
		}
	}
}

// signIn is a visitor who has signed in for the first time.
func (w *site) signIn(name, first string) *visitor {
	w.t.Helper()
	v := w.visitor()
	v.want("the first sign-in", 200, "Your password was set by an administrator")(v.post("/login", "name", name, "password", first))
	v.want("a new password", 200, "Latest runs")(v.post("/password", "old", first, "new", password, "again", password))
	return v
}

// furnish makes a project, a fleet and a voyage, through the pages.
func (v *visitor) furnish() {
	v.t.Helper()
	v.want("project", 200, v.dir)(v.post("/projects", "name", "ops", "directory", v.dir))
	project := v.find("/voyages/new", `<option value="(\d+)">ops<`)
	v.want("fleet", 200, "None.")(v.post("/fleets", "name", "web"))
	fleet := v.find("/fleets", `href="/fleets/(\d+)"`)
	v.want("group", 200, "None.")(v.post("/fleets/"+fleet+"/put", "kind", "group", "name", "eu", "more", `{"vars": {"zone": "eu"}}`))
	v.want("host", 200, "192.0.2.7")(v.post("/fleets/"+fleet+"/put", "kind", "host", "name", "web1", "address", "192.0.2.7", "groups", "eu", "more", `{"port": 2222}`))
	v.want("voyage", 200, "Reading the course")(v.post("/voyages", "name", "deploy", "project", project, "file", "main.star", "fleet", fleet, "params", "url="+v.courses+"\n"))
}

// find is the first group of the pattern in a page.
func (v *visitor) find(path, pattern string) string {
	v.t.Helper()
	_, body := v.get(path)
	m := regexp.MustCompile(pattern).FindStringSubmatch(body)
	if m == nil {
		v.t.Fatalf("no %s in %s:\n%s", pattern, path, body)
	}
	return m[1]
}

func TestSignIn(t *testing.T) {
	w := newSite(t)
	v := w.visitor()
	v.want("a stranger", 200, "Sign in to sidera")(v.get("/runs"))
	v.want("a wrong password", 403, "is wrong")(v.post("/login", "name", "admin", "password", "nonsense"))
	v = w.signIn("admin", w.first)
	v.want("home", 200, "Audit log")(v.get("/"))
	v.want("another password", 422, "differ")(v.post("/password", "old", password, "new", "one two three four", "again", "x"))
	v.want("sign out", 200, "Sign in to sidera")(v.post("/logout"))
	v.want("signed out", 200, "Sign in to sidera")(v.get("/"))

	// who must change the password may do nothing else
	n := w.visitor()
	admin := w.visitor()
	admin.want("sign in", 200, "Latest runs")(admin.post("/login", "name", "admin", "password", password))
	admin.want("add", 200, "bob")(admin.post("/users", "name", "bob", "password", password))
	n.want("bob", 200, "Your password was set by an administrator")(n.post("/login", "name", "bob", "password", password))
	n.want("bob goes on", 200, "Your password was set by an administrator")(n.get("/fleets"))
}

// A browser keeps the scripts, and asks each time whether they are still those.
func TestStatic(t *testing.T) {
	w := newSite(t)
	get := func(file, tag string) *http.Response {
		r, err := http.NewRequest(http.MethodGet, w.url+"/static/"+file, nil)
		w.do(err)
		r.Header.Set("If-None-Match", tag)
		a, err := http.DefaultClient.Do(r)
		w.do(err)
		_ = a.Body.Close()
		return a
	}
	a := get("app.js", `"of another version"`)
	tag := a.Header.Get("ETag")
	if a.StatusCode != 200 || a.Header.Get("Cache-Control") != "no-cache" || tag == "" || tag == get("styles.css", "").Header.Get("ETag") {
		t.Errorf("%d %v", a.StatusCode, a.Header)
	}
	if a := get("app.js", tag); a.StatusCode != http.StatusNotModified {
		t.Errorf("the same again: %d", a.StatusCode)
	}
	if a := get("none.js", ""); a.StatusCode != http.StatusNotFound || a.Header.Get("ETag") != "" {
		t.Errorf("no file: %d %v", a.StatusCode, a.Header)
	}
}

// the page of the API is for people who have signed in, and their session does
// not open the API itself
func TestAPIPage(t *testing.T) {
	w := newSite(t)
	for _, path := range []string{"/api-ui/", "/api-ui/openapi-ui.js"} {
		if _, body := w.visitor().get(path); !strings.Contains(body, `name="password"`) {
			t.Errorf("%s without signing in:\n%s", path, body)
		}
	}
	v := w.signIn("admin", w.first)
	v.want("the menu", 200, `<a href="/api-ui/">API</a>`)(v.get("/"))
	v.want("the page", 200, `id="startRun"`)(v.get("/api-ui/"))
	v.want("its script", 200, "fetch(")(v.get("/api-ui/openapi-ui.js"))
	v.want("its style", 200, "color-scheme")(v.get("/api-ui/openapi-ui.css"))
	v.want("the API with a session", 401, "no_token")(v.get("/api/v1/me"))
}

func TestHeaders(t *testing.T) {
	w := newSite(t)
	r, err := http.Get(w.url + "/login")
	w.do(err)
	body, err := io.ReadAll(r.Body)
	w.do(err)
	_ = r.Body.Close()
	csp := r.Header.Get("Content-Security-Policy")
	nonce := regexp.MustCompile(`'nonce-([^']+)'`).FindStringSubmatch(csp)
	if nonce == nil || strings.Contains(csp, "unsafe") || strings.Count(string(body), `nonce="`+nonce[1]+`"`) != 4 {
		t.Errorf("%s\n%s", csp, body)
	}
	for name, change := range map[string]func(*http.Request){
		"another site": func(r *http.Request) { r.Header.Set("Origin", "https://evil.example") },
		"another name": func(r *http.Request) { r.Host = "evil.example" },
	} {
		r, err := http.NewRequest(http.MethodPost, w.url+"/login", strings.NewReader("name=admin"))
		w.do(err)
		r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		change(r)
		a, err := http.DefaultClient.Do(r)
		w.do(err)
		_ = a.Body.Close()
		if a.StatusCode != http.StatusForbidden && a.StatusCode != http.StatusMisdirectedRequest {
			t.Errorf("%s: %d", name, a.StatusCode)
		}
	}
}

func TestRunAVoyage(t *testing.T) {
	w := newSite(t)
	v := w.signIn("admin", w.first)
	v.furnish()
	voyage := v.find("/", `href="/voyages/(\d+)"`)
	status, form := v.get("/voyages/" + voyage + "/form")
	for _, text := range []string{`name="p.size"`, "<option>large</option>", "Default: small", `placeholder="env:SERVE_TOKEN"`, "Read-only</span>", `<p class="summary">Asks a server for a page.</p>`, "&lt;img src=y", `<td class="mono">http.get</td>`, "All hosts that the course selects", "Enter a reference to a secret"} {
		if status != 200 || !strings.Contains(form, text) {
			t.Errorf("%d, no %s in\n%s", status, text, form)
		}
	}
	if strings.Contains(form, "p.url") {
		t.Errorf("a fixed parameter can be chosen:\n%s", form)
	}
	v.want("a secret as text", 422, "want a reference")(v.post("/voyages/"+voyage+"/runs", "mode", "simulate", "p.api_token", "hunter2"))
	v.want("a fixed value", 422, "the voyage sets")(v.post("/voyages/"+voyage+"/runs", "mode", "simulate", "p.url", "http://elsewhere"))
	v.want("simulate", 200, "simulate")(v.post("/voyages/"+voyage+"/runs", "mode", "simulate", "p.size", "large", "p.api_token", ""))
	run := v.find("/runs", `href="/runs/(\d+)"`)
	live := v.live(run)
	for _, text := range []string{"&lt;img src=x", "\u241b[31mred", "event: end"} {
		if !strings.Contains(live, text) {
			t.Errorf("no %q in\n%s", text, live)
		}
	}
	if strings.Contains(live, "<img") || strings.Contains(live, token) {
		t.Errorf("live:\n%s", live)
	}
	v.want("apply it", 200, "apply")(v.post("/runs/" + run + "/apply"))
	applied := v.find("/runs", `href="/runs/(\d+)"`)
	// a run can go on between the page and its stream: the stream begins with
	// the state if it is not the one on the page
	if _, body := v.get("/runs/" + run); !strings.Contains(body, `hx-sse:connect="/runs/`+run+`/live?state=succeeded"`) {
		t.Errorf("the page does not tell the stream what it shows:\n%s", body)
	}
	for state, want := range map[string]bool{"queued": true, "running": true, "succeeded": false} {
		if _, all := v.get("/runs/" + run + "/live?state=" + state); strings.Contains(all, "event: state") != want {
			t.Errorf("the page shows %s, and the stream of a run that succeeded says so: %v", state, !want)
		}
	}
	if live = v.live(applied); applied == run || !strings.Contains(live, "served /large") {
		t.Errorf("live of the run %s:\n%s", applied, live)
	}
	v.want("its state", 200, "succeeded")(v.get("/runs/" + applied + "/state"))
	v.want("what it returned", 200, "<pre>served /large</pre>")(v.get("/runs/" + applied))
	v.want("its hosts", 200, ">controller</span>")(v.get("/runs/" + applied))
	v.want("run it again", 200, "/voyages/"+voyage+"/form?again="+applied)(v.get(v.find("/runs/"+applied, `href="(/voyages/\d+\?again=\d+)"`)))
	v.want("with its values", 200, "<option selected>large</option>")(v.get("/voyages/" + voyage + "/form?again=" + applied))
	v.want("a run that is not there", 404, "no such thing")(v.get("/voyages/" + voyage + "/form?again=0"))
	for query, there := range map[string]bool{
		"state=succeeded": true, "state=failed": false, "text=LARGE": true, "text=nobody": false, "voyage=" + voyage + "&text=admin&state=succeeded": true,
	} {
		if status, body := v.get("/runs?" + query); status != 200 || strings.Contains(body, `href="/runs/`+applied+`"`) != there {
			t.Errorf("search %s: %d, want the run: %v\n%s", query, status, there, body)
		}
	}

	// changed, it is another one: what was simulated is not applied to it
	project, fleet := v.find("/voyages/"+voyage+"/edit", `<option value="(\d+)" selected>ops<`), v.find("/voyages/"+voyage+"/edit", `<option value="(\d+)" selected>web<`)
	v.want("the form has its values", 200, "url="+w.courses)(v.get("/voyages/" + voyage + "/edit"))
	v.want("no values", 422, "NAME=VALUE")(v.post("/voyages/"+voyage, "name", "deploy", "project", project, "file", "main.star", "fleet", fleet, "params", "url"))
	v.want("change", 200, "Voyage redeploy")(v.post("/voyages/"+voyage, "name", "redeploy", "project", project, "file", "main.star", "fleet", fleet, "limit", "host:web1", "params", "url="+w.courses+"\nsize=small"))
	v.want("apply what was simulated before", 409, "the voyage has changed")(v.post("/runs/" + run + "/apply"))
	if _, form := v.get("/voyages/" + voyage + "/form?again=" + applied); strings.Contains(form, "p.size") {
		t.Errorf("a value that is fixed now can be chosen:\n%s", form)
	}
	v.want("no such voyage", 404, "no such thing")(v.get("/voyages/0/edit"))
	v.want("cancel what ended", 409, "not in a state")(v.post("/runs/" + applied + "/cancel"))
	v.want("apply what was applied", 409, "not in a state")(v.post("/runs/" + applied + "/apply"))
	v.want("a fleet in use", 409, "still uses it")(v.post("/fleets/" + v.find("/fleets", `href="/fleets/(\d+)"`) + "/remove"))
	v.want("remove", 200, "No voyages.")(v.post("/voyages/" + voyage + "/remove"))
	v.want("its run", 200, "succeeded")(v.get("/runs/" + applied))
	v.want("the log", 200, "simulate")(v.get("/audit"))
}

// live reads the events of a run until the server ends them, and once more
// from the middle.
func (v *visitor) live(run string) string {
	v.t.Helper()
	_, all := v.get("/runs/" + run + "/live")
	ids := regexp.MustCompile(`(?m)^id: (.*)$`).FindAllStringSubmatch(all, -1)
	if len(ids) == 0 {
		v.t.Fatalf("no events of run %s:\n%s", run, all)
	}
	r, err := http.NewRequest(http.MethodGet, v.url+"/runs/"+run+"/live", nil)
	v.do(err)
	r.Header.Set("Last-Event-ID", ids[len(ids)-1][1])
	if _, rest := v.read(v.c.Do(r)); strings.Contains(rest, "data: <li") {
		v.t.Errorf("events twice:\n%s", rest)
	}
	return all
}

func TestCancel(t *testing.T) {
	w := newSite(t)
	v := w.signIn("admin", w.first)
	v.furnish()
	voyage := v.find("/", `href="/voyages/(\d+)"`)
	w.hold.Store(true)
	v.want("apply", 200, "apply")(v.post("/voyages/"+voyage+"/runs", "mode", "apply"))
	run := v.find("/runs", `href="/runs/(\d+)"`)
	select {
	case <-w.asked:
	case <-time.After(20 * time.Second):
		t.Fatal("the run does not start")
	}
	// the stream is there while the run goes on
	r, err := v.c.Get(v.url + "/runs/" + run + "/live")
	v.do(err)
	defer func() { _ = r.Body.Close() }()
	lines := bufio.NewScanner(r.Body)
	next := func(text string) {
		t.Helper()
		for lines.Scan() {
			if strings.Contains(lines.Text(), text) {
				return
			}
		}
		t.Fatalf("the stream ends without %q: %v", text, lines.Err())
	}
	next("data: <li")
	v.want("cancel", 200, "cancelling")(v.post("/runs/" + run + "/cancel"))
	next("event: state")
	next("event: end")
	v.want("interrupted", 200, "Resume")(v.get("/runs/" + run))
	close(w.answer)
	v.want("resume", 200, "Run "+run)(v.post("/runs/"+run+"/resume", "rerun", "yes"))
	v.live(run)
	v.want("done", 200, "succeeded")(v.get("/runs/" + run))
	v.want("give up what is done", 409, "not in a state")(v.post("/runs/" + run + "/give-up"))
}

// Each role reaches what it allows, and no more.
func TestRoles(t *testing.T) {
	w := newSite(t)
	admin := w.signIn("admin", w.first)
	admin.furnish()
	voyage, fleet, project := admin.find("/", `href="/voyages/(\d+)"`), admin.find("/fleets", `href="/fleets/(\d+)"`), admin.find("/voyages/new", `<option value="(\d+)">ops<`)
	admin.want("group", 200, "crew")(admin.post("/groups", "name", "crew"))
	group := admin.find("/people", `action="/groups/(\d+)/add"`)
	admin.want("bob", 200, "bob")(admin.post("/users", "name", "bob", "password", "first of bob's passwords"))
	bob := w.signIn("bob", "first of bob's passwords")
	admin.want("member", 200, "Remove bob from crew")(admin.post("/groups/"+group+"/add", "user", admin.find("/people", `<option value="(\d+)">bob<`)))

	// no page offers what is refused
	offers := func(path string, texts ...string) {
		t.Helper()
		for _, text := range texts {
			_, all := admin.get(path)
			if _, his := bob.get(path); !strings.Contains(all, text) || strings.Contains(his, text) {
				t.Errorf("%s: %q is for the administrator only\n%s", path, text, his)
			}
		}
	}
	admin.want("grant", 200, "Revoke")(admin.post("/grants/add", "who", "group "+group, "role", "viewer", "on", "account 0"))
	offers("/", "New voyage", "/people")
	offers("/projects", "New project", "Remove</button>")
	offers("/fleets", "New fleet")
	offers("/fleets/"+fleet, "Add or replace", "Remove the fleet")
	offers("/voyages/"+voyage, "Edit voyage", "Remove voyage")
	admin.want("revoke", 200, "People")(admin.post("/grants/take", "who", "group "+group, "role", "viewer", "on", "account 0"))

	reads := []string{"/voyages/" + voyage, "/voyages/" + voyage + "/form", "/voyages/" + voyage + "/edit", "/voyages/new", "/fleets/" + fleet, "/people", "/audit"}
	try := func() (out []int) {
		for _, path := range reads {
			status, _ := bob.get(path)
			out = append(out, status)
		}
		for _, p := range [][]string{
			{"/voyages/" + voyage + "/runs", "mode", "simulate"},
			{"/fleets/" + fleet + "/put", "kind", "host", "name", "web2"},
			{"/projects", "name", "more", "directory", "/srv/more"},
			{"/programs", "name", "ci"},
			{"/grants/add", "who", "group " + group, "role", "administrator", "on", "account 0"},
		} {
			status, _ := bob.post(p[0], p[1:]...)
			out = append(out, status)
		}
		return out
	}
	for _, c := range []struct {
		role, on string
		want     []int
	}{
		{"", "", []int{403, 403, 403, 403, 404, 403, 403, 403, 403, 403, 403, 403}},
		{"viewer", "voyage " + voyage, []int{200, 200, 403, 403, 404, 403, 403, 403, 403, 403, 403, 403}},
		{"operator", "voyage " + voyage, []int{200, 200, 403, 403, 404, 403, 403, 200, 403, 403, 403, 403}},
		{"administrator", "voyage " + voyage, []int{200, 200, 403, 403, 404, 403, 403, 200, 403, 403, 403, 403}},
		{"operator", "project " + project, []int{403, 403, 403, 403, 404, 403, 403, 403, 403, 403, 403, 403}},
		{"fleet manager", "fleet " + fleet, []int{403, 403, 403, 403, 200, 403, 403, 403, 200, 403, 403, 403}},
		{"approver", "account 0", []int{200, 200, 403, 403, 200, 403, 403, 403, 403, 403, 403, 403}},
	} {
		if c.role != "" {
			admin.want("grant", 200, "Revoke")(admin.post("/grants/add", "who", "group "+group, "role", c.role, "on", c.on))
		}
		if got := try(); fmt.Sprint(got) != fmt.Sprint(c.want) {
			t.Errorf("%s on %s: %v, want %v", c.role, c.on, got, c.want)
		}
		if c.role != "" {
			admin.want("revoke", 200, "People")(admin.post("/grants/take", "who", "group "+group, "role", c.role, "on", c.on))
		}
	}
	admin.want("the last administrator", 409, "no administrator left")(admin.post("/grants/take", "who", "user "+admin.find("/people", `name="who" value="user (\d+)"`), "role", "administrator", "on", "account 0"))
	id := admin.find("/people", `action="/users/(\d+)/password"`)
	admin.want("reset", 200, "must change")(admin.post("/users/"+id+"/password", "password", "another first password"))
	bob.want("his session ended", 200, "Sign in to")(bob.get("/"))
	admin.want("disable", 200, "Enable")(admin.post("/users/" + id + "/disable"))
	bob.want("disabled", 403, "is wrong")(bob.post("/login", "name", "bob", "password", "another first password"))
	admin.want("nonsense", 404, "no such thing")(admin.post("/users/" + id + "/promote"))
	admin.want("take out", 200, ">none</span>")(admin.post("/groups/"+group+"/take", "user", id))
}

// What the pages add, they change and remove.
func TestThings(t *testing.T) {
	w := newSite(t)
	v := w.signIn("admin", w.first)
	v.want("project", 200, v.dir)(v.post("/projects", "name", "ops", "directory", v.dir))
	project := v.find("/fleets", `<option value="(\d+)">the project ops<`)
	v.want("a project of words", 422, "")(v.post("/fleets", "name", "web", "project", "ops", "source", "fleet.star"))
	v.want("a file outside", 422, "")(v.post("/fleets", "name", "web", "project", project, "source", "../fleet.star"))
	v.want("its fleet", 200, "fleet.star")(v.post("/fleets", "name", "web", "project", project, "source", "fleet.star"))
	v.want("a project in use", 409, "still uses it")(v.post("/projects/" + project + "/remove"))
	v.want("remove", 200, "No fleets.")(v.post("/fleets/" + v.find("/fleets", `href="/fleets/(\d+)"`) + "/remove"))
	v.want("remove", 200, "No projects.")(v.post("/projects/" + project + "/remove"))

	v.want("fleet", 200, "None.")(v.post("/fleets", "name", "own"))
	fleet := "/fleets/" + v.find("/fleets", `href="/fleets/(\d+)"`)
	for _, more := range []string{"null", "[]", "{"} {
		v.want("settings "+more, 422, "want a JSON object")(v.post(fleet+"/put", "kind", "host", "name", "web1", "more", more))
	}
	v.want("group", 200, "eu")(v.post(fleet+"/put", "kind", "group", "name", "eu"))
	for range perPage {
		v.want("host", 200, "web1")(v.post(fleet+"/put", "kind", "host", "name", "web1", "address", "192.0.2.7"))
	}
	v.want("take the host", 200, "None.")(v.post(fleet+"/take", "kind", "host", "name", "web1"))
	if _, body := v.get(fleet); strings.Contains(body, "192.0.2.7") {
		t.Errorf("the host is still there:\n%s", body)
	}
	v.want("take what is not there", 404, "no such thing")(v.post(fleet+"/take", "kind", "host", "name", "web1"))
	v.want("take the group", 200, "None.")(v.post(fleet+"/take", "kind", "group", "name", "eu"))
	v.want("the oldest entries", 200, "add project")(v.get("/audit?before=" + v.find("/audit", `before=(\d+)`)))
	v.want("not a number", 404, "no such thing")(v.get("/fleets/web"))
}

// A program gets a token on its page, which is shown once, and calls the API
// with it. The API knows no cookie, and the pages know no token.
func TestPrograms(t *testing.T) {
	w := newSite(t)
	v := w.signIn("admin", w.first)
	v.want("program", 200, "No tokens.")(v.post("/programs", "name", "ci-shop"))
	page := v.find("/people", `href="(/programs/\d+)"`)
	v.want("days", 422, "how many days")(v.post(page+"/tokens", "name", "build", "days", "many"))
	v.want("networks", 422, "want one such as")(v.post(page+"/tokens", "name", "build", "days", "90", "networks", "home"))
	_, body := v.post(page+"/tokens", "name", "build", "days", "90", "networks", "127.0.0.0/8 ::1")
	made := regexp.MustCompile(`sidera_[A-Z2-7]{52}`).FindString(body)
	if made == "" || !strings.Contains(body, "not shown again") {
		t.Fatalf("no token:\n%s", body)
	}
	if _, body := v.get(page); strings.Contains(body, made) || !strings.Contains(body, "127.0.0.0/8") {
		t.Errorf("the page afterwards:\n%s", body)
	}
	call := func(v *visitor, path string) (int, string) {
		r, err := http.NewRequestWithContext(t.Context(), http.MethodGet, v.url+path, nil)
		w.do(err)
		r.Header.Set("Authorization", "Bearer "+made)
		return v.read(v.c.Do(r))
	}
	v.want("the token", 200, `"name":"ci-shop"`)(call(w.visitor(), "/api/v1/me"))
	// with a role, it starts a voyage and waits for its end, as a build server does
	v.furnish()
	voyage := v.find("/", `href="/voyages/(\d+)"`)
	v.want("grant", 200, "ci-shop")(v.post("/grants/add", "who", "user "+strings.TrimPrefix(page, "/programs/"), "role", "operator", "on", "voyage "+voyage))
	r, err := http.NewRequestWithContext(t.Context(), http.MethodPost, w.url+"/api/v1/voyages/"+voyage+"/runs", strings.NewReader(`{"mode": "apply", "params": {"size": "large"}}`))
	w.do(err)
	r.Header.Set("Authorization", "Bearer "+made)
	r.Header.Set("Content-Type", "application/json")
	status, body := w.visitor().read(http.DefaultClient.Do(r))
	run := regexp.MustCompile(`"id":(\d+)`).FindStringSubmatch(body)
	if status != 201 || run == nil {
		t.Fatalf("start: %d %s", status, body)
	}
	v.want("the course", 200, `"name":"size"`)(call(w.visitor(), "/api/v1/voyages/"+voyage+"/course"))
	v.want("wait for the run", 200, `"state":"succeeded"`)(call(w.visitor(), "/api/v1/runs/"+run[1]+"?wait=25"))
	v.want("its page", 200, "ci-shop/build")(v.get("/runs/" + run[1]))
	v.want("a session at the API", 401, "no_token")(v.get("/api/v1/me"))
	v.want("a token at the pages", 200, "Sign in to sidera")(call(w.visitor(), "/runs"))
	v.want("take away", 200, "No tokens.")(v.post(v.find(page, `action="(/programs/\d+/tokens/\d+/remove)"`)))
	v.want("taken away", 401, "invalid_token")(call(w.visitor(), "/api/v1/me"))
	v.want("no token", 404, "no such thing")(v.post(page + "/tokens/x/remove"))
	v.want("no program", 404, "no such thing")(v.get("/programs/0"))
	v.want("disable", 200, "Enable")(v.post(strings.Replace(page, "programs", "users", 1) + "/disable"))
	v.want("disabled", 200, "Its tokens do not work")(v.get(page))
}

const address = "https://git.example/ops.git"

// commit commits the files of the site, whose directory Git finds at address.
func (w *site) commit(subject string) string {
	w.t.Helper()
	if _, err := exec.LookPath("git"); err != nil {
		w.t.Skip("no git")
	}
	settings := filepath.Join(w.t.TempDir(), "gitconfig")
	w.do(os.WriteFile(settings, []byte("[user]\n\tname = t\n\temail = t@example.invalid\n[url \"file:///"+strings.TrimPrefix(filepath.ToSlash(w.dir), "/")+"\"]\n\tinsteadOf = "+address+"\n"), 0o600))
	w.t.Setenv("GIT_CONFIG_GLOBAL", settings)
	var out []byte
	for _, args := range [][]string{{"init", "-q", "-b", "main"}, {"add", "-A"}, {"commit", "-q", "-m", subject}, {"rev-parse", "HEAD"}} {
		cmd := exec.Command("git", args...)
		cmd.Dir = w.dir
		var err error
		if out, err = cmd.CombinedOutput(); err != nil {
			w.t.Fatalf("git %v: %v: %s", args, err, out)
		}
	}
	return strings.TrimSpace(string(out))
}

// looked waits until a worker has looked for commits.
func (v *visitor) looked(project string) string {
	v.t.Helper()
	for range 200 {
		if _, body := v.get(project); !strings.Contains(body, "checking for new commits") {
			return body
		}
		time.Sleep(50 * time.Millisecond)
	}
	v.t.Fatal("nobody looks at the project")
	return ""
}

func TestGitProject(t *testing.T) {
	w := newSite(t)
	first := w.commit("<b>first</b>")
	v := w.signIn("admin", w.first)
	v.want("neither", 422, "fill in one")(v.post("/projects", "name", "ops"))
	v.want("both", 422, "fill in one")(v.post("/projects", "name", "ops", "url", address, "directory", w.dir))
	v.want("a password", 422, "credential helper")(v.post("/projects", "name", "ops", "url", "https://a:b@git.example/ops.git"))
	v.want("add", 200, "Project ops")(v.post("/projects", "name", "ops", "url", address))
	id := v.find("/projects", `href="/projects/(\d+)"`)
	project := "/projects/" + id
	page := v.looked(project)
	for _, text := range []string{first, "&lt;b&gt;first&lt;/b&gt;", "All its files", "&#43;def main(ctx):", "Approve</button>", "no commit is approved"} {
		if !strings.Contains(page, text) {
			t.Fatalf("no %q in\n%s", text, page)
		}
	}
	v.want("fleet", 200, "None.")(v.post("/fleets", "name", "web"))
	fleet := v.find("/fleets", `href="/fleets/(\d+)"`)
	v.want("voyage", 200, "deploy")(v.post("/voyages", "name", "deploy", "project", id, "file", "main.star", "fleet", fleet, "params", "url="+w.courses))
	voyage := v.find("/", `href="/voyages/(\d+)"`)
	v.want("no commit yet", 422, "no commit of the project")(v.post("/voyages/"+voyage+"/runs", "mode", "simulate"))
	v.want("approve", 200, "in use</span>")(v.post(project+"/approve", "commit", first, "base", ""))
	v.want("simulate", 200, first)(v.post("/voyages/"+voyage+"/runs", "mode", "simulate"))
	run := v.find("/runs", `href="/runs/(\d+)"`)
	v.live(run)

	w.do(os.WriteFile(filepath.Join(w.dir, "README"), []byte("second\n"), 0o600))
	second := w.commit("second")
	v.want("look", 200, "Project ops")(v.post(project + "/look"))
	if page = v.looked(project); !strings.Contains(page, "Changes since "+first[:12]) || !strings.Contains(page, "&#43;second") {
		t.Errorf("%s", page)
	}
	v.want("seen against nothing", 409, "look again")(v.post(project+"/approve", "commit", second, "base", ""))
	v.want("approve", 200, "Roll back to this commit")(v.post(project+"/approve", "commit", second, "base", first))
	v.want("apply what was simulated before", 409, "simulate it again")(v.post("/runs/" + run + "/apply"))
	v.want("without approval", 200, "Require approval")(v.post(project+"/approval", "by", "nobody"))
	v.want("a part of the page", 200, "in use</span>")(v.get(project + "/state"))
	v.want("no project", 403, "not allowed")(v.signInAs("bob").get(project))
}

// signInAs is a new user without rights.
func (v *visitor) signInAs(name string) *visitor {
	v.t.Helper()
	v.want("user", 200, name)(v.post("/users", "name", name, "password", "the first password of it"))
	return v.signIn(name, "the first password of it")
}

// After some wrong passwords the right one must wait too.
func TestSignInTooOften(t *testing.T) {
	w := newSite(t)
	for range 20 {
		if status, body := w.visitor().post("/login", "name", "admin", "password", "nonsense"); status == http.StatusTooManyRequests {
			if status, _ := w.visitor().post("/login", "name", "admin", "password", w.first); status != http.StatusTooManyRequests {
				t.Errorf("the right password: %d", status)
			}
			return
		} else if status != http.StatusForbidden {
			t.Fatalf("%d\n%s", status, body)
		}
	}
	t.Error("20 guesses, and no wait")
}

func TestVendored(t *testing.T) {
	b, err := files.ReadFile("static/VERSIONS")
	if err != nil {
		t.Fatal(err)
	}
	n := 0
	for line := range strings.Lines(string(b)) {
		f := strings.Fields(line)
		if strings.HasPrefix(line, "#") {
			continue
		}
		file, err := files.ReadFile("static/" + f[2])
		if sum := sha256.Sum256(file); err != nil || hex.EncodeToString(sum[:]) != f[3] {
			t.Errorf("%s is not that of VERSIONS: %v", f[2], err)
		}
		n++
	}
	if n != 3 {
		t.Errorf("%d files", n)
	}
}

func TestVisible(t *testing.T) {
	if got := visible("a\tb\n\x1b[1m\x00\u202e\u009b\x7f"); got != "a\tb\n\u241b[1m\u2400\uFFFD\uFFFD\u2421" {
		t.Errorf("%q", got)
	}
}

func TestShow(t *testing.T) {
	for raw, want := range map[string]string{
		`{"type":"op.end","attrs":{"op":"file.copy","host":"a","ok":true,"changed":true,"diff":"+x"}}`: "is-changed file.copy a changed +x",
		`{"type":"op.end","attrs":{"op":"cmd.run","ok":false,"error":"boom"}}`:                         "is-failed cmd.run  failed: boom ",
		`{"type":"op.end","attrs":{"op":"cmd.run","ok":true,"skipped":true}}`:                          "is-changed cmd.run  would run ",
		`{"type":"warn","attrs":{"msg":"careful"}}`:                                                    "is-changed warning  careful ",
		`{"type":"run.end","attrs":{"error":"it broke"}}`:                                              "is-failed end  it broke ",
		`{"type":"run.start","attrs":{"course":"main.star:main","mode":"check"}}`:                      " simulate  main.star:main ",
		`{"type":"run.start","attrs":{"course":"main.star:main","mode":"apply","resumed":true}}`:       " resume  main.star:main ",
		`{"type":"fleet.built","attrs":{"hosts":3}}`:                                                   " fleet  hosts: 3 ",
	} {
		h, ok, err := show([]byte(raw), map[string]*doing{})
		if got := strings.Join([]string{h.Class, h.What, h.Host, h.Text, h.Details}, " "); !ok || err != nil || got != want {
			t.Errorf("%s: %q, %v, want %q", raw, got, err, want)
		}
	}
	for raw, want := range map[string]string{
		`{"type":"op.end","attrs":{"op":"cmd.sh","ok":true,"out":{"stdout":"a\n","stderr":"b\n","exit_code":0}}}`: "cmd.sh|ok|a\n|b\n",
		`{"type":"op.end","attrs":{"op":"x.y","ok":true,"out":"text"}}`:                                           "x.y|ok||",
		`{"type":"op.end","attrs":{"op":"x.y","ok":true,"out":{"stdout":3}}}`:                                     "x.y|ok||",
	} {
		h, ok, err := show([]byte(raw), map[string]*doing{})
		if got := strings.Join([]string{h.What, h.Text, h.Stdout, h.Stderr}, "|"); !ok || err != nil || got != want {
			t.Errorf("%s: %q, %v, want %q", raw, got, err, want)
		}
	}
	for _, raw := range []string{`{"type":"exec"}`, `{"type":"exec","attrs":{"exit_code":0,"stdout":"x"}}`, `{"type":"exec","attrs":{"exit_code":1,"stdout":"x"}}`, `{"type":"log","attrs":{"level":"debug"}}`} {
		if _, ok, err := show([]byte(raw), map[string]*doing{}); ok || err != nil {
			t.Errorf("%s: %v, %v", raw, ok, err)
		}
	}
}

// A command that fails has one line, with what its script printed: not that of
// another task, nor that of the command before.
func TestShowFailed(t *testing.T) {
	tasks, got := map[string]*doing{}, ""
	for raw := range strings.Lines(testFile("failed.jsonl")) {
		h, ok, err := show([]byte(raw), tasks)
		if err != nil {
			t.Fatal(err)
		}
		if ok {
			got += strings.Join([]string{h.Host, h.Text, h.Stdout, h.Stderr}, "|") + "\n"
		}
	}
	if want := "b|failed: no|of b|\na|failed: exit code 7|partly|it broke\na|failed: timeout||\na|ok||\na|failed: later||\n"; got != want {
		t.Errorf("got\n%swant\n%s", got, want)
	}
}

// No path takes the browser to another server.
func TestToStaysHere(t *testing.T) {
	for to, want := range map[string]string{"/runs/1": "/runs/1", "//evil.example/x": "/evil.example/x", `/\evil.example`: "/evil.example", "https://evil.example": "/https://evil.example"} {
		for _, header := range []string{"", "true"} {
			r, w := httptest.NewRequest("GET", "/", nil), httptest.NewRecorder()
			r.Header.Set("HX-Request", header)
			(&server{}).to(w, r, to)
			if got := cmp.Or(w.Header().Get("HX-Redirect"), w.Header().Get("Location")); path.Clean(got) != path.Clean(want) || strings.HasPrefix(got, "//") {
				t.Errorf("%q leads to %q, want %q", to, got, want)
			}
		}
	}
}
