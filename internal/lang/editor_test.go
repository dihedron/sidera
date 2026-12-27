package lang

import (
	"fmt"
	"io/fs"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"
)

// editorFor makes an Editor of the modules in testdata/editor, with the texts
// in over instead of theirs.
func editorFor(t testing.TB, over map[string]string) *Editor {
	t.Helper()
	dir := t.TempDir()
	return &Editor{
		Read: func(label string) ([]byte, error) {
			if s, ok := over[label]; ok {
				return []byte(s), nil
			}
			rel, ok := strings.CutPrefix(label, "//")
			if !ok {
				return nil, fs.ErrNotExist
			}
			return testdata.ReadFile("testdata/editor/" + rel)
		},
		Tree: func(string) (string, bool) { return dir, false },
		Reg:  preflightRegistry(t),
	}
}

// marked takes the mark | out of a text, and gives its offset.
func marked(t testing.TB, s string) (text string, at int) {
	t.Helper()
	at = strings.Index(s, "|")
	if at < 0 {
		t.Fatalf("no mark in %q", s)
	}
	return s[:at] + s[at+1:], at
}

// placeOf finds the n-th occurrence of a word in a text.
func placeOf(t testing.TB, label, text, word string, n int) Place {
	t.Helper()
	at := 0
	for ; n > 0; n-- {
		i := strings.Index(text[at:], word)
		if i < 0 {
			t.Fatalf("no %q", word)
		}
		at += i + len(word)
	}
	at -= len(word)
	before := text[:at]
	return Place{label, strings.Count(before, "\n") + 1, at - strings.LastIndex(before, "\n")}
}

func TestEditorAt(t *testing.T) {
	e := editorFor(t, nil)
	src := testFile("editor/main.star")
	for _, c := range []struct {
		word string
		n    int
		want string // kind, name, type and definition
	}{
		{"t.on", 1, "namespace t  "},
		{"on(h", 1, "operation on  "},
		{"deploy", 1, "function deploy  //lib/web.star:14"},
		{"deploy([", 1, "function deploy  //lib/web.star:14"},
		{"http", 2, "constant PORT  //lib/web.star:12"},
		{"PORT", 1, "constant PORT  //lib/web.star:12"},
		{"//lib/web.star", 1, "module //lib/web.star  //lib/web.star:1"},
		{"ctx", 2, "parameter ctx ctx //main.star:10"},
		{"fleet", 1, "field fleet fleet "},
		{"select", 1, "function select  "},
		{"hosts", 2, "variable hosts hostset //main.star:12"},
		{"address", 1, "field address string "},
		{"changed", 1, "field changed bool "},
		{"out", 1, "field out  "},
		{"site", 4, "parameter site string "},
		{"mode", 1, "argument mode optional[enum{a,b}] "},
		{"port", 1, "argument port int "},
		{"first", 2, "variable first list[host] //main.star:16"},
		{"x.name", 1, "variable x host //main.star:17"},
		{"info", 1, "function info  "},
		{"param.", 1, "namespace param  "},
	} {
		s, from, to, err := e.At(placeOf(t, "//main.star", src, c.word, c.n))
		if err != nil || s == nil {
			t.Errorf("%s: %v, %v", c.word, s, err)
			continue
		}
		typ := s.Type()
		if s.typ.space != "" || s.typ.values != nil {
			typ = ""
		}
		def := ""
		if s.Def.Label != "" {
			def = fmt.Sprintf("%s:%d", s.Def.Label, s.Def.Line)
		}
		if got := fmt.Sprintf("%s %s %s %s", s.Kind, s.Name, typ, def); got != c.want {
			t.Errorf("%s: got %q, want %q", c.word, got, c.want)
		}
		if to <= from {
			t.Errorf("%s: from %d to %d", c.word, from, to)
		}
	}
	if s, _, _, err := e.At(Place{"//main.star", 3, 200}); s != nil || err != nil {
		t.Errorf("beyond the line: %v, %v", s, err)
	}
}

func TestEditorComplete(t *testing.T) {
	const top = "load(\"@op//t\", \"t\")\nload(\"//lib/web.star\", \"deploy\")\n"
	for _, c := range []struct {
		text, prefix string
		has, not     string // names, by spaces
	}{
		{"def main(ctx):\n    t.|\n", "", "on loc", "deploy"},
		{"def main(ctx):\n    t.o|n(1)\n", "o", "on", ""},
		{"def main(ctx):\n    ctx.|\n    return 1\n", "", "fleet params run_id", "on"},
		{"def main(ctx):\n    for h in ctx.fleet.select(\"all\"):\n        h.|\n", "", "address name", ""},
		{"def main(ctx):\n    for h in ctx.|\n", "", "fleet", ""},
		{"def main(ctx):\n    if ctx.|\n", "", "mode", ""},
		{"def main(ctx):\n    r = t.on(1, name = \"x\")\n    r.|", "", "changed skipped", ""},
		{"def main(ctx):\n    t.on(ctx, na|\n", "na", "name mode _become ctx deploy", ""},
		{"def main(ctx):\n    t.on(ctx, name = \"x\", |)\n", "", "mode count", "name"},
		{"def main(ctx):\n    t.on(ctx,\n        mode = \"|\n", "", "a b", "ctx"},
		{"def main(ctx):\n    t.on(ctx, name = \"|\n", "", "", "a ctx"},
		{"def main(ctx):\n    deploy(si|", "si", "site port", ""},
		{"def main(ctx):\n    inner = 1\n    in|\n\ndef after():\n    other = 1\n", "in", "inner ctx main after len True log deploy t", "other"},
		{"x = [y for y in [1] if |]\n", "", "y", ""},
		{"load(\"//l|", "l", "//lib/web.star", ""},
		{"load(\"//lib/web.star\", \"d|", "d", "deploy PORT t", "_hidden _t"},
		{"load(\"@op//t\", \"|\")\n", "", "t", ""},
		{"load(\"@op//none\", \"|\")\n", "", "", "t"},
		{"load(\"//none.star\", \"|\")\n", "", "", "t"},
		{"# a t.|\n", "", "", "on"},
		{"def f(a|):\n    pass\n", "", "", "len"},
		{"log.|", "", "info warn", ""},
		{"x = (((|", "", "len", ""},
		{"x = ]]|", "", "", "len"},
	} {
		text, at := marked(t, top+c.text)
		e := editorFor(t, map[string]string{"//m.star": text})
		got, prefix := e.Complete("//m.star", text, at, func() []string { return []string{"//lib/web.star", "@op//t"} })
		var names []string
		for _, s := range got {
			names = append(names, s.Name)
		}
		for _, w := range strings.Fields(c.has) {
			if !slices.Contains(names, w) {
				t.Errorf("%q: no %s in %v", c.text, w, names)
			}
		}
		for _, w := range strings.Fields(c.not) {
			if slices.Contains(names, w) {
				t.Errorf("%q: %s in %v", c.text, w, names)
			}
		}
		if c.has != "" && !strings.HasSuffix(prefix, c.prefix) {
			t.Errorf("%q: prefix %q", c.text, prefix)
		}
	}
}

func TestEditorCallAt(t *testing.T) {
	const top = "load(\"@op//t\", \"t\")\nload(\"//lib/web.star\", \"deploy\")\ndef main(ctx):\n    "
	for text, want := range map[string]string{
		"deploy(|":                        "deploy hosts site port 0",
		"deploy([], |)":                   "deploy hosts site port 1",
		"deploy([], port = 1|)":           "",
		"deploy([], port = x|)":           "deploy hosts site port 2",
		"deploy(len(|), 1)":               "",
		"deploy([len(x) for x in y|])":    "deploy hosts site port 0",
		"t.on(ctx, name = \"|":            "t.on name image mode count tags 0",
		"t.on(ctx, |":                     "t.on name image mode count tags -1",
		"retry(lambda: 1, attempts = a|)": "retry",
		"depl|oy(1)":                      "",
		"nothing(|)":                      "",
	} {
		src, at := marked(t, top+text)
		c := editorFor(t, map[string]string{"//m.star": src}).CallAt("//m.star", src, at)
		got := ""
		if c != nil {
			got = c.Name
			for _, a := range c.Args {
				got += " " + a.Name
			}
			got += fmt.Sprintf(" %d", c.Active)
		}
		if got != want && (want != "retry" || !strings.HasPrefix(got, "retry ") || strings.HasSuffix(got, "-1")) {
			t.Errorf("%q: got %q, want %q", text, got, want)
		}
	}
}

func TestEditorProblems(t *testing.T) {
	for text, want := range map[string]string{
		"x = 1\n":                               "",
		"x = (\n":                               `2:1: got end of file, want primary expression`,
		"x = y\nz = w\n":                        "1:5: undefined: y\n2:5: undefined: w",
		"load(\"//lib/web.star\", \"deplo\")\n": "1:25: //lib/web.star has no deplo (did you mean deploy?)",
		"load(\"//lib/web.star\", \"_hidden\")\n": "*",
		"load(\"//none.star\", \"x\")\n":          "*",
		"load(\"@op//none\", \"none\")\n":         "1:6: no plugin of the project provides the operation namespace \"none\"",
		"load(\"@op//t\", \"x\")\n":               "1:17: @op//t offers \"t\" only",
		// the operations through another module
		"load(\"//lib/web.star\", \"t\")\ndef f(h):\n    t.onn(h)\n": "3:7: t has no operation onn (did you mean on?)",
		"REQUIRES = requires(plugins = {\"p\": \"[9.0.0,)\"})\n":     "*",
		"load(\"//m.star\", \"x\")\nx = x\n":                         "*", // itself
	} {
		e := editorFor(t, map[string]string{"//m.star": text})
		ps, err := e.Problems("//m.star")
		if err != nil {
			t.Fatal(err)
		}
		var got []string
		for _, p := range ps {
			got = append(got, fmt.Sprintf("%d:%d: %s", p.Line, p.Col, p.Text))
		}
		if g := strings.Join(got, "\n"); g != want && (want != "*" || g == "") {
			t.Errorf("%q: got\n%s\nwant\n%s", text, g, want)
		}
	}
	for _, label := range []string{"//main.star", "//lib/web.star"} {
		if ps, err := editorFor(t, nil).Problems(label); err != nil || len(ps) > 0 {
			t.Errorf("%s: %v, %v", label, ps, err)
		}
	}
}

func TestEditorOutlineAndReferences(t *testing.T) {
	e := editorFor(t, nil)
	syms, err := e.Outline("//lib/web.star")
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, s := range syms {
		names = append(names, s.Kind+" "+s.Name)
	}
	if got := strings.Join(names, ", "); got != "constant t, constant PORT, function deploy, function _hidden" {
		t.Error(got)
	}
	at := placeOf(t, "//main.star", testFile("editor/main.star"), "deploy", 1)
	refs, err := e.References(t.Context(), at, []string{"//main.star", "//lib/web.star", "//none.star"})
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, r := range refs {
		got = append(got, fmt.Sprintf("%s:%d:%d", filepath.Base(r.Label), r.Line, r.Col))
	}
	slices.Sort(got)
	if s := strings.Join(slices.Compact(got), " "); s != "main.star:16:13 main.star:4:25 web.star:14:5" {
		t.Error(s)
	}
	// a local name stays in its module
	at = placeOf(t, "//main.star", testFile("editor/main.star"), "done", 1)
	if refs, err = e.References(t.Context(), at, []string{"//lib/web.star"}); err != nil || len(refs) != 2 {
		t.Errorf("%v, %v", refs, err)
	}
}

// A fleet file has names of its own.
func TestEditorFleet(t *testing.T) {
	const text = "host(\"web1\", address = \"192.0.2.1\")\nparallel(1)\nload(\"//lib/web.star\", \"deploy\")\n"
	e := editorFor(t, map[string]string{"//fleet.star": text})
	e.Fleet = func(label string) bool { return label == "//fleet.star" }
	ps, err := e.Problems("//fleet.star")
	if err != nil || len(ps) != 2 || ps[0].Text != "undefined: parallel" || ps[1].Text != "a fleet file cannot load modules" {
		t.Errorf("%v, %v", ps, err)
	}
	s, _, _, err := e.At(Place{"//fleet.star", 1, 2})
	if err != nil || s == nil || s.Func == nil {
		t.Errorf("host: %v, %v", s, err)
	}
	got, _ := e.Complete("//fleet.star", "h", 1, nil)
	var names []string
	for _, s := range got {
		names = append(names, s.Name)
	}
	if !slices.Contains(names, "group") || slices.Contains(names, "parallel") {
		t.Error(names)
	}
	if c := e.CallAt("//fleet.star", "host(", 5); c == nil || c.Name != "host" {
		t.Error(c)
	}
}

// Two modules that load each other are a mistake that the editor survives.
func TestEditorCycle(t *testing.T) {
	e := editorFor(t, map[string]string{
		"//a.star": "load(\"//b.star\", _x = \"x\")\nx = _x\n",
		"//b.star": "load(\"//a.star\", _x = \"x\")\nx = _x\n",
	})
	if _, _, _, err := e.At(Place{"//a.star", 2, 1}); err != nil {
		t.Error(err)
	}
	if _, err := e.Names("//a.star"); err != nil {
		t.Error(err)
	}
}

func TestOffset(t *testing.T) {
	const s = "aé\nb"
	for _, c := range [][3]int{{1, 1, 0}, {1, 2, 1}, {1, 3, 3}, {1, 9, 3}, {2, 1, 4}, {2, 2, 5}, {9, 1, 5}} {
		if got := Offset(s, c[0], c[1]); got != c[2] {
			t.Errorf("%v: %d", c, got)
		}
	}
}

// FuzzEditor: the text in an editor is broken most of the time, and may be
// anybody's. No question about it panics, wherever the cursor is.
func FuzzEditor(f *testing.F) {
	for _, s := range []string{testFile("editor/main.star"), testFile("editor/lib/web.star"), "load(\"//", "x = t.on(h, mode = \"", "def f(", "x = '''\n{[(", "for x in y:\n  x."} {
		f.Add(s, len(s))
		f.Add(s, len(s)/2)
	}
	e := editorFor(f, nil)
	read := e.Read
	f.Fuzz(func(_ *testing.T, text string, at int) {
		// nothing takes long, whatever the text
		slow := time.AfterFunc(5*time.Second, func() { panic("slow: " + strconv.Quote(text)) })
		defer slow.Stop()
		e.Read = func(label string) ([]byte, error) {
			if label == "//m.star" {
				return []byte(text), nil
			}
			return read(label)
		}
		e.Complete("//m.star", text, at, func() []string { return nil })
		e.CallAt("//m.star", text, at)
		_, _ = e.Problems("//m.star")
		_, _ = e.Names("//m.star")
		_, _ = e.Outline("//m.star")
		_, _, _, _ = e.At(Place{"//m.star", 1 + at%7, 1 + at%11})
	})
}
