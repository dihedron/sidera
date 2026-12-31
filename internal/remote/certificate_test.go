package remote

import (
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"golang.org/x/crypto/ssh"

	"github.com/dihedron/sidera/internal/fleet"
	"github.com/dihedron/sidera/internal/secret"
	pluginv1 "github.com/dihedron/sidera/pkg/plugin/v1"
)

// authority signs as a store does, and counts how often it is asked.
type authority struct {
	ca ssh.Signer

	mu     sync.Mutex
	asked  []*pluginv1.SignRequest
	change func(*ssh.Certificate) // what it does wrong
	err    error
}

func (a *authority) sign(_ context.Context, r *pluginv1.SignRequest) (string, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.asked = append(a.asked, r)
	if a.err != nil {
		return "", a.err
	}
	key, _, _, _, err := ssh.ParseAuthorizedKey([]byte(r.GetPublicKey()))
	if err != nil {
		return "", err
	}
	now := time.Now()
	c := &ssh.Certificate{
		Key: key, CertType: ssh.UserCert, KeyId: r.GetKeyId(), ValidPrincipals: []string{r.GetPrincipal()},
		ValidAfter: uint64(now.Add(-30 * time.Second).Unix()), ValidBefore: uint64(now.Unix() + r.GetTtlSeconds()), //nolint:gosec // now
	}
	if a.change != nil {
		a.change(c)
	}
	if err := c.SignCert(rand.Reader, a.ca); err != nil {
		return "", err
	}
	return string(ssh.MarshalAuthorizedKey(c)), nil
}

func (a *authority) count() int {
	a.mu.Lock()
	defer a.mu.Unlock()
	return len(a.asked)
}

// set changes how it answers from now on.
func (a *authority) set(change func(*ssh.Certificate), err error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.change, a.err = change, err
}

// trusts makes s accept what sshd accepts with TrustedUserCAKeys, and nothing
// else.
func (a *authority) trusts(s *server) {
	c := &ssh.CertChecker{IsUserAuthority: func(k ssh.PublicKey) bool { return string(k.Marshal()) == string(a.ca.PublicKey().Marshal()) }}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.check = c.Authenticate
}

func newAuthority(t *testing.T) *authority {
	ca, _ := newSigner(t)
	return &authority{ca: ca}
}

func rule(t *testing.T, hosts string) CertificateRule {
	t.Helper()
	r := CertificateRule{Signer: secret.Ref{Backend: "toy", Location: "ssh/sign/deploy"}, TTL: 5 * time.Minute}
	if hosts != "" {
		e, err := fleet.Parse(hosts)
		if err != nil {
			t.Fatal(err)
		}
		r.Hosts = e
	}
	return r
}

// The hosts of a rule are reached with a certificate, one for each login user
// however many hosts there are, also behind a jump host. The others are reached
// as before.
func TestCertificateRules(t *testing.T) {
	a, b := newAuthority(t), newBed(t)
	host, _ := newSigner(t)
	s := serve(t, host, "")
	a.trusts(s)
	b.know(t, s)
	p, ev := b.pool(t, func(o *Options) {
		o.NoLease, o.KeyID, o.Sign = true, "sidera run-1", a.sign
		o.Certificates = []CertificateRule{rule(t, "group:linux")}
	})
	h := func(name, user string) *fleet.Host {
		return &fleet.Host{Name: name, Address: "127.0.0.1", Port: s.port, User: user, Groups: []string{"linux"}}
	}
	var wg sync.WaitGroup
	for i := range 20 {
		wg.Go(func() {
			if out, err := run(p, h(fmt.Sprint("h", i), "u"), "echo in"); err != nil || out != "in\n" {
				t.Errorf("%q, %v", out, err)
			}
		})
	}
	wg.Wait()
	if a.count() != 1 || !strings.Contains(ev.String(), "ssh.certificate") {
		t.Errorf("asked %d times for one user; %s", a.count(), ev)
	}
	far := h("far", "other")
	far.Jump = h("bastion", "u")
	if _, err := run(p, far, "true"); err != nil {
		t.Errorf("another user behind a jump host: %v", err)
	}
	if r := a.asked[1]; a.count() != 2 || r.GetPrincipal() != "other" || r.GetTtlSeconds() != 300 || r.GetKeyId() != "sidera run-1" || r.GetBackend() != "toy" || r.GetLocation() != "ssh/sign/deploy" || r.GetPublicKey() != a.asked[0].GetPublicKey() {
		t.Errorf("asked %v", a.asked)
	}
	// no rule: the key file, which the other server takes
	if _, err := run(p, b.host(), "true"); err != nil || a.count() != 2 {
		t.Errorf("a host of no rule: %v, asked %d times", err, a.count())
	}
	// a rule: neither the key file nor the agent, though the server takes it
	strict := b.host()
	strict.Name, strict.Groups = "strict", []string{"linux"}
	if _, err := run(p, strict, "true"); err == nil || !strings.Contains(err.Error(), "is all that was offered: the host has to trust the authority SHA256:") {
		t.Errorf("another key was offered: %v", err)
	}
	// what the fleet names for a host is more specific
	own := h("own", "u")
	own.Password = secret.Ref{Backend: "env", Location: "PW"}
	if p.ruleOf(own) != -1 || p.ruleOf(far) != 0 {
		t.Error("a password of the fleet does not win")
	}
}

// A certificate that ends soon is replaced before the next connection, with the
// same key; one that is good for a while is used again.
func TestCertificateRenewal(t *testing.T) {
	a, b := newAuthority(t), newBed(t)
	a.trusts(b.server)
	p, _ := b.pool(t, func(o *Options) { o.NoLease, o.Sign, o.Certificates = true, a.sign, []CertificateRule{rule(t, "")} })
	a.set(func(c *ssh.Certificate) { c.ValidBefore = uint64(time.Now().Add(50 * time.Second).Unix()) }, nil) //nolint:gosec // now
	for i, want := range []int{1, 2, 3, 3} {
		if i == 2 {
			a.set(nil, nil)
		}
		// each is a host of its own to the pool, and so a new connection
		if _, err := run(p, b.host(), "true"); err != nil || a.count() != want {
			t.Errorf("connection %d: %v, asked %d times, want %d", i+1, err, a.count(), want)
		}
	}
	if a.asked[0].GetPublicKey() != a.asked[2].GetPublicKey() {
		t.Error("the key of the rule changed")
	}
}

// A store that refuses leaves the host unreached, and is asked again by the next
// that needs it.
func TestCertificateRefused(t *testing.T) {
	a, b := newAuthority(t), newBed(t)
	a.trusts(b.server)
	p, _ := b.pool(t, func(o *Options) { o.NoLease, o.Sign, o.Certificates = true, a.sign, []CertificateRule{rule(t, "")} })
	a.set(nil, errors.New("plugin toy: permission: not you"))
	if _, err := run(p, b.host(), "true"); kindOf(err) != KindUnreachable || !strings.Contains(err.Error(), "SSH certificate of u from toy:ssh/sign/deploy: plugin toy: permission: not you") {
		t.Errorf("%v", err)
	}
	a.set(func(c *ssh.Certificate) { c.ValidPrincipals = []string{"root"} }, nil)
	var final *permanentError
	if _, err := run(p, b.host(), "true"); !errors.As(err, &final) || !strings.Contains(err.Error(), `the certificate is for ["root"]`) {
		t.Errorf("%v", err)
	}
	a.set(nil, nil)
	if _, err := run(p, b.host(), "true"); err != nil {
		t.Errorf("after it came back: %v", err)
	}
	p, _ = b.pool(t, func(o *Options) { o.NoLease, o.Certificates = true, []CertificateRule{rule(t, "")} })
	if _, err := run(p, b.host(), "true"); err == nil || !strings.Contains(err.Error(), "nobody signs any here") {
		t.Errorf("%v", err)
	}
}

// A store that does not answer is waited for once, by all hosts together.
func TestCertificateNoAnswer(t *testing.T) {
	was := signTimeout
	t.Cleanup(func() { signTimeout = was }) // after the pool has ended
	signTimeout = 200 * time.Millisecond
	b := newBed(t)
	var asked atomic.Int32
	p, _ := b.pool(t, func(o *Options) {
		o.NoLease, o.Certificates = true, []CertificateRule{rule(t, "")}
		o.Sign = func(ctx context.Context, _ *pluginv1.SignRequest) (string, error) {
			asked.Add(1)
			<-ctx.Done()
			return "", ctx.Err()
		}
	})
	var wg sync.WaitGroup
	for range 10 {
		wg.Go(func() {
			if _, err := run(p, b.host(), "true"); err == nil || !strings.Contains(err.Error(), "no answer within 200ms") {
				t.Errorf("%v", err)
			}
		})
	}
	wg.Wait()
	if n := asked.Load(); n != 1 {
		t.Errorf("asked %d times", n)
	}
	// a host that gives up earlier does not wait for the store
	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Millisecond)
	defer cancel()
	if _, err := p.Exec(ctx, b.host(), "", &pluginv1.ExecRequest{Script: "true"}); !errors.Is(err, context.DeadlineExceeded) {
		t.Errorf("%v", err)
	}
}

func TestCheckCertificate(t *testing.T) {
	a := newAuthority(t)
	key, _ := newSigner(t)
	other, _ := newSigner(t)
	now := time.Now()
	at := func(d time.Duration) uint64 { return uint64(now.Add(d).Unix()) } //nolint:gosec // now
	for _, c := range []struct {
		what   string
		change func(*ssh.Certificate)
		want   string // "": it is fine
	}{
		{"as asked", func(*ssh.Certificate) {}, ""},
		{"shorter, with an ID of the store", func(c *ssh.Certificate) { c.ValidBefore, c.KeyId = at(time.Minute), "spiffe" }, ""},
		{"an address", func(c *ssh.Certificate) { c.CriticalOptions = map[string]string{"source-address": "192.0.2.1/32"} }, ""},
		{"host", func(c *ssh.Certificate) { c.CertType = ssh.HostCert }, "not one for a user"},
		{"another key", func(c *ssh.Certificate) { c.Key = other.PublicKey() }, "for another key"},
		{"no principal", func(c *ssh.Certificate) { c.ValidPrincipals = nil }, "good for all of them"},
		{"one more", func(c *ssh.Certificate) { c.ValidPrincipals = []string{"u", "root"} }, `for ["u" "root"]`},
		{"later", func(c *ssh.Certificate) { c.ValidAfter = at(time.Minute) }, "do the clocks differ?"},
		{"ended", func(c *ssh.Certificate) { c.ValidBefore = at(-time.Second) }, "the certificate ended at"},
		{"longer", func(c *ssh.Certificate) { c.ValidBefore = at(time.Hour) }, "longer than the 5m0s"},
		{"for ever", func(c *ssh.Certificate) { c.ValidBefore = ssh.CertTimeInfinity }, "never ends"},
		{"for almost ever", func(c *ssh.Certificate) { c.ValidBefore = ssh.CertTimeInfinity - 1 }, "longer than"},
		{"from never on", func(c *ssh.Certificate) { c.ValidAfter = ssh.CertTimeInfinity }, "is good from"},
	} {
		line, err := a.sign(t.Context(), &pluginv1.SignRequest{PublicKey: string(ssh.MarshalAuthorizedKey(key.PublicKey())), Principal: "u", TtlSeconds: 300})
		if err != nil {
			t.Fatal(err)
		}
		// changed after it was signed: the host checks the signature, and not sidera
		k, _, _, _, err := ssh.ParseAuthorizedKey([]byte(line))
		if err != nil {
			t.Fatal(err)
		}
		c.change(k.(*ssh.Certificate))
		got, err := CheckCertificate(string(ssh.MarshalAuthorizedKey(k)), key.PublicKey(), "u", 5*time.Minute, now)
		if c.want == "" && (err != nil || got == nil) || c.want != "" && (err == nil || !strings.Contains(err.Error(), c.want)) {
			t.Errorf("%s: %v, want %q", c.what, err, c.want)
		}
	}
	for line, want := range map[string]string{"": "is not a certificate", "nonsense": "is not a certificate", string(ssh.MarshalAuthorizedKey(key.PublicKey())): "is a key"} {
		if _, err := CheckCertificate(line, key.PublicKey(), "u", time.Minute, now); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%q: %v", line, err)
		}
	}
}

// FuzzCheckCertificate: the answer of a plugin is not trusted.
func FuzzCheckCertificate(f *testing.F) {
	ca, _ := newSigner(f)
	a := &authority{ca: ca}
	line, err := a.sign(context.Background(), &pluginv1.SignRequest{PublicKey: string(ssh.MarshalAuthorizedKey(ca.PublicKey())), Principal: "u", TtlSeconds: 60})
	if err != nil {
		f.Fatal(err)
	}
	f.Add(line)
	f.Add("ssh-ed25519 AAAA")
	f.Fuzz(func(t *testing.T, line string) {
		c, err := CheckCertificate(line, ca.PublicKey(), "u", time.Minute, time.Now())
		if err == nil && (c.CertType != ssh.UserCert || len(c.ValidPrincipals) != 1 || c.ValidPrincipals[0] != "u") {
			t.Errorf("accepted %+v", c)
		}
	})
}
