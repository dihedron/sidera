package dbos

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"path/filepath"
	"testing"

	"github.com/jackc/pgx/v5/pgconn"
)

// Only an error about the way to the database is one to try again after.
func TestAway(t *testing.T) {
	code := func(c string) error { return &pgconn.PgError{Code: c} }
	for _, c := range []struct {
		err  error
		away bool
	}{
		{nil, false},
		{errors.New("another"), false},
		{ErrBusy, false},
		{ErrRunExists, false},
		{code("57P01"), true},
		{code("57P03"), true},
		{code("08006"), true},
		{code("25006"), true},
		{code("28P01"), false}, // a wrong password
		{code("42501"), false}, // no right
		{io.ErrUnexpectedEOF, true},
		{&net.OpError{Op: "read", Err: errors.New("reset")}, true},
	} {
		err := c.err
		if err != nil {
			err = fmt.Errorf("state: %w", err)
		}
		if got := away(t.Context(), err); errors.Is(got, ErrAway) != c.away || c.err != nil && !errors.Is(got, c.err) {
			t.Errorf("%v: %v", c.err, got)
		}
	}
	stopped, stop := context.WithCancel(t.Context())
	stop()
	if errors.Is(away(stopped, io.EOF), ErrAway) {
		t.Error("a run that was stopped is tried again")
	}
	cfg := testConfig("postgres:///sidera?host=" + filepath.Join(t.TempDir(), "nothing"))
	if _, err := Start(t.Context(), cfg, "away", nil); !errors.Is(err, ErrAway) {
		t.Errorf("start: %v", err)
	}
	if _, _, err := Resume(t.Context(), cfg, "away", false); !errors.Is(err, ErrAway) {
		t.Errorf("resume: %v", err)
	}
}
