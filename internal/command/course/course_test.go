package course

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/dihedron/sidera/internal/config"
	"github.com/dihedron/sidera/internal/event"
	"github.com/dihedron/sidera/internal/exitcode"
	"github.com/dihedron/sidera/internal/logbook"
	"github.com/dihedron/sidera/internal/redact"
)

func project(t *testing.T, files map[string]string) string {
	t.Helper()
	dir := t.TempDir()
	for name, src := range files {
		if name == "main.star" && !strings.Contains(src, "REQUIRES") {
			src += "\nREQUIRES = requires(sidera = \"[0.1.0,)\")\n" // at the end: findings keep their lines
		}
		p := filepath.Join(dir, filepath.FromSlash(name))
		if err := os.MkdirAll(filepath.Dir(p), 0o750); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(src), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	return dir
}

var fleetSrc = testFile("fleet.star")

var mainSrc = testFile("main.star")

func files() map[string]string {
	return map[string]string{
		"sidera.lock": "",
		"fleet.star":  fleetSrc,
		"main.star":   mainSrc,
		"lib/x.star":  "def double(n):\n    return 2 * n\n",
	}
}

func newRun(dir, target string, params ...string) *Apply {
	c := &Apply{Params: params, Timeout: "4h", OpTimeout: "10m", Dir: filepath.Join(dir, ".sidera", "runs"), Output: "json"}
	c.Args.Course = target
	return c
}

func capture(t *testing.T) *bytes.Buffer {
	t.Helper()
	var out bytes.Buffer
	old := Stdout
	Stdout = &out
	t.Cleanup(func() { Stdout = old })
	return &out
}

func onlyRun(t *testing.T, dir string) logbook.Summary {
	t.Helper()
	runs, err := logbook.List(filepath.Join(dir, ".sidera", "runs"))
	if err != nil || len(runs) != 1 {
		t.Fatalf("runs %v, %v", runs, err)
	}
	return runs[0]
}

func TestRunOK(t *testing.T) {
	dir := project(t, files())
	out := capture(t)
	c := newRun(dir, filepath.Join(dir, "main.star"), "n=21", "who=you")
	c.Limit = "group:web"
	if err := c.Execute(nil); err != nil {
		t.Fatal(err)
	}
	s := onlyRun(t, dir)
	if s.Status != logbook.StatusOK || s.Course != filepath.Join(dir, "main.star")+":main" || s.Mode != "apply" {
		t.Fatalf("summary %+v", s)
	}
	for _, want := range []string{`"type":"run.start"`, `"msg":"hello you"`, `"main":[42,42]`, `"type":"fleet.built"`, `"limit":"group:web"`} {
		if !strings.Contains(out.String(), want) {
			t.Fatalf("missing %s in\n%s", want, out)
		}
	}
	snap, err := os.ReadFile(filepath.Join(dir, ".sidera", "runs", s.RunID, "fleet.json"))
	if err != nil {
		t.Fatal(err)
	}
	var hosts []map[string]any
	if err := json.Unmarshal(snap, &hosts); err != nil || len(hosts) != 2 {
		t.Fatalf("snapshot %s, %v", snap, err)
	}
	if p, _ := os.ReadFile(filepath.Join(dir, ".sidera", "runs", s.RunID, "params.json")); !strings.Contains(string(p), `"n": "21"`) {
		t.Fatalf("params snapshot %s", p)
	}
}

func TestSnapshotRedactsSecrets(t *testing.T) {
	fs := files()
	fs["fleet.star"] = testFile("secrets-fleet.star")
	fs["main.star"] = testFile("secrets.star")
	dir := project(t, fs)
	capture(t)
	c := newRun(dir, filepath.Join(dir, "main.star"), "api_token=ghp_supersecret", "env=prod")
	if err := c.Execute(nil); err != nil {
		t.Fatal(err)
	}
	s := onlyRun(t, dir)
	invBytes, err := os.ReadFile(filepath.Join(dir, ".sidera", "runs", s.RunID, "fleet.json"))
	if err != nil {
		t.Fatal(err)
	}
	invText := string(invBytes)
	for _, leaked := range []string{"plain-password-123", "tok-secret-456"} {
		if strings.Contains(invText, leaked) {
			t.Errorf("fleet.json leaked %q:\n%s", leaked, invText)
		}
	}
	if !strings.Contains(invText, `"env:PW"`) || !strings.Contains(invText, `"visible"`) {
		t.Errorf("fleet.json lost non-secret fields:\n%s", invText)
	}
	paramBytes, err := os.ReadFile(filepath.Join(dir, ".sidera", "runs", s.RunID, "params.json"))
	if err != nil {
		t.Fatal(err)
	}
	paramText := string(paramBytes)
	if strings.Contains(paramText, "ghp_supersecret") || !strings.Contains(paramText, `"api_token": "***"`) {
		t.Errorf("params.json not redacted:\n%s", paramText)
	}
}

func TestRunExitCodes(t *testing.T) {
	for name, tc := range map[string]struct {
		target string
		params []string
		mod    func(*Apply)
		files  map[string]string
		code   int
		msg    string
	}{
		"fail":        {target: "main.star:broken", params: []string{"who=x"}, code: exitcode.Failed, msg: "on purpose"},
		"timeout":     {target: "main.star:spin", params: []string{"who=x"}, mod: func(c *Apply) { c.Timeout = "50ms"; c.MaxSteps = 1 << 62 }, code: exitcode.Aborted, msg: "run stopped (context deadline exceeded)"},
		"budget":      {target: "main.star:spin", params: []string{"who=x"}, mod: func(c *Apply) { c.MaxSteps = 10000 }, code: exitcode.Aborted, msg: "step budget exhausted"},
		"params":      {target: "main.star", code: exitcode.Usage, msg: "parameter who is required"},
		"no entry":    {target: "main.star:nope", params: []string{"who=x"}, code: exitcode.Usage, msg: "no function nope"},
		"bad module":  {target: "main.star", params: []string{"who=x"}, files: map[string]string{"lib/x.star": "def double(\n"}, code: exitcode.Usage, msg: "lib/x.star:2"},
		"fleet":       {target: "main.star", params: []string{"who=x"}, files: map[string]string{"fleet.star": "host(1)\n"}, code: exitcode.Usage, msg: "fleet"},
		"limit":       {target: "main.star", params: []string{"who=x"}, mod: func(c *Apply) { c.Limit = "(" }, code: exitcode.Usage, msg: "--limit"},
		"param form":  {target: "main.star", params: []string{"who"}, code: exitcode.Usage, msg: "want name=value"},
		"param twice": {target: "main.star", params: []string{"who=a", "who=b"}, code: exitcode.Usage, msg: "given twice"},
		"timeout arg": {target: "main.star", mod: func(c *Apply) { c.Timeout = "x" }, code: exitcode.Usage, msg: "--timeout"},
		"op-timeout":  {target: "main.star", mod: func(c *Apply) { c.OpTimeout = "0s" }, code: exitcode.Usage, msg: "--op-timeout"},
		"forks":       {target: "main.star", mod: func(c *Apply) { c.Forks = new(int) }, code: exitcode.Usage, msg: "--forks 0"},
		"output":      {target: "main.star", mod: func(c *Apply) { c.Output = "xml" }, code: exitcode.Usage, msg: "xml"},
		"inv file":    {target: "main.star", mod: func(c *Apply) { c.Fleet = []string{"/nonexistent/inv.star"} }, code: exitcode.Usage, msg: "fleet: open"},
	} {
		t.Run(name, func(t *testing.T) {
			fs := files()
			for k, v := range tc.files {
				fs[k] = v
			}
			dir := project(t, fs)
			capture(t)
			c := newRun(dir, filepath.Join(dir, tc.target), tc.params...)
			if tc.mod != nil {
				tc.mod(c)
			}
			err := c.Execute(nil)
			if exitcode.Of(err) != tc.code || !strings.Contains(err.Error(), tc.msg) {
				t.Fatalf("err = %v (exit %d), want exit %d with %q", err, exitcode.Of(err), tc.code, tc.msg)
			}
		})
	}
}

func TestRunRecordDir(t *testing.T) {
	dir := project(t, files())
	capture(t)
	c := newRun(dir, filepath.Join(dir, "main.star"), "who=x")
	c.Dir = filepath.Join(dir, "main.star") // a file
	if err := c.Execute(nil); err == nil {
		t.Fatal("record under a file accepted")
	}
}

func TestSplit(t *testing.T) {
	for in, want := range map[string][2]string{
		"main.star":           {"main.star", "main"},
		"main.star:deploy":    {"main.star", "deploy"},
		`C:\x\main.star`:      {`C:\x\main.star`, "main"},
		"main.star:1x":        {"main.star:1x", "main"},
		"a:b/main.star:entry": {"a:b/main.star", "entry"},
	} {
		var tg Target
		tg.Args.Course = in
		f, e := tg.split()
		if f != want[0] || e != want[1] {
			t.Fatalf("split(%q) = %q, %q", in, f, e)
		}
	}
}

func TestLint(t *testing.T) {
	dir := project(t, files())
	out := capture(t)
	c := &Preflight{}
	c.Args.Course = filepath.Join(dir, "main.star")
	if err := c.Execute(nil); err != nil {
		t.Fatal(err)
	}
	want := "//main.star:main: ok\nmodules: //lib/x.star, //main.star\nparam n: int, default 1 (how many)\nparam who: string, required\n"
	if out.String() != want {
		t.Fatalf("lint:\n%s", out)
	}
	c.Args.Course = filepath.Join(dir, "main.star:nope")
	if err := c.Execute(nil); exitcode.Of(err) != exitcode.Usage {
		t.Fatalf("err = %v", err)
	}
	c.Args.Course = filepath.Join(dir, "main.star:PARAMS")
	if err := c.Execute(nil); exitcode.Of(err) != exitcode.Usage || !strings.Contains(err.Error(), "one parameter") {
		t.Fatalf("err = %v", err)
	}
}

// Lint finds the files that operations name.
func TestLintSources(t *testing.T) {
	fs := files()
	fs["main.star"] = strings.Replace(testFile("sources.star"), "OUTSIDE", filepath.ToSlash(filepath.Join(t.TempDir(), "outside.sh")), 1)
	fs["there.sh"] = "true\n"
	dir := project(t, fs)
	capture(t)
	c := &Preflight{}
	c.Args.Course = filepath.Join(dir, "main.star")
	err := c.Execute(nil)
	want := "main.star:6:22: src \"missing.yaml\": no such file in the project\nmain.star:9:29: src \"lost.sh\": no such file in the project\nmain.star:10:28: src \"gone\": no such file in the project\nmain.star:12:13: cmd.sh: src is not a literal, so sidera cannot read the commands it runs"
	if exitcode.Of(err) != exitcode.Usage || err.Error() != want {
		t.Fatalf("err = %v", err)
	}
}

// Scripts with the line endings of Windows run, with a warning.
func TestLintCRLF(t *testing.T) {
	fs := files()
	fs["main.star"] = testFile("crlf.star")
	fs["lf.sh"], fs["crlf.sh"] = "true\n", "true\r\n"
	dir := project(t, fs)
	capture(t)
	var warned bytes.Buffer
	old := Stderr
	Stderr = &warned
	defer func() { Stderr = old }()
	c := &Preflight{}
	c.Args.Course = filepath.Join(dir, "main.star")
	if err := c.Execute(nil); err != nil {
		t.Fatal(err)
	}
	if got, want := warned.String(), "\nwarning: main.star:9:21: \"crlf.sh\" has CRLF line endings, which sidera sends as LF; \"*.sh text eol=lf\" in .gitattributes prevents them\n"; !strings.HasSuffix(got, want) || strings.Count(got, "CRLF") != 1 {
		t.Errorf("got %q, want %q", got, want)
	}
}

// Lint finds a misspelled argument without running anything (M9).
func TestLintCalls(t *testing.T) {
	fs := files()
	fs["main.star"] = testFile("misspelled.star")
	dir := project(t, fs)
	capture(t)
	c := &Preflight{}
	c.Args.Course = filepath.Join(dir, "main.star")
	err := c.Execute(nil)
	want := "main.star:5:19: cmd.sh: no argument scirpt (did you mean script?)\nmain.star:6:13: cmd has no operation shh (did you mean sh?)\nmain.star:7:9: the future f is never joined"
	if exitcode.Of(err) != exitcode.Usage || err.Error() != want {
		t.Fatalf("err = %v", err)
	}
}

// course test runs the tests of spec sidera-course-test.md §2: one fails
// until the course stops on a failed install (§9, 1).
func TestCourseTest(t *testing.T) {
	tests := testFile("web_test.star")
	// the bug: a failed install is ignored, and the service restarted anyway
	fs := files()
	fs["web.star"] = testFile("web-ignores-failure.star")
	fs["lib/web_test.star"] = tests
	fs["lib/hello.txt"] = "hello {{.who}}\n"
	fs[".hidden/x_test.star"] = "def test_x(ctx):\n    fail(\"hidden\")\n"
	dir := project(t, fs)
	out := capture(t)
	c := &Test{}
	c.Args.Paths = []string{dir}
	c.Timeout = "1m"
	err := c.Execute(nil)
	if exitcode.Of(err) != exitcode.Failed {
		t.Fatalf("err = %v\n%s", err, out)
	}
	for _, want := range []string{
		"ok    lib/web_test.star:test_deploy_installs_then_restarts",
		"FAIL  lib/web_test.star:test_deploy_stops_on_a_failed_install\n      lib/web_test.star:17: assert.fails: lambda did not fail\n      print: before\n",
		"4 tests, 1 failed\n",
	} {
		if !strings.Contains(out.String(), want) {
			t.Errorf("want %q in:\n%s", want, out)
		}
	}
	// the course fixed: both pass; -run and -v
	if err := os.WriteFile(filepath.Join(dir, "web.star"), []byte(testFile("web.star")), 0o600); err != nil {
		t.Fatal(err)
	}
	out.Reset()
	c = &Test{Verbose: true, Timeout: "1m", Run: "installs"}
	c.Args.Paths = []string{filepath.Join(dir, "lib", "web_test.star")}
	if err := c.Execute(nil); err != nil {
		t.Fatalf("err = %v\n%s", err, out)
	}
	if !strings.Contains(out.String(), "web1  pkg.package  changed") || !strings.Contains(out.String(), "1 tests, 0 failed") {
		t.Errorf("-v -run:\n%s", out)
	}
	for _, bad := range []*Test{
		{Run: "nothing-matches", Timeout: "1m"},
		{Run: "(", Timeout: "1m"},
		{Timeout: "soon"},
		{Params: []string{"x"}, Timeout: "1m"},
	} {
		bad.Args.Paths = []string{dir}
		if err := bad.Execute(nil); exitcode.Of(err) != exitcode.Usage {
			t.Errorf("%+v: err = %v", bad, err)
		}
	}
	c = &Test{Timeout: "1m"}
	c.Args.Paths = []string{filepath.Join(dir, "missing")}
	if err := c.Execute(nil); exitcode.Of(err) != exitcode.Usage {
		t.Errorf("missing path: err = %v", err)
	}
}

// Register a value during course execution, after FleetBuilt.
type lateSecret struct{ red *redact.Redactor }

func (s lateSecret) Write(e event.Event) error {
	if e.Type == event.Log {
		s.red.Add("late-value")
	}
	return nil
}
func (lateSecret) Close() error { return nil }

func TestLateSnapshot(t *testing.T) {
	fs := files()
	fs["fleet.star"] = `host("web", vars = {"note": "late-value"})`
	dir := project(t, fs)
	c := newRun(dir, filepath.Join(dir, "main.star"))
	cfg, err := config.Load(dir)
	if err != nil {
		t.Fatal(err)
	}
	if err = c.override(cfg); err != nil {
		t.Fatal(err)
	}
	const id = "20261219T080000Z-abcdef"
	rec, err := logbook.Create(c.Dir, id)
	if err != nil {
		t.Fatal(err)
	}
	red := redact.New()
	bus := event.NewBus(id, red, time.Now, rec, lateSecret{red})
	file, entry := c.split()
	_, _, err = c.run(bus, red, rec, cfg, dir, id, file, entry, map[string]string{"who": "late-value"})
	if closeErr := bus.Close(); closeErr != nil {
		t.Fatal(closeErr)
	}
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"params.json", "fleet.json"} {
		data, err := os.ReadFile(filepath.Join(c.Dir, id, name))
		if err != nil || strings.Contains(string(data), "late-value") || !strings.Contains(string(data), "***") {
			t.Errorf("%s: expected masked late value, err=%v", name, err)
		}
	}
}

func TestSimulate(t *testing.T) {
	dir := project(t, map[string]string{"main.star": testFile("simulate.star")})
	out := capture(t)
	s := &Simulate{Apply: *newRun(dir, filepath.Join(dir, "main.star"))}
	s.Detailed = true
	if err := s.Execute(nil); exitcode.Of(err) != exitcode.Changed {
		t.Fatalf("simulate: %v", err)
	}
	if _, err := os.Stat(filepath.Join(dir, ".state", "x")); !os.IsNotExist(err) {
		t.Fatalf("simulate wrote the file: %v", err)
	}
	if !strings.Contains(out.String(), `"mode":"check"`) {
		t.Errorf("no check mode in run.start:\n%s", out)
	}
	a := newRun(dir, filepath.Join(dir, "main.star"))
	a.Detailed = true
	if err := a.Execute(nil); exitcode.Of(err) != exitcode.Changed {
		t.Fatalf("apply: %v", err)
	}
	again := &Simulate{Apply: *newRun(dir, filepath.Join(dir, "main.star"))}
	again.Detailed = true
	if err := again.Execute(nil); err != nil {
		t.Fatalf("simulate after apply: %v", err)
	}
}
