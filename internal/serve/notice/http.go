package notice

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/dihedron/sidera/pkg/sdk"
)

// slackSettings are those of a channel of Slack, or of what takes the same
// messages, such as Mattermost and Rocket.Chat.
type slackSettings struct {
	URL sdk.Secret `sidera:"url,required" doc:"the address of the incoming webhook, which is a secret: whoever has it can write to the channel"`
	CA  string     `sidera:"ca" doc:"a file with the certificate of an authority, in PEM, to trust besides those of the system"`
}

// webhookSettings are those of a channel that posts JSON.
type webhookSettings struct {
	URL    string     `sidera:"url,required" doc:"the address that gets the messages, with https"`
	Secret sdk.Secret `sidera:"secret,required" doc:"what the messages are signed with, as Standard Webhooks has it: 24 to 64 random bytes in base64, with or without whsec_ before them"`
	CA     string     `sidera:"ca" doc:"a file with the certificate of an authority, in PEM, to trust besides those of the system"`
}

func (s slackSettings) check() error {
	_, err := trust(s.CA)
	return errors.Join(checkURL(string(s.URL)), err)
}

func (s webhookSettings) check() error {
	_, err := s.key()
	_, cerr := trust(s.CA)
	return errors.Join(checkURL(s.URL), err, cerr)
}

// checkURL wants an address with TLS. The error does not have it, as it may be a
// secret.
func checkURL(text string) error {
	if u, err := url.Parse(text); err != nil || u.Scheme != "https" || u.Host == "" {
		return errors.New("url: want an address that starts with https://")
	}
	return nil
}

// trust are the authorities whose certificates count: those of the system, and
// the one of a file if there is one.
func trust(file string) (*x509.CertPool, error) {
	if file == "" {
		return nil, nil
	}
	if !filepath.IsAbs(file) {
		return nil, fmt.Errorf("ca: %s: want an absolute path", file)
	}
	pem, err := os.ReadFile(file) //nolint:gosec // the administrator's file
	if err != nil {
		return nil, fmt.Errorf("ca: %w", err)
	}
	cas, err := x509.SystemCertPool()
	if err != nil {
		cas = x509.NewCertPool()
	}
	if !cas.AppendCertsFromPEM(pem) {
		return nil, fmt.Errorf("ca: %s: no certificate in PEM", file)
	}
	return cas, nil
}

// slackEscape writes the characters that have a meaning in a message of Slack.
var slackEscape = strings.NewReplacer("&", "&amp;", "<", "&lt;", ">", "&gt;")

// send posts the notice as text. The facts, whose names anybody may have
// chosen, are in a block of code: Mattermost would find markup and people in
// them otherwise, whatever is escaped.
func (s slackSettings) send(ctx context.Context, n sdk.Notice) error {
	if err := s.check(); err != nil {
		return &sdk.Error{Kind: "invalid_argument", Message: err.Error()}
	}
	text := strings.ReplaceAll(n.Text, "`", "'")
	first, rest, _ := strings.Cut(text, "\n\n")
	facts := strings.TrimSpace(strings.TrimSuffix(strings.TrimSpace(rest), n.URL))
	text = slackEscape.Replace(first)
	if facts != "" {
		text += "\n```\n" + slackEscape.Replace(facts) + "\n```"
	}
	body, err := json.Marshal(map[string]string{"text": text + "\n" + slackEscape.Replace(n.URL)})
	if err != nil {
		return err
	}
	return post(ctx, string(s.URL), s.CA, body, nil)
}

// message is the body that a webhook gets: Notice in the documentation of the
// API.
type message struct {
	Version  int         `json:"version"`
	Event    string      `json:"event"`
	At       time.Time   `json:"at"`
	Held     int         `json:"held"`
	Voyage   *messageOf  `json:"voyage,omitempty"`
	Project  *messageOf  `json:"project,omitempty"`
	Schedule string      `json:"schedule,omitempty"`
	Run      *messageRun `json:"run,omitempty"`
	URL      string      `json:"url"`
}

type messageOf struct {
	ID   int64  `json:"id"`
	Name string `json:"name"`
}

type messageRun struct {
	ID      int64      `json:"id"`
	Mode    string     `json:"mode"`
	State   string     `json:"state"`
	AskedBy string     `json:"asked_by"`
	Started *time.Time `json:"started,omitempty"`
	Ended   *time.Time `json:"ended,omitempty"`
}

// body is a notice as a webhook gets it.
func body(n sdk.Notice) ([]byte, error) {
	of := func(o sdk.NoticeOf) *messageOf {
		if o == (sdk.NoticeOf{}) {
			return nil
		}
		return &messageOf{o.ID, o.Name}
	}
	at := func(t time.Time) *time.Time {
		if t.IsZero() {
			return nil
		}
		t = t.UTC()
		return &t
	}
	m := message{Version: 1, Event: n.Event, At: n.At.UTC(), Held: n.Held, Voyage: of(n.Voyage), Project: of(n.Project), Schedule: n.Schedule, URL: n.URL}
	if r := n.Run; r != nil {
		m.Run = &messageRun{ID: r.ID, Mode: r.Mode, State: r.State, AskedBy: r.AskedBy, Started: at(r.Started), Ended: at(r.Ended)}
	}
	return json.Marshal(m)
}

// key is what the secret of a webhook stands for.
func (s webhookSettings) key() ([]byte, error) {
	k, err := base64.StdEncoding.DecodeString(strings.TrimPrefix(string(s.Secret), "whsec_"))
	if err != nil || len(k) < 24 || len(k) > 64 {
		return nil, errors.New("secret: want 24 to 64 bytes in base64, as openssl rand -base64 32 makes them")
	}
	return k, nil
}

// signature signs a message as Standard Webhooks says.
func signature(key []byte, id string, at time.Time, body []byte) string {
	h := hmac.New(sha256.New, key)
	_, _ = fmt.Fprintf(h, "%s.%d.%s", id, at.Unix(), body) // never fails
	return "v1," + base64.StdEncoding.EncodeToString(h.Sum(nil))
}

// send posts the notice as JSON, signed.
func (s webhookSettings) send(ctx context.Context, n sdk.Notice) error {
	if err := s.check(); err != nil {
		return &sdk.Error{Kind: "invalid_argument", Message: err.Error()}
	}
	key, err := s.key()
	if err != nil {
		return err
	}
	b, err := body(n)
	if err != nil {
		return err
	}
	now := time.Now()
	return post(ctx, s.URL, s.CA, b, map[string]string{
		"webhook-id": n.ID, "webhook-timestamp": strconv.FormatInt(now.Unix(), 10), "webhook-signature": signature(key, n.ID, now, b),
	})
}

// post sends JSON to an address. Of the answer it reads the status alone, and it
// follows no redirect: that would be an address that nobody has configured. No
// error has the address.
func post(ctx context.Context, to, ca string, body []byte, headers map[string]string) error {
	cas, err := trust(ca)
	if err != nil {
		return err
	}
	r, err := http.NewRequestWithContext(ctx, http.MethodPost, to, bytes.NewReader(body))
	if err != nil {
		return checkURL("")
	}
	r.Header.Set("Content-Type", "application/json")
	r.Header.Set("User-Agent", "sidera")
	for k, v := range headers {
		r.Header.Set(k, v)
	}
	t := &http.Transport{Proxy: http.ProxyFromEnvironment, TLSClientConfig: &tls.Config{RootCAs: cas, MinVersion: tls.VersionTLS12}, DisableKeepAlives: true, ForceAttemptHTTP2: true}
	client := &http.Client{Transport: t, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	a, err := client.Do(r)
	if err != nil {
		var u *url.Error
		if errors.As(err, &u) {
			err = u.Err
		}
		return failed(err)
	}
	_ = a.Body.Close()
	kind := "unavailable"
	switch {
	case a.StatusCode/100 == 2:
		return nil
	case a.StatusCode == http.StatusUnauthorized, a.StatusCode == http.StatusForbidden:
		kind = "permission"
	case a.StatusCode == http.StatusNotFound, a.StatusCode == http.StatusGone:
		kind = "not_found"
	case a.StatusCode/100 == 3, a.StatusCode/100 == 4 && a.StatusCode != http.StatusTooManyRequests && a.StatusCode != http.StatusRequestTimeout:
		kind = "invalid_argument"
	}
	return sdk.Errorf(kind, "the answer was %d %s", a.StatusCode, http.StatusText(a.StatusCode))
}

// failed is an error of a connection.
func failed(err error) error {
	var c *tls.CertificateVerificationError
	if errors.As(err, &c) {
		return &sdk.Error{Kind: "certificate", Message: err.Error()}
	}
	return &sdk.Error{Kind: "unavailable", Message: err.Error()}
}
