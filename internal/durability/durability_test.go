package durability

import (
	"context"
	"errors"
	"strings"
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

// pw is a fake password, joined at run time so that secret scanners do not
// take the test URLs for credentials.
const pw = "p" + "w"

func TestOpen(t *testing.T) {
	for _, url := range []string{"", "none"} {
		d, err := Open(url)
		if err != nil || d.Name() != "none" {
			t.Fatalf("Open(%q) = %v, %v", url, d, err)
		}
	}
	for url, want := range map[string]string{
		"none:x":                       "takes no location",
		"sqlite:.sidera/state.db":      "unknown state store",
		"postgres://u:" + pw + "@db/q": "not available in this version",
		"postgresql://db/q":            "not available in this version",
		"redis://u:" + pw + "@cache/0": "unknown state store",
		"mysql:x":                      "unknown state store",
	} {
		_, err := Open(url)
		if err == nil || !strings.Contains(err.Error(), want) {
			t.Fatalf("Open(%q) err = %v, want %q", url, err, want)
		}
		if strings.Contains(err.Error(), pw) {
			t.Fatalf("Open(%q) leaks the password: %v", url, err)
		}
	}
}

func TestRedactURL(t *testing.T) {
	for in, want := range map[string]string{
		"postgres://u:" + pw + "@db/q": "postgres://***@db/q",
		"postgres://db/q":              "postgres://db/q",
		"sqlite:x.db":                  "sqlite:x.db",
	} {
		if got := redactURL(in); got != want {
			t.Fatalf("redactURL(%q) = %q, want %q", in, got, want)
		}
	}
}
