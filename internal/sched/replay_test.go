package sched

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/dihedron/sidera/internal/durability/durabilitytest"
)

// TestReplay stops generated programs, with failure policies that stop tasks
// at any moment, after every few recorded steps and resumes them. However the
// timing changes, a resumed run finds its records where it left them, and a
// run that ended ends the same way again without doing anything.
func TestReplay(t *testing.T) {
	seeds := 25
	if testing.Short() {
		seeds = 10
	}
	resumed, stopped := 0, 0
	for seed := range uint64(seeds) {
		for _, strict := range []bool{false, true} {
			tape := durabilitytest.New(1 + int(seed)%7)
			var (
				in  *interp
				err error
			)
			for {
				in, err = runOn(t, seed, strict, tape)
				if !errors.Is(err, durabilitytest.ErrCut) {
					break
				}
				if n, _ := tape.Counts(); n == 0 {
					t.Fatalf("seed %d: no progress", seed)
				}
				resumed++
			}
			want := seen(in.outcomes())
			again, err2 := runOn(t, seed, strict, tape)
			if n, _ := tape.Counts(); n != 0 {
				t.Fatalf("seed %d, strict %v: the replay did %d steps again", seed, strict, n)
			}
			if got := seen(again.outcomes()); !slices.Equal(got, want) || text(err) != text(err2) {
				t.Fatalf("seed %d, strict %v: ended\n%s\n%v\nand replayed\n%s\n%v", seed, strict,
					strings.Join(want, "\n"), err, strings.Join(got, "\n"), err2)
			}
			for _, o := range want {
				if strings.HasSuffix(o, "=cancelled") {
					stopped++
				}
			}
		}
	}
	if resumed < seeds || stopped == 0 {
		t.Fatalf("weak programs: %d resumes, %d tasks stopped", resumed, stopped)
	}
	t.Logf("%d resumes, %d tasks stopped by a policy", resumed, stopped)
}

// seen drops the tasks below one that a policy stopped. A replay may look one
// fan-out further there, and start nothing: the course never sees it.
func seen(outcomes []string) []string {
	var stopped []string
	for _, o := range outcomes {
		if id, ok := strings.CutSuffix(o, "=cancelled"); ok {
			stopped = append(stopped, id+"/")
		}
	}
	return slices.DeleteFunc(outcomes, func(o string) bool {
		return slices.ContainsFunc(stopped, func(id string) bool { return strings.HasPrefix(o, id) })
	})
}

func text(err error) string {
	if err == nil {
		return ""
	}
	return err.Error()
}

// TestRecordedErrors: what a course can tell of an error survives a record.
func TestRecordedErrors(t *testing.T) {
	op := &OpError{Kind: "unreachable", Host: "web", Op: "a.b", Message: "no route"}
	for name, in := range map[string]error{
		"operation": errors.Join(op),
		"stopped":   errors.Join(ErrStopped),
		"timeout":   &TimeoutError{TaskID: "main", Host: "web", Op: "a.b", After: time.Minute, Err: op},
		"plain":     errBoom,
	} {
		b, err := encodeOutcome(nil, nil, in)
		if err != nil {
			t.Fatal(err)
		}
		_, out, err := decodeOutcome(nil, b)
		if err != nil {
			t.Fatal(err)
		}
		if out.Error() != in.Error() || errors.Is(out, ErrStopped) != errors.Is(in, ErrStopped) {
			t.Errorf("%s: %v became %v", name, in, out)
		}
		var a, z *OpError
		if errors.As(in, &a) != errors.As(out, &z) || a != nil && *a != *z {
			t.Errorf("%s: %+v became %+v", name, a, z)
		}
		var ta, tz *TimeoutError
		if errors.As(in, &ta) != errors.As(out, &tz) || ta != nil && ta.After != tz.After {
			t.Errorf("%s: %+v became %+v", name, ta, tz)
		}
	}
	if _, _, err := decodeOutcome(nil, []byte("{")); err == nil {
		t.Error("a broken record was accepted")
	}
}

// TestSleepIsRecorded: a resumed run does not wait again.
func TestSleepIsRecorded(t *testing.T) {
	tape, waits := durabilitytest.New(0), 0
	o := Options{Durability: tape, Sleep: func(context.Context, time.Duration) error { waits++; return nil }}
	for range 2 {
		if _, err := run(t, o, func(ctx context.Context, tk *Task) (any, error) { return nil, tk.Sleep(ctx, time.Hour) }); err != nil {
			t.Fatal(err)
		}
	}
	if waits != 1 {
		t.Fatalf("waited %d times", waits)
	}
}
