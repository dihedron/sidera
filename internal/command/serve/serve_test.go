package serve

import (
	"bytes"
	"context"
	"io"
	"net"
	"net/http"
	"net/http/cookiejar"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/dihedron/sidera/internal/durability/dbos/dbostest"
	"github.com/dihedron/sidera/internal/exitcode"
)

func TestMain(m *testing.M) {
	code := m.Run()
	dbostest.Remove()
	os.Exit(code)
}

func TestRefusals(t *testing.T) {
	const db = "postgres:///x?host=/nowhere"
	for name, c := range map[string]Serve{
		"no file":     {Config: "/nowhere/serve.yaml", State: db, Listen: "127.0.0.1:0", Runs: 1},
		"a role":      {Development: true, Role: "web", State: db, Listen: "127.0.0.1:0", Runs: 1},
		"first user":  {Development: true, FirstUser: true, State: db, Listen: "127.0.0.1:0", Runs: 1},
		"no database": {Development: true, Listen: "127.0.0.1:0", Runs: 1},
		"no runs":     {Development: true, State: db, Listen: "127.0.0.1:0"},
		"everywhere":  {Development: true, State: db, Listen: ":7433", Runs: 1},
		"a network":   {Development: true, State: db, Listen: "192.0.2.1:7433", Runs: 1},
		"a name":      {Development: true, State: db, Listen: "example.org:7433", Runs: 1},
	} {
		if err := c.Execute(nil); exitcode.Of(err) != exitcode.Usage {
			t.Errorf("%s: %v", name, err)
		}
	}
}

// What keeps the server from starting is an error, not a server that hangs.
func TestNoStart(t *testing.T) {
	if err := (&Serve{}).Execute([]string{"more"}); exitcode.Of(err) != exitcode.Usage {
		t.Errorf("an argument: %v", err)
	}
	t.Setenv("XDG_STATE_HOME", t.TempDir())
	if err := (&Serve{Development: true, State: "postgres:///x?host=/nowhere", Listen: "127.0.0.1:0", Runs: 1}).Execute(nil); err == nil {
		t.Error("no database, and no error")
	}
	taken, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = taken.Close() }()
	c := &Serve{Development: true, State: dbostest.Shared(t).URL(), Listen: taken.Addr().String(), Runs: 1}
	if err := c.run(t); err == nil || !strings.Contains(err.Error(), "in use") {
		t.Errorf("a port in use: %v", err)
	}
}

// run is Execute without the signals.
func (c *Serve) run(t *testing.T) error {
	t.Helper()
	set, err := c.settings(t.Context())
	if err != nil {
		return err
	}
	return c.serve(t.Context(), set)
}

func state(t *testing.T) string {
	t.Helper()
	dir, err := stateDir()
	if err != nil {
		t.Fatal(err)
	}
	return dir
}

func TestKey(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("XDG_STATE_HOME", dir)
	a, err := key(state(t))
	if err != nil {
		t.Fatal(err)
	}
	if b, err := key(state(t)); err != nil || !bytes.Equal(a, b) {
		t.Errorf("the second start: %v", err)
	}
	file := filepath.Join(dir, "sidera", "serve.key")
	if err := os.WriteFile(file, []byte("short"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := key(state(t)); err == nil {
		t.Error("a key that is none")
	}
	// a relative path is as none
	t.Setenv("XDG_STATE_HOME", "state")
	t.Setenv("HOME", dir)
	t.Setenv("USERPROFILE", dir)
	if _, err := key(state(t)); err != nil {
		t.Error(err)
	}
	if runtime.GOOS == "windows" {
		return // no mode says who can read a file
	}
	file = filepath.Join(dir, ".local", "state", "sidera", "serve.key")
	if err := os.Chmod(file, 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := key(state(t)); err == nil || !strings.Contains(err.Error(), "others can read it") {
		t.Errorf("a key that others can read: %v", err)
	}
}

// output is written by the server and read by the test.
type output struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (o *output) Write(p []byte) (int, error) {
	o.mu.Lock()
	defer o.mu.Unlock()
	return o.b.Write(p)
}

func (o *output) String() string {
	o.mu.Lock()
	defer o.mu.Unlock()
	return o.b.String()
}

// The first start shows a password that signs in, the second does not; both
// end when asked to, also while somebody follows a run.
func TestServe(t *testing.T) {
	pg := dbostest.Shared(t)
	t.Setenv("XDG_STATE_HOME", t.TempDir())
	out, errs := &output{}, &output{}
	Stdout, Stderr = out, errs
	t.Cleanup(func() { Stdout, Stderr = os.Stdout, os.Stderr })
	c := &Serve{Development: true, State: pg.URL(), Listen: "127.0.0.1:0", Runs: 1}
	start := func() (address string, stop func()) {
		ctx, cancel := context.WithCancel(t.Context())
		done := make(chan error, 1)
		before := len(out.String())
		set, err := c.settings(ctx)
		if err != nil {
			t.Fatal(err)
		}
		go func() { done <- c.serve(ctx, set) }()
		found := regexp.MustCompile(`serves (http://\S+)\n`)
		for range 200 {
			if m := found.FindStringSubmatch(out.String()[before:]); m != nil {
				return m[1], func() {
					cancel()
					select {
					case err := <-done:
						if err != nil {
							t.Error(err)
						}
					case <-time.After(20 * time.Second):
						t.Error("the server does not stop")
					}
				}
			}
			select {
			case err := <-done:
				t.Fatalf("%v\n%s", err, errs)
			case <-time.After(50 * time.Millisecond):
			}
		}
		t.Fatalf("the server does not start:\n%s", errs)
		return "", nil
	}
	address, stop := start()
	m := regexp.MustCompile(`the password (\S+)\n`).FindStringSubmatch(out.String())
	if m == nil {
		t.Fatalf("no password in %s", out)
	}
	jar, err := cookiejar.New(nil)
	if err != nil {
		t.Fatal(err)
	}
	r, err := (&http.Client{Jar: jar}).PostForm(address+"/login", url.Values{"name": {"admin"}, "password": {m[1]}})
	if err != nil {
		t.Fatal(err)
	}
	b, err := io.ReadAll(r.Body)
	if err != nil || !strings.Contains(string(b), "Change the password") {
		t.Errorf("%v\n%s", err, b)
	}
	_ = r.Body.Close()
	stop()
	_, stop = start()
	stop()
	if strings.Count(out.String(), "The first user") != 1 {
		t.Errorf("%s", out)
	}
	if strings.Contains(errs.String(), m[1]) {
		t.Error("the password is in the log")
	}
}
