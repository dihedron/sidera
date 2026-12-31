//go:build lab

package lab

import (
	"context"
	"io"
	"net"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/dihedron/sidera/internal/fleet"
	"github.com/dihedron/sidera/internal/remote"
	pluginv1 "github.com/dihedron/sidera/pkg/plugin/v1"
)

// account is a machine whose operations run as one user: empty is the login user.
type account struct {
	machine
	user string
}

func (a account) Exec(ctx context.Context, _ *fleet.Host, _ string, r *pluginv1.ExecRequest) (*pluginv1.ExecResponse, error) {
	return a.pool.Exec(ctx, a.h, a.user, r)
}

// throughWire gives the host behind a wire of this test, and the function that
// cuts the wire: every connection ends, and later ones pass again.
func throughWire(t *testing.T, h *fleet.Host) (*fleet.Host, func()) {
	t.Helper()
	lis, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	var mu sync.Mutex
	var open []net.Conn
	cut := func() {
		mu.Lock()
		defer mu.Unlock()
		for _, c := range open {
			_ = c.Close()
		}
		open = nil
	}
	t.Cleanup(func() { _ = lis.Close(); cut() })
	target := net.JoinHostPort(h.Address, strconv.Itoa(h.Port))
	go func() {
		for {
			near, err := lis.Accept()
			if err != nil {
				return
			}
			far, err := net.Dial("tcp", target)
			if err != nil {
				_ = near.Close()
				continue
			}
			mu.Lock()
			open = append(open, near, far)
			mu.Unlock()
			go func() { _, _ = io.Copy(far, near); _ = far.Close() }()
			go func() { _, _ = io.Copy(near, far); _ = near.Close() }()
		}
	}()
	behind := *h
	behind.Address, behind.Port = "127.0.0.1", lis.Addr().(*net.TCPAddr).Port
	return &behind, cut
}

// detachedCut: a command with detach goes on when its connection is cut, and
// its end is known; one without it dies, or this test would prove nothing. It
// dies of what it says: sshd ends nothing by itself where there is no terminal.
func detachedCut(t *testing.T, f *fixture, opts remote.Options, h *fleet.Host) {
	t.Helper()
	h, cut := throughWire(t, h)
	opts.NoLease = true // the other pool of the test has it
	pool, err := remote.New(opts)
	if err != nil {
		t.Fatal(err)
	}
	defer pool.Close()
	for _, user := range []string{"", "root"} {
		a := account{machine{pool, h}, user}
		run := func(name string, detach string) (string, error) {
			timer := time.AfterFunc(3*time.Second, cut)
			defer timer.Stop()
			return evaluate(t, f.std, a, f.root, `cmd.sh(h, script = "for i in 1 2 3 4 5 6 7 8; do echo $i >>\"$1\"; echo $i; sleep 1; done; echo end; exit 3", args = ["`+name+`"], ok_codes = [3], detach = `+detach+`).out`)
		}
		look := func(script, name string) string {
			for range 10 {
				r, err := a.Exec(t.Context(), nil, "", &pluginv1.ExecRequest{Script: script, Args: []string{name}})
				if err == nil {
					return strings.Join(strings.Fields(string(r.GetStdout())), " ")
				}
				time.Sleep(time.Second)
			}
			t.Fatalf("as %q: the host does not answer", user)
			return ""
		}
		const show = `cat "$1"; rm -f "$1"`
		if out, err := run("/tmp/cut-on", "True"); err != nil || !strings.Contains(out, "exit_code = 3") || !strings.Contains(out, "end") {
			t.Errorf("as %q, detached: %s, %v", user, out, err)
		}
		if got := look(show, "/tmp/cut-on"); got != "1 2 3 4 5 6 7 8" {
			t.Errorf("as %q, detached, the ledger: %s", user, got)
		}
		if out, err := run("/tmp/cut-off", "False"); kind(err) != remote.KindUnreachable {
			t.Errorf("as %q, attached: %s, %v", user, out, err)
		}
		time.Sleep(8 * time.Second)
		if got := look(show, "/tmp/cut-off"); got == "1 2 3 4 5 6 7 8" || got == "" {
			t.Errorf("as %q, attached, the ledger: %q: the cut did not reach the command", user, got)
		}
		if got := look(`find /tmp -maxdepth 1 -name '.sr.*' -user "$(id -u)" 2>/dev/null; true`, ""); got != "" {
			t.Errorf("as %q, left behind: %s", user, got)
		}
	}
}

func TestDetachedCut(t *testing.T) {
	l := start(t)
	f := newFixture(t, docker(t, "network", "inspect", "bridge", "-f", "{{(index .IPAM.Config 0).Gateway}}"))
	for family, become := range families {
		t.Run(family, func(t *testing.T) {
			t.Parallel()
			h := &fleet.Host{Name: family, Address: l.ip[family], Port: 22, User: "deploy", Become: become}
			detachedCut(t, f, remote.Options{RunID: "lab-cut", Identities: []string{l.key}, KnownHosts: []string{filepath.Join(t.TempDir(), "known")}, AcceptNew: true}, h)
		})
	}
}
