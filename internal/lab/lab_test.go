//go:build lab

// Package lab runs the engine against real targets in containers: an sshd of
// each family sidera supports. "make lab" runs it; it needs docker.
package lab

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"encoding/pem"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"golang.org/x/crypto/ssh"

	"github.com/dihedron/sidera/internal/fleet"
	"github.com/dihedron/sidera/internal/lang"
	"github.com/dihedron/sidera/internal/remote"
	"github.com/dihedron/sidera/internal/secret"
	pluginv1 "github.com/dihedron/sidera/pkg/plugin/v1"
)

func docker(t *testing.T, args ...string) string {
	t.Helper()
	out, err := exec.Command("docker", args...).CombinedOutput()
	if err != nil {
		t.Fatalf("docker %s: %v\n%s", strings.Join(args, " "), err, out)
	}
	return strings.TrimSpace(string(out))
}

// families are the targets, each with what its users become root with.
var families = map[string]string{"debian": "sudo", "ubuntu": "sudo", "alma": "sudo", "alma10": "sudo", "alpine": "doas"}

type lab struct {
	key, known string
	names      map[string]string // container of each family
	ip         map[string]string
}

func start(t *testing.T) *lab {
	t.Helper()
	dir := t.TempDir()
	pub, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	block, err := ssh.MarshalPrivateKey(priv, "lab")
	if err != nil {
		t.Fatal(err)
	}
	sp, err := ssh.NewPublicKey(pub)
	if err != nil {
		t.Fatal(err)
	}
	l := &lab{key: filepath.Join(dir, "id"), known: filepath.Join(dir, "known_hosts"), names: map[string]string{}, ip: map[string]string{}}
	for file, b := range map[string][]byte{l.key: pem.EncodeToMemory(block), l.key + ".pub": ssh.MarshalAuthorizedKey(sp)} {
		if err := os.WriteFile(file, b, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	for family := range families {
		src, err := os.ReadFile(filepath.Join("testdata", family+".Dockerfile"))
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, "Dockerfile"), src, 0o600); err != nil {
			t.Fatal(err)
		}
		image := "sidera-lab-" + family
		docker(t, "build", "-q", "-t", image, dir)
		id := docker(t, "run", "-d", "--rm", "--label", "sidera-lab", image)
		t.Cleanup(func() { _ = exec.Command("docker", "rm", "-f", id).Run() })
		l.names[family] = id
		l.ip[family] = docker(t, "inspect", "-f", "{{range .NetworkSettings.Networks}}{{.IPAddress}}{{end}}", id)
	}
	return l
}

func (l *lab) pool(t *testing.T, run string) *remote.Pool {
	t.Helper()
	p, err := remote.New(remote.Options{RunID: run, Identities: []string{l.key}, KnownHosts: []string{l.known}, AcceptNew: true,
		Secret: func(context.Context, secret.Ref) ([]byte, error) { return []byte("pw-for-lab"), nil }})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(p.Close)
	return p
}

func kind(err error) string {
	var oe *lang.OpError
	if errors.As(err, &oe) {
		return oe.Kind
	}
	return ""
}

// waits is a reader that has nothing more to give until its context ends.
type waits struct{ ctx context.Context }

func (w waits) Read([]byte) (int, error) {
	<-w.ctx.Done()
	return 0, w.ctx.Err()
}

// cutShort: a file whose transfer is cut keeps its old content, and what had
// arrived does not stay next to it.
func cutShort(t *testing.T, p *remote.Pool, h *fleet.Host) {
	t.Helper()
	ctx := t.Context()
	for user, path := range map[string]string{"": "/tmp/cut", "root": "/etc/cut"} {
		if err := p.Put(ctx, h, user, &pluginv1.PutHeader{Path: path, Mode: 0o600}, strings.NewReader("old")); err != nil {
			t.Fatal(err)
		}
		short, stop := context.WithTimeout(ctx, 2*time.Second)
		err := p.Put(short, h, user, &pluginv1.PutHeader{Path: path, Mode: 0o600}, io.MultiReader(strings.NewReader(strings.Repeat("new", 1<<20)), waits{short}))
		stop()
		if err == nil {
			t.Errorf("as %q: a transfer that was cut ended well", user)
		}
		var out *pluginv1.ExecResponse
		for range 10 { // the connection may take some seconds to close
			if out, err = p.Exec(ctx, h, user, &pluginv1.ExecRequest{Script: `cat "$1"; ls -d "${1%/*}"/.sr.* 2>/dev/null || true`, Args: []string{path}}); err != nil || string(out.GetStdout()) == "old" {
				break
			}
			time.Sleep(time.Second)
		}
		if err != nil || string(out.GetStdout()) != "old" {
			t.Errorf("as %q, after a transfer that was cut: %s, %v", user, out.GetStdout(), err)
		}
		if _, err := p.Exec(ctx, h, user, &pluginv1.ExecRequest{Script: `rm "$1"`, Args: []string{path}}); err != nil {
			t.Error(err)
		}
	}
}

func TestLab(t *testing.T) {
	l := start(t)
	p := l.pool(t, "lab-1")
	for family, become := range families {
		t.Run(family, func(t *testing.T) {
			h := &fleet.Host{Name: family, Address: l.ip[family], Port: 22, User: "deploy", Become: become}
			ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
			defer cancel()
			if err := p.Wait(ctx, h, lang.Condition{Kind: "ssh"}); err != nil {
				t.Fatal(err)
			}
			for user, want := range map[string]string{"": "deploy", "root": "root"} {
				r, err := p.Exec(ctx, h, user, &pluginv1.ExecRequest{Script: `sr_emit out who "$(id -un)"; sr_emit out pm "$(sr_pkg_manager)"; cat`, Stdin: []byte("in")})
				if err != nil || string(r.GetRecords()[0].GetValue()) != want || string(r.GetStdout()) != "in" {
					t.Errorf("as %q: %v, %v", user, r, err)
				}
				t.Logf("as %q: %s", user, r.GetRecords())
			}
			big := bytes.Repeat([]byte("0123456789abcdef"), 4<<20) // 64 MiB
			start := time.Now()
			if err := p.Put(ctx, h, "root", &pluginv1.PutHeader{Path: "/etc/lab file", Mode: 0o640, Owner: "deploy"}, bytes.NewReader(big)); err != nil {
				t.Fatal(err)
			}
			t.Logf("Put of 64 MiB: %s", time.Since(start))
			if got := docker(t, "exec", l.names[family], "sh", "-c", "ls -l '/etc/lab file'"); !strings.HasPrefix(got, "-rw-r-----") || !strings.Contains(got, "deploy") {
				t.Errorf("%s", got)
			}
			start = time.Now()
			var back bytes.Buffer
			if err := p.Get(ctx, h, "root", "/etc/lab file", &back); err != nil || !bytes.Equal(back.Bytes(), big) {
				t.Errorf("Get: %d bytes, %v", back.Len(), err)
			}
			t.Logf("Get of 64 MiB: %s", time.Since(start))

			other := l.pool(t, "lab-2")
			if _, err := other.Exec(ctx, h, "", &pluginv1.ExecRequest{Script: "true"}); kind(err) != remote.KindLeased {
				t.Errorf("a second run: %v", err)
			}

			if become == "sudo" {
				// its own pool: the other one holds the lease as another user
				asks := *h
				asks.Name, asks.User, asks.BecomePassword = "asks", "asks", secret.Ref{Backend: "env", Location: "X"}
				free, err := remote.New(remote.Options{RunID: "lab-3", NoLease: true, Identities: []string{l.key}, KnownHosts: []string{l.known},
					Secret: func(context.Context, secret.Ref) ([]byte, error) { return []byte("pw-for-lab"), nil }})
				if err != nil {
					t.Fatal(err)
				}
				defer free.Close()
				for range 2 {
					r, err := free.Exec(ctx, &asks, "root", &pluginv1.ExecRequest{Script: `id -un; cat`, Stdin: []byte("in")})
					if err != nil || string(r.GetStdout()) != "root\nin" {
						t.Errorf("with a password: %v, %v", r, err)
					}
				}
				asks.BecomePassword = secret.Ref{}
				asks2 := asks
				if _, err := free.Exec(ctx, &asks2, "root", &pluginv1.ExecRequest{Script: "true"}); kind(err) != remote.KindBecome {
					t.Errorf("without one: %v", err)
				}
			}

			// bash is looked up first: Alpine has none, and nothing runs there
			r, err := p.Exec(ctx, h, "root", &pluginv1.ExecRequest{Name: "arrays", Interpreter: "bash", Script: `a=(1 2); echo "${a[1]}"`})
			if family == "alpine" {
				if kind(err) != remote.KindMissingTool || !strings.Contains(err.Error(), "bash") {
					t.Errorf("bash on alpine: %v, %v", r, err)
				}
			} else if err != nil || string(r.GetStdout()) != "2\n" {
				t.Errorf("bash: %v, %v", r, err)
			}

			// a command cut by its deadline does not go on
			short, stop := context.WithTimeout(ctx, time.Second)
			defer stop()
			if _, err := p.Exec(short, h, "", &pluginv1.ExecRequest{Script: "sleep 4242"}); !errors.Is(err, context.DeadlineExceeded) {
				t.Errorf("%v", err)
			}
			time.Sleep(time.Second)
			if out, err := p.Exec(ctx, h, "", &pluginv1.ExecRequest{Script: `for f in /proc/[0-9]*/cmdline; do tr '\0' ' ' <"$f" 2>/dev/null | grep -q '^sleep 4242' && echo left; done; true`}); err != nil || len(out.GetStdout()) > 0 {
				t.Errorf("after a deadline: %s, %v", out.GetStdout(), err)
			}

			cutShort(t, p, h)
		})
	}

	// a real sshd takes the ssh_key of the fleet, and is not offered the
	// operator's key
	t.Run("ssh_key", func(t *testing.T) {
		free, err := remote.New(remote.Options{RunID: "lab-4", NoLease: true, Identities: []string{l.key}, KnownHosts: []string{l.known},
			Secret: func(_ context.Context, r secret.Ref) ([]byte, error) {
				if r.Location == "theirs" {
					return os.ReadFile(l.key)
				}
				_, other, err := ed25519.GenerateKey(rand.Reader)
				if err != nil {
					return nil, err
				}
				b, err := ssh.MarshalPrivateKey(other, "")
				return pem.EncodeToMemory(b), err
			}})
		if err != nil {
			t.Fatal(err)
		}
		defer free.Close()
		for location, works := range map[string]bool{"theirs": true, "other": false} {
			h := &fleet.Host{Name: location, Address: l.ip["debian"], Port: 22, User: "deploy", SSHKey: secret.Ref{Backend: "file", Location: location}}
			_, err := free.Exec(t.Context(), h, "", &pluginv1.ExecRequest{Script: "true"})
			if works && err != nil || !works && (kind(err) != remote.KindUnreachable || !strings.Contains(err.Error(), "only key offered")) {
				t.Errorf("%s: %v", location, err)
			}
		}
	})

	t.Run("jump", func(t *testing.T) {
		via := &fleet.Host{Name: "via", Address: l.ip["alpine"], Port: 22, User: "deploy"}
		h := &fleet.Host{Name: "behind", Address: l.ip["debian"], Port: 22, User: "deploy", Jump: via}
		free := l.pool(t, "lab-1") // the run that has the lease
		r, err := free.Exec(t.Context(), h, "", &pluginv1.ExecRequest{Script: `echo "${SSH_CONNECTION%% *}"`})
		if err != nil || strings.TrimSpace(string(r.GetStdout())) != l.ip["alpine"] {
			t.Errorf("%v, %v", r, err)
		}
	})

	p.Close()
	// .cache/motd.legal-displayed: Ubuntu's pam_motd notes a login there
	for family, id := range l.names {
		if left := docker(t, "exec", id, "sh", "-c", "ls -A /tmp; find /home/deploy -mindepth 1 ! -name '.[bp]*' ! -name .cache ! -name motd.legal-displayed"); left != "" {
			t.Errorf("%s: left behind: %s", family, left)
		}
	}
}

// TestCourse runs the program itself, as an operator does.
func TestCourse(t *testing.T) {
	l := start(t)
	dir := t.TempDir()
	bin := filepath.Join(dir, "sidera")
	if out, err := exec.Command("go", "build", "-o", bin, "../../cmd/sidera").CombinedOutput(); err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	var inv strings.Builder
	for family, ip := range l.ip {
		fmt.Fprintf(&inv, "host(%q, address = %q, user = \"deploy\")\n", family, ip)
	}
	for name, src := range map[string]string{
		"sidera.yaml": "ssh:\n  identities: [" + l.key + "]\n  known_hosts: [" + l.known + "]\n",
		"fleet.star":  inv.String(),
		// .specs/sidera-module-tools.md: what each family has, and a missing tool
		"tools.star":   testFile("tools.star"),
		"missing.star": testFile("missing.star"),
		"main.star":    testFile("main.star")} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(src), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	course := func(args ...string) (string, error) {
		c := exec.Command(bin, append([]string{"course", "apply", "main.star"}, args...)...)
		c.Dir = dir
		out, err := c.CombinedOutput()
		return string(out), err
	}
	if out, err := course(); err == nil || !strings.Contains(out, "--accept-new-hostkeys") {
		t.Errorf("unknown host keys: %v\n%s", err, out)
	}
	out, err := course("--accept-new-hostkeys")
	if err != nil || strings.Count(out, "accepted a new host key") != len(families) {
		t.Errorf("%v\n%s", err, out)
	}
	if out, err = course(); err != nil {
		t.Errorf("the second run: %v\n%s", err, out)
	}
	run := func(verb, file string) (string, error) {
		c := exec.Command(bin, "course", verb, file, "-o", "plain")
		c.Dir = dir
		out, err := c.CombinedOutput()
		return string(out), err
	}
	if out, err := run("apply", "tools.star"); err != nil || !strings.Contains(out, `main=[["alma",["no-such-tool"]],["alma10",["no-such-tool"]],["alpine",["no-such-tool"]],["debian",["no-such-tool"]],["ubuntu",["no-such-tool"]]]`) {
		t.Errorf("facts.tools: %v\n%s", err, out)
	}
	if out, err := run("apply", "missing.star"); err == nil || !strings.Contains(out, "missing.star: host alpine: needs no-such-tool, which is not installed") {
		t.Errorf("a missing required tool: %v\n%s", err, out)
	}
	if out, err := run("simulate", "missing.star"); err != nil || !strings.Contains(out, "needs no-such-tool, which is not installed") {
		t.Errorf("a missing required tool in simulate: %v\n%s", err, out)
	}
	_, _ = io.WriteString(os.Stdout, out)
}
