// Package event is the engine's event stream (spec §11): every run produces
// one ordered sequence of structured events, and terminal output, CI logs,
// run records and telemetry are all renderings of it. The Bus numbers the
// events, redacts them and hands them to its sinks in order.
package event

import (
	"crypto/rand"
	_ "embed"
	"encoding/hex"
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/dihedron/sidera/internal/redact"
)

// SchemaVersion is the version of the event schema (events.schema.json).
const SchemaVersion = 1

// Type is the kind of an event.
type Type string

// The event types of spec §11.
const (
	RunStart   Type = "run.start"
	FleetBuilt Type = "fleet.built"
	// HostConnect is a connection to a host, with its key exchange.
	HostConnect Type = "host.connect"
	TaskStart   Type = "task.start"
	TaskEnd     Type = "task.end"
	OpStart     Type = "op.start"
	OpEnd       Type = "op.end"
	// Script is the text of a script, once, before the first Exec that names it
	// by its hash.
	Script Type = "script"
	Exec   Type = "exec"
	// Request is a request that an operation made to a service, with its answer.
	Request Type = "request"
	Log     Type = "log"
	Warn    Type = "warn"
	RunEnd  Type = "run.end"
)

// Types lists every event type, in the order of the schema.
var Types = []Type{RunStart, FleetBuilt, HostConnect, TaskStart, TaskEnd, OpStart, OpEnd, Script, Exec, Request, Log, Warn, RunEnd}

// Event is one entry of the stream. Attrs hold the type-specific fields:
// strings, booleans, numbers, and lists and maps of them.
type Event struct {
	Schema int            `json:"event_schema"`
	Seq    uint64         `json:"seq"`
	TS     time.Time      `json:"ts"`
	RunID  string         `json:"run_id"`
	TaskID string         `json:"task_id,omitempty"`
	Type   Type           `json:"type"`
	Attrs  map[string]any `json:"attrs,omitempty"`
}

//go:embed events.schema.json
var schema []byte

// Schema is the published JSON Schema of an event.
func Schema() []byte { return slices.Clone(schema) }

// Sink receives events in order. Write is never called concurrently, and
// never after Close.
type Sink interface {
	Write(Event) error
	Close() error
}

// ErrClosed is returned by Emit on a closed Bus.
var ErrClosed = errors.New("event: the bus is closed")

// Bus numbers, timestamps and redacts events, and delivers each one to every
// sink before the next: all sinks see the same sequence. It is safe for
// concurrent use. A sink that fails is dropped; its error is returned by Close.
type Bus struct {
	mu     sync.Mutex
	runID  string
	red    *redact.Redactor
	now    func() time.Time
	sinks  []Sink
	seq    uint64
	errs   []error
	closed bool
}

// NewBus returns a bus for one run. A nil redactor masks nothing (tests);
// a nil clock is the wall clock.
func NewBus(runID string, red *redact.Redactor, now func() time.Time, sinks ...Sink) *Bus {
	if red == nil {
		red = redact.New()
	}
	if now == nil {
		now = time.Now
	}
	return &Bus{runID: runID, red: red, now: now, sinks: slices.Clone(sinks)}
}

// Emit adds an event. The attributes are copied and redacted, so the caller
// may reuse its map.
func (b *Bus) Emit(taskID string, t Type, attrs map[string]any) error {
	if !slices.Contains(Types, t) {
		return fmt.Errorf("event: unknown type %q", t)
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.closed {
		return ErrClosed
	}
	b.seq++
	e := Event{Schema: SchemaVersion, Seq: b.seq, TS: b.now().UTC(), RunID: b.runID, TaskID: taskID, Type: t}
	if len(attrs) > 0 {
		e.Attrs = clean(b.red, attrs)
		switch t {
		case OpStart, OpEnd, Exec, Request, Log, Warn:
			clip(e.Attrs, MaxText)
		case Script:
			clip(e.Attrs, MaxScript)
		}
	}
	kept := b.sinks[:0]
	for _, s := range b.sinks {
		if err := s.Write(e); err != nil {
			b.errs = append(b.errs, fmt.Errorf("event sink %T dropped after event %d: %w", s, e.Seq, err))
			_ = s.Close()
			continue
		}
		kept = append(kept, s)
	}
	b.sinks = kept
	return nil
}

// Close closes every sink and returns the errors of the sinks that failed.
func (b *Bus) Close() error {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.closed {
		return nil
	}
	b.closed = true
	for _, s := range b.sinks {
		if err := s.Close(); err != nil {
			b.errs = append(b.errs, fmt.Errorf("event sink %T: %w", s, err))
		}
	}
	b.sinks = nil
	return errors.Join(b.errs...)
}

// clean copies attrs, masking secrets: values under sensitive names whole,
// registered secrets anywhere in strings. Values of other types are kept if
// JSON-safe (booleans, numbers) and rendered as strings otherwise, so that
// nothing reaches a sink unredacted.
func clean(r *redact.Redactor, attrs map[string]any) map[string]any {
	out := make(map[string]any, len(attrs))
	for k, v := range attrs {
		out[k] = value(r, k, v)
	}
	return out
}

// value masks what is secret in an attribute of an event, at any depth: all
// of it when the name of the key says that it is sensitive, and the known
// secrets inside every string. A type that events do not have becomes text,
// which is masked too, so that nothing passes unseen.
func value(r *redact.Redactor, key string, v any) any {
	if r.Sensitive(key) {
		return redact.Mask
	}
	switch x := v.(type) {
	case nil, bool, int, int8, int16, int32, int64, uint, uint8, uint16, uint32, uint64, float32, float64:
		return x
	case string:
		return r.String(x)
	case []string:
		out := make([]any, len(x))
		for i, s := range x {
			out[i] = r.String(s)
		}
		return out
	case []any:
		out := make([]any, len(x))
		for i, e := range x {
			out[i] = value(r, key, e)
		}
		return out
	case map[string]any:
		return clean(r, x)
	case map[string]string:
		out := make(map[string]any, len(x))
		for k, s := range x {
			out[k] = r.Field(k, s)
		}
		return out
	default:
		return r.String(fmt.Sprint(x))
	}
}

// MaxText caps a string in the events of operations: a file's content or a
// command's output is worth its beginning. Cutting comes after redaction: a
// piece of a secret would not be recognised.
const MaxText = 16 << 10

// MaxScript caps the text of a script, which half of would not say what ran.
const MaxScript = 256 << 10

// clip cuts the strings in v that are longer than most, which clean has just
// copied.
func clip(v any, most int) any {
	switch x := v.(type) {
	case string:
		if len(x) > most {
			return fmt.Sprintf("%s... (%d bytes)", strings.ToValidUTF8(x[:most], ""), len(x))
		}
	case []any:
		for i := range x {
			x[i] = clip(x[i], most)
		}
	case map[string]any:
		for k := range x {
			x[k] = clip(x[k], most)
		}
	}
	return v
}

// runIDPattern is a run ID: the run's start in UTC and six random hex digits.
var runIDPattern = regexp.MustCompile(`^[0-9]{8}T[0-9]{6}Z-[0-9a-f]{6}$`)

// NewRunID returns a run ID for a run started at t: sortable by time,
// unique across concurrent runs, and safe as a directory name.
func NewRunID(t time.Time) (string, error) {
	var b [3]byte
	if _, err := rand.Read(b[:]); err != nil {
		return "", fmt.Errorf("event: run ID: %w", err)
	}
	return t.UTC().Format("20060102T150405Z") + "-" + hex.EncodeToString(b[:]), nil
}

// ValidRunID says whether s is a run ID; anything that names a run record on
// disk must pass it.
func ValidRunID(s string) bool { return runIDPattern.MatchString(s) }
