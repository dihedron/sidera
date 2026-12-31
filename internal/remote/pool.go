package remote

import (
	"context"
	"errors"
	"fmt"
	"io"
	"maps"
	"net"
	"os"
	"os/user"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"golang.org/x/crypto/ssh"

	"github.com/dihedron/sidera/internal/event"
	"github.com/dihedron/sidera/internal/fleet"
	"github.com/dihedron/sidera/internal/lang"
	"github.com/dihedron/sidera/internal/secret"
	pluginv1 "github.com/dihedron/sidera/pkg/plugin/v1"
)

const (
	// maxSessions caps the scriptlets running at once on a host: sshd
	// allows 10 sessions a connection by default.
	maxSessions = 8
	// DefaultConnectTimeout bounds the connection and the login.
	DefaultConnectTimeout = 15 * time.Second

	leaseDir     = "/tmp/.sidera-lease"
	deadAfter    = 45 * time.Second // a keepalive without an answer
	cancelGrace  = 5 * time.Second  // a cancelled session, before its connection is cut
	leaseTTL     = 10 * time.Minute
	closeTimeout = 10 * time.Second // the release of the leases
	pollInterval = 2 * time.Second  // of Wait
)

// Tests shorten them.
var (
	renewEvery = leaseTTL / 3
	keepAlive  = 15 * time.Second
)

// DefaultKnownHosts are the files host keys are checked against.
var DefaultKnownHosts = []string{"~/.ssh/known_hosts", "/etc/ssh/ssh_known_hosts"}

// Options configure a Pool.
type Options struct {
	RunID string
	// User is the login user of hosts that name none; default: the one
	// running the engine.
	User           string
	Identities     []string // key files; default ~/.ssh/id_*
	KnownHosts     []string // default DefaultKnownHosts; new keys go to the first
	AcceptNew      bool     // accept the key of a host that has none yet
	NoRecord       bool     // with AcceptNew: trust such a key for the run only, writing nothing
	ConnectTimeout time.Duration
	PostQuantum    bool // refuse a host that has no post-quantum key exchange
	NoLease        bool
	Agent          string // socket of the ssh-agent
	// Certificates are the rules for the hosts to sign in to with an SSH
	// certificate; the first one that matches a host counts. Sign asks the
	// plugin of a rule for one, whose key ID is to be KeyID.
	Certificates []CertificateRule
	Sign         func(context.Context, *pluginv1.SignRequest) (string, error)
	KeyID        string
	// Secret resolves a reference and registers the value with the redactor.
	Secret func(context.Context, secret.Ref) ([]byte, error)
	Events lang.Events // may be nil
}

// Pool reaches hosts over SSH: one connection a host, opened at its first
// use and kept until Close, with the lease of the host (spec §10).
type Pool struct {
	o          Options
	creds      *credentials
	certs      *certificates
	keys       *hostKeys
	keysMu     sync.Mutex
	controller string
	ctx        context.Context // ends with Close
	stop       context.CancelFunc
	closing    sync.Once
	background sync.WaitGroup
	holding    sync.WaitGroup // the calls of Hold
	holders    chan struct{}

	leaseDir string // tests change it

	mu    sync.Mutex
	hosts map[*fleet.Host]*conn
	held  map[*fleet.Host]bool // by Hold
}

// conn is one host. Its lock is a channel, so that waiting ends with a context.
type conn struct {
	host  *fleet.Host
	lock  chan struct{}
	slots chan struct{}

	// under lock
	client   *ssh.Client
	dead     chan struct{} // closed when client ends
	leased   bool
	become   []byte
	features map[string]string
}

// oddity is what lease_take does not accept in a name.
var oddity = regexp.MustCompile(`[^A-Za-z0-9@._-]`)

// New prepares a pool; it connects to no host yet.
func New(o Options) (*Pool, error) {
	u, err := user.Current()
	if err != nil {
		return nil, fmt.Errorf("SSH: %w", err)
	}
	if o.User == "" {
		o.User = u.Username
	}
	if o.ConnectTimeout == 0 {
		o.ConnectTimeout = DefaultConnectTimeout
	}
	if len(o.KnownHosts) == 0 {
		o.KnownHosts = DefaultKnownHosts
	}
	k := &hostKeys{acceptNew: o.AcceptNew, noRecord: o.NoRecord, events: o.Events}
	for _, f := range o.KnownHosts {
		path, err := home(f)
		if err != nil && &o.KnownHosts[0] == &DefaultKnownHosts[0] {
			continue // no home directory: the file of the system is left
		}
		if err != nil {
			return nil, fmt.Errorf("known hosts: %w", err)
		}
		k.files = append(k.files, path)
	}
	if err := k.load(); err != nil {
		return nil, err
	}
	creds, err := loadCredentials(o.Identities, o.Agent)
	if err != nil {
		return nil, err
	}
	name, err := os.Hostname()
	if err != nil {
		name = "unknown"
	}
	ctx, stop := context.WithCancel(context.Background())
	return &Pool{o: o, creds: creds, certs: &certificates{keys: map[int]ssh.Signer{}, have: map[certificateFor]*certificate{}}, keys: k, controller: oddity.ReplaceAllString(u.Username+"@"+name, "_"), ctx: ctx, stop: stop, leaseDir: leaseDir, hosts: map[*fleet.Host]*conn{}, held: map[*fleet.Host]bool{}, holders: make(chan struct{}, maxHolders)}, nil
}

// warn adds a warning about the host to the events of the run.
func (p *Pool) warn(h *fleet.Host, msg string, err error) {
	if p.o.Events == nil {
		return
	}
	attrs := map[string]any{"msg": msg, "host": h.Name}
	if err != nil {
		attrs["error"] = err.Error()
	}
	_ = p.o.Events.Emit("", event.Warn, attrs) // a bus that is closed has no reader
}

// take locks the host.
func (p *Pool) take(ctx context.Context, h *fleet.Host) (*conn, func(), error) {
	p.mu.Lock()
	c := p.hosts[h]
	if c == nil {
		c = &conn{host: h, lock: make(chan struct{}, 1), slots: make(chan struct{}, maxSessions), features: map[string]string{}}
		p.hosts[h] = c
	}
	p.mu.Unlock()
	if p.ctx.Err() != nil {
		return nil, nil, failf(KindUnreachable, "the run has ended")
	}
	select {
	case c.lock <- struct{}{}:
		return c, func() { <-c.lock }, nil
	case <-ctx.Done():
		return nil, nil, context.Cause(ctx)
	}
}

// connect returns the live connection of a host, opening it when there is
// none. The caller holds the lock.
func (p *Pool) connect(ctx context.Context, c *conn) (*ssh.Client, error) {
	if c.client != nil {
		select {
		case <-c.dead:
			c.client, c.leased = nil, false
		default:
			return c.client, nil
		}
	}
	client, err := p.dial(ctx, c.host)
	for range earlyResets {
		var early *earlyResetError
		if !errors.As(err, &early) || ctx.Err() != nil {
			break
		}
		client, err = p.dial(ctx, c.host)
	}
	if err != nil {
		if cause := context.Cause(ctx); cause != nil {
			return nil, cause
		}
		return nil, undialled(err)
	}
	dead := make(chan struct{})
	c.client, c.dead = client, dead
	p.background.Go(func() {
		_ = client.Wait()
		close(dead)
	})
	p.background.Go(func() { p.keepAlive(client, dead) })
	return client, nil
}

// undialled is the error of a host that dial did not reach. It is permanent when
// another try cannot help, such as for a wrong host key.
func undialled(err error) error {
	var hk *hostKeyError
	var jump *permanentError
	if errors.As(err, &hk) || errors.As(err, &jump) {
		return &permanentError{failf(KindUnreachable, "%v", err)}
	}
	return failf(KindUnreachable, "%v", err)
}

// earlyResets is how many more times a host is tried that resets a connection
// before its server shows its key. OpenBSD 8.0 does so to up to one in
// twelve, when the client's first words follow close on its handshake.
const earlyResets = 4

// earlyResetError is a connection cut before the login: no key or password was
// sent, and nothing ran.
type earlyResetError struct{ error }

func (e *earlyResetError) Unwrap() error { return e.error }

// wasReset says whether the other side closed the connection abruptly.
func wasReset(err error) bool {
	// Windows gives its own numbers: WSAECONNABORTED and WSAECONNRESET
	for _, e := range []syscall.Errno{syscall.ECONNRESET, syscall.EPIPE, 10053, 10054} {
		if errors.Is(err, e) {
			return true
		}
	}
	return false
}

// permanentError is a failure that trying again does not change.
type permanentError struct{ error }

func (e *permanentError) Unwrap() error { return e.error }

// dial opens an SSH connection to h, through its jump host if it has one, and
// checks the host key: against the keys that the fleet gives, if any, or
// against the known hosts. It logs in with the key that the fleet names for h
// and no other, or with the certificate of the rule for h and nothing else, or
// else with the keys at hand, and then with the password that the fleet names; that one is given only to a question
// that is alone and does not echo the answer. The error tells the caller
// whether to try again: with an earlyResetError the connection was cut before
// the login, and a permanentError will not go away.
func (p *Pool) dial(ctx context.Context, h *fleet.Host) (*ssh.Client, error) {
	if h.Unreachable != "" { // its fleet source gave it no address: never dialled by name
		return nil, &permanentError{fmt.Errorf("host %s has no address: %s", h.Name, h.Unreachable)}
	}
	addr := net.JoinHostPort(h.Address, strconv.Itoa(h.Port))
	login := h.User
	if login == "" {
		login = p.o.User
	}
	signers, notes := p.creds.signers, p.creds.notes
	if h.SSHKey != (secret.Ref{}) {
		// read now and not in New: the run may have made it since
		key, err := p.hostSigner(ctx, h)
		if err != nil {
			return nil, err
		}
		signers = func() ([]ssh.Signer, error) { return []ssh.Signer{key}, nil }
		notes = []string{fmt.Sprintf("its ssh_key %s, %s, is the only key offered", h.SSHKey, ssh.FingerprintSHA256(key.PublicKey()))}
	}
	if rule := p.ruleOf(h); rule >= 0 {
		c, err := p.certified(ctx, rule, login)
		if err != nil {
			return nil, err
		}
		signers = func() ([]ssh.Signer, error) { return []ssh.Signer{c.signer}, nil }
		notes = []string{fmt.Sprintf("its certificate from %s, with the ID %q and good until %s, is all that was offered: the host has to trust the authority %s, with TrustedUserCAKeys", p.o.Certificates[rule].Signer, c.cert.KeyId, ends(c.cert).UTC().Format(time.RFC3339), ssh.FingerprintSHA256(c.cert.SignatureKey))}
	}
	auth := []ssh.AuthMethod{ssh.PublicKeysCallback(signers)}
	if h.Password != (secret.Ref{}) {
		pw, err := p.secret(ctx, h.Password)
		if err != nil {
			return nil, err
		}
		auth = append(auth, ssh.Password(string(pw)), ssh.KeyboardInteractive(func(_, _ string, questions []string, echos []bool) ([]string, error) {
			answers := make([]string, len(questions))
			for i := range questions {
				if echos[i] || len(questions) > 1 {
					return nil, errors.New("it asks for more than a password")
				}
				answers[i] = string(pw)
			}
			return answers, nil
		}))
	}

	var raw net.Conn
	var via *ssh.Client
	if h.Jump != nil {
		j, unlock, err := p.take(ctx, h.Jump)
		if err != nil {
			return nil, err
		}
		via, err = p.connect(ctx, j)
		unlock()
		if err != nil {
			return nil, fmt.Errorf("jump host %s: %w", h.Jump.Name, err)
		}
	}
	ctx, cancel := context.WithTimeout(ctx, p.o.ConnectTimeout)
	defer cancel()
	var err error
	if via != nil {
		raw, err = via.DialContext(ctx, "tcp", addr)
	} else {
		raw, err = (&net.Dialer{}).DialContext(ctx, "tcp", addr)
	}
	if err != nil {
		if h.Jump != nil {
			var closed *ssh.OpenChannelError
			if errors.As(err, &closed) && closed.Reason == ssh.Prohibited && p.ruleOf(h.Jump) >= 0 {
				err = fmt.Errorf("%w: the certificate for a jump host needs the extension permit-port-forwarding", err)
			}
			err = fmt.Errorf("%s through %s: %w", addr, h.Jump.Name, err)
		}
		if wasReset(err) {
			return nil, &earlyResetError{err}
		}
		return nil, err
	}
	var keyErr error
	greeted := false // the server has shown its key: what follows may be a login
	cfg := &ssh.ClientConfig{User: login, Auth: auth, ClientVersion: "SSH-2.0-sidera"}
	cfg.KeyExchanges = exchanges(p.o.PostQuantum)
	if len(h.HostKeys) > 0 {
		cfg.HostKeyAlgorithms = pinnedAlgorithms(h.HostKeys)
		cfg.HostKeyCallback = func(_ string, _ net.Addr, key ssh.PublicKey) error {
			greeted = true
			keyErr = verifyPinned(h.HostKeys, addr, key)
			return keyErr
		}
	} else {
		p.keysMu.Lock()
		cfg.HostKeyAlgorithms = p.keys.algorithms(addr)
		p.keysMu.Unlock()
		cfg.HostKeyCallback = func(_ string, _ net.Addr, key ssh.PublicKey) error {
			p.keysMu.Lock()
			defer p.keysMu.Unlock()
			greeted = true
			keyErr = p.keys.verify(h.Name, addr, key)
			return keyErr
		}
	}
	// the handshake knows no context: closing the connection ends it
	stop := context.AfterFunc(ctx, func() { _ = raw.Close() })
	sc, chans, reqs, err := ssh.NewClientConn(raw, addr, cfg)
	if !stop() && err == nil {
		_ = sc.Close()
		err = errors.New("timed out")
	}
	if err != nil {
		_ = raw.Close()
		switch {
		case keyErr != nil:
			return nil, keyErr
		case ctx.Err() != nil:
			return nil, fmt.Errorf("%s: no login within %s", addr, p.o.ConnectTimeout)
		case strings.Contains(err.Error(), "unable to authenticate"):
			why := ""
			if len(notes) > 0 {
				why = " (" + strings.Join(notes, "; ") + ")"
			}
			return nil, fmt.Errorf("%s refuses the login of %s%s", addr, login, why)
		case p.o.PostQuantum && noExchange(err):
			return nil, &permanentError{fmt.Errorf("%s has no post-quantum key exchange, and ssh.post_quantum is require: it got no login. OpenSSH has one from 9.9 on, unless the system turns it off", addr)}
		case !greeted && wasReset(err):
			return nil, &earlyResetError{fmt.Errorf("%s: %w", addr, err)}
		}
		return nil, fmt.Errorf("%s: %w", addr, err)
	}
	p.connected(h, sc)
	return ssh.NewClient(sc, chans, reqs), nil
}

// hostSigner reads the private key that the fleet names for h. A value that is
// not a key, or one with a passphrase, is a permanentError: nobody is asked
// for a passphrase, and no other key is tried in its place.
func (p *Pool) hostSigner(ctx context.Context, h *fleet.Host) (ssh.Signer, error) {
	b, err := p.secret(ctx, h.SSHKey)
	if err != nil {
		return nil, fmt.Errorf("ssh_key: %w", err)
	}
	key, err := ssh.ParsePrivateKey(b)
	var locked *ssh.PassphraseMissingError
	if errors.As(err, &locked) {
		return nil, &permanentError{fmt.Errorf("ssh_key %s has a passphrase: give a key without one, or leave ssh_key out and add the key to ssh-agent", h.SSHKey)}
	}
	if err != nil {
		// the parser's words are left out: they may quote the value
		return nil, &permanentError{fmt.Errorf("ssh_key %s is not a private key", h.SSHKey)}
	}
	return key, nil
}

// secret reads the value of a secret, if the pool was given a way to.
func (p *Pool) secret(ctx context.Context, r secret.Ref) ([]byte, error) {
	if p.o.Secret == nil {
		return nil, fmt.Errorf("secret %s cannot be read here", r)
	}
	return p.o.Secret(ctx, r)
}

// keepAlive notices a connection that no longer answers, and cuts it.
func (p *Pool) keepAlive(client *ssh.Client, dead <-chan struct{}) {
	tick := time.NewTicker(keepAlive)
	defer tick.Stop()
	for {
		select {
		case <-dead:
			return
		case <-tick.C:
			if !alive(client, deadAfter) {
				_ = client.Close()
				return
			}
		}
	}
}

// alive asks the server for an answer, whichever it is.
func alive(client *ssh.Client, within time.Duration) bool {
	answer := make(chan error, 1)
	go func() {
		_, _, err := client.SendRequest("keepalive@openssh.com", true, nil)
		answer <- err
	}()
	select {
	case err := <-answer:
		return err == nil
	case <-time.After(within):
		return false
	}
}

// errNotStarted is a session that could not be opened: nothing ran.
var errNotStarted = errors.New("no session")

// session runs a command on a connection. Once ctx ends, the command is told
// to stop and the session is closed; what it started may go on.
func (c *conn) session(ctx context.Context, client *ssh.Client, command string, stdin io.Reader, stdout, stderr io.Writer) (int, error) {
	select {
	case c.slots <- struct{}{}:
		defer func() { <-c.slots }()
	case <-ctx.Done():
		return 0, context.Cause(ctx)
	}
	s, err := client.NewSession()
	if err != nil {
		return 0, fmt.Errorf("%w: %w", errNotStarted, err)
	}
	s.Stdout, s.Stderr = stdout, stderr
	in, err := s.StdinPipe()
	if err != nil {
		_ = s.Close()
		return 0, err
	}
	if err := s.Start(command); err != nil {
		_ = s.Close()
		return 0, failf(KindUnreachable, "the command was not accepted: %v", err)
	}
	var feeding sync.WaitGroup
	feeding.Go(func() {
		// a command may end without reading it all
		_, _ = io.Copy(in, stdin)
		_ = in.Close()
	})
	done := make(chan error, 1)
	go func() { done <- s.Wait() }()
	select {
	case err = <-done:
	case <-ctx.Done():
		go func() {
			_ = s.Signal(ssh.SIGTERM)
			_ = s.Close()
		}()
		select {
		case <-done:
		case <-time.After(cancelGrace):
			_ = client.Close() // it does not answer: nothing else there goes on
			<-done
		}
		feeding.Wait()
		return 0, context.Cause(ctx)
	}
	_ = s.Close()
	feeding.Wait()
	var exit *ssh.ExitError
	switch {
	case err == nil:
		return 0, nil
	case errors.As(err, &exit):
		return exit.ExitStatus(), nil
	default:
		return 0, failf(KindUnreachable, "the connection was lost while the command ran; it may have done its work: %v", err)
	}
}

// target connects to a host, takes its lease and returns it ready for use.
func (p *Pool) target(ctx context.Context, h *fleet.Host) (*conn, *Target, error) {
	c, unlock, err := p.take(ctx, h)
	if err != nil {
		return nil, nil, err
	}
	defer unlock()
	client, err := p.ready(ctx, c)
	if err != nil {
		return nil, nil, err
	}
	if c.become == nil && h.BecomePassword != (secret.Ref{}) {
		if c.become, err = p.secret(ctx, h.BecomePassword); err != nil {
			return nil, nil, err
		}
	}
	t := &Target{Method: h.Become, Password: c.become}
	t.Run = func(ctx context.Context, command string, stdin io.Reader, stdout, stderr io.Writer) (int, error) {
		code, err := c.session(ctx, client, command, stdin, stdout, stderr)
		if errors.Is(err, errNotStarted) {
			// the connection went away between two uses: once more on a new one
			if client, err = p.again(ctx, c, client); err != nil {
				return 0, err
			}
			code, err = c.session(ctx, client, command, stdin, stdout, stderr)
		}
		if errors.Is(err, errNotStarted) {
			return 0, failf(KindUnreachable, "%v", err)
		}
		return code, err
	}
	return c, t, nil
}

// again replaces a connection that takes no session.
func (p *Pool) again(ctx context.Context, c *conn, old *ssh.Client) (*ssh.Client, error) {
	c, unlock, err := p.take(ctx, c.host)
	if err != nil {
		return nil, err
	}
	defer unlock()
	if c.client == old && !alive(old, cancelGrace) {
		_ = old.Close()
		<-c.dead
	}
	return p.ready(ctx, c)
}

// ready is a connection with the lease of its host. The caller holds the lock.
func (p *Pool) ready(ctx context.Context, c *conn) (*ssh.Client, error) {
	client, err := p.connect(ctx, c)
	if err != nil || c.leased || p.o.NoLease {
		return client, err
	}
	if err := p.lease(ctx, c, client); err != nil {
		return nil, err
	}
	c.leased = true
	dead := c.dead
	p.background.Go(func() { p.renew(c, client, dead) })
	return client, nil
}

// own runs one of the engine's own scripts (leases, waiting) over a
// connection that the caller holds.
func (c *conn) own(ctx context.Context, client *ssh.Client, name string, raw io.Writer, args ...string) (*result, error) {
	t := &Target{Run: func(ctx context.Context, command string, stdin io.Reader, stdout, stderr io.Writer) (int, error) {
		code, err := c.session(ctx, client, command, stdin, stdout, stderr)
		if errors.Is(err, errNotStarted) {
			err = failf(KindUnreachable, "%v", err)
		}
		return code, err
	}}
	return t.own(ctx, "", name, nil, raw, args...)
}

// lease takes or renews the lease of the host.
func (p *Pool) lease(ctx context.Context, c *conn, client *ssh.Client) error {
	r, err := c.own(ctx, client, "lease_take", io.Discard, p.o.RunID, p.controller, strconv.Itoa(int(leaseTTL.Seconds())), p.leaseDir)
	if err != nil {
		return err
	}
	if r.out("state") == "expired" {
		p.warn(c.host, "took over the expired lease of run "+r.out("holder"), nil)
	}
	return nil
}

// renew keeps the lease while the connection lives. If that fails, the next
// operation takes it again, or fails because another run has it.
func (p *Pool) renew(c *conn, client *ssh.Client, dead <-chan struct{}) {
	tick := time.NewTicker(renewEvery)
	defer tick.Stop()
	for {
		select {
		case <-dead:
			return
		case <-p.ctx.Done():
			return
		case <-tick.C:
		}
		if err := p.lease(p.ctx, c, client); err != nil {
			if p.ctx.Err() != nil {
				return
			}
			p.warn(c.host, "the lease of the host was not renewed", err)
			_, unlock, terr := p.take(p.ctx, c.host)
			if terr != nil {
				return
			}
			if c.client == client {
				c.leased = false
			}
			unlock()
			return
		}
	}
}

// maxHolders is how many hosts Hold connects to at once.
const maxHolders = 20

// Hold takes the lease of a host again, in the background, for a resumed run
// that has the recorded result of an operation there. The controller that did
// it may have died with the lease, and the run may have nothing more to do on
// the host: without this, nobody would give the lease back, and other runs
// would find the host taken until it expires. It is no error if that fails,
// since what the run does need of the host connects by itself.
func (p *Pool) Hold(h *fleet.Host) {
	p.mu.Lock()
	known := p.held[h]
	p.held[h] = true
	p.mu.Unlock()
	if known || p.o.NoLease {
		return
	}
	p.holding.Go(func() {
		p.holders <- struct{}{}
		defer func() { <-p.holders }()
		ctx, cancel := context.WithTimeout(p.ctx, closeTimeout)
		defer cancel()
		c, unlock, err := p.take(ctx, h)
		if err == nil {
			_, err = p.ready(ctx, c)
			unlock()
		}
		if err != nil {
			p.warn(h, "the lease of the host was not taken again: if the run still has it, it expires on its own", err)
		}
	})
}

// Close releases the leases and closes the connections. No operation may be
// running.
func (p *Pool) Close() { p.closing.Do(p.close) }

// close gives back the leases of all the hosts, side by side and within
// closeTimeout, and then closes the connections. A lease that cannot be given
// back expires by itself.
func (p *Pool) close() {
	p.holding.Wait() // each ends within closeTimeout, and has a lease to give back
	p.stop()
	ctx, cancel := context.WithTimeout(context.Background(), closeTimeout)
	defer cancel()
	p.mu.Lock()
	hosts := maps.Clone(p.hosts)
	p.mu.Unlock()
	var wg sync.WaitGroup
	for _, c := range hosts {
		c.lock <- struct{}{} // held to the end; a renewal may be giving up
		if c.client == nil || !c.leased {
			continue
		}
		wg.Go(func() {
			if _, err := c.own(ctx, c.client, "lease_release", io.Discard, p.o.RunID, p.leaseDir); err != nil {
				p.warn(c.host, "the lease of the host was not released: it expires on its own", err)
			}
		})
	}
	wg.Wait()
	for _, c := range hosts { // after every release: a host may be another's way
		if c.client != nil {
			_ = c.client.Close()
		}
	}
	p.background.Wait()
	p.creds.close()
}

// Exec runs a plugin's scriptlet on a host.
func (p *Pool) Exec(ctx context.Context, h *fleet.Host, become string, r *pluginv1.ExecRequest) (*pluginv1.ExecResponse, error) {
	if r.GetInterpreter() == "bash" {
		// bash is optional on a target (spec §10): look it up before anything runs
		f, err := p.Features(ctx, h, []string{"bash"})
		if err != nil {
			return nil, err
		}
		if f["bash"] == "" {
			return nil, failf(KindMissingTool, "%s: the scriptlet %q needs bash, which the host does not have", h.Name, r.GetName())
		}
	}
	_, t, err := p.target(ctx, h)
	if err != nil {
		return nil, err
	}
	return t.Exec(ctx, become, r)
}

// Put writes a file on a host.
func (p *Pool) Put(ctx context.Context, h *fleet.Host, become string, f *pluginv1.PutHeader, data io.Reader) error {
	_, t, err := p.target(ctx, h)
	if err != nil {
		return err
	}
	return t.Put(ctx, become, f, data)
}

// Get reads a file of a host.
func (p *Pool) Get(ctx context.Context, h *fleet.Host, become, path string, w io.Writer) error {
	_, t, err := p.target(ctx, h)
	if err != nil {
		return err
	}
	return t.Get(ctx, become, path, w)
}

// Features finds tools on a host. Those found are remembered for the run;
// those missing are looked for again, because an operation may install them.
func (p *Pool) Features(ctx context.Context, h *fleet.Host, names []string) (map[string]string, error) {
	c, t, err := p.target(ctx, h)
	if err != nil {
		return nil, err
	}
	out := map[string]string{}
	var ask []string
	_, unlock, err := p.take(ctx, h)
	if err != nil {
		return nil, err
	}
	for _, n := range names {
		if path, ok := c.features[n]; ok {
			out[n] = path
		} else {
			ask = append(ask, n)
		}
	}
	unlock()
	if len(ask) == 0 {
		return out, nil
	}
	found, err := t.Features(ctx, ask)
	if err != nil {
		return nil, err
	}
	maps.Copy(out, found)
	if _, unlock, err = p.take(ctx, h); err != nil {
		return nil, err
	}
	maps.Copy(c.features, found)
	unlock()
	return out, nil
}

// Wait returns once the host accepts the login and the condition holds, or
// when ctx ends; a wrong host key fails at once. It takes no lease.
func (p *Pool) Wait(ctx context.Context, h *fleet.Host, w lang.Condition) error {
	last := errors.New("no answer")
	for {
		err := p.reach(ctx, h, w)
		var final *permanentError
		if err == nil || errors.As(err, &final) {
			return err
		}
		if ctx.Err() == nil {
			last = err
		}
		select {
		case <-time.After(pollInterval):
		case <-ctx.Done():
			kind := KindUnreachable
			var oe *lang.OpError
			if errors.As(last, &oe) {
				kind = oe.Kind
			}
			return failf(kind, "gave up waiting: %v", last)
		}
	}
}

// reach tries once whether the host is in the condition w: it answers, a new
// connection can log in, a port listens, a path exists or a file has a text. The
// caller tries again after an error, unless it is permanent.
func (p *Pool) reach(ctx context.Context, h *fleet.Host, w lang.Condition) error {
	c, unlock, err := p.take(ctx, h)
	if err != nil {
		return err
	}
	defer unlock()
	client, err := p.connect(ctx, c)
	if err != nil {
		return err
	}
	if w.Kind == "login" {
		// the open connection proves nothing about the next one: a firewall lets it
		// go on, and sshd does not ask again
		second, err := p.dial(ctx, c.host)
		if err != nil {
			return undialled(fmt.Errorf("a new connection: %w", err))
		}
		return second.Close()
	}
	if !alive(client, cancelGrace) { // it may be rebooting
		_ = client.Close()
		return failf(KindUnreachable, "the connection was lost")
	}
	switch w.Kind {
	case "port":
		_, err = c.own(ctx, client, "wait_port", io.Discard, strconv.Itoa(w.Port))
	case "path":
		_, err = c.own(ctx, client, "wait_path", io.Discard, w.Path)
	case "regex":
		text := &capped{max: MaxOutput}
		if _, err = c.own(ctx, client, "wait_text", text, w.Path, strconv.Itoa(MaxOutput)); err == nil && !w.Regex.Match(text.Bytes()) {
			err = failf(KindNotYet, "no match in %s", w.Path)
		}
	}
	var oe *lang.OpError
	if errors.As(err, &oe) && oe.Kind == KindMissingTool {
		return &permanentError{err}
	}
	return err
}
