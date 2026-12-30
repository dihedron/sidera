package notice

import (
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"mime"
	"mime/quotedprintable"
	"net/http"
	"net/http/httptest"
	"net/mail"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"
	"unicode"

	yaml "go.yaml.in/yaml/v3"

	"github.com/dihedron/sidera/internal/serve/store"
	"github.com/dihedron/sidera/pkg/sdk"
	"github.com/dihedron/sidera/pkg/sdk/sdktest"
)

type ctx = context.Context

func quiet(t *testing.T) *slog.Logger { return slog.New(slog.NewTextHandler(t.Output(), nil)) }

type mailRead struct {
	header        mail.Header
	subject, text string
}

// readMail reads a mail as its reader does.
func readMail(t *testing.T, raw string) mailRead {
	t.Helper()
	m, err := mail.ReadMessage(strings.NewReader(raw))
	if err != nil {
		t.Fatalf("%v in %q", err, raw)
	}
	subject, err := (&mime.WordDecoder{}).DecodeHeader(m.Header.Get("Subject"))
	if err != nil {
		t.Fatal(err)
	}
	b, err := io.ReadAll(quotedprintable.NewReader(m.Body))
	if err != nil {
		t.Fatal(err)
	}
	return mailRead{m.Header, subject, strings.TrimRight(strings.ReplaceAll(string(b), "\r\n", "\n"), "\n")}
}

func ofBackup(event string) *store.Notice {
	start := time.Date(2027, 1, 4, 1, 30, 0, 0, time.UTC)
	end := start.Add(11 * time.Minute)
	return &store.Notice{
		Key: "k", At: end, Event: event, VoyageID: 12, Voyage: "nightly-backup", ProjectID: 3, Project: "ops", Schedule: "every-night", Zone: "Europe/Rome",
		Run: 1482, Mode: "apply", State: "failed", AskedBy: "backups", Started: &start, Ended: &end,
	}
}

func TestCompose(t *testing.T) {
	n := Compose(ofBackup(store.EventFailed), "https://sidera.example.org")
	want := `The voyage nightly-backup failed.

Run        1482, apply
Asked by   schedule every-night (program backups)
Started    2027-01-04 02:30 CET
Ended      2027-01-04 02:41 CET

https://sidera.example.org/runs/1482
`
	if n.Subject != "[sidera] nightly-backup failed" || n.Text != want {
		t.Errorf("%s\n%s", n.Subject, n.Text)
	}
	for _, e := range store.NoticeEvents {
		if s := says[e.Name]; s[0] == "" || s[1] == "" {
			t.Errorf("%s says nothing", e.Name)
		}
	}
	until := time.Date(2027, 1, 5, 9, 0, 0, 0, time.UTC)
	for _, c := range []struct {
		n    store.Notice
		want []string
		not  string
	}{
		{store.Notice{Event: store.EventWaiting, Run: 7, Mode: "apply", Voyage: "v", AskedBy: "bob", Until: &until, Held: 1}, []string{"Asked by   bob\n", "Answer by  2027-01-05 09:00 UTC", "happened 1 time more", "/runs/7"}, "Ended"},
		{store.Notice{Event: store.EventLeftOut, VoyageID: 12, Voyage: "v", Schedule: "nightly", Zone: "nowhere", At: until, Held: 3}, []string{"Schedule   nightly\nTime       2027-01-05 09:00 UTC", "happened 3 times more", "/voyages/12"}, "Run"},
		{store.Notice{Event: store.EventCommit, ProjectID: 3, Project: "ops"}, []string{"commit of the project ops waits", "/projects/3"}, "voyage"},
		{store.Notice{Event: store.EventTest}, []string{"This is a test of a rule for notices. Nothing happened.\n", "/notices"}, "voyage"},
	} {
		got := Compose(&c.n, "https://s")
		for _, w := range c.want {
			if !strings.Contains(got.Text, w) {
				t.Errorf("%s lacks %q:\n%s", c.n.Event, w, got.Text)
			}
		}
		if strings.Contains(got.Text, c.not) || strings.Contains(got.Subject, "%") || strings.HasSuffix(got.Subject, " ") {
			t.Errorf("%s:\n%s\n%s", c.n.Event, got.Subject, got.Text)
		}
	}
}

// Whoever chose the name in a notice adds no line to it, no header to a mail and
// no part to the message of a chat.
func FuzzMessages(f *testing.F) {
	for _, s := range []string{"", "bob", "bob\r\nBcc: x@evil.example", "<!channel>", "```\n@all", "\u202e\u2028é", "a\x00b", strings.Repeat("é", 300)} {
		f.Add(s)
	}
	f.Fuzz(func(t *testing.T, asked string) {
		s := ofBackup(store.EventFailed)
		plain := strings.Count(Compose(s, "https://s").Text, "\n")
		s.Schedule, s.AskedBy = "", asked
		n := Compose(s, "https://s")
		if name(asked) == "" {
			plain-- // nothing is said of who asked
		}
		if strings.Count(n.Text, "\n") != plain {
			t.Errorf("%q", n.Text)
		}
		for _, r := range n.Text {
			if r != '\n' && unicode.IsControl(r) {
				t.Errorf("%q", n.Text)
			}
		}
		n.Subject = asked // it never has this, and would be no worse for it
		m := readMail(t, string(letter("sidera@example.org", n)))
		if len(m.header) != 9 || m.text != strings.TrimRight(n.Text, "\n") {
			t.Errorf("%v\n%q", m.header, m.text)
		}
		var x message
		if b, err := body(n); err != nil || json.Unmarshal(b, &x) != nil || x.Run.AskedBy != n.Run.AskedBy {
			t.Errorf("%v, %+v", err, x)
		}
	})
}

// receiver is an HTTPS server that keeps the last request.
type receiver struct {
	*httptest.Server
	ca string

	mu     sync.Mutex
	status int
	header http.Header
	body   []byte
	count  int
}

// answers sets the status of the next answers, and counts from here on.
func (r *receiver) answers(status int) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.status, r.count = status, 0
}

func (r *receiver) asked() int {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.count
}

func newReceiver(t *testing.T) *receiver {
	t.Helper()
	r := &receiver{status: http.StatusOK}
	r.Server = httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, q *http.Request) {
		b, _ := io.ReadAll(q.Body)
		r.mu.Lock()
		r.count++
		r.header, r.body = q.Header, b
		status := r.status
		r.mu.Unlock()
		if status == 0 {
			<-q.Context().Done()
			return
		}
		w.Header().Set("Location", r.URL+"/elsewhere")
		w.WriteHeader(status)
	}))
	t.Cleanup(r.Close)
	_, r.ca = certificate(t)
	return r
}

func TestSlack(t *testing.T) {
	r := newReceiver(t)
	t.Setenv("NOTICE_URL", r.URL+"/T0/s3cr3t-of-chat")
	settings := "url: env:NOTICE_URL\nca: " + r.ca
	sdktest.Channel(t, builtin(quiet(t)), "slack", settings, func(n sdk.Notice) {
		var m map[string]string
		if err := json.Unmarshal(r.body, &m); err != nil || len(m) != 1 {
			t.Fatalf("%v: %s", err, r.body)
		}
		s := m["text"]
		if strings.ContainsAny(s, "<>") || !strings.HasSuffix(s, "\n"+n.URL) || strings.Count(s, "```")%2 != 0 || strings.Count(s, "```") > 2 {
			t.Errorf("%s", s)
		}
	})
	// what anybody may have chosen is in the block of code
	n := ofBackup(store.EventFailed)
	n.Schedule, n.AskedBy = "", "@all ```[x](y)"
	c := Compose(n, "https://s")
	if err := (slackSettings{URL: sdk.Secret(r.URL), CA: r.ca}).send(t.Context(), c); err != nil {
		t.Fatal(err)
	}
	var m map[string]string
	if err := json.Unmarshal(r.body, &m); err != nil {
		t.Fatal(err)
	}
	if parts := strings.Split(m["text"], "```"); len(parts) != 3 || !strings.Contains(parts[1], "@all '''[x](y)") || parts[0] != "The voyage nightly-backup failed.\n" {
		t.Errorf("%q", parts)
	}
	fails(t, r, "slack", settings)
}

// ofStandard is the example of the Standard Webhooks specification: what a
// message is signed with, its ID and its signature.
var ofStandard = [...]string{"whsec_MfKQ9r8GKYqrTwjUPD8ILPZIo2LaLaSw", "msg_p5jXN8AQM9LWM0D4loKWxJek", "v1,g0hM9SsE+OTPJTGt/tmIKtSyZlE3uFJELVlNIOLJ1OE="}

func TestWebhook(t *testing.T) {
	r := newReceiver(t)
	t.Setenv("NOTICE_HOOK", ofStandard[0])
	settings := "url: " + r.URL + "/hook\nsecret: env:NOTICE_HOOK\nca: " + r.ca
	key, err := webhookSettings{Secret: sdk.Secret(strings.TrimPrefix(ofStandard[0], "whsec_"))}.key()
	if err != nil {
		t.Fatal(err)
	}
	sdktest.Channel(t, builtin(quiet(t)), "webhook", settings, func(n sdk.Notice) {
		var m message
		if err := json.Unmarshal(r.body, &m); err != nil || m.Version != 1 || m.Event != n.Event || m.Voyage != nil && m.Voyage.Name != n.Voyage.Name || (m.Run == nil) != (n.Run == nil) || m.URL != n.URL {
			t.Errorf("%v: %s", err, r.body)
		}
		sec, err := strconv.ParseInt(r.header.Get("webhook-timestamp"), 10, 64)
		if err != nil || time.Since(time.Unix(sec, 0)).Abs() > time.Minute || r.header.Get("webhook-id") != n.ID ||
			r.header.Get("webhook-signature") != signature(key, n.ID, time.Unix(sec, 0), r.body) || r.header.Get("Content-Type") != "application/json" {
			t.Errorf("%v: %v", err, r.header)
		}
	})
	fails(t, r, "webhook", settings)
}

func TestSignature(t *testing.T) {
	key, err := webhookSettings{Secret: sdk.Secret(ofStandard[0])}.key()
	if err != nil {
		t.Fatal(err)
	}
	if got := signature(key, ofStandard[1], time.Unix(1614265330, 0), []byte(`{"test": 2432232314}`)); got != ofStandard[2] {
		t.Error(got)
	}
}

// fails sends to a server that does not take it.
func fails(t *testing.T, r *receiver, kind, settings string) {
	t.Helper()
	for status, want := range map[int]string{0: "timeout", 302: "invalid_argument", 400: "invalid_argument", 401: "permission", 403: "permission", 404: "not_found", 410: "not_found", 429: "unavailable", 503: "unavailable"} {
		r.answers(status)
		sdktest.ChannelFails(t, builtin(quiet(t)), kind, settings, want)
		if n := r.asked(); n != 1 {
			t.Errorf("%d: asked %d times", status, n)
		}
	}
	untrusted, _, _ := strings.Cut(settings, "\nca:")
	sdktest.ChannelFails(t, builtin(quiet(t)), kind, untrusted, "certificate")
	r.CloseClientConnections()
	r.Close()
	sdktest.ChannelFails(t, builtin(quiet(t)), kind, settings, "unavailable")
}

func node(t *testing.T, text string) *yaml.Node {
	t.Helper()
	var n yaml.Node
	if err := yaml.Unmarshal([]byte(text), &n); err != nil {
		t.Fatal(err)
	}
	if len(n.Content) == 0 {
		return nil
	}
	return n.Content[0]
}

func TestOpen(t *testing.T) {
	dir := t.TempDir()
	file := filepath.Join(dir, "worker.yaml")
	if err := os.WriteFile(filepath.Join(dir, "key"), []byte("AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA=\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "url"), []byte("http://chat.example.org/s3cr3t"), 0o600); err != nil {
		t.Fatal(err)
	}
	open := func(kind, settings string) (*Channels, error) {
		return Open(t.Context(), Options{File: file, BaseURL: "https://s", Log: quiet(t), Channels: []Config{{Name: "x", Kind: kind, At: "channels[0]", Settings: node(t, settings)}}})
	}
	mail := "server: smtp.example.org:587\nfrom: a@example.org\ndomains: [example.org, example.com]\n"
	c, err := open("smtp", mail)
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	if k := c.Known(); len(k) != 1 || k[0].Name != "x" || !k[0].Mail() || len(k[0].Domains) != 2 {
		t.Errorf("%+v", k)
	}
	if _, err := open("webhook", "url: https://x.example.org\nsecret: file:key"); err != nil {
		t.Errorf("a secret from a file: %v", err)
	}
	for _, bad := range []struct{ kind, settings, want string }{
		{"smtp", "", "server"},
		{"smtp", strings.Replace(mail, ":587", "", 1), "want NAME:PORT"},
		{"smtp", strings.Replace(mail, "a@", "", 1), "from: "},
		{"smtp", strings.Replace(mail, "example.org, example.com", "", 1), "at least one"},
		{"smtp", mail + "user: x", "both user and password"},
		{"smtp", mail + "password: hunter2", "password"},
		{"smtp", mail + "ca: x.pem", "absolute path"},
		{"smtp", mail + "ca: " + filepath.Join(dir, "none"), "ca: "},
		{"smtp", mail + "ca: " + filepath.Join(dir, "key"), "no certificate"},
		{"smtp", mail + "from: b@example.org", "from"},
		{"slack", "url: file:url", "https://"},
		{"slack", "url: vault:kv/chat#url", "env:NAME or file:PATH"},
		{"webhook", "url: https://x.example.org\nsecret: file:url", "24 to 64 bytes"},
		{"teams", "", `no channel of the kind "teams"`},
	} {
		_, err := open(bad.kind, bad.settings)
		if err == nil || !strings.HasPrefix(err.Error(), "channels[0] (x): ") || !strings.Contains(err.Error(), bad.want) || strings.Contains(err.Error(), "s3cr3t") || strings.Contains(err.Error(), "hunter2") {
			t.Errorf("%s with %q: %v", bad.kind, bad.settings, err)
		}
	}
}

// What the pages say of a failure is ours; what the log has has no secret.
func TestSend(t *testing.T) {
	r := newReceiver(t)
	t.Setenv("NOTICE_URL", r.URL+"/s3cr3t-of-chat")
	var log strings.Builder
	c, err := Open(t.Context(), Options{File: "serve.yaml", BaseURL: "https://s", Log: slog.New(slog.NewTextHandler(&log, nil)), Channels: []Config{
		{Name: "chat", Kind: "slack", Settings: node(t, "url: env:NOTICE_URL\nca: "+r.ca)}, {Name: "log", Kind: Log},
	}})
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	send := func(channel string) (string, error) {
		n := ofBackup(store.EventFailed)
		n.Channel = channel
		return c.Send(t.Context(), n)
	}
	for _, name := range []string{"chat", "log"} {
		if why, err := send(name); why != "" || err != nil {
			t.Errorf("%s: %q, %v", name, why, err)
		}
	}
	if !strings.Contains(log.String(), "nightly-backup failed") {
		t.Errorf("%s", log.String())
	}
	r.answers(403)
	if why, err := send("chat"); !strings.Contains(why, "refused the message") || err == nil || strings.Contains(err.Error(), "s3cr3t") {
		t.Errorf("%q, %v", why, err)
	}
	if why, err := send("pager"); why == "" || err == nil {
		t.Errorf("%q, %v", why, err)
	}
	c.by["broken"] = &channel{kind: "slack", notifier: c.by["chat"].notifier, settings: c.by["log"].settings}
	if why, err := send("broken"); why == "" || err == nil {
		t.Errorf("%q, %v", why, err)
	}
}
