//go:build lab

package lab

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	"golang.org/x/crypto/ssh"

	"github.com/dihedron/sidera/internal/fleet"
	"github.com/dihedron/sidera/internal/lang"
	"github.com/dihedron/sidera/internal/remote"
	"github.com/dihedron/sidera/internal/secret"
	pluginv1 "github.com/dihedron/sidera/pkg/plugin/v1"
)

// store signs as an SSH secrets engine does.
type store struct {
	mu      sync.Mutex
	ca      ssh.Signer
	asked   int
	ttl     time.Duration // 0: as asked
	forward bool          // with the extension that a jump host needs
	address string        // the source-address it limits the certificate to
}

func newStore(t *testing.T) *store {
	_, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	ca, err := ssh.NewSignerFromSigner(priv)
	if err != nil {
		t.Fatal(err)
	}
	return &store{ca: ca}
}

func (s *store) sign(_ context.Context, r *pluginv1.SignRequest) (string, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.asked++
	key, _, _, _, err := ssh.ParseAuthorizedKey([]byte(r.GetPublicKey()))
	if err != nil {
		return "", err
	}
	ttl := time.Duration(r.GetTtlSeconds()) * time.Second
	if s.ttl != 0 {
		ttl = s.ttl
	}
	now := time.Now()
	c := &ssh.Certificate{Key: key, CertType: ssh.UserCert, KeyId: r.GetKeyId(), ValidPrincipals: []string{r.GetPrincipal()},
		ValidAfter: uint64(now.Add(-30 * time.Second).Unix()), ValidBefore: uint64(now.Add(ttl).Unix())} //nolint:gosec // now
	if s.address != "" {
		c.CriticalOptions = map[string]string{"source-address": s.address}
	}
	if s.forward {
		c.Extensions = map[string]string{"permit-port-forwarding": ""}
	}
	if err := c.SignCert(rand.Reader, s.ca); err != nil {
		return "", err
	}
	return string(ssh.MarshalAuthorizedKey(c)), nil
}

// TestSSHCertificates: the sshd of each family lets sidera in with a
// certificate of the authority that it trusts, and logs the ID with the run. It
// refuses one of another authority, and one for another address
// (.specs/sidera-identity.md §2).
func TestSSHCertificates(t *testing.T) {
	l := start(t)
	good := newStore(t)
	ca := strings.TrimSpace(string(ssh.MarshalAuthorizedKey(good.ca.PublicKey())))
	for _, id := range l.names {
		docker(t, "exec", id, "sh", "-c", testFile("trust-ca.sh"), "trust-ca", ca)
	}
	pool := func(t *testing.T, run string, s *store) *remote.Pool {
		// no key file: only a certificate can get in
		p, err := remote.New(remote.Options{RunID: run, NoLease: true, KnownHosts: []string{l.known}, AcceptNew: true, KeyID: "sidera " + run, Sign: s.sign,
			Certificates: []remote.CertificateRule{{Signer: secret.Ref{Backend: "toy", Location: "deploy"}, TTL: 5 * time.Minute}}})
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(p.Close)
		return p
	}
	login := func(p *remote.Pool, h *fleet.Host) error {
		out, err := p.Exec(t.Context(), h, "", &pluginv1.ExecRequest{Script: "id -un"})
		if err == nil && string(out.GetStdout()) != h.User+"\n" {
			return fmt.Errorf("logged in as %q", out.GetStdout())
		}
		return err
	}
	host := func(family string) *fleet.Host {
		return &fleet.Host{Name: family, Address: l.ip[family], Port: 22, User: "deploy"}
	}
	run := pool(t, "lab-first", good)
	stranger, elsewhere, here := newStore(t), &store{ca: good.ca, address: "192.0.2.1/32"}, &store{ca: good.ca, address: "172.16.0.0/12"}
	for family := range families {
		t.Run(family, func(t *testing.T) {
			// sshd takes a moment to start again
			ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
			defer cancel()
			if err := run.Wait(ctx, host(family), lang.Condition{Kind: "login"}); err != nil {
				t.Fatal(err)
			}
			if err := login(run, host(family)); err != nil {
				t.Errorf("with a certificate: %v", err)
			}
			if err := login(pool(t, "lab-here", here), host(family)); err != nil {
				t.Errorf("from the right address: %v", err)
			}
			for what, s := range map[string]*store{"another authority": stranger, "another address": elsewhere} {
				if err := login(pool(t, "lab-wrong", s), host(family)); kind(err) != remote.KindUnreachable || !strings.Contains(err.Error(), "refuses the login of deploy") {
					t.Errorf("%s: %v", what, err)
				}
			}
			if log := docker(t, "logs", l.names[family]); !strings.Contains(log, "sidera lab-first") {
				t.Errorf("the log of sshd does not name the run:\n%s", log)
			}
		})
	}
	if good.asked != 1 {
		t.Errorf("the store was asked %d times for one user", good.asked)
	}

	// behind a jump host, which takes a certificate too
	far := host("ubuntu")
	far.Jump = host("debian")
	if err := login(pool(t, "lab-jump", &store{ca: good.ca, forward: true}), far); err != nil {
		t.Errorf("behind a jump host: %v", err)
	}
	if err := login(run, far); err == nil || !strings.Contains(err.Error(), "needs the extension permit-port-forwarding") {
		t.Errorf("behind a jump host that may not forward: %v", err)
	}

	// a certificate that ends soon: a new connection gets a new one, and the
	// one that is open goes on after the end
	short := &store{ca: good.ca, ttl: 3 * time.Second}
	p, h := pool(t, "lab-short", short), host("debian")
	if err := login(p, h); err != nil {
		t.Fatal(err)
	}
	time.Sleep(4 * time.Second)
	if err := login(p, h); err != nil || short.asked != 1 {
		t.Errorf("an open connection after the end: %v, asked %d times", err, short.asked)
	}
	if err := login(p, host("debian")); err != nil || short.asked != 2 {
		t.Errorf("a new connection: %v, asked %d times", err, short.asked)
	}

	// a run that is resumed is another process, with a new key
	if err := login(pool(t, "lab-first", good), host("alpine")); err != nil || good.asked != 2 {
		t.Errorf("the run again: %v, asked %d times", err, good.asked)
	}
}
