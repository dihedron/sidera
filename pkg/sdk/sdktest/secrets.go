package sdktest

import (
	"bytes"
	"encoding/json"
	"fmt"
	"strings"
	"sync"
	"testing"

	"github.com/dihedron/sidera/internal/config"
	"github.com/dihedron/sidera/internal/event"
	"github.com/dihedron/sidera/internal/plugin"
	"github.com/dihedron/sidera/internal/redact"
	"github.com/dihedron/sidera/internal/secret"
	"github.com/dihedron/sidera/pkg/sdk"
)

// SecretCase is one reference for SecretSource: its value, or the text an
// error must hold.
type SecretCase struct {
	Ref     string // such as "vault:kv/db#password"
	Want    string // the value; with WantErr empty too, any value but ""
	WantErr string // set instead of Want for a reference that fails
}

// SecretSource checks a secret source (.specs/sidera-secret-sources.md §4)
// through the engine: each case gives its value or its error; no value
// shows in an error or an event of the plugin; and the leases the
// cases gave can be released twice. The plugin's settings come from the
// sidera.yaml of the project at root, as in a run; "" gives none.
func SecretSource(t testing.TB, p *sdk.Plugin, root string, cases []SecretCase) {
	t.Helper()
	ev := &events{}
	red := redact.New()
	o := plugin.Options{Events: event.NewBus("20261225T000000Z-sdktest", red, nil, ev), RunID: "20261225T000000Z-sdktest"}
	if root != "" {
		cfg, err := config.Load(root)
		if err != nil {
			t.Fatal(err)
		}
		o.Root, o.Config = root, cfg
		o.Secret = (&secret.Run{Builtin: secret.Resolver{Root: root, Token: cfg.Identity.Source()}, Protect: red.Add}).Settings
	}
	set, err := plugin.Embed(t.Context(), p, o)
	if err != nil {
		t.Fatal(err)
	}
	defer set.Close()
	var values []string
	for _, c := range cases {
		if c.Want != "" {
			values = append(values, c.Want)
		}
	}
	leaks := func(where, text string) {
		for _, v := range values {
			if strings.Contains(text, v) {
				t.Errorf("%s holds a value: %s", where, text)
			}
		}
	}
	leases := map[string][]string{}
	for _, c := range cases {
		r, err := secret.Parse(c.Ref)
		if err != nil {
			t.Errorf("%s: %v", c.Ref, err)
			continue
		}
		v, lease, err := set.ResolveSecret(t.Context(), r)
		switch {
		case c.WantErr != "":
			if err == nil || !strings.Contains(err.Error(), c.WantErr) {
				t.Errorf("%s: err = %v, want %q", c.Ref, err, c.WantErr)
			}
		case err != nil:
			t.Errorf("%s: %v", c.Ref, err)
		case c.Want == "" && len(v) == 0:
			t.Errorf("%s: an empty value", c.Ref)
		case c.Want != "" && !bytes.Equal(v, []byte(c.Want)):
			t.Errorf("%s: got %d bytes, not the %d of the value", c.Ref, len(v), len(c.Want))
		}
		// shortcut: values the case did not name are watched from here on,
		// and only from 6 bytes, so that a short one does not match by chance
		if err == nil && c.Want == "" && len(v) >= 6 {
			values = append(values, string(v))
		}
		if err != nil {
			leaks(c.Ref+": the error", err.Error())
		}
		if lease != "" {
			leases[r.Backend] = append(leases[r.Backend], lease)
		}
	}
	set.ReleaseSecrets(leases)
	set.ReleaseSecrets(leases) // a lease released before is no error
	text := ev.text()
	if strings.Contains(text, "not released") {
		t.Errorf("release: %s", text)
	}
	leaks("an event of the plugin", text)
}

type events struct {
	mu  sync.Mutex
	got []event.Event
}

// Write keeps the event.
func (e *events) Write(x event.Event) error {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.got = append(e.got, x)
	return nil
}

func (e *events) Close() error { return nil }

// text is all the events as JSON, to look for a secret in.
func (e *events) text() string {
	e.mu.Lock()
	defer e.mu.Unlock()
	b, _ := json.Marshal(e.got)
	return string(b)
}

// requests are the requests that the plugin reported, each as JSON.
func (e *events) requests() (out []string) {
	e.mu.Lock()
	defer e.mu.Unlock()
	for _, x := range e.got {
		if x.Type == event.Request {
			b, _ := json.Marshal(x.Attrs)
			out = append(out, string(b))
		}
	}
	return out
}

// leak is an error if a request that the plugin reported has one of the secrets.
func (e *events) leak(secrets []string) error {
	e.mu.Lock()
	defer e.mu.Unlock()
	for _, x := range e.got {
		if x.Type != event.Request {
			continue
		}
		text := fmt.Sprint(x.Attrs)
		for _, s := range secrets {
			quoted, _ := json.Marshal(s) // as it is inside the JSON of a body
			if s != "" && (strings.Contains(text, s) || strings.Contains(text, strings.Trim(string(quoted), `"`))) {
				return fmt.Errorf("the plugin reports the request %q with a secret that it was given: add the name of its field to SecretFields", x.Attrs["title"])
			}
		}
	}
	return nil
}
