package sdktest

import (
	"context"
	"strings"
	"testing"

	"github.com/dihedron/sidera/pkg/sdk"
)

type chatSettings struct {
	Room  string     `sidera:"room,required"`
	Token sdk.Secret `sidera:"token,required"`
}

func chat(send func(ctx context.Context, s chatSettings, n sdk.Notice) error) *sdk.Plugin {
	return &sdk.Plugin{Name: "chat", Version: "0.1.0", Sidera: "[0.0.0,)", Channels: []sdk.Channel{sdk.ChannelOf[chatSettings]{Kind: "chat", Send: send}}}
}

const chatYAML = "room: ops\ntoken: env:CHAT_TOKEN\n"

func TestChannel(t *testing.T) {
	t.Setenv("CHAT_TOKEN", "t0k3n-of-chat")
	var got []sdk.Notice
	p := chat(func(_ context.Context, s chatSettings, n sdk.Notice) error {
		if s.Room != "ops" || string(s.Token) != "t0k3n-of-chat" {
			t.Errorf("%+v", s)
		}
		got = append(got, n)
		return nil
	})
	events, twice := map[string]bool{}, map[string]int{}
	Channel(t, p, "chat", chatYAML, func(n sdk.Notice) {
		if last := got[len(got)-1]; last.ID != n.ID || last.Voyage != n.Voyage || last.Text != n.Text || !last.At.Equal(n.At) || (last.Run == nil) != (n.Run == nil) {
			t.Errorf("%+v, want %+v", last, n)
		}
		events[n.Event] = true
		twice[n.ID]++
	})
	if len(events) != 9 || twice["n-failed"] != 2 {
		t.Errorf("%v %v", events, twice)
	}

	r := &recorder{TB: t}
	Channel(r, chat(func(_ context.Context, _ chatSettings, n sdk.Notice) error {
		if n.Voyage.Name == "<!channel>" {
			return sdk.Errorf("invalid_argument", "a strange name")
		}
		return nil
	}), "chat", chatYAML, func(sdk.Notice) {})
	if len(r.errs) != 1 || !strings.Contains(r.errs[0], "<!channel>") {
		t.Errorf("%q", r.errs)
	}
}

func TestChannelFails(t *testing.T) {
	t.Setenv("CHAT_TOKEN", "t0k3n-of-chat")
	fails := func(err error) *sdk.Plugin {
		return chat(func(context.Context, chatSettings, sdk.Notice) error { return err })
	}
	ChannelFails(t, fails(sdk.Errorf("permission", "no")), "chat", chatYAML, "permission")
	ChannelFails(t, chat(func(ctx context.Context, _ chatSettings, _ sdk.Notice) error { <-ctx.Done(); return ctx.Err() }), "chat", chatYAML, "timeout")
	for want, err := range map[string]error{
		"want one of the kind":        sdk.Errorf("unavailable", "busy"),
		"err = <nil>":                 nil,
		"the error holds the secret ": sdk.Errorf("permission", "no to t0k3n-of-chat"),
	} {
		r := &recorder{TB: t}
		ChannelFails(r, fails(err), "chat", chatYAML, "permission")
		if len(r.errs) != 1 || !strings.Contains(r.errs[0], want) || strings.Contains(r.errs[0], "t0k3n") {
			t.Errorf("%q, want %q", r.errs, want)
		}
	}
}
