package attest

import (
	"bufio"
	"log/slog"
	"net"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/spiffe/spire-plugin-sdk/plugintest"
	workloadattestorv1 "github.com/spiffe/spire-plugin-sdk/proto/spire/plugin/agent/workloadattestor/v1"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

// dir is a directory for sockets, whose path is short enough.
func dir(t testing.TB) string {
	t.Helper()
	if !Supported {
		t.Skip("Linux only")
	}
	d, err := os.MkdirTemp("", "attest") //nolint:usetesting // the path of a socket has 108 bytes at most
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(d) })
	return d
}

// worker answers for the process 7 only, to user.
func worker(t testing.TB, user int) (socket string) {
	t.Helper()
	socket = filepath.Join(dir(t), "s")
	l, err := Listen(socket)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = l.Close() })
	s := &Server{User: user, Log: slog.New(slog.NewTextHandler(t.Output(), nil)), Of: func(pid int) []string {
		if pid == 7 {
			return []string{"voyage:shop/deploy", "group:directory/The Ops"}
		}
		return nil
	}}
	go s.Serve(l)
	return socket
}

// The attestor as SPIRE calls it.
func TestAttest(t *testing.T) {
	client := new(workloadattestorv1.WorkloadAttestorPluginClient)
	a := &attestor{socket: worker(t, os.Getuid())}
	plugintest.ServeInBackground(t, plugintest.Config{PluginServer: workloadattestorv1.WorkloadAttestorPluginServer(a), PluginClient: client})
	for pid, want := range map[int32][]string{7: {"voyage:shop/deploy", "group:directory/The Ops"}, 8: nil, 0: nil, -1: nil} {
		r, err := client.Attest(t.Context(), &workloadattestorv1.AttestRequest{Pid: pid})
		if err != nil || !slices.Equal(r.GetSelectorValues(), want) {
			t.Errorf("process %d: %v, %v", pid, r, err)
		}
	}
	a.socket = filepath.Join(filepath.Dir(a.socket), "none")
	if _, err := client.Attest(t.Context(), &workloadattestorv1.AttestRequest{Pid: 7}); status.Code(err) != codes.Unavailable || !strings.Contains(err.Error(), "the worker of sidera serve") {
		t.Errorf("no worker: %v", err)
	}
}

func TestOnlyOneUserMayAsk(t *testing.T) {
	if got, err := Ask(t.Context(), worker(t, os.Getuid()+1), 7); err == nil || got != nil || !strings.Contains(err.Error(), "only root may ask") {
		t.Errorf("%v, %v", got, err)
	}
}

// A question that is no question ends its connection, and the next one has
// its answer.
func TestBadQuestion(t *testing.T) {
	socket := worker(t, os.Getuid())
	for _, q := range []string{"\n", "{\n", `{"pid": "x"}` + "\n", strings.Repeat("x", longest+1)} {
		c, err := (&net.Dialer{}).DialContext(t.Context(), "unix", socket)
		if err != nil {
			t.Fatal(err)
		}
		_, _ = c.Write([]byte(q)) // it may hang up before the end
		if line, err := bufio.NewReader(c).ReadString('\n'); err == nil {
			t.Errorf("%.20q has the answer %s", q, line)
		}
		_ = c.Close()
	}
	if got, err := Ask(t.Context(), socket, 7); err != nil || len(got) != 2 {
		t.Errorf("%v, %v", got, err)
	}
}

func TestListen(t *testing.T) {
	d := dir(t)
	socket := filepath.Join(d, "s")
	l, err := Listen(socket)
	if err != nil {
		t.Fatal(err)
	}
	if info, err := os.Stat(socket); err != nil || info.Mode().Perm() != 0o600 {
		t.Errorf("%v, %v", info, err)
	}
	if _, err := Listen(socket); err == nil || !strings.Contains(err.Error(), "another worker answers") {
		t.Errorf("a socket in use: %v", err)
	}
	l.(*net.UnixListener).SetUnlinkOnClose(false) // as when a worker is killed
	_ = l.Close()
	if l, err = Listen(socket); err != nil {
		t.Fatalf("a socket left behind: %v", err)
	}
	_ = l.Close()

	if err := os.WriteFile(socket, []byte("mine"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := Listen(socket); err == nil || !strings.Contains(err.Error(), "is no socket") {
		t.Errorf("a file: %v", err)
	}
	if b, err := os.ReadFile(socket); err != nil || string(b) != "mine" { //nolint:gosec // of the test
		t.Errorf("the file is gone: %q, %v", b, err)
	}

	if err := os.Chmod(d, 0o777); err != nil { //nolint:gosec // what is refused
		t.Fatal(err)
	}
	other := filepath.Join(d, "t")
	if _, err := Listen(other); err == nil || !strings.Contains(err.Error(), "could answer in place of the worker") {
		t.Errorf("a directory that all can write to: %v", err)
	}
	if _, err := Ask(t.Context(), other, 7); err == nil || !strings.Contains(err.Error(), "could answer in place of the worker") {
		t.Errorf("asked in a directory that all can write to: %v", err)
	}
	if _, err := Listen(filepath.Join(d, "none", "s")); err == nil {
		t.Error("no directory")
	}
}

// FuzzRead reads what the other side may send: it never panics, and takes one
// line of JSON only.
func FuzzRead(f *testing.F) {
	for _, s := range []string{`{"pid":7}` + "\n", `{"selectors":["a:b"]}` + "\n", `{"selectors":null,"error":"x"}` + "\n", "{", "\n", `{"pid":1e99}` + "\n"} {
		f.Add(s)
	}
	f.Fuzz(func(t *testing.T, s string) {
		var q question
		var a answer
		for _, v := range []any{&q, &a} {
			if err := read(strings.NewReader(s), v); err == nil && !strings.Contains(s, "\n") {
				t.Errorf("%q was taken without its end", s)
			}
		}
	})
}
