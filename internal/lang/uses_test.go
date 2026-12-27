package lang

import (
	"io/fs"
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
