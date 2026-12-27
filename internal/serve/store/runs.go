package store

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/dihedron/sidera/internal/redact"
	"github.com/dihedron/sidera/internal/secret"
)

// The modes of a run.
const (
	Apply    = "apply"
	Simulate = "simulate"
)

// The states of a run.
const (
	Queued      = "queued"
	Running     = "running"
	Interrupted = "interrupted" // it can be resumed
	Succeeded   = "succeeded"
	Failed      = "failed"
	Aborted     = "aborted"
	Refused     = "refused" // before anything ran
)

// Run is a run that somebody asked for.
type Run struct {
	ID        int64
	VoyageID  *int64 // nil when the voyage is gone
	Voyage    string
	Mode      string
	Params    map[string]string
	State     string
	Message   string
	AskedBy   int64
	AskedName string
	AskedAt   time.Time
	Cancel    bool
	Resume    bool
	Rerun     bool
	RunID     string
	Part      int
	StartedAt *time.Time
	EndedAt   *time.Time
	Changed   int
}

const runColumns = `id, voyage_id, voyage, mode, params, state, message, asked_by, asked_name, asked_at, cancel, resume, rerun, run_id, part, started_at, ended_at, changed`

// Ask asks for a run of a voyage. params are the values for this run: not
// those that the voyage has.
func (s *Store) Ask(ctx context.Context, account string, by Actor, voyageID int64, mode string, params map[string]string) (id int64, err error) {
	if mode != Apply && mode != Simulate {
		return 0, fmt.Errorf("unknown mode %q", mode)
	}
	v, err := s.ofVoyage(ctx, account, voyageID)
	if err != nil {
		return 0, err
	}
	all := maps.Clone(params)
	if all == nil {
		all = map[string]string{}
	}
	for name, value := range v.Params {
		if _, given := params[name]; given {
			return 0, fmt.Errorf("the voyage sets the parameter %s", name)
		}
		all[name] = value
	}
	if err := checkParams(all); err != nil {
		return 0, err
	}
	err = s.change(ctx, account, by, Operate, v.object(), mode, "voyage "+v.Name, func(tx pgx.Tx) error {
		return tx.QueryRow(ctx, `INSERT INTO runs (account, voyage_id, voyage, mode, params, asked_by, asked_name) VALUES ($1, $2, $3, $4, $5, $6, $7) RETURNING id`,
			account, v.ID, v.Name, mode, all, by.ID, by.Name).Scan(&id)
	})
	return id, err
}

// checkParams refuses a secret that is given as text: the database holds
// references only. The error does not repeat the value.
func checkParams(params map[string]string) error {
	names := redact.New()
	for name, value := range params {
		if _, err := secret.Parse(value); err != nil && names.Sensitive(name) {
			return fmt.Errorf("the parameter %s: want a reference to a secret, such as vault:kv/db#password, never its value", name)
		}
	}
	return nil
}

// ofVoyage reads a voyage for a check of rights that follows.
func (s *Store) ofVoyage(ctx context.Context, account string, id int64) (Voyage, error) {
	return voyage(ctx, s.pool, account, id)
}

// objectOf is the voyage of a run, or the account when that is gone.
func (s *Store) objectOf(ctx context.Context, account string, r *Run) (Object, error) {
	if r.VoyageID == nil {
		return Account, nil
	}
	v, err := s.ofVoyage(ctx, account, *r.VoyageID)
	if errors.Is(err, ErrNotFound) {
		return Account, nil
	}
	return v.object(), err
}

// run reads a run without looking at rights.
func (s *Store) run(ctx context.Context, account string, id int64) (*Run, error) {
	rows, err := s.pool.Query(ctx, `SELECT `+runColumns+` FROM runs WHERE account = $1 AND id = $2`, account, id)
	if err != nil {
		return nil, err
	}
	r, err := pgx.CollectExactlyOneRow(rows, pgx.RowToAddrOfStructByPos[Run])
	return r, known(err)
}

// Run is a run that the actor may see.
func (s *Store) Run(ctx context.Context, account string, by Actor, id int64) (*Run, error) {
	r, err := s.run(ctx, account, id)
	if err != nil {
		return nil, err
	}
	o, err := s.objectOf(ctx, account, r)
	if err != nil {
		return nil, err
	}
	return r, s.Allowed(ctx, account, by, See, o)
}

// Runs lists the newest runs that the actor may see and that are older than
// before, or the newest of all if before is 0.
func (s *Store) Runs(ctx context.Context, account string, by Actor, before int64, limit int) ([]Run, error) {
	voyages, err := s.Voyages(ctx, account, by)
	if err != nil {
		return nil, err
	}
	ids := make([]int64, len(voyages))
	for i, v := range voyages {
		ids[i] = v.ID
	}
	all := s.Allowed(ctx, account, by, See, Account)
	if all != nil && !errors.Is(all, ErrDenied) {
		return nil, all
	}
	rows, err := s.pool.Query(ctx, `SELECT `+runColumns+` FROM runs WHERE account = $1 AND (voyage_id = ANY($2) OR $3) AND ($4 = 0 OR id < $4) ORDER BY id DESC LIMIT $5`,
		account, ids, all == nil, before, limit)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowToStructByPos[Run])
}

// ErrState is returned for a run that is not in the state that a request
// needs.
var ErrState = errors.New("the run is not in a state for that")

// Cancel stops a run. One that waits is aborted at once; one that goes on is
// stopped by its worker, and can be resumed.
func (s *Store) Cancel(ctx context.Context, account string, by Actor, id int64) error {
	return s.operate(ctx, account, by, id, "cancel", func(tx pgx.Tx) error {
		return state(one(tx.Exec(ctx, `UPDATE runs SET cancel = true, state = CASE state WHEN 'queued' THEN 'aborted' ELSE state END,
			message = CASE state WHEN 'queued' THEN 'cancelled before it started' ELSE message END,
			ended_at = CASE state WHEN 'queued' THEN now() ELSE ended_at END
			WHERE account = $1 AND id = $2 AND state IN ('queued', 'running')`, account, id)))
	})
}

// Resume asks to go on with a run that was interrupted. rerun runs again the
// operations that were cut short and are not safe to repeat.
func (s *Store) Resume(ctx context.Context, account string, by Actor, id int64, rerun bool) error {
	what := "resume"
	if rerun {
		what = "resume, with the operations cut short"
	}
	return s.operate(ctx, account, by, id, what, func(tx pgx.Tx) error {
		return state(one(tx.Exec(ctx, `UPDATE runs SET state = 'queued', resume = true, rerun = $3, cancel = false, message = '', ended_at = NULL, asked_by = $4, asked_name = $5
			WHERE account = $1 AND id = $2 AND state = 'interrupted'`, account, id, rerun, by.ID, by.Name)))
	})
}

func state(err error) error {
	if errors.Is(err, ErrNotFound) {
		return ErrState
	}
	return err
}

func (s *Store) operate(ctx context.Context, account string, by Actor, id int64, what string, f func(pgx.Tx) error) error {
	r, err := s.run(ctx, account, id)
	if err != nil {
		return err
	}
	o, err := s.objectOf(ctx, account, r)
	if err != nil {
		return err
	}
	return s.change(ctx, account, by, Operate, o, what, fmt.Sprintf("run %d of voyage %s", id, r.Voyage), f)
}

// Event is an event of a run, as the run wrote it.
type Event struct {
	Part  int
	Seq   int64
	Event json.RawMessage
}

// Events are the events of a run after the one of part and seq, in order.
func (s *Store) Events(ctx context.Context, account string, by Actor, run int64, part int, seq int64, limit int) ([]Event, error) {
	if _, err := s.Run(ctx, account, by, run); err != nil {
		return nil, err
	}
	rows, err := s.pool.Query(ctx, `SELECT part, seq, event FROM events WHERE account = $1 AND run = $2 AND (part, seq) > ($3, $4) ORDER BY part, seq LIMIT $5`,
		account, run, part, seq, limit)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowToStructByPos[Event])
}

// Job is a run for a worker to start, with what it needs to.
type Job struct {
	Run
	Course    Voyage
	Directory string // of the project
	Fleet     Fleet
	Hosts     []byte // the fleet of the database, as JSON
	FleetDir  string // the directory of the project that has the fleet's source
}

// Take gives a worker the oldest run that waits, or nil. The rights of who
// asked are checked again: a run that is not allowed any more is refused.
func (s *Store) Take(ctx context.Context, account string) (*Job, error) {
	for {
		j, err := s.take(ctx, account)
		if err != nil || j == nil {
			return nil, err
		}
		if err = s.prepare(ctx, account, j); err == nil {
			return j, nil
		}
		if !errors.Is(err, ErrDenied) && !errors.Is(err, ErrNotFound) {
			return nil, errors.Join(err, s.requeue(ctx, account, j.ID))
		}
		end := Refused
		if j.Resume {
			end = Interrupted // somebody else may still resume it
		}
		if err := s.Finish(ctx, account, j.ID, end, err.Error(), 0); err != nil {
			return nil, err
		}
		if err := audit(ctx, s.pool, account, Actor{Name: j.AskedName, Source: "worker"}, "start", fmt.Sprintf("run %d of voyage %s", j.ID, j.Voyage), "denied"); err != nil {
			return nil, err
		}
	}
}

func (s *Store) take(ctx context.Context, account string) (*Job, error) {
	rows, err := s.pool.Query(ctx, `UPDATE runs SET state = 'running', part = part + 1, started_at = coalesce(started_at, now())
		WHERE account = $1 AND id = (SELECT w.id FROM runs w WHERE w.account = $1 AND w.state = 'queued' ORDER BY w.id LIMIT 1 FOR UPDATE SKIP LOCKED)
		RETURNING `+runColumns, account)
	if err != nil {
		return nil, err
	}
	r, err := pgx.CollectExactlyOneRow(rows, pgx.RowToStructByPos[Run])
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return &Job{Run: r}, nil
}

func (s *Store) prepare(ctx context.Context, account string, j *Job) (err error) {
	if j.VoyageID == nil {
		return fmt.Errorf("the voyage: %w", ErrNotFound)
	}
	if j.Course, err = s.ofVoyage(ctx, account, *j.VoyageID); err != nil {
		return err
	}
	if err := s.Allowed(ctx, account, Actor{ID: j.AskedBy, Name: j.AskedName}, Operate, j.Course.object()); err != nil {
		return err
	}
	if err := s.pool.QueryRow(ctx, `SELECT p.directory, f.id, f.name, f.project_id, f.source, coalesce(q.directory, '') FROM projects p
		JOIN fleets f ON f.account = p.account AND f.id = $3 LEFT JOIN projects q ON q.account = f.account AND q.id = f.project_id
		WHERE p.account = $1 AND p.id = $2`, account, j.Course.Project, j.Course.Fleet).
		Scan(&j.Directory, &j.Fleet.ID, &j.Fleet.Name, &j.Fleet.Project, &j.Fleet.Source, &j.FleetDir); err != nil {
		return known(err)
	}
	if j.Fleet.Project == nil {
		j.Hosts, err = fleetJSON(ctx, s.pool, account, j.Fleet.ID)
	}
	return err
}

func (s *Store) requeue(ctx context.Context, account string, id int64) error {
	_, err := s.pool.Exec(context.WithoutCancel(ctx), `UPDATE runs SET state = 'queued' WHERE account = $1 AND id = $2 AND state = 'running'`, account, id)
	return err
}

// Append stores events of a run that goes on. runID is the one of the
// logbook. It tells whether somebody asked to cancel the run.
func (s *Store) Append(ctx context.Context, account string, run int64, runID string, events []Event) (cancel bool, err error) {
	err = pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error {
		if err := tx.QueryRow(ctx, `UPDATE runs SET run_id = CASE WHEN $3 = '' THEN run_id ELSE $3 END WHERE account = $1 AND id = $2 AND state = 'running' RETURNING cancel`,
			account, run, runID).Scan(&cancel); err != nil {
			return state(known(err))
		}
		_, err := tx.CopyFrom(ctx, pgx.Identifier{schema, "events"}, []string{"account", "run", "part", "seq", "event"}, pgx.CopyFromSlice(len(events), func(i int) ([]any, error) {
			return []any{account, run, events[i].Part, events[i].Seq, events[i].Event}, nil
		}))
		return err
	})
	return cancel, err
}

// Finish records how a run ended.
func (s *Store) Finish(ctx context.Context, account string, run int64, end, message string, changed int) error {
	return state(one(s.pool.Exec(ctx, `UPDATE runs SET state = $3, message = $4, changed = $5, ended_at = now() WHERE account = $1 AND id = $2 AND state = 'running'`,
		account, run, end, message, changed)))
}
