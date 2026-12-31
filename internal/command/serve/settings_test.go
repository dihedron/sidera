package serve

import (
	"bytes"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"fmt"
	"io"
	"log/slog"
	"math/big"
	"net"
	"net/http"
	"net/http/cookiejar"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/dihedron/sidera/internal/durability/dbos/dbostest"
	"github.com/dihedron/sidera/internal/exitcode"
	"github.com/dihedron/sidera/internal/plugin"
	"github.com/dihedron/sidera/internal/serve/attest"
	"github.com/dihedron/sidera/internal/serve/store"
)

// good is a configuration for both roles, in lines so that a test changes one.
var good = map[string]string{
	"public_url": `public_url: https://sidera.example.org/`,
	"state":      `state: {url: "postgres:///x", key: "env:SERVE_KEY", password: "env:SERVE_PW"}`,
	"plugins":    `plugins: [{name: lxd, version: 0.7.0, sha256: ` + strings.Repeat("a", 64) + `}]`,
}

// conf writes good with some lines changed; "" takes one away.
func conf(t testing.TB, change map[string]string) string {
	t.Helper()
	var b strings.Builder
	for _, m := range []map[string]string{good, change} {
		for k, line := range m {
			if _, changed := change[k]; changed && line == good[k] {
				continue
			}
			b.WriteString(line + "\n")
		}
	}
	name := filepath.Join(t.TempDir(), "serve.yaml")
	if err := os.WriteFile(name, []byte(b.String()), 0o600); err != nil {
		t.Fatal(err)
	}
	return name
}

func TestLoad(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("the defaults of production mode are paths of Unix")
	}
	t.Setenv("SERVE_KEY", base64.StdEncoding.EncodeToString(bytes.Repeat([]byte{7}, 32)))
	t.Setenv("SERVE_PW", "pw")
	set, err := load(t.Context(), conf(t, nil), "")
	if err != nil {
		t.Fatal(err)
	}
	if !set.web || !set.worker || set.development || set.publicURL != "https://sidera.example.org" || set.listen != "127.0.0.1:7433" || set.password != "pw" || len(set.key) != 32 ||
		set.runs != 4 || set.events != 90*24*time.Hour || set.syslog != "/dev/log" || set.directory != "/var/lib/sidera" {
		t.Errorf("%+v", set)
	}
	if set.agent != "" || set.attest != "" {
		t.Errorf("an identity that nobody asked for: %q, %q", set.agent, set.attest)
	}
	if runtime.GOOS == "linux" {
		set, err := load(t.Context(), conf(t, map[string]string{"identity": "identity: {spiffe: 'unix:///run/x.sock'}"}), "")
		if err != nil || set.agent != "unix:///run/x.sock" || set.attest != "/run/sidera/attest.sock" {
			t.Errorf("%+v, %v", set, err)
		}
	}
	for _, x := range []struct {
		p  plugin.Pin
		ok bool
	}{
		{plugin.Pin{Name: "lxd", Version: "0.7.0", SHA256: map[string]string{plugin.Platform: strings.Repeat("a", 64)}}, true},
		{plugin.Pin{Name: "lxd", Version: "0.7.0", SHA256: map[string]string{plugin.Platform: strings.Repeat("b", 64)}}, false},
		{plugin.Pin{Name: "lxd", Version: "0.7.0", SHA256: map[string]string{"plan9_arm": strings.Repeat("a", 64)}}, false},
		{plugin.Pin{Name: "lxd", Version: "0.7.1", SHA256: map[string]string{plugin.Platform: strings.Repeat("a", 64)}}, false},
	} {
		if err := set.allow()(x.p); (err == nil) != x.ok {
			t.Errorf("%+v: %v", x.p, err)
		}
	}
	// a web process does not read the key, and does not need it
	t.Setenv("SERVE_KEY", "nonsense")
	if set, err := load(t.Context(), conf(t, nil), "web"); err != nil || set.key != nil || set.worker {
		t.Errorf("web: %+v, %v", set, err)
	}
	t.Setenv("SERVE_KEY", base64.StdEncoding.EncodeToString(bytes.Repeat([]byte{7}, 32)))
	if set, err := load(t.Context(), conf(t, map[string]string{"public_url": "", "syslog": "syslog: none"}), "worker"); err != nil || set.web || set.syslog != "" {
		t.Errorf("worker: %+v, %v", set, err)
	}
	if _, err := load(t.Context(), conf(t, map[string]string{"public_url": "", "channels": "channels: [{name: a, kind: log}]"}), "worker"); err == nil || !strings.Contains(err.Error(), "links to the pages") {
		t.Errorf("a worker that does not know the address of the pages: %v", err)
	}
	for want, change := range map[string]map[string]string{
		"field lisen not found":        {"x": "lisen: 1"},
		"one YAML document":            {"x": "---\n{}"},
		"state.url is not set":         {"state": "state: {}"},
		"state.key is not set":         {"state": "state: {url: x}"},
		"state.key: want a reference":  {"state": "state: {url: x, key: hunter2}"},
		"state.password: secret":       {"state": `state: {url: x, password: "env:SERVE_NONE"}`},
		"state.key: want 32 bytes":     {"state": `state: {url: x, key: "env:SERVE_PW"}`},
		`public_url ""`:                {"public_url": ""},
		`public_url "http://x"`:        {"public_url": "public_url: http://x"},
		`public_url "https://x/y"`:     {"public_url": "public_url: https://x/y"},
		"want both certificate and":    {"tls": "tls: {certificate: a}"},
		"listens on this machine only": {"listen": "listen: 0.0.0.0:7433"},
		"runs: want at least 1":        {"runs": "runs: 0"},
		"want an absolute path":        {"directory": "directory: here"},
		`events "soon"`:                {"events": "events: soon"},
		"plugins[0]: invalid":          {"plugins": "plugins: [{name: A}]"},
		"plugins[0]: sha256":           {"plugins": "plugins: [{name: a, version: 1.0.0, sha256: x}]"},
		`channels[0]: the name " x"`:   {"channels": "channels: [{name: ' x', kind: log}]"},
		"channels[0]: want a kind":     {"channels": "channels: [{name: a}]"},
		"a channel a already":          {"channels": "channels: [{name: a, kind: log}, {name: a, kind: smtp}]"},
		`kind "teams": sidera has`:     {"channels": "channels: [{name: a, kind: teams}]"},
		`kind "smtp" is sidera's own`:  {"channels": "channels: [{name: a, kind: smtp, plugin: lxd 0.7.0}]"},
		`plugin "teams 0.1.0": want`:   {"channels": "channels: [{name: a, kind: teams, plugin: teams 0.1.0}]"},
		"identity.attest needs":        {"identity": "identity: {attest: /run/x.sock}"},
		"identity.spiffe: \"/run/x":    {"identity": "identity: {spiffe: /run/x.sock}"},
		`identity.attest "x.sock"`:     {"identity": "identity: {spiffe: 'unix:///run/x.sock', attest: x.sock}"},
		"field id not found":           {"identity": "identity: {id: 'spiffe://example.org/a'}"},
	} {
		_, err := load(t.Context(), conf(t, change), "")
		if err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%v: %v, want %s", change, err, want)
		}
		if err != nil && strings.Contains(err.Error(), "hunter2") {
			t.Errorf("the value is in the error: %v", err)
		}
	}
	for _, x := range []map[string]string{{"listen": "listen: 0.0.0.0:7433", "proxy": "proxy: true"}, {"listen": "listen: 0.0.0.0:7433", "tls": "tls: {certificate: a, key: b}"}, {"events": "events: 0s"}} {
		if _, err := load(t.Context(), conf(t, x), ""); err != nil {
			t.Errorf("%v: %v", x, err)
		}
	}
}

// The channels are opened when a worker starts, which then fails with one that
// could not send.
func TestChannels(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("the defaults of production mode are paths of Unix")
	}
	t.Setenv("XDG_DATA_HOME", t.TempDir()) // without plugins
	t.Setenv("SERVE_KEY", base64.StdEncoding.EncodeToString(bytes.Repeat([]byte{7}, 32)))
	t.Setenv("SERVE_PW", "pw")
	t.Setenv("SERVE_CHAT", "https://chat.example.org/hooks/x")
	open := func(channels string) ([]store.Channel, error) {
		set, err := load(t.Context(), conf(t, map[string]string{"channels": "channels: " + channels}), "worker")
		if err != nil {
			t.Fatal(err)
		}
		if set.publicURL != "https://sidera.example.org" {
			t.Errorf("public_url: %q", set.publicURL)
		}
		c, err := set.notices(t.Context(), slog.New(slog.DiscardHandler))
		if err != nil {
			return nil, err
		}
		defer c.Close()
		return c.Known(), nil
	}
	known, err := open(`[{name: chat, kind: slack, settings: {url: "env:SERVE_CHAT"}}, {name: log, kind: log}]`)
	if err != nil || len(known) != 2 || known[0].Name != "chat" || known[0].Kind != "slack" {
		t.Errorf("%+v, %v", known, err)
	}
	for channels, want := range map[string]string{
		`[{name: chat, kind: slack}]`:                                         "channels[0]",
		`[{name: chat, kind: slack, settings: {url: "https://x"}}]`:           "url",
		`[{name: log, kind: log}, {name: a, kind: teams, plugin: lxd 0.7.0}]`: "lxd",
	} {
		if _, err := open(channels); err == nil || !strings.Contains(err.Error(), want) || exitcode.Of(err) != exitcode.Usage {
			t.Errorf("%s: %v, want %s", channels, err, want)
		}
	}
}

func FuzzParse(f *testing.F) {
	f.Add([]byte(signInYAML))
	for _, line := range good {
		f.Add([]byte(line))
	}
	f.Fuzz(func(_ *testing.T, b []byte) {
		var c file
		if parse(b, &c) == nil {
			_, _ = c.settings(context.Background(), "/nowhere", "web")
		}
	})
}

// issue writes a certificate for this machine that signs itself.
func issue(t *testing.T, dir string, serial int64) *x509.Certificate {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	c := &x509.Certificate{SerialNumber: big.NewInt(serial), Subject: pkix.Name{CommonName: "test"}, NotAfter: time.Now().Add(time.Hour), IPAddresses: []net.IP{net.IPv4(127, 0, 0, 1)}, IsCA: true, BasicConstraintsValid: true}
	der, err := x509.CreateCertificate(rand.Reader, c, c, key.Public(), key)
	if err != nil {
		t.Fatal(err)
	}
	k, err := x509.MarshalPKCS8PrivateKey(key)
	if err != nil {
		t.Fatal(err)
	}
	for name, b := range map[string]*pem.Block{"tls.crt": {Type: "CERTIFICATE", Bytes: der}, "tls.key": {Type: "PRIVATE KEY", Bytes: k}} {
		if err := os.WriteFile(filepath.Join(dir, name), pem.EncodeToMemory(b), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if c, err = x509.ParseCertificate(der); err != nil {
		t.Fatal(err)
	}
	return c
}

func TestCertificate(t *testing.T) {
	dir := t.TempDir()
	issue(t, dir, 1)
	c := &certificate{cert: filepath.Join(dir, "tls.crt"), key: filepath.Join(dir, "tls.key"), log: slog.New(slog.NewTextHandler(io.Discard, nil))}
	if err := c.read(); err != nil {
		t.Fatal(err)
	}
	serial := func() int64 {
		c.checked = time.Time{}
		p, err := c.get(nil)
		if err != nil {
			t.Fatal(err)
		}
		return p.Leaf.SerialNumber.Int64()
	}
	later := time.Now().Add(time.Minute)
	issue(t, dir, 2)
	if err := os.WriteFile(c.key, []byte("half"), 0o600); err != nil {
		t.Fatal(err)
	}
	_ = os.Chtimes(c.cert, later, later)
	if n := serial(); n != 1 {
		t.Errorf("the key is not there yet: %d", n)
	}
	issue(t, dir, 3)
	_ = os.Chtimes(c.cert, later, later)
	if n := serial(); n != 3 {
		t.Errorf("after the renewal: %d", n)
	}
}

// TestProduction has the two roles in processes of their own, as far as a test
// can: a worker that makes the tables, and a web server over TLS whose
// database user cannot do more than it must, with the audit log in syslog.
func TestProduction(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("no syslog")
	}
	pg := dbostest.Shared(t)
	const db = "production"
	pg.SQL(t, "CREATE DATABASE "+db)
	pg.SQL(t, "CREATE ROLE sidera_web LOGIN")
	dbURL := func(user string) string {
		return strings.Replace(strings.Replace(pg.URL(), "postgres@", user+"@", 1), "/postgres?", "/"+db+"?", 1)
	}
	dir := t.TempDir()
	cert := issue(t, dir, 1)
	socket := filepath.Join(dir, "log")
	log, err := net.ListenPacket("unixgram", socket)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = log.Close() }()
	t.Setenv("SERVE_KEY", base64.StdEncoding.EncodeToString(bytes.Repeat([]byte{7}, 32)))
	base := map[string]string{
		"syslog": "syslog: " + socket, "directory": "directory: " + dir, "listen": "listen: 127.0.0.1:0",
		"tls": fmt.Sprintf("tls: {certificate: %s/tls.crt, key: %s/tls.key}", dir, dir),
	}
	attests := filepath.Join(dir, "attest.sock")
	if attest.Supported {
		if err := os.Chmod(dir, 0o700); err != nil { //nolint:gosec // others may not write there
			t.Fatal(err)
		}
		base["identity"] = fmt.Sprintf("identity: {spiffe: 'unix:///nobody/has/this.sock', attest: %s}", attests)
	}
	write := func(user string) string {
		base["state"] = fmt.Sprintf(`state: {url: %q, key: "env:SERVE_KEY", web_user: sidera_web}`, dbURL(user))
		return conf(t, base)
	}
	worker, web := &Serve{Config: write("postgres"), Role: "worker"}, &Serve{Config: write("sidera_web"), Role: "web"}

	out, errs := &output{}, &output{}
	Stdout, Stderr = out, errs
	t.Cleanup(func() { Stdout, Stderr = os.Stdout, os.Stderr })
	if err := web.run(t); err == nil || !strings.Contains(err.Error(), "start a worker first") {
		t.Fatalf("web before a worker: %v", err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan error, 2)
	start := func(c *Serve) {
		set, err := c.settings(ctx)
		if err != nil {
			t.Fatal(err)
		}
		go func() { done <- c.serve(ctx, set) }()
	}
	wait := func(what string, o *output, re string) string {
		for range 400 {
			if m := regexp.MustCompile(re).FindStringSubmatch(o.String()); m != nil {
				return m[len(m)-1]
			}
			time.Sleep(50 * time.Millisecond)
		}
		t.Fatalf("never: %s\n%s\n%s", what, out, errs)
		return ""
	}
	start(worker)
	wait("the worker", errs, "a worker without pages starts")
	if attest.Supported && os.Getuid() != 0 {
		if _, err := attest.Ask(ctx, attests, os.Getpid()); err == nil || !strings.Contains(err.Error(), "only root may ask") {
			t.Errorf("somebody who is not root asks the worker: %v", err)
		}
	}
	set, err := web.settings(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if err := firstUser(ctx, set); err != nil {
		t.Fatal(err)
	}
	password := wait("the password", out, `the password (\S+)\n`)
	if err := firstUser(ctx, set); err == nil || !strings.Contains(err.Error(), "users already") {
		t.Errorf("a second first user: %v", err)
	}
	start(web)
	address := wait("the pages", out, `serves (https://\S+)\n`)

	roots := x509.NewCertPool()
	roots.AddCert(cert)
	jar, _ := cookiejar.New(nil)
	// nothing but the post-quantum exchange: the server must have it
	client := &http.Client{Jar: jar, Transport: &http.Transport{TLSClientConfig: &tls.Config{RootCAs: roots, CurvePreferences: []tls.CurveID{tls.X25519MLKEM768}}}}
	read := func(r *http.Response, err error) (int, string) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = r.Body.Close() }()
		b, _ := io.ReadAll(r.Body)
		if r.Header.Get("Strict-Transport-Security") == "" {
			t.Error("no HSTS")
		}
		return r.StatusCode, string(b)
	}
	if code, body := read(client.Get(address + "/healthz")); code != 200 || body != "ok\n" {
		t.Errorf("health: %d %s", code, body)
	}
	if _, body := read(client.PostForm(address+"/login", url.Values{"name": {"admin"}, "password": {"wrong"}})); strings.Contains(body, "Change the password") {
		t.Error("a wrong password")
	}
	if _, body := read(client.PostForm(address+"/login", url.Values{"name": {"admin"}, "password": {password}})); !strings.Contains(body, "Change the password") || strings.Contains(body, "Development mode") {
		t.Errorf("sign in:\n%s", body)
	}
	const own = "correct horse battery"
	if _, body := read(client.PostForm(address+"/password", url.Values{"old": {password}, "new": {own}, "again": {own}})); !strings.Contains(body, "Voyages") {
		t.Errorf("the password:\n%s", body)
	}
	if _, body := read(client.Get(address + "/projects")); strings.Contains(body, "Or a directory") {
		t.Error("the page offers a directory")
	}
	if code, body := read(client.PostForm(address+"/projects", url.Values{"name": {"x"}, "directory": {dir}})); code == 200 || !strings.Contains(body, "development mode") {
		t.Errorf("a directory: %d\n%s", code, body)
	}

	// what the web role may not do in the database
	for _, sql := range []string{"UPDATE sidera_serve.audit SET actor = 'x'", "DELETE FROM sidera_serve.audit", "INSERT INTO sidera_serve.migrations VALUES (99)", "CREATE TABLE sidera_serve.x ()", "TRUNCATE sidera_serve.audit"} {
		if text := pg.Refuses(t, "sidera_web", db, sql); !strings.Contains(text, "permission denied") {
			t.Errorf("%s: %s", sql, text)
		}
	}

	// the audit log in syslog
	seen := map[string]bool{}
	b := make([]byte, 64<<10)
	_ = log.SetReadDeadline(time.Now().Add(5 * time.Second))
	for !seen["85 sign in ok"] || !seen["84 sign in denied"] || !seen["85 change password ok"] {
		n, _, err := log.ReadFrom(b)
		if err != nil {
			t.Fatalf("%v: %v", err, seen)
		}
		line := string(b[:n])
		if strings.Contains(line, password) || strings.Contains(line, own) {
			t.Error("a password in the audit log")
		}
		head, text, _ := strings.Cut(line, ": ")
		var e struct{ Account, Action, Result, Actor string }
		if err := json.Unmarshal([]byte(text), &e); err != nil || !strings.Contains(head, "sidera-audit[") || e.Account != store.DefaultAccount {
			t.Errorf("%v: %s", err, line)
		}
		seen[strings.Trim(head[:strings.Index(head, ">")], "<")+" "+e.Action+" "+e.Result] = true
	}
	cancel()
	for range 2 {
		if err := <-done; err != nil {
			t.Error(err)
		}
	}
	if strings.Contains(errs.String(), password) {
		t.Error("the password is in the log")
	}
}
