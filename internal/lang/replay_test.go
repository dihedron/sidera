package lang

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/dihedron/sidera/internal/durability"
	"github.com/dihedron/sidera/internal/durability/durabilitytest"
	"github.com/dihedron/sidera/internal/event"
	"github.com/dihedron/sidera/internal/fleet"
	"github.com/dihedron/sidera/internal/sched"
	pluginv1 "github.com/dihedron/sidera/pkg/plugin/v1"
)

// world is a plugin that counts what it is asked to do.
type world struct {
	mu    sync.Mutex
	calls map[string]int
	keys  map[string]string // of calls that were made: key -> task and operation
}

func (*world) Manifest() *pluginv1.Manifest {
	text := typ(pluginv1.Kind_KIND_STRING)
	field := func(name string, t *pluginv1.Type) *pluginv1.Field { return &pluginv1.Field{Name: name, Type: t} }
	op := func(name string, in, out []*pluginv1.Field) *pluginv1.Operation {
		return &pluginv1.Operation{
			Namespace: "t", Name: name, Kind: pluginv1.OperationKind_OPERATION_KIND_LOCAL,
			Input: &pluginv1.Schema{Fields: in}, Output: &pluginv1.Schema{Fields: out},
		}
	}
	name, said := []*pluginv1.Field{field("name", text)}, []*pluginv1.Field{field("text", text)}
	on := op("on", name, said)
	on.Kind = pluginv1.OperationKind_OPERATION_KIND_TARGET
	return &pluginv1.Manifest{Name: "p", Operations: []*pluginv1.Operation{
		op("all", name, []*pluginv1.Field{
			field("n", typ(pluginv1.Kind_KIND_INT)), field("f", typ(pluginv1.Kind_KIND_FLOAT)), field("b", typ(pluginv1.Kind_KIND_BOOL)),
			field("raw", typ(pluginv1.Kind_KIND_BYTES)), field("key", typ(pluginv1.Kind_KIND_SECRET)),
			field("list", &pluginv1.Type{Kind: pluginv1.Kind_KIND_LIST, Elem: text}),
			field("map", &pluginv1.Type{Kind: pluginv1.Kind_KIND_MAP, Elem: text}),
			field("none", &pluginv1.Type{Kind: pluginv1.Kind_KIND_OPTIONAL, Elem: text}),
		}),
		op("use", []*pluginv1.Field{field("key", typ(pluginv1.Kind_KIND_SECRET))}, said),
		op("fail", name, said), op("flaky", name, said), on,
	}}
}

func (w *world) Call(_ context.Context, sc Scope, _ bool, req *pluginv1.CallRequest) (*pluginv1.CallResponse, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.calls[sc.TaskID+" "+sc.Op]++
	if w.keys != nil {
		w.keys[req.GetKey()] = fmt.Sprintf("%s %s %d", sc.TaskID, sc.Op, w.calls[sc.TaskID+" "+sc.Op])
	}
	said := func(s string) *pluginv1.CallResponse {
		return &pluginv1.CallResponse{Changed: true, Output: &pluginv1.Map{Fields: map[string]*pluginv1.Value{"text": str(s)}}}
	}
	switch sc.Op {
	case "t.all":
		return &pluginv1.CallResponse{Changed: true, Diff: "+x", Secrets: map[string][]byte{"key": []byte("s3same")}, Output: &pluginv1.Map{Fields: map[string]*pluginv1.Value{
			"n": {Kind: &pluginv1.Value_Int{Int: -7}}, "f": {Kind: &pluginv1.Value_Float{Float: 0.5}}, "b": {Kind: &pluginv1.Value_Bool{Bool: true}},
			"raw": {Kind: &pluginv1.Value_Bytes{Bytes: []byte{0, 255}}}, "key": {}, "none": {},
			"list": {Kind: &pluginv1.Value_List{List: &pluginv1.List{Items: []*pluginv1.Value{str("a"), str("b")}}}},
			"map":  {Kind: &pluginv1.Value_Map{Map: &pluginv1.Map{Fields: map[string]*pluginv1.Value{"k": str("v")}}}},
		}}}, nil
	case "t.use":
		return said(fmt.Sprintf("%d bytes, %v", len(req.GetSecrets()["key"]), string(req.GetSecrets()["key"]) == "s3same")), nil
	case "t.fail":
		return &pluginv1.CallResponse{Error: &pluginv1.Error{Kind: "conflict", Message: "it is there"}}, nil
	case "t.flaky":
		if w.calls[sc.TaskID+" t.flaky"] < 3 {
			return &pluginv1.CallResponse{Error: &pluginv1.Error{Kind: "busy", Message: "not yet"}}, nil
		}
	}
	return said(sc.Op + " done"), nil
}
func (*world) Connect(context.Context, *pluginv1.ConnectRequest) error { return nil }
func (*world) Disconnect(context.Context, string) error                { return nil }

// TestReplayedCourse stops a course after each of its steps in turn, resumes
// it, and finds the result of a course that was not stopped, with every
// operation done once and its secrets hidden again.
func TestReplayedCourse(t *testing.T) {
	b := fleet.NewBuilder()
	for _, h := range []string{"h1", "h2"} {
		if err := b.AddHost(fleet.Spec{Name: h}); err != nil {
			t.Fatal(err)
		}
	}
	inv, err := b.Build()
	if err != nil {
		t.Fatal(err)
	}
	var told atomic.Int32 // hosts named to Replayed
	play := func(w *world, tape *durabilitytest.Tape) (string, *recEvents, []string, error) {
		reg, err := NewRegistry(w)
		if err != nil {
			t.Fatal(err)
		}
		var hidden []string
		o := RunOptions{
			Fleet: inv, Sched: sched.Options{}, Secret: []byte("of the run"),
			Sleep: func(context.Context, time.Duration) error { w.mu.Lock(); w.calls["sleep"]++; w.mu.Unlock(); return nil },
			Reach: func(_ context.Context, h *fleet.Host, _ Condition) error {
				w.mu.Lock()
				defer w.mu.Unlock()
				w.calls["wait "+h.Name]++
				if h.Name == "h2" {
					return errors.New("no route")
				}
				return nil
			},
			Replayed: func(*fleet.Host) { told.Add(1) },
			Protect:  func(v string) { hidden = append(hidden, v) },
		}
		if tape != nil {
			o.Sched.Durability = tape
		}
		v, ev, err := course(t, runCase{files: courseFiles(testFile("replay.star")), loader: LoaderOptions{Ops: reg.Ops}, opts: o})
		if err != nil {
			return "", ev, hidden, err
		}
		return v.String(), ev, hidden, nil
	}
	whole := &world{calls: map[string]int{}}
	want, _, _, err := play(whole, nil)
	if err != nil {
		t.Fatal(err)
	}
	normal := func(s string) string { // the one thing that differs: how long t.all took
		_, rest, _ := strings.Cut(s, `s", -7`)
		return rest
	}
	for cut := 1; ; cut++ {
		w, tape := &world{calls: map[string]int{}}, durabilitytest.New(cut)
		_, _, _, err := play(w, tape)
		if err == nil {
			if cut < 12 {
				t.Fatalf("the course has %d steps only", cut)
			}
			break
		}
		if !errors.Is(err, durabilitytest.ErrCut) {
			t.Fatalf("cut %d: %v", cut, err)
		}
		tape.Cut = 0
		told.Store(0)
		got, ev, hidden, err := play(w, tape)
		if err != nil || normal(got) != normal(want) || normal(got) == "" {
			t.Fatalf("cut %d: %v\n got %s\nwant %s", cut, err, got, want)
		}
		// two bodies at once: the one beside the last record is cut short
		for what, n := range w.calls {
			if most := whole.calls[what]; n > most && !strings.Contains(what, "/parallel@") {
				t.Errorf("cut %d: %s was done %d times, not %d", cut, what, n, most)
			}
		}
		if !strings.Contains(strings.Join(hidden, " "), "s3same") {
			t.Errorf("cut %d: the secret is not hidden again", cut)
		}
		replayed, onHosts := 0, int32(0)
		for _, e := range ev.of(event.OpEnd) {
			if e.Attrs["replayed"] == true {
				replayed++
				if h := e.Attrs["host"]; h == "h1" || h == "h2" {
					onHosts++
				}
			}
		}
		if told.Load() != onHosts {
			t.Errorf("cut %d: told of %d results on hosts, not %d", cut, told.Load(), onHosts)
		}
		if replayed == 0 {
			t.Errorf("cut %d: no op.end says that it was replayed", cut)
		}
	}
	if len(whole.calls) == 0 || !maps.Equal(map[string]int{"sleep": 2}, map[string]int{"sleep": whole.calls["sleep"]}) {
		t.Fatalf("calls %v", whole.calls)
	}
}

// begun is a store in which the next step was cut short.
type begun struct {
	durability.Direct
	found bool // of the last step that began
}

func (*begun) State(durability.StepKey) durability.StepState { return durability.StepStarted }
func (b *begun) Begin(s durability.StepSpec) error           { b.found = s.Found; return nil }

// seeker is a plugin whose operation finds nothing again.
type seeker struct{ world }

func (*seeker) Manifest() *pluginv1.Manifest {
	return &pluginv1.Manifest{Name: "p", Operations: []*pluginv1.Operation{{
		Namespace: "t", Name: "seek", Kind: pluginv1.OperationKind_OPERATION_KIND_LOCAL, FoundAgain: "detach",
		Input: &pluginv1.Schema{Fields: []*pluginv1.Field{{Name: "detach", Type: typ(pluginv1.Kind_KIND_BOOL)}}}, Output: &pluginv1.Schema{},
	}}}
}

func (*seeker) Call(_ context.Context, _ Scope, _ bool, req *pluginv1.CallRequest) (*pluginv1.CallResponse, error) {
	if req.GetAgain() {
		return &pluginv1.CallResponse{Error: &pluginv1.Error{Kind: "lost", Message: "nowhere"}}, nil
	}
	return &pluginv1.CallResponse{}, nil
}

// TestAgain: a call is told that it may have been made before only if it asked
// for it, and the store learns when it is then not found.
func TestAgain(t *testing.T) {
	reg, err := NewRegistry(&seeker{})
	if err != nil {
		t.Fatal(err)
	}
	for args, doubt := range map[string]bool{"detach = True": true, "detach = False": false, "": false} {
		store := &begun{}
		_, _, err := course(t, runCase{
			files:  courseFiles("load(\"@op//t\", \"t\")\ndef main(ctx):\n    t.seek(" + args + ")\n"),
			loader: LoaderOptions{Ops: reg.Ops}, opts: RunOptions{Sched: sched.Options{Durability: store}},
		})
		if errors.Is(err, durability.ErrInDoubt) != doubt || (err != nil) != doubt || store.found != doubt {
			t.Errorf("%q: found %v, %v", args, store.found, err)
		}
	}
}

// FuzzAnswer: what a database holds is refused or read, never worse.
func FuzzAnswer(f *testing.F) {
	reg, err := NewRegistry(&world{})
	if err != nil {
		f.Fatal(err)
	}
	c := answerCodec{reg.Operation("t.all"), newRuntime(nil, nil, 0, nil)}
	f.Add([]byte("{}"))
	f.Add([]byte(`{"changed":true,"out":"CgA=","secrets":{"key":"eA=="}}`))
	b, _ := json.Marshal(answerRecord{Diff: "d", Out: []byte{10, 5, 10, 1, 110, 18, 0}})
	f.Add(b)
	f.Fuzz(func(t *testing.T, b []byte) {
		v, err := c.Decode(b)
		if err != nil {
			return
		}
		again, err := c.Encode(v)
		if err != nil {
			t.Fatalf("read, and not written: %v", err)
		}
		if _, err := c.Decode(again); err != nil {
			t.Fatalf("written, and not read: %v", err)
		}
	})
}

// The key of a call is its own, and depends on nothing but the call and the
// secret of the run.
func TestCallKey(t *testing.T) {
	play := func(secret string) map[string]string {
		w := &world{calls: map[string]int{}, keys: map[string]string{}}
		reg, err := NewRegistry(w)
		if err != nil {
			t.Fatal(err)
		}
		_, _, err = course(t, runCase{files: courseFiles(testFile("keys.star")), loader: LoaderOptions{Ops: reg.Ops}, opts: RunOptions{Secret: []byte(secret)}})
		if err != nil {
			t.Fatal(err)
		}
		return w.keys
	}
	one, again, drawn := play("one"), play("one"), play("")
	if len(one) != 4 || !maps.Equal(one, again) {
		t.Errorf("the keys of the calls: %q, then %q", one, again)
	}
	for _, other := range []map[string]string{play("two"), drawn, play("")} {
		for k := range other {
			if len(k) != 32 || one[k] != "" || (drawn[k] != "" && !maps.Equal(other, drawn)) {
				t.Errorf("the key %q is not of this run", k)
			}
		}
	}
}
