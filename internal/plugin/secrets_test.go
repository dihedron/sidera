package plugin

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"testing"

	"github.com/dihedron/sidera/internal/event"
	"github.com/dihedron/sidera/internal/redact"
	"github.com/dihedron/sidera/internal/secret"
	pluginv1 "github.com/dihedron/sidera/pkg/plugin/v1"
	"github.com/dihedron/sidera/pkg/sdk"
)

// toySource serves "toy": the value of x is v-x, its lease l-x; "deny"
// fails with permission, and "big" is too big.
type toySource struct {
	mu       sync.Mutex
	released []string
	closed   bool
}

func (s *toySource) Close(context.Context) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.closed = true
	return nil
}

func (*toySource) Backends() []string { return []string{"toy"} }

func (*toySource) Resolve(_ context.Context, _, location string) ([]byte, string, error) {
	switch location {
	case "deny":
		return nil, "", sdk.Errorf("permission", "no access to %s", location)
	case "big":
		return make([]byte, sdk.MaxSecret+1), "", nil
	}
	return []byte("v-" + location), "l-" + location, nil
}

func (s *toySource) Release(_ context.Context, leases []string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.released = append(s.released, leases...)
	return nil
}

func TestSecretSource(t *testing.T) {
	src := &toySource{}
	out := &sink{}
	bus := event.NewBus("20261219T080000Z-000000", redact.New(), nil, out)
	set, err := Embed(t.Context(), &sdk.Plugin{Name: "toyplugin", Version: "0.1.0", Sidera: "[0.1.0,)", Secrets: src}, Options{Events: bus})
	if err != nil {
		t.Fatal(err)
	}
	defer set.Close()
	if got := set.SecretBackends(); got["toy"] != "toyplugin" {
		t.Fatalf("backends %v", got)
	}
	ctx := t.Context()
	ref := func(s string) secret.Ref { r, _ := secret.Parse(s); return r }
	v, lease, err := set.ResolveSecret(ctx, ref("toy:a"))
	if err != nil || string(v) != "v-a" || lease != "l-a" {
		t.Fatalf("toy:a = %q, %q, %v", v, lease, err)
	}
	for r, want := range map[string]string{
		"toy:deny":  "plugin toyplugin: permission: no access to deny",
		"toy:big":   "plugin toyplugin: invalid_argument: the value is larger than 65536 bytes",
		"vault:x/y": `no plugin in sidera.lock resolves "vault"; install one that does, such as sidera-vault-plugin`,
	} {
		if _, _, err := set.ResolveSecret(ctx, ref(r)); err == nil || err.Error() != want {
			t.Errorf("%s: %v, want %q", r, err, want)
		}
	}
	// the SDK refuses a backend the plugin does not serve
	_, err = pluginv1.NewSecretSourceClient(set.sourceOf("toy").conn).Resolve(ctx, &pluginv1.ResolveRequest{Backend: "nope", Location: "x"})
	var e *sdk.Error
	if !errors.As(sdk.FromStatus(err), &e) || e.Kind != "invalid_argument" {
		t.Errorf("backend nope: %v", err)
	}
	set.ReleaseSecrets(map[string][]string{"toy": {"l-a", "l-b"}, "gone": {"l-c"}})
	if strings.Join(src.released, ",") != "l-a,l-b" {
		t.Fatalf("released %v", src.released)
	}
	set.Close()
	if !src.closed {
		t.Error("Close was not called at shutdown")
	}
	if w := out.text(); !strings.Contains(w, `secret backend gone: 1 leases not released: no plugin serves it`) {
		t.Fatalf("events %s", w)
	}
}

// A plugin that names a bad backend does not start.
func TestSecretSourceBackends(t *testing.T) {
	for _, b := range [][]string{{"env"}, {"Toy"}, {}, {"a", "a"}} {
		bad := &badBackends{names: b}
		if _, err := Embed(t.Context(), &sdk.Plugin{Name: "bad", Version: "0.1.0", Sidera: "[0.1.0,)", Secrets: bad}, Options{}); err == nil {
			t.Errorf("backends %q accepted", b)
		}
	}
}

type badBackends struct {
	toySource
	names []string
}

func (b *badBackends) Backends() []string { return b.names }

// toySigner signs for "toy", and answers with what it was asked for.
type toySigner struct{ closed bool }

func (*toySigner) Backends() []string { return []string{"toy"} }

func (*toySigner) Sign(_ context.Context, r sdk.CertificateRequest) (string, error) {
	switch r.Location {
	case "deny":
		return "", sdk.Errorf("permission", "not you")
	case "panic":
		panic("lost")
	}
	return fmt.Sprintf("%s %s for %s, %s, %q of %s", r.Location, r.PublicKey, r.Principal, r.TTL, r.KeyID, r.RunID), nil
}

func (s *toySigner) Close(context.Context) error { s.closed = true; return nil }

func TestCertificateSource(t *testing.T) {
	src := &toySigner{}
	p := &sdk.Plugin{Name: "toyplugin", Version: "0.1.0", Sidera: "[0.1.0,)", Certificates: src}
	set, err := Embed(t.Context(), p, Options{RunID: "run-1"})
	if err != nil {
		t.Fatal(err)
	}
	defer set.Close()
	ask := func(backend, location string) (string, error) {
		return set.Sign(t.Context(), &pluginv1.SignRequest{Backend: backend, Location: location, PublicKey: "KEY", Principal: "u", TtlSeconds: 90, KeyId: "sidera run-1"})
	}
	if got, err := ask("toy", "ssh/sign/x"); err != nil || got != `ssh/sign/x KEY for u, 1m30s, "sidera run-1" of run-1` {
		t.Errorf("%q, %v", got, err)
	}
	for at, want := range map[[2]string]string{
		{"toy", "deny"}:  "plugin toyplugin: permission: not you",
		{"toy", "panic"}: "panic: lost",
		{"vault", "x"}:   `no plugin in sidera.lock signs SSH certificates for "vault"; install one that does, such as sidera-vault-plugin`,
	} {
		if _, err := ask(at[0], at[1]); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%v: %v, want %q", at, err, want)
		}
	}
	// the SDK refuses a backend the plugin does not serve
	_, err = pluginv1.NewCertificateSourceClient(set.named("toyplugin").conn).Sign(t.Context(), &pluginv1.SignRequest{Backend: "nope"})
	if err := sdk.FromStatus(err); err == nil || !strings.Contains(err.Error(), "signs no certificates") {
		t.Errorf("backend nope: %v", err)
	}
	set.Close()
	if !src.closed {
		t.Error("Close was not called at shutdown")
	}
	// a plugin of secrets only, such as an older one
	old, err := Embed(t.Context(), &sdk.Plugin{Name: "toyplugin", Version: "0.1.0", Sidera: "[0.1.0,)", Secrets: &toySource{}}, Options{})
	if err != nil {
		t.Fatal(err)
	}
	defer old.Close()
	if err := old.CheckSigner("toy"); err == nil || !strings.Contains(err.Error(), "signs no SSH certificates") {
		t.Errorf("%v", err)
	}
}
