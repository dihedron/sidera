package notice

import (
	"bufio"
	"crypto/tls"
	"encoding/base64"
	"encoding/pem"
	"fmt"
	"io"
	"net"
	"net/http/httptest"
	"net/textproto"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/dihedron/sidera/pkg/sdk"
	"github.com/dihedron/sidera/pkg/sdk/sdktest"
)

// certificate is one for 127.0.0.1 and example.com, and a file with it as an
// authority.
func certificate(t *testing.T) (*tls.Config, string) {
	t.Helper()
	s := httptest.NewTLSServer(nil)
	defer s.Close()
	file := filepath.Join(t.TempDir(), "ca.pem")
	if err := os.WriteFile(file, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: s.Certificate().Raw}), 0o600); err != nil {
		t.Fatal(err)
	}
	return &tls.Config{Certificates: s.TLS.Certificates, MinVersion: tls.VersionTLS12}, file
}

// mailServer is a mail server that takes what is sent to it, or behaves as
// answers says: the answer to a command in place of the usual one.
type mailServer struct {
	conf    *tls.Config
	address string

	mu      sync.Mutex
	plain   bool // without STARTTLS
	answers map[string]string
	got     []letterGot
}

type letterGot struct{ from, to, data, auth string }

func newMailServer(t *testing.T) (*mailServer, string) {
	t.Helper()
	conf, ca := certificate(t)
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = l.Close() })
	s := &mailServer{conf: conf, address: l.Addr().String(), answers: map[string]string{}}
	go func() {
		for {
			conn, err := l.Accept()
			if err != nil {
				return
			}
			go s.serve(conn)
		}
	}()
	return s, ca
}

// behave sets the answers to commands from here on, and whether it has no
// STARTTLS.
func (s *mailServer) behave(answers map[string]string, plain bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.answers, s.plain = answers, plain
}

func (s *mailServer) isPlain() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.plain
}

func (s *mailServer) taken() []letterGot {
	s.mu.Lock()
	defer s.mu.Unlock()
	return slices.Clone(s.got)
}

func (s *mailServer) answer(command, usual string) string {
	s.mu.Lock()
	defer s.mu.Unlock()
	if a, ok := s.answers[command]; ok {
		return a
	}
	return usual
}

func (s *mailServer) serve(conn net.Conn) {
	defer func() { _ = conn.Close() }()
	r := bufio.NewReader(conn)
	secure := false
	var g letterGot
	say := func(text string) { _, _ = fmt.Fprintf(conn, "%s\r\n", text) }
	say(s.answer("", "220 ready"))
	for {
		line, err := r.ReadString('\n')
		if err != nil {
			return
		}
		command, rest, _ := strings.Cut(strings.TrimSpace(line), " ")
		switch command {
		case "EHLO":
			if secure || s.isPlain() {
				say("250-here\r\n250 AUTH PLAIN")
			} else {
				say("250-here\r\n250 STARTTLS")
			}
		case "STARTTLS":
			say("220 go on")
			c := tls.Server(conn, s.conf)
			conn, r, secure = c, bufio.NewReader(c), true
		case "AUTH":
			b, _ := base64.StdEncoding.DecodeString(strings.TrimPrefix(rest, "PLAIN "))
			g.auth = string(b)
			say(s.answer(command, "235 yes"))
		case "MAIL":
			g.from = rest
			say(s.answer(command, "250 yes"))
		case "RCPT":
			g.to = rest
			say(s.answer(command, "250 yes"))
		case "DATA":
			say("354 go on")
			b, err := io.ReadAll(textproto.NewReader(r).DotReader())
			if err != nil {
				return
			}
			g.data = string(b)
			a := s.answer(command, "250 taken")
			if strings.HasPrefix(a, "250") {
				s.mu.Lock()
				s.got = append(s.got, g)
				s.mu.Unlock()
			}
			say(a)
		case "QUIT":
			say("221 bye")
			return
		default:
			say("500 what?")
		}
	}
}

func (s *mailServer) last(t *testing.T) letterGot {
	t.Helper()
	got := s.taken()
	if len(got) == 0 {
		t.Fatal("no mail")
	}
	return got[len(got)-1]
}

func (s *mailServer) settings(ca, more string) string {
	return fmt.Sprintf("server: %s\nfrom: sidera@example.org\ndomains: [example.org]\nca: %s\n%s", s.address, ca, more)
}

// addressed gives each notice of the harness an address, as the rules of e-mail
// have; plugins have none.
func addressed(p *sdk.Plugin, to string) *sdk.Plugin {
	c := p.Channels[0].(sdk.ChannelOf[smtpSettings])
	send := c.Send
	c.Send = func(ctx ctx, s smtpSettings, n sdk.Notice) error { n.To = to; return send(ctx, s, n) }
	p.Channels = []sdk.Channel{c}
	return p
}

func TestMail(t *testing.T) {
	s, ca := newMailServer(t)
	t.Setenv("NOTICE_PASSWORD", "s3cr3t-of-mail")
	p := addressed(builtin(quiet(t)), "ops@example.org")
	sdktest.Channel(t, p, "smtp", s.settings(ca, "user: me\npassword: env:NOTICE_PASSWORD\n"), func(n sdk.Notice) {
		g := s.last(t)
		if g.auth != "\x00me\x00s3cr3t-of-mail" || g.from != "FROM:<sidera@example.org>" || g.to != "TO:<ops@example.org>" {
			t.Errorf("%+v", g)
		}
		m := readMail(t, g.data)
		if m.subject != name(n.Subject) || m.text != strings.TrimRight(n.Text, "\n") {
			t.Errorf("%q\n%q, want %q", m.subject, m.text, n.Text)
		}
		h := m.header
		if h.Get("Message-Id") != "<"+n.ID+"@example.org>" || h.Get("Auto-Submitted") != "auto-generated" || h.Get("To") != "ops@example.org" || h.Get("From") != `"sidera" <sidera@example.org>` || len(h) != 9 {
			t.Errorf("%v", h)
		}
		for line := range strings.SplitSeq(g.data, "\n") {
			for _, c := range []byte(line) {
				if c < ' ' && c != '\t' || c > '~' {
					t.Errorf("%q has the byte %#x", line, c)
				}
			}
		}
	})
}

func TestMailFails(t *testing.T) {
	t.Setenv("NOTICE_PASSWORD", "s3cr3t-of-mail")
	s, ca := newMailServer(t)
	login := "user: me\npassword: env:NOTICE_PASSWORD\n"
	for _, c := range []struct{ command, answer, want string }{
		{"AUTH", "535 not you, s3cr3t", "permission"},
		{"AUTH", "454 later", "unavailable"},
		{"MAIL", "530 sign in first", "permission"},
		{"RCPT", "550 nobody of that name", "invalid_argument"},
		{"RCPT", "450 later", "unavailable"},
		{"DATA", "554 spam", "invalid_argument"},
		{"", "554 go away", "unavailable"},
	} {
		s.behave(map[string]string{c.command: c.answer}, false)
		sdktest.ChannelFails(t, addressed(builtin(quiet(t)), "ops@example.org"), "smtp", s.settings(ca, login), c.want)
	}
	s.behave(nil, false)
	p := func(to string) *sdk.Plugin { return addressed(builtin(quiet(t)), to) }
	sdktest.ChannelFails(t, p("ops@evil.example"), "smtp", s.settings(ca, ""), "invalid_argument")
	sdktest.ChannelFails(t, p(""), "smtp", s.settings(ca, ""), "invalid_argument")
	sdktest.ChannelFails(t, p("ops@example.org"), "smtp", fmt.Sprintf("server: %s\nfrom: sidera@example.org\ndomains: [example.org]\n", s.address), "certificate")
	s.behave(nil, true)
	sdktest.ChannelFails(t, p("ops@example.org"), "smtp", s.settings(ca, login), "certificate")
	if got := s.taken(); len(got) != 0 {
		t.Errorf("%+v", got)
	}

	// one that takes the connection, and says nothing
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	s.address = l.Addr().String()
	sdktest.ChannelFails(t, p("ops@example.org"), "smtp", s.settings(ca, ""), "timeout")
	_ = l.Close()
	sdktest.ChannelFails(t, p("ops@example.org"), "smtp", s.settings(ca, ""), "unavailable")
}
