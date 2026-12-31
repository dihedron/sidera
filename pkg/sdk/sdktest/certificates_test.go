package sdktest

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"golang.org/x/crypto/ssh"

	"github.com/dihedron/sidera/pkg/sdk"
)

// signer signs for "toy"; the location "greedy" gives twice the time.
type signer struct{ ca ssh.Signer }

func (*signer) Backends() []string { return []string{"toy"} }

func (s *signer) Sign(_ context.Context, r sdk.CertificateRequest) (string, error) {
	switch r.Location {
	case "deny":
		return "", sdk.Errorf("permission", "not you")
	case "greedy":
		r.TTL *= 2
	}
	key, _, _, _, err := ssh.ParseAuthorizedKey([]byte(r.PublicKey))
	if err != nil {
		return "", err
	}
	c := &ssh.Certificate{Key: key, CertType: ssh.UserCert, KeyId: r.KeyID, ValidPrincipals: []string{r.Principal}, ValidBefore: uint64(time.Now().Add(r.TTL).Unix())} //nolint:gosec // now
	if err := c.SignCert(rand.Reader, s.ca); err != nil {
		return "", err
	}
	return string(ssh.MarshalAuthorizedKey(c)), nil
}

func TestCertificateSource(t *testing.T) {
	_, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	ca, err := ssh.NewSignerFromSigner(priv)
	if err != nil {
		t.Fatal(err)
	}
	root := t.TempDir()
	if err := os.WriteFile(filepath.Join(root, "sidera.yaml"), []byte("forks: 2\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	p := &sdk.Plugin{Name: "toy", Version: "0.1.0", Sidera: "[0.1.0,)", Certificates: &signer{ca}}
	got := CertificateSource(t, p, root, []CertificateCase{
		{Signer: "toy:x", User: "deploy"},
		{Signer: "toy:deny", User: "deploy", WantErr: "permission: not you"},
		{Signer: "toy:greedy", User: "deploy", TTL: time.Hour, WantErr: "longer than the 1h0m0s"},
	})
	if got[0] == nil || got[0].KeyId != certificateKeyID || got[1] != nil || got[2] != nil {
		t.Errorf("%+v", got)
	}
	r := &recorder{TB: t}
	CertificateSource(r, p, "", []CertificateCase{{Signer: "toy:greedy", User: "u"}, {Signer: "toy:x", User: "u", WantErr: "denied"}, {Signer: "odd", User: "u"}})
	if len(r.errs) != 3 || !strings.Contains(r.errs[0], "longer than") || !strings.Contains(r.errs[1], `err = <nil>, want "denied"`) || !strings.Contains(r.errs[2], "want backend:location") {
		t.Errorf("errors %q", r.errs)
	}
}
