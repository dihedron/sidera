package course

import (
	"bytes"
	"encoding/base64"
	"errors"
	"io"
	"strings"
	"testing"

	"github.com/dihedron/sidera/internal/durability/dbos"
	"github.com/dihedron/sidera/internal/durability/dbos/dbostest"
	"github.com/dihedron/sidera/internal/exitcode"
	"github.com/dihedron/sidera/pkg/engine"
)

// asking is a project whose course asks; with a database, if it is to have one.
func asking(t *testing.T, database bool) (dir string, out *bytes.Buffer) {
	t.Helper()
	f := files()
	f["main.star"] = testFile("ask.star")
	if database {
		t.Setenv("SIDERA_TEST_KEY", base64.StdEncoding.EncodeToString(bytes.Repeat([]byte{7}, dbos.KeySize)))
		f["sidera.yaml"] = "state:\n  url: " + dbostest.Shared(t).URL() + "\n  key: env:SIDERA_TEST_KEY\n"
	}
	dir = projectOf(t, f)
	t.Chdir(dir)
	return dir, capture(t)
}

// sits puts a person at the terminal, who types what is given, and returns
// what they see.
func sits(t *testing.T, types string) *bytes.Buffer {
	t.Helper()
	var sees bytes.Buffer
	in, to, was := Stdin, Stderr, interactive
	Stdin, Stderr, interactive = strings.NewReader(types), &sees, func() bool { return true }
	t.Cleanup(func() { Stdin, Stderr, interactive = in, to, was })
	return &sees
}

func code(err error) int {
	if e := (*exitcode.Error)(nil); errors.As(err, &e) {
		return e.Code
	}
	return exitcode.OK
}

func TestAskOnTerminal(t *testing.T) {
	for name, c := range map[string]struct {
		types, entry, want string
		code               int
	}{
		"yes":             {"y\nlooks good\n", "main", " says looks good", exitcode.OK},
		"yes in full":     {"YES\n\n", "main", " says ", exitcode.OK},
		"no":              {"n\nnot today\n", "main", "not today", exitcode.Failed},
		"anything else":   {"\n\n", "main", "refused by", exitcode.Failed},
		"nobody is there": {"", "main", "nobody can answer now", exitcode.Failed},
		"second person":   {"y\n\n", "second", "a second person", exitcode.Failed},
	} {
		t.Run(name, func(t *testing.T) {
			dir, out := asking(t, false)
			sees := sits(t, c.types)
			err := newRun(dir, "main.star:"+c.entry).Execute(nil)
			if code(err) != c.code || !strings.Contains(out.String(), c.want) {
				t.Errorf("%v\n%s", err, out)
			}
			if c.entry == "main" && !strings.Contains(sees.String(), "Upgrade\n\\x1b[31mthe rest?") || strings.Contains(sees.String(), "\x1b") {
				t.Errorf("the person sees %q", sees)
			}
		})
	}
}

// Without a terminal, a recorded run ends and says how to go on.
func TestAskLater(t *testing.T) {
	dir, out := asking(t, true)
	wait := func() string {
		t.Helper()
		out.Reset()
		err := newRun(dir, "main.star").Execute(nil)
		if code(err) != exitcode.Aborted || strings.Contains(err.Error(), "\x1b") {
			t.Fatalf("the run that waits: %v", err)
		}
		_, id, _ := strings.Cut(err.Error(), "sidera course resume ")
		id, how, _ := strings.Cut(id, " ")
		if !strings.Contains(err.Error(), "the rest?") || !strings.Contains(how, "--approve (or --refuse)") {
			t.Fatalf("the run that waits: %v", err)
		}
		return id
	}
	answer := func(id string, c Resume) error {
		c.Dir, c.Output, c.Args.RunID = dir+"/.sidera/runs", "json", id
		return c.Execute(nil)
	}
	id := wait()
	for name, c := range map[string]Resume{"both": {Approve: true, Refuse: true}, "a comment alone": {Comment: "x"}} {
		if err := answer(id, c); code(err) != exitcode.Usage {
			t.Errorf("%s: %v", name, err)
		}
	}
	if err := answer(id, Resume{}); code(err) != exitcode.Aborted || !strings.Contains(err.Error(), "--approve") {
		t.Errorf("without an answer: %v", err)
	}
	if err := answer(id, Resume{Approve: true, Comment: "go"}); err != nil || !strings.Contains(out.String(), whoami()+" says go") {
		t.Errorf("yes: %v\n%s", err, out)
	}
	if err := answer(wait(), Resume{Refuse: true, Comment: "not now"}); code(err) != exitcode.Failed || !strings.Contains(err.Error(), "not now") {
		t.Errorf("no: %v", err)
	}
	// a person who resumes it at a terminal is asked there
	id = wait()
	sits(t, "y\nhere\n")
	if err := answer(id, Resume{}); err != nil || !strings.Contains(out.String(), " says here") {
		t.Errorf("at the terminal: %v\n%s", err, out)
	}
}

// A question is asked once it is shown, also after one that was answered
// without the terminal.
func TestAskerInOrder(t *testing.T) {
	r, w := io.Pipe()
	sees := sits(t, "")
	Stdin = r
	a := newAsker(nullSink{})
	_ = a.Events(t.Context(), engine.Event{Type: engine.OpStart, Attrs: map[string]any{"question": "main:1"}})
	_ = a.Events(t.Context(), engine.Event{Type: engine.OpStart, Attrs: map[string]any{"question": "main:3"}})
	go func() { _, _ = io.WriteString(w, "y\n\n"); _ = w.Close() }()
	if got, err := a.Approve(t.Context(), engine.Question{Step: "main:3", Message: "now?"}); err != nil || !got.Yes {
		t.Errorf("%+v, %v; sees %q", got, err, sees)
	}
}

type nullSink struct{}

func (nullSink) Write(engine.Event) error { return nil }
func (nullSink) Close() error             { return nil }
