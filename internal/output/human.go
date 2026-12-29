package output

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"os"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"text/tabwriter"
	"time"
	"unicode"

	"golang.org/x/term"

	"github.com/dihedron/sidera/internal/event"
	"github.com/dihedron/sidera/internal/logbook"
)

// maxStderr is how many lines of a failed scriptlet's stderr are shown; the
// run record has all that was kept.
const maxStderr = 20

// human renders a run for a person: what changed, with its diff, and what
// failed, with its stderr, stay on the screen; what is as it should be is only
// counted. On a terminal, the tasks and operations in progress are below, in a
// region that is drawn again as they move on.
type human struct {
	mu     sync.Mutex
	w      io.Writer
	height func() int // of the terminal; nil: no live region
	color  bool
	now    func() time.Time

	sum   logbook.Summary
	tasks []*task               // in progress, in the order they started
	execs map[opKey]event.Event // the last scriptlet that failed, of the operations in progress
	drawn int                   // lines of the live region on the screen
	dirty bool
	last  time.Time
	stop  chan struct{}
	done  chan struct{}
}

type task struct {
	id, parent string
	ops        []op
}

type op struct {
	host, name, label string
	start             time.Time
}

type opKey struct{ task, host, name string }

// terminal says whether w is one that can be drawn on.
func terminal(w io.Writer) (*os.File, bool) {
	f, ok := w.(*os.File)
	// shortcut: no live region and no colors on Windows, until its console is
	// switched to virtual terminal sequences here
	return f, ok && runtime.GOOS != "windows" && os.Getenv("TERM") != "dumb" && term.IsTerminal(int(f.Fd()))
}

// newHuman makes the output for people. On a terminal it has colours, unless
// NO_COLOR is set, and a goroutine that keeps drawing the operations in
// progress at the bottom, until Close; elsewhere it writes plain lines as
// things end.
func newHuman(w io.Writer) *human {
	h := &human{w: w, now: time.Now, execs: map[opKey]event.Event{}}
	if f, ok := terminal(w); ok {
		h.color = os.Getenv("NO_COLOR") == ""
		h.height = func() int {
			_, rows, err := term.GetSize(int(f.Fd()))
			if err != nil {
				return 24
			}
			return rows
		}
		h.stop, h.done = make(chan struct{}), make(chan struct{})
		go h.redraw()
	}
	return h
}

// redraw keeps the live region up to date: at most ten times a second, at
// least once.
func (h *human) redraw() {
	defer close(h.done)
	t := time.NewTicker(100 * time.Millisecond)
	defer t.Stop()
	for {
		select {
		case <-h.stop:
			return
		case <-t.C:
			h.mu.Lock()
			if h.dirty || h.now().Sub(h.last) >= time.Second {
				_ = h.print("") // the next event reports a broken terminal
			}
			h.mu.Unlock()
		}
	}
}

// Write takes an event into the totals and prints what it says to a person,
// which is nothing for most. The operations in progress are drawn again.
func (h *human) Write(e event.Event) error {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.sum.Add(e)
	text := h.event(e)
	h.dirty = true
	if text == "" {
		return nil
	}
	return h.print(text)
}

// Close stops the goroutine that draws, waits for it, and removes the
// operations in progress from the terminal. The writer stays open.
func (h *human) Close() error {
	if h.stop != nil {
		close(h.stop)
		<-h.done
		h.stop = nil
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	h.tasks, h.height = nil, nil
	return h.print("")
}

// aside removes the live region, and keeps the output still while f runs.
func (h *human) aside(f func() error) error {
	h.mu.Lock()
	defer h.mu.Unlock()
	height := h.height
	h.height = nil
	err := h.print("")
	h.height, h.dirty = height, true
	return errors.Join(err, f())
}

// print replaces the live region with text and draws it again below. All in
// one write, so that the screen does not flicker.
func (h *human) print(text string) error {
	var b strings.Builder
	if h.drawn > 0 {
		fmt.Fprintf(&b, "\x1b[%dA\r\x1b[J", h.drawn)
	}
	b.WriteString(text)
	h.drawn, h.dirty, h.last = 0, false, h.now()
	if h.height != nil && len(h.tasks) > 0 {
		lines := h.live(max(4, h.height()-1))
		h.drawn = len(lines)
		// no wrapping: a line that is too long is cut at the margin
		b.WriteString("\x1b[?7l" + strings.Join(lines, "\n") + "\n\x1b[?7h")
	}
	if b.Len() == 0 {
		return nil
	}
	_, err := io.WriteString(h.w, b.String())
	return err
}

// live is the tree of what is in progress, in no more than rows lines.
func (h *human) live(rows int) []string {
	children := map[string][]*task{}
	running := map[string]bool{}
	for _, t := range h.tasks {
		running[t.id] = true
	}
	for _, t := range h.tasks {
		parent := t.parent
		if !running[parent] {
			parent = ""
		}
		children[parent] = append(children[parent], t)
	}
	var lines []string
	var walk func(parent string, depth int)
	walk = func(parent string, depth int) {
		for _, t := range children[parent] {
			indent := strings.Repeat("  ", depth)
			lines = append(lines, indent+h.paint(dim, safe(strings.TrimPrefix(t.id, t.parent+"/"))))
			for _, o := range t.ops {
				lines = append(lines, fmt.Sprintf("%s  %s %s %s", indent, h.paint(cyan, ">"), o.title(), h.paint(dim, seconds(h.now().Sub(o.start)))))
			}
			walk(t.id, depth+1)
		}
	}
	walk("", 0)
	if n := len(lines) - (rows - 2); n > 0 {
		lines = append(lines[:rows-2], h.paint(dim, fmt.Sprintf("... and %d more", n)))
	}
	var t logbook.Totals
	for _, x := range h.sum.Hosts {
		t.OK, t.Changed, t.Failed, t.Unreachable, t.Skipped = t.OK+x.OK, t.Changed+x.Changed, t.Failed+x.Failed, t.Unreachable+x.Unreachable, t.Skipped+x.Skipped
	}
	changed := "changed"
	if h.checking() {
		changed = "would change"
	}
	return append(lines, h.paint(bold, fmt.Sprintf("%s  ok %d  %s %d  failed %d", seconds(h.now().Sub(h.sum.Start)), t.OK, changed, t.Changed, t.Failed+t.Unreachable)))
}

// title is the operation as a line shows it: the host, the name, and the
// label that the course gave it with _name.
func (o op) title() string {
	s := fmt.Sprintf("%s  %s", hostName(o.host), safe(o.name))
	if o.label != "" {
		s += "  " + safe(o.label)
	}
	return s
}

// hostName is the host as a line shows it: an operation without one runs on
// the controller.
func hostName(s string) string {
	if s == "-" || s == "" {
		return "controller"
	}
	return safe(s)
}

func seconds(d time.Duration) string {
	return strconv.FormatFloat(max(0, d.Seconds()), 'f', 1, 64) + "s"
}

// event updates the state with an event and returns what stays on the screen.
func (h *human) event(e event.Event) string {
	str := func(k string) string { s, _ := e.Attrs[k].(string); return s }
	o := op{host: str("host"), name: str("op"), label: str("name"), start: e.TS}
	key := opKey{e.TaskID, o.host, o.name}
	t := h.task(e.TaskID)
	switch e.Type {
	case event.RunStart:
		mode := str("mode")
		if mode == "apply" {
			mode = ""
		} else {
			mode = "  " + safe(mode)
		}
		return h.paint(bold, safe(str("course"))) + mode + "  " + h.paint(dim, e.RunID) + "\n"
	case event.TaskStart:
		h.tasks = append(h.tasks, &task{id: e.TaskID, parent: str("parent")})
	case event.TaskEnd:
		h.tasks = slices.DeleteFunc(h.tasks, func(x *task) bool { return x == t })
	case event.OpStart:
		if t != nil {
			t.ops = append(t.ops, o)
		}
	case event.Exec:
		if code, ok := e.Attrs["exit_code"]; ok && fmt.Sprint(code) != "0" {
			h.execs[key] = e
		}
	case event.OpEnd:
		if t != nil {
			if i := slices.IndexFunc(t.ops, func(x op) bool { return x.host == o.host && x.name == o.name }); i >= 0 {
				t.ops = slices.Delete(t.ops, i, i+1)
			}
		}
		x := h.execs[key]
		delete(h.execs, key)
		return h.end(e, o, x)
	case event.Warn:
		return h.message(yellow, "!", "", e)
	case event.Log:
		if level := str("level"); level != "progress" && level != "debug" {
			return h.message(dim, "-", level, e)
		}
	case event.RunEnd:
		return h.recap(e)
	}
	return ""
}

// task finds a task in progress by its ID; nil if there is none.
func (h *human) task(id string) *task {
	for _, t := range h.tasks {
		if t.id == id {
			return t
		}
	}
	return nil
}

// end is what an operation leaves on the screen.
func (h *human) end(e event.Event, o op, exec event.Event) string {
	took := ""
	if ms, ok := number(e.Attrs["duration_ms"]); ok {
		took = "  " + h.paint(dim, seconds(time.Duration(ms)*time.Millisecond))
	}
	reason, _ := e.Attrs["reason"].(string)
	switch outcome := logbook.Outcome(e); outcome {
	case "changed":
		diff, _ := e.Attrs["diff"].(string)
		what := ""
		if h.checking() {
			what = "  would change"
			if reason == "would_run" {
				what = "  would run"
			}
		}
		return h.paint(yellow, "~") + " " + o.title() + what + took + "\n" + h.diff(diff)
	case "skipped":
		if !h.checking() {
			return ""
		}
		origins := strings.Join(strs(e.Attrs["origins"]), ", ")
		why := map[string]string{
			"inputs_unknown": "would run, inputs unknown: " + strings.Join(strs(e.Attrs["unknown"]), ", ") + " (" + origins + ")",
			"host_unknown":   "would run, host unknown (" + origins + ")",
			"would_ask":      "would wait for the answer",
			"preflight":      "not checked: an earlier step may provide what it needs",
		}[reason]
		return h.paint(cyan, "?") + " " + o.title() + "  " + safe(why) + took + "\n"
	case "failed", "unreachable":
		msg, _ := e.Attrs["error"].(string)
		out := h.paint(red, "x "+o.title()+"  "+outcome) + took + "\n" + indent(safe(msg))
		stderr, _ := exec.Attrs["stderr"].(string)
		stderr = strings.TrimSpace(stderr)
		if stderr != "" && !strings.Contains(msg, stderr) {
			ls := strings.Split(stderr, "\n")
			if n := len(ls) - maxStderr; n > 0 {
				ls = append([]string{fmt.Sprintf("... (%d lines before)", n)}, ls[n:]...)
			}
			out += indent("stderr:\n" + safe(strings.Join(ls, "\n")))
		}
		return out
	}
	return ""
}

// diff indents a diff, with a colour for lines added, lines removed and
// headers. Control characters are made harmless line by line, as a diff holds
// what a host answered.
func (h *human) diff(s string) string {
	var b strings.Builder
	for l := range strings.SplitSeq(strings.TrimSuffix(s, "\n"), "\n") {
		if l == "" && s == "" {
			break
		}
		style := ""
		switch {
		case strings.HasPrefix(l, "+"):
			style = green
		case strings.HasPrefix(l, "-"):
			style = red
		case strings.HasPrefix(l, "@@"):
			style = cyan
		}
		b.WriteString("    " + h.paint(style, safe(l)) + "\n")
	}
	return b.String()
}

// message is a line of the log: its text, then the other attributes.
func (h *human) message(style, mark, level string, e event.Event) string {
	if level != "" && level != "info" {
		mark += " " + level + ":"
	}
	msg, _ := e.Attrs["msg"].(string)
	var rest []string
	for _, k := range slices.Sorted(maps.Keys(e.Attrs)) {
		v := e.Attrs[k]
		if slices.Contains([]string{"msg", "level", "site", "module", "plugin", "op", "style"}, k) || k == "host" && v == "-" {
			continue
		}
		rest = append(rest, word(k)+"="+render(v))
	}
	text := strings.ReplaceAll(safe(msg), "\n", "\n  ")
	if s, ok := styles[fmt.Sprint(e.Attrs["style"])]; ok {
		text = h.paint(s, text)
	}
	out := h.paint(style, safe(mark)) + " " + text
	if len(rest) > 0 {
		out += "  " + h.paint(dim, strings.Join(rest, " "))
	}
	return out + "\n"
}

// recap is the table at the end.
func (h *human) recap(e event.Event) string {
	var b strings.Builder
	if v := e.Attrs["main"]; v != nil {
		raw, err := json.MarshalIndent(v, "", "  ")
		if err != nil {
			raw = []byte(fmt.Sprint(v))
		}
		b.WriteString("\n" + safe(string(raw)) + "\n")
	}
	if len(h.sum.Hosts) > 0 {
		b.WriteByte('\n')
		tw := tabwriter.NewWriter(&b, 0, 0, 2, ' ', 0)
		header := "HOST\tOK\tCHANGED\tFAILED\tUNREACHABLE\tSKIPPED"
		if h.checking() {
			header = "HOST\tOK\tWOULD CHANGE\tFAILED\tUNREACHABLE\tUNKNOWN"
		}
		_, _ = fmt.Fprintln(tw, header) // to memory: cannot fail
		for _, name := range slices.Sorted(maps.Keys(h.sum.Hosts)) {
			t := h.sum.Hosts[name]
			_, _ = fmt.Fprintf(tw, "%s\t%d\t%d\t%d\t%d\t%d\n", hostName(name), t.OK, t.Changed, t.Failed, t.Unreachable, t.Skipped)
		}
		_ = tw.Flush()
	}
	failed := 0
	for _, t := range h.sum.Hosts {
		failed += t.Failed + t.Unreachable
	}
	// a failed operation has said why
	if msg, _ := e.Attrs["error"].(string); msg != "" && failed == 0 {
		b.WriteString("\n" + h.paint(red, safe(msg)) + "\n")
	}
	style := green
	if h.sum.Status != logbook.StatusOK {
		style = red
	}
	run := "run "
	if h.checking() {
		run = "simulation "
	}
	fmt.Fprintf(&b, "\n%s in %s\n", h.paint(style, run+h.sum.Status), seconds(time.Duration(h.sum.DurationMS)*time.Millisecond))
	return b.String()
}

// checking tells a simulation (sidera course simulate) from a run.
func (h *human) checking() bool { return h.sum.Mode == "check" }

// strs reads a list of strings, as emitted or read back.
func strs(v any) []string {
	var out []string
	switch x := v.(type) {
	case []string:
		return x
	case []any:
		for _, e := range x {
			out = append(out, fmt.Sprint(e))
		}
	}
	return out
}

func number(v any) (int64, bool) {
	n, err := strconv.ParseFloat(fmt.Sprint(v), 64)
	return int64(n), err == nil
}

// styles maps the styles a course names on a message to colours.
var styles = map[string]string{"ok": green, "warn": yellow, "error": red, "em": bold}

// The styles, as terminal sequences.
const (
	bold   = "1"
	dim    = "2"
	red    = "31"
	green  = "32"
	yellow = "33"
	cyan   = "36"
)

// paint puts s in a style of the terminal, or leaves it when there are no
// colours.
func (h *human) paint(style, s string) string {
	if !h.color || style == "" || s == "" {
		return s
	}
	return "\x1b[" + style + "m" + s + "\x1b[0m"
}

// safe shows control characters instead of sending them: the text comes from
// hosts and plugins, and a terminal obeys them.
func safe(s string) string { return Safe(s) }

// Safe is s for a terminal, with its control characters shown and not sent.
func Safe(s string) string {
	if strings.IndexFunc(s, hidden) < 0 {
		return s
	}
	var b strings.Builder
	for _, r := range s {
		if hidden(r) {
			q := strconv.QuoteRune(r)
			b.WriteString(q[1 : len(q)-1])
		} else {
			b.WriteRune(r)
		}
	}
	return b.String()
}

func hidden(r rune) bool { return r != '\n' && r != '\t' && r != ' ' && !unicode.IsPrint(r) }

func indent(s string) string {
	return "    " + strings.ReplaceAll(strings.TrimRight(s, "\n"), "\n", "\n    ") + "\n"
}
