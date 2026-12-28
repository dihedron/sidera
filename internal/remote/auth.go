package remote

import (
	"bytes"
	"errors"
	"fmt"
	"io/fs"
	"net"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"

	"golang.org/x/crypto/ssh"
	"golang.org/x/crypto/ssh/agent"
	"golang.org/x/crypto/ssh/knownhosts"

	"github.com/dihedron/sidera/internal/event"
	"github.com/dihedron/sidera/internal/lang"
)

// hostKeyError is a host key that is not the expected one: waiting or trying
// again does not help.
type hostKeyError struct{ msg string }

func (e *hostKeyError) Error() string { return e.msg }

var (
	plainAlgorithms = []string{
		ssh.KeyAlgoED25519, ssh.KeyAlgoECDSA256, ssh.KeyAlgoECDSA384, ssh.KeyAlgoECDSA521,
		ssh.KeyAlgoRSASHA512, ssh.KeyAlgoRSASHA256,
		// last: a new host is recorded with a key that older clients can read
		ssh.KeyAlgoMLDSA44Ed25519, ssh.KeyAlgoMLDSA44, ssh.KeyAlgoMLDSA65, ssh.KeyAlgoMLDSA87,
	}
	certAlgorithms = []string{
		ssh.CertAlgoED25519v01, ssh.CertAlgoECDSA256v01, ssh.CertAlgoECDSA384v01, ssh.CertAlgoECDSA521v01,
		ssh.CertAlgoRSASHA512v01, ssh.CertAlgoRSASHA256v01,
	}
)

// home expands a leading "~/".
func home(path string) (string, error) {
	rest, ok := strings.CutPrefix(path, "~/")
	if !ok {
		return path, nil
	}
	dir, err := os.UserHomeDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(dir, rest), nil
}

// hostKeys checks host keys against known_hosts files.
type hostKeys struct {
	files     []string
	acceptNew bool
	noRecord  bool // accepted keys hold for this run only: nothing is written
	events    lang.Events

	mu     sync.Mutex
	pinned map[string]ssh.PublicKey // by address, with noRecord

	check ssh.HostKeyCallback
	certs bool // a file has a @cert-authority
}

// load reads the files; those that do not exist are skipped.
func (k *hostKeys) load() error {
	var files []string
	k.certs = false
	for _, f := range k.files {
		b, err := os.ReadFile(f) //nolint:gosec // the operator names the files
		if errors.Is(err, fs.ErrNotExist) {
			continue
		}
		if err != nil {
			return fmt.Errorf("known hosts: %w", err)
		}
		files = append(files, f)
		k.certs = k.certs || strings.Contains(string(b), "@cert-authority")
	}
	var err error
	if k.check, err = knownhosts.New(files...); err != nil {
		return fmt.Errorf("known hosts: %w", err)
	}
	return nil
}

// anyKey stands for a key no file has, to ask which ones they do have.
type anyKey struct{}

func (anyKey) Type() string                        { return "any" }
func (anyKey) Marshal() []byte                     { return nil }
func (anyKey) Verify([]byte, *ssh.Signature) error { return errors.New("not a key") }

// algorithms orders the host key algorithms: those of the keys known for the
// host come first, so that a server with several shows the known one.
func (k *hostKeys) algorithms(addr string) []string {
	var out []string
	if k.certs {
		out = append(out, certAlgorithms...)
	}
	var unknown *knownhosts.KeyError
	if errors.As(k.check(addr, noAddr{}, anyKey{}), &unknown) {
		for _, w := range unknown.Want {
			switch typ := w.Key.Type(); typ {
			case ssh.KeyAlgoRSA:
				out = append(out, ssh.KeyAlgoRSASHA512, ssh.KeyAlgoRSASHA256)
			default:
				if slices.Contains(plainAlgorithms, typ) {
					out = append(out, typ)
				}
			}
		}
	}
	for _, a := range plainAlgorithms {
		if !slices.Contains(out, a) {
			out = append(out, a)
		}
	}
	return out
}

// noAddr is the remote address of a check by name.
type noAddr struct{}

func (noAddr) Network() string { return "tcp" }
func (noAddr) String() string  { return "0.0.0.0:0" }

// verify is the host key callback of one connection.
func (k *hostKeys) verify(host, addr string, key ssh.PublicKey) error {
	err := k.check(addr, noAddr{}, key)
	if err == nil {
		return nil
	}
	if cert, ok := key.(*ssh.Certificate); ok {
		// as OpenSSH does: without a trusted CA, the certified key counts as
		// a plain one, whose possession the server proved all the same
		certErr := err
		key = cert.Key
		if err = k.check(addr, noAddr{}, key); err == nil {
			return nil
		}
		var ke *knownhosts.KeyError
		if errors.As(err, &ke) && len(ke.Want) == 0 {
			// When a trusted CA matched the host and rejected the certificate
			// (expired, wrong principal, invalid signature), never pin the raw
			// key under --accept-new-hostkeys. Without a CA for the host, its
			// key is as good as any new one. The library has no type for that
			// error: if its text changes, TestCertificates fails, and a new
			// host is refused rather than accepted.
			noCA := strings.Contains(certErr.Error(), "no authorities for hostname")
			if !k.acceptNew || !noCA {
				return &hostKeyError{fmt.Sprintf("the host certificate of %s is not trusted: %v", addr, certErr)}
			}
		}
	}
	print := ssh.FingerprintSHA256(key)
	var ke *knownhosts.KeyError
	switch {
	case !errors.As(err, &ke):
		return &hostKeyError{fmt.Sprintf("the host key %s of %s is refused: %v", print, addr, err)}
	case len(ke.Want) > 0:
		w := ke.Want[0]
		return &hostKeyError{fmt.Sprintf("the host key %s of %s is not the known one (%s:%d): the host was reinstalled, or someone is between you and it", print, addr, w.Filename, w.Line)}
	case !k.acceptNew:
		return &hostKeyError{fmt.Sprintf("the host key %s of %s is unknown: add it to %s, or accept it with --accept-new-hostkeys", print, addr, k.files[0])}
	}
	return k.accept(host, addr, key)
}

// pinnedAlgorithms are the host key algorithms of the keys a host_key gives:
// the server may show no other.
func pinnedAlgorithms(keys []ssh.PublicKey) []string {
	var out []string
	for _, k := range keys {
		algos := []string{k.Type()}
		if k.Type() == ssh.KeyAlgoRSA {
			algos = []string{ssh.KeyAlgoRSASHA512, ssh.KeyAlgoRSASHA256} // never SHA-1
		}
		for _, a := range algos {
			if !slices.Contains(out, a) {
				out = append(out, a)
			}
		}
	}
	return out
}

// verifyPinned checks the key of a host that has a host_key; known_hosts
// plays no part.
func verifyPinned(keys []ssh.PublicKey, addr string, key ssh.PublicKey) error {
	for _, k := range keys {
		if bytes.Equal(k.Marshal(), key.Marshal()) {
			return nil
		}
	}
	return &hostKeyError{fmt.Sprintf("the host key %s of %s is not one of its host_key: the key given is stale, or someone is between you and it", ssh.FingerprintSHA256(key), addr)}
}

// accept records a new key in the first file and says so.
func (k *hostKeys) accept(host, addr string, key ssh.PublicKey) error {
	if k.noRecord {
		return k.pin(host, addr, key)
	}
	file := k.files[0]
	if err := os.MkdirAll(filepath.Dir(file), 0o700); err != nil {
		return fmt.Errorf("known hosts: %w", err)
	}
	f, err := os.OpenFile(file, os.O_RDWR|os.O_APPEND|os.O_CREATE, 0o600) //nolint:gosec // the operator names the file
	if err != nil {
		return fmt.Errorf("known hosts: %w", err)
	}
	line := knownhosts.Line([]string{knownhosts.Normalize(addr)}, key) + "\n"
	// a last line without its end would swallow this one
	if fi, serr := f.Stat(); serr == nil && fi.Size() > 0 {
		last := make([]byte, 1)
		if _, rerr := f.ReadAt(last, fi.Size()-1); rerr == nil && last[0] != '\n' {
			line = "\n" + line
		}
	}
	_, err = f.WriteString(line)
	if err := errors.Join(err, f.Close()); err != nil {
		return fmt.Errorf("known hosts: %w", err)
	}
	if err := k.load(); err != nil {
		return err
	}
	if k.events == nil {
		return nil
	}
	return k.events.Emit("", event.Warn, map[string]any{
		"msg": "accepted a new host key", "host": host, "address": addr, "key": key.Type(), "fingerprint": ssh.FingerprintSHA256(key), "file": file,
	})
}

// pin accepts a new host key for the run only, as a simulation does: the
// first key seen for an address is the one every later connection must show.
func (k *hostKeys) pin(host, addr string, key ssh.PublicKey) error {
	k.mu.Lock()
	known, seen := k.pinned[addr]
	if !seen {
		if k.pinned == nil {
			k.pinned = map[string]ssh.PublicKey{}
		}
		k.pinned[addr] = key
	}
	k.mu.Unlock()
	if seen {
		if !bytes.Equal(known.Marshal(), key.Marshal()) {
			return &hostKeyError{fmt.Sprintf("the host key %s of %s is not the one it showed earlier in this run (%s): someone may be between you and it", ssh.FingerprintSHA256(key), addr, ssh.FingerprintSHA256(known))}
		}
		return nil
	}
	if k.events == nil {
		return nil
	}
	return k.events.Emit("", event.Warn, map[string]any{
		"msg": "accepted a new host key for this run only", "host": host, "address": addr, "key": key.Type(), "fingerprint": ssh.FingerprintSHA256(key),
	})
}

// defaultIdentities are the key files tried when none is configured.
var defaultIdentities = []string{"~/.ssh/id_ed25519", "~/.ssh/id_ecdsa", "~/.ssh/id_rsa"}

// credentials are the operator's keys.
type credentials struct {
	files []ssh.Signer
	agent agent.ExtendedAgent
	conn  net.Conn
	notes []string // why a key is not used, for a login that fails
}

// loadCredentials reads the key files, with the certificates next to them
// (FILE-cert.pub), and connects to the agent.
func loadCredentials(identities []string, socket string) (*credentials, error) {
	c := &credentials{}
	given := len(identities) > 0
	if !given {
		identities = defaultIdentities
	}
	for _, name := range identities {
		signers, err := c.read(name)
		switch {
		case err == nil:
			c.files = append(c.files, signers...)
		case given:
			return nil, err
		case !errors.Is(err, fs.ErrNotExist):
			// nobody asked for this one: it matters only if a login fails
			c.notes = append(c.notes, err.Error())
		}
	}
	if socket != "" {
		conn, err := net.Dial("unix", socket)
		if err != nil {
			c.notes = append(c.notes, "no ssh-agent: "+err.Error())
			return c, nil
		}
		c.conn, c.agent = conn, agent.NewClient(conn)
	}
	return c, nil
}

// read reads a key file and the certificate next to it.
func (c *credentials) read(name string) ([]ssh.Signer, error) {
	path, err := home(name)
	if err != nil {
		return nil, fmt.Errorf("SSH key %s: %w", name, err)
	}
	b, err := os.ReadFile(path) //nolint:gosec // the operator names the files
	if err != nil {
		return nil, fmt.Errorf("SSH key: %w", err)
	}
	signer, err := ssh.ParsePrivateKey(b)
	var locked *ssh.PassphraseMissingError
	if errors.As(err, &locked) {
		c.notes = append(c.notes, name+" has a passphrase: add it to ssh-agent")
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("SSH key %s: %w", name, err)
	}
	b, err = os.ReadFile(path + "-cert.pub") //nolint:gosec // next to the key
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return nil, fmt.Errorf("SSH certificate: %w", err)
	}
	if err == nil {
		pub, _, _, _, err := ssh.ParseAuthorizedKey(b)
		if err != nil {
			return nil, fmt.Errorf("SSH certificate %s-cert.pub: %w", name, err)
		}
		cert, ok := pub.(*ssh.Certificate)
		if !ok {
			return nil, fmt.Errorf("SSH certificate %s-cert.pub: it is a plain key", name)
		}
		cs, err := ssh.NewCertSigner(cert, signer)
		if err != nil {
			return nil, fmt.Errorf("SSH certificate %s-cert.pub: %w", name, err)
		}
		return []ssh.Signer{cs, signer}, nil
	}
	return []ssh.Signer{signer}, nil
}

// signers is every key to offer, files first.
func (c *credentials) signers() ([]ssh.Signer, error) {
	out := slices.Clone(c.files)
	if c.agent != nil {
		ss, err := c.agent.Signers()
		if err != nil && len(out) == 0 {
			return nil, fmt.Errorf("ssh-agent: %w", err)
		}
		out = append(out, ss...)
	}
	return out, nil
}

// close ends the connection to the SSH agent, if there is one.
func (c *credentials) close() {
	if c.conn != nil {
		_ = c.conn.Close()
	}
}
