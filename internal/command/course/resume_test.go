package course

import (
	"bytes"
	"context"
	"encoding/base64"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/dihedron/sidera/internal/durability"
	"github.com/dihedron/sidera/internal/durability/dbos"
	"github.com/dihedron/sidera/internal/durability/dbos/dbostest"
	"github.com/dihedron/sidera/internal/durability/durabilitytest"
	"github.com/dihedron/sidera/internal/exitcode"
)

func TestMain(m *testing.M) {
	code := m.Run()
	dbostest.Remove()
	os.Exit(code)
}

// world counts what a run asks, and interrupts it, as Ctrl-C does, at the
// first request for /two.
type world struct {
	*httptest.Server
	mu    sync.Mutex
	count map[string]int
}

func newWorld(t *testing.T) *world {
	w := &world{count: map[string]int{}}
	w.Server = httptest.NewServer(http.HandlerFunc(func(rw http.ResponseWriter, r *http.Request) {
		w.mu.Lock()
		w.count[r.URL.Path]++
		n := w.count[r.URL.Path]
		w.mu.Unlock()
		if r.URL.Path == "/two" && n == 1 {
			if p, err := os.FindProcess(os.Getpid()); err != nil || p.Signal(os.Interrupt) != nil {
				t.Error("cannot interrupt the run")
			}
			<-r.Context().Done()
			return
		}
		_, _ = io.WriteString(rw, "answer to "+r.URL.Path)
	}))
	t.Cleanup(w.Close)
	return w
}

func (w *world) asked(path string) int {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.count[path]
}

// stopped is a project with a run that was interrupted.
func stopped(t *testing.T, params ...string) (dir, runID string, w *world) {
	t.Helper()
	pg := dbostest.Shared(t)
	t.Setenv("SIDERA_TEST_KEY", base64.StdEncoding.EncodeToString(bytes.Repeat([]byte{7}, dbos.KeySize)))
	t.Setenv("PW", "hunter22-secret")
	w = newWorld(t)
	f := files()
	f["main.star"] = testFile("resume.star")
	f["sidera.yaml"] = "state:\n  url: " + pg.URL() + "\n  key: env:SIDERA_TEST_KEY\n"
	dir = project(t, f)
	t.Chdir(dir)
	c := newRun(dir, "main.star", append([]string{"url=" + w.URL}, params...)...)
	c.Fleet = []string{"fleet.star"}
	err := c.Execute(nil)
	var ee *exitcode.Error
	if !errors.As(err, &ee) || ee.Code != exitcode.Aborted {
		t.Fatalf("the interrupted run ended with %v", err)
	}
	run := onlyRun(t, dir)
	if !strings.Contains(err.Error(), "sidera course resume "+run.RunID+" --dir "+c.Dir) {
		t.Fatalf("the interrupted run ended with %v", err)
	}
	return dir, run.RunID, w
}

func resume(dir, runID string, params ...string) error {
	c := &Resume{Params: params, Dir: filepath.Join(dir, ".sidera", "runs"), Output: "json"}
	c.Args.RunID = runID
	return c.Execute(nil)
}

func TestResume(t *testing.T) {
	out := capture(t)
	dir, id, w := stopped(t)
	out.Reset()
	if err := resume(dir, id); err != nil {
		t.Fatal(err)
	}
	for _, path := range []string{"/one", "/host/web-01", "/host/web-02", "/host/db-01"} {
		if n := w.asked(path); n != 1 {
			t.Errorf("%s was asked %d times", path, n)
		}
	}
	if n := w.asked("/two"); n != 2 {
		t.Errorf("/two was asked %d times", n)
	}
	for _, want := range []string{`"resumed":true`, `"state":"postgres"`, `"replayed":true`, "answer to /two"} {
		if !strings.Contains(out.String(), want) {
			t.Errorf("no %s in\n%s", want, out)
		}
	}
	if s := onlyRun(t, dir); s.RunID != id || s.Status != "ok" {
		t.Errorf("record %+v", s)
	}
	if _, err := os.Stat(filepath.Join(dir, ".sidera", "runs", id, "events.1.jsonl")); err != nil {
		t.Error(err)
	}
	if err := resume(dir, id); !errors.Is(err, dbos.ErrRunEnded) {
		t.Errorf("a run that ended: %v", err)
	}
}

func TestResumeRefuses(t *testing.T) {
	capture(t)
	const token = "not-for-the-database"
	dir, id, w := stopped(t, "api_token="+token)
	refused := func(what, want string, params ...string) {
		t.Helper()
		err := resume(dir, id, params...)
		var ee *exitcode.Error
		if err == nil || !errors.As(err, &ee) || ee.Code != exitcode.Usage || !strings.Contains(err.Error(), want) {
			t.Errorf("%s: %v", what, err)
		}
		if err != nil && strings.Contains(err.Error(), token) {
			t.Errorf("%s: the error shows the masked parameter", what)
		}
	}
	masked := "api_token=" + token
	refused("no masked parameter", "-p api_token=VALUE")
	refused("a parameter that is not masked", "keeps its parameters", masked, "url=http://elsewhere")
	for file, want := range map[string]string{"main.star": "module //main.star", "fleet.star": "the fleet", "sidera.lock": "sidera.lock"} {
		was, err := os.ReadFile(file)
		if err != nil {
			t.Fatal(err)
		}
		more := "\n# another comment\n"
		if file == "fleet.star" {
			more = "\nhost(\"late\", address = \"10.0.0.9\")\n"
		}
		if err := os.WriteFile(file, append(bytes.Clone(was), more...), 0o600); err != nil {
			t.Fatal(err)
		}
		refused("changed "+file, want, masked)
		if err := os.WriteFile(file, was, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if n := w.asked("/two"); n != 1 {
		t.Errorf("a refused resume did something: /two was asked %d times", n)
	}
	// nothing of the above spoiled the run
	if err := resume(dir, id, masked); err != nil {
		t.Error(err)
	}
	err := resume(dir, "../x")
	if err == nil || !strings.Contains(err.Error(), "invalid run ID") {
		t.Error(err)
	}
}

// the clean-up of a run comes before its end is recorded, and not at all in a
// run that was interrupted
func TestWhole(t *testing.T) {
	for _, interrupt := range []bool{false, true} {
		ctx, cancel := context.WithCancel(t.Context())
		var did []string
		w := whole{ended{durabilitytest.New(0), &did}, func() { did = append(did, "clean-up") }}
		_, _ = w.Run(ctx, durability.RunSpec{}, func(context.Context) (durability.Value, error) {
			did = append(did, "main")
			if interrupt {
				cancel()
			}
			return nil, nil
		})
		cancel()
		want := "main clean-up end"
		if interrupt {
			want = "main end"
		}
		if got := strings.Join(did, " "); got != want {
			t.Errorf("did %q, want %q", got, want)
		}
	}
}

// ended notes when main is over for the store.
type ended struct {
	*durabilitytest.Tape
	did *[]string
}

func (e ended) Run(ctx context.Context, s durability.RunSpec, main func(context.Context) (durability.Value, error)) (durability.Value, error) {
	return e.Tape.Run(ctx, s, func(ctx context.Context) (durability.Value, error) {
		v, err := main(ctx)
		*e.did = append(*e.did, "end")
		return v, err
	})
}

func TestChanged(t *testing.T) {
	was := map[string]string{"a": "1", "b": "1", "gone": "1"}
	is := map[string]string{"a": "1", "b": "2", "new": "1"}
	if got := strings.Join(changed(was, is), " "); got != "b gone new" {
		t.Error(got)
	}
}
