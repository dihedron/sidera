// Package output renders the event stream (spec §11): a live view for people,
// plain text for CI logs and JSON Lines for machines. Sinks never redact: the event bus has
// done it before they see anything.
package output

import (
	"encoding/json"
	"fmt"
	"io"
	"maps"
	"os"
	"slices"
	"strconv"
	"strings"
	"unicode"

	"github.com/dihedron/sidera/internal/event"
)

// Kinds are the renderers New knows.
var Kinds = []string{"human", "json", "plain"}

// Kind is the rendering that New takes for kind: with none, human on a
// terminal and plain elsewhere.
func Kind(kind string, w io.Writer) string {
	if kind != "" {
		return kind
	}
	if _, ok := terminal(w); ok {
		return "human"
	}
	return "plain"
}

// New returns a sink that renders events of the given kind to w; with no kind,
// human on a terminal and plain elsewhere. Closing it does not close w.
func New(kind string, w io.Writer) (event.Sink, error) {
	switch kind = Kind(kind, w); kind {
	case "human":
		return newHuman(w), nil
	case "plain":
		return &plain{w: w}, nil
	case "json":
		return newJSON(w, nil), nil
	default:
		return nil, fmt.Errorf("unknown output %q: use %s", kind, strings.Join(Kinds, ", "))
	}
}

// Aside runs f, which talks to the person at the terminal, while the live
// region of the output is off the screen and no event is shown.
func Aside(s event.Sink, f func() error) error {
	if h, ok := s.(*human); ok {
		return h.aside(f)
	}
	return f()
}

// File returns a sink that writes JSON Lines to a new file (mode 0600),
// replacing any file already there; Close closes it.
func File(path string) (event.Sink, error) {
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_TRUNC, 0o600) //nolint:gosec // the path is the operator's --events-file
	if err != nil {
		return nil, fmt.Errorf("events file: %w", err)
	}
	return newJSON(f, f), nil
}

type plain struct{ w io.Writer }

// Write prints an event. The texts of the scripts are left out: they would drown
// the rest, and the logbook has them.
func (p *plain) Write(e event.Event) error {
	if e.Type == event.Script {
		return nil
	}
	_, err := io.WriteString(p.w, Plain(e))
	return err
}

func (p *plain) Close() error { return nil }

type jsonLines struct {
	enc *json.Encoder
	c   io.Closer
}

// newJSON writes events as JSON, one on each line. Close closes c, which may
// be nil.
func newJSON(w io.Writer, c io.Closer) *jsonLines {
	enc := json.NewEncoder(w)
	enc.SetEscapeHTML(false)
	return &jsonLines{enc: enc, c: c}
}

func (j *jsonLines) Write(e event.Event) error { return j.enc.Encode(e) }

// Close closes the file that the lines go to, if this output opened it.
func (j *jsonLines) Close() error {
	if j.c == nil {
		return nil
	}
	return j.c.Close()
}

// Plain renders one event as one line: the time in UTC to the millisecond,
// the type, the task and the attributes sorted by name. Strings that could
// be mistaken for more than one value (spaces, quotes, "=", control
// characters, nothing at all) are quoted, so a line is always one event.
func Plain(e event.Event) string {
	var b strings.Builder
	b.WriteString(e.TS.UTC().Format("2006-01-02T15:04:05.000Z07:00"))
	b.WriteByte(' ')
	b.WriteString(string(e.Type))
	fields := 0
	if e.TaskID != "" {
		pad(&b, string(e.Type))
		b.WriteString("task=")
		b.WriteString(word(e.TaskID))
		fields++
	}
	for _, k := range slices.Sorted(maps.Keys(e.Attrs)) {
		if fields == 0 {
			pad(&b, string(e.Type))
		} else {
			b.WriteByte(' ')
		}
		b.WriteString(word(k))
		b.WriteByte('=')
		b.WriteString(render(e.Attrs[k]))
		fields++
	}
	b.WriteByte('\n')
	return b.String()
}

// pad aligns the first field after the type.
func pad(b *strings.Builder, typ string) {
	b.WriteString(strings.Repeat(" ", max(1, 16-len(typ))))
}

// render writes the value of an attribute on one line of the plain output:
// numbers without an exponent, strings in quotes only when they need them,
// everything else as JSON.
func render(v any) string {
	switch x := v.(type) {
	case string:
		return word(x)
	case nil:
		return "null"
	case bool:
		return strconv.FormatBool(x)
	case float64:
		return strconv.FormatFloat(x, 'f', -1, 64)
	case float32:
		return strconv.FormatFloat(float64(x), 'f', -1, 32)
	case int, int8, int16, int32, int64, uint, uint8, uint16, uint32, uint64:
		return fmt.Sprint(x)
	default:
		raw, err := json.Marshal(x)
		if err != nil {
			return word(fmt.Sprint(x))
		}
		return string(raw)
	}
}

// word quotes s unless it is a plain run of printable characters.
func word(s string) string {
	if s == "" || strings.IndexFunc(s, func(r rune) bool {
		return r == ' ' || r == '"' || r == '=' || r == '\\' || !unicode.IsPrint(r)
	}) >= 0 {
		return strconv.Quote(s)
	}
	return s
}
