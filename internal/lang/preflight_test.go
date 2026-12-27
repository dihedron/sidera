package lang

import (
	"strings"
	"testing"

	"go.starlark.net/resolve"
	"go.starlark.net/starlark"
	"go.starlark.net/starlarkstruct"
	"go.starlark.net/syntax"

	pluginv1 "github.com/dihedron/sidera/pkg/plugin/v1"
)

// preflightRegistry has t.on, an operation on hosts, and t.loc, a local one.
func preflightRegistry(t testing.TB) *Registry {
	t.Helper()
	text := typ(pluginv1.Kind_KIND_STRING)
	reg, err := NewRegistry(fake{&pluginv1.Manifest{Name: "p", Operations: []*pluginv1.Operation{
		{Namespace: "t", Name: "on", Kind: pluginv1.OperationKind_OPERATION_KIND_TARGET, Input: &pluginv1.Schema{Fields: []*pluginv1.Field{
			{Name: "name", Type: text, Required: true},
			{Name: "image", Type: text},
			{Name: "mode", Type: &pluginv1.Type{Kind: pluginv1.Kind_KIND_ENUM, Values: []string{"a", "b"}}},
			{Name: "count", Type: typ(pluginv1.Kind_KIND_INT), Default: &pluginv1.Value{Kind: &pluginv1.Value_Int{Int: 1}}},
			{Name: "tags", Type: &pluginv1.Type{Kind: pluginv1.Kind_KIND_LIST, Elem: text}},
		}}},
		{Namespace: "t", Name: "loc", Kind: pluginv1.OperationKind_OPERATION_KIND_LOCAL, Input: &pluginv1.Schema{Fields: []*pluginv1.Field{
			{Name: "x", Type: text},
		}}},
	}}})
	if err != nil {
		t.Fatal(err)
	}
	return reg
}

func preflightCheck(t testing.TB, reg *Registry, body string) []string {
	t.Helper()
	ns, err := reg.Ops("t")
	if err != nil {
		t.Fatal(err)
	}
	c := checker{reg: reg, dir: t.TempDir(), spaces: func(label, name string) string {
		if m, ok := ns["t"].(*starlarkstruct.Module); ok && label == "//ops.star" && name == "t" && reg.reExport(m) {
			return "t"
		}
		return ""
	}}
	src := "load(\"@op//t\", \"t\")\n\ndef g(*a):\n    pass\n\n" + body
	var out []string
	for _, e := range c.checkModule("m.star", []byte(src)) {
		out = append(out, e.Error())
	}
	return out
}

func TestPreflightCalls(t *testing.T) {
	reg := preflightRegistry(t)
	for body, want := range map[string]string{
		// what is right
		"def f(h, n, kw):\n    t.on(h, name = \"x\", mode = \"a\", count = -2, tags = [\"a\"], _timeout = \"1m\", _become = True)\n    t.loc(x = n)\n": "",
		"def f(h, n):\n    t.on(h, name = n, count = n, image = None)\n":                                                                               "",
		"def f(h, kw):\n    t.on(h, **kw)\n":   "",
		"def f(a):\n    t.on(*a)\n":            "",
		"def f(t):\n    t.of()\n":              "",
		"def f(h):\n    ns = t\n    ns.of()\n": "",
		// what is wrong
		"def f(h):\n    t.of(h)\n":                                         "m.star:7:7: t has no operation of (did you mean on?)",
		"def f(h):\n    t.zzzzzz(h)\n":                                     "m.star:7:7: t has no operation zzzzzz\n",
		"def f(h):\n    t.on(h, name = \"x\", imgae = \"y\")\n":            "m.star:7:25: t.on: no argument imgae (did you mean image?)",
		"def f(h):\n    t.on(h)\n":                                         "m.star:7:7: t.on: missing argument name",
		"def f(h):\n    t.on(h, name = 1)\n":                               "m.star:7:20: t.on.name: want string, got int",
		"def f(h):\n    t.on(h, name = \"x\", mode = \"c\")\n":             "m.star:7:32: t.on.mode: \"c\" is not one of a, b",
		"def f(h):\n    t.on(h, name = \"x\", tags = [1])\n":               "m.star:7:32: t.on.tags[0]: want string, got int",
		"def f(h):\n    t.on(name = \"x\")\n":                              "m.star:7:7: t.on: want a host and then arguments by name, got 0 positional arguments",
		"def f(h):\n    t.loc(h)\n":                                        "m.star:7:7: t.loc: arguments are given by name",
		"def f(h):\n    t.on(h, name = \"x\", _timeout = \"soon\")\n":      "m.star:7:7: t.on: _timeout:",
		"def f(h):\n    t.on(h, name = \"x\", _bogus = 1)\n":               "m.star:7:25: t.on: unknown option _bogus (_become, _check, _name, _timeout)",
		"def f():\n    t.loc(_become = True)\n":                            "m.star:7:7: t.loc: _become is for operations on hosts",
		"load(\"@op//t\", u = \"t\")\ndef f(h):\n    u.of(h)\n":            "m.star:8:7: t has no operation of",
		"load(\"//ops.star\", v = \"t\", \"n\")\ndef f(h):\n    v.of(h)\n": "m.star:8:7: t has no operation of",
	} {
		got := strings.Join(preflightCheck(t, reg, body), "\n")
		if want == "" && got != "" || want != "" && !strings.HasPrefix(got+"\n", want) {
			t.Errorf("%s:\ngot  %s\nwant %s", body, got, want)
		}
	}
	// without a registry, no call is checked
	c := checker{}
	if errs := c.checkModule("m.star", []byte("load(\"@op//t\", \"t\")\nt.of()\n")); len(errs) != 0 {
		t.Errorf("no registry: %v", errs)
	}
	if errs := c.checkModule("m.star", []byte("x = \n")); len(errs) != 1 {
		t.Errorf("syntax error: %v", errs)
	}
	if errs := c.checkModule("m.star", []byte("x = y\n")); len(errs) != 1 {
		t.Errorf("undefined: %v", errs)
	}
}

func TestPreflightFutures(t *testing.T) {
	reg := preflightRegistry(t)
	for body, want := range map[string]string{
		// what is right
		"def f():\n    a = spawn(g)\n    b = spawn(g, 1)\n    return join([a, b])\n":                   "",
		"def f():\n    return join([spawn(g, i) for i in range(3)])\n":                                 "",
		"def f():\n    fs = [spawn(g, i) for i in range(3)]\n    gs = fs\n    return join(gs)\n":       "",
		"def f():\n    fs = [spawn(g, i) for i in range(3)]\n    gs = [x for x in fs]\n    join(gs)\n": "",
		"def f():\n    a, b = spawn(g), spawn(g)\n    join([a] + [b])\n":                               "",
		"def f():\n    fs = [spawn(g)]\n    fs += [spawn(g)]\n    join(fs)\n":                          "",
		"def f(spawn):\n    x = spawn(g)\n":                                                            "",
		"def f():\n    x = join([spawn(g)])[0]\n    return x\n":                                        "",
		// what is wrong
		"def f():\n    return spawn(g)\n":                                                      "m.star:7:12: a future of spawn escapes without join: returned",
		"def f(x):\n    x.y = spawn(g)\n":                                                      "m.star:7:11: a future of spawn escapes without join: stored",
		"def f():\n    a = spawn(g)\n    g(a)\n    join([a])\n":                                "m.star:8:7: the future a (m.star:7:5) escapes without join: passed to g()",
		"def f():\n    a = spawn(g)\n":                                                         "m.star:7:5: the future a is never joined",
		"def f():\n    spawn(g)\n":                                                             "m.star:7:5: a future of spawn escapes without join: discarded",
		"def f():\n    a = spawn(g)\n    def h():\n        return a\n    join([a])\n":          "m.star:9:16: the future a (m.star:7:5) escapes without join: captured by a nested function",
		"def f():\n    a = spawn(g)\n    k = lambda: a\n    join([a])\n":                       "m.star:8:17: the future a (m.star:7:5) escapes without join: captured by a nested function",
		"def f():\n    fs = [spawn(g, i) for i in range(2)]\n    for x in fs:\n        pass\n": "m.star:8:14: the future fs (m.star:7:5) escapes without join: used in a for loop",
		"def f():\n    a = spawn(g)\n    join([g(a)])\n":                                       "m.star:8:13: the future a (m.star:7:5) escapes without join: passed to g()",
	} {
		got := strings.Join(preflightCheck(t, reg, body), "\n")
		if want == "" && got != "" || want != "" && !strings.HasPrefix(got+"\n", want) {
			t.Errorf("%s:\ngot  %s\nwant %s", body, got, want)
		}
	}
}

func TestSuggest(t *testing.T) {
	for _, c := range []struct{ name, want string }{
		{"imgae", " (did you mean image?)"},
		{"nam", " (did you mean name?)"},
		{"zzzzzz", ""},
		{"ab", ""}, // as near to aa as to bb
	} {
		if got := suggest(c.name, []string{"image", "name", "aa", "bb"}); got != c.want {
			t.Errorf("suggest(%q) = %q, want %q", c.name, got, c.want)
		}
	}
}

func TestLiteralValue(t *testing.T) {
	for src, want := range map[string]string{
		`"s"`:                            `"s"`,
		`b"s"`:                           `b"s"`,
		`1`:                              `1`,
		`123456789012345678901234567890`: `123456789012345678901234567890`,
		`1.5`:                            `1.5`,
		`-(2)`:                           `-2`,
		`+2`:                             `2`,
		`-"s"`:                           ``,
		`True`:                           `True`,
		`None`:                           `None`,
		`[1, (2, 3)]`:                    `[1, (2, 3)]`,
		`{"a": [1]}`:                     `{"a": [1]}`,
		`{[1]: 2}`:                       ``,
		`{"a": n}`:                       ``,
		`{n: 1}`:                         ``,
		`[n]`:                            ``,
		`(n, 1)`:                         ``,
		`n`:                              ``,
		`len`:                            ``,
		`"a" + "b"`:                      ``,
	} {
		f, err := fileOptions.Parse("x.star", []byte("n = 1\nx = "+src+"\n"), 0)
		if err != nil {
			t.Fatal(err)
		}
		if err := resolve.File(f, programBuiltins().Has, starlark.Universe.Has); err != nil {
			t.Fatal(err)
		}
		v, ok := literalValue(f.Stmts[1].(*syntax.AssignStmt).RHS)
		got := ""
		if ok {
			got = v.String()
		}
		if got != want {
			t.Errorf("%s: got %q, want %q", src, got, want)
		}
	}
}

// A literal pattern of re is compiled by preflight; a computed one is not.
func TestPreflightPatterns(t *testing.T) {
	reg := preflightRegistry(t)
	for body, want := range map[string]string{
		"def f(s):\n    return re.search(\"a+\", s)\n":                           "",
		"def f(p, s):\n    return re.search(p + \"(\", s)\n":                     "",
		"def f(re, s):\n    return re.search(\"(\", s)\n":                        "",
		"def f(s):\n    return re.search(\"(\", s)\n":                            "m.star:7:15: re.search: pattern does not compile: error parsing regexp: missing closing ): `(`",
		"def f(s):\n    return re.sub(pattern = \"[\", repl = \"\", text = s)\n": "m.star:7:15: re.sub: pattern does not compile",
		"def f(s):\n    return re.match(\"x\" * 2, s)\n":                         "",
	} {
		got := strings.Join(preflightCheck(t, reg, body), "\n")
		if want == "" && got != "" || want != "" && !strings.HasPrefix(got, want) {
			t.Errorf("%s:\ngot  %s\nwant %s", body, got, want)
		}
	}
}

// A literal reference is parsed by preflight, and its backend must be built
// in or served by a plugin; the finding never quotes the location.
func TestPreflightSecrets(t *testing.T) {
	reg := preflightRegistry(t)
	for body, want := range map[string]string{
		"def f():\n    return secret(\"env:PW\")\n":          "",
		"def f():\n    return secret(\"file:a/b\")\n":        "",
		"def f(r):\n    return secret(r)\n":                  "",
		"def f(secret):\n    return secret(\"vault:x\")\n":   "",
		"def f():\n    return secret(\"vault:kv/db#pw\")\n":  `m.star:7:19: secret: no plugin in sidera.lock resolves "vault"`,
		"def f():\n    return secret(\"env:1X\")\n":          "m.star:7:19: secret: invalid reference: secret reference \"env:1X\": invalid environment variable name",
		"def f():\n    return secret(\"Vault:hush-hush\")\n": `m.star:7:19: secret: invalid reference: secret reference: invalid backend "Vault"`,
	} {
		got := strings.Join(preflightCheck(t, reg, body), "\n")
		if want == "" && got != "" || want != "" && !strings.HasPrefix(got, want) {
			t.Errorf("%s:\ngot  %s\nwant %s", body, got, want)
		}
		if strings.Contains(got, "kv/db") || strings.Contains(got, "hush") {
			t.Errorf("%s: the finding quotes the location: %s", body, got)
		}
	}
}
