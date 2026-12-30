package sdk

import (
	"context"
	"strings"
	"testing"
)

func TestChannels(t *testing.T) {
	type in struct {
		Room string `sidera:"room,required" doc:"where to"`
	}
	type untagged struct{ Room string }
	send := func(context.Context, in, Notice) error { return nil }
	for want, channels := range map[string][]Channel{
		"":              {ChannelOf[in]{Kind: "a", Send: send}, ChannelOf[in]{Kind: "b-2", Doc: "x", Send: send}},
		"invalid kind":  {ChannelOf[in]{Kind: "Teams", Send: send}},
		"no Send":       {ChannelOf[in]{Kind: "a"}},
		"there twice":   {ChannelOf[in]{Kind: "a", Send: send}, ChannelOf[in]{Kind: "a", Send: send}},
		"no sidera tag": {ChannelOf[untagged]{Kind: "a", Send: func(context.Context, untagged, Notice) error { return nil }}},
	} {
		pr, err := newProvider(&Plugin{Name: "p", Version: "0.1.0", Sidera: "[0.1.0,)", Channels: channels})
		if want != "" {
			if err == nil || !strings.Contains(err.Error(), want) {
				t.Errorf("%v, want %q", err, want)
			}
			continue
		}
		if err != nil {
			t.Fatal(err)
		}
		c := pr.manifest.GetChannels()
		if len(c) != 2 || c[1].GetKind() != "b-2" || c[1].GetDoc() != "x" || c[0].GetSettings().GetFields()[0].GetDoc() != "where to" {
			t.Errorf("%v", c)
		}
	}
}
