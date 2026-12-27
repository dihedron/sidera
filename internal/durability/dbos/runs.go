package dbos

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"runtime/debug"
	"strings"
	"time"

	sdk "github.com/dbos-inc/dbos-transact-golang/dbos"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

// RunInfo is what the database shows of a run without its key.
type RunInfo struct {
	RunID   string
	Started time.Time
	Ended   bool   // it ended; if not, it can be resumed
	Last    string // the last step recorded of its main task, if it did not end
}

// List lists the runs in the database, oldest first.
func List(ctx context.Context, cfg Config) ([]RunInfo, error) {
	c, done, err := reader(ctx, cfg)
	if err != nil {
		return nil, err
	}
	defer done()
	ws, err := sdk.ListWorkflows(c, sdk.WithFilterName(runName), sdk.WithFilterLoadInput(false), sdk.WithFilterLoadOutput(false))
	if err != nil {
		return nil, fmt.Errorf("state: %w", err)
	}
	out := make([]RunInfo, 0, len(ws))
	for _, w := range ws {
		r := RunInfo{RunID: w.ID, Started: w.CreatedAt}
		steps, err := sdk.GetWorkflowSteps(c, w.ID, sdk.WithStepsLoadOutput(false))
		if err != nil {
			return nil, fmt.Errorf("state: %w", err)
		}
		if n := len(steps); n > 0 {
			r.Last = strings.TrimSuffix(steps[n-1].StepName, startSuffix)
			if r.Ended = r.Last == endStep; r.Ended {
				r.Last = ""
			}
		}
		out = append(out, r)
	}
	return out, nil
}

// reader opens the database to look at it only.
func reader(ctx context.Context, cfg Config) (sdk.Context, func(), error) {
	pc, err := poolConfig(cfg.URL, cfg.Password)
	if err != nil {
		return nil, nil, err
	}
	pool, err := pgxpool.NewWithConfig(ctx, pc)
	if err != nil {
		return nil, nil, fmt.Errorf("state: %w", err)
	}
	cfg.NoMigrate = true
	c, err := newContext(ctx, cfg.filled(), pool, "reader")
	if err != nil {
		pool.Close()
		return nil, nil, err
	}
	return c, func() { _ = sdk.Shutdown(c, time.Second); pool.Close() }, nil
}

// Discard removes what the database holds of a run.
func Discard(ctx context.Context, cfg Config, runID string) error {
	cfg.NoMigrate = true
	s, err := connect(ctx, cfg.filled(), runID)
	if err != nil {
		return err
	}
	n, err := s.remove(runID)
	if err == nil && n == 0 {
		err = fmt.Errorf("run %s: %w", runID, ErrUnknownRun)
	}
	return errors.Join(err, s.Close())
}

// remove deletes the workflows of a run, their records and its version.
func (s *Store) remove(runID string) (int, error) {
	ws, err := sdk.ListWorkflows(s.root, sdk.WithFilterAppVersion(runID), sdk.WithFilterLoadInput(false), sdk.WithFilterLoadOutput(false))
	if err != nil {
		return 0, fmt.Errorf("state: %w", err)
	}
	ids := make([]string, len(ws))
	for i, w := range ws {
		ids[i] = w.ID
	}
	if len(ids) > 0 {
		if err := sdk.DeleteWorkflows(s.root, ids); err != nil {
			return 0, fmt.Errorf("state: %w", err)
		}
	}
	versions := pgx.Identifier{s.cfg.Schema, "application_versions"}.Sanitize()
	if _, err := s.pool.Exec(s.root, "DELETE FROM "+versions+" WHERE version_name = $1", runID); err != nil { //nolint:gosec // the name is quoted
		return 0, fmt.Errorf("state: %w", err)
	}
	return len(ids), nil
}

// purge removes the runs that ended longer than keep ago. Those that can be
// resumed stay.
func (s *Store) purge(keep time.Duration) {
	ws, err := sdk.ListWorkflows(s.root, sdk.WithFilterName(runName), sdk.WithFilterStatus(sdk.WorkflowStatusSuccess),
		sdk.WithFilterCompletedBefore(time.Now().Add(-keep)), sdk.WithFilterLoadInput(false), sdk.WithFilterLoadOutput(false))
	for i := 0; err == nil && i < len(ws); i++ {
		_, err = s.remove(ws[i].ID)
	}
	if err != nil {
		s.cfg.Log.Warn("cannot remove old runs from the database", slog.Any("err", err))
	}
}

// Version is the version of DBOS in this binary: another one may recover
// runs in another way.
func Version() string {
	info, ok := debug.ReadBuildInfo()
	if !ok {
		return ""
	}
	for _, d := range info.Deps {
		if d.Path == "github.com/dbos-inc/dbos-transact-golang" {
			return d.Version
		}
	}
	return ""
}
