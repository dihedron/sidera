package lang

import (
	"context"
	"strings"
	"testing"

	"github.com/dihedron/sidera/internal/event"
	pluginv1 "github.com/dihedron/sidera/pkg/plugin/v1"
)

// scripted answers Check from a table and fails the test on any Apply.
type scripted struct {
	t     *testing.T
	m     *pluginv1.Manifest
	check map[string]*pluginv1.CallResponse
}

func (s scripted) Manifest() *pluginv1.Manifest { return s.m }
func (s scripted) Call(_ context.Context, sc Scope, apply bool, _ *pluginv1.CallRequest) (*pluginv1.CallResponse, error) {
	if apply {
		s.t.Errorf("%s: Apply in check mode", sc.Op)
		return &pluginv1.CallResponse{Changed: true}, nil
	}
	return s.check[sc.Op], nil
}
func (s scripted) Connect(context.Context, *pluginv1.ConnectRequest) error { return nil }
func (s scripted) Disconnect(context.Context, string) error                { return nil }

func checkRegistry(t *testing.T) *Registry {
	local := pluginv1.OperationKind_OPERATION_KIND_LOCAL
	text := typ(pluginv1.Kind_KIND_STRING)
	op := func(name string, idem, fused bool) *pluginv1.Operation {
		effect := pluginv1.Effect_EFFECT_ACTS
		if idem {
			effect = pluginv1.Effect_EFFECT_ENSURES
		}
		return &pluginv1.Operation{
			Namespace: "t", Name: name, Kind: local, Effect: effect, FusedCheck: fused,
			Input: &pluginv1.Schema{Fields: []*pluginv1.Field{{Name: "name", Type: text}}},
			Output: &pluginv1.Schema{Fields: []*pluginv1.Field{
				{Name: "name", Type: text},
				{Name: "addr", Type: text, KnownAfterApply: true},
			}},
		}
	}
	out := func(changed bool, kv ...string) *pluginv1.CallResponse {
		m := &pluginv1.Map{Fields: map[string]*pluginv1.Value{}}
		for i := 0; i < len(kv); i += 2 {
			m.Fields[kv[i]] = str(kv[i+1])
		}
		return &pluginv1.CallResponse{Changed: changed, Output: m}
	}
	on := op("on", true, false)
	on.Kind = pluginv1.OperationKind_OPERATION_KIND_TARGET
	reg, err := NewRegistry(scripted{t: t,
		m: &pluginv1.Manifest{Name: "p", Operations: []*pluginv1.Operation{
			op("make", true, false), op("same", true, true), op("run", false, false), op("need", true, false), on,
		}},
		check: map[string]*pluginv1.CallResponse{
			"t.make": out(true, "name", "vm1"),
			"t.same": out(false, "name", "vm2", "addr", "10.0.0.2"),
			"t.on":   out(true, "name", "x"),
			"t.need": {Error: &pluginv1.Error{Kind: "precondition", Message: "no network yet"}},
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	return reg
}

var checkSrc = testFile("check.star")

func TestCheckNeverApplies(t *testing.T) {
	v, ev := mustRun(t, runCase{files: courseFiles(checkSrc), loader: LoaderOptions{Ops: checkRegistry(t).Ops}, opts: RunOptions{Mode: "check"}})
	if want := `[True, True, False, False, "10.0.0.2", True, True, False, True, True, True, "check"]`; v.String() != want {
		t.Fatalf("got %s, want %s", v, want)
	}
	ends := ev.of(event.OpEnd)
	if len(ends) != 5 {
		t.Fatalf("%d op.end", len(ends))
	}
	for i, want := range []string{"", "", "would_run", "inputs_unknown", "preflight"} {
		if got, _ := ends[i].Attrs["reason"].(string); got != want {
			t.Errorf("op.end %d: reason %q, want %q", i, got, want)
		}
	}
	d := ends[3].Attrs
	if u, _ := d["unknown"].([]string); len(u) != 1 || u[0] != "name" {
		t.Errorf("unknown inputs %v", d["unknown"])
	}
	if o, _ := d["origins"].([]string); len(o) != 1 || o[0] != "t.make().out.addr" {
		t.Errorf("origins %v", d["origins"])
	}
	starts := ev.of(event.OpStart)
	if args, _ := starts[3].Attrs["args"].(map[string]any); args == nil || args["name"] == nil || strings.Contains(stringOf(args["name"]), markerOpen) {
		t.Errorf("args carry a marker or nothing: %v", starts[3].Attrs["args"])
	}
	if w := ev.of(event.Warn); len(w) != 1 || w[0].Attrs["kind"] != "precondition" {
		t.Errorf("warn %v", w)
	}
}

func TestCheckTrapStopsTheRun(t *testing.T) {
	src := testFile("check-trap.star")
	_, _, err := course(t, runCase{files: courseFiles(src), loader: LoaderOptions{Ops: checkRegistry(t).Ops}, opts: RunOptions{Mode: "check"}})
	if err == nil || !strings.Contains(err.Error(), "cannot predict past") || !strings.Contains(err.Error(), "t.make().out.addr") {
		t.Fatalf("got %v", err)
	}
	// the trap at the end, with no operation after it
	src = "load(\"@op//t\", \"t\")\ndef main(ctx):\n    return len(t.make(name = \"a\").out.addr)\n"
	if _, _, err = course(t, runCase{files: courseFiles(src), loader: LoaderOptions{Ops: checkRegistry(t).Ops}, opts: RunOptions{Mode: "check"}}); err == nil || !strings.Contains(err.Error(), "the course's end") {
		t.Fatalf("got %v", err)
	}
	// a returned Unknown leaves as its origin, not its marker
	src = "load(\"@op//t\", \"t\")\ndef main(ctx):\n    return t.make(name = \"a\").out.addr\n"
	v, _, err := course(t, runCase{files: courseFiles(src), loader: LoaderOptions{Ops: checkRegistry(t).Ops}, opts: RunOptions{Mode: "check"}})
	if err != nil || strings.Contains(v.String(), markerOpen) || !strings.Contains(v.String(), "t.make().out.addr") {
		t.Fatalf("got %v, %v", v, err)
	}
}

// An operation that reads runs in both modes, by its Check only, and may not
// report a change.
func TestReads(t *testing.T) {
	op := func(name string) *pluginv1.Operation {
		return &pluginv1.Operation{Namespace: "t", Name: name, Kind: pluginv1.OperationKind_OPERATION_KIND_LOCAL, Effect: pluginv1.Effect_EFFECT_READS}
	}
	// scripted fails the test if anything is applied
	reg, err := NewRegistry(scripted{t: t,
		m:     &pluginv1.Manifest{Name: "p", Operations: []*pluginv1.Operation{op("look"), op("liar")}},
		check: map[string]*pluginv1.CallResponse{"t.look": {}, "t.liar": {Changed: true}},
	})
	if err != nil {
		t.Fatal(err)
	}
	for _, mode := range []string{"check", "apply"} {
		src := "load(\"@op//t\", \"t\")\ndef main(ctx):\n    r = t.look()\n    return [r.changed, r.skipped, attempt(t.liar).error.kind]\n"
		v, _, err := course(t, runCase{files: courseFiles(src), loader: LoaderOptions{Ops: reg.Ops}, opts: RunOptions{Mode: mode}})
		if err != nil || v.String() != `[False, False, "plugin_contract"]` {
			t.Errorf("%s: got %v, %v", mode, v, err)
		}
	}
}

func stringOf(v any) string {
	s, _ := v.(string)
	return s
}

func TestCheckUnknownHost(t *testing.T) {
	src := testFile("check-unknown-host.star")
	v, ev, err := course(t, runCase{files: courseFiles(src), loader: LoaderOptions{Ops: checkRegistry(t).Ops}, opts: RunOptions{Mode: "check", Fleet: testInv(t)}})
	if err != nil || v.String() != `["unknown-1", False, False, True, True, False]` {
		t.Fatalf("got %v, %v", v, err)
	}
	if ends := ev.of(event.OpEnd); ends[1].Attrs["reason"] != "host_unknown" || ends[1].Attrs["origins"].([]string)[0] != "t.make().out.addr" {
		t.Errorf("op.end %v", ends[1].Attrs)
	}
	src = "load(\"@op//t\", \"t\")\ndef main(ctx):\n    return parallel(t.make(name = \"a\").out.addr, lambda h: None)\n"
	if _, _, err = course(t, runCase{files: courseFiles(src), loader: LoaderOptions{Ops: checkRegistry(t).Ops}, opts: RunOptions{Mode: "check"}}); err == nil || !strings.Contains(err.Error(), "a fan-out cannot be predicted") {
		t.Fatalf("got %v", err)
	}
}

func TestCheckRefusesForcedApply(t *testing.T) {
	src := "load(\"@op//t\", \"t\")\ndef main(ctx):\n    t.make(name = \"a\", _check = False)\n"
	if _, _, err := course(t, runCase{files: courseFiles(src), loader: LoaderOptions{Ops: checkRegistry(t).Ops}, opts: RunOptions{Mode: "check"}}); err == nil || !strings.Contains(err.Error(), "never runs") {
		t.Fatalf("got %v", err)
	}
}
