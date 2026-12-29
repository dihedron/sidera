package lang

import (
	"io/fs"
	"maps"
	"regexp"
	"slices"
	"strings"
	"testing"

	"go.starlark.net/starlark"
	"go.starlark.net/starlarkstruct"
)

// names are the names of the functions and the constants of a documentation.
func names(d *ModuleDoc) []string {
	var out []string
	for _, f := range d.Functions {
		out = append(out, f.Name)
	}
	for _, c := range d.Constants {
		out = append(out, c.Name)
	}
	slices.Sort(out)
	return out
}

// Every builtin is documented, nothing else is, and each parameter of the
// documentation is one that the builtin knows.
func TestBuiltinDocs(t *testing.T) {
	docs, err := Builtins()
	if err != nil {
		t.Fatal(err)
	}
	var functions, namespaces []string
	for name, v := range Predeclared("//a_test.star") {
		m, ok := v.(*starlarkstruct.Module)
		if !ok {
			functions = append(functions, name)
			knows(t, docs.Course, name, v)
			continue
		}
		namespaces = append(namespaces, name)
		d := docs.Namespaces[name]
		if d == nil {
			t.Errorf("%s has no documentation", name)
			continue
		}
		if got, want := names(d), slices.Sorted(maps.Keys(m.Members)); !slices.Equal(got, want) {
			t.Errorf("%s: the documentation has %v, the program %v", name, got, want)
		}
		for member, v := range m.Members {
			knows(t, d, member, v)
		}
	}
	slices.Sort(functions)
	slices.Sort(namespaces)
	if got := names(docs.Course); !slices.Equal(got, functions) {
		t.Errorf("the documentation has %v, the program %v", got, functions)
	}
	if got := slices.Sorted(maps.Keys(docs.Namespaces)); !slices.Equal(got, namespaces) {
		t.Errorf("the documentation has the namespaces %v, the program %v", got, namespaces)
	}
	if got, want := names(docs.FleetFile), []string{"group", "host", "secret", "struct"}; !slices.Equal(got, want) {
		t.Errorf("a fleet file: the documentation has %v, the program %v", got, want)
	}
}

// positional are the errors of a builtin that was given by name what it takes
// by position only.
var positional = regexp.MustCompile(`unexpected keyword argument|is reserved|got 0 arguments|missing function|want the text`)

// knows calls a builtin with each parameter that its documentation has, by
// name, and the first one by position before the others. A parameter that has no name for the
// program must be documented as "given by position". host is left out: it
// wants a run before it reads its arguments, and hostSpec reads them.
func knows(t *testing.T, d *ModuleDoc, name string, v starlark.Value) {
	t.Helper()
	i := slices.IndexFunc(d.Functions, func(f FuncDoc) bool { return f.Name == name })
	if i < 0 {
		return // reported by the caller
	}
	for n, a := range d.Functions[i].Args {
		if strings.HasPrefix(a.Name, "*") {
			continue
		}
		var args starlark.Tuple
		if n > 0 {
			args = starlark.Tuple{starlark.String("1")}
		}
		kwargs := []starlark.Tuple{{starlark.String(a.Name), starlark.String("1")}}
		var err error
		if name == "host" {
			_, err = hostSpec("host", args, kwargs)
		} else {
			_, err = starlark.Call(&starlark.Thread{}, v, args, kwargs)
		}
		byName := err == nil || !positional.MatchString(err.Error())
		if said := !strings.Contains(a.Doc, "by position"); byName != said {
			t.Errorf("%s: %s: by name in the program: %v, in the documentation: %v (%v)", name, a.Name, byName, said, err)
		}
	}
}

// The attributes of the values are those of the documentation.
func TestBuiltinTypeDocs(t *testing.T) {
	docs, err := Builtins()
	if err != nil {
		t.Fatal(err)
	}
	fields := func(v starlark.Value) []string {
		return slices.Sorted(slices.Values(v.(starlark.HasAttrs).AttrNames()))
	}
	m, err := starlark.Call(&starlark.Thread{}, starlark.NewBuiltin("re.match", reFind), starlark.Tuple{starlark.String("a"), starlark.String("a")}, nil)
	if err != nil {
		t.Fatal(err)
	}
	want := map[string][]string{
		"ctx":      {"fleet", "mode", "now", "params", "run_id"},
		"fleet":    fields(&Fleet{}),
		"host":     fields(&Host{}),
		"hostset":  fields(&HostSet{}),
		"perhost":  fields(&PerHost{}),
		"outcome":  fields(outcome(nil, nil)),
		"error":    fields(errorValue(fs.ErrNotExist)),
		"result":   fields((&answer{}).value(&Operation{}, nil)),
		"match":    fields(m),
		"call":     fields(callValue(nil, nil, &Record{typ: &RecordType{}}, options{})),
		"endpoint": fields(&Endpoint{}),
		"approval": fields(&Record{typ: approval().out}),
		"secret":   fields(&Secret{}),
	}
	for name, attrs := range want {
		d := docs.Types[name]
		if d == nil {
			t.Errorf("%s has no documentation", name)
			continue
		}
		if got := names(d); !slices.Equal(got, attrs) {
			t.Errorf("%s: the documentation has %v, the program %v", name, got, attrs)
		}
		if !slices.Contains(docTypes, name) && name != "secret" {
			t.Errorf("%s is not a type that documentation may name", name)
		}
	}
	if len(docs.Types) != len(want) {
		t.Errorf("the documentation has the types %v", slices.Sorted(maps.Keys(docs.Types)))
	}
}

// The modules of @std pass the check that sidera module show --strict makes.
func TestStdModuleDocs(t *testing.T) {
	files, err := fs.Glob(StdFS(), "*.star")
	if err != nil || len(files) == 0 {
		t.Fatal(files, err)
	}
	for _, f := range files {
		src, err := fs.ReadFile(StdFS(), f)
		if err != nil {
			t.Fatal(err)
		}
		_, problems, err := ReadDocs(f, src)
		if err != nil {
			t.Fatal(err)
		}
		for _, p := range problems {
			t.Errorf("%s:%d: %s", f, p.Line, p.Text)
		}
	}
}

func TestReadOperationDoc(t *testing.T) {
	d, problems := ReadOperationDoc("x.y", "Does it.\n\nOne\nparagraph.\n\nAnother.\n\nFails:\n  Never.\n\nExample:\n  x.y(h)\n")
	want := OperationDoc{Summary: "Does it.", Text: "One\nparagraph.\n\nAnother.", Fails: "Never.", Example: "x.y(h)"}
	if d != want || len(problems) > 0 {
		t.Errorf("got %+v, %v", d, problems)
	}
	if d, problems = ReadOperationDoc("x.y", "one line, of an older plugin"); d.Summary != "one line, of an older plugin" || len(problems) != 1 {
		t.Errorf("got %+v, %v", d, problems)
	}
	if _, problems = ReadOperationDoc("x.y", "Does it.\n\nReturns:\n  bool: whether.\n"); len(problems) != 1 {
		t.Errorf("got %v", problems)
	}
	if d, _ = ReadOperationDoc("x.y", ""); d != (OperationDoc{}) {
		t.Errorf("got %+v", d)
	}
}
