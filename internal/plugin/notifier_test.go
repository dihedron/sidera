package plugin

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/dihedron/sidera/internal/lang"
	"github.com/dihedron/sidera/internal/secret"
	pluginv1 "github.com/dihedron/sidera/pkg/plugin/v1"
	"github.com/dihedron/sidera/pkg/sdk"
)

// notes is a notifier of the demo plugin, in a process of its own, and the
// file that it writes to.
type notes struct {
	*Notifier
	t    *testing.T
	file string
}

func newNotes(t *testing.T) *notes {
	t.Helper()
	o, exe := newProject(t)
	if err := Install(t.Context(), o, "demo", "1.2.3", exe); err != nil {
		t.Fatal(err)
	}
	h, err := Hash(exe)
	if err != nil {
		t.Fatal(err)
	}
	n, err := OpenNotifier(t.Context(), o.DataDir, Pin{Name: "demo", Version: "1.2.3", SHA256: map[string]string{Platform: h}})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(n.Close)
	return &notes{Notifier: n, t: t, file: filepath.Join(t.TempDir(), "notes")}
}

// with are the settings of a channel that does something.
func (n *notes) with(do string) *Settings {
	n.t.Helper()
	node, err := lang.ParseSettings("serve.yaml", fmt.Appendf(nil, "file: %q\ntoken: file:token\ndo: %s\n", n.file, do))
	if err != nil {
		n.t.Fatal(err)
	}
	s, err := n.Settings(n.t.Context(), "demo", node, "serve.yaml", "channels[0]", func(context.Context, secret.Ref) ([]byte, error) { return []byte("s3cr3t"), nil })
	if err != nil {
		n.t.Fatal(err)
	}
	return s
}

// lines are the notes, each with the process that wrote it.
func (n *notes) lines() []string {
	n.t.Helper()
	b, err := os.ReadFile(n.file)
	if err != nil {
		n.t.Fatal(err)
	}
	return strings.Split(strings.TrimSpace(string(b)), "\n")
}

func TestNotifier(t *testing.T) {
	n := newNotes(t)
	ctx := t.Context()
	want := func(do, kind, text string) {
		t.Helper()
		var e *sdk.Error
		err := n.Send(ctx, "demo", n.with(do), sdk.Notice{ID: do})
		if kind == "ok" {
			if err != nil {
				t.Errorf("%s: %v", do, err)
			}
			return
		}
		if !errors.As(err, &e) || e.Kind != kind || !strings.Contains(e.Message, text) {
			t.Errorf("%s: %v, want %q with %q", do, err, kind, text)
		}
	}
	want("send", "ok", "")
	want("refuse", "permission", "no to s3cr3t") // the caller redacts it
	want("send", "ok", "")
	l := n.lines()
	pid, rest, _ := strings.Cut(l[0], " ")
	if len(l) != 3 || rest != "s3cr3t send <nil>" || !strings.HasPrefix(l[2], pid+" ") {
		t.Fatalf("%q", l)
	}
	want("die", "", "Unavailable")
	want("send", "ok", "") // by another process
	if l = n.lines(); strings.HasPrefix(l[4], pid+" ") {
		t.Errorf("%q", l)
	}
	want("panic", "", "panic: boom")
	n.timeout = 300 * time.Millisecond
	began := time.Now()
	want("hang", "timeout", "")
	if took := time.Since(began); took > 5*time.Second {
		t.Errorf("it took %s", took)
	}
	n.timeout = noticeTimeout
	want("send", "ok", "")

	over, cancel := context.WithCancel(ctx)
	cancel()
	if err := n.Send(over, "demo", n.with("send"), sdk.Notice{}); !errors.Is(err, context.Canceled) {
		t.Errorf("a server that stops: %v", err)
	}
	n.Close()
	want("send", "", "the server stops")
}

// Notices that are sent at the same time as one that hangs fail with it at
// most once, and one new process serves all that follow.
func TestNotifierAtOnce(t *testing.T) {
	n := newNotes(t)
	n.timeout = time.Second
	hang, send := n.with("hang"), n.with("send")
	var wg sync.WaitGroup
	for i := range 6 {
		wg.Go(func() {
			s := send
			if i == 0 {
				s = hang
			}
			for range 5 {
				if n.Send(t.Context(), "demo", s, sdk.Notice{}) == nil || i == 0 {
					return
				}
			}
			t.Error("it is never sent")
		})
	}
	wg.Wait()
}

func TestNotifierSettings(t *testing.T) {
	n := newNotes(t)
	for text, want := range map[string]string{
		"token: file:t":                "file",
		"file: x\ntoken: file:t\nx: 1": "x",
		"file: x\ntoken: plain":        "token",
		"file: x\ntoken: file:broken":  "cannot be read",
		"file: [x]\ntoken: file:t":     "file",
	} {
		node, err := lang.ParseSettings("serve.yaml", []byte(text))
		if err != nil {
			t.Fatal(err)
		}
		_, err = n.Settings(t.Context(), "demo", node, "serve.yaml", "channels[2]", func(context.Context, secret.Ref) ([]byte, error) { return nil, errors.New("cannot be read") })
		if err == nil || !strings.Contains(err.Error(), "channels[2]") || !strings.Contains(err.Error(), want) {
			t.Errorf("%s: %v", text, err)
		}
	}
	if _, err := n.Settings(t.Context(), "teams", nil, "", "", nil); err == nil || !strings.Contains(err.Error(), `no channel of the kind "teams": it has demo`) {
		t.Errorf("%v", err)
	}
}

func TestOpenNotifierRefuses(t *testing.T) {
	o, exe := newProject(t)
	h, err := Hash(exe)
	if err != nil {
		t.Fatal(err)
	}
	pin := Pin{Name: "demo", Version: "1.2.3", SHA256: map[string]string{Platform: h}}
	if _, err := OpenNotifier(t.Context(), o.DataDir, pin); err == nil || !strings.Contains(err.Error(), "not installed") {
		t.Errorf("%v", err)
	}
	packages := t.TempDir()
	if err := FromPackage(o.DataDir, packages, pin); err != nil {
		t.Errorf("in neither place: %v", err)
	}
	file := Binary(packages, "demo", "1.2.3")
	if err := os.MkdirAll(filepath.Dir(file), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(file, []byte("another"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := FromPackage(o.DataDir, packages, pin); err == nil || !strings.Contains(err.Error(), "another binary") {
		t.Errorf("%v", err)
	}
	b, err := os.ReadFile(exe)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(file, b, 0o600); err != nil {
		t.Fatal(err)
	}
	for range 2 {
		if err := FromPackage(o.DataDir, packages, pin); err != nil {
			t.Fatal(err)
		}
	}
	n, err := OpenNotifier(t.Context(), o.DataDir, pin)
	if err != nil {
		t.Fatal(err)
	}
	n.Close()

	type settings struct {
		Name string `sidera:"name,required"`
	}
	p := &sdk.Plugin{Name: "needy", Version: "0.1.0", Sidera: "[0.1.0,)", Config: sdk.Settings[settings](func(context.Context, settings) error { return nil })}
	if _, err := EmbedNotifier(t.Context(), p); err == nil || !strings.Contains(err.Error(), "name") {
		t.Errorf("a plugin with a required setting of its own: %v", err)
	}
}

// Every field of a notice arrives.
func TestNoticeOnTheWire(t *testing.T) {
	at := time.Date(2027, 1, 4, 1, 41, 7, 5000, time.UTC)
	want := sdk.Notice{
		ID: "id", Event: "failed", At: at, Held: 3, Subject: "s", Text: "t", URL: "u", To: "a@example.org", Schedule: "nightly",
		Voyage: sdk.NoticeOf{ID: 1, Name: "v"}, Project: sdk.NoticeOf{ID: 2, Name: "p"},
		Run: &sdk.NoticeRun{ID: 9, Mode: "apply", State: "failed", AskedBy: "bob", Started: at.Add(-time.Hour), Ended: at},
	}
	var got sdk.Notice
	n, err := EmbedNotifier(t.Context(), &sdk.Plugin{Name: "echo", Version: "0.1.0", Sidera: "[0.1.0,)", Channels: []sdk.Channel{
		sdk.ChannelOf[none]{Kind: "echo", Send: func(_ context.Context, _ none, x sdk.Notice) error { got = x; return nil }},
	}})
	if err != nil {
		t.Fatal(err)
	}
	defer n.Close()
	for _, w := range []sdk.Notice{want, {}} {
		if err := n.Send(t.Context(), "echo", &Settings{}, w); err != nil || !reflect.DeepEqual(got, w) {
			t.Errorf("%v\n%+v\n%+v", err, got, w)
		}
	}
	bad := &pluginv1.SendRequest{Kind: "echo", Notice: &pluginv1.Notice{At: "yesterday"}}
	if _, err := pluginv1.NewNotifierClient(n.p.conn).Send(t.Context(), bad); err == nil {
		t.Error("a time that is none")
	}
	if err := n.Send(t.Context(), "other", &Settings{}, want); err == nil || !strings.Contains(err.Error(), "no channel of the kind") {
		t.Errorf("%v", err)
	}
}
