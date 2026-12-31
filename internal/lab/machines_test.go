//go:build lab

package lab

import (
	"cmp"
	"context"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/dihedron/sidera/internal/config"
	"github.com/dihedron/sidera/internal/fleet"
	"github.com/dihedron/sidera/internal/lang"
	"github.com/dihedron/sidera/internal/plugin"
	"github.com/dihedron/sidera/internal/remote"
	pluginv1 "github.com/dihedron/sidera/pkg/plugin/v1"
)

// machine is a target that is always the same host, as root.
type machine struct {
	pool *remote.Pool
	h    *fleet.Host
}

func (m machine) Exec(ctx context.Context, _ *fleet.Host, _ string, r *pluginv1.ExecRequest) (*pluginv1.ExecResponse, error) {
	return m.pool.Exec(ctx, m.h, "root", r)
}

func (m machine) Put(ctx context.Context, _ *fleet.Host, _ string, f *pluginv1.PutHeader, data io.Reader) error {
	return m.pool.Put(ctx, m.h, "root", f, data)
}

func (m machine) Get(ctx context.Context, _ *fleet.Host, _, path string, w io.Writer) error {
	return m.pool.Get(ctx, m.h, "root", path, w)
}

func (m machine) Features(ctx context.Context, _ *fleet.Host, names []string) (map[string]string, error) {
	return m.pool.Features(ctx, m.h, names)
}

// TestMachinesCourse runs the preparation of the lab again, as an operator does:
// nothing is left to change. First in the file: the other test breaks this.
func TestMachinesCourse(t *testing.T) {
	state := os.Getenv("SIDERA_LAB")
	if state == "" {
		t.Skip("run test/lab/lab.sh test")
	}
	c := exec.Command(filepath.Join(state, "sidera"), "course", "apply", "-o", "human", "prepare.star")
	c.Dir = "../../test/lab"
	out, err := c.CombinedOutput()
	if err != nil || strings.Contains(string(out), "\n~ ") {
		t.Errorf("%v\n%s", err, out)
	}
}

// TestMachines runs the operations on the virtual machines of test/lab, over
// SSH: "lab.sh test" resets them first (.specs/sidera-lab.md). That of
// test/lab/bsd names its own project and gateway.
func TestMachines(t *testing.T) {
	state := os.Getenv("SIDERA_LAB")
	if state == "" {
		t.Skip("run test/lab/lab.sh test")
	}
	// the fleet as sidera builds it: the LXD plugin of sidera.lock lists
	// the machines with the host keys it read through LXD's agent
	project := cmp.Or(os.Getenv("SIDERA_LAB_PROJECT"), "../../test/lab")
	cfg, err := config.Load(project)
	if err != nil {
		t.Fatal(err)
	}
	set, err := plugin.Open(t.Context(), plugin.Options{Root: project, Config: cfg})
	if err != nil {
		t.Fatal(err)
	}
	inv, err := lang.LoadFleetSources(cfg.Sources(nil), 0, func(b *fleet.Builder, name string) error { return set.List(t.Context(), b, name) })
	set.Close()
	if err != nil {
		t.Fatal(err)
	}
	// no known host: SSH accepts only the keys of the fleet
	empty := filepath.Join(t.TempDir(), "known_hosts")
	if err := os.WriteFile(empty, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	f := newFixture(t, cmp.Or(os.Getenv("SIDERA_LAB_GATEWAY"), "10.247.0.1"))
	for _, h := range inv.All().Hosts() {
		t.Run(h.Name, func(t *testing.T) {
			t.Parallel()
			if len(h.HostKeys) == 0 {
				t.Fatal("no host keys from the fleet source")
			}
			pool, err := remote.New(remote.Options{RunID: "lab-" + h.Name, Identities: []string{filepath.Join(state, "id_ed25519")}, KnownHosts: []string{empty}})
			if err != nil {
				t.Fatal(err)
			}
			defer pool.Close()
			m := machine{pool, h}
			in := func(script string) string {
				r, err := m.Exec(t.Context(), nil, "", &pluginv1.ExecRequest{Name: "lab", Script: gnuStat + script})
				if err != nil || r.GetExitCode() != 0 {
					t.Fatalf("%s: exit code %d, %s, %v", script, r.GetExitCode(), r.GetStderr(), err)
				}
				return strings.TrimSpace(string(r.GetStdout()))
			}
			f.suite(t, h.Name, m, in)
			mounts(t, f, h.Name, m, in)
			parameters(t, f, m, in)
			cutShort(t, pool, h)
			detachedCut(t, f, remote.Options{RunID: "lab-cut", Identities: []string{filepath.Join(state, "id_ed25519")}, KnownHosts: []string{empty}}, h)
			if in("selinuxenabled 2>/dev/null && echo yes || true") == "yes" {
				labels(t, f, m, in)
			}

			const boot = "cat /proc/sys/kernel/random/boot_id 2>/dev/null || sysctl -n kern.boottime"
			before := in(boot)
			start := time.Now()
			gone := make(chan error, 1)
			go func() { // a detached command that the restart ends
				_, err := evaluate(t, f.std, m, f.root, `cmd.sh(h, script = "echo >/tmp/gone; exec sleep 3000", detach = True)`)
				gone <- err
			}()
			in("for i in 1 2 3 4 5 6 7 8 9 10; do [ ! -e /tmp/gone ] || exit 0; sleep 1; done; exit 1")
			if _, err := evaluate(t, f.std, m, f.root, `system.reboot(h, timeout = "5m").out.seconds`); err != nil {
				t.Fatalf("reboot: %v", err)
			}
			t.Logf("rebooted in %s", time.Since(start).Round(time.Second))
			if after := in(boot); after == before {
				t.Error("it did not reboot")
			}
			// in time, the shutdown ends it and it says so: 128 and SIGTERM
			if err := <-gone; kind(err) != "lost" && (kind(err) != "exit_code" || !strings.Contains(err.Error(), "143")) {
				t.Errorf("a detached command after the reboot: %v", err)
			}
			if name := in("uname -n"); name != "lab-"+h.Name+".example.com" {
				t.Errorf("the host name after the reboot is %s", name)
			}
		})
	}
}

// gnuStat gives the BSDs the two formats of GNU's "stat -c" that the checks use.
var gnuStat = testFile("gnustat.sh")

// labels: a file keeps the SELinux label the policy has for its name, whether
// it is new or replaced. What mv brings along is the label of the directory.
func labels(t *testing.T, f *fixture, m machine, in func(string) string) {
	t.Helper()
	for _, op := range []string{
		`file.content(h, path = "/etc/hosts.deny", data = "# new\n").changed`,
		`file.line(h, path = "/etc/hosts", line = "192.0.2.1 nobody").changed`,
		// made by the suite or not: the policy has a label for it
		`[file.absent(h, path = "/run/faillock", recurse = True), file.directory(h, path = "/run/faillock")]`,
	} {
		if _, err := evaluate(t, f.std, m, f.root, op); err != nil {
			t.Errorf("%s: %v", op, err)
		}
	}
	if wrong := in("restorecon -nv /etc/hosts /etc/hosts.deny /run/faillock"); wrong != "" {
		t.Errorf("labels: %s", wrong)
	}
	if !strings.Contains(in("ls -Z /etc/hosts"), "net_conf_t") {
		t.Error("/etc/hosts has no label of its own: this test proves nothing")
	}
}
