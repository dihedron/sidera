package durability

import (
	"context"
	"errors"
	"testing"
)

func TestDirectCallsThrough(t *testing.T) {
	var d Durability = Direct{}
	ctx := context.Background()
	boom := errors.New("boom")

	v, err := d.Run(ctx, RunSpec{RunID: "r"}, func(context.Context) (Value, error) { return 1, nil })
	if v != 1 || err != nil {
		t.Fatalf("Run = %v, %v", v, err)
	}
	if _, err := d.Task(ctx, "main/x", func(context.Context) (Value, error) { return nil, boom }); !errors.Is(err, boom) {
		t.Fatalf("Task err = %v", err)
	}
	calls := 0
	for range 2 {
		r, err := d.Step(ctx, StepSpec{Key: StepKey{"main", 0}}, func(context.Context) (Result, error) { calls++; return "r", nil })
		if r != "r" || err != nil {
			t.Fatalf("Step = %v, %v", r, err)
		}
	}
	if calls != 2 {
		t.Fatalf("direct must call every time, called %d", calls)
	}
	if d.State(StepKey{"main", 0}) != StepNew {
		t.Fatal("direct records nothing")
	}
	if d.Name() != "none" {
		t.Fatalf("Name = %q", d.Name())
	}
}

func TestStepKeyString(t *testing.T) {
	if s := (StepKey{"main/spawn@a.star:3#1", 4}).String(); s != "main/spawn@a.star:3#1:4" {
		t.Fatalf("String = %q", s)
	}
}
