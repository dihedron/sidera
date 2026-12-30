package api

import (
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
	"time"

	yaml "go.yaml.in/yaml/v3"

	"github.com/dihedron/sidera/internal/serve/notice"
	"github.com/dihedron/sidera/internal/serve/store"
)

// What a webhook gets is what the document says.
func TestNotice(t *testing.T) {
	var got []byte
	receiver := httptest.NewTLSServer(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) { got, _ = io.ReadAll(r.Body) }))
	defer receiver.Close()
	ca := filepath.Join(t.TempDir(), "ca.pem")
	if err := os.WriteFile(ca, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: receiver.Certificate().Raw}), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("NOTICE_SECRET", base64.StdEncoding.EncodeToString(make([]byte, 32)))
	var settings yaml.Node
	if err := yaml.Unmarshal(fmt.Appendf(nil, "{url: %q, secret: 'env:NOTICE_SECRET', ca: %q}", receiver.URL, ca), &settings); err != nil {
		t.Fatal(err)
	}
	c, err := notice.Open(t.Context(), notice.Options{
		Channels: []notice.Config{{Name: "tickets", Kind: "webhook", Settings: settings.Content[0], At: "channels[0]"}},
		File:     "serve.yaml", BaseURL: "https://sidera.example.org", Log: slog.New(slog.DiscardHandler),
	})
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	d, now := document(t), time.Now()
	events := []string{store.EventTest}
	for _, e := range store.NoticeEvents {
		events = append(events, e.Name)
	}
	for _, event := range events {
		full := store.Notice{Key: "k", At: now, Event: event, Channel: "tickets", VoyageID: 3, Voyage: "deploy", ProjectID: 1, Project: "ops", Schedule: "nightly", Zone: "UTC", Held: 2,
			Run: 7, State: store.Failed, Mode: store.Apply, AskedBy: "admin", Started: &now, Ended: &now}
		for _, n := range []store.Notice{full, {Key: "k", At: now, Event: event, Channel: "tickets"}} {
			if why, err := c.Send(t.Context(), &n); err != nil {
				t.Fatalf("%s: %s: %v", event, why, err)
			}
			var v any
			if err := json.Unmarshal(got, &v); err != nil {
				t.Fatal(err)
			}
			for _, wrong := range check(d, at(d, d, "components", "schemas", "Notice"), v, event) {
				t.Errorf("%s\n%s", wrong, got)
			}
		}
	}
	// as many as the document names
	if named := at(d, d, "components", "schemas", "Notice", "properties", "event", "enum").([]any); len(named) != len(events) {
		t.Errorf("%q, and the document has %q", events, named)
	}
}
