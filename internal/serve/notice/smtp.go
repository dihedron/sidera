package notice

import (
	"bytes"
	"cmp"
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"mime"
	"mime/quotedprintable"
	"net"
	"net/mail"
	"net/smtp"
	"net/textproto"
	"os"
	"strings"
	"time"

	"github.com/dihedron/sidera/internal/serve/store"
	"github.com/dihedron/sidera/pkg/sdk"
)

// smtpSettings are those of a channel for e-mail.
type smtpSettings struct {
	Server   string     `sidera:"server,required" doc:"the mail server and its port, such as smtp.example.org:587; with 465 the connection begins with TLS, with any other STARTTLS has to follow"`
	User     string     `sidera:"user" doc:"who signs in to the server; without it nobody does"`
	Password sdk.Secret `sidera:"password" doc:"the password of user"`
	From     string     `sidera:"from,required" doc:"the address that the mail comes from"`
	Domains  []string   `sidera:"domains,required" doc:"the domains that rules may send mail to"`
	CA       string     `sidera:"ca" doc:"a file with the certificate of an authority, in PEM, to trust besides those of the system"`
}

// check refuses settings that could never send anything.
func (s smtpSettings) check() error {
	if _, _, err := net.SplitHostPort(s.Server); err != nil {
		return fmt.Errorf("server: want NAME:PORT: %w", err)
	}
	if err := store.CheckAddress(s.From); err != nil {
		return fmt.Errorf("from: %w", err)
	}
	if len(s.Domains) == 0 {
		return errors.New("domains: want at least one, or no rule can use the channel")
	}
	if (s.User == "") != (len(s.Password) == 0) {
		return errors.New("want both user and password, or none")
	}
	_, err := trust(s.CA)
	return err
}

// send sends a notice to its address, as a mail of its own.
func (s smtpSettings) send(ctx context.Context, n sdk.Notice) error {
	if err := errors.Join(s.check(), store.CheckAddress(n.To)); err != nil {
		return &sdk.Error{Kind: "invalid_argument", Message: err.Error()}
	}
	if !store.InDomains(n.To, s.Domains) { // whatever the database says
		return sdk.Errorf("invalid_argument", "the address is in none of the domains of the channel")
	}
	host, port, _ := net.SplitHostPort(s.Server) // check has done it
	cas, err := trust(s.CA)
	if err != nil {
		return err
	}
	conf := &tls.Config{ServerName: host, RootCAs: cas, MinVersion: tls.VersionTLS12}
	conn, err := (&net.Dialer{}).DialContext(ctx, "tcp", s.Server)
	if err != nil {
		return failed(err)
	}
	defer func() { _ = conn.Close() }()
	// net/smtp knows no context: what ends it is the connection
	defer context.AfterFunc(ctx, func() { _ = conn.SetDeadline(time.Now()) })()
	if port == "465" {
		conn = tls.Client(conn, conf)
	}
	c, err := smtp.NewClient(conn, host)
	if err != nil {
		return failed(err)
	}
	if h, err := os.Hostname(); err == nil {
		if err := c.Hello(h); err != nil {
			return failed(err)
		}
	}
	if port != "465" {
		if ok, _ := c.Extension("STARTTLS"); !ok {
			return sdk.Errorf("certificate", "the mail server offers no STARTTLS")
		}
		if err := c.StartTLS(conf); err != nil {
			return failed(err)
		}
	}
	if s.User != "" {
		if err := c.Auth(smtp.PlainAuth("", s.User, string(s.Password), host)); err != nil {
			return cmp.Or(refusal(err, "permission"), failed(err))
		}
	}
	for _, step := range []func() error{
		func() error { return c.Mail(s.From) },
		func() error { return c.Rcpt(n.To) },
		func() error {
			w, err := c.Data()
			if err != nil {
				return err
			}
			if _, err := w.Write(letter(s.From, n)); err != nil {
				return err
			}
			return w.Close()
		},
	} {
		if err := step(); err != nil {
			return cmp.Or(refusal(err, "invalid_argument"), failed(err))
		}
	}
	_ = c.Quit() // the server has taken the mail
	return nil
}

// refusal is what a mail server says for good, as an error of a kind; nil if it
// says something else, such as to come back later.
func refusal(err error, kind string) error {
	var e *textproto.Error
	if !errors.As(err, &e) || e.Code < 500 {
		return nil
	}
	if e.Code == 530 || e.Code == 534 || e.Code == 535 {
		kind = "permission"
	}
	return sdk.Errorf(kind, "the mail server answered %d %s", e.Code, e.Msg)
}

// letter is the mail: plain text, in lines that every server takes.
func letter(from string, n sdk.Notice) []byte {
	var b bytes.Buffer
	_, domain, _ := strings.Cut(from, "@")
	for _, h := range [][2]string{
		{"From", (&mail.Address{Name: "sidera", Address: from}).String()},
		{"To", n.To},
		{"Subject", mime.QEncoding.Encode("utf-8", name(n.Subject))},
		{"Date", time.Now().UTC().Format(time.RFC1123Z)},
		{"Message-ID", "<" + n.ID + "@" + domain + ">"},
		{"Auto-Submitted", "auto-generated"}, // so that no absence note answers
		{"MIME-Version", "1.0"},
		{"Content-Type", "text/plain; charset=utf-8"},
		{"Content-Transfer-Encoding", "quoted-printable"},
	} {
		b.WriteString(h[0] + ": " + h[1] + "\r\n")
	}
	b.WriteString("\r\n")
	w := quotedprintable.NewWriter(&b)
	_, _ = w.Write([]byte(strings.ReplaceAll(n.Text, "\n", "\r\n"))) // to memory
	_ = w.Close()
	return b.Bytes()
}
