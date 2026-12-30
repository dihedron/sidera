package sdktest

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/dihedron/sidera/internal/lang"
	"github.com/dihedron/sidera/internal/plugin"
	"github.com/dihedron/sidera/internal/secret"
	"github.com/dihedron/sidera/pkg/sdk"
)

// channelTimeout is what a notice of the harness may take: less than the ten
// seconds of a server, so that a test of a server that hangs is quick.
const channelTimeout = 2 * time.Second

// hostile are names made to break the format of a message: an address of
// everybody, markup of chat systems and of HTML, quotes, the end of a line of an
// e-mail in some notations, marks that turn the text around.
var hostile = []string{
	"<!channel>", "@all & <b>bold</b>", `"}],"text":"x`, "[click](https://evil.example)", "```*_~`", "%0d%0aBcc: x@evil.example", "\u202egnp.exe", "日本 é", "'; -- $(id) ${HOME}",
}

// Channel checks a kind of channel for the notices of "sidera serve"
// (.specs/sidera-serve-notices.md §4) through the engine. It sends every kind of
// notice, one of them twice, and some whose names are made to break the format,
// and all have to be sent. settings are YAML, as under settings in the
// configuration of a server, with the secrets as references to env: or file:.
// sent is called after each notice that was sent, to look at what arrived at the
// server that the test made.
func Channel(t testing.TB, p *sdk.Plugin, kind, settings string, sent func(n sdk.Notice)) {
	t.Helper()
	c := newChannel(t, p, kind, settings)
	defer c.Close()
	for _, n := range Notices() {
		if err := c.send(t.Context(), n); err != nil {
			t.Errorf("%s (voyage %q): %v", n.Event, n.Voyage.Name, err)
			continue
		}
		sent(n)
	}
}

// ChannelFails checks that a notice is not sent, with an error of the kind want:
// "timeout" for a server that does not answer. The error has to say something,
// and none of the secrets of the settings.
func ChannelFails(t testing.TB, p *sdk.Plugin, kind, settings, want string) {
	t.Helper()
	c := newChannel(t, p, kind, settings)
	defer c.Close()
	err := c.send(t.Context(), Notices()[0])
	var e *sdk.Error
	if !errors.As(err, &e) || e.Kind != want || e.Message == "" {
		t.Errorf("err = %v, want one of the kind %q", err, want)
		return
	}
	for at, v := range c.settings.Secrets {
		if len(v) > 0 && strings.Contains(e.Message, string(v)) {
			t.Errorf("the error holds the secret %s", at) // and is not shown here
		}
	}
}

// Notices are those that Channel sends.
func Notices() []sdk.Notice {
	at := time.Date(2027, 1, 4, 1, 41, 7, 0, time.UTC)
	full := func(id, event, name string) sdk.Notice {
		return sdk.Notice{
			ID: id, Event: event, At: at, Held: 2, Subject: "[sidera] " + name + " " + event, Text: "The voyage " + name + ": " + event + ".\n\nAsked by   " + name + "\n\nhttps://sidera.example.org/runs/1482\n",
			URL: "https://sidera.example.org/runs/1482", Voyage: sdk.NoticeOf{ID: 12, Name: name}, Project: sdk.NoticeOf{ID: 3, Name: "backups"}, Schedule: "nightly",
			Run: &sdk.NoticeRun{ID: 1482, Mode: "apply", State: "failed", AskedBy: name, Started: at.Add(-11 * time.Minute), Ended: at},
		}
	}
	var out []sdk.Notice
	for _, event := range []string{"failed", "stopped", "waiting", "recovered", "drift", "succeeded"} {
		out = append(out, full("n-"+event, event, "nightly-backup"))
	}
	out = append(out, out[0]) // again, with the same ID
	left := full("n-left-out", "left out", "nightly-backup")
	left.Run = nil
	commit := sdk.Notice{ID: "n-commit", Event: "commit", At: at, Subject: "[sidera] backups has a new commit", Text: "A new commit of the project backups waits for approval.\n", URL: "https://sidera.example.org/projects/3", Project: sdk.NoticeOf{ID: 3, Name: "backups"}}
	out = append(out, left, commit, sdk.Notice{ID: "n-test", Event: "test", At: at, Subject: "[sidera] a test", Text: "This is a test.\n", URL: "https://sidera.example.org/notices"})
	for _, name := range hostile {
		out = append(out, full("n-hostile", "failed", name))
	}
	return out
}

type channel struct {
	*plugin.Notifier
	kind     string
	settings *plugin.Settings
}

// newChannel runs the plugin in memory, and reads the settings of a channel.
func newChannel(t testing.TB, p *sdk.Plugin, kind, settings string) *channel {
	t.Helper()
	n, err := plugin.EmbedNotifier(t.Context(), p)
	if err != nil {
		t.Fatal(err)
	}
	node, err := lang.ParseSettings("settings", []byte(settings))
	if err != nil {
		t.Fatal(err)
	}
	s, err := n.Settings(t.Context(), kind, node, "settings", "settings", secret.Resolver{}.Resolve)
	if err != nil {
		t.Fatal(err)
	}
	return &channel{Notifier: n, kind: kind, settings: s}
}

func (c *channel) send(ctx context.Context, n sdk.Notice) error {
	ctx, cancel := context.WithTimeout(ctx, channelTimeout)
	defer cancel()
	return c.Send(ctx, c.kind, c.settings, n)
}
