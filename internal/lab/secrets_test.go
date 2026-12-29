//go:build lab

package lab

import (
	"crypto/sha256"
	"encoding/hex"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

// TestSecretSource runs a course whose secret a plugin serves
// (.specs/sidera-secret-sources.md): every host gets the value, the plugin
// reads it once and gets its lease back, and the value is nowhere in the
// run's record.
func TestSecretSource(t *testing.T) {
	l := start(t)
	dir := t.TempDir()
	bin, toy := filepath.Join(dir, "sidera"), filepath.Join(t.TempDir(), "toy")
	for out, pkg := range map[string]string{bin: "../../cmd/sidera", toy: "./testdata/toysecret"} {
		if b, err := exec.Command("go", "build", "-o", out, pkg).CombinedOutput(); err != nil {
			t.Fatalf("%v\n%s", err, b)
		}
	}
	log := filepath.Join(t.TempDir(), "toy.log")
	fleet := ""
	for family, ip := range l.ip {
		fleet += "host(\"" + family + "\", address = \"" + ip + "\", user = \"deploy\")\n"
	}
	for name, src := range map[string]string{
		"sidera.yaml": "ssh:\n  identities: [" + l.key + "]\n  known_hosts: [" + l.known + "]\nplugins:\n  toy:\n    log: " + log + "\n",
		"fleet.star":  fleet,
		"main.star":   testFile("secrets.star"),
		"fail.star":   testFile("secrets-fail.star")} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(src), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	env := append(os.Environ(), "XDG_DATA_HOME="+t.TempDir())
	sidera := func(args ...string) (string, error) {
		c := exec.Command(bin, args...)
		c.Dir, c.Env = dir, env
		out, err := c.CombinedOutput()
		return string(out), err
	}
	if out, err := sidera("plugin", "install", "toy@0.1.0", toy); err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	if out, err := sidera("plugin", "list"); err != nil || !regexp.MustCompile(`toy\s+0\.1\.0\s+ok\s+\[0\.1\.0,\)\s+toy\n`).MatchString(out) {
		t.Errorf("plugin list: %v\n%s", err, out)
	}
	if out, err := sidera("course", "preflight", "main.star"); err != nil {
		t.Errorf("preflight: %v\n%s", err, out)
	}
	sum := sha256.Sum256([]byte("toy-value-a"))
	h := hex.EncodeToString(sum[:])
	out, err := sidera("course", "apply", "main.star", "--accept-new-hostkeys", "-o", "plain", "--dir", "runs")
	if err != nil || !strings.Contains(out, "main=["+strings.Repeat(`["`+h+`","`+h+`"],`, len(families)-1)+`["`+h+`","`+h+`"]]`) {
		t.Errorf("apply: %v\n%s", err, out)
	}
	if out, err := sidera("course", "apply", "fail.star", "-o", "plain", "--dir", "runs"); err == nil {
		t.Errorf("fail.star: no error\n%s", out)
	}
	b, err := os.ReadFile(log)
	if err != nil {
		t.Fatal(err)
	}
	if got := string(b); got != "resolve a\nrelease l-a\nresolve b\nrelease l-b\n" {
		t.Errorf("the plugin saw\n%s", got)
	}
	err = filepath.WalkDir(filepath.Join(dir, "runs"), func(p string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		b, err := os.ReadFile(p)
		if err == nil && strings.Contains(string(b), "toy-value-") {
			t.Errorf("%s holds the value", p)
		}
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
}
