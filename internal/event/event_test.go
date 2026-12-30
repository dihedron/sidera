package event

import (
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	_ "embed"

	"github.com/dihedron/sidera/internal/redact"
)

// memory is a sink that keeps what it gets.
type memory struct {
	mu     sync.Mutex
	events []Event
	fail   error
	closed bool
}

func (m *memory) Write(e Event) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.fail != nil {
		return m.fail
	}
	m.events = append(m.events, e)
	return nil
}

func (m *memory) Close() error { m.closed = true; return nil }

func clock() func() time.Time {
	t := time.Date(2026, 12, 19, 8, 0, 0, 0, time.UTC)
	var mu sync.Mutex
	return func() time.Time {
		mu.Lock()
		defer mu.Unlock()
		t = t.Add(time.Millisecond)
		return t
	}
}

func TestEmit(t *testing.T) {
	m := &memory{}
	b := NewBus("20261219T080000Z-abcdef", redact.New(), clock(), m)
	if err := b.Emit("main", RunStart, map[string]any{"course": "main.star", "mode": "apply"}); err != nil {
		t.Fatal(err)
	}
	if err := b.Close(); err != nil {
		t.Fatal(err)
	}
	if len(m.events) != 1 || !m.closed {
		t.Fatalf("%d events, closed=%v", len(m.events), m.closed)
	}
	e := m.events[0]
	if e.Schema != SchemaVersion || e.Seq != 1 || e.RunID != "20261219T080000Z-abcdef" || e.TaskID != "main" || e.Type != RunStart || e.TS.IsZero() {
		t.Errorf("%+v", e)
	}
}

// many producers: every event is delivered once, in seq order, to every sink
func TestOrderUnderConcurrency(t *testing.T) {
	a, c := &memory{}, &memory{}
	b := NewBus("r", redact.New(), clock(), a, c)
	var wg sync.WaitGroup
	for p := range 16 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for i := range 200 {
				_ = b.Emit(fmt.Sprintf("t%d", p), Log, map[string]any{"i": i})
			}
		}()
	}
	wg.Wait()
	if err := b.Close(); err != nil {
		t.Fatal(err)
	}
	for _, m := range []*memory{a, c} {
		if len(m.events) != 16*200 {
			t.Fatalf("%d events", len(m.events))
		}
		for i, e := range m.events {
			if e.Seq != uint64(i+1) {
				t.Fatalf("event %d has seq %d", i, e.Seq)
			}
			if i > 0 && e.TS.Before(m.events[i-1].TS) {
				t.Fatalf("event %d goes back in time", i)
			}
		}
	}
	if !slices.EqualFunc(a.events, c.events, func(x, y Event) bool { return x.Seq == y.Seq && x.TaskID == y.TaskID }) {
		t.Error("the sinks saw different sequences")
	}
}

// sinks only ever see redacted data, at any depth
func TestRedaction(t *testing.T) {
	r := redact.New()
	r.Add("s3cr3t-pass")
	m := &memory{}
	b := NewBus("r", r, clock(), m)
	_ = b.Emit("main", OpEnd, map[string]any{
		"host":        "web-01",
		"stderr":      "auth failed for s3cr3t-pass",
		"db_password": "short",
		"out":         map[string]any{"nested": []any{"x s3cr3t-pass", 3, true}, "api_token": "abc"},
		"lines":       []string{"s3cr3t-pass"},
		"other":       fmt.Errorf("wrapped s3cr3t-pass"),
	})
	_ = b.Close()
	raw, err := json.Marshal(m.events[0])
	if err != nil {
		t.Fatal(err)
	}
	for _, leak := range []string{"s3cr3t-pass", "short", `"abc"`} {
		if regexp.MustCompile(regexp.QuoteMeta(leak)).Match(raw) {
			t.Errorf("%s leaks: %s", leak, raw)
		}
	}
	if m.events[0].Attrs["host"] != "web-01" {
		t.Errorf("an ordinary value changed: %v", m.events[0].Attrs["host"])
	}
}

// a producer changing its map after Emit does not change the event
func TestAttrsCopied(t *testing.T) {
	m := &memory{}
	b := NewBus("r", redact.New(), clock(), m)
	attrs := map[string]any{"host": "web-01", "out": map[string]any{"k": "v"}}
	_ = b.Emit("main", OpEnd, attrs)
	attrs["host"] = "changed"
	attrs["out"].(map[string]any)["k"] = "changed"
	_ = b.Close()
	got := m.events[0].Attrs
	if got["host"] != "web-01" || got["out"].(map[string]any)["k"] != "v" {
		t.Errorf("%v", got)
	}
}

// a failing sink is dropped and reported at Close; the others go on
func TestFailingSink(t *testing.T) {
	bad := &memory{fail: errors.New("disk full")}
	good := &memory{}
	b := NewBus("r", redact.New(), clock(), bad, good)
	for range 3 {
		if err := b.Emit("main", Log, nil); err != nil {
			t.Fatalf("Emit: %v", err)
		}
	}
	err := b.Close()
	if err == nil || !errors.Is(err, bad.fail) {
		t.Errorf("Close: %v", err)
	}
	if len(good.events) != 3 {
		t.Errorf("the good sink got %d events", len(good.events))
	}
}

func TestEmitAfterClose(t *testing.T) {
	b := NewBus("r", redact.New(), clock())
	if err := b.Close(); err != nil {
		t.Fatal(err)
	}
	if err := b.Emit("main", Log, nil); !errors.Is(err, ErrClosed) {
		t.Errorf("got %v", err)
	}
	if err := b.Close(); err != nil {
		t.Errorf("second Close: %v", err)
	}
}

// The text of a script is worth more room than the output of a command.
func TestClipScript(t *testing.T) {
	m := &memory{}
	b := NewBus("r", nil, nil, m)
	for _, typ := range []Type{Exec, Script} {
		_ = b.Emit("", typ, map[string]any{"text": strings.Repeat("x", MaxScript+1)})
	}
	for i, most := range []int{MaxText, MaxScript} {
		if got, want := m.events[i].Attrs["text"], strings.Repeat("x", most)+fmt.Sprintf("... (%d bytes)", MaxScript+1); got != want {
			t.Errorf("%s: %d bytes, want %d", m.events[i].Type, len(got.(string)), len(want))
		}
	}
}

func TestUnknownType(t *testing.T) {
	b := NewBus("r", redact.New(), clock())
	if err := b.Emit("main", Type("nope"), nil); err == nil {
		t.Error("an unknown type was accepted")
	}
}

// NewBus with a nil clock uses the wall clock
func TestDefaults(t *testing.T) {
	m := &memory{}
	b := NewBus("r", nil, nil, m)
	_ = b.Emit("", Log, map[string]any{"message": "hi"})
	_ = b.Close()
	if m.events[0].TS.IsZero() || m.events[0].TS.Location() != time.UTC {
		t.Errorf("%v", m.events[0].TS)
	}
}

func TestRunID(t *testing.T) {
	at := time.Date(2026, 12, 19, 8, 1, 2, 0, time.FixedZone("CET", 3600))
	seen := map[string]bool{}
	for range 100 {
		id, err := NewRunID(at)
		if err != nil {
			t.Fatal(err)
		}
		if !ValidRunID(id) || id[:16] != "20261219T070102Z" {
			t.Fatalf("%q", id)
		}
		seen[id] = true
	}
	if len(seen) < 99 {
		t.Errorf("only %d distinct run IDs", len(seen))
	}
	for _, bad := range []string{"", "../etc", "20261219T070102Z-ABCDEF", "20261219T070102Z-abcde", "20261219T070102Z-abcdef/..", "x20261219T070102Z-abcdef"} {
		if ValidRunID(bad) {
			t.Errorf("%q is valid", bad)
		}
	}
}

//go:embed events.schema.json
var schemaFile []byte

// the published schema lists exactly the event types and the envelope fields
func TestSchema(t *testing.T) {
	var s struct {
		Required   []string `json:"required"`
		Properties struct {
			Type struct {
				Enum []string `json:"enum"`
			} `json:"type"`
			Schema struct {
				Const int `json:"const"`
			} `json:"event_schema"`
		} `json:"properties"`
	}
	if err := json.Unmarshal(schemaFile, &s); err != nil {
		t.Fatal(err)
	}
	var types []string
	for _, ty := range Types {
		types = append(types, string(ty))
	}
	if !slices.Equal(s.Properties.Type.Enum, types) {
		t.Errorf("schema types %v, code %v", s.Properties.Type.Enum, types)
	}
	if s.Properties.Schema.Const != SchemaVersion {
		t.Errorf("schema version %d", s.Properties.Schema.Const)
	}
	for _, f := range []string{"event_schema", "seq", "ts", "run_id", "type"} {
		if !slices.Contains(s.Required, f) {
			t.Errorf("%s is not required", f)
		}
	}
	if string(Schema()) != string(schemaFile) {
		t.Error("Schema() is not the published file")
	}
}

// an event survives JSON: what a run record stores is what the sinks saw
func TestJSONRoundTrip(t *testing.T) {
	m := &memory{}
	b := NewBus("r", redact.New(), clock(), m)
	_ = b.Emit("main/parallel@main.star:3/web-01", OpEnd, map[string]any{"host": "web-01", "changed": true, "duration_ms": int64(12)})
	_ = b.Close()
	raw, err := json.Marshal(m.events[0])
	if err != nil {
		t.Fatal(err)
	}
	var back Event
	if err := json.Unmarshal(raw, &back); err != nil {
		t.Fatal(err)
	}
	if back.Seq != 1 || back.TaskID != m.events[0].TaskID || !back.TS.Equal(m.events[0].TS) || back.Attrs["changed"] != true || back.Attrs["duration_ms"] != float64(12) {
		t.Errorf("%+v", back)
	}
}

// Long text is cut in the events of operations, after redaction: the piece
// of a secret that a cut leaves would not be recognised.
func TestClip(t *testing.T) {
	red := redact.New()
	red.Add("0123456789")
	s := &memory{}
	b := NewBus("r", red, nil, s)
	long := strings.Repeat("a", MaxText-5) + "0123456789" + strings.Repeat("b", 100)
	for _, typ := range []Type{OpEnd, RunEnd} {
		if err := b.Emit("", typ, map[string]any{"x": map[string]any{"y": []any{long, "short", 3}}}); err != nil {
			t.Fatal(err)
		}
	}
	get := func(i int) []any { return s.events[i].Attrs["x"].(map[string]any)["y"].([]any) }
	if got := get(0)[0].(string); len(got) > MaxText+30 || strings.Contains(got, "012") || !strings.HasSuffix(got, " bytes)") {
		t.Errorf("clipped to %d bytes ending in %q", len(got), got[len(got)-40:])
	}
	if get(0)[1] != "short" || get(0)[2] != 3 {
		t.Errorf("changed %v", get(0)[1:])
	}
	if got := get(1)[0].(string); len(got) < len(long)-10 {
		t.Error("what main returned was cut")
	}
}
