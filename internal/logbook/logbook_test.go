package logbook

import (
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/dihedron/sidera/internal/event"
	"github.com/dihedron/sidera/internal/redact"
)

const id = "20261219T080000Z-abcdef"

func clock() func() time.Time {
	t := time.Date(2026, 12, 19, 8, 0, 0, 0, time.UTC)
	return func() time.Time { t = t.Add(time.Second); return t }
}

// a run as the engine will emit it: three hosts, one change, one failure,
// one unreachable host and a skipped operation
func emit(t *testing.T, b *event.Bus, end bool) {
	t.Helper()
	must := func(err error) {
		if err != nil {
			t.Fatal(err)
		}
	}
	must(b.Emit("", event.RunStart, map[string]any{"course": "main.star:main", "mode": "apply"}))
	must(b.Emit("main/parallel@main.star:4/web-01", event.OpEnd, map[string]any{"host": "web-01", "op": "pkg.package", "ok": true, "changed": true}))
	must(b.Emit("main/parallel@main.star:4/web-01", event.OpEnd, map[string]any{"host": "web-01", "op": "file.content", "ok": true, "changed": false}))
	must(b.Emit("main/parallel@main.star:4/web-02", event.OpEnd, map[string]any{"host": "web-02", "op": "pkg.package", "ok": false, "error_kind": "timeout"}))
	must(b.Emit("main/parallel@main.star:4/web-03", event.OpEnd, map[string]any{"host": "web-03", "op": "pkg.package", "ok": false, "error_kind": "unreachable"}))
	must(b.Emit("main/parallel@main.star:4/web-01", event.OpEnd, map[string]any{"host": "web-01", "op": "service.restart", "ok": true, "skipped": true}))
	if end {
		must(b.Emit("", event.RunEnd, map[string]any{"exit_code": 1}))
	}
}

func write(t *testing.T, root string, end bool) {
	t.Helper()
	w, err := Create(root, id)
	if err != nil {
		t.Fatal(err)
	}
	b := event.NewBus(id, redact.New(), clock(), w)
	emit(t, b, end)
	if err := b.Close(); err != nil {
		t.Fatal(err)
	}
}

func TestWriteAndLoad(t *testing.T) {
	root := t.TempDir()
	write(t, root, true)
	s, err := Load(root, id)
	if err != nil {
		t.Fatal(err)
	}
	if s.RunID != id || s.Course != "main.star:main" || s.Mode != "apply" || s.Status != StatusFailed || s.ExitCode != 1 || s.Events != 7 {
		t.Errorf("%+v", s)
	}
	if s.DurationMS != 6000 {
		t.Errorf("duration %d", s.DurationMS)
	}
	want := map[string]Totals{"web-01": {OK: 1, Changed: 1, Skipped: 1}, "web-02": {Failed: 1}, "web-03": {Unreachable: 1}}
	for h, tot := range want {
		if *s.Hosts[h] != tot {
			t.Errorf("%s: %+v, want %+v", h, *s.Hosts[h], tot)
		}
	}
	events, err := Events(root, id)
	if err != nil || len(events) != 7 || events[6].Type != event.RunEnd {
		t.Fatalf("%v, %d events", err, len(events))
	}
	if again := Summarize(events); again.Status != s.Status || *again.Hosts["web-01"] != *s.Hosts["web-01"] {
		t.Errorf("summary from events %+v differs from %+v", again, s)
	}
}

// files and directories are private: run records hold the run's details
func TestPermissions(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("no Unix permissions")
	}
	root := filepath.Join(t.TempDir(), "runs")
	write(t, root, true)
	for path, want := range map[string]os.FileMode{
		root:                                    0o700,
		filepath.Join(root, id):                 0o700,
		filepath.Join(root, id, "events.jsonl"): 0o600,
		filepath.Join(root, id, "summary.json"): 0o600,
	} {
		st, err := os.Stat(path)
		if err != nil {
			t.Fatal(err)
		}
		if st.Mode().Perm() != want {
			t.Errorf("%s: %v", path, st.Mode().Perm())
		}
	}
}

// a run that ends without run.end (a crash, a kill) is aborted
func TestAborted(t *testing.T) {
	root := t.TempDir()
	write(t, root, false)
	s, err := Load(root, id)
	if err != nil {
		t.Fatal(err)
	}
	if s.Status != StatusAborted || s.ExitCode != 4 {
		t.Errorf("%+v", s)
	}
	// a record whose summary was never written is summarized from its events
	if err := os.Remove(filepath.Join(root, id, "summary.json")); err != nil {
		t.Fatal(err)
	}
	s, err = Load(root, id)
	if err != nil || s.Status != StatusAborted || s.Events != 6 {
		t.Errorf("%v %+v", err, s)
	}
}

// the record of a resumed run is that of its last part; the earlier ones stay
func TestResume(t *testing.T) {
	root := t.TempDir()
	write(t, root, false)
	for n := 1; n < 3; n++ {
		w, err := Resume(root, id)
		if err != nil {
			t.Fatal(err)
		}
		b := event.NewBus(id, redact.New(), clock(), w)
		emit(t, b, n == 2)
		if err := b.Close(); err != nil {
			t.Fatal(err)
		}
		if _, err := os.Stat(filepath.Join(root, id, fmt.Sprintf("events.%d.jsonl", n))); err != nil {
			t.Error(err)
		}
	}
	if s, err := Load(root, id); err != nil || s.Status != StatusFailed || s.Events != 7 {
		t.Errorf("%v %+v", err, s)
	}
	// on another controller, there is no earlier part
	w, err := Resume(t.TempDir(), id)
	if err != nil {
		t.Fatal(err)
	}
	if err := w.Close(); err != nil {
		t.Error(err)
	}
	if _, err := Resume(root, "../x"); err == nil {
		t.Error("an invalid run ID is accepted")
	}
}

func TestStatus(t *testing.T) {
	for code, want := range map[int]string{0: StatusOK, 1: StatusFailed, 2: StatusOK, 3: StatusError, 4: StatusAborted, 9: StatusFailed} {
		s := Summarize([]event.Event{{Type: event.RunEnd, Attrs: map[string]any{"exit_code": float64(code)}}})
		if s.Status != want || s.ExitCode != code {
			t.Errorf("%d: %+v", code, s)
		}
	}
}

func TestCreateTwice(t *testing.T) {
	root := t.TempDir()
	write(t, root, true)
	if _, err := Create(root, id); err == nil {
		t.Error("a second record with the same run ID was created")
	}
}

func TestBadRunID(t *testing.T) {
	root := t.TempDir()
	for _, bad := range []string{"../x", "", "20261219T080000Z-abcdef/../../x"} {
		if _, err := Create(root, bad); err == nil {
			t.Errorf("Create(%q)", bad)
		}
		if _, err := Load(root, bad); err == nil {
			t.Errorf("Load(%q)", bad)
		}
		if _, err := Events(root, bad); err == nil {
			t.Errorf("Events(%q)", bad)
		}
	}
}

func TestWriteFile(t *testing.T) {
	root := t.TempDir()
	w, err := Create(root, id)
	if err != nil {
		t.Fatal(err)
	}
	if err := w.WriteFile("fleet.json", []byte("{}")); err != nil {
		t.Fatal(err)
	}
	for _, bad := range []string{"../x", "a/b", "", ".", "..", "events.jsonl", "summary.json"} {
		if err := w.WriteFile(bad, nil); err == nil {
			t.Errorf("WriteFile(%q)", bad)
		}
	}
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	if err := w.Write(event.Event{}); err == nil {
		t.Error("a write after Close succeeded")
	}
	if err := w.Close(); err != nil {
		t.Errorf("second Close: %v", err)
	}
	if raw, err := os.ReadFile(filepath.Join(root, id, "fleet.json")); err != nil || string(raw) != "{}" {
		t.Errorf("%v %q", err, raw)
	}
}

func TestList(t *testing.T) {
	root := t.TempDir()
	if got, err := List(root); err != nil || len(got) != 0 {
		t.Fatalf("empty: %v %v", got, err)
	}
	if got, err := List(filepath.Join(root, "missing")); err != nil || len(got) != 0 {
		t.Fatalf("missing directory: %v %v", got, err)
	}
	ids := []string{"20261218T100000Z-000001", "20261219T080000Z-abcdef", "20261219T090000Z-123456"}
	for i, rid := range ids {
		w, err := Create(root, rid)
		if err != nil {
			t.Fatal(err)
		}
		start := time.Date(2026, 12, 18+i, 8, 0, 0, 0, time.UTC)
		_ = w.Write(event.Event{Seq: 1, TS: start, RunID: rid, Type: event.RunStart})
		_ = w.Write(event.Event{Seq: 2, TS: start.Add(time.Minute), RunID: rid, Type: event.RunEnd, Attrs: map[string]any{"exit_code": 0}})
		if err := w.Close(); err != nil {
			t.Fatal(err)
		}
	}
	// not run records: ignored
	_ = os.Mkdir(filepath.Join(root, "notes"), 0o700)
	_ = os.WriteFile(filepath.Join(root, "README"), nil, 0o600)
	got, err := List(root)
	if err != nil || len(got) != 3 {
		t.Fatalf("%v %v", got, err)
	}
	if got[0].RunID != ids[2] || got[2].RunID != ids[0] {
		t.Errorf("not newest first: %v %v %v", got[0].RunID, got[1].RunID, got[2].RunID)
	}
}

func TestDiff(t *testing.T) {
	a := []event.Event{
		{Type: event.OpEnd, TaskID: "t1", Attrs: map[string]any{"host": "web-01", "op": "pkg.package", "ok": true, "changed": true}},
		{Type: event.OpEnd, TaskID: "t1", Attrs: map[string]any{"host": "web-01", "op": "pkg.package", "ok": true}},
		{Type: event.OpEnd, TaskID: "t2", Attrs: map[string]any{"host": "web-02", "op": "file.content", "ok": true}},
		{Type: event.Log, Attrs: map[string]any{"message": "ignored"}},
	}
	b := []event.Event{
		{Type: event.OpEnd, TaskID: "t1", Attrs: map[string]any{"host": "web-01", "op": "pkg.package", "ok": true}},
		{Type: event.OpEnd, TaskID: "t1", Attrs: map[string]any{"host": "web-01", "op": "pkg.package", "ok": true}},
		{Type: event.OpEnd, TaskID: "t3", Attrs: map[string]any{"host": "web-03", "op": "file.content", "ok": false}},
	}
	d := Diff(a, b)
	got := []string{}
	for _, x := range d {
		got = append(got, x.String())
	}
	want := []string{
		"web-01 pkg.package #1 (t1): changed -> ok",
		"web-02 file.content #1 (t2): ok -> missing",
		"web-03 file.content #1 (t3): missing -> failed",
	}
	if strings.Join(got, "\n") != strings.Join(want, "\n") {
		t.Errorf("got\n%s", strings.Join(got, "\n"))
	}
	if len(Diff(a, a)) != 0 {
		t.Error("a record differs from itself")
	}
}

// a corrupted line is an error naming the line, not a panic
func TestCorrupted(t *testing.T) {
	root := t.TempDir()
	write(t, root, true)
	path := filepath.Join(root, id, "events.jsonl")
	f, err := os.OpenFile(path, os.O_APPEND|os.O_WRONLY, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	_, _ = f.WriteString("{not json\n")
	_ = f.Close()
	if _, err := Events(root, id); err == nil || !strings.Contains(err.Error(), "line 8") {
		t.Errorf("%v", err)
	}
}

func FuzzDecode(f *testing.F) {
	f.Add([]byte(`{"event_schema":1,"seq":1,"ts":"2026-12-19T08:00:00Z","run_id":"x","type":"log"}` + "\n"))
	f.Add([]byte("\n\n{}\n"))
	f.Fuzz(func(t *testing.T, data []byte) {
		events, err := decode(strings.NewReader(string(data)))
		if err == nil {
			_ = Summarize(events)
			_ = Diff(events, events)
		}
	})
}
