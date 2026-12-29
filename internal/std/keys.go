package std

import (
	"bytes"
	"crypto"
	"crypto/ecdsa"
	"crypto/ed25519"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/rsa"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"errors"
	"fmt"
	"io/fs"
	"math/big"
	"net/netip"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strings"
	"time"

	"golang.org/x/crypto/ssh"

	"github.com/dihedron/sidera/pkg/sdk"
)

// The operations of this file keep something random in a file of the project
// (.specs/sidera-lifecycle.md §3). They make a key or a password only if it is
// missing, never replace one, and return public parts only.

type sshKeyIn struct {
	Dest    string `sidera:"dest,required" doc:"the private key, a file of the project; the public one is next to it, with .pub"`
	Comment string `sidera:"comment,default=sidera" doc:"the comment of a public key that is made"`
	Type    string `sidera:"type,enum=ed25519|mldsa44-ed25519,default=ed25519" doc:"the kind of key: ed25519, or mldsa44-ed25519, which also stands up to a quantum computer and which hosts with an older OpenSSH do not take (10.6 does)"`
}

type sshKeyOut struct {
	Path      string `sidera:"path" doc:"the private key, relative to the project"`
	PublicKey string `sidera:"public_key,known_after_apply" doc:"the public key, as a line of authorized_keys"`
}

type passwordIn struct {
	Dest   string `sidera:"dest,required" doc:"a file of the project; read it with secret(\"file:DEST\")"`
	Length int    `sidera:"length,default=32" doc:"letters and digits of a password that is made, from 16 to 128"`
}

type passwordOut struct {
	Path string `sidera:"path" doc:"the file, relative to the project"`
}

type caIn struct {
	Dest string `sidera:"dest,required" doc:"a path in the project, to which .key and .crt are added"`
	Name string `sidera:"name,required" doc:"the common name of the CA"`
	Days int    `sidera:"days,default=3650" doc:"how long a certificate that is made lasts"`
}

type certificateIn struct {
	Dest      string   `sidera:"dest,required" doc:"the certificate, a file of the project"`
	CA        string   `sidera:"ca,required" doc:"the CA that signs it: dest of local.ca"`
	PublicKey string   `sidera:"public_key,required" doc:"the PEM of the public key that it is for, as openssl pkey -pubout prints it"`
	Name      string   `sidera:"name,required" doc:"its common name, and the first of its DNS names"`
	Names     []string `sidera:"names" doc:"more DNS names"`
	Addresses []string `sidera:"addresses" doc:"its IP addresses"`
	Days      int      `sidera:"days,default=365" doc:"how long a certificate that is made lasts, at most as long as the CA"`
}

type certificateOut struct {
	Path        string `sidera:"path" doc:"the certificate, relative to the project"`
	Certificate string `sidera:"certificate,known_after_apply" doc:"its PEM"`
	Expires     string `sidera:"expires,known_after_apply" doc:"when it ends, such as 2027-12-27T10:00:00Z"`
}

// keyOps are the operations of this file, in the namespace local.
func (e Env) keyOps() []sdk.Operation {
	return []sdk.Operation{
		keep("ssh_key", doc("local.ssh_key"), e.sshKey),
		keep("password", doc("local.password"), e.password),
		keep("ca", doc("local.ca"), e.keepCA),
		keep("certificate", doc("local.certificate"), e.certificate),
	}
}

// keep is an operation on the controller that looks, and writes only what is
// missing if write is true.
func keep[In, Out any](name, doc string, do func(in In, write bool) (sdk.Plan[Out], error)) sdk.Operation {
	return sdk.LocalOp[In, Out]{
		Name: name, Doc: doc, Effect: sdk.Ensures,
		Check: func(_ sdk.Ctx, in In) (sdk.Plan[Out], error) { return do(in, false) },
		Apply: func(_ sdk.Ctx, in In, _ sdk.Plan[Out]) (Out, error) {
			p, err := do(in, true)
			return p.Out, err
		},
	}
}

// inProject is a path given by a course, inside the project.
func inProject(path string) (string, error) {
	name := filepath.Clean(filepath.FromSlash(path))
	if path == "" || name == "." || !filepath.IsLocal(name) {
		return "", sdk.Errorf("local_file", "%s: not a path inside the project", path)
	}
	return filepath.ToSlash(name), nil
}

// look reads a file of the project, which a symbolic link cannot lead out of;
// nil if there is none.
func (e Env) look(path string) ([]byte, fs.FileMode, error) {
	root, err := os.OpenRoot(e.Root)
	if err != nil {
		return nil, 0, sdk.Errorf("local_file", "%v", err)
	}
	defer func() { _ = root.Close() }()
	name := filepath.FromSlash(path)
	fi, err := root.Stat(name)
	switch {
	case errors.Is(err, fs.ErrNotExist):
		return nil, 0, nil
	case err != nil:
		return nil, 0, sdk.Errorf("local_file", "%s: %v", path, err)
	case !fi.Mode().IsRegular() || fi.Size() == 0 || fi.Size() > 64<<10:
		return nil, 0, sdk.Errorf("local_file", "%s: not a file of 1 to 65536 bytes", path)
	}
	b, err := root.ReadFile(name)
	if err != nil {
		return nil, 0, sdk.Errorf("local_file", "%s: %v", path, err)
	}
	return b, fi.Mode().Perm(), nil
}

// private is look for a key or a password: it takes the rights of the group
// and of others away, and says so in the plan.
func private[Out any](e Env, p *sdk.Plan[Out], path string, write bool) ([]byte, error) {
	b, perm, err := e.look(path)
	// shortcut: Windows keeps no Unix permissions
	if err != nil || b == nil || perm&0o077 == 0 || runtime.GOOS == "windows" {
		return b, err
	}
	p.Changed = true
	p.Diff += fmt.Sprintf("%s: mode %04o -> 0600\n", path, perm)
	if !write {
		return b, nil
	}
	root, err := os.OpenRoot(e.Root)
	if err != nil {
		return nil, sdk.Errorf("local_file", "%v", err)
	}
	defer func() { _ = root.Close() }()
	if err := root.Chmod(filepath.FromSlash(path), 0o600); err != nil {
		return nil, sdk.Errorf("local_file", "%s: %v", path, err)
	}
	return b, nil
}

// made notes a file in the plan, never its content, and writes it.
func made[Out any](e Env, p *sdk.Plan[Out], path, why string, content []byte, perm fs.FileMode, replace, write bool) error {
	p.Changed = true
	p.Diff += fmt.Sprintf("+ %s: %s\n", path, why)
	if !write {
		return nil
	}
	return e.put(path, content, perm, replace)
}

// hybrid is the type of ssh_key that signs with ML-DSA and with Ed25519.
const hybrid = "mldsa44-ed25519"

// newSSHKey makes a private key of a type of sshKeyIn.
func newSSHKey(typ string) (crypto.Signer, error) {
	if typ == hybrid {
		return ssh.GenerateCompositeKey(ssh.KeyAlgoMLDSA44Ed25519)
	}
	_, key, err := ed25519.GenerateKey(nil)
	return key, err
}

// sshKey keeps the pair in.Dest and in.Dest.pub. The public file is only a
// copy: it is made again when it is missing, and refused when it is of another
// key, as somebody may have put that one in authorized_keys. A key with a
// passphrase is kept too: its public part can be read without the passphrase.
func (e Env) sshKey(in sshKeyIn, write bool) (p sdk.Plan[sshKeyOut], err error) {
	if p.Out.Path, err = inProject(in.Dest); err != nil {
		return p, err
	}
	if strings.ContainsFunc(in.Comment, func(r rune) bool { return r < ' ' || r == 0x7f }) {
		return p, invalid("comment %q: want one line of text", in.Comment)
	}
	b, err := private(e, &p, p.Out.Path, write)
	if err != nil {
		return p, err
	}
	var pub ssh.PublicKey
	if b == nil {
		key, err := newSSHKey(in.Type)
		if err != nil {
			return p, sdk.Errorf("local_file", "%s: %v", in.Dest, err)
		}
		block, err := ssh.MarshalPrivateKey(key, in.Comment)
		if err != nil {
			return p, sdk.Errorf("local_file", "%s: %v", in.Dest, err)
		}
		if err := made(e, &p, p.Out.Path, "a new key", pem.EncodeToMemory(block), 0o600, false, write); err != nil {
			return p, err
		}
		if pub, err = ssh.NewPublicKey(key.Public()); err != nil {
			return p, sdk.Errorf("local_file", "%s: %v", in.Dest, err)
		}
	} else {
		signer, err := ssh.ParsePrivateKey(b)
		var locked *ssh.PassphraseMissingError
		switch {
		case err == nil:
			pub = signer.PublicKey()
		case errors.As(err, &locked) && locked.PublicKey != nil:
			pub = locked.PublicKey
		default:
			return p, sdk.Errorf("local_file", "%s: not a private key of SSH: %v", in.Dest, err)
		}
		// a key of an older type, such as RSA, stays where Ed25519 is asked for
		if has := pub.Type() == ssh.KeyAlgoMLDSA44Ed25519; has != (in.Type == hybrid) {
			return p, sdk.Errorf("local_file", "%s holds a key of type %s, not %s: name another file, or remove this one if no host takes it any more", in.Dest, pub.Type(), in.Type)
		}
	}
	line := strings.TrimSpace(string(ssh.MarshalAuthorizedKey(pub)))
	there, _, err := e.look(p.Out.Path + ".pub")
	if err != nil {
		return p, err
	}
	if have, _, _, _, err := ssh.ParseAuthorizedKey(there); err == nil && bytes.Equal(have.Marshal(), pub.Marshal()) {
		p.Out.PublicKey = strings.TrimSpace(string(there)) // with its comment
		return p, nil
	}
	if there != nil {
		return p, sdk.Errorf("local_file", "%s.pub is not the public key of %s", in.Dest, in.Dest)
	}
	p.Out.PublicKey = strings.TrimSpace(line + " " + in.Comment)
	return p, made(e, &p, p.Out.Path+".pub", "its public key", []byte(p.Out.PublicKey+"\n"), 0o644, false, write)
}

// letters are what a password is made of: nothing that a shell, a URL or a
// configuration file gives a meaning to.
const letters = "ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz0123456789"

// password keeps the password at in.Dest. One that is there stays whatever its
// length, as somebody may have chosen it.
func (e Env) password(in passwordIn, write bool) (p sdk.Plan[passwordOut], err error) {
	if p.Out.Path, err = inProject(in.Dest); err != nil {
		return p, err
	}
	if in.Length < 16 || in.Length > 128 {
		return p, invalid("length %d: want 16 to 128", in.Length)
	}
	b, err := private(e, &p, p.Out.Path, write)
	if err != nil || b != nil {
		return p, err
	}
	b = make([]byte, in.Length)
	for i := range b {
		n, err := rand.Int(rand.Reader, big.NewInt(int64(len(letters))))
		if err != nil {
			return p, sdk.Errorf("local_file", "%s: %v", in.Dest, err)
		}
		b[i] = letters[n.Int64()]
	}
	return p, made(e, &p, p.Out.Path, "a new password", b, 0o600, false, write)
}

// maxDays is 100 years.
const maxDays = 36500

// readCert reads the one certificate of a file; nil if there is no file.
func (e Env) readCert(path string) (*x509.Certificate, []byte, error) {
	b, _, err := e.look(path)
	if err != nil || b == nil {
		return nil, nil, err
	}
	block, _ := pem.Decode(b)
	if block == nil || block.Type != "CERTIFICATE" {
		return nil, nil, sdk.Errorf("local_file", "%s: not the PEM of a certificate", path)
	}
	c, err := x509.ParseCertificate(block.Bytes)
	if err != nil {
		return nil, nil, sdk.Errorf("local_file", "%s: %v", path, err)
	}
	return c, b, nil
}

// aging tells whether less than a third of the life of c is left.
func aging(c *x509.Certificate, now time.Time) bool {
	return now.After(c.NotAfter.Add(-c.NotAfter.Sub(c.NotBefore) / 3))
}

// sign makes the certificate that t describes, for the holder of pub, with key,
// which is that of parent; without a parent, the certificate signs itself. It
// lasts days from now, and never longer than its parent. It returns the
// certificate and its PEM.
func sign(t, parent *x509.Certificate, pub crypto.PublicKey, key crypto.Signer, now time.Time, days int) (*x509.Certificate, []byte, error) {
	// a little earlier, for hosts whose clock is behind
	t.NotBefore, t.NotAfter = now.Add(-5*time.Minute).UTC().Truncate(time.Second), now.AddDate(0, 0, days).UTC().Truncate(time.Second)
	if parent == nil {
		parent = t
	} else if t.NotAfter.After(parent.NotAfter) {
		t.NotAfter = parent.NotAfter
	}
	der, err := x509.CreateCertificate(rand.Reader, t, parent, pub, key) // with a random serial number
	if err != nil {
		return nil, nil, err
	}
	c, err := x509.ParseCertificate(der)
	return c, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}), err
}

// of fills the output with a certificate and its PEM.
func (o *certificateOut) of(c *x509.Certificate, text []byte) {
	o.Certificate, o.Expires = string(text), c.NotAfter.UTC().Format(time.RFC3339)
}

// parseKey reads the private key of a CA.
func parseKey(path string, b []byte) (crypto.Signer, error) {
	block, _ := pem.Decode(b)
	if block == nil {
		return nil, sdk.Errorf("local_file", "%s: not the PEM of a key", path)
	}
	var key any
	var err error
	switch block.Type {
	case "EC PRIVATE KEY":
		key, err = x509.ParseECPrivateKey(block.Bytes)
	case "RSA PRIVATE KEY":
		key, err = x509.ParsePKCS1PrivateKey(block.Bytes)
	default:
		key, err = x509.ParsePKCS8PrivateKey(block.Bytes)
	}
	s, ok := key.(crypto.Signer)
	if err != nil || !ok {
		// not err: it may quote the key
		return nil, sdk.Errorf("local_file", "%s: not a private key without a passphrase", path)
	}
	return s, nil
}

// equaler is what every public key of the standard library satisfies.
type equaler interface{ Equal(crypto.PublicKey) bool }

// same tells whether two public keys are one.
func same(a, b crypto.PublicKey) bool {
	e, ok := a.(equaler)
	return ok && e.Equal(b)
}

// keepCA keeps a CA, in.Dest.key and in.Dest.crt:
//
//   - neither is there: it makes both;
//   - only the key is: it makes the certificate, as after a run that was cut
//     short between the two;
//   - only the certificate is: it refuses, as a new key would make every
//     certificate signed so far worthless;
//   - both are: it checks that they belong together and that the name is the
//     one asked for, and renews the certificate for the same key when less than
//     a third of its life is left. A CA that another CA signed (an intermediate)
//     cannot be renewed here, and is used until its end.
func (e Env) keepCA(in caIn, write bool) (p sdk.Plan[certificateOut], err error) {
	dest, err := inProject(in.Dest)
	if err != nil {
		return p, err
	}
	p.Out.Path = dest + ".crt"
	if in.Name == "" || len(in.Name) > 64 {
		return p, invalid("name %q: want 1 to 64 characters", in.Name)
	}
	if in.Days < 1 || in.Days > maxDays {
		return p, invalid("days %d: want 1 to %d", in.Days, maxDays)
	}
	b, err := private(e, &p, dest+".key", write)
	if err != nil {
		return p, err
	}
	have, text, err := e.readCert(p.Out.Path)
	if err != nil {
		return p, err
	}
	var key crypto.Signer
	switch {
	case b != nil:
		if key, err = parseKey(dest+".key", b); err != nil {
			return p, err
		}
	case have != nil:
		return p, sdk.Errorf("local_file", "%s.crt is there without %s.key: put the key back, or remove the certificate", dest, dest)
	default:
		k, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
		if err != nil {
			return p, sdk.Errorf("local_file", "%s.key: %v", dest, err)
		}
		der, err := x509.MarshalPKCS8PrivateKey(k)
		if err != nil {
			return p, sdk.Errorf("local_file", "%s.key: %v", dest, err)
		}
		if err := made(e, &p, dest+".key", "the key of a new CA", pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: der}), 0o600, false, write); err != nil {
			return p, err
		}
		key = k
	}
	now, why := time.Now(), "its certificate"
	if have != nil {
		switch {
		case !have.IsCA || !same(have.PublicKey, key.Public()):
			return p, sdk.Errorf("local_file", "%s.crt is not the certificate of a CA with the key %s.key", dest, dest)
		case have.Subject.CommonName != in.Name:
			return p, sdk.Errorf("precondition", "%s.crt is the CA %q, not %q", dest, have.Subject.CommonName, in.Name)
		case !aging(have, now) || (have.CheckSignatureFrom(have) != nil && now.Before(have.NotAfter)):
			p.Out.of(have, text)
			return p, nil
		case have.CheckSignatureFrom(have) != nil:
			return p, sdk.Errorf("precondition", "%s.crt ended on %s, and another CA signed it: have it renewed there", dest, have.NotAfter.UTC().Format(time.DateOnly))
		}
		why = "its certificate again, for the same key: the last one ends on " + have.NotAfter.UTC().Format(time.DateOnly)
	}
	ca := &x509.Certificate{
		Subject: pkix.Name{CommonName: in.Name}, BasicConstraintsValid: true, IsCA: true, MaxPathLenZero: true,
		KeyUsage: x509.KeyUsageCertSign | x509.KeyUsageCRLSign,
	}
	if have != nil {
		// The certificates that it signed name it by these two, byte for byte, and
		// other programs than Go encode and compute them in other ways.
		ca.RawSubject, ca.SubjectKeyId = have.RawSubject, have.SubjectKeyId
	}
	c, text, err := sign(ca, nil, key.Public(), key, now, in.Days)
	if err != nil {
		return p, sdk.Errorf("local_file", "%s.crt: %v", dest, err)
	}
	p.Out.of(c, text)
	return p, made(e, &p, p.Out.Path, why, text, 0o644, have != nil, write)
}

// dnsName is a name of a host, or one with * for its first label.
var dnsName = regexp.MustCompile(`^(\*\.)?([A-Za-z0-9_]([A-Za-z0-9_-]{0,61}[A-Za-z0-9_])?\.)*[A-Za-z0-9_]([A-Za-z0-9_-]{0,61}[A-Za-z0-9_])?$`)

// publicKey reads the public key that a host gave, which is untrusted: one PEM
// block and nothing after it, of a kind and a size that is safe today. The
// upper bound for RSA keeps a hostile key from costing much.
func publicKey(text string) (crypto.PublicKey, error) {
	block, rest := pem.Decode([]byte(text))
	if block == nil || block.Type != "PUBLIC KEY" || len(bytes.TrimSpace(rest)) > 0 {
		return nil, invalid("public_key: want one PEM block PUBLIC KEY")
	}
	key, err := x509.ParsePKIXPublicKey(block.Bytes)
	if err != nil {
		return nil, invalid("public_key: %v", err)
	}
	switch k := key.(type) {
	case *ecdsa.PublicKey:
		if k.Curve.Params().BitSize >= 256 {
			return key, nil
		}
	case *rsa.PublicKey:
		if n := k.N.BitLen(); n >= 2048 && n <= 8192 {
			return key, nil
		}
	case ed25519.PublicKey:
		return key, nil
	}
	return nil, invalid("public_key: want ECDSA from 256 bits, RSA from 2048 to 8192, or Ed25519")
}

// certificate keeps, at in.Dest, a certificate that the CA in.CA signs for
// in.PublicKey. What the certificate says comes from the course alone; the
// host gives nothing but its public key, so it cannot ask for the name of
// another. The one that is there stays when it is of this CA, for this key and
// with these names and addresses, and more than a third of its life is left.
// One of another CA is refused rather than replaced: it may be somebody's own.
func (e Env) certificate(in certificateIn, write bool) (p sdk.Plan[certificateOut], err error) {
	if p.Out.Path, err = inProject(in.Dest); err != nil {
		return p, err
	}
	ca, err := inProject(in.CA)
	if err != nil {
		return p, err
	}
	if in.Days < 1 || in.Days > maxDays {
		return p, invalid("days %d: want 1 to %d", in.Days, maxDays)
	}
	want := &x509.Certificate{
		Subject:  pkix.Name{CommonName: in.Name},
		KeyUsage: x509.KeyUsageDigitalSignature, ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth, x509.ExtKeyUsageClientAuth},
	}
	for _, n := range append([]string{in.Name}, in.Names...) {
		if len(n) > 253 || !dnsName.MatchString(n) {
			return p, invalid("name %q: want a DNS name", n)
		}
		if !slices.Contains(want.DNSNames, n) {
			want.DNSNames = append(want.DNSNames, n)
		}
	}
	if len(in.Name) > 64 {
		return p, invalid("name %q: longer than 64 characters", in.Name)
	}
	for _, a := range in.Addresses {
		ip, err := netip.ParseAddr(a)
		if err != nil || ip.Zone() != "" {
			return p, invalid("address %q: want an IP address", a)
		}
		want.IPAddresses = append(want.IPAddresses, ip.Unmap().AsSlice())
	}
	pub, err := publicKey(in.PublicKey)
	if err != nil {
		return p, err
	}
	if _, ok := pub.(*rsa.PublicKey); ok {
		want.KeyUsage |= x509.KeyUsageKeyEncipherment
	}

	have, text, err := e.readCert(p.Out.Path)
	if err != nil {
		return p, err
	}
	b, _, err := e.look(ca + ".key")
	if err != nil {
		return p, err
	}
	issuer, _, err := e.readCert(ca + ".crt")
	if err != nil {
		return p, err
	}
	if b == nil || issuer == nil {
		if !write && have == nil {
			// simulate: local.ca has not made it yet
			return p, made(e, &p, p.Out.Path, "a certificate for "+in.Name, nil, 0, false, false)
		}
		return p, sdk.Errorf("precondition", "no CA at %s.key and %s.crt: make it with local.ca", ca, ca)
	}
	key, err := parseKey(ca+".key", b)
	if err != nil {
		return p, err
	}
	now := time.Now()
	switch {
	case !issuer.IsCA || !same(issuer.PublicKey, key.Public()):
		return p, sdk.Errorf("local_file", "%s.crt is not the certificate of a CA with the key %s.key", ca, ca)
	case now.After(issuer.NotAfter):
		return p, sdk.Errorf("precondition", "the CA %s.crt ended on %s: local.ca renews it", ca, issuer.NotAfter.UTC().Format(time.DateOnly))
	}
	why := "a certificate for " + in.Name
	if have != nil {
		if have.CheckSignatureFrom(issuer) != nil {
			return p, sdk.Errorf("precondition", "%s: another CA than %s.crt signed it: remove it to have a new one", in.Dest, ca)
		}
		switch why = "again: "; {
		case !same(have.PublicKey, pub):
			why += "the public key is another"
		case have.Subject.CommonName != in.Name || !sameNames(have, want):
			why += "its names or addresses are others"
		case aging(have, now) && have.NotAfter.Before(issuer.NotAfter):
			why += "the last one ends on " + have.NotAfter.UTC().Format(time.DateOnly)
		default:
			p.Out.of(have, text)
			return p, nil
		}
	}
	c, text, err := sign(want, issuer, pub, key, now, in.Days)
	if err != nil {
		return p, sdk.Errorf("local_file", "%s: %v", in.Dest, err)
	}
	p.Out.of(c, text)
	return p, made(e, &p, p.Out.Path, why, text, 0o644, have != nil, write)
}

// sameNames compares the names and the addresses, in any order.
func sameNames(a, b *x509.Certificate) bool {
	all := func(c *x509.Certificate) []string {
		out := slices.Clone(c.DNSNames)
		for _, ip := range c.IPAddresses {
			out = append(out, ip.String())
		}
		slices.Sort(out)
		return slices.Compact(out)
	}
	return slices.Equal(all(a), all(b))
}
