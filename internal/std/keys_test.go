package std_test

import (
	"bytes"
	"crypto"
	"crypto/ecdsa"
	"crypto/ed25519"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/rsa"
	"crypto/x509"
	"encoding/pem"
	"fmt"
	"io/fs"
	"math/big"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"golang.org/x/crypto/ssh"

	"github.com/dihedron/sidera/internal/plugin"
	"github.com/dihedron/sidera/internal/std"
)

// project reads a file of the bench's project; "" if there is none.
func (b *bench) project(name string) string {
	b.t.Helper()
	got, err := os.ReadFile(filepath.Join(b.env.Root, name))
	if err != nil && !os.IsNotExist(err) {
		b.t.Fatal(err)
	}
	return string(got)
}

// put writes a file of the bench's project.
func (b *bench) put(name, data string, perm fs.FileMode) {
	b.t.Helper()
	path := filepath.Join(b.env.Root, name)
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		b.t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(data), perm); err != nil {
		b.t.Fatal(err)
	}
}

// private checks that a file of the project is for its owner only.
func (b *bench) private(name string) {
	b.t.Helper()
	fi, err := os.Stat(filepath.Join(b.env.Root, name))
	if err != nil {
		b.t.Fatal(err)
	}
	if runtime.GOOS != "windows" && fi.Mode().Perm()&0o077 != 0 {
		b.t.Errorf("%s: mode %v", name, fi.Mode().Perm())
	}
}

// refuses checks that a call fails with a message, and changes no file.
func (b *bench) refuses(message, call string) {
	b.t.Helper()
	before := b.files()
	if got := b.eval("attempt(lambda: " + call + ").error.message"); !strings.Contains(got, message) {
		b.t.Errorf("%s: got %s, want %s", call, got, message)
	}
	if after := b.files(); after != before {
		b.t.Errorf("%s changed files:\n%s\nwere\n%s", call, after, before)
	}
}

// files lists the files of the project, but the course, with their contents.
func (b *bench) files() string {
	b.t.Helper()
	var s strings.Builder
	err := filepath.WalkDir(b.env.Root, func(path string, d fs.DirEntry, err error) error {
		if err != nil || !d.Type().IsRegular() || d.Name() == "main.star" {
			return err
		}
		data, err := os.ReadFile(path)
		fmt.Fprintf(&s, "%s %q\n", path, data)
		return err
	})
	if err != nil {
		b.t.Fatal(err)
	}
	return s.String()
}

func publicPEM(t testing.TB, key crypto.PublicKey) string {
	t.Helper()
	der, err := x509.MarshalPKIXPublicKey(key)
	if err != nil {
		t.Fatal(err)
	}
	return string(pem.EncodeToMemory(&pem.Block{Type: "PUBLIC KEY", Bytes: der}))
}

func ecKey(t testing.TB, c elliptic.Curve) *ecdsa.PrivateKey {
	t.Helper()
	k, err := ecdsa.GenerateKey(c, rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	return k
}

func parse(t testing.TB, text string) *x509.Certificate {
	t.Helper()
	block, _ := pem.Decode([]byte(text))
	if block == nil {
		t.Fatalf("no PEM in %q", text)
	}
	c, err := x509.ParseCertificate(block.Bytes)
	if err != nil {
		t.Fatal(err)
	}
	return c
}

// issue makes a certificate with dates of its own, as a run long ago did.
func issue(t testing.TB, c, parent *x509.Certificate, pub crypto.PublicKey, key crypto.Signer) string {
	t.Helper()
	c.SerialNumber = big.NewInt(7)
	if parent == nil {
		parent = c
	}
	der, err := x509.CreateCertificate(rand.Reader, c, parent, pub, key)
	if err != nil {
		t.Fatal(err)
	}
	return string(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}))
}

func keyPEM(t testing.TB, key crypto.Signer) string {
	t.Helper()
	der, err := x509.MarshalPKCS8PrivateKey(key)
	if err != nil {
		t.Fatal(err)
	}
	return string(pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: der}))
}

func TestSSHKey(t *testing.T) {
	b := newBench(t)
	const call = `local.ssh_key(dest = "secrets/id", comment = "lab")`
	b.mode = "check"
	b.want(`[True, False]`, call+".changed", `is_known(`+call+`.out.public_key)`)
	if b.files() != "" {
		t.Fatalf("a simulation wrote %s", b.files())
	}
	b.mode = ""
	diff := b.eval(call + ".diff")
	if diff != `["+ secrets/id: a new key\n+ secrets/id.pub: its public key\n"]` {
		t.Errorf("diff %s", diff)
	}
	key, pub := b.project("secrets/id"), strings.TrimSpace(b.project("secrets/id.pub"))
	signer, err := ssh.ParsePrivateKey([]byte(key))
	if err != nil {
		t.Fatal(err)
	}
	if want := strings.TrimSpace(string(ssh.MarshalAuthorizedKey(signer.PublicKey()))) + " lab"; pub != want || !strings.HasPrefix(pub, "ssh-ed25519 ") {
		t.Errorf("public key %q, want %q", pub, want)
	}
	b.private("secrets/id")
	b.private("secrets")
	b.want("[False, "+strconv.Quote(pub)+`, "secrets/id"]`, call+".changed", call+".out.public_key", call+".out.path")
	if b.project("secrets/id") != key {
		t.Error("the key was replaced")
	}

	// a run cut short after the key; a key that others can read
	if err := os.Remove(filepath.Join(b.env.Root, "secrets/id.pub")); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(filepath.Join(b.env.Root, "secrets/id"), 0o644); err != nil {
		t.Fatal(err)
	}
	b.want("[True, "+strconv.Quote(pub)+", False]", call+".changed", call+".out.public_key", call+".changed")
	b.private("secrets/id")

	// a key with a passphrase, of another kind
	block, err := ssh.MarshalPrivateKeyWithPassphrase(ecKey(t, elliptic.P256()), "", []byte("hush"))
	if err != nil {
		t.Fatal(err)
	}
	b.put("locked", string(pem.EncodeToMemory(block)), 0o600)
	b.want(`["ecdsa-sha2-nistp256", False]`, `local.ssh_key(dest = "locked").out.public_key.split(" ")[0]`, `local.ssh_key(dest = "locked").changed`)

	// the kind that also signs with ML-DSA; one kind never takes the place of the other
	const hybrid = `local.ssh_key(dest = "hybrid", type = "mldsa44-ed25519")`
	b.want(`[True, "ssh-mldsa44-ed25519", False]`, hybrid+".changed", hybrid+`.out.public_key.split(" ")[0]`, hybrid+".changed")
	if _, err := ssh.ParsePrivateKey([]byte(b.project("hybrid"))); err != nil {
		t.Error(err)
	}
	b.refuses("holds a key of type ssh-mldsa44-ed25519, not ed25519", `local.ssh_key(dest = "hybrid")`)
	b.refuses("holds a key of type ssh-ed25519, not mldsa44-ed25519", `local.ssh_key(dest = "secrets/id", type = "mldsa44-ed25519")`)
	b.refuses("holds a key of type ecdsa-sha2-nistp256", `local.ssh_key(dest = "locked", type = "mldsa44-ed25519")`)

	b.put("text", "hush hush\n", 0o600)
	b.put("empty", "", 0o600)
	b.put("other", key, 0o600)
	b.put("other.pub", b.project("locked.pub"), 0o644)
	b.refuses("not a private key of SSH", `local.ssh_key(dest = "text")`)
	b.refuses("not a file of 1 to 65536 bytes", `local.ssh_key(dest = "empty")`)
	b.refuses("is not the public key of", `local.ssh_key(dest = "other")`)
	b.refuses("want one line", `local.ssh_key(dest = "new", comment = "a\nssh-ed25519 AAAA")`)
	b.confined(func(dest string) string { return `local.ssh_key(dest = ` + dest + `)` })
}

// confined checks that call writes nothing outside the project.
func (b *bench) confined(call func(dest string) string) {
	b.t.Helper()
	outside := b.t.TempDir()
	if err := os.Symlink(outside, filepath.Join(b.env.Root, "out")); err != nil {
		b.t.Fatal(err)
	}
	for _, dest := range []string{"../x", filepath.Join(outside, "x"), "", ".", "a/../../x"} {
		b.refuses("not a path inside the project", call(strconv.Quote(dest)))
	}
	b.refuses("out/x", call(`"out/x"`))
	if es, _ := os.ReadDir(outside); len(es) != 0 {
		b.t.Errorf("written outside the project: %v", es)
	}
	left, err := filepath.Glob(filepath.Join(b.env.Root, "*", ".*.sidera-*"))
	if err != nil || len(left) != 0 {
		b.t.Errorf("temporary files left: %v, %v", left, err)
	}
}

func TestPassword(t *testing.T) {
	b := newBench(t)
	const call = `local.password(dest = "secrets/db")`
	b.mode = "check"
	b.want(`[True]`, call+".changed")
	if b.files() != "" {
		t.Fatalf("a simulation wrote %s", b.files())
	}
	b.mode = ""
	diff := b.eval(call + ".diff")
	first := b.project("secrets/db")
	if !regexp.MustCompile(`^[A-Za-z0-9]{32}$`).MatchString(first) || strings.Contains(diff, first) || diff != `["+ secrets/db: a new password\n"]` {
		t.Errorf("password of %d bytes, diff %s", len(first), diff)
	}
	b.private("secrets/db")
	b.want(`[False, "secrets/db", False]`, call+".changed", call+".out.path", `local.password(dest = "secrets/db", length = 64).changed`)
	b.eval(`local.password(dest = "secrets/other", length = 16)`)
	if other := b.project("secrets/other"); len(other) != 16 || b.project("secrets/db") != first {
		t.Errorf("%d bytes, want 16; the first is kept: %t", len(other), b.project("secrets/db") == first)
	}
	b.put("mine", "correct horse\n", 0o644)
	b.want(`[True, False]`, `local.password(dest = "mine").changed`, `local.password(dest = "mine").changed`)
	b.private("mine")
	if b.project("mine") != "correct horse\n" {
		t.Error("a chosen password was replaced")
	}
	b.put("empty", "", 0o600)
	b.refuses("not a file of 1 to 65536 bytes", `local.password(dest = "empty")`)
	b.refuses("want 16 to 128", `local.password(dest = "new", length = 15)`)
	b.refuses("want 16 to 128", `local.password(dest = "new", length = 129)`)
	b.confined(func(dest string) string { return `local.password(dest = ` + dest + `)` })
}

func TestCA(t *testing.T) {
	b := newBench(t)
	const call = `local.ca(dest = "secrets/ca", name = "lab CA")`
	b.mode = "check"
	b.want(`[True, False]`, call+".changed", `is_known(`+call+`.out.certificate)`)
	if b.files() != "" {
		t.Fatalf("a simulation wrote %s", b.files())
	}
	b.mode = ""
	b.want(`["+ secrets/ca.key: the key of a new CA\n+ secrets/ca.crt: its certificate\n", False, True]`, call+".diff", call+".changed",
		call+`.out.certificate == local.read(src = "secrets/ca.crt").out.content`)
	key, text := b.project("secrets/ca.key"), b.project("secrets/ca.crt")
	b.private("secrets/ca.key")
	c := parse(t, text)
	if life := time.Until(c.NotAfter); !c.IsCA || !c.MaxPathLenZero || c.Subject.CommonName != "lab CA" || life < 3649*24*time.Hour || life > 3651*24*time.Hour || c.CheckSignatureFrom(c) != nil {
		t.Errorf("a strange CA: %+v", c)
	}

	// the certificate is lost, or old: again, for the same key
	if err := os.Remove(filepath.Join(b.env.Root, "secrets/ca.crt")); err != nil {
		t.Fatal(err)
	}
	b.want(`[True, False]`, call+".changed", call+".changed")
	own := ecKey(t, elliptic.P256())
	old := func(name string, left time.Duration) *x509.Certificate {
		n := &x509.Certificate{BasicConstraintsValid: true, IsCA: true, KeyUsage: x509.KeyUsageCertSign, NotBefore: time.Now().Add(-100 * 24 * time.Hour), NotAfter: time.Now().Add(left)}
		n.Subject.CommonName = name
		return n
	}
	b.put("old.key", keyPEM(t, own), 0o600)
	b.put("old.crt", issue(t, old("old", 40*24*time.Hour), nil, own.Public(), own), 0o644)
	b.want(`[True, False]`, `local.ca(dest = "old", name = "old").changed`, `local.ca(dest = "old", name = "old").changed`)
	if n := parse(t, b.project("old.crt")); !own.PublicKey.Equal(n.PublicKey) || time.Until(n.NotAfter) < 3000*24*time.Hour || b.project("old.key") != keyPEM(t, own) {
		t.Errorf("not renewed for the same key: %v", n.NotAfter)
	}
	// one that openssl made: clients find it by its name and key identifier, byte
	// for byte, from the certificates that it signed before
	theirs := old("", 40*24*time.Hour)
	theirs.RawSubject = []byte("\x30\x10\x31\x0e\x30\x0c\x06\x03\x55\x04\x03\x0c\x05their")
	theirs.SubjectKeyId = []byte("not as Go computes it")
	b.put("theirs.key", keyPEM(t, own), 0o600)
	b.put("theirs.crt", issue(t, theirs, nil, own.Public(), own), 0o644)
	b.want(`[True]`, `local.ca(dest = "theirs", name = "their").changed`)
	if n := parse(t, b.project("theirs.crt")); !bytes.Equal(n.RawSubject, theirs.RawSubject) || !bytes.Equal(n.SubjectKeyId, theirs.SubjectKeyId) {
		t.Errorf("renewed as another CA: subject %x, key identifier %q", n.RawSubject, n.SubjectKeyId)
	}
	b.put("young.key", keyPEM(t, own), 0o600)
	b.put("young.crt", issue(t, old("young", 60*24*time.Hour), nil, own.Public(), own), 0o644)
	b.want(`[False]`, `local.ca(dest = "young", name = "young").changed`)

	// an intermediate CA is used to its end, and is not renewed
	parent := ecKey(t, elliptic.P256())
	root := old("root", 1000*24*time.Hour)
	b.put("sub.key", keyPEM(t, own), 0o600)
	b.put("sub.crt", issue(t, old("sub", 24*time.Hour), root, own.Public(), parent), 0o644)
	b.want(`[False]`, `local.ca(dest = "sub", name = "sub").changed`)
	b.put("sub.crt", issue(t, old("sub", -24*time.Hour), root, own.Public(), parent), 0o644)
	b.refuses("another CA signed it", `local.ca(dest = "sub", name = "sub")`)

	b.refuses(`is the CA \"lab CA\", not \"other\"`, `local.ca(dest = "secrets/ca", name = "other")`)
	b.put("lost.crt", text, 0o644)
	b.refuses("put the key back", `local.ca(dest = "lost", name = "lab CA")`)
	b.put("mixed.key", keyPEM(t, own), 0o600)
	b.put("mixed.crt", text, 0o644)
	b.refuses("not the certificate of a CA with the key", `local.ca(dest = "mixed", name = "lab CA")`)
	b.put("junk.key", "hush hush", 0o600)
	b.refuses("not the PEM of a key", `local.ca(dest = "junk", name = "x")`)
	b.put("junk.key", "-----BEGIN PRIVATE KEY-----\naHVzaA==\n-----END PRIVATE KEY-----\n", 0o600)
	b.refuses("not a private key without a passphrase", `local.ca(dest = "junk", name = "x")`)
	b.refuses("want 1 to 64", `local.ca(dest = "new", name = "")`)
	b.refuses("days 0", `local.ca(dest = "new", name = "x", days = 0)`)
	if strings.Contains(b.eval(call), strings.Split(key, "\n")[1]) {
		t.Error("the answer holds the key")
	}
	b.confined(func(dest string) string { return `local.ca(name = "x", dest = ` + dest + `)` })
}

func TestCertificate(t *testing.T) {
	b := newBench(t)
	host := ecKey(t, elliptic.P256())
	pub := strconv.Quote(publicPEM(t, host.Public()))
	of := func(dest, more string) string {
		return `local.certificate(dest = "` + dest + `", ca = "secrets/ca", ` + more + `)`
	}
	args := `public_key = ` + pub + `, name = "db1", names = ["db1.lan", "localhost", "db1"], addresses = ["10.0.0.1", "::1"]`
	call := of("secrets/db1.crt", args)
	b.mode = "check" // before there is a CA
	b.want(`[True, True, False]`, `local.ca(dest = "secrets/ca", name = "lab CA").changed`, call+".changed", `is_known(`+call+`.out.certificate)`)
	b.mode = ""
	b.refuses("make it with local.ca", call)
	b.want(`[True, True, "+ secrets/db2.crt: a certificate for db1\n", False]`, `local.ca(dest = "secrets/ca", name = "lab CA").changed`, call+".changed", of("secrets/db2.crt", args)+".diff", call+".changed")
	issuer := parse(t, b.project("secrets/ca.crt"))
	pool := x509.NewCertPool()
	pool.AddCert(issuer)
	c := parse(t, b.project("secrets/db1.crt"))
	for _, name := range []string{"db1", "db1.lan", "localhost", "10.0.0.1", "::1"} {
		for _, use := range []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth, x509.ExtKeyUsageClientAuth} {
			if _, err := c.Verify(x509.VerifyOptions{DNSName: name, Roots: pool, KeyUsages: []x509.ExtKeyUsage{use}}); err != nil {
				t.Errorf("%s: %v", name, err)
			}
		}
	}
	if !host.PublicKey.Equal(c.PublicKey) || c.IsCA || !slices.Equal(c.DNSNames, []string{"db1", "db1.lan", "localhost"}) || c.KeyUsage != x509.KeyUsageDigitalSignature {
		t.Errorf("a strange certificate: %+v", c)
	}
	if want := c.NotAfter.UTC().Format(time.RFC3339); b.eval(call+".out.expires") != `["`+want+`"]` {
		t.Errorf("expires: want %s", want)
	}
	// the order of the names is nothing
	b.want(`[False]`, of("secrets/db1.crt", `public_key = `+pub+`, name = "db1", names = ["localhost", "db1.lan"], addresses = ["::1", "10.0.0.1"]`)+".changed")

	// made again: another key, other names, the end near
	other := strconv.Quote(publicPEM(t, ecKey(t, elliptic.P384()).Public()))
	b.want(`["+ secrets/db2.crt: again: the public key is another\n", "+ secrets/db2.crt: again: its names or addresses are others\n", False]`,
		of("secrets/db2.crt", strings.Replace(args, pub, other, 1))+".diff",
		of("secrets/db2.crt", `name = "db2", public_key = `+other)+".diff",
		of("secrets/db2.crt", `name = "db2", public_key = `+other)+".changed")
	caBlock, _ := pem.Decode([]byte(b.project("secrets/ca.key")))
	caKey, err := x509.ParsePKCS8PrivateKey(caBlock.Bytes)
	if err != nil {
		t.Fatal(err)
	}
	old := func(left time.Duration) *x509.Certificate {
		n := &x509.Certificate{DNSNames: []string{"db3"}, NotBefore: time.Now().Add(-100 * 24 * time.Hour), NotAfter: time.Now().Add(left)}
		n.Subject.CommonName = "db3"
		return n
	}
	db3 := of("secrets/db3.crt", `name = "db3", public_key = `+pub)
	b.put("secrets/db3.crt", issue(t, old(60*24*time.Hour), issuer, host.Public(), caKey.(crypto.Signer)), 0o644)
	b.want(`[False]`, db3+".changed")
	b.put("secrets/db3.crt", issue(t, old(40*24*time.Hour), issuer, host.Public(), caKey.(crypto.Signer)), 0o644)
	b.want(`[True, False]`, db3+".changed", db3+".changed")

	// never longer than its CA, and then not again at each run
	b.want(`[True, True, False]`, `local.ca(dest = "short", name = "short", days = 10).changed`,
		`local.certificate(dest = "s.crt", ca = "short", name = "s", public_key = `+pub+`).changed`,
		`local.certificate(dest = "s.crt", ca = "short", name = "s", public_key = `+pub+`).changed`)
	if s, ca := parse(t, b.project("s.crt")), parse(t, b.project("short.crt")); !s.NotAfter.Equal(ca.NotAfter) {
		t.Errorf("the certificate ends on %v, its CA on %v", s.NotAfter, ca.NotAfter)
	}

	// the other kinds of keys
	rsaKey, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	ed, _, _ := ed25519.GenerateKey(nil)
	for i, k := range []crypto.PublicKey{rsaKey.Public(), ed} {
		b.want(`[True]`, of(fmt.Sprintf("k%d.crt", i), `name = "k", public_key = `+strconv.Quote(publicPEM(t, k)))+".changed")
	}
	if parse(t, b.project("k0.crt")).KeyUsage&x509.KeyUsageKeyEncipherment == 0 {
		t.Error("RSA without key encipherment")
	}

	b.refuses("another CA than", `local.certificate(dest = "s.crt", ca = "secrets/ca", name = "s", public_key = `+pub+`)`)
	b.put("text.crt", "mine", 0o644)
	b.refuses("not the PEM of a certificate", of("text.crt", `name = "a", public_key = `+pub))
	short := &rsa.PublicKey{N: new(big.Int).Lsh(big.NewInt(1), 1023), E: 65537}
	for text, want := range map[string]string{
		"":                                "one PEM block",
		publicPEM(t, host.Public()) + "x": "one PEM block",
		keyPEM(t, host):                   "one PEM block",
		"-----BEGIN PUBLIC KEY-----\naHVzaA==\n-----END PUBLIC KEY-----\n": "public_key: ",
		publicPEM(t, ecKey(t, elliptic.P224()).Public()):                   "want ECDSA from 256 bits",
		publicPEM(t, short): "RSA from 2048",
	} {
		b.refuses(want, of("new.crt", `name = "a", public_key = `+strconv.Quote(text)))
	}
	for more, want := range map[string]string{
		`name = ""`:                                    "want a DNS name",
		`name = "a b"`:                                 "want a DNS name",
		`name = "a", names = ["*.*.lan"]`:              "want a DNS name",
		`name = "a", names = ["10.0.0.1\n"]`:           "want a DNS name",
		`name = "a", addresses = ["10.0.0"]`:           "want an IP address",
		`name = "a", addresses = ["fe80::1%eth0"]`:     "want an IP address",
		`name = "a", days = 0`:                         "days 0",
		`name = "` + strings.Repeat("a.", 40) + `lan"`: "longer than 64",
	} {
		b.refuses(want, of("new.crt", more+`, public_key = `+pub))
	}
	b.want(`[True]`, of("wild.crt", `name = "*.lab.lan", public_key = `+pub)+".changed")
	b.confined(func(dest string) string {
		return `local.certificate(ca = "secrets/ca", name = "a", public_key = ` + pub + `, dest = ` + dest + `)`
	})
}

// The marks of the operations of std, by .specs/sidera-operation-marks.md §2.
func TestMarks(t *testing.T) {
	set, err := plugin.Embed(t.Context(), std.Plugin(std.Env{}), plugin.Options{Manifests: true})
	if err != nil {
		t.Fatal(err)
	}
	defer set.Close()
	marks := map[string][]string{}
	for _, o := range set.Operations() {
		marks[o.Effect()] = append(marks[o.Effect()], o.Name())
		if o.Desc.GetClaimed() {
			marks["claimed"] = append(marks["claimed"], o.Name())
		}
		if o.Desc.GetChangesController() {
			marks["controller"] = append(marks["controller"], o.Name())
		}
	}
	for mark, want := range map[string]string{
		"reads":      "cmd.query conn.ping disk.list facts.gather facts.getent facts.tools file.find file.read file.stat http.get local.read",
		"acts":       "cmd.raw cmd.run cmd.sh file.tempdir http.request service.reload service.restart system.reboot",
		"claimed":    "cmd.ensure cmd.query",
		"controller": "file.fetch",
	} {
		slices.Sort(marks[mark])
		if got := strings.Join(marks[mark], " "); got != want {
			t.Errorf("%s: got %s, want %s", mark, got, want)
		}
	}
}
