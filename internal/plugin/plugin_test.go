package plugin

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"go.starlark.net/starlark"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"github.com/dihedron/sidera/internal/config"
	"github.com/dihedron/sidera/internal/durability/durabilitytest"
	"github.com/dihedron/sidera/internal/event"
	"github.com/dihedron/sidera/internal/fleet"
	"github.com/dihedron/sidera/internal/lang"
	"github.com/dihedron/sidera/internal/redact"
	"github.com/dihedron/sidera/internal/sched"
	"github.com/dihedron/sidera/internal/secret"
	pluginv1 "github.com/dihedron/sidera/pkg/plugin/v1"
	"github.com/dihedron/sidera/pkg/sdk"
)

// files is a Transport over a map: the hosts of the tests.
type files struct {
	mu     sync.Mutex
	m      map[string]string
	become []string
}

func (f *files) Exec(_ context.Context, _ *fleet.Host, become string, r *pluginv1.ExecRequest) (*pluginv1.ExecResponse, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.become = append(f.become, become)
	s, ok := f.m[r.GetArgs()[0]]
	if !ok {
		return &pluginv1.ExecResponse{ExitCode: 3, Records: []*pluginv1.Record{{Type: "out", Key: "k"}}}, nil
	}
	return &pluginv1.ExecResponse{Stdout: []byte(s)}, nil
}

func (f *files) Put(_ context.Context, _ *fleet.Host, _ string, h *pluginv1.PutHeader, data io.Reader) error {
	b, err := io.ReadAll(data)
	f.mu.Lock()
	defer f.mu.Unlock()
	if err == nil {
		f.m[h.GetPath()] = string(b)
	}
	return err
}

func (f *files) Get(_ context.Context, _ *fleet.Host, _, path string, w io.Writer) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	_, err := io.WriteString(w, f.m[path])
	return err
}

func (f *files) Features(context.Context, *fleet.Host, []string) (map[string]string, error) {
	return map[string]string{"sh": "/bin/sh"}, nil
}

type sink struct {
	mu  sync.Mutex
	got []event.Event
}

func (s *sink) Write(e event.Event) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.got = append(s.got, e)
	return nil
}
func (s *sink) Close() error { return nil }

func (s *sink) text() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	b, _ := json.Marshal(s.got)
	return string(b)
}

// run runs main of src against the demo plugin, in-process.
func run(t *testing.T, tr Transport, src string) (starlark.Value, *sink, error) {
	t.Helper()
	out := &sink{}
	red := redact.New()
	bus := event.NewBus("20261219T080000Z-000000", red, nil, out)
	set, err := Embed(t.Context(), demo(), Options{Events: bus, Transport: tr})
	if err != nil {
		t.Fatal(err)
	}
	defer set.Close()
	v, err := runSet(t, set, bus, red, src)
	return v, out, err
}

func runSet(t *testing.T, set *Set, bus *event.Bus, red *redact.Redactor, src string, so ...sched.Options) (starlark.Value, error) {
	t.Helper()
	dir := t.TempDir()
	file := filepath.Join(dir, "main.star")
	if err := os.WriteFile(file, []byte("load(\"@op//demo\", \"demo\")\nload(\"@op//cloud\", \"cloud\")\n"+src), 0o600); err != nil {
		t.Fatal(err)
	}
	b := fleet.NewBuilder()
	for _, n := range []string{"a", "b", "c"} {
		if err := b.AddHost(fleet.Spec{Name: n}); err != nil {
			t.Fatal(err)
		}
	}
	inv, err := b.Build()
	if err != nil {
		t.Fatal(err)
	}
	l, err := lang.NewLoader(lang.LoaderOptions{Root: dir, Ops: set.Ops})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = l.Close() }()
	p, err := lang.Load(l, file, "")
	if err != nil {
		return nil, err
	}
	store := secret.Resolver{LookUp: func(n string) (string, bool) {
		v, ok := map[string]string{"PW": "s3cr3t-value", "BAD": "wr0ng-value"}[n]
		return v, ok
	}}
	o := lang.RunOptions{Now: time.Now(), Fleet: inv, Events: bus, Resolve: store.Resolve, Protect: red.Add}
	if len(so) > 0 {
		o.Sched = so[0]
	}
	return p.Run(t.Context(), o)
}

// ends is a Transport that notes the scriptlets run at the end of a run.
type ends struct {
	files
	did []string
}

func (e *ends) Exec(_ context.Context, _ *fleet.Host, _ string, r *pluginv1.ExecRequest) (*pluginv1.ExecResponse, error) {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.did = append(e.did, r.GetArgs()[0])
	return &pluginv1.ExecResponse{}, nil
}

// TestLeave: what the calls leave for the end of the run is left again by a
// run that goes on, and done once, when it ends.
func TestLeave(t *testing.T) {
	tape := durabilitytest.New(1)
	src := "def main(ctx):\n    demo.scratch(ctx.fleet.host(\"a\"))\n    demo.scratch(ctx.fleet.host(\"b\"))\n"
	for _, want := range []string{"", "clean b, clean a"} {
		tr, red, out := &ends{}, redact.New(), &sink{}
		bus := event.NewBus("20261219T080000Z-000000", red, nil, out)
		set, err := Embed(t.Context(), demo(), Options{Events: bus, Transport: tr})
		if err != nil {
			t.Fatal(err)
		}
		if _, err = runSet(t, set, bus, red, src, sched.Options{Durability: tape}); err != nil {
			if want != "" || !errors.Is(err, durabilitytest.ErrCut) {
				t.Error(err)
			}
			set.Leave()
		} else if want == "" {
			t.Error("the run was not cut")
		}
		set.Close()
		if got := strings.Join(tr.did, ", "); got != want {
			t.Errorf("did %q at the end, want %q", got, want)
		}
		if n := strings.Count(out.text(), `"at_end":true`); n != len(tr.did) {
			t.Errorf("%d events say that they are for the end, of %d", n, len(tr.did))
		}
		tape.Cut = 0
	}
}

// refusing is a sink of events that fails.
type refusing struct{}

func (refusing) Emit(string, event.Type, map[string]any) error { return errors.New("no space") }

// TestWhatRan: the events say what ran, each text once and before what names it,
// with hosts in parallel too, and nothing of what may be secret.
func TestWhatRan(t *testing.T) {
	out, red := &sink{}, redact.New()
	red.Add("it's s3cret")
	bus := event.NewBus("20261219T080000Z-000000", red, nil, out)
	c := &callbacks{plugin: "demo", transport: &files{m: map[string]string{}}, events: bus, grants: map[string]*grant{}}
	r := &pluginv1.ExecRequest{
		Name: "look", Script: "echo it's s3cret\n" + strings.Repeat("# long\n", 4000), Args: []string{"a b", "it's s3cret"},
		Env: map[string]string{"B": "hidden-b", "A": "hidden-a"}, Stdin: []byte("hidden-c"),
	}
	var all sync.WaitGroup
	for range 20 {
		all.Go(func() {
			if _, err := c.exec(t.Context(), &grant{scope: lang.Scope{TaskID: "main"}}, r); err != nil {
				t.Error(err)
			}
		})
	}
	all.Wait()
	if len(out.got) != 21 || out.got[0].Type != event.Script {
		t.Fatalf("%d events, the first a %s", len(out.got), out.got[0].Type)
	}
	text, _ := out.got[0].Attrs["text"].(string)
	if !strings.HasPrefix(text, "echo ***\n") || len(text) < 28000 || out.got[0].Attrs["script_sha256"] != out.got[7].Attrs["script_sha256"] {
		t.Errorf("the text of %d bytes: %.40q", len(text), text)
	}
	if got := fmt.Sprint(out.got[7].Attrs["args"], out.got[7].Attrs["env"], out.got[7].Attrs["stdin_bytes"]); got != "[a b ***] [A B] 8" {
		t.Errorf("got %s", got)
	}
	if strings.Contains(out.text(), "hidden") || strings.Contains(out.text(), "s3cret") {
		t.Errorf("a secret in %s", out.text())
	}

	// nothing runs that cannot be recorded
	did := &ends{}
	c = &callbacks{transport: did, events: refusing{}}
	if _, err := c.exec(t.Context(), &grant{}, r); err == nil || len(did.did) > 0 {
		t.Errorf("%v, and %v ran", err, did.did)
	}
}

func TestOperations(t *testing.T) {
	tr := &files{m: map[string]string{}}
	v, out, err := run(t, tr, testFile("operations.star"))
	if err != nil {
		t.Fatal(err)
	}
	want := `[(True, True, False, 2, "content", "a", "demo.content"), (True, False, False, 2, "content", "a", "demo.content"), True, ["a", "b", "c"], False, None, "secret", "op:demo.keypair.private"]`
	if v.String() != want {
		t.Fatalf("got  %s\nwant %s", v, want)
	}
	if tr.m["/etc/x"] != "hi" {
		t.Fatalf("files %v", tr.m)
	}
	if !slices.Contains(tr.become, "www") {
		t.Fatalf("become %v", tr.become)
	}
	var types []string
	for _, e := range out.got {
		if e.TaskID == "main" && len(types) < 11 {
			types = append(types, string(e.Type))
		}
	}
	if got := strings.Join(types, " "); got != "task.start op.start exec script exec log exec exec op.end op.start exec" {
		t.Fatalf("events %s", got)
	}
	text := out.text()
	for _, w := range []string{`"name":"label"`, `"script":"read"`, `"put":"/etc/x"`, `"fields":{"path":"/etc/x"}`, `"args":{"auth":null`} {
		if !strings.Contains(text, w) {
			t.Errorf("no %s in %s", w, text)
		}
	}
	for _, w := range []string{`"features":["sh","no-such-tool"]`, `"args":["/etc/x"]`, `"bytes":2`, `"get":"/etc/x"`} {
		if !strings.Contains(text, w) {
			t.Errorf("no %s in %s", w, text)
		}
	}
	if strings.Contains(text, "generated-private-key") {
		t.Error("a generated secret reached the events")
	}
}

// Acceptance: a plugin never receives an unresolved secret, and what it
// receives is redacted wherever it shows up again.
func TestSecrets(t *testing.T) {
	v, out, err := run(t, &files{m: map[string]string{}}, testFile("secrets.star"))
	if err != nil {
		t.Fatal(err)
	}
	want := `["a /p present 644 s3cr3t-value 1m30s 0.5 [x y] u:s3cr3t-value s3cr3t-value", "denied", "demo.fails", "wrapped: no to s3cr3t-value", "s3cr3t-value"]`
	if v.String() != want {
		t.Fatalf("got  %s\nwant %s", v, want)
	}
	for _, s := range []string{"s3cr3t-value", "generated-private-key"} {
		if strings.Contains(out.text(), s) {
			t.Errorf("%s in the events: %s", s, out.text())
		}
	}
	if !strings.Contains(out.text(), "it is ***") {
		t.Errorf("no redacted warning in %s", out.text())
	}

	_, out, err = run(t, nil, "def main(ctx):\n    demo.say(secret = secret(\"env:NOPE\"))\n")
	if err == nil || !strings.Contains(err.Error(), "secret: secret env:NOPE: environment variable not set") {
		t.Fatalf("err = %v", err)
	}
	if strings.Contains(out.text(), "it is") {
		t.Fatal("the plugin was called without its secret")
	}
}

// Acceptance: arguments and results that break a schema are refused with the
// field path, before anything starts.
func TestRefused(t *testing.T) {
	for src, want := range map[string]string{
		`demo.content(h, path = 3)`:                                    "demo.content.path: want path, got int",
		`demo.content(h)`:                                              "demo.content: missing field path",
		`demo.content(h, path = "/x", pth = 1)`:                        "demo.content: unknown field pth",
		`demo.content(h, path = "/x", state = "gone")`:                 `demo.content.state: "gone" is not one of present, absent`,
		`demo.content(h, path = "/x", tags = ["a", 1])`:                "demo.content.tags[1]: want string, got int",
		`demo.content(h, path = "/x", auth = {"user": 1})`:             "demo.content.auth.user: want string, got int",
		`demo.content(h, path = "/x", auth = {"user": "u", "x": 1})`:   "demo.content.auth: unknown field x",
		`demo.content(h, path = "/x", keys = {"k": "plain"})`:          `demo.content.keys["k"]: want secret, got string`,
		`demo.content(h, path = "/x", token = "plain")`:                "demo.content.token: want secret, got string",
		`demo.content(h, path = "/x", mode = 1 << 70)`:                 "mode: integer 1180591620717411303424 out of range",
		`demo.content(h, "/x")`:                                        "want a host and then arguments by name, got 2",
		`demo.content(ctx.fleet.all(), path = "/x")`:                   "want a host, got hostset",
		`demo.keypair(h)`:                                              "arguments are given by name",
		`demo.content(h, path = "/x", _timeout = "x")`:                 "_timeout: invalid duration",
		`demo.content(h, path = "/x", _timeout = 3)`:                   "_timeout: want a duration",
		`demo.content(h, path = "/x", _check = True)`:                  "check mode is not available yet",
		`demo.content(h, path = "/x", _check = 1)`:                     "_check: want True or False",
		`demo.content(h, path = "/x", _name = 1)`:                      "_name: want a string",
		`demo.content(h, path = "/x", _become = "a b")`:                "_become: want a user name",
		`demo.content(h, path = "/x", _become = 1)`:                    "_become: want True, False or a user name",
		`demo.content(h, path = "/x", _sudo = True)`:                   "unknown option _sudo",
		`demo.keypair(_become = True)`:                                 "_become is for operations on hosts",
		`demo.keep(h, _become = False)`:                                "needs _become",
		`demo.liar()`:                                                  `broke its contract: output: demo.liar.mode: "c" is not one of a, b`,
		`demo.panics()`:                                                "panic: boom",
		`demo.hangs(_timeout = "50ms")`:                                "timed out after 50ms",
		`cloud.item(h, name = "x")`:                                    "want an endpoint, got host",
		`cloud.connect(url = "u", password = "plain")`:                 "cloud.connect.password: want secret, got string",
		`cloud.connect(url = "u", password = secret("env:PW")) == ep`:  "endpoints cannot be compared",
		`[demo.keep(h, _become = True), demo.reuse(h)]`:                "invalid handle",
		`host("z", vars = {"k": demo.keypair().out.private})`:          "a secret made by an operation or a template cannot be kept here",
		`demo.content(host("z"), path = "/x", _check = False).out.nop`: "no .nop",
	} {
		_, _, err := run(t, &files{m: map[string]string{}}, "def main(ctx):\n    h = ctx.fleet.host(\"a\")\n    ep = cloud.connect(url = \"v\", password = secret(\"env:PW\"))\n    return "+src+"\n")
		if err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%s\n got %v\nwant %s", src, err, want)
		}
	}
	// not while a module loads
	_, _, err := run(t, nil, "x = demo.keypair()\ndef main(ctx):\n    pass\n")
	if err == nil || !strings.Contains(err.Error(), "only available while a course is applied") {
		t.Errorf("at load time: %v", err)
	}
}

func TestErrorKinds(t *testing.T) {
	v, out, err := run(t, nil, testFile("error-kinds.star"))
	if err != nil {
		t.Fatal(err)
	}
	if want := `[("plugin_contract", "", "demo.liar"), ("plugin", "", "demo.panics"), ("unreachable", "a", "demo.content"), ("timeout", "-", "demo.hangs")]`; v.String() != want {
		t.Fatalf("got  %s\nwant %s", v, want)
	}
	if s := out.text(); !strings.Contains(s, `"error_kind":"unreachable"`) || !strings.Contains(s, `"state_unknown":true`) {
		t.Fatalf("events %s", s)
	}
}

func TestEndpoints(t *testing.T) {
	v, out, err := run(t, nil, testFile("endpoints.star"))
	if err != nil {
		t.Fatal(err)
	}
	if want := `[endpoint("prod"), "prod", "demo", [1, 1, 1], 1, "endpoint_unreachable", False]`; v.String() != want {
		t.Fatalf("got  %s\nwant %s", v, want)
	}
	s := out.text()
	if !strings.Contains(s, "wrong password ***") || strings.Contains(s, "wr0ng-value") {
		t.Errorf("events %s", s)
	}
	if !strings.Contains(s, "cannot close endpoint") || !strings.Contains(s, "will not close") {
		t.Errorf("no warning about the endpoint that did not close: %s", s)
	}
}

// --- Child processes ---

// project makes a project and a data directory, and a copy of the test
// binary to install.
func newProject(t *testing.T) (Options, string) {
	t.Helper()
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("SR_TEST_SECRET", "x")
	return Options{Root: t.TempDir(), DataDir: t.TempDir()}, exe
}

func TestInstallAndRun(t *testing.T) {
	o, exe := newProject(t)
	ctx := t.Context()
	if err := Install(ctx, o, "demo", "1.2.3", exe); err != nil {
		t.Fatal(err)
	}
	if err := Install(ctx, o, "demo", "1.2.3", exe); err != nil {
		t.Fatalf("again: %v", err)
	}
	if ss, err := Statuses(o); err != nil || len(ss) != 1 || ss[0].State != "ok" {
		t.Fatalf("status %v, %v", ss, err)
	}

	out, red := &sink{}, redact.New()
	bus := event.NewBus("20261219T080000Z-000000", red, nil, out)
	o.Events, o.Transport = bus, &files{m: map[string]string{}}
	set, err := Open(ctx, o)
	if err != nil {
		t.Fatal(err)
	}
	defer set.Close()
	if i := set.Info(); len(i) != 2 || i[0].Name != "std" || i[1].Version != "1.2.3" || i[1].SHA256 == "" {
		t.Fatalf("info %v", i)
	}
	v, err := runSet(t, set, bus, red, testFile("process.star"))
	if err != nil {
		t.Fatal(err)
	}
	if want := `[True, 300000, True, "plugin", False]`; v.String() != want {
		t.Fatalf("got %s, want %s", v, want)
	}
	if len(out.text()) > 200_000 {
		t.Errorf("events of %d bytes: long text was not cut", len(out.text()))
	}
}

// A plugin starts in the project, where its project_file paths start.
func TestStartsInProject(t *testing.T) {
	o, exe := newProject(t)
	if err := Install(t.Context(), o, "demo", "1.2.3", exe); err != nil {
		t.Fatal(err)
	}
	red := redact.New()
	o.Events = event.NewBus("20261219T080000Z-000000", red, nil, &sink{})
	set, err := Open(t.Context(), o)
	if err != nil {
		t.Fatal(err)
	}
	defer set.Close()
	v, err := runSet(t, set, o.Events.(*event.Bus), red, "def main(ctx):\n    return demo.cwd().out.text\n")
	if err != nil {
		t.Fatal(err)
	}
	want, _ := filepath.EvalSymlinks(o.Root)
	if got, _ := filepath.EvalSymlinks(string(v.(starlark.String))); got != want {
		t.Errorf("the plugin runs in %s, not in the project %s", got, want)
	}
}

func TestFleetSource(t *testing.T) {
	o, exe := newProject(t)
	if err := Install(t.Context(), o, "demo", "1.2.3", exe); err != nil {
		t.Fatal(err)
	}
	set, err := Open(t.Context(), o)
	if err != nil {
		t.Fatal(err)
	}
	defer set.Close()
	inv, err := lang.LoadFleetSources([]string{"plugin:demo"}, 0, func(b *fleet.Builder, n string) error { return set.List(t.Context(), b, n) })
	if err != nil {
		t.Fatal(err)
	}
	h := inv.Host("vm-1")
	if h == nil || h.Address != "10.0.0.1" || h.Port != 2222 || h.Vars["env"] != "prod" {
		t.Fatalf("host %+v", h)
	}
	if h := inv.Host("vm-2"); h == nil || h.Address != "" || h.Unreachable != "plugin demo: no address yet" {
		t.Fatalf("unreachable host %+v", h)
	}
	for n, want := range map[string]string{"nope": "no plugin", "std": "not a fleet source"} {
		if err := set.List(t.Context(), fleet.NewBuilder(), n); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%s: %v", n, err)
		}
	}
	if _, err := lang.LoadFleet([]string{"plugin:demo"}, 0); err == nil {
		t.Error("a plugin source without plugins")
	}
}

// A source may name a jump host and secrets; the project says which secrets.
func TestFleetSourceAccess(t *testing.T) {
	for name, c := range map[string]struct{ allow, jump, password, become, key, want string }{
		"allowed":         {`["vault:kv/hosts/", "env:SUDO"]`, "gate", "vault:kv/hosts/web#pw", "env:SUDO", "vault:kv/hosts/web#key", ""},
		"nothing given":   {"", "", "", "", "", ""},
		"none allowed":    {"", "", "vault:kv/hosts/web#pw", "", "", "host web: password: not one of the secrets that sources.cloud.secrets in sidera.yaml allows (it lists 0)"},
		"another":         {`["vault:kv/hosts/"]`, "", "", "vault:kv/admin#pw", "", "host web: become_password: not one of"},
		"another key":     {`["vault:kv/hosts/"]`, "", "", "", "vault:kv/admin#key", "host web: ssh_key: not one of"},
		"a way up":        {`["vault:kv/hosts/"]`, "", "vault:kv/hosts/../admin#pw", "", "", "password: not one of"},
		"a value":         {`["vault:kv/hosts/"]`, "", "hunter2", "", "", "password: want a reference to a secret"},
		"value, colon":    {`["vault:kv/hosts/"]`, "", "vault:hunter2", "", "", "password: not one of"},
		"unknown jump":    {"", "nobody", "", "", "", `host web: unknown jump host "nobody"`},
		"not a list":      {"vault:kv/", "", "", "", "", "sidera.yaml:3: sources.cloud.secrets: want a list"},
		"not a reference": {"[kv/hosts]", "", "", "", "", `sources.cloud.secrets: "kv/hosts": want the start of a secret reference`},
	} {
		t.Run(name, func(t *testing.T) {
			root := t.TempDir()
			conf := "sources:\n  cloud:\n"
			if c.allow != "" {
				conf += "    secrets: " + c.allow + "\n"
			} else {
				conf = ""
			}
			if err := os.WriteFile(filepath.Join(root, config.File), []byte(conf), 0o600); err != nil {
				t.Fatal(err)
			}
			cfg, err := config.Load(root)
			if err != nil {
				t.Fatal(err)
			}
			set, err := Embed(t.Context(), &sdk.Plugin{Name: "cloud", Version: "1.0.0", Sidera: "[0.1.0,)", Fleet: sdk.FleetList[none](func(context.Context, none) (*sdk.Fleet, error) {
				return &sdk.Fleet{Hosts: []sdk.FleetHost{{Name: "web", Address: "10.0.0.1", Jump: c.jump, Password: c.password, BecomePassword: c.become, SSHKey: c.key}, {Name: "gate"}}}, nil
			})}, Options{Root: root, Config: cfg})
			if err != nil {
				t.Fatal(err)
			}
			defer set.Close()
			inv, err := lang.LoadFleetSources([]string{"plugin:cloud"}, 0, func(b *fleet.Builder, n string) error { return set.List(t.Context(), b, n) })
			if c.want != "" {
				if err == nil || !strings.Contains(err.Error(), c.want) || strings.Contains(err.Error(), "hunter2") {
					t.Fatalf("%v, want %s", err, c.want)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if v := inv.Describe()[0]; v.Name != "web" || v.Jump != c.jump || v.Password != c.password || v.BecomePassword != c.become || v.SSHKey != c.key {
				t.Errorf("%+v", v)
			}
		})
	}
}

// Acceptance: an unpinned or mismatched plugin does not start.
func TestRefusesToStart(t *testing.T) {
	o, exe := newProject(t)
	ctx := t.Context()
	if err := Install(ctx, o, "demo", "1.2.3", exe); err != nil {
		t.Fatal(err)
	}
	good, err := os.ReadFile(filepath.Join(o.Root, Lockfile))
	if err != nil {
		t.Fatal(err)
	}
	path := Binary(o.DataDir, "demo", "1.2.3")
	open := func(want string) {
		t.Helper()
		set, err := Open(ctx, o)
		if err == nil {
			set.Close()
		}
		if err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("got %v, want %s", err, want)
		}
	}
	lock := func(s string) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(o.Root, Lockfile), []byte(s), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	state := func(want string) {
		t.Helper()
		if ss, err := Statuses(o); err != nil || ss[0].State != want {
			t.Errorf("status %v, %v, want %s", ss, err, want)
		}
	}

	// installed but not pinned: it is not there
	lock("")
	set, err := Open(ctx, o)
	if err != nil {
		t.Fatal(err)
	}
	if set.Operation("demo.content") != nil || set.Operation("cmd.run") == nil {
		t.Error("an unpinned plugin started, or std did not")
	}
	set.Close()

	// pinned for another platform only, then pinned for this one
	lock(strings.ReplaceAll(string(good), Platform, "plan9_mips"))
	open("not pinned for " + Platform)
	state("not pinned for " + Platform)
	if done, err := Relock(ctx, o, nil); err != nil || len(done) != 1 {
		t.Fatalf("Relock = %v, %v", done, err)
	}
	if l, err := ReadLock(o.Root); err != nil || len(l.Plugins[0].SHA256) != 2 {
		t.Fatalf("lock %v, %v", l, err)
	}
	if done, err := Relock(ctx, o, nil); err != nil || done != nil {
		t.Fatalf("Relock again = %v, %v", done, err)
	}

	// the binary changed
	lock(string(good))
	if err := os.Remove(path); err != nil { // not written in place: the kernel may still hold it as running
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte("something else"), 0o700); err != nil {
		t.Fatal(err)
	}
	open("does not match sidera.lock")
	state("does not match the lockfile")
	if err := Install(ctx, o, "demo", "1.2.3", exe); err == nil || !strings.Contains(err.Error(), "another binary is installed") {
		t.Errorf("Install over another binary: %v", err)
	}
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	open("not installed")
	state("not installed")
	if _, err := Relock(ctx, o, []Pin{{Name: "demo", Version: "1.2.3"}}); err == nil {
		t.Error("pinned what is not installed")
	}

	// the wrong name: refused, nothing left behind or pinned
	if err := Install(ctx, o, "other", "1.2.3", exe); err == nil || !strings.Contains(err.Error(), "says it is demo 1.2.3") {
		t.Errorf("another name: %v", err)
	}
	if _, err := os.Stat(Binary(o.DataDir, "other", "1.2.3")); err == nil {
		t.Error("a refused plugin stayed installed")
	}
	// not a plugin
	if runtime.GOOS != "windows" {
		sh := filepath.Join(t.TempDir(), "p")
		if err := os.WriteFile(sh, []byte("#!/bin/sh\necho not a plugin >&2\nexit 1\n"), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := Install(ctx, o, "other", "1.0.0", sh); err == nil || !strings.Contains(err.Error(), "not a plugin") {
			t.Errorf("a script: %v", err)
		}
	}
	for _, n := range [][2]string{{"../x", "1.0.0"}, {"x", "../1"}, {"std", "1.0.0"}, {"x", "v1.0.0"}} {
		if err := Install(ctx, o, n[0], n[1], exe); err == nil {
			t.Errorf("installed %v", n)
		}
	}
	if err := Install(ctx, o, "x", "1.0.0", filepath.Join(o.Root, "nope")); err == nil {
		t.Error("installed a missing file")
	}
}

func TestParseLock(t *testing.T) {
	h := strings.Repeat("a", 64)
	c := strings.Repeat("b", 40)
	for src, want := range map[string]string{
		`{"version":2}`:                 "version 2",
		`{"plugin":[]}`:                 "unknown field",
		`{} {}`:                         "more than one",
		`{"plugins":[{"name":"../x"}]}`: "invalid plugin name",
		`{"plugins":[{"name":"x"}]}`:    "invalid version",
		`{"plugins":[{"name":"x","version":"1.0.0","sha256":{"a":"b"}}]}`:                               "invalid SHA-256",
		`{"plugins":[{"name":"x","version":"1.0.0"},{"name":"x","version":"1.0.0"}]}`:                   "pinned twice",
		`{"version":1,"plugins":[{"name":"x","version":"1.0.0","sha256":{"linux_amd64":"` + h + `"}}]}`: "",
		" \n": "",
		`{"modules":[{"repo":"github.com/o/r","ref":"v1","commit":"` + c + `","sha256":"` + h + `"}]}`:        "",
		`{"modules":[{"repo":"github.com/o/r","ref":"` + c + `","commit":"` + c + `","sha256":"` + h + `"}]}`: "",
		`{"modules":[{"repo":"localhost/o/r","ref":"v1","commit":"` + c + `","sha256":"` + h + `"}]}`:         "invalid repository",
		`{"modules":[{"repo":"github.com:22/o/r","ref":"v1"}]}`:                                               "invalid repository",
		`{"modules":[{"repo":"github.com/o/../r","ref":"v1"}]}`:                                               "invalid repository",
		`{"modules":[{"repo":"github.com/o/r/s","ref":"v1"}]}`:                                                "invalid repository",
		`{"modules":[{"repo":"github.com/-o/r","ref":"v1"}]}`:                                                 "invalid repository",
		`{"modules":[{"repo":"github.com/o/r","ref":"-v1"}]}`:                                                 "invalid ref",
		`{"modules":[{"repo":"github.com/o/r","ref":"a..b"}]}`:                                                "invalid ref",
		`{"modules":[{"repo":"github.com/o/r","ref":"v1@{0}"}]}`:                                              "invalid ref",
		`{"modules":[{"repo":"github.com/o/r","ref":"v1","commit":"abc","sha256":"` + h + `"}]}`:              "invalid commit",
		`{"modules":[{"repo":"github.com/o/r","ref":"v1","commit":"` + c + `","sha256":"` + h + `"},{"repo":"github.com/o/r","ref":"v1","commit":"` + c + `","sha256":"` + h + `"}]}`: "pinned twice",
	} {
		_, err := ParseLock([]byte(src))
		if (want == "") != (err == nil) || err != nil && !strings.Contains(err.Error(), want) {
			t.Errorf("%s: %v, want %q", src, err, want)
		}
	}
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, Lockfile), make([]byte, maxLock+1), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := ReadLock(dir); err == nil {
		t.Error("read a huge lockfile")
	}
}

func FuzzParseLock(f *testing.F) {
	f.Add([]byte(`{"version":1,"plugins":[{"name":"x","version":"1.0.0","sha256":{}}]}`))
	f.Add([]byte("{} {}"))
	f.Add([]byte(`{"modules":[{"repo":"github.com/o/r","ref":"v1","commit":"` + strings.Repeat("b", 40) + `","sha256":"` + strings.Repeat("a", 64) + `"}]}`))
	f.Fuzz(func(t *testing.T, b []byte) {
		l, err := ParseLock(b)
		if err != nil {
			return
		}
		for _, p := range l.Plugins {
			if rel, err := filepath.Rel("/d", Binary("/d", p.Name, p.Version)); err != nil || strings.HasPrefix(rel, "..") {
				t.Fatalf("%q %q leads out of the data directory: %s", p.Name, p.Version, rel)
			}
		}
		for _, m := range l.Modules {
			dir := filepath.Join("/d", filepath.FromSlash(m.Repo)+"@"+m.Commit)
			if rel, err := filepath.Rel("/d", dir); err != nil || strings.HasPrefix(rel, "..") || strings.Count(rel, string(filepath.Separator)) != 2 {
				t.Fatalf("%q leads out of the cache: %s", m.Repo, rel)
			}
		}
	})
}

func TestRootAndDataDir(t *testing.T) {
	dir := t.TempDir()
	deep := filepath.Join(dir, "sub", "deep")
	if err := os.MkdirAll(deep, 0o750); err != nil {
		t.Fatal(err)
	}
	if r, err := Root(deep); err != nil || r != deep {
		t.Fatalf("Root without lockfile = %s, %v", r, err)
	}
	if err := (&Lock{Version: 1}).Write(dir); err != nil {
		t.Fatal(err)
	}
	if r, err := Root(deep); err != nil || r != dir {
		t.Fatalf("Root = %s, %v", r, err)
	}
	t.Setenv("XDG_DATA_HOME", dir)
	if d, err := DataDir(); err != nil || d != filepath.Join(dir, "sidera", "plugins") {
		t.Fatalf("DataDir = %s, %v", d, err)
	}
	t.Setenv("XDG_DATA_HOME", "relative")
	if d, err := DataDir(); err != nil || !filepath.IsAbs(d) {
		t.Fatalf("DataDir = %s, %v", d, err)
	}
}

// slow is a Transport whose Exec outlasts its caller, unless told to stop.
type slow struct {
	noTransport
	entered, left chan struct{}
}

func (s slow) Exec(ctx context.Context, _ *fleet.Host, _ string, _ *pluginv1.ExecRequest) (*pluginv1.ExecResponse, error) {
	close(s.entered)
	<-ctx.Done()
	close(s.left)
	return nil, ctx.Err()
}

// A handle dies with its call, and the call does not end before the requests
// made under it.
func TestHandles(t *testing.T) {
	s := slow{entered: make(chan struct{}), left: make(chan struct{})}
	c := newCallbacks("p", Options{Transport: s})
	h, revoke := c.grant(t.Context(), lang.Scope{Op: "x.y", Host: &fleet.Host{Name: "a"}})
	errs := make(chan error, 1)
	go func() {
		_, err := c.Exec(context.Background(), &pluginv1.ExecRequest{Handle: h})
		errs <- err
	}()
	<-s.entered
	revoke()
	select {
	case <-s.left:
	default:
		t.Fatal("revoke returned with a request still running")
	}
	if err := <-errs; err == nil {
		t.Fatal("no error")
	}
	if _, err := c.Features(t.Context(), &pluginv1.FeaturesRequest{Handle: h}); err == nil {
		t.Fatal("a revoked handle works")
	}
	local, revoke := c.grant(t.Context(), lang.Scope{Op: "x.local"})
	defer revoke()
	if _, err := c.Exec(t.Context(), &pluginv1.ExecRequest{Handle: local}); err == nil || !strings.Contains(err.Error(), "x.local has no host") {
		t.Fatalf("a local operation reached a host: %v", err)
	}
	if failure(nil) != nil || failure(errors.New("x")) == nil {
		t.Fatal("failure")
	}
}

// A plugin whose clock is ahead reports the deadline before it is over here.
func TestSettle(t *testing.T) {
	late := status.Error(codes.DeadlineExceeded, "late")
	for _, c := range []struct {
		name  string
		after time.Duration
		err   error
		want  error
	}{
		{"ours", 20 * time.Millisecond, late, context.DeadlineExceeded},
		{"one of the plugin's own", time.Hour, late, nil},
		{"another error", 500 * time.Millisecond, status.Error(codes.Internal, "x"), nil},
	} {
		ctx, cancel := context.WithTimeout(context.Background(), c.after)
		settle(ctx, c.err)
		if err := ctx.Err(); !errors.Is(err, c.want) {
			t.Errorf("%s: %v, want %v", c.name, err, c.want)
		}
		cancel()
	}
	settle(context.Background(), late) // no deadline: no wait
}

// hasty is a plugin that reports the deadline before it is over here.
type hasty struct{ pluginv1.ProviderClient }

func (hasty) GetManifest(context.Context, *pluginv1.GetManifestRequest, ...grpc.CallOption) (*pluginv1.Manifest, error) {
	return nil, status.Error(codes.DeadlineExceeded, "late")
}

func (hasty) Configure(context.Context, *pluginv1.ConfigureRequest, ...grpc.CallOption) (*pluginv1.ConfigureResponse, error) {
	return nil, status.Error(codes.DeadlineExceeded, "late")
}

// The deadline of the run passes while a plugin starts: whoever asks ctx next
// must hear of it, or the run ends as one that was refused.
func TestSettleWhileStarting(t *testing.T) {
	for name, f := range map[string]func(context.Context) error{
		"describe": (&Plugin{client: hasty{}}).describe,
		"configure": func(ctx context.Context) error {
			return (&Plugin{client: hasty{}, manifest: &pluginv1.Manifest{}}).sendSettings(ctx, Options{Config: &config.Config{}})
		},
	} {
		ctx, cancel := context.WithTimeout(t.Context(), 20*time.Millisecond)
		if err := f(ctx); err == nil || ctx.Err() == nil {
			t.Errorf("%s: %v, and the context: %v", name, err, ctx.Err())
		}
		cancel()
	}
}

// What go-plugin says of every start does not hide why one failed.
func TestLastBytes(t *testing.T) {
	l := &lastBytes{}
	_, _ = l.Write([]byte(`{"@level":"debug","@message":"plugin address"}` + "\npanic: no licence\n" + `{"@level":"debug","@message":"x"}` + "\n"))
	if got := l.String(); got != "panic: no licence" {
		t.Errorf("%q", got)
	}
	l = &lastBytes{}
	_, _ = l.Write([]byte(strings.Repeat("x", stderrTail) + "\nthe end"))
	if got := l.String(); !strings.HasSuffix(got, "\nthe end") || len(got) != stderrTail {
		t.Errorf("%d bytes", len(got))
	}
}
