package lang

import (
	"cmp"
	"io/fs"
	"path/filepath"
	"strings"
	"testing"

	"google.golang.org/protobuf/proto"

	pluginv1 "github.com/dihedron/sidera/pkg/plugin/v1"
)

// usesRegistry has an operation of each mark and place: h on hosts, a on an
// API and l on the controller.
func usesRegistry(t testing.TB) *Registry {
	t.Helper()
	const (
		target  = pluginv1.OperationKind_OPERATION_KIND_TARGET
		api     = pluginv1.OperationKind_OPERATION_KIND_API
		local   = pluginv1.OperationKind_OPERATION_KIND_LOCAL
		connect = pluginv1.OperationKind_OPERATION_KIND_CONNECT
		ensures = pluginv1.Effect_EFFECT_ENSURES
		reads   = pluginv1.Effect_EFFECT_READS
	)
	reg, err := NewRegistry(fake{&pluginv1.Manifest{Name: "p", Operations: []*pluginv1.Operation{
		{Namespace: "h", Name: "look", Kind: target, Effect: reads},
		{Namespace: "h", Name: "query", Kind: target, Effect: reads, Claimed: true},
		{Namespace: "h", Name: "keep", Kind: target, Effect: ensures},
		{Namespace: "h", Name: "fetch", Kind: target, Effect: ensures, ChangesController: true},
		{Namespace: "h", Name: "run", Kind: target},
		{Namespace: "a", Name: "connect", Kind: connect},
		{Namespace: "a", Name: "thing", Kind: api, Effect: ensures},
		{Namespace: "l", Name: "get", Kind: local, Effect: reads},
	}}})
	if err != nil {
		t.Fatal(err)
	}
	return reg
}

func TestUses(t *testing.T) {
	reg := usesRegistry(t)
	const (
		h    = "load(\"@op//h\", \"h\")\n"
		allH = "acts on hosts (h.run); ensures on hosts (h.keep), controller (h.fetch); reads on hosts (h.look h.query*); *: as its author says"
	)
	for src, want := range map[string]string{
		"def f(x):\n    return x\n":                        "runs no operation",
		h + "def f(x):\n    return x\n":                    "runs no operation",
		h + "def f(x):\n    h.look(x)\n":                   "only reads on hosts (h.look)",
		h + "def f(x):\n    h.query(x)\n    h.look(x)\n":   "only reads on hosts (h.look h.query*); *: as its author says",
		h + "def f(x):\n    h.fetch(x)\n    h.look(x)\n":   "ensures on controller (h.fetch); reads on hosts (h.look)",
		h + "def f(h):\n    h.run(1)\n":                    "runs no operation", // another h
		h + "def f(x):\n    if False:\n        h.run(x)\n": "acts on hosts (h.run)",
		"load(\"@op//a\", \"a\")\nload(\"@op//l\", \"l\")\ndef f():\n    c = a.connect(name = \"x\")\n    a.thing(c)\n    l.get()\n": "ensures on API (a.thing); reads on controller (l.get)",
		// named, not called
		h + "OPS = {\"x\": h.run}\n":                             "acts on hosts (h.run)",
		h + "def f(x):\n    retry(lambda: h.run(x))\n":           "acts on hosts (h.run)",
		"load(\"@op//h\", k = \"h\")\ndef f(x):\n    k.run(x)\n": "acts on hosts (h.run)",
		// the namespace gets away
		h + "ops = h\n": allH,
		h + "def f(x, n):\n    getattr(h, n)(x)\n":            allH,
		h + "def g(o):\n    pass\ndef f():\n    g(o = h)\n":   allH,
		h + "def f(x):\n    return [o.run(x) for o in [h]]\n": allH,
		h + "def f(x, o = h):\n    o.run(x)\n":                allH,
		// a plugin that is not there
		"load(\"@op//z\", \"z\")\ndef f():\n    z.go()\n": "unknown (z.go)",
		"load(\"@op//z\", \"z\")\ny = z\n":                "unknown (z.*)",
		h + "def f(x):\n    h.none(x)\n":                  "unknown (h.none)",
	} {
		uses, err := Uses("m.star", []byte(src), reg)
		if err != nil {
			t.Errorf("%s: %v", src, err)
			continue
		}
		if got := Summary(uses, true); got != want {
			t.Errorf("%s:\ngot  %s\nwant %s", src, got, want)
		}
	}
	for _, src := range []string{"x = \n", "x = y\n"} {
		if _, err := Uses("m.star", []byte(src), reg); err == nil {
			t.Errorf("%q: no error", src)
		}
	}
	uses, err := Uses("m.star", []byte(h+"def f(x):\n    h.query(x)\n"), reg)
	if err != nil {
		t.Fatal(err)
	}
	if got, want := Summary(append(uses, uses...), false), "only reads on hosts; as its author says of the scripts of h.query"; got != want {
		t.Errorf("without names: got %q, want %q", got, want)
	}
}

// What a course may do is what its entry function reaches, through names and
// through values.
func TestReach(t *testing.T) {
	reg := usesRegistry(t)
	const lib = `load("@op//h", "h")
def look(x):
    return h.look(x)
def keep(x):
    return _deep(x)
def _deep(x):
    return h.keep(x)
def run(x):
    h.run(x)
TABLE = {"run": run}
KINDS = struct(run = run)
`
	const load = "load(\"//lib.star\", \"KINDS\", \"TABLE\", \"keep\", \"look\", \"run\")\n"
	for name, c := range map[string]struct{ main, lib, want string }{
		"one function":           {load + "def main(ctx):\n    look(1)\n", "", "lib: only reads on hosts (h.look)"},
		"through another":        {load + "def main(ctx):\n    keep(1)\n", "", "lib: ensures on hosts (h.keep)"},
		"another entry function": {load + "def main(ctx):\n    look(1)\ndef other(ctx):\n    run(1)\n", "", "lib: only reads on hosts (h.look)"},
		"as a value":             {load + "def main(ctx):\n    parallel([1], run)\n", "", "lib: acts on hosts (h.run)"},
		"in a table":             {load + "def main(ctx):\n    TABLE[\"run\"](1)\n", "", "lib: acts on hosts (h.run)"},
		"in a struct":            {load + "def main(ctx):\n    KINDS.run(1)\n", "", "lib: acts on hosts (h.run)"},
		"in a default":           {load + "def g(f = run):\n    f(1)\ndef main(ctx):\n    g()\n", "", "lib: acts on hosts (h.run)"},
		"in a nested function":   {load + "def main(ctx):\n    def g():\n        keep(1)\n    g()\n", "", "lib: ensures on hosts (h.keep)"},
		"a namespace as a value": {"load(\"//lib.star\", \"n\")\ndef main(ctx):\n    n.look(1)\n", "load(\"@op//l\", \"l\")\nn = l\n", "lib: only reads on controller (l.get)"},
		"nothing":                {load + "def main(ctx):\n    return 1\n", "", ""},
		// what loading a module puts where no name shows it
		"a list grown":     {"load(\"//lib.star\", \"OPS\")\ndef main(ctx):\n    OPS[0](1)\n", lib + "OPS = []\nOPS.append(run)\n", "lib: acts on hosts (h.run)"},
		"an item set":      {"load(\"//lib.star\", \"OPS\")\ndef main(ctx):\n    OPS[0](1)\n", lib + "OPS = {}\nOPS[0] = run\n", "lib: acts on hosts (h.run)"},
		"grown by a value": {"load(\"//lib.star\", \"OPS\")\ndef main(ctx):\n    OPS[0](1)\n", lib + "OPS = []\nx = OPS.append(run)\n", "lib: acts on hosts (h.run)"},
		"by a default":     {"load(\"//lib.star\", \"OPS\")\ndef main(ctx):\n    OPS[0](1)\n", lib + "OPS = []\ndef g(x = OPS.append(run)):\n    pass\n", "lib: acts on hosts (h.run)"},
		"by a key":         {"load(\"//lib.star\", \"OPS\")\ndef main(ctx):\n    OPS[0](1)\n", lib + "OPS = []\ndef g(x):\n    OPS.append(run)\n    return 1\nx = sorted([1], key = g)\n", "lib: acts on hosts (h.run)"},
		"two names":        {"load(\"//lib.star\", \"a\")\ndef main(ctx):\n    a(1)\n", lib + "a, b = run, look\n", "lib: acts on hosts (h.run); reads on hosts (h.look)"},
	} {
		files := map[string]string{"main.star": c.main, "lib.star": cmp.Or(c.lib, lib)}
		l, err := NewLoader(LoaderOptions{Root: project(t, files), Ops: reg.Ops})
		if err != nil {
			t.Fatal(err)
		}
		p, err := Lint(l, filepath.Join(l.Dir(), "main.star"), "", reg)
		_ = l.Close()
		if p == nil {
			t.Errorf("%s: %v", name, err)
			continue
		}
		var got []string
		for label, uses := range p.Uses {
			got = append(got, strings.TrimSuffix(strings.TrimPrefix(label, "//"), ".star")+": "+Summary(uses, true))
		}
		if s := strings.Join(got, "\n"); s != c.want {
			t.Errorf("%s:\ngot  %s\nwant %s (%v)", name, s, c.want, err)
		}
	}
}

// The report leaves the @std modules out, as they load no operation.
func TestStdLoadsNoOperation(t *testing.T) {
	err := fs.WalkDir(StdFS(), ".", func(name string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		b, err := fs.ReadFile(StdFS(), name)
		if strings.Contains(string(b), "@op//") {
			t.Errorf("%s loads operations: Lint must list them", name)
		}
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
}

// A released plugin sends idempotent = true, a bool, in the field of effect.
func TestEffectOfOldPlugins(t *testing.T) {
	for wire, want := range map[string]pluginv1.Effect{
		"\x30\x01": pluginv1.Effect_EFFECT_ENSURES, // field 6, varint, true
		"":         pluginv1.Effect_EFFECT_ACTS,
	} {
		var o pluginv1.Operation
		if err := proto.Unmarshal([]byte(wire), &o); err != nil || o.GetEffect() != want {
			t.Errorf("%q: %v %v", wire, o.GetEffect(), err)
		}
	}
}
