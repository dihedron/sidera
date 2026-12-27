package lang

import (
	"strings"
	"testing"

	"go.starlark.net/starlark"

	"github.com/dihedron/sidera/internal/secret"
)

const appConf = "# WEB\na = \"1\"\nb = \"x \\\"y\\\"\"\nexec = 'it'\\''s'\nextra:\n  l:\n    - 1\n  s: \"yes\"\n"

func TestTemplateFuncs(t *testing.T) {
	for expr, want := range map[string]string{
		`{{ lower "aB" }}{{ upper "aB" }}{{ trim " x " }}`:                                 "abABx",
		`{{ trimPrefix "v" "v1" }}{{ trimSuffix ".x" "a.x" }}{{ "a.b" | replace "." "" }}`: "1aab",
		`{{ contains "b" "abc" }} {{ hasPrefix "b" "abc" }} {{ hasSuffix "c" "abc" }}`:     "true false true",
		`{{ splitList "," "a,b" | join "-" }} {{ join "," .l }}`:                           "a-b 1,x,",
		`{{ indent 2 "a\nb" }}|{{ nindent 1 "a" }}`:                                        "  a\n  b|\n a",
		`{{ repeat 3 "ab" }} {{ quote "a\"b" .n }}{{ quote .none }}`:                       `ababab "a\"b" "3"`,
		`{{ default 1 "" }} {{ .none | default "d" }} {{ .n | default 1 }}`:                "1 d 3",
		`{{ index . "gone" | default "d" }} {{ default 7 0 }} {{ default 7 .l | len }}`:    "d 7 3",
		`{{ ternary "a" "b" true }} {{ empty .none }} {{ empty .l }} {{ empty (list) }}`:   "a true false true",
		`{{ hasKey . "n" }} {{ hasKey . "gone" }} {{ keys .m | join "," }}`:                "true false a,b",
		`{{ list 1 "x" | join " " }} {{ add 1 2 .n }} {{ sub 1 .n }} {{ mul 2 .n }}`:       "1 x 6 -2 6",
		`{{ div 7 2 }} {{ mod 7 2 }} {{ add (len "abc") 1 }}`:                              "3 1 4",
		`{{ toJson .m }} {{ toJson "<&>" }} {{ toJson .none }}`:                            `{"a":true,"b":2.5} "<&>" null`,
		`{{ toYaml .m }}|{{ list 1 "no" | toYaml }}`:                                       "a: true\nb: 2.5|- 1\n- \"no\"",
		`{{ shquote "it's" }} {{ shquote .n }} {{ shquote "" }} {{ shquote .none }}`:       `'it'\''s' '3' '' ''`,
		`{{ iniquote "a\\b\"c" }}`:                                                         `"a\\b\"c"`,
	} {
		expr = strings.ReplaceAll(expr, "\n", `\n`)
		v, _, err := evalIn(t, "template.render('''"+strings.ReplaceAll(expr, `\`, `\\`)+"''', n = 3, l = [1, 'x', None], m = {'b': 2.5, 'a': True}, none = None)", RunOptions{})
		if err != nil {
			t.Errorf("%s: %v", expr, err)
		} else if got, _ := starlark.AsString(v); got != want {
			t.Errorf("%s = %q, want %q", expr, got, want)
		}
	}
	for expr, want := range map[string]string{
		`{{ repeat 9223372036854775807 "ab" }}`:                            "larger than 1048576 bytes",
		`{{ repeat -1 "ab" }}`:                                             "negative",
		`{{ indent 9223372036854775807 "a" }}`:                             "larger than",
		`{{ indent -1 "a" }}`:                                              "negative",
		`{{ $x := repeat 1000 "a" }}{{ replace "a" $x (repeat 1000 $x) }}`: "larger than",
		`{{ $x := repeat 1000000 "a" }}{{ list $x $x | join "" }}`:         "larger than",
		`{{ $x := repeat 1000000 "'" }}{{ shquote $x }}`:                   "larger than",
		`{{ div 1 0 }}`:                   "division by zero",
		`{{ mod 1 0 }}`:                   "division by zero",
		`{{ add 9223372036854775807 1 }}`: "out of the range",
		`{{ add 1 "1" }}`:                 "want a whole number, got string",
		`{{ quote (list 1) }}`:            "not a list",
		`{{ iniquote "a\\nb" }}`:          "INI file",
		`{{ shquote "a\\x00b" }}`:         "NUL",
		`{{ env "HOME" }}`:                `function "env" not defined`,
		`{{ now }}`:                       `function "now" not defined`,
	} {
		_, _, err := evalIn(t, "template.render('''"+expr+"''')", RunOptions{})
		wantErr(t, err, want)
	}
}

func TestTemplateFile(t *testing.T) {
	conf := `opts = {"b": 'x "y"', "a": 1}, cmd = "it's", extra = {"s": "yes", "l": [1]}`
	files := func(body string) map[string]string {
		f := courseFiles("def main(ctx):\n    return " + body + "\n")
		f["templates/app.conf.tmpl"] = testFile("templates/app.conf.tmpl")
		return f
	}
	v, _ := mustRun(t, runCase{files: files(`template.render(src = "templates/app.conf.tmpl", name = "web", ` + conf + `)`)})
	if got, _ := starlark.AsString(v); got != appConf {
		t.Errorf("%q", got)
	}
	crlf := files(`template.render(src = "crlf", x = 1)`)
	crlf["crlf"] = "a {{ .x }}\r\nb\r\n"
	if v, _ = mustRun(t, runCase{files: crlf}); v.String() != `"a 1\nb\n"` {
		t.Errorf("CRLF: %s", v)
	}
	// with the text, src is a name like any other
	v, _ = mustRun(t, runCase{files: files(`template.render("{{ .src }}", src = "x")`)})
	if v.String() != `"x"` {
		t.Errorf("%s", v)
	}
	for body, want := range map[string]string{
		`template.render(name = "x")`:                                "want the text of the template, or src",
		`template.render(src = 1)`:                                   "src: want string, got int",
		`template.render(src = "templates/gone")`:                    `src "templates/gone"`,
		`template.render(src = "../x")`:                              "escapes",
		`template.render(src = "/etc/passwd")`:                       "escapes",
		`template.render(src = "templates/app.conf.tmpl", name = 1)`: "template: templates/app.conf.tmpl:1:",
	} {
		_, _, err := course(t, runCase{files: files(body)})
		wantErr(t, err, want)
	}
}

// A module from Git reads its own files, while it loads and after.
func TestTemplateGitModule(t *testing.T) {
	const label = "@git//github.com/o/lib:app/use.star@v1"
	l, _, dir := gitProject(t, "load(\""+label+"\", \"AT_LOAD\", \"render\", \"escape\")\ndef test_x(ctx):\n    return [AT_LOAD, render(name = \"n\", opts = {}, cmd = 1)]\ndef test_y(ctx):\n    escape()\n")
	for name, text := range map[string]string{"app/use.star": testFile("templates/use.star"), "files/app.conf.tmpl": testFile("templates/app.conf.tmpl")} {
		if err := writeFile(dir+"/"+gitDir+"/"+name, text); err != nil {
			t.Fatal(err)
		}
	}
	for entry, want := range map[string]string{"test_x": "", "test_y": "a module's files are paths in its own tree"} {
		p, err := Load(l, dir+"/main_test.star", entry)
		if err != nil {
			t.Fatal(err)
		}
		v, err := p.Run(t.Context(), RunOptions{RunID: "test", Mode: TestMode, Now: TestNow})
		if want != "" {
			wantErr(t, err, want)
		} else if err != nil || v.String() != `["# LOAD\nexec = 'true'\n", "# N\nexec = '1'\n"]` {
			t.Errorf("%v, %v", v, err)
		}
	}
}

// Functions see the values of secrets only when the text is used, and an
// error names no value.
func TestTemplateFuncsSecret(t *testing.T) {
	render := func(text string) (*Secret, error) {
		v, err := templateRender(&starlark.Thread{}, starlark.NewBuiltin("template.render", nil), starlark.Tuple{starlark.String(text)},
			[]starlark.Tuple{{starlark.String("p"), &Secret{ref: secret.Ref{Backend: "env", Location: "PW"}, value: []byte("it's\nso")}}})
		if err != nil {
			return nil, err
		}
		return v.(*Secret), nil
	}
	s, err := render(`{{ shquote .p }}`)
	if err != nil {
		t.Fatal(err)
	}
	r := &runtime{}
	if got, err := r.reveal(t.Context(), s); err != nil || string(got) != "'it'\\''s\nso'" {
		t.Errorf("%q %v", got, err)
	}
	if s, err = render(`{{ iniquote .p }}`); err != nil {
		t.Fatal(err)
	}
	if _, err := r.reveal(t.Context(), s); err == nil || strings.Contains(err.Error(), "it's") {
		t.Errorf("%v", err)
	}
}

// With an Unknown among the data, a text made by functions is unknown; one
// without them keeps the rest of the text.
func TestTemplateFuncsUnknown(t *testing.T) {
	r := newRuntime(nil, nil, 0, nil)
	r.setMode("check", "r1")
	thr := &starlark.Thread{}
	thr.SetLocal(localRuntime, r)
	env := starlark.StringDict{"u": r.unknown("a.b(h).out.x"), "template": programBuiltins()["template"], "_net": netModule()}
	for expr, unknown := range map[string]bool{
		`template.render("{{ upper .x }}", x = u)`:                  true,
		`template.render("{{ upper .y }}", x = {"a": [u]}, y = "")`: true,
		`template.render(src = u)`:                                  true,
		`_net.host(u, 1)`:                                           true,
		`_net.contains("10.0.0.0/8", u)`:                            true,
		`template.render("a {{ .x }}", x = u)`:                      false,
	} {
		v, err := starlark.EvalOptions(fileOptions, thr, "t.star", expr, env)
		if err != nil {
			t.Fatalf("%s: %v", expr, err)
		}
		if _, ok := v.(*unknownVal); ok != unknown {
			t.Errorf("%s = %s", expr, v)
		}
	}
}

func TestStdModules(t *testing.T) {
	mustRun(t, runCase{files: courseFiles(testFile("std/check.star"))})
	// _net is for @std only
	_, _, err := course(t, runCase{files: courseFiles("def main(ctx):\n    return _net\n")})
	wantErr(t, err, "undefined: _net")
}

func TestPreflightTemplates(t *testing.T) {
	c := checker{dir: t.TempDir()}
	if err := writeFile(c.dir+"/a.tmpl", "x"); err != nil {
		t.Fatal(err)
	}
	for body, want := range map[string]string{
		`template.render(src = "a.tmpl", x = 1)`: "",
		`template.render("{{.src}}", src = "b")`: "",
		`template.render(**{"src": "b"})`:        "",
		`template.render(x = 1, src = "b.tmpl")`: `m.star:1:34: src "b.tmpl": no such file in the project`,
	} {
		errs := c.checkModule("m.star", []byte("x = "+body+"\n"))
		if want == "" && len(errs) != 0 || want != "" && (len(errs) != 1 || errs[0].Error() != want) {
			t.Errorf("%s: %v, want %s", body, errs, want)
		}
	}
}

// FuzzTemplateFuncs: values come from hosts and files (untrusted). What the
// quoting functions write reads back as the value, and no function panics or
// gives more than a template may.
func FuzzTemplateFuncs(f *testing.F) {
	f.Add("it's", `a\"b`, 3)
	f.Add("", "\x00\n", -1)
	f.Add("'", "\xff", 1<<62)
	f.Fuzz(func(t *testing.T, a, b string, n int) {
		small := func(s string, err error) {
			if err == nil && len(s) > MaxTemplateSize+1 {
				t.Fatalf("%d bytes", len(s))
			}
		}
		small(repeatText(n, a))
		small(indentText(n, a))
		small(replaceText(a, b, a+b+a))
		small(joinText(a, []any{a, b, int64(n), nil}))
		small(quoteText(a, b))
		if s, err := shQuote(a); err == nil && strings.ReplaceAll(s[1:len(s)-1], `'\''`, "'") != a {
			t.Fatalf("shquote %q -> %s", a, s)
		}
		if s, err := iniQuote(a); err == nil && strings.NewReplacer(`\\`, `\`, `\"`, `"`).Replace(s[1:len(s)-1]) != a {
			t.Fatalf("iniquote %q -> %s", a, s)
		}
		if s, err := toYAML(a); err == nil {
			// the line break after {{ }} in the template
			if v, err := DecodeYAML([]byte(s + "\n")); err != nil || v != a {
				t.Fatalf("toYaml %q -> %q -> %v, %v", a, s, v, err)
			}
		}
	})
}

// stdFunc is a function of a module of @std, called with strings.
func stdFunc(tb testing.TB, module, name string) func(args ...starlark.Value) (starlark.Value, error) {
	l, err := NewLoader(LoaderOptions{Root: tb.TempDir()})
	if err != nil {
		tb.Fatal(err)
	}
	tb.Cleanup(func() { _ = l.Close() })
	g, err := l.Load("@std//" + module + ".star")
	if err != nil {
		tb.Fatal(err)
	}
	return func(args ...starlark.Value) (starlark.Value, error) {
		return starlark.Call(&starlark.Thread{}, g[name], args, nil)
	}
}

// FuzzVersion: versions are what software prints (untrusted). Any three that
// compare are in one order.
func FuzzVersion(f *testing.F) {
	f.Add("1.0", "1.0rc1", "1.0p1")
	f.Add("v2", "2.0-beta", "2+x")
	f.Add("1a1", "1.0", "1..rc")
	call := stdFunc(f, "version", "compare")
	compare := func(a, b string) (int, bool) {
		v, err := call(starlark.String(a), starlark.String(b))
		if err != nil {
			return 0, false
		}
		n, err := starlark.AsInt32(v)
		return n, err == nil
	}
	f.Fuzz(func(t *testing.T, a, b, c string) {
		ab, ok1 := compare(a, b)
		bc, ok2 := compare(b, c)
		ac, ok3 := compare(a, c)
		if !ok1 || !ok2 || !ok3 {
			return
		}
		if ba, _ := compare(b, a); ba != -ab {
			t.Fatalf("%q %q: %d and %d", a, b, ab, ba)
		}
		if aa, _ := compare(a, a); aa != 0 {
			t.Fatalf("%q is not itself", a)
		}
		if ab <= 0 && bc <= 0 && ac > 0 {
			t.Fatalf("%q <= %q <= %q, but not the first and the last", a, b, c)
		}
	})
}

// FuzzNet: networks come from fleets and hosts (untrusted). Each address that
// host gives is in its network.
func FuzzNet(f *testing.F) {
	f.Add("10.0.0.0/24", 5)
	f.Add("fd00::/64", -1)
	f.Add("::ffff:10.0.0.0/100", 1)
	f.Add("0.0.0.0/0", 1<<40)
	host, contains := stdFunc(f, "net", "host"), stdFunc(f, "net", "contains")
	f.Fuzz(func(t *testing.T, s string, n int) {
		a, err := host(starlark.String(s), starlark.MakeInt(n))
		if err != nil {
			return
		}
		if in, err := contains(starlark.String(s), a); err != nil || in != starlark.True {
			t.Fatalf("host(%q, %d) = %s, in it: %v, %v", s, n, a, in, err)
		}
	})
}
