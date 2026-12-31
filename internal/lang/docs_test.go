package lang

import (
	"errors"
	"fmt"
	"strings"
	"testing"
)

// TestReadDocs reads documentation that is complete: every part is in its
// place, and nothing is reported.
func TestReadDocs(t *testing.T) {
	d, problems, err := ReadDocs("a.star", []byte(testFile("docs-good.star")))
	if err != nil || len(problems) > 0 {
		t.Fatalf("%v %v", problems, err)
	}
	if d.Summary != "Keeps a service on hosts." || !strings.HasSuffix(d.Text, "\n\nStart with deploy().") {
		t.Errorf("module: %q %q", d.Summary, d.Text)
	}
	if got, want := fmt.Sprintf("%+v", d.Params), "[{Name:size Type:int Default:3 Required:false Doc:how many} {Name:kind Type:enum{a,b} Default: Required:true Doc:which one} {Name:names Type:list[string] Default:[] Required:false Doc:the names}]"; got != want {
		t.Errorf("params:\n%s\n%s", got, want)
	}
	if len(d.Constants) != 1 || d.Constants[0].Name != "PORT" || d.Constants[0].Doc != "The port that the service listens on." {
		t.Errorf("constants: %+v", d.Constants)
	}
	if len(d.Functions) != 3 || d.Functions[1].Name != "quiet" || d.Functions[2].Returns == nil {
		t.Fatalf("functions: %+v", d.Functions)
	}
	f := d.Functions[0]
	if f.Signature != `deploy(hosts, name, *rest, force = "a, b", mode = {"x": [1, 2]}, **more)` {
		t.Errorf("signature: %s", f.Signature)
	}
	if got, want := fmt.Sprintf("%+v", f.Args[0]), "{Name:hosts Type:list[host] Default: Required:true Doc:where it goes; a text that goes on.}"; got != want {
		t.Errorf("args: %s", got)
	}
	if f.Returns.Type != "dict" || f.Returns.Doc != "from each host to its state." || f.Fails != "When it cannot.\n\nOr when it does not want to." || f.Example != "if True:\n    deploy([], \"x\")" {
		t.Errorf("sections: %+v %q %q", f.Returns, f.Fails, f.Example)
	}
	if _, _, err := ReadDocs("a.star", []byte("def")); err == nil {
		t.Error("a file that does not parse: no error")
	}
}

// TestReadDocsProblems reads documentation with every mistake there is.
func TestReadDocsProblems(t *testing.T) {
	_, problems, err := ReadDocs("a.star", []byte(testFile("docs-bad.star")))
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, p := range problems {
		got = append(got, fmt.Sprintf("%d: %s", p.Line, p.Text))
	}
	if s, want := strings.Join(got, "\n"), strings.TrimSpace(strings.ReplaceAll(testFile("docs-bad.txt"), "\r\n", "\n")); s != want {
		t.Errorf("got\n%s\nwant\n%s", s, want)
	}
	_, problems, _ = ReadDocs("a.star", []byte("\"\"\"A module.\"\"\"\nPARAMS = 1\n"))
	if len(problems) != 1 || !strings.Contains(problems[0].Text, "not a call of params()") {
		t.Errorf("PARAMS that is no call: %v", problems)
	}
}

func TestDocTypes(t *testing.T) {
	for _, s := range []string{"string", "list[host]", "map[string, optional[int]]", "enum{a,b}", "Settings", "tuple", " any "} {
		if err := checkDocType(s); err != nil {
			t.Errorf("%s: %v", s, err)
		}
	}
	for _, s := range []string{"", "str", "list", "list[", "map[int, int]", "map[string]", "int or None", "list[str]", strings.Repeat("list[", 20)} {
		if err := checkDocType(s); err == nil {
			t.Errorf("%q: no error", s)
		}
	}
}

// TestFunctionUses follows the calls into other modules, and says so when one
// is not there.
func TestFunctionUses(t *testing.T) {
	files := map[string]string{"//a.star": "docs-good.star", "//lib/other.star": "docs/other.star"}
	read := func(label string) ([]byte, error) {
		if f, ok := files[label]; ok {
			return []byte(testFile(f)), nil
		}
		return nil, errors.New("not here")
	}
	by, err := FunctionUses("//a.star", read, usesRegistry(t))
	if err != nil {
		t.Fatal(err)
	}
	for name, want := range map[string]string{
		"_seen":  "only reads on hosts (h.query*); *: as its author says",
		"quiet":  "unknown (//lib/missing.star); reads on hosts (h.look)",
		"deploy": "acts on hosts (h.run); reads on hosts (h.query*); *: as its author says",
		"main":   "acts on hosts (h.run); reads on hosts (h.query*); *: as its author says",
	} {
		if got := Summary(by[name], true); got != want {
			t.Errorf("%s: %s, want %s", name, got, want)
		}
	}
	for _, label := range []string{"//none.star", "//bad.star"} {
		files["//bad.star"] = "docs-bad.txt"
		if _, err := FunctionUses(label, read, usesRegistry(t)); err == nil {
			t.Errorf("%s: no error", label)
		}
	}
}

// FuzzReadDocs reads any source: it gives an error or documentation whose
// problems are on lines that exist, and never panics. The same text is read as
// the documentation of an operation, which a plugin sends.
func FuzzReadDocs(f *testing.F) {
	f.Add(testFile("docs-good.star"))
	f.Add(testFile("docs-bad.star"))
	f.Add("def f(a = \"\"\"x\ny\"\"\", *, b):\n    \"\"\"\n\n Args:\n\n\n\"\"\"\n")
	f.Add("Does it.\n\nMore.\n\nFails:\n  Never.\n\nExample:\n  x.y(h)\n")
	f.Fuzz(func(t *testing.T, src string) {
		if d, _ := ReadOperationDoc("x.y", src); strings.Contains(d.Summary, "\n") {
			t.Fatalf("summary %q", d.Summary)
		}
		_, problems, err := ReadDocs("a.star", []byte(src))
		if err != nil {
			return
		}
		for _, p := range problems {
			if p.Line < 1 || p.Text == "" {
				t.Fatalf("problem %+v", p)
			}
		}
	})
}

// TestAboutCourse reads what a course says of itself, for each way to write it.
func TestAboutCourse(t *testing.T) {
	const (
		module = "\"\"\"Keeps a shop.\n\nAll of it.\n\"\"\"\n"
		main   = "def main(ctx):\n    \"\"\"Opens it.\"\"\"\n"
		status = "def status(ctx):\n    \"\"\"Says whether it is open.\n\n    To anybody.\n\n    Args:\n        ctx: the context.\n    \"\"\"\n"
	)
	for name, c := range map[string]struct{ src, entry, summary, text string }{
		"its module":               {module + main + status, "main", "Keeps a shop.", "Keeps a shop.\n\nAll of it."},
		"main alone":               {main, "main", "Opens it.", "Opens it."},
		"another function":         {module + main + status, "status", "Says whether it is open.", "Says whether it is open.\n\nTo anybody.\n\nKeeps a shop.\n\nAll of it."},
		"a function that is mute":  {module + "def status(ctx):\n    pass\n", "status", "Keeps a shop.", "Keeps a shop.\n\nAll of it."},
		"nothing":                  {"def main(ctx):\n    pass\n", "main", "", ""},
		"a file that is no course": {"def", "main", "", ""},
	} {
		if summary, text := aboutCourse("a.star", []byte(c.src), c.entry); summary != c.summary || text != c.text {
			t.Errorf("%s: %q %q", name, summary, text)
		}
	}
}
