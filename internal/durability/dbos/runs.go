package dbos

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"runtime/debug"
	"slices"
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
	Last    string // the last step that any of its tasks recorded, if it did not end
}

// List lists the runs in the database, oldest first.
func List(ctx context.Context, cfg Config) ([]RunInfo, error) {
	c, pool, err := reader(ctx, cfg)
	if err != nil {
		return nil, err
	}
	defer func() { _ = sdk.Shutdown(c, time.Second); pool.Close() }()
	ws, err := sdk.ListWorkflows(c, sdk.WithFilterName(runName), sdk.WithFilterLoadInput(false), sdk.WithFilterLoadOutput(false))
	if err != nil {
		return nil, fmt.Errorf("state: %w", err)
	}
	cfg = cfg.filled()
	last := "SELECT o.function_name FROM " + cfg.table("operation_outputs") + " o JOIN " + cfg.table("workflow_status") + " w USING (workflow_uuid) WHERE w.application_version = $1 AND o.function_name <> $2 " +
		"ORDER BY o.completed_at_epoch_ms DESC, o.function_id DESC LIMIT 1"
	out := make([]RunInfo, 0, len(ws))
	for _, w := range ws {
		r := RunInfo{RunID: w.ID, Started: w.CreatedAt}
		steps, err := sdk.GetWorkflowSteps(c, w.ID, sdk.WithStepsLoadOutput(false))
		if err != nil {
			return nil, fmt.Errorf("state: %w", err)
		}
		if n := len(steps); n > 0 {
			r.Ended = steps[n-1].StepName == endStep
		}
		if !r.Ended {
			if err := pool.QueryRow(ctx, last, w.ID, endStep).Scan(&r.Last); err != nil && !errors.Is(err, pgx.ErrNoRows) {
				return nil, fmt.Errorf("state: %w", err)
			}
			r.Last = strings.TrimSuffix(r.Last, startSuffix)
		}
		out = append(out, r)
	}
	return out, nil
}

// reader opens the database to look at it only.
func reader(ctx context.Context, cfg Config) (sdk.Context, *pgxpool.Pool, error) {
	pc, err := PoolConfig(cfg.URL, cfg.Password)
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
	return c, pool, nil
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
	if _, err := s.pool.Exec(s.root, "DELETE FROM "+s.cfg.table("application_versions")+" WHERE version_name = $1", runID); err != nil { //nolint:gosec // the name is quoted
		return 0, fmt.Errorf("state: %w", err)
	}
	return len(ids), nil
}

// Clean removes what the database holds of runs that began before a time, and
// tells of how many it did. over says which of some runs ended for good, since
// the caller knows it better than the records: a run whose process was killed,
// and that a person gave up, has no end in them.
func Clean(ctx context.Context, cfg Config, before time.Time, over func(ctx context.Context, runIDs []string) ([]string, error)) (int, error) {
	ids, err := began(ctx, cfg.filled(), before)
	if err != nil || len(ids) == 0 {
		return 0, err
	}
	c, pool, err := reader(ctx, cfg)
	if err != nil {
		return 0, err
	}
	defer func() { _ = sdk.Shutdown(c, time.Second); pool.Close() }()
	s := &Store{cfg: cfg.filled(), pool: pool, root: c}
	n := 0
	for some := range slices.Chunk(ids, 500) {
		gone, err := over(ctx, some)
		if err != nil {
			return n, err
		}
		for _, id := range gone {
			if ctx.Err() != nil {
				return n, ctx.Err()
			}
			if _, err := s.remove(id); err != nil {
				return n, fmt.Errorf("run %s: %w", id, err)
			}
			n++
		}
	}
	return n, nil
}

// began gives the runs that began before a time, oldest first: none if there are
// no tables yet, as on a server that has done no run.
func began(ctx context.Context, cfg Config, before time.Time) ([]string, error) {
	pc, err := PoolConfig(cfg.URL, cfg.Password)
	if err != nil {
		return nil, err
	}
	conn, err := pgx.ConnectConfig(ctx, pc.ConnConfig)
	if err != nil {
		return nil, fmt.Errorf("state: %w", err)
	}
	defer func() { _ = conn.Close(context.WithoutCancel(ctx)) }()
	versions, there := cfg.table("application_versions"), false
	if err := conn.QueryRow(ctx, "SELECT to_regclass($1) IS NOT NULL", versions).Scan(&there); err != nil || !there {
		return nil, err
	}
	rows, err := conn.Query(ctx, "SELECT version_name FROM "+versions+" WHERE created_at < $1 ORDER BY created_at", before.UnixMilli())
	if err != nil {
		return nil, fmt.Errorf("state: %w", err)
	}
	return pgx.CollectRows(rows, pgx.RowTo[string])
}

// purge removes the runs that ended longer than keep ago. Those that can be
// resumed stay. The end that sidera recorded counts: the process may have
// stopped before DBOS marked the workflow as done.
func (s *Store) purge(keep time.Duration) {
	ended := "SELECT w.workflow_uuid FROM " + s.cfg.table("workflow_status") + " w JOIN " + s.cfg.table("operation_outputs") +
		" o USING (workflow_uuid) WHERE w.name = $1 AND o.function_name = $2 AND o.completed_at_epoch_ms <= $3"
	rows, err := s.pool.Query(s.root, ended, runName, endStep, time.Now().Add(-keep).UnixMilli())
	var ids []string
	if err == nil {
		ids, err = pgx.CollectRows(rows, pgx.RowTo[string])
	}
	for i := 0; err == nil && i < len(ids); i++ {
		_, err = s.remove(ids[i])
	}
	if err != nil {
		s.cfg.Log.Warn("cannot remove old runs from the database", slog.Any("err", err))
	}
}

// table is the quoted name of a table of DBOS.
func (c Config) table(name string) string { return pgx.Identifier{c.Schema, name}.Sanitize() }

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
