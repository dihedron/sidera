package engine

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime/debug"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/dihedron/sidera/internal/durability"
	"github.com/dihedron/sidera/internal/durability/dbos"
	"github.com/dihedron/sidera/internal/durability/dbos/dbostest"
	"github.com/dihedron/sidera/internal/durability/durabilitytest"
	"github.com/dihedron/sidera/internal/event"
	"github.com/dihedron/sidera/internal/logbook"
	"github.com/dihedron/sidera/internal/redact"
	"github.com/dihedron/sidera/pkg/metadata"
)

// open is a project of the files of testdata.
func open(t *testing.T) *Project {
	t.Helper()
	dir := t.TempDir()
	if err := os.CopyFS(dir, os.DirFS("testdata")); err != nil {
		t.Fatal(err)
	}
	p, err := Open(dir, Options{})
	if err != nil {
		t.Fatal(err)
	}
	return p
}

func kindOf(err error) Kind {
	if e := (*Error)(nil); errors.As(err, &e) {
		return e.Kind
	}
	return ""
}

func TestCourse(t *testing.T) {
	p := open(t)
	c, err := p.Course(t.Context(), filepath.Join(p.Root(), "main.star"), "")
	if err != nil {
		t.Fatal(err)
	}
	got, err := json.MarshalIndent(c, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	if want, _ := os.ReadFile("testdata/course.json"); strings.TrimSpace(strings.ReplaceAll(string(want), "\r\n", "\n")) != string(got) || c.Params[1].Source() != "2" {
		t.Errorf("got  %s\nwant %s", got, want)
	}
	if _, err := p.Course(t.Context(), filepath.Join(p.Root(), "missing.star"), ""); kindOf(err) != Usage {
		t.Errorf("a missing course: %v", err)
	}
}

// Runs share nothing: neither parameters, nor events, nor logbooks.
func TestTwoAtOnce(t *testing.T) {
	p := open(t)
	var wg sync.WaitGroup
	for i := range 2 {
		wg.Go(func() {
			var seen bytes.Buffer
			who := fmt.Sprintf("w%d", i)
			dir := filepath.Join(p.Root(), "logs", who)
			r, err := p.Run(t.Context(), Run{
				File: filepath.Join(p.Root(), "main.star"), Params: map[string]string{"who": who, "times": "20"}, Dir: dir,
				Fleet:  []string{filepath.Join(p.Root(), who+".star")},
				Events: func(_ context.Context, e Event) error { fmt.Fprintln(&seen, e.RunID, e.Type, e.Attrs); return nil },
			})
			if err != nil {
				t.Error(err)
				return
			}
			if got := fmt.Sprint(r.Value); got != who+" 20" {
				t.Errorf("%s: %s", who, got)
			}
			s, err := logbook.Load(dir, r.RunID)
			if err != nil || s.Status != logbook.StatusOK {
				t.Errorf("%s: %+v, %v", who, s, err)
			}
			out := seen.String()
			if strings.Contains(out, fmt.Sprintf("w%d", 1-i)) || strings.Count(out, "\n") != strings.Count(out, r.RunID) || !strings.Contains(out, string(event.RunEnd)) {
				t.Errorf("%s: events of another run:\n%s", who, out)
			}
		})
	}
	wg.Wait()
}

func TestRunEnds(t *testing.T) {
	was := metadata.Version
	metadata.Version = "0.16.0" // a build without a version fits every range
	t.Cleanup(func() { metadata.Version = was })
	p := open(t)
	file := filepath.Join(p.Root(), "main.star")
	run := func(ctx context.Context, r Run) (*Result, error) {
		if r.File == "" {
			r.File = file
		}
		return p.Run(ctx, r)
	}
	stopped, cancel := context.WithCancel(t.Context())
	cancel()
	who := map[string]string{"who": "x"}
	for name, c := range map[string]struct {
		ctx     context.Context
		run     Run
		kind    Kind
		started bool
	}{
		"fine":          {t.Context(), Run{Params: who}, "", true},
		"a simulation":  {t.Context(), Run{Params: who, Mode: Simulate}, "", true},
		"no parameter":  {t.Context(), Run{}, Usage, true},
		"no such mode":  {t.Context(), Run{Params: who, Mode: "look"}, Usage, false},
		"bad forks":     {t.Context(), Run{Params: who, Forks: -1}, Usage, false},
		"it fails":      {t.Context(), Run{Params: who, Entry: "broken"}, Failed, true},
		"cancelled":     {stopped, Run{Params: who, Entry: "calls"}, Aborted, true},
		"another range": {t.Context(), Run{File: filepath.Join(p.Root(), "later.star")}, Incompatible, true},
	} {
		r, err := run(c.ctx, c.run)
		if kindOf(err) != c.kind || (err == nil) != (c.kind == "") || (r != nil) != c.started {
			t.Errorf("%s: %+v, %v", name, r, err)
		}
	}
	if _, err := Open(p.Root(), Options{State: "none"}); err != nil {
		t.Error(err)
	}
	if _, err := p.Resume(t.Context(), Resume{RunID: "../x"}); kindOf(err) != Usage {
		t.Errorf("a bad run ID: %v", err)
	}
	if _, err := p.Resume(t.Context(), Resume{RunID: "20261219T080000Z-abcdef"}); kindOf(err) != Usage {
		t.Errorf("no database: %v", err)
	}
}

// A caller that cannot take an event does not stop the run, and hears of it.
func TestEventsRefused(t *testing.T) {
	p := open(t)
	n := 0
	r, err := p.Run(t.Context(), Run{File: filepath.Join(p.Root(), "main.star"), Params: map[string]string{"who": "x"}, Events: func(context.Context, Event) error { n++; return errors.New("full") }})
	if n != 1 || r == nil || r.Value != "x 2" || kindOf(err) != Failed || !strings.Contains(err.Error(), "full") {
		t.Errorf("%d events, %+v, %v", n, r, err)
	}
}

func TestExitCode(t *testing.T) {
	for k, want := range map[Kind]int{"": 0, Failed: 1, Usage: 3, Incompatible: 3, Aborted: 4, Interrupted: 4} {
		if got := k.ExitCode(); got != want {
			t.Errorf("%q: %d, want %d", k, got, want)
		}
	}
}

// Register a value during course execution, after FleetBuilt.
type lateSecret struct{ red *redact.Redactor }

func (s lateSecret) Write(e event.Event) error {
	if e.Type == event.Log {
		s.red.Add("late-value")
	}
	return nil
}
func (lateSecret) Close() error { return nil }

func TestLateSnapshot(t *testing.T) {
	p := open(t)
	cfg, err := p.config()
	if err != nil {
		t.Fatal(err)
	}
	r := &running{Project: p, cfg: cfg, id: "20261219T080000Z-abcdef", now: time.Now(), spec: Run{
		File: filepath.Join(p.Root(), "main.star"), Mode: Apply, Fleet: []string{filepath.Join(p.Root(), "late.star")}, Params: map[string]string{"who": "late-value"},
	}}
	r.defaults()
	rec, err := logbook.Create(r.spec.Dir, r.id)
	if err != nil {
		t.Fatal(err)
	}
	red := redact.New()
	bus := event.NewBus(r.id, red, time.Now, rec, lateSecret{red})
	_, _, err = r.run(t.Context(), bus, red, rec)
	if closeErr := bus.Close(); closeErr != nil {
		t.Fatal(closeErr)
	}
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"params.json", "fleet.json"} {
		data, err := os.ReadFile(filepath.Join(r.spec.Dir, r.id, name))
		if err != nil || strings.Contains(string(data), "late-value") || !strings.Contains(string(data), "***") {
			t.Errorf("%s: expected masked late value, err=%v", name, err)
		}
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

func TestMain(m *testing.M) {
	code := m.Run()
	dbostest.Remove()
	os.Exit(code)
}

// A run that its caller stops goes on where it was: what was recorded is not
// done again.
func TestResume(t *testing.T) {
	pg := dbostest.Shared(t)
	t.Setenv("SIDERA_TEST_KEY", base64.StdEncoding.EncodeToString(bytes.Repeat([]byte{7}, dbos.KeySize)))
	p := open(t)
	if err := os.WriteFile(filepath.Join(p.Root(), "sidera.yaml"), []byte("state: {key: 'env:SIDERA_TEST_KEY'}\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	p, err := Open(p.Root(), Options{State: pg.URL()})
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	ends := func(on string) func(context.Context, Event) error {
		return func(_ context.Context, e Event) error {
			if e.Type == event.OpEnd && e.Attrs["op"] == on {
				cancel()
			}
			return nil
		}
	}
	r, err := p.Run(ctx, Run{File: filepath.Join(p.Root(), "main.star"), Entry: "calls", Params: map[string]string{"who": "x"}, Events: ends("local.read")})
	if kindOf(err) != Interrupted {
		t.Fatalf("the stopped run: %+v, %v", r, err)
	}
	if _, err := p.Resume(t.Context(), Resume{RunID: r.RunID, Params: map[string]string{"who": "y"}}); kindOf(err) != Usage {
		t.Errorf("another parameter: %v", err)
	}
	replayed := 0
	again, err := p.Resume(t.Context(), Resume{RunID: r.RunID, Events: func(_ context.Context, e Event) error {
		if e.Attrs["replayed"] == true {
			replayed++
		}
		return nil
	}})
	if err != nil || again.RunID != r.RunID || again.Value != "read twice" || replayed == 0 {
		t.Errorf("%+v, %v, %d calls replayed", again, err, replayed)
	}
	if _, err := p.Resume(t.Context(), Resume{RunID: r.RunID}); kindOf(err) != Usage {
		t.Errorf("a run that ended: %v", err)
	}
}

// Another program has the version of the module it was built with.
func TestEmbedded(t *testing.T) {
	other := &debug.Module{Path: "example.org/x", Version: "v9.9.9"}
	for want, m := range map[string]*debug.Module{
		"v0.16.0": {Path: "github.com/dihedron/sidera", Version: "v0.16.0"},
		"":        {Path: "github.com/dihedron/sidera", Version: "v0.16.0", Replace: other},
	} {
		if got := embedded([]*debug.Module{other, m}); got != want {
			t.Errorf("got %q, want %q", got, want)
		}
	}
}

// A secret that an operation answered in plain text is masked in the result.
func TestSecretInResult(t *testing.T) {
	const token = "hunter2-engine-token"
	t.Setenv("ENGINE_TOKEN", token)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = fmt.Fprint(w, "you sent "+r.Header.Get("X-Token"))
	}))
	defer srv.Close()
	p := open(t)
	r, err := p.Run(t.Context(), Run{File: filepath.Join(p.Root(), "main.star"), Entry: "tells", Params: map[string]string{"who": srv.URL}})
	if err != nil {
		t.Fatal(err)
	}
	if got := fmt.Sprint(r.Value); strings.Contains(got, token) || !strings.Contains(got, "you sent ") {
		t.Errorf("the result: %s", got)
	}
}

// Whoever embeds the engine may say who runs; without that, and without an
// agent, a token of the identity is refused.
func TestToken(t *testing.T) {
	const token = "signed-for-the-shop"
	var sent string
	srv := httptest.NewServer(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) { sent = r.Header.Get("X-Token") }))
	defer srv.Close()
	p := open(t)
	spec := Run{File: filepath.Join(p.Root(), "main.star"), Entry: "proves", Params: map[string]string{"who": srv.URL}}
	if _, err := p.Run(t.Context(), spec); err == nil || !strings.Contains(err.Error(), "set identity.spiffe in sidera.yaml") || sent != "" {
		t.Errorf("nobody says who runs: %v, sent %q", err, sent)
	}
	p.o.Token = func(_ context.Context, audience string) ([]byte, error) { return []byte(token + "-" + audience), nil }
	if _, err := p.Run(t.Context(), spec); err != nil || sent != token+"-shop" {
		t.Errorf("%v, sent %q", err, sent)
	}
}

// memory is a logbook that is no files.
type memory struct {
	types  []string
	files  map[string]string
	closed bool
	err    error
}

func (m *memory) Write(e Event) error {
	m.types = append(m.types, string(e.Type))
	return m.err
}

func (m *memory) WriteFile(name string, data []byte) error {
	m.files[name] = string(data)
	return nil
}

func (m *memory) Close() error { m.closed = true; return nil }

func TestLogbook(t *testing.T) {
	p := open(t)
	m := &memory{files: map[string]string{}}
	r := Run{File: filepath.Join(p.Root(), "main.star"), Params: map[string]string{"who": "you"}, Fleet: []string{filepath.Join(p.Root(), "fleet.json")}, Logbook: m}
	res, err := p.Run(t.Context(), r)
	if err != nil {
		t.Fatal(err)
	}
	if n := len(m.types); m.types[0] != string(event.RunStart) || m.types[n-1] != string(event.RunEnd) || !m.closed {
		t.Errorf("%v, closed %v", m.types, m.closed)
	}
	if len(m.files) != 3 || !strings.Contains(m.files["fleet.json"], `"from-json"`) || !strings.Contains(m.files["params.json"], `"you"`) {
		t.Errorf("%v", m.files)
	}
	if _, err := os.Stat(filepath.Join(p.Root(), ".sidera")); !errors.Is(err, os.ErrNotExist) || res.RunID == "" {
		t.Errorf("the run left files: %v", err)
	}
	m.err = errors.New("the database is gone")
	if _, err := p.Run(t.Context(), r); kindOf(err) != Failed || !strings.Contains(err.Error(), "is gone") {
		t.Errorf("a logbook that fails: %v", err)
	}
}

// A handler that waits for the end of the run's work does not stop it, and
// has had every event, in order, when Run returns.
func TestEventsInTheirOwnGoroutine(t *testing.T) {
	p := open(t)
	ended := make(chan struct{})
	var seqs []uint64
	r := Run{File: filepath.Join(p.Root(), "main.star"), Params: map[string]string{"who": "x"}, Logbook: &ends{ended: ended}}
	r.Events = func(_ context.Context, e Event) error {
		if e.Type == RunStart {
			select {
			case <-ended:
			case <-time.After(20 * time.Second):
				t.Error("the run waits for its handler")
			}
		}
		seqs = append(seqs, e.Seq)
		return nil
	}
	if _, err := p.Run(t.Context(), r); err != nil {
		t.Fatal(err)
	}
	for i, n := range seqs {
		if n != uint64(i+1) {
			t.Fatalf("out of order: %v", seqs)
		}
	}
	if len(seqs) < 5 {
		t.Errorf("events are missing: %v", seqs)
	}
}

// A handler that never returns, or gives up when its context ends, does not
// hold the run: it gets no more events, and the run says so at its end.
func TestEventTimeout(t *testing.T) {
	p := open(t)
	never := make(chan struct{})
	defer close(never)
	for name, wait := range map[string]func(context.Context) error{
		"ignores its context": func(context.Context) error { <-never; return nil },
		"heeds its context":   func(ctx context.Context) error { <-ctx.Done(); return ctx.Err() },
	} {
		var calls atomic.Int32
		m := &memory{files: map[string]string{}}
		res, err := p.Run(t.Context(), Run{File: filepath.Join(p.Root(), "main.star"), Params: map[string]string{"who": "x"}, Logbook: m,
			EventTimeout: 20 * time.Millisecond, Events: func(ctx context.Context, _ Event) error { calls.Add(1); return wait(ctx) }})
		if kindOf(err) != Failed || !errors.Is(err, context.DeadlineExceeded) || res == nil || res.Value == nil {
			t.Errorf("%s: %+v, %v", name, res, err)
		}
		if n := calls.Load(); n != 1 {
			t.Errorf("%s: %d calls", name, n)
		}
		if n := len(m.types); n == 0 || m.types[n-1] != string(RunEnd) {
			t.Errorf("%s: the logbook lacks events: %v", name, m.types)
		}
	}
	// no limit, and a run that is cancelled: the handler's context goes on
	h := handle(cancelled(), -1, func(ctx context.Context, _ Event) error { time.Sleep(30 * time.Millisecond); return ctx.Err() })
	_ = h.Write(Event{})
	if err := h.Close(); err != nil {
		t.Error(err)
	}
}

func cancelled() context.Context {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	return ctx
}

// ends is a logbook that says when the last event of a run is written.
type ends struct{ ended chan struct{} }

func (l *ends) Write(e Event) error {
	if e.Type == RunEnd {
		close(l.ended)
	}
	return nil
}
func (*ends) WriteFile(string, []byte) error { return nil }
func (*ends) Close() error                   { return nil }

// A program can name a run, and give the database without sidera.yaml.
func TestNamedRun(t *testing.T) {
	pg := dbostest.Shared(t)
	p := open(t)
	o := Options{State: pg.URL(), StateKey: bytes.Repeat([]byte{7}, dbos.KeySize)}
	p, err := Open(p.Root(), o)
	if err != nil {
		t.Fatal(err)
	}
	id, err := NewRunID()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := p.Resume(t.Context(), Resume{RunID: id}); !errors.Is(err, ErrUnknownRun) {
		t.Errorf("a run that did not begin: %v", err)
	}
	r := Run{ID: id, File: filepath.Join(p.Root(), "main.star"), Params: map[string]string{"who": "x"}, Fleet: []string{filepath.Join(p.Root(), "w0.star")}}
	if res, err := p.Run(t.Context(), r); err != nil || res.RunID != id {
		t.Errorf("%+v, %v", res, err)
	}
	if _, err := p.Resume(t.Context(), Resume{RunID: id}); !errors.Is(err, ErrRunEnded) {
		t.Errorf("a run that ended: %v", err)
	}
	r.ID = "../x"
	if _, err := p.Run(t.Context(), r); kindOf(err) != Usage {
		t.Errorf("an invalid ID: %v", err)
	}
	r.ID = ""
	if p, err = Open(p.Root(), Options{StateKey: o.StateKey}); err != nil {
		t.Fatal(err)
	}
	if _, err := p.Run(t.Context(), r); kindOf(err) != Usage {
		t.Errorf("a key without a database: %v", err)
	}
}

// A rule for SSH certificates that no plugin can follow is refused before the
// course begins: nothing is tried with other keys in its place.
func TestNoSigner(t *testing.T) {
	p := open(t)
	if err := os.WriteFile(filepath.Join(p.Root(), "sidera.yaml"), []byte("ssh: {certificates: [{signer: 'vault:ssh/sign/x', hosts: 'group:web'}]}\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	_, err := p.Run(t.Context(), Run{File: filepath.Join(p.Root(), "main.star"), Entry: "main"})
	if kindOf(err) != Usage || !strings.Contains(err.Error(), `ssh.certificates[0]: no plugin in sidera.lock signs SSH certificates for "vault"`) {
		t.Errorf("%v", err)
	}
}
