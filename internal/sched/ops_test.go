package sched

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/dihedron/sidera/internal/durability"
	"github.com/dihedron/sidera/internal/event"
	"github.com/dihedron/sidera/internal/fleet"
)

func TestSerialBatches(t *testing.T) {
	hs := hosts(t, 7)
	var mu sync.Mutex
	var order [][]string
	batch := -1
	var pauses []time.Duration
	sleepFn := func(_ context.Context, d time.Duration) error {
		pauses = append(pauses, d)
		mu.Lock()
		batch++
		order = append(order, nil)
		mu.Unlock()
		return nil
	}
	var f Fanout
	_, err := run(t, Options{Sleep: sleepFn}, func(ctx context.Context, tk *Task) (any, error) {
		var err error
		f, err = tk.Serial(ctx, "s:1", hs, func(_ context.Context, _ *Task, h *fleet.Host) (any, error) {
			mu.Lock()
			if batch < 0 {
				batch, order = 0, [][]string{nil}
			}
			order[batch] = append(order[batch], h.Name)
			mu.Unlock()
			return h.Name, nil
		}, SerialPolicy{Batch: []fleet.Size{{Count: 1}, {Percent: 50}}, Pause: time.Second})
		return nil, err
	})
	if err != nil {
		t.Fatal(err)
	}
	for _, b := range order {
		slices.Sort(b)
	}
	got := fmt.Sprint(order)
	if got != "[[h00] [h01 h02 h03 h04] [h05 h06]]" {
		t.Fatalf("batches %s", got)
	}
	if len(pauses) != 2 || pauses[0] != time.Second {
		t.Fatalf("pauses %v", pauses)
	}
	if v := f.Values(); len(v) != 7 || v[6] != "h06" {
		t.Fatalf("values %v", v)
	}
}

func TestSerialMaxFailStopsExactly(t *testing.T) {
	hs := hosts(t, 10)
	failOn := func(bad ...string) Body {
		return func(_ context.Context, _ *Task, h *fleet.Host) (any, error) {
			if slices.Contains(bad, h.Name) {
				return nil, errBoom
			}
			return nil, nil
		}
	}
	for _, tc := range []struct {
		name   string
		body   Body
		policy SerialPolicy
		states string
		batch  int
	}{
		{"canary fails", failOn("h00"), SerialPolicy{Batch: []fleet.Size{{Count: 1}, {Count: 3}}}, "fsssssssss", 1},
		{"second batch", failOn("h02"), SerialPolicy{Batch: []fleet.Size{{Count: 1}, {Count: 3}}}, "oofossssss", 2},
		// A count of 1 allows one per batch and one in all: the second batch's
		// single failure is the second in all.
		{"cumulative", failOn("h01", "h06"), SerialPolicy{Batch: []fleet.Size{{Count: 5}}, MaxFail: Threshold{Count: 1}}, "ofoooofooo", 2},
		// 20% of a batch of 5 is 1: two in one batch stop it.
		{"per batch", failOn("h05", "h06"), SerialPolicy{Batch: []fleet.Size{{Count: 5}}, MaxFail: Threshold{Percent: 20}}, "oooooffooo", 2},
		{"within", failOn("h01", "h06"), SerialPolicy{Batch: []fleet.Size{{Count: 5}}, MaxFail: Threshold{Percent: 20}}, "ofoooofooo", -1},
	} {
		var f Fanout
		_, err := run(t, Options{}, func(ctx context.Context, tk *Task) (any, error) {
			var err error
			f, err = tk.Serial(ctx, "s:1", hs, tc.body, tc.policy)
			return nil, err
		})
		if got := states(f); got != tc.states {
			t.Fatalf("%s: states %s, want %s", tc.name, got, tc.states)
		}
		var fe *FailError
		if (tc.batch >= 0) != errors.As(err, &fe) {
			t.Fatalf("%s: err %v", tc.name, err)
		}
		if tc.batch > 0 && fe.Batch != tc.batch {
			t.Fatalf("%s: batch %d, want %d", tc.name, fe.Batch, tc.batch)
		}
	}
}

func TestSerialPauseCancelled(t *testing.T) {
	hs := hosts(t, 3)
	ctx, cancel := context.WithCancel(context.Background())
	var f Fanout
	s := newSched(t, Options{})
	_, err := s.Run(ctx, durability.RunSpec{}, func(ctx context.Context, tk *Task) (any, error) {
		var err error
		f, err = tk.Serial(ctx, "s:1", hs, func(context.Context, *Task, *fleet.Host) (any, error) {
			cancel()
			return nil, nil
		}, SerialPolicy{Batch: []fleet.Size{{Count: 1}}, Pause: time.Hour})
		return nil, err
	})
	if !errors.Is(err, context.Canceled) || !strings.Contains(err.Error(), "pause before batch 2") {
		t.Fatalf("err = %v", err)
	}
	if got := states(f); got != "oss" {
		t.Fatalf("states %s", got)
	}
}

func TestCancelledBeforeStart(t *testing.T) {
	hs := hosts(t, 3)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	called := false
	body := func(context.Context, *Task, *fleet.Host) (any, error) { called = true; return nil, nil }
	s := newSched(t, Options{})
	_, err := s.Run(ctx, durability.RunSpec{}, func(ctx context.Context, tk *Task) (any, error) {
		f, err := tk.Parallel(ctx, "p:1", hs, body, Policy{Limit: 1})
		if !errors.Is(err, context.Canceled) || states(f) != "sss" {
			return nil, fmt.Errorf("parallel: %v, %s", err, states(f))
		}
		f, err = tk.Parallel(ctx, "p:2", hs, body, Policy{})
		if !errors.Is(err, context.Canceled) || states(f) != "sss" {
			return nil, fmt.Errorf("parallel: %v, %s", err, states(f))
		}
		f, err = tk.Serial(ctx, "s:1", hs, body, SerialPolicy{})
		if !errors.Is(err, context.Canceled) || states(f) != "sss" {
			return nil, fmt.Errorf("serial: %v, %s", err, states(f))
		}
		_, err = tk.Op(ctx, Call{Op: "x.y"}, func(context.Context) (any, error) { called = true; return nil, nil })
		if !errors.Is(err, context.Canceled) || !strings.Contains(err.Error(), "task main: host -: x.y: not started") {
			return nil, fmt.Errorf("op: %v", err)
		}
		return nil, nil
	})
	if err != nil || called {
		t.Fatalf("err %v, called %v", err, called)
	}
}

func TestSerialCancelledInLastBatch(t *testing.T) {
	hs := hosts(t, 2)
	ctx, cancel := context.WithCancel(context.Background())
	s := newSched(t, Options{})
	_, err := s.Run(ctx, durability.RunSpec{}, func(ctx context.Context, tk *Task) (any, error) {
		return tk.Serial(ctx, "s:1", hs, func(context.Context, *Task, *fleet.Host) (any, error) {
			cancel()
			return nil, nil
		}, SerialPolicy{})
	})
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("err = %v", err)
	}
}

func TestOpOutsideRun(t *testing.T) {
	s := newSched(t, Options{})
	tk := s.newTask(MainTask, "")
	if _, err := tk.Op(context.Background(), Call{Op: "x.y"}, nil); err == nil || !strings.Contains(err.Error(), "outside a run") {
		t.Fatalf("err = %v", err)
	}
}

func TestOpTimeout(t *testing.T) {
	h := hosts(t, 1).Hosts()[0]
	_, err := run(t, Options{OpTimeout: time.Hour}, func(ctx context.Context, tk *Task) (any, error) {
		return tk.Op(ctx, Call{Host: h, Op: "pkg.install", Timeout: 10 * time.Millisecond}, func(c context.Context) (any, error) {
			<-c.Done()
			return nil, c.Err()
		})
	})
	var te *TimeoutError
	if !errors.As(err, &te) || !te.StateUnknown() || te.Kind() != "timeout" || te.After != 10*time.Millisecond {
		t.Fatalf("err = %#v", err)
	}
	if !errors.Is(err, context.DeadlineExceeded) || err.Error() != "task main: host h00: pkg.install: timed out after 10ms; the host's state is unknown" {
		t.Fatalf("err = %v", err)
	}
	// The default deadline applies when the call sets none.
	_, err = run(t, Options{OpTimeout: 10 * time.Millisecond}, func(ctx context.Context, tk *Task) (any, error) {
		return tk.Op(ctx, Call{Op: "x.y"}, func(c context.Context) (any, error) { <-c.Done(); return nil, c.Err() })
	})
	if !errors.As(err, &te) {
		t.Fatalf("default deadline: err = %v", err)
	}
}

func TestRunTimeoutCutsOps(t *testing.T) {
	_, err := run(t, Options{RunTimeout: 10 * time.Millisecond}, func(ctx context.Context, tk *Task) (any, error) {
		return tk.Op(ctx, Call{Op: "x.y"}, func(c context.Context) (any, error) { <-c.Done(); return nil, context.Cause(c) })
	})
	var te *TimeoutError
	if !errors.Is(err, context.DeadlineExceeded) || errors.As(err, &te) {
		t.Fatalf("err = %v", err)
	}
}

func TestOpError(t *testing.T) {
	h := hosts(t, 1).Hosts()[0]
	_, err := run(t, Options{}, func(ctx context.Context, tk *Task) (any, error) {
		return tk.Op(ctx, Call{Host: h, Op: "x.y"}, func(context.Context) (any, error) { return nil, errBoom })
	})
	if !errors.Is(err, errBoom) || err.Error() != "task main: host h00: x.y: boom" {
		t.Fatalf("err = %v", err)
	}
}

func TestHostLock(t *testing.T) {
	h := hosts(t, 1).Hosts()[0]
	for _, shared := range []bool{false, true} {
		var active atomic.Int32
		var once sync.Once
		together := make(chan struct{}) // closed: two were at work at once
		op := func(context.Context) (any, error) {
			if active.Add(1) > 1 {
				once.Do(func() { close(together) })
			}
			wait := 5 * time.Millisecond
			if shared { // a busy machine may start the next one late
				wait = 20 * time.Second
			}
			select {
			case <-together:
			case <-time.After(wait):
			}
			active.Add(-1)
			return nil, nil
		}
		_, err := run(t, Options{}, func(ctx context.Context, tk *Task) (any, error) {
			var fs []*Future
			for range 4 {
				f, err := tk.Spawn(ctx, "a:1", func(ctx context.Context, tk *Task) (any, error) {
					return tk.Op(ctx, Call{Host: h, Op: "x.y", Shared: shared}, op)
				})
				if err != nil {
					return nil, err
				}
				fs = append(fs, f)
			}
			_, err := tk.Join(fs, Threshold{})
			return nil, err
		})
		if err != nil {
			t.Fatal(err)
		}
		select {
		case <-together:
			if !shared {
				t.Fatal("two calls that want the host alone overlap")
			}
		default:
			if shared {
				t.Fatal("calls that share the host wait for each other")
			}
		}
	}
}

func TestHostLockWaitCancelled(t *testing.T) {
	h := hosts(t, 1).Hosts()[0]
	held := make(chan struct{})
	_, err := run(t, Options{}, func(ctx context.Context, tk *Task) (any, error) {
		f, err := tk.Spawn(ctx, "a:1", func(ctx context.Context, tk *Task) (any, error) {
			return tk.Op(ctx, Call{Host: h, Op: "x.hold"}, func(context.Context) (any, error) {
				close(held)
				time.Sleep(50 * time.Millisecond)
				return nil, nil
			})
		})
		if err != nil {
			return nil, err
		}
		<-held
		c, cancel := context.WithTimeout(ctx, 5*time.Millisecond)
		defer cancel()
		_, err = tk.Op(c, Call{Host: h, Op: "x.wait"}, nil)
		if !errors.Is(err, context.DeadlineExceeded) || !strings.Contains(err.Error(), "x.wait: not started") {
			return nil, fmt.Errorf("waiting op: %v", err)
		}
		_, err = tk.Join([]*Future{f}, Threshold{})
		return nil, err
	})
	if err != nil {
		t.Fatal(err)
	}
}

func TestForksWaitCancelled(t *testing.T) {
	held := make(chan struct{})
	_, err := run(t, Options{Forks: 1}, func(ctx context.Context, tk *Task) (any, error) {
		f, err := tk.Spawn(ctx, "a:1", func(ctx context.Context, tk *Task) (any, error) {
			return tk.Op(ctx, Call{Op: "x.hold"}, func(context.Context) (any, error) {
				close(held)
				time.Sleep(50 * time.Millisecond)
				return nil, nil
			})
		})
		if err != nil {
			return nil, err
		}
		<-held
		c, cancel := context.WithTimeout(ctx, 5*time.Millisecond)
		defer cancel()
		if _, err := tk.Op(c, Call{Op: "x.wait"}, nil); !errors.Is(err, context.DeadlineExceeded) {
			return nil, fmt.Errorf("waiting op: %v", err)
		}
		_, err = tk.Join([]*Future{f}, Threshold{})
		return nil, err
	})
	if err != nil {
		t.Fatal(err)
	}
}

func TestSpawnJoin(t *testing.T) {
	_, err := run(t, Options{}, func(ctx context.Context, tk *Task) (any, error) {
		var fs []*Future
		for i := range 3 {
			f, err := tk.Spawn(ctx, "a:1", func(context.Context, *Task) (any, error) {
				time.Sleep(time.Duration(3-i) * time.Millisecond)
				if i == 1 {
					return nil, errBoom
				}
				return i, nil
			})
			if err != nil {
				return nil, err
			}
			fs = append(fs, f)
		}
		if fs[2].ID() != "main/spawn@a:1#3" {
			return nil, fmt.Errorf("ID %s", fs[2].ID())
		}
		out, err := tk.Join(fs, Threshold{Count: 1})
		if err != nil {
			return nil, err
		}
		if out[0].Value != 0 || out[1].OK() || !errors.Is(out[1].Err, errBoom) || out[2].Value != 2 {
			return nil, fmt.Errorf("outcomes %+v", out)
		}
		// Joining again returns the same; without the allowance, it fails.
		_, err = tk.Join(fs, Threshold{})
		var fe *FailError
		if !errors.As(err, &fe) || fe.TaskID != "main/join" || !errors.Is(err, errBoom) {
			return nil, fmt.Errorf("join without allowance: %v", err)
		}
		if _, err := tk.Join([]*Future{nil}, Threshold{}); err == nil {
			return nil, errors.New("nil future joined")
		}
		return nil, nil
	})
	if err != nil {
		t.Fatal(err)
	}
}

func TestJoinForeignFuture(t *testing.T) {
	_, err := run(t, Options{}, func(ctx context.Context, tk *Task) (any, error) {
		inner := make(chan *Future, 1)
		f, err := tk.Spawn(ctx, "a:1", func(ctx context.Context, child *Task) (any, error) {
			g, err := child.Spawn(ctx, "b:1", func(context.Context, *Task) (any, error) { return nil, nil })
			if err != nil {
				return nil, err
			}
			inner <- g
			_, err = child.Join([]*Future{g}, Threshold{})
			return nil, err
		})
		if err != nil {
			return nil, err
		}
		if _, err := tk.Join([]*Future{<-inner}, Threshold{}); err == nil || !strings.Contains(err.Error(), "belongs to task main/spawn@a:1#1") {
			return nil, fmt.Errorf("foreign join: %v", err)
		}
		_, err = tk.Join([]*Future{f}, Threshold{})
		return nil, err
	})
	if err != nil {
		t.Fatal(err)
	}
}

func TestUnjoinedFuture(t *testing.T) {
	var done atomic.Bool
	_, err := run(t, Options{}, func(ctx context.Context, tk *Task) (any, error) {
		_, err := tk.Spawn(ctx, "a:1", func(context.Context, *Task) (any, error) {
			time.Sleep(10 * time.Millisecond)
			done.Store(true)
			return nil, nil
		})
		return nil, err
	})
	if err == nil || err.Error() != "task main: future main/spawn@a:1#1 was never joined" {
		t.Fatalf("err = %v", err)
	}
	if !done.Load() {
		t.Fatal("main ended before its child")
	}
}

func TestPanicBecomesError(t *testing.T) {
	hs := hosts(t, 2)
	_, err := run(t, Options{}, func(ctx context.Context, tk *Task) (any, error) {
		return tk.Parallel(ctx, "p:1", hs, func(_ context.Context, _ *Task, h *fleet.Host) (any, error) {
			if h.Name == "h01" {
				panic("bad")
			}
			return nil, nil
		}, Policy{})
	})
	if err == nil || !strings.Contains(err.Error(), "task main/parallel@p:1/h01: internal error: bad") {
		t.Fatalf("err = %v", err)
	}
}

// recorder is a Durability that records what goes through it.
type recorder struct {
	mu    sync.Mutex
	runs  []string
	tasks []string
	steps []string
}

func (r *recorder) Run(ctx context.Context, run durability.RunSpec, main func(context.Context) (durability.Value, error)) (durability.Value, error) {
	r.mu.Lock()
	r.runs = append(r.runs, run.RunID)
	r.mu.Unlock()
	return main(ctx)
}

func (r *recorder) Task(ctx context.Context, id string, body func(context.Context) (durability.Value, error)) (durability.Value, error) {
	r.mu.Lock()
	r.tasks = append(r.tasks, id)
	r.mu.Unlock()
	return body(ctx)
}

func (r *recorder) Step(ctx context.Context, s durability.StepSpec, call func(context.Context) (durability.Result, error)) (durability.Result, error) {
	r.mu.Lock()
	r.steps = append(r.steps, s.Key.String())
	r.mu.Unlock()
	return call(ctx)
}

func (r *recorder) Begin(durability.StepSpec) error { return nil }

func (r *recorder) State(durability.StepKey) durability.StepState { return durability.StepNew }

func (r *recorder) Name() string { return "recorder" }

func TestDurabilityCalls(t *testing.T) {
	hs := hosts(t, 2)
	rec := &recorder{}
	nop := func(context.Context) (any, error) { return nil, nil }
	_, err := run(t, Options{Durability: rec}, func(ctx context.Context, tk *Task) (any, error) {
		if _, err := tk.Op(ctx, Call{Op: "a.b"}, nop); err != nil {
			return nil, err
		}
		if _, err := tk.Parallel(ctx, "p:1", hs, func(ctx context.Context, tk *Task, h *fleet.Host) (any, error) {
			for range 2 {
				if _, err := tk.Op(ctx, Call{Host: h, Op: "a.b"}, nop); err != nil {
					return nil, err
				}
			}
			return nil, nil
		}, Policy{}); err != nil {
			return nil, err
		}
		f, err := tk.Spawn(ctx, "s:1", func(context.Context, *Task) (any, error) { return nil, nil })
		if err != nil {
			return nil, err
		}
		if _, err := tk.Join([]*Future{f}, Threshold{}); err != nil {
			return nil, err
		}
		return tk.Op(ctx, Call{Op: "a.b"}, nop)
	})
	if err != nil {
		t.Fatal(err)
	}
	slices.Sort(rec.tasks)
	slices.Sort(rec.steps)
	if got := fmt.Sprint(rec.runs, rec.tasks, rec.steps); got != "[r] "+
		"[main/parallel@p:1/h00 main/parallel@p:1/h01 main/spawn@s:1#1] "+
		"[main/parallel@p:1/h00:0 main/parallel@p:1/h00:1 main/parallel@p:1/h01:0 main/parallel@p:1/h01:1 main:0 main:1 main:2 main:3]" {
		t.Fatalf("durability saw %s", got)
	}
}

type events struct {
	mu  sync.Mutex
	got []string
	err error
}

func (e *events) Emit(taskID string, typ event.Type, attrs map[string]any) error {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.got = append(e.got, fmt.Sprintf("%s %s %v", typ, taskID, attrs["status"]))
	return e.err
}

func TestEvents(t *testing.T) {
	hs := hosts(t, 1)
	ev := &events{}
	_, err := run(t, Options{Events: ev}, func(ctx context.Context, tk *Task) (any, error) {
		_, err := tk.Parallel(ctx, "p:1", hs, func(context.Context, *Task, *fleet.Host) (any, error) { return nil, errBoom }, Policy{})
		return nil, err
	})
	if err == nil {
		t.Fatal("no error")
	}
	want := []string{
		"task.start main <nil>",
		"task.start main/parallel@p:1 <nil>",
		"task.start main/parallel@p:1/h00 <nil>",
		"task.end main/parallel@p:1/h00 failed",
		"task.end main/parallel@p:1 failed",
		"task.end main failed",
	}
	if !slices.Equal(ev.got, want) {
		t.Fatalf("events:\n%s", strings.Join(ev.got, "\n"))
	}

	var buf bytes.Buffer
	ev = &events{err: errors.New("sink full")}
	if _, err := run(t, Options{Events: ev, Logger: slog.New(slog.NewTextHandler(&buf, nil))}, func(context.Context, *Task) (any, error) { return nil, nil }); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(buf.String(), "cannot emit event") || !strings.Contains(buf.String(), "sink full") {
		t.Fatalf("log: %s", buf.String())
	}
}

func TestStates(t *testing.T) {
	for s, want := range map[State]string{StateOK: "ok", StateFailed: "failed", StateCancelled: "cancelled", StateSkipped: "skipped"} {
		if s.String() != want {
			t.Fatalf("%d: %s", s, s)
		}
	}
	if (&FailError{TaskID: "t", Batch: 2, Failed: 1, Total: 3}).Error() != "task t: batch 2: 1 of 3 failed, 0 allowed" {
		t.Fatal("FailError message")
	}
}
