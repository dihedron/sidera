package fleet

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/dihedron/sidera/internal/config"
	"github.com/dihedron/sidera/internal/exitcode"
	inv "github.com/dihedron/sidera/internal/fleet"
	"github.com/dihedron/sidera/internal/redact"
	"github.com/dihedron/sidera/internal/secret"
	"golang.org/x/crypto/ssh"
)

var src = testFile("fleet.star")

func setup(t *testing.T) (string, *bytes.Buffer) {
	t.Helper()
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "fleet.star"), []byte(src), 0o600); err != nil {
		t.Fatal(err)
	}
	var out bytes.Buffer
	old := Stdout
	Stdout = &out
	t.Cleanup(func() { Stdout = old })
	return filepath.Join(dir, "fleet.star"), &out
}

func TestShow(t *testing.T) {
	file, out := setup(t)
	c := &Show{Fleet: []string{file}, Output: "plain"}
	if err := c.Execute(nil); err != nil {
		t.Fatal(err)
	}
	want := `2 hosts, groups: web

web-01 10.0.0.1 port 22 user sr become sudo groups web
  env  = "prod"  (group web)
  port = 8080  (host web-01)

db-01 port 2222 host_key FINGERPRINT
  pw = {"secret":"env:PW"}  (host db-01)
`
	key, _, _, _, err := ssh.ParseAuthorizedKey([]byte(src[strings.Index(src, "ssh-ed25519"):strings.LastIndex(src, `"`)]))
	if err != nil {
		t.Fatal(err)
	}
	want = strings.Replace(want, "FINGERPRINT", ssh.FingerprintSHA256(key), 1)
	if out.String() != want {
		t.Fatalf("got:\n%s\nwant:\n%s", out, want)
	}

	out.Reset()
	c.Args.Host = "db-01"
	if err := c.Execute(nil); err != nil || !strings.HasPrefix(out.String(), "db-01 port 2222 host_key") {
		t.Fatalf("one host: %v\n%s", err, out)
	}

	out.Reset()
	c.Args.Host, c.Limit, c.Output = "", "group:web", "json"
	if err := c.Execute(nil); err != nil {
		t.Fatal(err)
	}
	var doc struct {
		Groups []string         `json:"groups"`
		Limit  string           `json:"limit"`
		Hosts  []map[string]any `json:"hosts"`
	}
	if err := json.Unmarshal(out.Bytes(), &doc); err != nil || doc.Limit != "group:web" || len(doc.Hosts) != 1 {
		t.Fatalf("json %s, %v", out, err)
	}

	out.Reset()
	c.Output = "plain"
	if err := c.Execute(nil); err != nil || !strings.Contains(out.String(), "limited to group:web") {
		t.Fatalf("limited: %v\n%s", err, out)
	}
}

func TestShowErrors(t *testing.T) {
	file, _ := setup(t)
	c := &Show{Fleet: []string{file}, Output: "plain"}
	c.Args.Host = "nope"
	if err := c.Execute(nil); exitcode.Of(err) != exitcode.Failed || !strings.Contains(err.Error(), `no host "nope" in fleet.star`) {
		t.Fatalf("missing host: %v", err)
	}
	c.Args.Host, c.Limit = "", "("
	if err := c.Execute(nil); exitcode.Of(err) != exitcode.Usage {
		t.Fatalf("bad limit: %v", err)
	}
	c.Limit, c.Fleet = "", []string{filepath.Join(t.TempDir(), "missing.star")}
	if err := c.Execute(nil); exitcode.Of(err) != exitcode.Usage {
		t.Fatalf("missing file: %v", err)
	}
	// Without -i, fleet.star in the current directory.
	t.Chdir(filepath.Dir(file))
	c.Fleet = nil
	if err := c.Execute(nil); err != nil {
		t.Fatal(err)
	}
}

func TestSecretResolverRedactsErrors(t *testing.T) {
	t.Setenv("SR_TEST_INV_TOKEN", "topsecret-token-99")
	red := redact.New()
	resolve := secretResolver(t.TempDir(), &config.Config{}, red)
	v, err := resolve(context.Background(), secret.Ref{Backend: "env", Location: "SR_TEST_INV_TOKEN"})
	if err != nil || string(v) != "topsecret-token-99" {
		t.Fatalf("resolve: %q, %v", v, err)
	}
	got := redactErr(red, errors.New("auth failed with topsecret-token-99"))
	if strings.Contains(got.Error(), "topsecret-token-99") || !strings.Contains(got.Error(), redact.Mask) {
		t.Errorf("error not redacted: %v", got)
	}
	if redactErr(red, nil) != nil {
		t.Error("nil error should stay nil")
	}
}

func TestWriteHostUnreachable(t *testing.T) {
	var b strings.Builder
	writeHost(&b, inv.HostView{Name: "c1", Port: 22, Unreachable: "plugin lxd: no address yet"})
	if got := b.String(); !strings.HasPrefix(got, "c1 port 22 unreachable: plugin lxd: no address yet\n") {
		t.Errorf("%q", got)
	}
}
