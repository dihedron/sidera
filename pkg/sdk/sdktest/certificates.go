package sdktest

import (
	"crypto/ed25519"
	"crypto/rand"
	"strings"
	"testing"
	"time"

	"golang.org/x/crypto/ssh"

	"github.com/dihedron/sidera/internal/config"
	"github.com/dihedron/sidera/internal/plugin"
	"github.com/dihedron/sidera/internal/remote"
	"github.com/dihedron/sidera/internal/secret"
	pluginv1 "github.com/dihedron/sidera/pkg/plugin/v1"
	"github.com/dihedron/sidera/pkg/sdk"
)

// CertificateCase is one certificate to ask a CertificateSource for.
type CertificateCase struct {
	Signer  string        // as in ssh.certificates, such as "vault:ssh/sign/deploy"
	User    string        // the login user
	TTL     time.Duration // 0: 15 minutes
	WantErr string        // a text the error must hold; "": the certificate is to be good
}

// certificateKeyID is what the check asks for as key ID.
const certificateKeyID = "sidera 20261225T000000Z-sdktest shop"

// CertificateSource checks a source of SSH certificates through the engine:
// each case gives a certificate that a run would sign in with, or its error. It
// gives the certificates of the cases, nil for one that fails, for a test that
// looks at more, such as the key ID. The settings of the plugin come from the
// sidera.yaml of the project at root, as in a run; "" gives none.
func CertificateSource(t testing.TB, p *sdk.Plugin, root string, cases []CertificateCase) []*ssh.Certificate {
	t.Helper()
	o := plugin.Options{RunID: "20261225T000000Z-sdktest"}
	if root != "" {
		cfg, err := config.Load(root)
		if err != nil {
			t.Fatal(err)
		}
		o.Root, o.Config = root, cfg
		o.Secret = (&secret.Run{Builtin: secret.Resolver{Root: root, Token: cfg.Identity.Source()}, Protect: func(string) {}}).Settings
	}
	set, err := plugin.Embed(t.Context(), p, o)
	if err != nil {
		t.Fatal(err)
	}
	defer set.Close()
	out := make([]*ssh.Certificate, len(cases))
	for i, c := range cases {
		cert, err := certificate(t, set, c)
		switch {
		case c.WantErr == "" && err != nil:
			t.Errorf("%s for %s: %v", c.Signer, c.User, err)
		case c.WantErr != "" && (err == nil || !strings.Contains(err.Error(), c.WantErr)):
			t.Errorf("%s for %s: err = %v, want %q", c.Signer, c.User, err, c.WantErr)
		}
		out[i] = cert
	}
	return out
}

// certificate asks for one certificate, for a new key, and checks it as a run
// does.
func certificate(t testing.TB, set *plugin.Set, c CertificateCase) (*ssh.Certificate, error) {
	r, err := secret.Parse(c.Signer)
	if err != nil {
		return nil, err
	}
	if c.TTL == 0 {
		c.TTL = 15 * time.Minute
	}
	pub, _, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		return nil, err
	}
	key, err := ssh.NewPublicKey(pub)
	if err != nil {
		return nil, err
	}
	line, err := set.Sign(t.Context(), &pluginv1.SignRequest{
		Backend: r.Backend, Location: r.Location, PublicKey: string(ssh.MarshalAuthorizedKey(key)),
		Principal: c.User, TtlSeconds: int64(c.TTL / time.Second), KeyId: certificateKeyID,
	})
	if err != nil {
		return nil, err
	}
	return remote.CheckCertificate(line, key, c.User, c.TTL, time.Now())
}
