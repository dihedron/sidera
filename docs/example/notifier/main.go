// Command sidera-ntfy is the plugin of the chapter Sending notices of the
// sidera Manual: a kind of channel, ntfy, that sends the notices of "sidera
// serve" to phones through a server of ntfy (https://ntfy.sh).
package main

// tag::code[]
import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"

	"github.com/dihedron/sidera/pkg/sdk"
)

// settings are what the configuration of the server has under settings.
type settings struct {
	Server string     `sidera:"server,required" doc:"the address of the ntfy server, such as https://ntfy.example.org"`
	Topic  string     `sidera:"topic,required" doc:"the topic that people subscribe to"`
	Token  sdk.Secret `sidera:"token,required" doc:"an access token that may write to the topic"`
}

// client follows no redirect: the token is for this server only.
var client = &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}

// send sends one notice, once. What somebody has to look at makes a sound.
func send(ctx context.Context, s settings, n sdk.Notice) error {
	priority := 3
	switch n.Event {
	case "failed", "stopped", "waiting":
		priority = 4
	}
	body, err := json.Marshal(map[string]any{
		"topic": s.Topic, "title": n.Subject, "message": n.Text, "click": n.URL, "priority": priority,
	})
	if err != nil {
		return err
	}
	q, err := http.NewRequestWithContext(ctx, http.MethodPost, s.Server, bytes.NewReader(body))
	if err != nil {
		return sdk.Errorf("invalid_argument", "server: want an address such as https://ntfy.example.org")
	}
	q.Header.Set("Authorization", "Bearer "+string(s.Token))
	r, err := client.Do(q)
	if err != nil {
		return sdk.Errorf("unavailable", "%v", err)
	}
	defer func() { _ = r.Body.Close() }()
	switch {
	case r.StatusCode < 300:
		return nil
	case r.StatusCode == http.StatusUnauthorized || r.StatusCode == http.StatusForbidden:
		return sdk.Errorf("permission", "ntfy answers %s", r.Status)
	case r.StatusCode == http.StatusTooManyRequests || r.StatusCode >= 500:
		return sdk.Errorf("unavailable", "ntfy answers %s", r.Status)
	}
	return sdk.Errorf("invalid_argument", "ntfy answers %s", r.Status)
}

// plugin is what the binary exports.
func plugin() *sdk.Plugin {
	return &sdk.Plugin{
		Name: "ntfy", Version: "1.0.0", Sidera: "[0.25.0,)", Doc: "Sends the notices of sidera serve through ntfy",
		Channels: []sdk.Channel{sdk.ChannelOf[settings]{Kind: "ntfy", Doc: "Phones and desktops, through ntfy", Send: send}},
	}
}

func main() { sdk.Serve(plugin()) }

// end::code[]
