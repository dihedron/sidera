package remote

import (
	"bytes"
	"context"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"

	"golang.org/x/crypto/ssh"

	"github.com/dihedron/sidera/internal/event"
	"github.com/dihedron/sidera/internal/fleet"
	"github.com/dihedron/sidera/internal/lang"
	"github.com/dihedron/sidera/internal/secret"
)

// connections keeps the events of connections, whole.
type connections struct {
	mu  sync.Mutex
	all []map[string]any
}

func (c *connections) Emit(_ string, typ event.Type, attrs map[string]any) error {
	if typ == event.HostConnect {
		c.mu.Lock()
		defer c.mu.Unlock()
		c.all = append(c.all, maps.Clone(attrs))
	}
	return nil
}

// take gives the events since the last call.
func (c *connections) take() []map[string]any {
	c.mu.Lock()
	defer c.mu.Unlock()
	all := c.all
	c.all = nil
	return all
}

func (s *server) only(kex ...string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.kex, s.auths = kex, 0
}

func (s *server) tries() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.auths
}

func TestExchanges(t *testing.T) {
	all, required := exchanges(false), exchanges(true)
	if all[0] != ssh.KeyExchangeMLKEM768X25519 || !slices.Contains(all, ssh.KeyExchangeCurve25519) {
		t.Errorf("offered: %v", all)
	}
	for _, k := range ssh.InsecureAlgorithms().KeyExchanges {
		if slices.Contains(all, k) {
			t.Errorf("%s is offered", k)
		}
	}
	if !slices.Equal(required, []string{ssh.KeyExchangeMLKEM768X25519}) {
		t.Errorf("required: %v", required)
	}
	// one that the library adds is put in one of the two lists, by a person
	classical := []string{
		ssh.KeyExchangeCurve25519, "curve25519-sha256@libssh.org", ssh.KeyExchangeECDHP256, ssh.KeyExchangeECDHP384, ssh.KeyExchangeECDHP521,
		ssh.KeyExchangeDH14SHA256, ssh.KeyExchangeDH16SHA512, ssh.KeyExchangeDHGEXSHA256,
	}
	for _, k := range slices.Concat(all, ssh.SupportedAlgorithms().KeyExchanges) {
		if slices.Contains(postQuantum, k) == slices.Contains(classical, k) {
			t.Errorf("%s: post-quantum or classical?", k)
		}
	}
}

func TestPostQuantum(t *testing.T) {
	b := newBed(t)
	for name, c := range map[string]struct {
		has     []string // of the server; none: all
		require bool
		want    string // the exchange; empty: refused
		says    string
	}{
		"both have it":           {nil, false, ssh.KeyExchangeMLKEM768X25519, ""},
		"both have it, required": {nil, true, ssh.KeyExchangeMLKEM768X25519, ""},
		"classical":              {[]string{ssh.KeyExchangeCurve25519}, false, ssh.KeyExchangeCurve25519, ""},
		"classical, required":    {[]string{ssh.KeyExchangeCurve25519}, true, "", "no post-quantum key exchange"},
		"SHA-1":                  {[]string{ssh.InsecureKeyExchangeDH14SHA1}, false, "", "no common algorithm"},
	} {
		t.Run(name, func(t *testing.T) {
			b.only(c.has...)
			ev := &connections{}
			p, _ := b.pool(t, func(o *Options) { o.PostQuantum, o.Events = c.require, ev })
			_, err := run(p, b.host(), "true")
			got := ev.take()
			if c.want == "" {
				if kindOf(err) != KindUnreachable || !strings.Contains(err.Error(), c.says) || len(got) != 0 || b.tries() != 0 {
					t.Errorf("%v, %v, %d logins tried", err, got, b.tries())
				}
				return
			}
			if err != nil || len(got) != 1 {
				t.Fatalf("%v, %v", err, got)
			}
			want := map[string]any{"host": "h", "key_exchange": c.want, "host_key": ssh.KeyAlgoED25519, "post_quantum": c.want == ssh.KeyExchangeMLKEM768X25519}
			if !maps.Equal(got[0], want) {
				t.Errorf("%v, want %v", got[0], want)
			}
		})
	}
}

// A host that is refused for its exchange is not waited for, and it gets no
// password: neither itself, nor one behind it.
func TestPostQuantumRequired(t *testing.T) {
	b := newBed(t)
	user := must(ssh.ParsePrivateKey(must(os.ReadFile(b.key))))
	inner := serve(t, b.signer, "hush", user.PublicKey())
	b.know(t, inner)
	bastion := b.host()
	bastion.Name = "bastion"
	h := &fleet.Host{Name: "inner", Address: "127.0.0.1", Port: inner.port, User: "u", Jump: bastion, Password: secret.Ref{Backend: "env", Location: "X"}}
	require := func(o *Options) {
		o.PostQuantum = true
		o.Secret = func(context.Context, secret.Ref) ([]byte, error) { return []byte("hush"), nil }
	}
	p, _ := b.pool(t, require)
	if _, err := run(p, h, "true"); err != nil {
		t.Fatal(err)
	}
	for name, old := range map[string]*server{"inner": inner, "bastion": b.server} {
		t.Run(name, func(t *testing.T) {
			old.only(ssh.KeyExchangeCurve25519)
			defer old.only()
			p, _ := b.pool(t, require)
			err := p.Wait(t.Context(), h, lang.Condition{Kind: "ssh"})
			if err == nil || !strings.Contains(err.Error(), "ssh.post_quantum is require") || old.tries() != 0 {
				t.Errorf("%v, %d logins tried", err, old.tries())
			}
		})
	}
}

// The host key and the key of the login may both be ones that sign with ML-DSA.
func TestMLDSAKeys(t *testing.T) {
	shells(t)
	made := func() ssh.Signer {
		return must(ssh.NewSignerFromKey(must(ssh.GenerateCompositeKey(ssh.KeyAlgoMLDSA44Ed25519))))
	}
	_, priv := newSigner(t)
	host, other := made(), made()
	s := serve(t, host, "", must(ssh.NewSignerFromKey(priv)).PublicKey())
	b := &bed{server: s, key: keyFile(t, priv, ""), lease: filepath.Join(t.TempDir(), "lease"), known: filepath.Join(t.TempDir(), "known_hosts")}
	accept := func(o *Options) { o.AcceptNew = true }
	p, _ := b.pool(t, accept) // recorded
	if _, err := run(p, b.host(), "true"); err != nil {
		t.Fatal(err)
	}
	p, _ = b.pool(t, nil) // known
	if _, err := run(p, b.host(), "true"); err != nil {
		t.Error(err)
	}
	line := must(os.ReadFile(b.known))
	if !bytes.Contains(line, []byte(" "+ssh.KeyAlgoMLDSA44Ed25519+" ")) {
		t.Errorf("known_hosts: %s", line)
	}
	b.signer = other // a wrong key is known
	if err := os.Remove(b.known); err != nil {
		t.Fatal(err)
	}
	b.know(t, b.server)
	p, _ = b.pool(t, accept)
	if _, err := run(p, b.host(), "true"); err == nil || !strings.Contains(err.Error(), "is not the known one") {
		t.Errorf("a wrong key: %v", err)
	}
}

// A new host that has both kinds is recorded with the one that older clients
// can read.
func TestNewHostKeyOrder(t *testing.T) {
	k := &hostKeys{files: []string{filepath.Join(t.TempDir(), "none")}}
	if err := k.load(); err != nil {
		t.Fatal(err)
	}
	a := k.algorithms("h:22")
	if a[0] != ssh.KeyAlgoED25519 || slices.Index(a, ssh.KeyAlgoMLDSA44Ed25519) < slices.Index(a, ssh.KeyAlgoRSASHA256) {
		t.Errorf("%v", a)
	}
}
