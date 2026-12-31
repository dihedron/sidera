package remote

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"errors"
	"fmt"
	"slices"
	"sync"
	"time"

	"golang.org/x/crypto/ssh"

	"github.com/dihedron/sidera/internal/event"
	"github.com/dihedron/sidera/internal/fleet"
	"github.com/dihedron/sidera/internal/secret"
	pluginv1 "github.com/dihedron/sidera/pkg/plugin/v1"
)

// signTimeout bounds one request for a certificate. Tests shorten it.
var signTimeout = 30 * time.Second

const (
	// freshFor is what a certificate must have left for a new connection.
	freshFor = time.Minute
	// clockSlack is how much longer than asked a certificate may be good for:
	// the clock of the store is not that of this machine.
	clockSlack = time.Minute
)

// CertificateRule says which hosts sidera signs in to with an SSH certificate,
// and who signs it (.specs/sidera-identity.md §2).
type CertificateRule struct {
	Signer secret.Ref    // a backend of a plugin and its location: no secret
	Hosts  fleet.Expr    // nil: all
	TTL    time.Duration // at most
}

// certificates gives the certificates of a run: one key for each rule, which
// stays in memory, and one certificate for each rule and login user.
type certificates struct {
	mu   sync.Mutex
	keys map[int]ssh.Signer
	have map[certificateFor]*certificate
}

type certificateFor struct {
	rule  int
	login string
}

// certificate is one that was asked for. The rest is set once done is closed.
type certificate struct {
	done   chan struct{}
	signer ssh.Signer
	cert   *ssh.Certificate
	err    error
}

// stale says that another one has to be asked for: that one failed, or ends
// soon.
func (c *certificate) stale() bool {
	select {
	case <-c.done:
		return c.err != nil || time.Until(ends(c.cert)) < freshFor
	default:
		return false
	}
}

// ends is when a certificate ends.
func ends(c *ssh.Certificate) time.Time {
	return time.Unix(int64(min(c.ValidBefore, 1<<62)), 0) //nolint:gosec // capped
}

// ruleOf is the first rule for h, or -1. A host whose fleet names a key or a
// password of its own keeps that, as it is more specific: so a new host can be
// reached with its password until it trusts the authority.
func (p *Pool) ruleOf(h *fleet.Host) int {
	if h.SSHKey != (secret.Ref{}) || h.Password != (secret.Ref{}) {
		return -1
	}
	return slices.IndexFunc(p.o.Certificates, func(r CertificateRule) bool { return r.Hosts == nil || r.Hosts.Match(h) })
}

// certified gives the signer with the certificate of a rule for a login user.
// Hosts that ask at the same time share one request, and its error: a store
// that does not answer is asked once, not once for each host. The request goes
// on when ctx ends, for the others.
func (p *Pool) certified(ctx context.Context, rule int, login string) (*certificate, error) {
	k := certificateFor{rule, login}
	p.certs.mu.Lock()
	c := p.certs.have[k]
	if c == nil || c.stale() {
		c = &certificate{done: make(chan struct{})}
		p.certs.have[k] = c
		p.background.Go(func() {
			defer close(c.done)
			ctx, cancel := context.WithTimeout(p.ctx, signTimeout)
			defer cancel()
			c.signer, c.cert, c.err = p.sign(ctx, rule, login)
		})
	}
	p.certs.mu.Unlock()
	select {
	case <-c.done:
		return c, c.err
	case <-ctx.Done():
		return nil, context.Cause(ctx)
	}
}

// sign asks for a certificate and checks it. One that is not what was asked for
// is a permanentError.
func (p *Pool) sign(ctx context.Context, rule int, login string) (ssh.Signer, *ssh.Certificate, error) {
	r := p.o.Certificates[rule]
	fail := func(err error) error { return fmt.Errorf("SSH certificate of %s from %s: %w", login, r.Signer, err) }
	if p.o.Sign == nil {
		return nil, nil, fail(errors.New("nobody signs any here"))
	}
	key, err := p.certs.key(rule)
	if err != nil {
		return nil, nil, fail(err)
	}
	line, err := p.o.Sign(ctx, &pluginv1.SignRequest{
		Backend: r.Signer.Backend, Location: r.Signer.Location, PublicKey: string(ssh.MarshalAuthorizedKey(key.PublicKey())),
		Principal: login, TtlSeconds: int64(r.TTL / time.Second), KeyId: p.o.KeyID,
	})
	if ctx.Err() == context.DeadlineExceeded {
		err = fmt.Errorf("no answer within %s", signTimeout)
	}
	if err != nil {
		return nil, nil, fail(err)
	}
	cert, err := CheckCertificate(line, key.PublicKey(), login, r.TTL, time.Now())
	if err != nil {
		return nil, nil, &permanentError{fail(err)}
	}
	signer, err := ssh.NewCertSigner(cert, key)
	if err != nil {
		return nil, nil, &permanentError{fail(err)}
	}
	if p.o.Events != nil {
		// a bus that is closed has no reader
		_ = p.o.Events.Emit("", event.Log, map[string]any{"level": "debug", "msg": "ssh.certificate", "signer": r.Signer.String(), "user": login, "key_id": cert.KeyId, "serial": cert.Serial, "until": ends(cert).UTC().Format(time.RFC3339)})
	}
	return signer, cert, nil
}

// key is the key of a rule. It is made at the first use, and nothing writes it
// anywhere.
func (c *certificates) key(rule int) (ssh.Signer, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if k := c.keys[rule]; k != nil {
		return k, nil
	}
	_, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		return nil, err
	}
	k, err := ssh.NewSignerFromSigner(priv)
	if err != nil {
		return nil, err
	}
	c.keys[rule] = k
	return k, nil
}

// CheckCertificate reads the line that a store answered with, and refuses what
// is not a certificate for a user, for key, for login and for nobody else, good
// at now and for no longer than ttl. A shorter time is fine: a role of the
// store may have a limit of its own. So is another key ID.
func CheckCertificate(line string, key ssh.PublicKey, login string, ttl time.Duration, now time.Time) (*ssh.Certificate, error) {
	k, _, _, _, err := ssh.ParseAuthorizedKey([]byte(line))
	if err != nil {
		return nil, errors.New("the answer is not a certificate") // the parser's words say nothing more
	}
	c, ok := k.(*ssh.Certificate)
	switch {
	case !ok:
		return nil, errors.New("the answer is a key, and no certificate")
	case c.CertType != ssh.UserCert:
		return nil, errors.New("the certificate is not one for a user")
	case !bytes.Equal(c.Key.Marshal(), key.Marshal()):
		return nil, errors.New("the certificate is for another key")
	case len(c.ValidPrincipals) == 0:
		return nil, errors.New("the certificate names no user: it is good for all of them")
	case len(c.ValidPrincipals) != 1 || c.ValidPrincipals[0] != login:
		return nil, fmt.Errorf("the certificate is for %q", c.ValidPrincipals)
	}
	from, until := time.Unix(int64(min(c.ValidAfter, 1<<62)), 0), ends(c) //nolint:gosec // capped
	switch {
	case from.After(now):
		return nil, fmt.Errorf("the certificate is good from %s on, and it is %s here: do the clocks differ?", from.UTC().Format(time.RFC3339), now.UTC().Format(time.RFC3339))
	case !until.After(now):
		return nil, fmt.Errorf("the certificate ended at %s, and it is %s here: do the clocks differ?", until.UTC().Format(time.RFC3339), now.UTC().Format(time.RFC3339))
	case c.ValidBefore == ssh.CertTimeInfinity:
		return nil, fmt.Errorf("the certificate never ends, and %s was asked for", ttl)
	case until.After(now.Add(ttl + clockSlack)):
		return nil, fmt.Errorf("the certificate is good until %s, longer than the %s that was asked for", until.UTC().Format(time.RFC3339), ttl)
	}
	return c, nil
}
