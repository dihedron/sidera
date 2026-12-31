package dbos

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/dihedron/sidera/internal/durability"
	"github.com/dihedron/sidera/internal/durability/dbos/dbostest"
	"github.com/dihedron/sidera/internal/fleet"
	"github.com/dihedron/sidera/internal/sched"
)

const crashEnv = "SIDERA_TEST_CRASH"

var testKey = bytes.Repeat([]byte{7}, KeySize)

func testConfig(url string) Config {
	return Config{URL: url, Key: testKey, Grace: 30 * time.Second}
}

// journal is the world the operations change: a line per operation done.
type journal struct {
	path  string
	crash int // the process dies when this many lines are there, 0 for never
	after bool
}

func (j journal) lines() []string {
	b, _ := os.ReadFile(j.path)
	return strings.Fields(string(b))
}

func (j journal) do(what string, once bool) (any, error) {
	if !j.after && j.crash > 0 && len(j.lines())+1 >= j.crash {
		os.Exit(9)
	}
	f, err := os.OpenFile(j.path, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600)
	if err != nil {
		return nil, err
	}
	defer func() { _ = f.Close() }()
	if _, err := fmt.Fprintln(f, what); err != nil {
		return nil, err
	}
	if j.after && j.crash > 0 && len(j.lines()) >= j.crash {
		os.Exit(9)
	}
	return []byte("did " + what), nil
}

type raw struct{}

func (raw) Encode(v any) ([]byte, error) { return v.([]byte), nil }
func (raw) Decode(b []byte) (any, error) { return b, nil }

// course is a run with everything a replay must get right: a fan-out whose
// failing host is tolerated, a spawn, a step after a caught failure, and
// operations that are not idempotent.
func course(j journal, once bool) sched.Func {
	op := func(ctx context.Context, t *sched.Task, h *fleet.Host, name string) (string, error) {
		what := t.ID() + ":" + name
		v, err := t.Op(ctx, sched.Call{Host: h, Op: name, Site: "main.star:1", Once: once, Codec: raw{}}, func(context.Context) (any, error) {
			v, err := j.do(what, once)
			if err == nil && name == "t.fail" {
				return nil, &sched.OpError{Kind: "boom", Message: "it fails"}
			}
			return v, err
		})
		if err != nil {
			return "", err
		}
		return string(v.([]byte)), nil
	}
	return func(ctx context.Context, t *sched.Task) (any, error) {
		first, err := op(ctx, t, nil, "t.first")
		if err != nil {
			return nil, err
		}
		b := fleet.NewBuilder()
		for i := range 4 {
			if err := b.AddHost(fleet.Spec{Name: "h" + strconv.Itoa(i)}); err != nil {
				return nil, err
			}
		}
		inv, err := b.Build()
		if err != nil {
			return nil, err
		}
		future, err := t.Spawn(ctx, "main.star:2", func(ctx context.Context, t *sched.Task) (any, error) {
			return op(ctx, t, nil, "t.aside")
		})
		if err != nil {
			return nil, err
		}
		f, err := t.Parallel(ctx, "main.star:3", inv.All(), func(ctx context.Context, t *sched.Task, h *fleet.Host) (any, error) {
			if _, err := op(ctx, t, h, "t.look"); err != nil {
				return nil, err
			}
			if h.Name == "h2" {
				if _, err := op(ctx, t, h, "t.fail"); err != nil {
					return nil, err
				}
			}
			return op(ctx, t, h, "t.change")
		}, sched.Policy{MaxFail: sched.Threshold{Count: 1}})
		if err != nil {
			return nil, err
		}
		out, err := t.Join([]*sched.Future{future}, sched.Threshold{})
		if err != nil {
			return nil, err
		}
		var oe *sched.OpError
		if !errors.As(f.Outcomes()[2].Err, &oe) || oe.Kind != "boom" {
			return nil, fmt.Errorf("h2 ended with %v", f.Outcomes()[2].Err)
		}
		last, err := op(ctx, t, nil, "t.last")
		return []any{first, f.Values(), out[0].Value, last}, err
	}
}

const wantResult = "[did main:t.first [did main/parallel@main.star:3/h0:t.change did main/parallel@main.star:3/h1:t.change did main/parallel@main.star:3/h3:t.change] did main/spawn@main.star:2#1:t.aside did main:t.last]"

const wantOps = 11 // first, aside, 4 look, fail, 3 change, last

func play(ctx context.Context, s *Store, runID string, main sched.Func) (any, error) {
	d, err := sched.New(sched.Options{Durability: s})
	if err != nil {
		return nil, err
	}
	return d.Run(ctx, durability.RunSpec{RunID: runID}, main)
}

// crashMain is the process that dies: it starts the run, or resumes it.
func crashMain() int {
	arg := strings.Split(os.Getenv(crashEnv), "|")
	url, runID, path, resume, once := arg[0], arg[1], arg[2], arg[4] == "resume", arg[5] == "once"
	at, _ := strconv.Atoi(arg[3])
	j := journal{path: path, crash: at, after: arg[6] == "after"}
	ctx := context.Background()
	var (
		s   *Store
		err error
	)
	if resume {
		s, _, err = Resume(ctx, testConfig(url), runID, arg[7] == "rerun")
	} else {
		s, err = Start(ctx, testConfig(url), runID, []byte("header"))
	}
	if err != nil {
		fmt.Println(err)
		return 3
	}
	v, err := play(ctx, s, runID, course(j, once))
	err = errors.Join(err, s.Close())
	fmt.Println(v, err)
	if err != nil {
		return 1
	}
	return 0
}

func child(t *testing.T, args ...string) (string, int) {
	t.Helper()
	cmd := exec.Command(os.Args[0])
	cmd.Env = append(os.Environ(), crashEnv+"="+strings.Join(args, "|"))
	out, err := cmd.Output()
	var ee *exec.ExitError
	if err != nil && !errors.As(err, &ee) {
		t.Fatal(err)
	}
	return strings.TrimSpace(string(out)), cmd.ProcessState.ExitCode()
}

// TestCrashEverywhere kills a run at each of its operations, before and after
// it changes the world, and resumes it from another process. This is the test
// to pass before an upgrade of DBOS.
func TestCrashEverywhere(t *testing.T) {
	pg := dbostest.Shared(t)
	for at := 1; at <= wantOps; at++ {
		for _, when := range []string{"before", "after"} {
			t.Run(fmt.Sprintf("%d-%s", at, when), func(t *testing.T) {
				t.Parallel()
				path := filepath.Join(t.TempDir(), "journal")
				id := "crash-" + strconv.Itoa(at) + when
				if out, code := child(t, pg.URL(), id, path, strconv.Itoa(at), "start", "idempotent", when, ""); code != 9 {
					t.Fatalf("the first part exited with %d: %s", code, out)
				}
				out, code := child(t, pg.URL(), id, path, "0", "resume", "idempotent", when, "")
				if code != 0 || out != wantResult+" <nil>" {
					t.Fatalf("resumed: exit %d\n%s", code, out)
				}
				done := map[string]int{}
				for _, l := range (journal{path: path}).lines() {
					done[l]++
				}
				if len(done) != wantOps {
					t.Fatalf("%d operations: %v", len(done), done)
				}
				// one ran at the crash, and up to five others beside it
				twice := 0
				for _, n := range done {
					if n > 2 {
						t.Fatalf("done more than twice: %v", done)
					}
					twice += n - 1
				}
				if twice > 5 {
					t.Fatalf("%d operations done twice: %v", twice, done)
				}
				if out, code := child(t, pg.URL(), id, path, "0", "resume", "idempotent", when, ""); code != 3 || !strings.Contains(out, ErrRunEnded.Error()) {
					t.Fatalf("an ended run was resumed: exit %d, %s", code, out)
				}
			})
		}
	}
}

// TestInFlight: an operation that is not idempotent and was cut short stops a
// resume, before anything is done, until the operator says to repeat it.
func TestInFlight(t *testing.T) {
	pg := dbostest.Shared(t)
	path := filepath.Join(t.TempDir(), "journal")
	if out, code := child(t, pg.URL(), "flight", path, "1", "start", "once", "after", ""); code != 9 {
		t.Fatalf("exit %d: %s", code, out)
	}
	out, code := child(t, pg.URL(), "flight", path, "0", "resume", "once", "after", "")
	if code != 3 || !strings.Contains(out, "t.first, called at main.star:1 (task main)") {
		t.Fatalf("exit %d: %s", code, out)
	}
	if n := len((journal{path: path}).lines()); n != 1 {
		t.Fatalf("%d operations done", n)
	}
	out, code = child(t, pg.URL(), "flight", path, "0", "resume", "once", "after", "rerun")
	if code != 0 || out != wantResult+" <nil>" {
		t.Fatalf("rerun: exit %d: %s", code, out)
	}
}

// TestFoundAgain: an operation that was cut short, and can be found again, does
// not stop a resume. If it is not found, the run stops there as interrupted,
// each time, until a person says to begin again.
func TestFoundAgain(t *testing.T) {
	pg := dbostest.Shared(t)
	var again bool
	run := func(ctx context.Context, s *Store, do func() (any, error)) (any, error) {
		v, err := play(ctx, s, "found", func(ctx context.Context, tk *sched.Task) (any, error) {
			again = tk.Again()
			return tk.Op(ctx, sched.Call{Op: "t.long", Site: "main.star:7", Once: true, Found: true, Codec: raw{}}, func(context.Context) (any, error) { return do() })
		})
		return v, errors.Join(err, s.Close())
	}
	resume := func(rerun bool) *Store {
		s, _, err := Resume(t.Context(), testConfig(pg.URL()), "found", rerun)
		if err != nil {
			t.Fatal(err)
		}
		return s
	}
	lost := func() (any, error) { return nil, errors.Join(durability.ErrInDoubt, errors.New("nowhere")) }

	ctx, cancel := context.WithCancel(t.Context())
	if _, err := run(ctx, start(t, pg.URL(), "found"), func() (any, error) { cancel(); return nil, ctx.Err() }); err == nil || again {
		t.Fatalf("the first part: %v, again %v", err, again)
	}
	for range 2 {
		s := resume(false)
		_, err := run(t.Context(), s, lost)
		var in *InFlightError
		if !again || !errors.As(err, &in) || len(in.Steps) != 1 || in.Steps[0] != (InFlight{Task: "main", Op: "t.long", Site: "main.star:7"}) || !s.Interrupted() {
			t.Fatalf("not found: %v, again %v", err, again)
		}
	}
	// a person who says to begin again is not asked twice, also when that is cut short
	ctx, cancel = context.WithCancel(t.Context())
	if _, err := run(ctx, resume(true), func() (any, error) { cancel(); return nil, ctx.Err() }); err == nil || again {
		t.Fatalf("begun again: %v, again %v", err, again)
	}
	v, err := run(t.Context(), resume(false), func() (any, error) { return []byte("found"), nil })
	if err != nil || !again || string(v.([]byte)) != "found" {
		t.Fatalf("found: %v, %v, again %v", v, err, again)
	}
}

func start(t *testing.T, url, id string) *Store {
	t.Helper()
	s, err := Start(t.Context(), testConfig(url), id, []byte("header of "+id))
	if err != nil {
		t.Fatal(err)
	}
	return s
}

// interrupted runs the first steps of a run and stops it in good order.
func interrupted(t *testing.T, url, id string) {
	t.Helper()
	s := start(t, url, id)
	ctx, cancel := context.WithCancel(t.Context())
	stop := errors.New("the operator")
	_, err := play(ctx, s, id, func(ctx context.Context, tk *sched.Task) (any, error) {
		for _, name := range []string{"t.one", "t.two"} {
			if _, err := tk.Op(ctx, sched.Call{Op: name, Codec: raw{}}, func(context.Context) (any, error) { return []byte("result of " + name), nil }); err != nil {
				return nil, err
			}
		}
		return tk.Op(ctx, sched.Call{Op: "t.three", Codec: raw{}}, func(ctx context.Context) (any, error) {
			cancel()
			<-ctx.Done()
			return nil, stop
		})
	})
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("err = %v", err)
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
}

// TestInterrupted: an orderly stop leaves the run as a crash does.
func TestInterrupted(t *testing.T) {
	pg := dbostest.Shared(t)
	interrupted(t, pg.URL(), "stopped")
	s, header, err := Resume(t.Context(), testConfig(pg.URL()), "stopped", false)
	if err != nil {
		t.Fatal(err)
	}
	if string(header) != "header of stopped" {
		t.Errorf("header %q", header)
	}
	var did []string
	v, err := play(t.Context(), s, "stopped", func(ctx context.Context, tk *sched.Task) (any, error) {
		var got []string
		for _, name := range []string{"t.one", "t.two", "t.three"} {
			v, err := tk.Op(ctx, sched.Call{Op: name, Codec: raw{}}, func(context.Context) (any, error) {
				did = append(did, name)
				return []byte("again"), nil
			})
			if err != nil {
				return nil, err
			}
			got = append(got, string(v.([]byte)))
		}
		return got, nil
	})
	if err != nil || fmt.Sprint(v) != "[result of t.one result of t.two again]" || !slices.Equal(did, []string{"t.three"}) {
		t.Fatalf("v = %v, did %v, err %v", v, did, err)
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
}

// TestDiverged: a run that does not go as recorded stops there.
func TestDiverged(t *testing.T) {
	pg := dbostest.Shared(t)
	interrupted(t, pg.URL(), "other")
	s, _, err := Resume(t.Context(), testConfig(pg.URL()), "other", false)
	if err != nil {
		t.Fatal(err)
	}
	_, err = play(t.Context(), s, "other", func(ctx context.Context, tk *sched.Task) (any, error) {
		return tk.Op(ctx, sched.Call{Op: "t.else", Codec: raw{}}, func(context.Context) (any, error) { t.Error("it ran"); return nil, nil })
	})
	if err == nil || !strings.Contains(err.Error(), "step main:0 was t.one, and is t.else now") {
		t.Fatalf("err = %v", err)
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
}

// TestOneController: a run has one controller, a run ID one run.
func TestOneController(t *testing.T) {
	pg := dbostest.Shared(t)
	s := start(t, pg.URL(), "mine")
	if _, _, err := Resume(t.Context(), testConfig(pg.URL()), "mine", false); !errors.Is(err, ErrBusy) {
		t.Errorf("a second controller: %v", err)
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	if _, err := Start(t.Context(), testConfig(pg.URL()), "mine", nil); !errors.Is(err, ErrRunExists) {
		t.Errorf("the same run ID: %v", err)
	}
	if _, _, err := Resume(t.Context(), testConfig(pg.URL()), "nobody", false); !errors.Is(err, ErrUnknownRun) {
		t.Errorf("an unknown run: %v", err)
	}
}

// TestLockLost: a controller whose lock is gone does nothing more.
func TestLockLost(t *testing.T) {
	pg := dbostest.Shared(t)
	cfg := testConfig(pg.URL())
	cfg.Watch = 50 * time.Millisecond
	s, err := Start(t.Context(), cfg, "lost", nil)
	if err != nil {
		t.Fatal(err)
	}
	_, err = play(t.Context(), s, "lost", func(ctx context.Context, tk *sched.Task) (any, error) {
		pg.SQL(t, "SELECT pg_terminate_backend(pid) FROM pg_locks WHERE locktype = 'advisory' AND ((classid::bigint << 32) | objid::bigint) = "+strconv.FormatInt(lockKey("lost"), 10))
		<-ctx.Done()
		return tk.Op(ctx, sched.Call{Op: "t.late"}, func(context.Context) (any, error) { t.Error("it ran"); return nil, nil })
	})
	if err == nil || !strings.Contains(err.Error(), "lost the lock on the run") {
		t.Fatalf("err = %v", err)
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
}

// TestTampered: whatever is changed in the database, nothing starts on it.
func TestTampered(t *testing.T) {
	pg := dbostest.Shared(t)
	const steps, runs = "sidera.operation_outputs", "sidera.workflow_input"
	for i, change := range []string{
		"UPDATE " + steps + " SET output = overlay(output placing 'AAAA' from 12) WHERE workflow_uuid = '%s' AND function_id = 0",
		// the two results, exchanged
		"UPDATE " + steps + " a SET output = b.output FROM " + steps + " b WHERE a.workflow_uuid = '%[1]s' AND b.workflow_uuid = '%[1]s' AND a.function_id = 1 - b.function_id",
		// a result of another run
		"UPDATE " + steps + " a SET output = b.output FROM " + steps + " b WHERE a.workflow_uuid = '%s' AND b.workflow_uuid = 'donor' AND a.function_id = b.function_id AND a.function_id = 0",
		"UPDATE " + steps + " SET function_name = 't.else' WHERE workflow_uuid = '%s' AND function_id = 1",
		"DELETE FROM " + steps + " WHERE workflow_uuid = '%s' AND function_id = 0",
		"UPDATE " + runs + " a SET inputs = b.inputs FROM " + runs + " b WHERE a.workflow_uuid = '%s' AND b.workflow_uuid = 'donor'",
	} {
		if i == 0 {
			interrupted(t, pg.URL(), "donor")
		}
		id := fmt.Sprintf("tampered-%d", i)
		interrupted(t, pg.URL(), id)
		if out := pg.SQL(t, strings.ReplaceAll(strings.ReplaceAll(change, "%[1]s", id), "%s", id)); strings.HasSuffix(out, " 0") {
			t.Fatalf("%s: %s", change, out)
		}
		if _, _, err := Resume(t.Context(), testConfig(pg.URL()), id, false); err == nil || !strings.Contains(err.Error(), errSeal.Error()) && !strings.Contains(err.Error(), "is missing") {
			t.Errorf("%s: err = %v", change, err)
		}
	}
	other := testConfig(pg.URL())
	other.Key = bytes.Repeat([]byte{8}, KeySize)
	if _, _, err := Resume(t.Context(), other, "donor", false); !errors.Is(err, errSeal) {
		t.Errorf("another key: %v", err)
	}
	if got := pg.SQL(t, "SELECT count(*) FROM "+steps+" WHERE output LIKE '%result%' OR output LIKE '%"+"cmVzdWx0"+"%'"); got != "0" {
		t.Errorf("%s results are readable in the database", got)
	}
}

// TestDatabaseGone: a run whose records have nowhere to go stops, and is
// resumed when the database is back.
func TestDatabaseGone(t *testing.T) {
	dbostest.Shared(t) // skips
	pg, msg := dbostest.Start()
	if msg != "" {
		t.Fatal(msg)
	}
	defer pg.Remove()
	cfg := testConfig(pg.URL())
	cfg.Grace, cfg.Watch = 2*time.Second, time.Hour
	s, err := Start(t.Context(), cfg, "gone", nil)
	if err != nil {
		t.Fatal(err)
	}
	pause := func(verb string) {
		if out, err := exec.Command("docker", verb, pg.ID).CombinedOutput(); err != nil {
			t.Fatalf("docker %s: %v %s", verb, err, out)
		}
	}
	body := func(cut bool, did *[]string) sched.Func {
		return func(ctx context.Context, tk *sched.Task) (any, error) {
			for _, name := range []string{"t.one", "t.two", "t.three"} {
				if _, err := tk.Op(ctx, sched.Call{Op: name, Codec: raw{}}, func(context.Context) (any, error) {
					*did = append(*did, name)
					if cut && name == "t.two" {
						pause("pause")
					}
					return []byte{}, nil
				}); err != nil {
					return nil, err
				}
			}
			return nil, nil
		}
	}
	var before, after []string
	if _, err := play(t.Context(), s, "gone", body(true, &before)); err == nil || !strings.Contains(err.Error(), "cannot record t.two of task main: no answer within 2s") {
		t.Fatalf("err = %v", err)
	}
	pause("unpause")
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	s, _, err = Resume(t.Context(), cfg, "gone", false)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := play(t.Context(), s, "gone", body(false, &after)); err != nil {
		t.Fatal(err)
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(before, []string{"t.one", "t.two"}) || !slices.Contains(after, "t.three") || slices.Contains(after, "t.one") {
		t.Fatalf("done before %v, after %v", before, after)
	}
}

// ended runs a course of one step to its end.
func ended(t *testing.T, cfg Config, id string) {
	t.Helper()
	s, err := Start(t.Context(), cfg, id, nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := play(t.Context(), s, id, func(ctx context.Context, tk *sched.Task) (any, error) {
		return tk.Op(ctx, sched.Call{Op: "t.one"}, func(context.Context) (any, error) { return nil, nil })
	}); err != nil {
		t.Fatal(err)
	}
	if s.Interrupted() {
		t.Error("a run that ended counts as interrupted")
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
}

// TestRuns: the runs of the database are listed, discarded and removed when
// they are old, and nothing is left of them.
func TestRuns(t *testing.T) {
	pg := dbostest.Shared(t)
	cfg := testConfig(pg.URL())
	cfg.Schema = "runs" // of this test only
	if _, err := List(t.Context(), cfg); err == nil {
		t.Error("a database without tables was read")
	}
	if n, err := Clean(t.Context(), cfg, time.Now(), nil); n != 0 || err != nil {
		t.Errorf("clean without tables: %d, %v", n, err)
	}
	ended(t, cfg, "run-1")
	s, err := Start(t.Context(), cfg, "run-2", nil)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	_, _ = play(ctx, s, "run-2", func(ctx context.Context, tk *sched.Task) (any, error) {
		_, err := tk.Op(ctx, sched.Call{Op: "t.one"}, func(context.Context) (any, error) { return nil, nil })
		cancel()
		return nil, err
	})
	if !s.Interrupted() {
		t.Error("a run that was cancelled counts as ended")
	}
	if err := Discard(t.Context(), cfg, "run-2"); !errors.Is(err, ErrBusy) {
		t.Errorf("discard a run at work: %v", err)
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	list := func() string {
		t.Helper()
		runs, err := List(t.Context(), cfg)
		if err != nil {
			t.Fatal(err)
		}
		var b strings.Builder
		for _, r := range runs {
			fmt.Fprintf(&b, "%s %v %q;", r.RunID, r.Ended, r.Last)
		}
		return b.String()
	}
	if got := list(); got != `run-1 true "";run-2 false "t.one";` {
		t.Errorf("list: %s", got)
	}
	cfg.Keep = time.Nanosecond
	ended(t, cfg, "run-3") // removes run-1 first
	if got := list(); got != `run-2 false "t.one";run-3 true "";` {
		t.Errorf("after the purge: %s", got)
	}
	// a server knows itself which runs are over
	ended(t, cfg, "run-4") // removes run-3 first
	var asked []string
	over := func(_ context.Context, ids []string) ([]string, error) {
		asked = append(asked, ids...)
		return []string{"run-4"}, nil
	}
	if n, err := Clean(t.Context(), cfg, time.Now().Add(-time.Hour), over); n != 0 || err != nil || len(asked) != 0 {
		t.Errorf("young runs: %d, %v, asked about %v", n, err, asked)
	}
	if n, err := Clean(t.Context(), cfg, time.Now().Add(time.Hour), over); n != 1 || err != nil || !slices.Contains(asked, "run-2") {
		t.Errorf("clean: %d, %v, asked about %v", n, err, asked)
	}
	if got := list(); got != `run-2 false "t.one";` {
		t.Errorf("after Clean: %s", got)
	}
	broken := errors.New("no answer")
	if _, err := Clean(t.Context(), cfg, time.Now().Add(time.Hour), func(context.Context, []string) ([]string, error) { return nil, broken }); !errors.Is(err, broken) {
		t.Errorf("clean without an answer: %v", err)
	}
	if err := Discard(t.Context(), cfg, "run-2"); err != nil {
		t.Fatal(err)
	}
	if err := Discard(t.Context(), cfg, "run-2"); !errors.Is(err, ErrUnknownRun) {
		t.Errorf("discard again: %v", err)
	}
	for _, table := range []string{"workflow_status", "operation_outputs", "workflow_input", "workflow_output"} {
		if n := pg.SQL(t, "SELECT count(*) FROM runs."+table); n != "0" {
			t.Errorf("%s rows left in %s", n, table)
		}
	}
	if n := pg.SQL(t, "SELECT count(*) FROM runs.application_versions WHERE version_name LIKE 'run-%'"); n != "0" {
		t.Errorf("%s versions left", n)
	}
}

func TestMain(m *testing.M) {
	if os.Getenv(crashEnv) != "" {
		os.Exit(crashMain())
	}
	code := m.Run()
	dbostest.Remove()
	os.Exit(code)
}
