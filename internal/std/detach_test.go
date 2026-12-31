package std_test

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/dihedron/sidera/internal/fleet"
	"github.com/dihedron/sidera/internal/lang"
	"github.com/dihedron/sidera/internal/remote"
	"github.com/dihedron/sidera/internal/std"
	pluginv1 "github.com/dihedron/sidera/pkg/plugin/v1"
	"github.com/dihedron/sidera/pkg/sdk/sdktest"
)

func init() { std.Hurry() }

// line is a connection to this machine, with a shell of choice, that fails as
// the test says: on asks what becomes of the n-th script of a name, before and
// after it ran.
type line struct {
	sdktest.Shell
	shell string // empty: sh
	on    func(name string, n int, ran bool) error

	mu   sync.Mutex
	runs map[string]int
	dir  string // of the detached command
}

func (l *line) Exec(ctx context.Context, h *fleet.Host, become string, q *pluginv1.ExecRequest) (*pluginv1.ExecResponse, error) {
	l.mu.Lock()
	if l.runs == nil {
		l.runs = map[string]int{}
	}
	if strings.HasPrefix(q.GetName(), "detach") {
		l.dir = q.GetArgs()[0]
	}
	l.runs[q.GetName()]++
	n := l.runs[q.GetName()]
	l.mu.Unlock()
	ask := func(ran bool) error {
		if l.on == nil {
			return nil
		}
		return l.on(q.GetName(), n, ran)
	}
	if err := ask(false); err != nil {
		return nil, err
	}
	r, err := l.target().Exec(ctx, "", q)
	if err == nil {
		err = ask(true)
	}
	return r, err
}

func (l *line) target() *remote.Target {
	return &remote.Target{Run: func(ctx context.Context, command string, stdin io.Reader, stdout, stderr io.Writer) (int, error) {
		if l.shell != "" {
			command = strings.Replace(command, "/bin/sh", l.shell, 1)
		}
		c := exec.CommandContext(ctx, "setsid", "-w", "sh", "-c", command) //nolint:gosec // a test
		c.Stdin, c.Stdout, c.Stderr = stdin, stdout, stderr
		err := c.Run()
		var exit *exec.ExitError
		if errors.As(err, &exit) && exit.ExitCode() >= 0 {
			return exit.ExitCode(), nil
		}
		return 0, err
	}}
}

// lineNumber is in what a shell says of an error: that of the whole program.
var lineNumber = regexp.MustCompile(`(line )?[0-9]+:`)

// away is a connection that is lost.
var away = &lang.OpError{Kind: "unreachable", Message: "the connection was lost"}

func detachable(t *testing.T) *bench {
	t.Helper()
	b := newBench(t)
	if _, err := exec.LookPath("setsid"); err != nil {
		t.Skip("no setsid here")
	}
	b.secret = []byte("a secret of " + t.Name())
	if err := os.WriteFile(filepath.Join(b.env.Root, "ledger.sh"), []byte(testFile("detach-ledger.sh")), 0o600); err != nil {
		t.Fatal(err)
	}
	return b
}

func (b *bench) ledger(want string) {
	b.t.Helper()
	got, _ := os.ReadFile(filepath.Join(b.work, "f"))
	if strings.Join(strings.Fields(string(got)), " ") != want {
		b.t.Errorf("the ledger says %q, want %q", got, want)
	}
}

// childGone waits for the end of the child that the ledger's script started.
func (b *bench) childGone() {
	b.t.Helper()
	p, err := os.ReadFile(filepath.Join(b.work, "f.child"))
	if err != nil {
		b.t.Fatal(err)
	}
	pid, _ := strconv.Atoi(strings.TrimSpace(string(p)))
	for range 50 {
		stat, err := os.ReadFile(fmt.Sprintf("/proc/%d/stat", pid))
		if err != nil || strings.Contains(string(stat), ") Z ") {
			return
		}
		time.Sleep(100 * time.Millisecond)
	}
	b.t.Errorf("the child %d of the command is there still", pid)
}

// nothing checks that the directory of the call is gone.
func (l *line) nothing(t *testing.T) {
	t.Helper()
	if _, err := os.Lstat(l.dir); l.dir == "" || !os.IsNotExist(err) {
		t.Errorf("%q is left: %v", l.dir, err)
	}
}

// TestDetached: a detached command gives what an attached one does, in every
// shell of this machine.
func TestDetached(t *testing.T) {
	for name, sh := range map[string]string{"dash": "dash", "bash": "bash --posix", "busybox": "busybox sh", "ksh": "ksh"} {
		if _, err := exec.LookPath(name); err != nil {
			continue
		}
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			b := detachable(t)
			var both [2][]string
			for i, detach := range []string{"False", "True"} {
				show := func(f, args string) string {
					return `(lambda a: (a.value.out.exit_code, a.value.out.stdout, a.value.out.stderr) if a.ok else (a.error.kind, a.error.message))(attempt(` + f + `, h, ` + args + `, detach = ` + detach + `))`
				}
				both[i] = []string{
					show("cmd.run", `argv = ["echo", "a  b", "$HOME", "it's"]`),
					show("cmd.run", `argv = ["cat"], stdin = b"in\nand in"`),
					show("cmd.run", `argv = ["cat"]`),
					show("cmd.run", `argv = ["pwd"], dir = "/"`),
					show("cmd.run", `argv = ["true"], dir = "/no/such/dir"`),
					show("cmd.run", `argv = ["awk", "BEGIN { print \"oops\" > \"/dev/stderr\"; exit 9 }"]`),
					show("cmd.sh", `script = "echo $1 $X; echo e >&2", args = ["x y"], env = {"X": "v"}`),
					show("cmd.sh", `script = "false\necho not reached"`),
					show("cmd.sh", `script = "echo $NOT_SET"`),
					show("cmd.sh", `script = "sr_fail 'it will not do' precondition"`),
					show("cmd.sh", `script = "trap 'echo bye' EXIT; echo hi"`),
					show("cmd.sh", `src = "job.sh", args = ["a"], env = {"X": "v"}, ok_codes = [3]`),
				}
			}
			var got [2]string
			var wg sync.WaitGroup
			for i := range both {
				wg.Go(func() {
					b := *b
					b.env.Root = t.TempDir()
					if err := os.WriteFile(filepath.Join(b.env.Root, "job.sh"), []byte("echo \"$1 $X\"\nsr_have sh\nexit 3\n"), 0o600); err != nil {
						t.Error(err)
					}
					v, err := b.course(&line{shell: sh}, both[i]...)
					if err != nil {
						t.Error(err)
					}
					got[i] = lineNumber.ReplaceAllString(v, "N:")
				})
			}
			wg.Wait()
			if got[0] != got[1] || got[0] == "" {
				t.Errorf("attached %s\ndetached %s", got[0], got[1])
			}
			l := &line{shell: sh}
			v, err := b.course(l, `len(cmd.sh(h, script = "head -c 3000000 /dev/zero | sed 's/./x/g'; echo e >&2", detach = True).out.stdout)`)
			if err != nil || v != "[1048576]" {
				t.Errorf("%s, %v", v, err)
			}
			l.nothing(t)
		})
	}
}

// TestDetachedLine: a connection that is lost, at whatever moment, neither ends
// the command nor starts it twice.
func TestDetachedLine(t *testing.T) {
	for name, on := range map[string]func(string, int, bool) error{
		"before the start": func(s string, n int, ran bool) error {
			if s == "ledger.sh" && n == 1 && !ran {
				return away
			}
			return nil
		},
		"after the start": func(s string, n int, ran bool) error {
			if s == "ledger.sh" && n < 3 && ran {
				return away
			}
			return nil
		},
		"while it waits": func(s string, n int, ran bool) error {
			if s == "detach_wait" && n < 4 {
				return away
			}
			return nil
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			b := detachable(t)
			l := &line{on: on}
			got, err := b.course(l, `cmd.sh(h, src = "ledger.sh", args = [W + "/f"], detach = True).out.stdout`)
			if err != nil || got != `["said\n"]` {
				t.Errorf("%s, %v", got, err)
			}
			b.ledger("begun ended")
			l.nothing(t)
		})
	}
	// a host that is not there fails after a moment, not after the timeout
	b := detachable(t)
	start := time.Now()
	got, err := b.course(&line{on: func(s string, _ int, ran bool) error {
		if s == "ledger.sh" && !ran {
			return away
		}
		return nil
	}}, `kind(cmd.sh, h, src = "ledger.sh", args = [W + "/f"], detach = True, _timeout = "1h")`)
	if err != nil || got != `["unreachable"]` || time.Since(start) > 20*time.Second {
		t.Errorf("%s, %v, after %s", got, err, time.Since(start))
	}
	// and says so too when the time ends in the middle of a try
	b = detachable(t)
	got, err = b.course(&line{on: func(s string, n int, ran bool) error {
		if s == "ledger.sh" && !ran {
			if n > 1 {
				time.Sleep(3 * time.Second)
				return context.DeadlineExceeded
			}
			return away
		}
		return nil
	}}, `kind(cmd.sh, h, src = "ledger.sh", args = [W + "/f"], detach = True, _timeout = "1h")`)
	if err != nil || got != `["unreachable"]` {
		t.Errorf("%s, %v", got, err)
	}
}

// TestDetachedFound: the same call of a resumed run waits for the command of
// the first, which its controller left behind.
func TestDetachedFound(t *testing.T) {
	t.Parallel()
	b := detachable(t)
	const call = `cmd.sh(h, src = "ledger.sh", args = [W + "/f", "3"], detach = True).out.stdout`
	gone := errors.New("the controller is gone")
	lost := &line{on: func(s string, _ int, _ bool) error {
		if strings.HasPrefix(s, "detach_") {
			return gone
		}
		return nil
	}}
	if _, err := b.course(lost, call); err == nil {
		t.Fatal("it ended well")
	}
	l := &line{}
	if got, err := b.course(l, call); err != nil || got != `["said\n"]` || l.dir != lost.dir {
		t.Errorf("%s, %v; %s and %s", got, err, l.dir, lost.dir)
	}
	b.ledger("begun ended")
	l.nothing(t)

	// a person says to begin again what a restart of the host ended
	if _, err := b.course(lost, call); err == nil {
		t.Fatal("it ended well")
	}
	if err := os.WriteFile(filepath.Join(lost.dir, "pid"), []byte("1 1 another-boot 7\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if got, err := b.course(l, call); err != nil || got != `["said\n"]` {
		t.Errorf("%s, %v", got, err)
	}
	l.nothing(t)
}

// TestDetachedEnds: nothing goes on after the time of the call, or after the
// run, with the children of the command.
func TestDetachedEnds(t *testing.T) {
	for name, c := range map[string]struct {
		args, want string
		on         func(string, int, bool) error
	}{
		"timeout": {args: `_timeout = "2s"`, want: `["timeout"]`},
		"end of the run": {args: `_timeout = "1h"`, want: `["other"]`, on: func(s string, _ int, _ bool) error {
			if s == "detach_wait" {
				return &lang.OpError{Kind: "other", Message: "cancelled"}
			}
			return nil
		}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			b := detachable(t)
			l := &line{on: c.on}
			got, err := b.course(l, `kind(cmd.sh, h, src = "ledger.sh", args = [W + "/f", "600"], detach = True, `+c.args+`)`)
			if err != nil || got != c.want {
				t.Errorf("%s, %v", got, err)
			}
			b.ledger("begun")
			b.childGone()
			l.nothing(t)
		})
	}
}

// TestDetachedAlone: a command that nobody comes back to ends by itself.
func TestDetachedAlone(t *testing.T) {
	t.Parallel()
	b := detachable(t)
	l := &line{on: func(s string, _ int, _ bool) error {
		if strings.HasPrefix(s, "detach_") {
			return errors.New("the controller is gone")
		}
		return nil
	}}
	if _, err := b.course(l, `cmd.sh(h, src = "ledger.sh", args = [W + "/f", "600"], detach = True, _timeout = "2s")`); err == nil {
		t.Fatal("it ended well")
	}
	t.Cleanup(func() { _ = os.RemoveAll(l.dir) })
	time.Sleep(2 * time.Second)
	b.childGone()
	// and says so to who comes back after all
	if got, err := b.course(&line{}, `kind(cmd.sh, h, src = "ledger.sh", args = [W + "/f", "600"], detach = True)`); err != nil || got != `["timeout"]` {
		t.Errorf("%s, %v", got, err)
	}
}

// TestDetachedRefused: only a directory of its own is taken for that of the
// call, and a command that is killed is lost.
func TestDetachedRefused(t *testing.T) {
	t.Parallel()
	b := detachable(t)
	l := &line{}
	if _, err := b.course(l, `cmd.run(h, argv = ["true"], detach = True)`); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(b.work, l.dir); err != nil {
		t.Fatal(err)
	}
	got, err := b.course(&line{}, `kind(cmd.run, h, argv = ["true"], detach = True)`)
	_ = os.Remove(l.dir)
	if err != nil || got != `["error"]` {
		t.Errorf("%s, %v", got, err)
	}
	if _, err := os.Stat(b.work); err != nil {
		t.Errorf("what the link leads to: %v", err)
	}
	got, err = b.course(&line{}, `kind(cmd.sh, h, script = "sleep 1; kill -s KILL 0", detach = True)`)
	if err != nil || got != `["lost"]` {
		t.Errorf("%s, %v", got, err)
	}
}
