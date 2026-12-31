package remote

import (
	"crypto/ed25519"
	"crypto/rand"
	"encoding/pem"
	"errors"
	"io"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"sync"
	"testing"

	"golang.org/x/crypto/ssh"
)

func newSigner(t testing.TB) (ssh.Signer, ed25519.PrivateKey) {
	t.Helper()
	_, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	s, err := ssh.NewSignerFromKey(priv)
	if err != nil {
		t.Fatal(err)
	}
	return s, priv
}

// keyFile writes a private key as OpenSSH does.
func keyFile(t *testing.T, priv ed25519.PrivateKey, passphrase string) string {
	t.Helper()
	b, err := ssh.MarshalPrivateKey(priv, "")
	if passphrase != "" {
		b, err = ssh.MarshalPrivateKeyWithPassphrase(priv, "", []byte(passphrase))
	}
	if err != nil {
		t.Fatal(err)
	}
	f := filepath.Join(t.TempDir(), "id")
	if err := os.WriteFile(f, pem.EncodeToMemory(b), 0o600); err != nil {
		t.Fatal(err)
	}
	return f
}

// server is an SSH server that runs commands on this machine.
type server struct {
	addr   string
	port   int
	signer ssh.Signer // its host key

	mu    sync.Mutex
	conns []net.Conn
	cmds  int
	peak  int // sessions at once
	reset int // connections to reset before a word
	open  int
	kex   []string // the key exchanges it has; none: the library's own
	auths int      // tries to log in
	// check decides about the keys in place of those given; nil: those do
	check func(ssh.ConnMetadata, ssh.PublicKey) (*ssh.Permissions, error)
}

// serve starts a server; it accepts the keys and the password given.
func serve(t *testing.T, host ssh.Signer, password string, keys ...ssh.PublicKey) *server {
	t.Helper()
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	s := &server{addr: l.Addr().String(), signer: host}
	_, port, _ := net.SplitHostPort(s.addr)
	s.port, _ = strconv.Atoi(port)
	cfg := &ssh.ServerConfig{
		PublicKeyCallback: func(m ssh.ConnMetadata, k ssh.PublicKey) (*ssh.Permissions, error) {
			s.mu.Lock()
			check := s.check
			s.mu.Unlock()
			if check != nil {
				return check(m, k)
			}
			for _, want := range keys {
				if string(want.Marshal()) == string(k.Marshal()) {
					return nil, nil
				}
			}
			return nil, errors.New("unknown key")
		},
	}
	if password != "" {
		cfg.KeyboardInteractiveCallback = func(_ ssh.ConnMetadata, ask ssh.KeyboardInteractiveChallenge) (*ssh.Permissions, error) {
			a, err := ask("", "", []string{"Password: "}, []bool{false})
			if err == nil && (len(a) != 1 || a[0] != password) {
				err = errors.New("wrong")
			}
			return nil, err
		}
	}
	cfg.AuthLogCallback = func(ssh.ConnMetadata, string, error) {
		s.mu.Lock()
		s.auths++
		s.mu.Unlock()
	}
	cfg.AddHostKey(host)
	var wg sync.WaitGroup
	wg.Go(func() {
		for {
			c, err := l.Accept()
			if err != nil {
				return
			}
			s.mu.Lock()
			s.conns = append(s.conns, c)
			reset := s.reset > 0
			if reset {
				s.reset--
			}
			s.mu.Unlock()
			if reset {
				_ = c.(*net.TCPConn).SetLinger(0)
				_ = c.Close()
				continue
			}
			wg.Go(func() { s.serve(c, cfg) })
		}
	})
	t.Cleanup(func() { _ = l.Close(); s.drop(); wg.Wait() })
	return s
}

// drop cuts every connection.
func (s *server) drop() {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, c := range s.conns {
		_ = c.Close()
	}
	s.conns = nil
}

func (s *server) count() (conns, cmds int) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return len(s.conns), s.cmds
}

func (s *server) serve(c net.Conn, cfg *ssh.ServerConfig) {
	mine := *cfg
	s.mu.Lock()
	mine.KeyExchanges = s.kex
	s.mu.Unlock()
	conn, chans, reqs, err := ssh.NewServerConn(c, &mine)
	if err != nil {
		_ = c.Close()
		return
	}
	defer func() { _ = conn.Close() }()
	go ssh.DiscardRequests(reqs)
	for nc := range chans {
		switch nc.ChannelType() {
		case "session":
			ch, rs, err := nc.Accept()
			if err == nil {
				go s.session(ch, rs)
			}
		case "direct-tcpip":
			var to struct {
				Host  string
				Port  uint32
				OHost string
				OPort uint32
			}
			if err := ssh.Unmarshal(nc.ExtraData(), &to); err != nil {
				_ = nc.Reject(ssh.ConnectionFailed, "")
				continue
			}
			out, err := net.Dial("tcp", net.JoinHostPort(to.Host, strconv.Itoa(int(to.Port))))
			if err != nil {
				_ = nc.Reject(ssh.ConnectionFailed, err.Error())
				continue
			}
			ch, rs, err := nc.Accept()
			if err != nil {
				continue
			}
			go ssh.DiscardRequests(rs)
			go func() { _, _ = io.Copy(ch, out); _ = ch.Close() }()
			go func() { _, _ = io.Copy(out, ch); _ = out.Close() }()
		default:
			_ = nc.Reject(ssh.UnknownChannelType, "")
		}
	}
}

func (s *server) session(ch ssh.Channel, reqs <-chan *ssh.Request) {
	s.mu.Lock()
	s.open++
	s.peak = max(s.peak, s.open)
	s.mu.Unlock()
	defer func() {
		s.mu.Lock()
		s.open--
		s.mu.Unlock()
		_ = ch.Close()
	}()
	var cmd *exec.Cmd
	done := make(chan int, 1)
	for {
		select {
		case code := <-done:
			_, _ = ch.SendRequest("exit-status", false, ssh.Marshal(struct{ C uint32 }{uint32(code)}))
			return
		case r, ok := <-reqs:
			switch {
			case !ok:
				if cmd != nil {
					_ = cmd.Process.Kill()
					<-done
				}
				return
			case r.Type == "exec" && cmd == nil:
				var line struct{ S string }
				_ = ssh.Unmarshal(r.Payload, &line)
				s.mu.Lock()
				s.cmds++
				s.mu.Unlock()
				cmd = exec.Command("sh", "-c", line.S)
				cmd.Stdout, cmd.Stderr = ch, ch.Stderr()
				in, err := cmd.StdinPipe()
				if err == nil {
					err = cmd.Start()
				}
				_ = r.Reply(err == nil, nil)
				if err != nil {
					return
				}
				go func() { _, _ = io.Copy(in, ch); _ = in.Close() }()
				go func() {
					_ = cmd.Wait()
					done <- max(cmd.ProcessState.ExitCode(), 0)
				}()
			case r.Type == "signal" && cmd != nil:
				_ = cmd.Process.Kill()
			default:
				if r.WantReply {
					_ = r.Reply(false, nil)
				}
			}
		}
	}
}
