package lang

import (
	"context"
	"errors"
	"path/filepath"
	"strings"
	"testing"

	"go.starlark.net/starlark"

	"github.com/dihedron/sidera/internal/event"
	"github.com/dihedron/sidera/internal/fleet"
	pluginv1 "github.com/dihedron/sidera/pkg/plugin/v1"
)

func TestToolsBuiltin(t *testing.T) {
	for src, want := range map[string]string{
		`tools(required = ["curl"], optional = ["jq"], provides = provides(packages = ["postgresql-*", "*"], tools = ["psql"]))`: "",
		`tools()`:                                           "",
		`tools(required = ["a b"])`:                         `"a b" is not the name of a command`,
		`tools(required = ["sudo"])`:                        "sudo is the engine's: use _become",
		`tools(optional = ["awk"])`:                         "awk is in the base set",
		`tools(optional = ["declare"])`:                     "declare is in the base set",
		`tools(required = ["jq"], optional = ["jq"])`:       "jq is declared twice",
		`tools(required = "curl")`:                          "want a list of strings",
		`tools(required = [1])`:                             "want a string",
		`tools(provides = ["x"])`:                           "want provides(...)",
		`tools(provides = provides(packages = ["a*b"]))`:    "with * only at its end",
		`tools(provides = provides(packages = ["a", "a"]))`: "package a is given twice",
		`tools(required = ["t%d" % i for i in range(65)])`:  "more than 64 required tools",
	} {
		_, err := starlark.EvalOptions(fileOptions, &starlark.Thread{}, "t", src, programBuiltins())
		switch {
		case want == "" && err != nil:
			t.Errorf("%s: %v", src, err)
		case want != "" && (err == nil || !strings.Contains(err.Error(), want)):
			t.Errorf("%s: %v, want %q", src, err, want)
		}
	}
}

func TestToolsValues(t *testing.T) {
	tl, p := &Tools{Required: []string{"a"}}, &provides{}
	for _, v := range []starlark.Value{tl, p} {
		v.Freeze()
		if _, err := v.Hash(); err == nil || !bool(v.Truth()) || v.String() == "" || v.Type() == "" {
			t.Errorf("%s: wrong value methods", v.Type())
		}
	}
	if scriptName("") != "script" || scriptName("a/../b.sh") != "script b.sh" || toolsList(nil) != "" || toolsList([]string{"a"}) != "a" {
		t.Error("names are wrong")
	}
}

func TestToolsAllow(t *testing.T) {
	tl := &Tools{Required: []string{"curl"}, Optional: []string{"jq"}, Provides: []string{"psql"}, Packages: []string{"postgresql-*", "curl"}}
	for _, n := range []string{"curl", "jq", "psql", "awk", "sr_emit", "sh"} {
		if !tl.runs(n, false) {
			t.Errorf("%s not allowed", n)
		}
	}
	if tl.runs("wget", false) || (*Tools)(nil).runs("curl", false) || !(*Tools)(nil).runs("cat", false) {
		t.Error("runs is wrong")
	}
	if !tl.installs("postgresql-16") || !tl.installs("curl") || tl.installs("nginx") || (*Tools)(nil).installs("curl") {
		t.Error("installs is wrong")
	}
	if !tl.probes("jq") || tl.probes("psql") || !tl.probes("sed") {
		t.Error("probes is wrong")
	}
	if got := toolsList([]string{"c", "a", "b"}); got != "a, b and c" {
		t.Errorf("toolsList = %q", got)
	}
}

func TestToolsFindings(t *testing.T) {
	tl := &Tools{Required: []string{"curl"}, Packages: []string{"nginx"}}
	read := func(rel string) ([]byte, error) { return []byte("curl x\njq .\n"), nil }
	s := func(v string) starlark.Value { return starlark.String(v) }
	cases := []struct {
		op     string
		vals   map[string]starlark.Value
		opaque map[string]bool
		want   string
	}{
		{"cmd.sh", map[string]starlark.Value{"script": s("curl x")}, nil, ""},
		{"cmd.sh", map[string]starlark.Value{"script": s("wget x")}, nil, "script: line 1: runs wget, which the module does not declare in TOOLS"},
		{"cmd.sh", map[string]starlark.Value{"src": s("a.sh")}, nil, "script a.sh: line 2: runs jq"},
		{"cmd.sh", map[string]starlark.Value{"script": s("declare -a x"), "interpreter": s("bash")}, nil, ""},
		{"cmd.sh", nil, map[string]bool{"script": true}, "cmd.sh: script is not a literal"},
		{"cmd.ensure", map[string]starlark.Value{"check": s("true"), "script": s("eval x")}, nil, "eval runs code"},
		{"cmd.raw", map[string]starlark.Value{"line": s("wget x")}, nil, "runs wget"},
		{"cmd.run", map[string]starlark.Value{"argv0": s("/usr/bin/curl")}, nil, ""},
		{"cmd.run", map[string]starlark.Value{"argv0": s("wget")}, nil, "cmd.run runs wget, which the module does not declare"},
		{"cmd.run", map[string]starlark.Value{"argv0": s("sh")}, nil, "cmd.run runs sh, which runs other commands"},
		{"cmd.run", map[string]starlark.Value{"argv0": s("sudo")}, nil, "use _become"},
		{"cmd.run", nil, map[string]bool{"argv0": true}, "argv[0]) is not a literal"},
		{"pkg.package", map[string]starlark.Value{"name": s("nginx")}, nil, ""},
		{"pkg.package", map[string]starlark.Value{"name": s("httpd")}, nil, "pkg.package installs httpd, which the module does not declare"},
		{"pkg.package", map[string]starlark.Value{"name": s("httpd"), "state": s("absent")}, nil, ""},
		{"pkg.package", nil, map[string]bool{"name": true}, ""},
		{"pkg.package", map[string]starlark.Value{"names": starlark.NewList([]starlark.Value{s("nginx")})}, nil, ""},
		{"pkg.package", map[string]starlark.Value{"names": starlark.NewList([]starlark.Value{s("nginx"), s("httpd")})}, nil, "pkg.package installs httpd, which"},
		{"pkg.package", map[string]starlark.Value{"names": starlark.NewList([]starlark.Value{s("nginx"), s("httpd")}), "state": s("absent")}, nil, ""},
		{"pkg.package", map[string]starlark.Value{"names": starlark.Tuple{s("httpd")}}, nil, "pkg.package installs httpd, which"},
		{"facts.tools", map[string]starlark.Value{"names": starlark.NewList([]starlark.Value{s("curl"), s("sed")})}, nil, ""},
		{"facts.tools", map[string]starlark.Value{"names": starlark.Tuple{s("wget")}}, nil, "facts.tools looks for wget"},
		{"facts.tools", map[string]starlark.Value{"names": starlark.NewList([]starlark.Value{s("wget"), s("git")})}, nil, "facts.tools looks for git and wget"},
	}
	for _, c := range cases {
		got := strings.Join(toolsFindings(tl, c.op, c.vals, c.opaque, read), "; ")
		if (c.want == "") != (got == "") || !strings.Contains(got, c.want) {
			t.Errorf("%s %v %v: %q, want %q", c.op, c.vals, c.opaque, got, c.want)
		}
	}
	if !toolsChecked("cmd.sh") || !toolsChecked("pkg.package") || !toolsChecked("facts.tools") || toolsChecked("file.copy") {
		t.Error("toolsChecked is wrong")
	}
	if !checkedModule("lib/a.star") || checkedModule("@std//x.star") || checkedModule("a_test.star") {
		t.Error("checkedModule is wrong")
	}
}

func TestReadTools(t *testing.T) {
	tl, err := ReadTools("m.star", []byte("load(\"@op//cmd\", \"cmd\")\nTOOLS = tools(required = [\"curl\"], provides = provides(packages = [\"x\"]))\ndef f():\n    pass\n"))
	if err != nil || strings.Join(tl.Required, ",") != "curl" || strings.Join(tl.Packages, ",") != "x" {
		t.Fatalf("%+v, %v", tl, err)
	}
	if tl, err := ReadTools("m.star", []byte("X = 1\n")); tl != nil || err != nil {
		t.Errorf("no TOOLS: %v, %v", tl, err)
	}
	for _, src := range []string{"L = [\"a\"]\nTOOLS = tools(required = L)\n", "TOOLS = [\"a\"]\n", "TOOLS = tools(required = [\"a b\"])\n", "TOOLS = tools(\n", "TOOLS = provides()\n", "TOOLS = tools(provides = tools())\n"} {
		if _, err := ReadTools("m.star", []byte(src)); err == nil {
			t.Errorf("%q: no error", src)
		}
	}
}

func FuzzReadTools(f *testing.F) {
	f.Add("TOOLS = tools(required = [\"curl\"], optional = [\"jq\"], provides = provides(packages = [\"p*\"], tools = [\"x\"]))\n")
	f.Add("TOOLS = tools(provides = provides())\n")
	f.Fuzz(func(t *testing.T, src string) {
		if len(src) > 1<<16 {
			return
		}
		tl, err := ReadTools("m.star", []byte(src))
		if err == nil && tl != nil {
			for _, n := range append(append(tl.Required, tl.Optional...), tl.Provides...) {
				if !toolName.MatchString(n) {
					t.Fatalf("accepted %q", n)
				}
			}
		}
	})
}

// toolsRegistry has the operations the TOOLS check reads, answering nothing.
func toolsRegistry(t testing.TB) *Registry {
	t.Helper()
	target := pluginv1.OperationKind_OPERATION_KIND_TARGET
	text := typ(pluginv1.Kind_KIND_STRING)
	op := func(ns, name string, fs ...*pluginv1.Field) *pluginv1.Operation {
		return &pluginv1.Operation{Namespace: ns, Name: name, Kind: target, Effect: pluginv1.Effect_EFFECT_ENSURES, Input: &pluginv1.Schema{Fields: fs}}
	}
	reg, err := NewRegistry(fake{&pluginv1.Manifest{Name: "std", Operations: []*pluginv1.Operation{
		op("cmd", "sh", &pluginv1.Field{Name: "script", Type: text}, &pluginv1.Field{Name: "src", Type: text}, &pluginv1.Field{Name: "interpreter", Type: text}),
		op("cmd", "run", &pluginv1.Field{Name: "argv", Type: &pluginv1.Type{Kind: pluginv1.Kind_KIND_LIST, Elem: text}}),
		op("pkg", "package", &pluginv1.Field{Name: "name", Type: text}, &pluginv1.Field{Name: "state", Type: text}),
	}}})
	if err != nil {
		t.Fatal(err)
	}
	return reg
}

var toolsCourse = testFile("tools/main.star")

var toolsLib = testFile("tools/lib.star")

func toolsRun(t *testing.T, what, mode string, features func(context.Context, *fleet.Host, []string) (map[string]string, error)) (starlark.Value, *recEvents, error) {
	t.Helper()
	files := map[string]string{"main.star": toolsCourse, "lib.star": toolsLib, "job.sh": "curl x\nwget y\n"}
	files["main.star"] = strings.Replace(files["main.star"], "def main", "PARAMS = params(what = param.string())\n\ndef main", 1)
	return course(t, runCase{files: files, loader: LoaderOptions{Ops: toolsRegistry(t).Ops}, opts: RunOptions{Mode: mode, Fleet: testInv(t), Params: map[string]string{"what": what}, Features: features}})
}

// At run time, what the module that makes the call does not declare is
// refused (.specs/sidera-module-tools.md §4.2): the module of lib.star, not
// the course, answers for its calls.
func TestToolsAtRunTime(t *testing.T) {
	all := func(_ context.Context, _ *fleet.Host, names []string) (map[string]string, error) {
		m := map[string]string{}
		for _, n := range names {
			m[n] = "/usr/bin/" + n
		}
		return m, nil
	}
	for what, want := range map[string]string{"script": "undeclared", "src": "undeclared", "argv": "undeclared", "argv tuple": "undeclared", "package": "undeclared", "ok": "ok"} {
		v, _, err := toolsRun(t, what, "", all)
		if err != nil || string(v.(starlark.String)) != want {
			t.Errorf("%s: %v, %v; want %s", what, v, err, want)
		}
	}
}

// The required tools of a module are looked for on a host before its first
// operation there, once found (§4.3).
func TestToolsOnHosts(t *testing.T) {
	var asked [][]string
	none := func(_ context.Context, h *fleet.Host, names []string) (map[string]string, error) {
		asked = append(asked, append([]string{h.Name}, names...))
		return map[string]string{}, nil
	}
	_, _, err := toolsRun(t, "ok", "", none)
	wantErr(t, err, "lib.star: host web-00: needs curl, which is not installed")
	var oe *OpError
	if !errors.As(err, &oe) || oe.Kind != "missing_tool" || oe.Host != "web-00" {
		t.Errorf("err = %#v", err)
	}
	// check mode: a warning, and the course goes on
	asked = nil
	v, ev, err := toolsRun(t, "ok", "check", none)
	if err != nil || string(v.(starlark.String)) != "ok" {
		t.Fatalf("check: %v, %v", v, err)
	}
	warned := false
	for _, e := range ev.of(event.Warn) {
		if m, _ := e.Attrs["msg"].(string); strings.Contains(m, "needs curl, which is not installed") {
			warned = true
		}
	}
	if !warned {
		t.Error("check: no warning")
	}
	// found once, not looked for again
	asked = nil
	found := func(_ context.Context, h *fleet.Host, names []string) (map[string]string, error) {
		asked = append(asked, append([]string{h.Name}, names...))
		return map[string]string{"curl": "/usr/bin/curl"}, nil
	}
	if _, _, err := toolsRun(t, "ok", "", found); err != nil {
		t.Fatal(err)
	}
	if len(asked) != 1 || strings.Join(asked[0], " ") != "web-00 curl" {
		t.Errorf("asked %q, want once for curl on web-00", asked)
	}
}

// Preflight reads the scripts and the installs of literal calls (§4.1).
func TestToolsPreflight(t *testing.T) {
	dir := project(t, map[string]string{
		"main.star": testFile("tools/preflight.star"),
		"job.sh":    "eval \"$x\"\n",
		"lib.star":  "TOOLS = tools(required = [\"a\"] + [\"b\"])\n\ndef main(ctx):\n    pass\n",
	})
	l, err := NewLoader(LoaderOptions{Root: dir, Ops: toolsRegistry(t).Ops})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = l.Close() }()
	_, err = Lint(l, filepath.Join(dir, "main.star"), "", toolsRegistry(t))
	want := []string{
		"main.star:8:9: script: line 1: runs jq, which the module does not declare in TOOLS",
		"main.star:9:9: script job.sh: line 1: eval runs code",
		"main.star:10:9: cmd.sh: script is not a literal",
		"main.star:11:9: cmd.run runs wget, which the module does not declare",
		"main.star:13:9: pkg.package installs httpd, which the module does not declare",
		"main.star:15:9: cmd.run runs nc, which the module does not declare",
	}
	for _, w := range want {
		if err == nil || !strings.Contains(err.Error(), w) {
			t.Errorf("err = %v\nwant %q", err, w)
		}
	}
	if err != nil && strings.Count(err.Error(), "\n")+1 != len(want) {
		t.Errorf("more findings than %d:\n%v", len(want), err)
	}
	// TOOLS that are not literals
	l2, _ := NewLoader(LoaderOptions{Root: dir})
	defer func() { _ = l2.Close() }()
	if _, err := Lint(l2, filepath.Join(dir, "lib.star"), "", nil); err == nil || !strings.Contains(err.Error(), "TOOLS must be tools(...) of literals only") {
		t.Errorf("lib.star: %v", err)
	}
}
