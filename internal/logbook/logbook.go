// Package logbook keeps the logbook, the run records (spec §11): for each run, a private
// directory under the records root holding events.jsonl (the whole redacted
// event stream), summary.json (outcomes per host) and the snapshots the run
// adds (fleet, params, hashes). A Writer is an event sink, so a record
// sees exactly what the other renderings see.
package logbook

import (
	"bufio"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"time"

	"github.com/dihedron/sidera/internal/event"
)

// DefaultRoot is where run records go, relative to the project directory.
const DefaultRoot = ".sidera/runs"

const (
	eventsFile  = "events.jsonl"
	summaryFile = "summary.json"
	// maxLine bounds one event in events.jsonl.
	maxLine = 16 << 20
)

// The statuses of a run.
const (
	StatusOK      = "ok"
	StatusFailed  = "failed"
	StatusError   = "error"   // refused before it started (usage, configuration)
	StatusAborted = "aborted" // deadline, step budget, interrupt, or no run.end at all
)

// Totals count the outcomes of the operations of one host.
type Totals struct {
	OK          int `json:"ok"`
	Changed     int `json:"changed"`
	Failed      int `json:"failed"`
	Skipped     int `json:"skipped"`
	Unreachable int `json:"unreachable"`
}

// Summary is summary.json: what a run did, per host.
type Summary struct {
	RunID      string             `json:"run_id"`
	Course     string             `json:"course,omitempty"`
	Mode       string             `json:"mode,omitempty"`
	Start      time.Time          `json:"start"`
	End        time.Time          `json:"end"`
	DurationMS int64              `json:"duration_ms"`
	Status     string             `json:"status"`
	ExitCode   int                `json:"exit_code"`
	Events     uint64             `json:"events"`
	Hosts      map[string]*Totals `json:"hosts"`
	ended      bool
}

// Add counts one event.
func (s *Summary) Add(e event.Event) {
	if s.Hosts == nil {
		s.Hosts = map[string]*Totals{}
	}
	s.Events++
	if s.RunID == "" {
		s.RunID = e.RunID
	}
	if s.Start.IsZero() || e.Type == event.RunStart {
		s.Start = e.TS
	}
	s.End = e.TS
	switch e.Type {
	case event.RunStart:
		s.Course, _ = e.Attrs["course"].(string)
		s.Mode, _ = e.Attrs["mode"].(string)
	case event.OpEnd:
		host, _ := e.Attrs["host"].(string)
		t := s.Hosts[host]
		if t == nil {
			t = &Totals{}
			s.Hosts[host] = t
		}
		switch Outcome(e) {
		case "skipped":
			t.Skipped++
		case "unreachable":
			t.Unreachable++
		case "failed":
			t.Failed++
		case "changed":
			t.Changed++
		default:
			t.OK++
		}
	case event.RunEnd:
		s.ended = true
		s.ExitCode = number(e.Attrs["exit_code"])
	}
	s.finish()
}

// finish derives the status and the duration.
func (s *Summary) finish() {
	s.DurationMS = s.End.Sub(s.Start).Milliseconds()
	if !s.ended {
		s.Status, s.ExitCode = StatusAborted, 4
		return
	}
	switch s.ExitCode {
	case 0, 2:
		s.Status = StatusOK
	case 3:
		s.Status = StatusError
	case 4:
		s.Status = StatusAborted
	default:
		s.Status = StatusFailed
	}
}

// Classical gives the hosts of a run that got a key exchange which a quantum
// computer could undo, in order of name. A host may connect more than once.
func Classical(events []event.Event) []string {
	var hosts []string
	for _, e := range events {
		if pq, ok := e.Attrs["post_quantum"].(bool); e.Type == event.HostConnect && ok && !pq {
			if h, _ := e.Attrs["host"].(string); !slices.Contains(hosts, h) {
				hosts = append(hosts, h)
			}
		}
	}
	slices.Sort(hosts)
	return hosts
}

// Outcome classifies an op.end event: ok, changed, failed, unreachable or
// skipped.
func Outcome(e event.Event) string {
	switch {
	case e.Attrs["skipped"] == true:
		return "skipped"
	case e.Attrs["ok"] != true && e.Attrs["error_kind"] == "unreachable":
		return "unreachable"
	case e.Attrs["ok"] != true:
		return "failed"
	case e.Attrs["changed"] == true:
		return "changed"
	default:
		return "ok"
	}
}

// number reads an integer attribute, as emitted (int) or read back (float64).
func number(v any) int {
	switch x := v.(type) {
	case int:
		return x
	case int64:
		return int(x)
	case float64:
		return int(x)
	}
	return 0
}

// Summarize counts a whole stream.
func Summarize(events []event.Event) Summary {
	var s Summary
	s.Hosts = map[string]*Totals{}
	for _, e := range events {
		s.Add(e)
	}
	s.finish()
	return s
}

// Writer writes one run record; it is an event sink.
type Writer struct {
	dir    string
	f      *os.File
	enc    *json.Encoder
	sum    Summary
	closed bool
}

// ErrClosed is returned by a write to a closed Writer.
var ErrClosed = errors.New("record: write to a closed record")

// Create makes the record directory of a run under root (created if needed,
// mode 0700) and opens its event file (0600). A run ID names one record only.
func Create(root, runID string) (*Writer, error) {
	if !event.ValidRunID(runID) {
		return nil, fmt.Errorf("record: invalid run ID %q", runID)
	}
	if err := os.MkdirAll(root, 0o700); err != nil {
		return nil, fmt.Errorf("record: %w", err)
	}
	dir := filepath.Join(root, runID)
	if err := os.Mkdir(dir, 0o700); err != nil {
		return nil, fmt.Errorf("record of run %s: %w", runID, err)
	}
	return open(dir, runID)
}

// open makes the file of events of a run, which must not be there: two runs
// never write one record. It is for its owner only, and its lines are JSON
// with <, > and & as they are.
func open(dir, runID string) (*Writer, error) {
	f, err := os.OpenFile(filepath.Join(dir, eventsFile), os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600) //nolint:gosec // dir is built from a validated run ID
	if err != nil {
		return nil, fmt.Errorf("record of run %s: %w", runID, err)
	}
	enc := json.NewEncoder(f)
	enc.SetEscapeHTML(false)
	return &Writer{dir: dir, f: f, enc: enc, sum: Summary{RunID: runID, Hosts: map[string]*Totals{}}}, nil
}

// Resume opens the record of a run that goes on, on this controller or on
// another. The events of the earlier part stay beside it, numbered: the
// stream of a resumed run repeats what it replays, and is whole by itself.
func Resume(root, runID string) (*Writer, error) {
	if !event.ValidRunID(runID) {
		return nil, fmt.Errorf("record: invalid run ID %q", runID)
	}
	dir := filepath.Join(root, runID)
	if _, err := os.Stat(dir); errors.Is(err, os.ErrNotExist) {
		return Create(root, runID)
	}
	for n := 1; ; n++ {
		old := filepath.Join(dir, fmt.Sprintf("events.%d.jsonl", n))
		if _, err := os.Lstat(old); err == nil {
			continue
		} else if !errors.Is(err, os.ErrNotExist) {
			return nil, fmt.Errorf("record of run %s: %w", runID, err)
		}
		if err := os.Rename(filepath.Join(dir, eventsFile), old); err != nil && !errors.Is(err, os.ErrNotExist) {
			return nil, fmt.Errorf("record of run %s: %w", runID, err)
		}
		break
	}
	return open(dir, runID)
}

// Write appends an event and counts it.
func (w *Writer) Write(e event.Event) error {
	if w.closed {
		return ErrClosed
	}
	if err := w.enc.Encode(e); err != nil {
		return fmt.Errorf("record: %w", err)
	}
	w.sum.Add(e)
	return nil
}

// WriteFile stores a snapshot of the run (fleet, params, hashes) next to
// its events.
func (w *Writer) WriteFile(name string, data []byte) error {
	if name == "" || name == "." || name == ".." || name != filepath.Base(name) || strings.ContainsAny(name, `/\`) || name == eventsFile || name == summaryFile {
		return fmt.Errorf("record: invalid file name %q", name)
	}
	if err := os.WriteFile(filepath.Join(w.dir, name), data, 0o600); err != nil {
		return fmt.Errorf("record: %w", err)
	}
	return nil
}

// Close closes the event file and writes the summary.
func (w *Writer) Close() error {
	if w.closed {
		return nil
	}
	w.closed = true
	w.sum.finish()
	err := w.f.Close()
	raw, merr := json.MarshalIndent(w.sum, "", "  ")
	if merr != nil {
		return errors.Join(err, merr)
	}
	return errors.Join(err, os.WriteFile(filepath.Join(w.dir, summaryFile), append(raw, '\n'), 0o600))
}

// Load reads the summary of a run; a record without one (the run was killed
// before it could write it) is summarized from its events.
func Load(root, runID string) (Summary, error) {
	if !event.ValidRunID(runID) {
		return Summary{}, fmt.Errorf("record: invalid run ID %q", runID)
	}
	raw, err := os.ReadFile(filepath.Join(root, runID, summaryFile)) //nolint:gosec // validated run ID
	if errors.Is(err, os.ErrNotExist) {
		events, err := Events(root, runID)
		if err != nil {
			return Summary{}, err
		}
		s := Summarize(events)
		s.RunID = runID
		return s, nil
	}
	if err != nil {
		return Summary{}, fmt.Errorf("record of run %s: %w", runID, err)
	}
	var s Summary
	if err := json.Unmarshal(raw, &s); err != nil {
		return Summary{}, fmt.Errorf("record of run %s: %s: %w", runID, summaryFile, err)
	}
	return s, nil
}

// Events reads the event stream of a run.
func Events(root, runID string) ([]event.Event, error) {
	if !event.ValidRunID(runID) {
		return nil, fmt.Errorf("record: invalid run ID %q", runID)
	}
	f, err := os.Open(filepath.Join(root, runID, eventsFile)) //nolint:gosec // validated run ID
	if err != nil {
		return nil, fmt.Errorf("record of run %s: %w", runID, err)
	}
	defer func() { _ = f.Close() }()
	events, err := decode(f)
	if err != nil {
		return nil, fmt.Errorf("record of run %s: %s: %w", runID, eventsFile, err)
	}
	return events, nil
}

// decode reads events written as JSON, one on each line; empty lines are
// skipped. A line that does not parse is an error with its number, as is one
// longer than maxLine.
func decode(r io.Reader) ([]event.Event, error) {
	var events []event.Event
	sc := bufio.NewScanner(r)
	sc.Buffer(make([]byte, 0, 64<<10), maxLine)
	for n := 1; sc.Scan(); n++ {
		line := sc.Bytes()
		if len(strings.TrimSpace(string(line))) == 0 {
			continue
		}
		var e event.Event
		if err := json.Unmarshal(line, &e); err != nil {
			return nil, fmt.Errorf("line %d: %w", n, err)
		}
		events = append(events, e)
	}
	if err := sc.Err(); err != nil {
		return nil, err
	}
	return events, nil
}

// List gives the summaries of the records under root, newest first; entries
// that are not run records are ignored, and a missing root holds none.
func List(root string) ([]Summary, error) {
	entries, err := os.ReadDir(root)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("records: %w", err)
	}
	var out []Summary
	for _, e := range entries {
		if !e.IsDir() || !event.ValidRunID(e.Name()) {
			continue
		}
		s, err := Load(root, e.Name())
		if err != nil {
			return nil, err
		}
		out = append(out, s)
	}
	sort.SliceStable(out, func(i, j int) bool {
		if !out[i].Start.Equal(out[j].Start) {
			return out[i].Start.After(out[j].Start)
		}
		return out[i].RunID > out[j].RunID
	})
	return out, nil
}

// Difference is one operation whose outcome differs between two runs.
type Difference struct {
	Host, Op, TaskID string
	N                int    // the Nth call of Op by the task on Host
	A, B             string // outcomes; "missing" where a run has no such call
}

func (d Difference) String() string {
	return fmt.Sprintf("%s %s #%d (%s): %s -> %s", d.Host, d.Op, d.N, d.TaskID, d.A, d.B)
}

// Diff compares the operation outcomes of two streams, matching the Nth call
// of an operation by the same task on the same host; task IDs are stable
// across runs of the same program (spec §11).
func Diff(a, b []event.Event) []Difference {
	ka, kb := outcomes(a), outcomes(b)
	keys := slices.Collect(maps.Keys(ka))
	for k := range kb {
		if _, ok := ka[k]; !ok {
			keys = append(keys, k)
		}
	}
	slices.SortFunc(keys, func(x, y opKey) int {
		return strings.Compare(fmt.Sprintf("%s\x00%s\x00%s\x00%09d", x.host, x.task, x.op, x.n), fmt.Sprintf("%s\x00%s\x00%s\x00%09d", y.host, y.task, y.op, y.n))
	})
	var out []Difference
	for _, k := range keys {
		oa, ok := ka[k]
		if !ok {
			oa = "missing"
		}
		ob, ok := kb[k]
		if !ok {
			ob = "missing"
		}
		if oa != ob {
			out = append(out, Difference{Host: k.host, Op: k.op, TaskID: k.task, N: k.n, A: oa, B: ob})
		}
	}
	return out
}

type opKey struct {
	host, task, op string
	n              int
}

// outcomes gives the outcome of each operation that ended, by host, task and
// operation. An operation that a task did more than once is told apart by its
// count, so that the diff of two runs compares the second call with the
// second.
func outcomes(events []event.Event) map[opKey]string {
	seen := map[opKey]int{}
	out := map[opKey]string{}
	for _, e := range events {
		if e.Type != event.OpEnd {
			continue
		}
		host, _ := e.Attrs["host"].(string)
		op, _ := e.Attrs["op"].(string)
		base := opKey{host: host, task: e.TaskID, op: op}
		seen[base]++
		k := base
		k.n = seen[base]
		out[k] = Outcome(e)
	}
	return out
}
