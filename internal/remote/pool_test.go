package remote

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/rsa"
	"errors"
	"fmt"
	"io"
	"maps"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"golang.org/x/crypto/ssh"
	"golang.org/x/crypto/ssh/agent"
	"golang.org/x/crypto/ssh/knownhosts"

	"github.com/dihedron/sidera/internal/event"
	"github.com/dihedron/sidera/internal/fleet"
	"github.com/dihedron/sidera/internal/lang"
	"github.com/dihedron/sidera/internal/secret"
	pluginv1 "github.com/dihedron/sidera/pkg/plugin/v1"
)

type events struct {
	mu  sync.Mutex
	all []string
}

func (e *events) Emit(_ string, typ event.Type, attrs map[string]any) error {
	e.mu.Lock()
	defer e.mu.Unlock()
	a := maps.Clone(attrs)
	e.all = append(e.all, fmt.Sprintf("%s %v", typ, a["msg"]))
	return nil
}

func (e *events) String() string {
	e.mu.Lock()
	defer e.mu.Unlock()
	return strings.Join(e.all, "; ")
}

// bed is a server, a key it accepts and a lease directory.
type bed struct {
	*server
	key   string
	lease string
	known string
}

func newBed(t *testing.T) *bed {
	t.Helper()
	shells(t)
	host, _ := newSigner(t)
	user, priv := newSigner(t)
	s := serve(t, host, "", user.PublicKey())
	b := &bed{server: s, key: keyFile(t, priv, ""), lease: filepath.Join(t.TempDir(), "lease"), known: filepath.Join(t.TempDir(), "known_hosts")}
	b.know(t, s)
	return b
}

func (b *bed) know(t *testing.T, s *server) {
	t.Helper()
	f, err := os.OpenFile(b.known, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	_, err = f.WriteString(knownhosts.Line([]string{knownhosts.Normalize(s.addr)}, s.signer.PublicKey()) + "\n")
	if err := errors.Join(err, f.Close()); err != nil {
		t.Fatal(err)
	}
}

func (b *bed) pool(t *testing.T, change func(*Options)) (*Pool, *events) {
	t.Helper()
	ev := &events{}
	o := Options{RunID: "run-1", Identities: []string{b.key}, KnownHosts: []string{b.known}, ConnectTimeout: 5 * time.Second, Events: ev}
	if change != nil {
		change(&o)
	}
	p, err := New(o)
	if err != nil {
		t.Fatal(err)
	}
	p.leaseDir = b.lease
	t.Cleanup(p.Close)
	return p, ev
}

func (b *bed) host() *fleet.Host {
	return &fleet.Host{Name: "h", Address: "127.0.0.1", Port: b.port, User: "u"}
}

func run(p *Pool, h *fleet.Host, script string) (string, error) {
	r, err := p.Exec(context.Background(), h, "", &pluginv1.ExecRequest{Script: script})
	return string(r.GetStdout()), err
}

func TestPool(t *testing.T) {
	b := newBed(t)
	p, _ := b.pool(t, nil)
	h := b.host()
	var wg sync.WaitGroup
	for i := range 20 {
		wg.Go(func() {
			if out, err := run(p, h, fmt.Sprintf("sleep 0.1; echo %d", i)); err != nil || out != fmt.Sprintln(i) {
				t.Errorf("%q, %v", out, err)
			}
		})
	}
	wg.Wait()
	if conns, _ := b.count(); conns != 1 || b.peak > maxSessions {
		t.Errorf("%d connections, %d sessions at once", conns, b.peak)
	}
	if _, err := os.Stat(filepath.Join(b.lease, "holder")); err != nil {
		t.Errorf("no lease: %v", err)
	}

	file := filepath.Join(t.TempDir(), "f")
	data := bytes.Repeat([]byte("0123456789abcdef"), 200000)
	if err := p.Put(t.Context(), h, "", &pluginv1.PutHeader{Path: file, Mode: 0o600}, bytes.NewReader(data)); err != nil {
		t.Fatal(err)
	}
	var back bytes.Buffer
	if err := p.Get(t.Context(), h, "", file, &back); err != nil || !bytes.Equal(back.Bytes(), data) {
		t.Errorf("Get: %d bytes, %v", back.Len(), err)
	}
	for range 2 {
		if f, err := p.Features(t.Context(), h, []string{"sh", "no-such-tool"}); err != nil || f["sh"] == "" || len(f) != 1 {
			t.Errorf("%v, %v", f, err)
		}
	}

	// a bash scriptlet runs once bash is found, and the lookup is remembered
	if _, err := exec.LookPath("bash"); err == nil {
		for range 2 {
			r, err := p.Exec(t.Context(), h, "", &pluginv1.ExecRequest{Interpreter: "bash", Script: `a=(1 2); echo "${a[1]}"`})
			if err != nil || string(r.GetStdout()) != "2\n" {
				t.Errorf("bash: %v, %v", r, err)
			}
		}
		if p.hosts[h].features["bash"] == "" {
			t.Error("bash was not looked up")
		}
	}

	// a cut connection comes back at the next use
	b.drop()
	if out, err := run(p, h, "echo again"); err != nil || out != "again\n" {
		t.Errorf("after a cut: %q, %v", out, err)
	}
	// one that is cut while a command runs is a failure: it may have worked
	go func() { time.Sleep(300 * time.Millisecond); b.drop() }()
	if _, err := run(p, h, "sleep 5"); kindOf(err) != KindUnreachable || !strings.Contains(err.Error(), "may have done its work") {
		t.Errorf("a cut in the middle: %v", err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 300*time.Millisecond)
	defer cancel()
	start := time.Now()
	if _, err := p.Exec(ctx, h, "", &pluginv1.ExecRequest{Script: "exec sleep 10"}); !errors.Is(err, context.DeadlineExceeded) || time.Since(start) > 4*time.Second {
		t.Errorf("a deadline: %v after %s", err, time.Since(start))
	}
	p.Close()
	if _, err := os.Stat(b.lease); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("the lease is still there: %v", err)
	}
	if _, err := run(p, h, "true"); kindOf(err) != KindUnreachable {
		t.Errorf("a closed pool ran something: %v", err)
	}
}

// A host its fleet source could not reach fails as unreachable, naming
// the reason, and nothing is dialled.
// OpenBSD now and then resets a connection it has just accepted: the server has
// said nothing yet, so another try is safe.
func TestEarlyReset(t *testing.T) {
	for _, c := range []struct {
		resets, conns int
		ok            bool
	}{{1, 2, true}, {4, 5, true}, {9, 5, false}} {
		b := newBed(t)
		b.mu.Lock()
		b.reset = c.resets
		b.mu.Unlock()
		p, _ := b.pool(t, nil)
		_, err := run(p, b.host(), "true")
		if (err == nil) != c.ok || err != nil && kindOf(err) != KindUnreachable {
			t.Errorf("%d resets: %v", c.resets, err)
		}
		if n, _ := b.count(); n != c.conns {
			t.Errorf("%d resets: %d connections, want %d: %v", c.resets, n, c.conns, err)
		}
	}
}

func TestUnreachableHost(t *testing.T) {
	b := newBed(t)
	p, _ := b.pool(t, nil)
	h := &fleet.Host{Name: "x", Unreachable: "no address yet"}
	if _, err := run(p, h, "true"); kindOf(err) != KindUnreachable || !strings.Contains(err.Error(), "no address yet") {
		t.Errorf("%v", err)
	}
	if conns, _ := b.count(); conns != 0 {
		t.Errorf("%d connections", conns)
	}
}

// A resumed run gives back the lease of a host that it has nothing more to do
// on: the controller that took it is gone.
func TestHold(t *testing.T) {
	b := newBed(t)
	h := b.host()
	left := fmt.Sprintf("%d run-1 me@gone\n", time.Now().Add(leaseTTL).Unix())
	for name, holder := range map[string]string{"the run has it": left, "nobody has it": ""} {
		if holder != "" {
			if err := errors.Join(os.Mkdir(b.lease, 0o700), os.WriteFile(filepath.Join(b.lease, "holder"), []byte(holder), 0o600)); err != nil {
				t.Fatal(err)
			}
		}
		p, ev := b.pool(t, nil)
		p.Hold(h)
		p.Hold(h)
		p.Close() // at once: the lease must not stay all the same
		if _, err := os.Stat(b.lease); !errors.Is(err, os.ErrNotExist) || strings.Contains(ev.String(), "lease") {
			t.Errorf("%s: %v, %s", name, err, ev)
		}
	}

	// that of another run stays, and so does any with NoLease
	other := strings.Replace(left, "run-1", "run-2", 1)
	if err := errors.Join(os.Mkdir(b.lease, 0o700), os.WriteFile(filepath.Join(b.lease, "holder"), []byte(other), 0o600)); err != nil {
		t.Fatal(err)
	}
	p, ev := b.pool(t, nil)
	p.Hold(h)
	p.Close()
	if got, err := os.ReadFile(filepath.Join(b.lease, "holder")); err != nil || string(got) != other || !strings.Contains(ev.String(), "was not taken again") {
		t.Errorf("%q, %v, %s", got, err, ev)
	}
	before, _ := b.count()
	p, _ = b.pool(t, func(o *Options) { o.NoLease = true })
	p.Hold(h)
	p.Close()
	if after, _ := b.count(); after != before {
		t.Errorf("%d connections without leases", after-before)
	}
}

func TestLease(t *testing.T) {
	b := newBed(t)
	h := b.host()
	first, _ := b.pool(t, nil)
	if _, err := run(first, h, "true"); err != nil {
		t.Fatal(err)
	}
	second, ev := b.pool(t, func(o *Options) { o.RunID = "run-2" })
	if _, err := run(second, h, "true"); kindOf(err) != KindLeased || !strings.Contains(err.Error(), "run-1 of ") {
		t.Fatalf("two runs on one host: %v", err)
	}
	careless, _ := b.pool(t, func(o *Options) { o.RunID, o.NoLease = "run-3", true })
	if _, err := run(careless, h, "true"); err != nil {
		t.Errorf("--no-lease: %v", err)
	}
	// the controller of run-1 crashed long ago
	if err := os.WriteFile(filepath.Join(b.lease, "holder"), []byte("1000 run-1 me@here\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := run(second, h, "true"); err != nil || !strings.Contains(ev.String(), "took over the expired lease of run run-1 of me@here") {
		t.Errorf("an expired lease: %v, %s", err, ev)
	}
	// the end of run-1 must not take away the lease of run-2
	first.Close()
	if holder, err := os.ReadFile(filepath.Join(b.lease, "holder")); err != nil || !strings.Contains(string(holder), "run-2") {
		t.Errorf("%q, %v", holder, err)
	}
	second.Close()
	// left by a crash between mkdir and the write
	if err := os.Mkdir(b.lease, 0o700); err != nil {
		t.Fatal(err)
	}
	third, _ := b.pool(t, func(o *Options) { o.RunID = "run-4" })
	if _, err := run(third, h, "true"); err != nil {
		t.Errorf("an empty lease: %v", err)
	}
	if left, _ := filepath.Glob(b.lease + ".*"); len(left) != 0 {
		t.Errorf("left behind: %v", left)
	}
}

// Controllers race for a host whose lease has expired, or that has none, while
// winners release theirs at once: never two at a time.
func TestLeaseRace(t *testing.T) {
	shells(t)
	for _, expired := range []bool{true, false} {
		dir := filepath.Join(t.TempDir(), "lease")
		own := func(name string, args ...string) error {
			_, err := (&Target{Run: local()}).own(context.Background(), "", name, nil, io.Discard, args...)
			return err
		}
		if expired {
			if err := os.MkdirAll(dir, 0o700); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(dir, "holder"), []byte("1000 old me@here\n"), 0o600); err != nil {
				t.Fatal(err)
			}
		}
		var holders, wins atomic.Int32
		var wg sync.WaitGroup
		for i := range 8 {
			wg.Go(func() {
				for n := range 15 {
					id := fmt.Sprintf("r%d-%d", i, n)
					if err := own("lease_take", id, "c", "600", dir); err != nil {
						if kindOf(err) != KindLeased {
							t.Error(err)
						}
						continue
					}
					wins.Add(1)
					if holders.Add(1) != 1 {
						t.Error("two holders")
					}
					time.Sleep(5 * time.Millisecond)
					holders.Add(-1)
					if err := own("lease_release", id, dir); err != nil {
						t.Error(err)
					}
				}
			})
		}
		wg.Wait()
		if wins.Load() == 0 {
			t.Error("nobody took the lease")
		}
		if left, _ := filepath.Glob(dir + "*"); len(left) != 0 {
			t.Errorf("left behind: %v", left)
		}
	}
}

// The host is released, and somebody else wants it, between the moment a
// controller looks and its claim: a claim in the directory that was moved away
// is worth nothing.
func TestLeaseMovedAway(t *testing.T) {
	shells(t)
	dir := filepath.Join(t.TempDir(), "lease")
	// the last thing it looks at is the owner
	late := testFile("lease-late.sh")
	r, err := (&Target{Run: local()}).do(context.Background(), "", request{
		text: late + script("lease_take"), args: []string{"late", "c", "600", dir},
	}, nil, io.Discard)
	if err == nil {
		err = r.err()
	}
	if kindOf(err) != KindLeased {
		t.Errorf("got %v, want %s", err, KindLeased)
	}
	if _, err := os.Stat(filepath.Join(dir, "holder")); err == nil {
		t.Error("it wrote over the lease of the other")
	}
}

func TestLeaseScript(t *testing.T) {
	for name, sh := range shells(t) {
		t.Run(name, func(t *testing.T) {
			parent := t.TempDir()
			dir := filepath.Join(parent, "lease")
			take := func(run string) (string, error) {
				r, err := (&Target{Run: local(), shell: sh}).own(t.Context(), "", "lease_take", nil, io.Discard, run, "me@here", "600", dir)
				if err != nil {
					return "", err
				}
				return strings.TrimSpace(r.out("state") + " " + r.out("holder")), nil
			}
			holder := func(s string) {
				if err := os.WriteFile(filepath.Join(dir, "holder"), []byte(s), 0o600); err != nil {
					t.Fatal(err)
				}
			}
			for _, step := range []struct{ before, run, want string }{
				{"", "a", "taken"}, {"", "a", "renewed"}, {"1000 a x\n", "a", "taken"}, {"1001 a x\n", "b", "expired a of x"},
				{"garbage", "c", "expired unknown of unknown"}, {"99999999999 \x1b[2J evil\n", "d", "leased by run unknown"},
			} {
				if step.before != "" {
					holder(step.before)
				}
				got, err := take(step.run)
				if err != nil {
					got = err.Error()
				}
				if !strings.HasPrefix(got, step.want) {
					t.Errorf("%+v: %q", step, got)
				}
			}
			if err := os.RemoveAll(dir); err != nil {
				t.Fatal(err)
			}
			if err := os.Symlink(parent, dir); err != nil {
				t.Fatal(err)
			}
			if _, err := take("e"); kindOf(err) != KindLeased {
				t.Errorf("a link for a lease: %v", err)
			}
		})
	}
}

// The lease is renewed while the pool lives; one that another run took in the
// meantime fails the next operation.
func TestRenew(t *testing.T) {
	renew, alive := renewEvery, keepAlive
	renewEvery, keepAlive = 100*time.Millisecond, 50*time.Millisecond
	b := newBed(t)
	h := b.host()
	p, ev := b.pool(t, nil)
	t.Cleanup(func() { p.Close(); renewEvery, keepAlive = renew, alive })
	if _, err := run(p, h, "true"); err != nil {
		t.Fatal(err)
	}
	_, before := b.count()
	time.Sleep(500 * time.Millisecond)
	if _, after := b.count(); after < before+2 {
		t.Errorf("%d renewals", after-before)
	}
	for !strings.Contains(ev.String(), "was not renewed") {
		if err := os.WriteFile(filepath.Join(b.lease, "holder"), []byte("99999999999 thief x\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		time.Sleep(20 * time.Millisecond)
	}
	if _, err := run(p, h, "true"); kindOf(err) != KindLeased {
		t.Errorf("%v", err)
	}
}

func TestHostKeys(t *testing.T) {
	b := newBed(t)
	h := b.host()
	other, _ := newSigner(t)
	ca, _ := newSigner(t)
	for name, c := range map[string]struct {
		known string
		ok    bool
		want  string
	}{
		"unknown":          {"", false, "is unknown"},
		"mismatch":         {knownhosts.Line([]string{knownhosts.Normalize(b.addr)}, other.PublicKey()) + "\n", false, "is not the known one"},
		"revoked":          {"@revoked * " + string(ssh.MarshalAuthorizedKey(b.signer.PublicKey())), false, "revoked"},
		"unrelated CA":     {"@cert-authority *.example.org " + string(ssh.MarshalAuthorizedKey(ca.PublicKey())), false, "is unknown"},
		"hashed and known": {knownhosts.HashHostname(knownhosts.Normalize(b.addr)) + " " + string(ssh.MarshalAuthorizedKey(b.signer.PublicKey())), true, ""},
	} {
		t.Run(name, func(t *testing.T) {
			b := *b
			b.known = filepath.Join(t.TempDir(), "k")
			if err := os.WriteFile(b.known, []byte(c.known), 0o600); err != nil {
				t.Fatal(err)
			}
			p, _ := b.pool(t, nil)
			_, err := run(p, h, "true")
			if c.ok != (err == nil) || err != nil && (kindOf(err) != KindUnreachable || !strings.Contains(err.Error(), c.want)) {
				t.Errorf("%v", err)
			}
			// no use in waiting for the right key
			if !c.ok {
				start := time.Now()
				if err := p.Wait(t.Context(), h, lang.Condition{Kind: "ssh"}); err == nil || time.Since(start) > time.Second {
					t.Errorf("Wait: %v after %s", err, time.Since(start))
				}
			}
		})
	}

	t.Run("accept", func(t *testing.T) {
		b := *b
		b.known = filepath.Join(t.TempDir(), "ssh", "known_hosts")
		p, ev := b.pool(t, func(o *Options) { o.AcceptNew = true })
		if _, err := run(p, h, "true"); err != nil || !strings.Contains(ev.String(), "accepted a new host key") {
			t.Fatalf("%v, %s", err, ev)
		}
		p, _ = b.pool(t, nil)
		if _, err := run(p, h, "true"); err != nil {
			t.Errorf("the accepted key is not known: %v", err)
		}
		// accepting new keys never accepts a changed one
		changed := knownhosts.Line([]string{knownhosts.Normalize(b.addr)}, other.PublicKey())
		if err := os.WriteFile(b.known, []byte(changed), 0o600); err != nil {
			t.Fatal(err)
		}
		p, _ = b.pool(t, func(o *Options) { o.AcceptNew = true })
		if _, err := run(p, h, "true"); err == nil {
			t.Error("a changed key was accepted")
		}
	})

	t.Run("for the run only", func(t *testing.T) {
		b := *b
		b.known = filepath.Join(t.TempDir(), "known_hosts")
		p, ev := b.pool(t, func(o *Options) { o.AcceptNew, o.NoRecord = true, true })
		for range 2 {
			if _, err := run(p, h, "true"); err != nil || strings.Count(ev.String(), "for this run only") != 1 {
				t.Fatalf("%v, %s", err, ev)
			}
		}
		if _, err := os.Stat(b.known); !os.IsNotExist(err) {
			t.Errorf("known_hosts written: %v", err)
		}
		k := &hostKeys{noRecord: true}
		if err := k.pin("a", "a:22", other.PublicKey()); err != nil {
			t.Fatal(err)
		}
		third, _ := newSigner(t)
		if err := k.pin("a", "a:22", third.PublicKey()); err == nil || !strings.Contains(err.Error(), "earlier in this run") {
			t.Errorf("a changed key was pinned: %v", err)
		}
	})
}

func TestPinnedHostKeys(t *testing.T) {
	b := newBed(t)
	other, _ := newSigner(t)
	for name, c := range map[string]struct {
		keys      []ssh.PublicKey
		acceptNew bool
		ok        bool
	}{
		"pinned":               {[]ssh.PublicKey{other.PublicKey(), b.signer.PublicKey()}, false, true},
		"other":                {[]ssh.PublicKey{other.PublicKey()}, false, false},
		"other, accepting new": {[]ssh.PublicKey{other.PublicKey()}, true, false},
	} {
		t.Run(name, func(t *testing.T) {
			b := *b
			// known_hosts has the right key, which must not matter
			b.known = filepath.Join(t.TempDir(), "known_hosts")
			b.know(t, b.server)
			before, _ := os.ReadFile(b.known)
			p, _ := b.pool(t, func(o *Options) { o.AcceptNew = c.acceptNew })
			h := b.host()
			h.HostKeys = c.keys
			_, err := run(p, h, "true")
			if c.ok != (err == nil) || err != nil && (kindOf(err) != KindUnreachable || !strings.Contains(err.Error(), "is not one of its host_key")) {
				t.Errorf("%v", err)
			}
			if after, _ := os.ReadFile(b.known); !bytes.Equal(before, after) {
				t.Errorf("known_hosts changed:\n%s", after)
			}
		})
	}
	t.Run("not in known_hosts", func(t *testing.T) {
		b := *b
		b.known = filepath.Join(t.TempDir(), "known_hosts")
		p, _ := b.pool(t, nil)
		h := b.host()
		h.HostKeys = []ssh.PublicKey{b.signer.PublicKey()}
		if _, err := run(p, h, "true"); err != nil {
			t.Error(err)
		}
		if _, err := os.Stat(b.known); err == nil {
			t.Error("known_hosts written")
		}
	})
}

func TestPinnedAlgorithms(t *testing.T) {
	rsaKey, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	r, _ := ssh.NewPublicKey(&rsaKey.PublicKey)
	e, _ := newSigner(t)
	got := pinnedAlgorithms([]ssh.PublicKey{r, e.PublicKey(), r})
	if !slices.Equal(got, []string{ssh.KeyAlgoRSASHA512, ssh.KeyAlgoRSASHA256, ssh.KeyAlgoED25519}) {
		t.Errorf("%v", got)
	}
}

func certify(t *testing.T, ca, key ssh.Signer, typ uint32, principal string) ssh.Signer {
	t.Helper()
	c := &ssh.Certificate{Key: key.PublicKey(), CertType: typ, ValidPrincipals: []string{principal}, ValidBefore: ssh.CertTimeInfinity}
	if err := c.SignCert(rand.Reader, ca); err != nil {
		t.Fatal(err)
	}
	s, err := ssh.NewCertSigner(c, key)
	if err != nil {
		t.Fatal(err)
	}
	return s
}

func TestCertificates(t *testing.T) {
	shells(t)
	ca, _ := newSigner(t)
	user, priv := newSigner(t)
	userCert := certify(t, ca, user, ssh.UserCert, "u")
	plain, _ := newSigner(t)
	s := serve(t, certify(t, ca, plain, ssh.HostCert, "127.0.0.1"), "", userCert.PublicKey())
	b := &bed{server: s, key: keyFile(t, priv, ""), lease: filepath.Join(t.TempDir(), "lease"), known: filepath.Join(t.TempDir(), "k")}
	if err := os.WriteFile(b.key+"-cert.pub", ssh.MarshalAuthorizedKey(userCert.PublicKey()), 0o600); err != nil {
		t.Fatal(err)
	}
	stranger, _ := newSigner(t)
	port := func(k ssh.Signer) string {
		return fmt.Sprintf("@cert-authority [127.0.0.1]:%d %s", s.port, ssh.MarshalAuthorizedKey(k.PublicKey()))
	}
	elsewhere := "@cert-authority example.org " + string(ssh.MarshalAuthorizedKey(ca.PublicKey()))
	known := knownhosts.Line([]string{knownhosts.Normalize(s.addr)}, plain.PublicKey()) + "\n"
	for _, c := range []struct {
		known string
		ok    bool
	}{
		{port(ca), true},
		{port(stranger), false},
		{elsewhere, false},
		{elsewhere + known, true}, // the certified key is known as a plain one
	} {
		if err := os.WriteFile(b.known, []byte(c.known), 0o600); err != nil {
			t.Fatal(err)
		}
		p, _ := b.pool(t, nil)
		if _, err := run(p, b.host(), "true"); c.ok != (err == nil) {
			t.Errorf("%s: %v", c.known, err)
		}
	}

	// No CA is for this host: its key is a new one, to accept if asked to.
	if err := os.WriteFile(b.known, []byte(elsewhere), 0o600); err != nil {
		t.Fatal(err)
	}
	p, _ := b.pool(t, func(o *Options) { o.AcceptNew = true })
	if _, err := run(p, b.host(), "true"); err != nil {
		t.Errorf("unknown CA with AcceptNew: %v", err)
	}
	if got, _ := os.ReadFile(b.known); string(got) != elsewhere+known {
		t.Errorf("known hosts: %s", got)
	}

	// A certificate rejected by a trusted CA (expired or wrong principal) must
	// never be pinned into known_hosts even with --accept-new-hostkeys.
	for name, cert := range map[string]*ssh.Certificate{
		"expired":         {Key: plain.PublicKey(), CertType: ssh.HostCert, ValidPrincipals: []string{"127.0.0.1"}, ValidBefore: 1},
		"wrong principal": {Key: plain.PublicKey(), CertType: ssh.HostCert, ValidPrincipals: []string{"other.example"}, ValidBefore: ssh.CertTimeInfinity},
	} {
		t.Run(name, func(t *testing.T) {
			if err := cert.SignCert(rand.Reader, ca); err != nil {
				t.Fatal(err)
			}
			cs, err := ssh.NewCertSigner(cert, plain)
			if err != nil {
				t.Fatal(err)
			}
			badSrv := serve(t, cs, "", userCert.PublicKey())
			knownFile := filepath.Join(t.TempDir(), "k")
			caLine := fmt.Sprintf("@cert-authority [127.0.0.1]:%d %s", badSrv.port, ssh.MarshalAuthorizedKey(ca.PublicKey()))
			if err := os.WriteFile(knownFile, []byte(caLine), 0o600); err != nil {
				t.Fatal(err)
			}
			bb := &bed{server: badSrv, key: b.key, lease: filepath.Join(t.TempDir(), "lease"), known: knownFile}
			p, _ := bb.pool(t, func(o *Options) { o.AcceptNew = true })
			if _, err := run(p, bb.host(), "true"); err == nil {
				t.Errorf("%s cert was accepted with AcceptNew", name)
			}
			got, _ := os.ReadFile(knownFile)
			if string(got) != caLine {
				t.Errorf("known_hosts modified:\n%s", got)
			}
		})
	}
}

func TestAuthentication(t *testing.T) {
	b := newBed(t)
	_, priv := newSigner(t)
	locked := keyFile(t, priv, "x")
	p, _ := b.pool(t, func(o *Options) { o.Identities = []string{locked} })
	if _, err := run(p, b.host(), "true"); kindOf(err) != KindUnreachable || !strings.Contains(err.Error(), "refuses the login of u") || !strings.Contains(err.Error(), "has a passphrase") {
		t.Errorf("%v", err)
	}

	// the agent has the key
	raw, err := ssh.ParseRawPrivateKey(must(os.ReadFile(b.key)))
	if err != nil {
		t.Fatal(err)
	}
	ring := agent.NewKeyring()
	if err := ring.Add(agent.AddedKey{PrivateKey: raw}); err != nil {
		t.Fatal(err)
	}
	sock := filepath.Join(t.TempDir(), "a")
	l, err := net.Listen("unix", sock)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = l.Close() })
	go func() {
		for {
			c, err := l.Accept()
			if err != nil {
				return
			}
			go func() { _ = agent.ServeAgent(ring, c) }()
		}
	}()
	p, _ = b.pool(t, func(o *Options) { o.Identities, o.Agent = []string{locked}, sock })
	if _, err := run(p, b.host(), "true"); err != nil {
		t.Errorf("agent: %v", err)
	}

	// a password, as a reference
	s := serve(t, b.signer, "hunter2")
	b.know(t, s)
	h := &fleet.Host{Name: "pw", Address: "127.0.0.1", Port: s.port, User: "u", Password: secret.Ref{Backend: "env", Location: "PW"}}
	p, _ = b.pool(t, func(o *Options) {
		o.NoLease = true
		o.Secret = func(_ context.Context, r secret.Ref) ([]byte, error) { return []byte("hunter2"), nil }
	})
	if _, err := run(p, h, "true"); err != nil {
		t.Errorf("password: %v", err)
	}
	p, _ = b.pool(t, nil)
	if _, err := run(p, h, "true"); err == nil || !strings.Contains(err.Error(), "secret env:PW") {
		t.Errorf("no resolver: %v", err)
	}

	for name, ids := range map[string][]string{"missing": {"/no/such/key"}, "not a key": {b.known}} {
		if _, err := New(Options{Identities: ids, KnownHosts: []string{b.known}}); err == nil {
			t.Errorf("%s: no error", name)
		}
	}
}

// A host whose fleet names an ssh_key is offered that key only, which is read
// at the first connection; its jump host is reached with the operator's.
func TestSSHKey(t *testing.T) {
	b := newBed(t)
	own, priv := newSigner(t)
	host, _ := newSigner(t)
	s := serve(t, host, "", own.PublicKey())
	b.know(t, s)
	dir := t.TempDir()
	h := func(key string) *fleet.Host {
		return &fleet.Host{Name: "own", Address: "127.0.0.1", Port: s.port, User: "u", SSHKey: secret.Ref{Backend: "file", Location: filepath.Join(dir, key)}}
	}
	p, _ := b.pool(t, func(o *Options) { o.NoLease, o.Secret = true, secret.Resolver{}.Resolve })

	made := h("made")
	if _, err := run(p, made, "true"); err == nil || !strings.Contains(err.Error(), "ssh_key: secret file:") {
		t.Errorf("no key yet: %v", err)
	}
	text, err := os.ReadFile(keyFile(t, priv, ""))
	if err != nil {
		t.Fatal(err)
	}
	put := func(name string, text []byte) {
		if err := os.WriteFile(filepath.Join(dir, name), text, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	put("made", text)
	made.Jump = b.host()
	if _, err := run(p, made, "true"); err != nil {
		t.Errorf("a key made after the pool, behind a jump host: %v", err)
	}

	// b's server takes the operator's key, which must not be offered
	theirs := h("made")
	theirs.Port = b.port
	if _, err := run(p, theirs, "true"); err == nil || !strings.Contains(err.Error(), "is the only key offered") {
		t.Errorf("another key was offered: %v", err)
	}

	put("odd", []byte("not-a-key-but-a-password"))
	locked, err := os.ReadFile(keyFile(t, priv, "phrase"))
	if err != nil {
		t.Fatal(err)
	}
	put("locked", locked)
	for name, want := range map[string]string{"odd": "is not a private key", "locked": "has a passphrase"} {
		_, err := run(p, h(name), "true")
		var final *permanentError
		if err == nil || !strings.Contains(err.Error(), want) || strings.Contains(err.Error(), "but-a-password") || kindOf(err) != KindUnreachable {
			t.Errorf("%s: %v", name, err)
		}
		if !errors.As(err, &final) {
			t.Errorf("%s: it would be tried again: %v", name, err)
		}
	}
}

// What is in ~/.ssh by chance does not stop a run; without a home directory
// there is nothing to read.
func TestDefaultFiles(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("HOME", dir)
	t.Setenv("USERPROFILE", dir)
	if err := os.Mkdir(filepath.Join(dir, ".ssh"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, ".ssh", "id_rsa"), []byte("odd"), 0o600); err != nil {
		t.Fatal(err)
	}
	p, err := New(Options{})
	if err != nil || len(p.creds.notes) != 1 || len(p.creds.files) != 0 {
		t.Fatalf("%+v, %v", p, err)
	}
	p.Close()
	t.Setenv("HOME", "")
	t.Setenv("USERPROFILE", "")
	if p, err = New(Options{}); err != nil {
		t.Fatal(err)
	}
	p.Close()
}

func must[T any](v T, err error) T {
	if err != nil {
		panic(err)
	}
	return v
}

func TestJump(t *testing.T) {
	b := newBed(t)
	user := must(ssh.ParsePrivateKey(must(os.ReadFile(b.key))))
	inner := serve(t, b.signer, "", user.PublicKey())
	b.know(t, inner)
	bastion := b.host()
	bastion.Name = "bastion"
	h := &fleet.Host{Name: "inner", Address: "127.0.0.1", Port: inner.port, User: "u", Jump: bastion}
	p, _ := b.pool(t, nil)
	if out, err := run(p, h, "echo in"); err != nil || out != "in\n" {
		t.Fatalf("%q, %v", out, err)
	}
	if conns, cmds := b.count(); conns != 1 || cmds != 0 {
		t.Errorf("the jump host has %d connections and ran %d commands", conns, cmds)
	}
	gone := &fleet.Host{Name: "gone", Address: "127.0.0.1", Port: 1, User: "u", Jump: bastion}
	if _, err := run(p, gone, "true"); kindOf(err) != KindUnreachable || !strings.Contains(err.Error(), "through bastion") {
		t.Errorf("%v", err)
	}
	lost := &fleet.Host{Name: "x", Address: "127.0.0.1", Port: 1, User: "u", Jump: gone}
	if _, err := run(p, lost, "true"); err == nil || !strings.Contains(err.Error(), "jump host gone") {
		t.Errorf("%v", err)
	}
}

// TestWaitLogin: the condition login makes a connection of its own, and fails
// when none can log in any more, while the open one goes on.
func TestWaitLogin(t *testing.T) {
	b := newBed(t)
	p, _ := b.pool(t, nil)
	h := b.host()
	for range 2 {
		if err := p.Wait(t.Context(), h, lang.Condition{Kind: "login"}); err != nil {
			t.Fatal(err)
		}
	}
	if conns, _ := b.count(); conns != 3 {
		t.Errorf("%d connections, want the open one and two more", conns)
	}
	b.only("diffie-hellman-group1-sha1") // the pool does not speak it
	ctx, cancel := context.WithTimeout(t.Context(), 300*time.Millisecond)
	defer cancel()
	if err := p.Wait(ctx, h, lang.Condition{Kind: "login"}); kindOf(err) != KindUnreachable || !strings.Contains(err.Error(), "a new connection") {
		t.Errorf("%v", err)
	}
	if err := p.Wait(t.Context(), h, lang.Condition{Kind: "ssh"}); err != nil {
		t.Errorf("the open connection: %v", err)
	}
}

func TestWait(t *testing.T) {
	b := newBed(t)
	p, _ := b.pool(t, nil)
	if err := p.Wait(t.Context(), b.host(), lang.Condition{Kind: "ssh"}); err != nil {
		t.Error(err)
	}
	if _, err := os.Stat(b.lease); err == nil {
		t.Error("waiting took a lease")
	}
	b.drop()
	if err := p.Wait(t.Context(), b.host(), lang.Condition{Kind: "ssh"}); err != nil {
		t.Errorf("after a cut: %v", err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 200*time.Millisecond)
	defer cancel()
	down := &fleet.Host{Name: "down", Address: "127.0.0.1", Port: 1}
	if err := p.Wait(ctx, down, lang.Condition{Kind: "ssh"}); kindOf(err) != KindUnreachable || !strings.Contains(err.Error(), "refused") {
		t.Errorf("%v", err)
	}
	// beyond the login
	file := filepath.Join(t.TempDir(), "log")
	for _, c := range []struct {
		lang.Condition
		ok bool
	}{
		{lang.Condition{Kind: "port", Port: b.port}, true},
		{lang.Condition{Kind: "port", Port: 1}, false},
		{lang.Condition{Kind: "path", Path: file}, false},
		{lang.Condition{Kind: "path", Path: b.known}, true},
		{lang.Condition{Kind: "regex", Path: b.known, Regex: regexp.MustCompile("ssh-ed25519")}, true},
		{lang.Condition{Kind: "regex", Path: b.known, Regex: regexp.MustCompile("nowhere")}, false},
		{lang.Condition{Kind: "regex", Path: file, Regex: regexp.MustCompile("x")}, false},
	} {
		ctx, cancel := context.WithTimeout(t.Context(), 500*time.Millisecond)
		err := p.Wait(ctx, b.host(), c.Condition)
		cancel()
		if c.ok != (err == nil) || err != nil && kindOf(err) != KindNotYet {
			t.Errorf("%+v: %v", c.Condition, err)
		}
	}
	// a server that accepts and says nothing
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = l.Close() }()
	mute := &fleet.Host{Name: "mute", Address: "127.0.0.1", Port: l.Addr().(*net.TCPAddr).Port}
	p, _ = b.pool(t, func(o *Options) { o.ConnectTimeout = 200 * time.Millisecond })
	if _, err := run(p, mute, "true"); err == nil || !strings.Contains(err.Error(), "no login within") {
		t.Errorf("%v", err)
	}
}

// A cancelled call terminates its script. The ones of the lease go on to their
// end: cut in the middle, one would keep every run off the host for good, and
// the other leave half of the lease there.
func TestLeaseCutShort(t *testing.T) {
	for name, sh := range shells(t) {
		t.Run(name, func(t *testing.T) {
			parent := t.TempDir()
			dir, tg := filepath.Join(parent, "lease"), &Target{Run: local(), shell: sh}
			terminated := func(name, before string, args ...string) {
				text := script(name)
				if strings.Count(text, before) != 1 {
					t.Fatalf("%s: no single %q", name, before)
				}
				_, _ = tg.do(t.Context(), "", request{text: strings.Replace(text, before, "kill -TERM $$; "+before, 1), args: args}, nil, io.Discard)
			}
			terminated("lease_take", "mv -f -- holder.new holder", "a", "me@here", "600", dir)
			if _, err := tg.own(t.Context(), "", "lease_take", nil, io.Discard, "a", "me@here", "600", dir); err != nil {
				t.Errorf("after a take that was terminated: %v", err)
			}
			terminated("lease_release", "for _ in 1 2 3 4 5", "a", dir)
			if left, err := os.ReadDir(parent); err != nil || len(left) != 0 {
				t.Errorf("after a release that was terminated: %v, %v", left, err)
			}
		})
	}
}
