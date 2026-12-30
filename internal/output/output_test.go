package output

import (
	"bytes"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/dihedron/sidera/internal/event"
)

var at = time.Date(2026, 12, 19, 8, 0, 0, 123456789, time.UTC)

func sample() []event.Event {
	return []event.Event{
		{Schema: 1, Seq: 1, TS: at, RunID: "20261219T080000Z-abcdef", Type: event.RunStart, Attrs: map[string]any{"course": "main.star", "mode": "apply"}},
		{Schema: 1, Seq: 2, TS: at, RunID: "20261219T080000Z-abcdef", TaskID: "main/parallel@main.star:4/web-01", Type: event.OpEnd,
			Attrs: map[string]any{"host": "web-01", "op": "pkg.package", "changed": true, "duration_ms": int64(1200), "out": map[string]any{"installed_version": "1.26.2"}}},
		{Schema: 1, Seq: 3, TS: at, RunID: "20261219T080000Z-abcdef", Type: event.Log, Attrs: map[string]any{"message": "line one\nline two \"quoted\""}},
		{Schema: 1, Seq: 4, TS: at, RunID: "20261219T080000Z-abcdef", Type: event.RunEnd},
	}
}

func TestPlain(t *testing.T) {
	var out bytes.Buffer
	s, err := New("plain", &out)
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range append(sample(), event.Event{TS: at, Type: event.Script, Attrs: map[string]any{"text": "rm"}}) {
		if err := s.Write(e); err != nil {
			t.Fatal(err)
		}
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	want := `2026-12-19T08:00:00.123Z run.start       course=main.star mode=apply
2026-12-19T08:00:00.123Z op.end          task=main/parallel@main.star:4/web-01 changed=true duration_ms=1200 host=web-01 op=pkg.package out={"installed_version":"1.26.2"}
2026-12-19T08:00:00.123Z log             message="line one\nline two \"quoted\""
2026-12-19T08:00:00.123Z run.end
`
	if out.String() != want {
		t.Errorf("got\n%s\nwant\n%s", out.String(), want)
	}
}

// every line is one event: text can neither break lines nor fake fields
func TestPlainInjection(t *testing.T) {
	line := Plain(event.Event{TS: at, Type: event.Log, Attrs: map[string]any{
		"message": "ok\n2026-12-19T08:00:00.000Z run.end       ",
		"a b":     "x=y",
		"empty":   "",
		"ctrl":    "\x1b[31mred",
	}})
	if strings.Count(line, "\n") != 1 || !strings.HasSuffix(line, "\n") {
		t.Errorf("%q", line)
	}
	for _, want := range []string{`"a b"="x=y"`, `empty=""`, `ctrl="\x1b[31mred"`} {
		if !strings.Contains(line, want) {
			t.Errorf("no %s in %q", want, line)
		}
	}
}

// in-process values and the same values read back from JSON print alike
func TestPlainAfterJSON(t *testing.T) {
	for _, e := range sample() {
		raw, err := json.Marshal(e)
		if err != nil {
			t.Fatal(err)
		}
		var back event.Event
		if err := json.Unmarshal(raw, &back); err != nil {
			t.Fatal(err)
		}
		if Plain(back) != Plain(e) {
			t.Errorf("before %q\nafter  %q", Plain(e), Plain(back))
		}
	}
}

func TestJSON(t *testing.T) {
	var out bytes.Buffer
	s, err := New("json", &out)
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range sample() {
		if err := s.Write(e); err != nil {
			t.Fatal(err)
		}
	}
	_ = s.Close()
	lines := strings.Split(strings.TrimSuffix(out.String(), "\n"), "\n")
	if len(lines) != 4 {
		t.Fatalf("%d lines", len(lines))
	}
	var e event.Event
	if err := json.Unmarshal([]byte(lines[1]), &e); err != nil || e.Seq != 2 || e.Attrs["op"] != "pkg.package" {
		t.Errorf("%v %+v", err, e)
	}
	if strings.Contains(out.String(), `\u003c`) {
		t.Error("HTML escaping is on")
	}
}

func TestUnknownKind(t *testing.T) {
	_, err := New("xml", &bytes.Buffer{})
	if err == nil || !strings.Contains(err.Error(), "json, plain") {
		t.Errorf("%v", err)
	}
}

func TestFile(t *testing.T) {
	path := filepath.Join(t.TempDir(), "events.jsonl")
	s, err := File(path)
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range sample() {
		if err := s.Write(e); err != nil {
			t.Fatal(err)
		}
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	st, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if runtime.GOOS != "windows" && st.Mode().Perm() != 0o600 {
		t.Errorf("mode %v", st.Mode().Perm())
	}
	raw, _ := os.ReadFile(path)
	if strings.Count(string(raw), "\n") != 4 {
		t.Errorf("%s", raw)
	}
	if _, err := File(filepath.Join(t.TempDir(), "no", "such", "dir", "f")); err == nil {
		t.Error("a file in a missing directory was created")
	}
}

type broken struct{}

func (broken) Write([]byte) (int, error) { return 0, errors.New("broken pipe") }

func TestWriteError(t *testing.T) {
	for _, kind := range []string{"plain", "json"} {
		s, _ := New(kind, broken{})
		if err := s.Write(sample()[0]); err == nil {
			t.Errorf("%s: no error", kind)
		}
	}
}
