package store

import (
	"context"
	"crypto/rand"
	"encoding/binary"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/dihedron/sidera/internal/event"
)

// maxParts is how many times a run is started without anybody asking: it may
// be what ends its workers.
const maxParts = 5

// Worker takes runs. It holds an advisory lock on a connection of its own for
// as long as it lives, so that others can tell when it is gone and take over
// its runs.
type Worker struct {
	s    *Store
	id   int64
	conn *pgx.Conn
}

// Worker is a new worker.
func (s *Store) Worker(ctx context.Context) (*Worker, error) {
	var b [8]byte
	_, _ = rand.Read(b[:])                                            // never fails
	w := &Worker{s: s, id: int64(binary.BigEndian.Uint64(b[:]) >> 1)} //nolint:gosec // 63 bits
	var err error
	if w.conn, err = pgx.ConnectConfig(ctx, s.pool.Config().ConnConfig); err != nil {
		return nil, fmt.Errorf("worker: %w", err)
	}
	if _, err := w.conn.Exec(ctx, `SELECT pg_advisory_lock($1)`, w.id); err != nil {
		w.Close()
		return nil, fmt.Errorf("worker: %w", err)
	}
	return w, nil
}

// Alive fails once the worker has lost its lock: others may take its runs, so
// it must stop them.
func (w *Worker) Alive(ctx context.Context) error { return w.conn.Ping(ctx) }

// Close gives up the runs that the worker still has.
func (w *Worker) Close() {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	_ = w.conn.Close(ctx)
}

// Recover puts the runs of workers that are gone back in the queue, to be
// resumed; a simulation starts again. One that was cancelled, or that was
// started too often, waits for a person. It returns how many it found.
func (w *Worker) Recover(ctx context.Context, account string) (n int, err error) {
	err = pgx.BeginFunc(ctx, w.s.pool, func(tx pgx.Tx) error {
		ids, err := changedRuns(tx.Query(ctx, `WITH busy AS MATERIALIZED (SELECT DISTINCT worker FROM runs WHERE account = $1 AND state = 'running'),
		gone AS MATERIALIZED (SELECT worker FROM busy WHERE pg_try_advisory_xact_lock(worker))
		UPDATE runs SET state = CASE WHEN NOT cancel AND part - waits < $2 THEN 'queued' WHEN mode = 'apply' THEN 'interrupted' ELSE 'aborted' END,
			message = CASE WHEN cancel THEN 'cancelled; its worker is gone' WHEN part - waits < $2 THEN '' ELSE 'its workers were lost too often' END,
			ended_at = CASE WHEN NOT cancel AND part - waits < $2 THEN NULL ELSE now() END,
			resume = (mode = 'apply'), rerun = false
		WHERE account = $1 AND state = 'running' AND worker IN (SELECT worker FROM gone) RETURNING id`, account, maxParts))
		if err != nil {
			return err
		}
		n = len(ids)
		return tellOfRuns(ctx, tx, account, ids)
	})
	return n, err
}

// Job is a run for a worker to start, with what it needs to.
type Job struct {
	Run
	Course Voyage
	Fleet  Fleet
	Hosts  []byte // the fleet of the database, as JSON
	// Directory is that of the project, and FleetDir that of the project that
	// has the fleet's source. Of one from Git, the worker makes them from URL
	// and FleetURL, at the commits of the run.
	Directory, FleetDir string
	URL, FleetURL       string
	// ProjectName, Trigger and Groups say to a store of secrets what the run
	// is (.specs/sidera-identity.md §3). Groups are those of everybody who asked
	// for it, each as PROVIDER/NAME; none if a schedule did.
	ProjectName string
	Trigger     string
	Groups      []string
}

// What asked for a run, as the selector sidera:trigger names it.
const (
	ByPerson   = "person"
	BySchedule = "schedule"
	ByProgram  = "program"
)

// Approved says whether all files of the run come from commits that somebody
// approved: its project, and that of its fleet.
func (j *Job) Approved() bool {
	return j.URL != "" && (j.Fleet.Project == nil || j.FleetURL != "")
}

// Take gives the worker the oldest run that waits, or nil. The rights of who
// asked are checked again: a run that is not allowed any more is refused.
func (w *Worker) Take(ctx context.Context, account string) (*Job, error) {
	for {
		j, err := w.take(ctx, account)
		if err != nil || j == nil {
			return nil, err
		}
		if err = w.s.prepare(ctx, account, j); err == nil {
			return j, nil
		}
		if errors.Is(err, errAnswerer) {
			if err := w.waitAgain(ctx, account, j); err != nil {
				return nil, errors.Join(err, w.requeue(ctx, account, j.ID))
			}
			continue
		}
		if !errors.Is(err, ErrDenied) && !errors.Is(err, ErrNotFound) {
			return nil, errors.Join(err, w.requeue(ctx, account, j.ID))
		}
		end := Refused
		if j.Resume {
			end = Interrupted // somebody else may still resume it
		}
		if err := w.Finish(ctx, account, j.ID, end, err.Error(), 0, nil); err != nil {
			return nil, err
		}
		if err := w.s.audit(ctx, account, Actor{Name: j.AskedName, Source: "worker"}, "start", fmt.Sprintf("run %d of voyage %s", j.ID, j.Voyage), "denied"); err != nil {
			return nil, err
		}
	}
}

// take takes the oldest queued run for this worker, or none. Two workers
// never get the same one: a row that another is taking is passed over. A run
// that is taken again keeps its ID and begins a new part of its events.
func (w *Worker) take(ctx context.Context, account string) (*Job, error) {
	// known before the run starts, so that nothing of it is ever done twice
	id, err := event.NewRunID(time.Now())
	if err != nil {
		return nil, err
	}
	rows, err := w.s.pool.Query(ctx, `UPDATE runs SET state = 'running', worker = $2, run_id = CASE run_id WHEN '' THEN $3 ELSE run_id END, part = part + 1, started_at = coalesce(started_at, now())
		WHERE account = $1 AND id = (SELECT w.id FROM runs w WHERE w.account = $1 AND w.state = 'queued' ORDER BY w.id LIMIT 1 FOR UPDATE SKIP LOCKED)
		RETURNING `+runColumns, account, w.id, id)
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

// prepare completes a job with its voyage, as it was when the run was asked
// for, and with its project and fleet. The rights of
// the person who asked are checked again, since they may have lost them while
// the run waited.
func (s *Store) prepare(ctx context.Context, account string, j *Job) (err error) {
	if j.VoyageID == nil {
		return fmt.Errorf("the voyage: %w", ErrNotFound)
	}
	j.Course = j.AsAsked
	if err := s.Allowed(ctx, account, Actor{ID: j.AskedBy, Name: j.AskedName}, Operate, j.Course.object()); err != nil {
		return err
	}
	if err := s.answerer(ctx, account, &j.Run, j.Course.object()); err != nil {
		return err
	}
	if err := s.pool.QueryRow(ctx, `SELECT p.name, p.directory, p.url, f.id, f.name, f.project_id, f.source, coalesce(q.directory, ''), coalesce(q.url, '') FROM projects p
		JOIN fleets f ON f.account = p.account AND f.id = $3 LEFT JOIN projects q ON q.account = f.account AND q.id = f.project_id
		WHERE p.account = $1 AND p.id = $2`, account, j.Course.Project, j.Course.Fleet).
		Scan(&j.ProjectName, &j.Directory, &j.URL, &j.Fleet.ID, &j.Fleet.Name, &j.Fleet.Project, &j.Fleet.Source, &j.FleetDir, &j.FleetURL); err != nil {
		return known(err)
	}
	if s.o.GitOnly && (j.Directory != "" || j.FleetDir != "") {
		return fmt.Errorf("a project that is a directory of the machine runs in development mode only: %w", ErrDenied)
	}
	if err := s.asked(ctx, account, j); err != nil {
		return err
	}
	if j.Fleet.Project == nil {
		j.Hosts, err = s.hostsOf(ctx, account, j)
	}
	return err
}

// asked fills in what asked for a run. A run that somebody else resumed has
// the groups that all of them are in: nobody gets it more than they have
// themselves, nor more than who began it. The provider is part of a group's
// name, since whoever administers sidera can make a local group with the name
// of one of the directory.
func (s *Store) asked(ctx context.Context, account string, j *Job) error {
	if j.ScheduleID != nil {
		j.Trigger = BySchedule
		return nil
	}
	var program bool
	if err := s.pool.QueryRow(ctx, `SELECT provider = $3 FROM users WHERE account = $1 AND id = $2`, account, j.AskedBy, Program).Scan(&program); err != nil {
		return known(err)
	}
	j.Trigger = ByPerson
	if program {
		j.Trigger = ByProgram
	}
	all := append([]int64{j.AskedBy}, j.Askers...)
	slices.Sort(all)
	all = slices.Compact(all)
	rows, err := s.pool.Query(ctx, `SELECT g.provider || '/' || g.name FROM members m JOIN groups g ON g.account = m.account AND g.id = m.group_id
		WHERE m.account = $1 AND m.user_id = ANY ($2) GROUP BY g.id, g.provider, g.name HAVING count(DISTINCT m.user_id) = $3 ORDER BY 1`, account, all, len(all))
	if err != nil {
		return err
	}
	j.Groups, err = pgx.CollectRows(rows, pgx.RowTo[string])
	return err
}

// hostsOf is the fleet of a run that is in the database: as it was when the
// run began, since a run that goes on elsewhere, or after days, must find the
// hosts that it had.
func (s *Store) hostsOf(ctx context.Context, account string, j *Job) ([]byte, error) {
	var kept *string
	if err := s.pool.QueryRow(ctx, `SELECT hosts FROM runs WHERE account = $1 AND id = $2`, account, j.ID).Scan(&kept); err != nil {
		return nil, err
	}
	if kept != nil {
		return []byte(*kept), nil
	}
	hosts, err := fleetJSON(ctx, s.pool, account, j.Fleet.ID)
	if err != nil {
		return nil, err
	}
	return hosts, one(s.pool.Exec(ctx, `UPDATE runs SET hosts = $3 WHERE account = $1 AND id = $2`, account, j.ID, string(hosts)))
}

func (w *Worker) requeue(ctx context.Context, account string, id int64) error {
	_, err := w.s.pool.Exec(context.WithoutCancel(ctx), `UPDATE runs SET state = 'queued' WHERE account = $1 AND id = $2 AND worker = $3 AND state = 'running'`, account, id, w.id)
	return err
}

// Again puts a run of which nothing was done back in the queue, with the
// events of this part. It says no for one that somebody cancelled, or that was
// started too often: that one ends.
func (w *Worker) Again(ctx context.Context, account string, run int64, events []Event) (again bool, err error) {
	err = pgx.BeginFunc(ctx, w.s.pool, func(tx pgx.Tx) error {
		tag, err := tx.Exec(ctx, `UPDATE runs SET state = 'queued', resume = (mode = 'apply')
			WHERE account = $1 AND id = $2 AND worker = $3 AND state = 'running' AND NOT cancel AND part - waits < $4`, account, run, w.id, maxParts)
		if again = tag.RowsAffected() == 1; err != nil || !again {
			return err
		}
		return record(ctx, tx, account, run, events)
	})
	return again && err == nil, err
}

// Append stores events of a run that goes on, if there are any, and tells
// whether somebody asked to cancel it. ErrState: the run is not the worker's.
func (w *Worker) Append(ctx context.Context, account string, run int64, events []Event) (cancel bool, err error) {
	err = pgx.BeginFunc(ctx, w.s.pool, func(tx pgx.Tx) error {
		if err := tx.QueryRow(ctx, `SELECT cancel FROM runs WHERE account = $1 AND id = $2 AND worker = $3 AND state = 'running' FOR SHARE`, account, run, w.id).Scan(&cancel); err != nil {
			return state(known(err))
		}
		return record(ctx, tx, account, run, events)
	})
	return cancel, err
}

// record adds the events of a run, all in one go.
func record(ctx context.Context, tx pgx.Tx, account string, run int64, events []Event) error {
	if len(events) == 0 {
		return nil
	}
	_, err := tx.CopyFrom(ctx, pgx.Identifier{schema, "events"}, []string{"account", "run", "part", "seq", "event"}, pgx.CopyFromSlice(len(events), func(i int) ([]any, error) {
		return []any{account, run, events[i].Part, events[i].Seq, events[i].Event}, nil
	}))
	return err
}

// Finish records how a run ended, with its last events.
func (w *Worker) Finish(ctx context.Context, account string, run int64, end, message string, changed int, events []Event) error {
	return pgx.BeginFunc(ctx, w.s.pool, func(tx pgx.Tx) error {
		if err := state(one(tx.Exec(ctx, `UPDATE runs SET state = $3, message = $4, changed = $5, ended_at = now(), hosts = CASE $3 WHEN 'interrupted' THEN hosts END WHERE account = $1 AND id = $2 AND worker = $6 AND state = 'running'`,
			account, run, end, clean(message), changed, w.id))); err != nil {
			return err
		}
		if err := tellOfRun(ctx, tx, account, run); err != nil {
			return err
		}
		return record(ctx, tx, account, run, events)
	})
}

// Expire deletes the events of runs that ended before a time, of some runs at
// once so that no statement takes long. It tells of how many runs it did: when
// that is none, there is nothing left.
func (w *Worker) Expire(ctx context.Context, account string, before time.Time) (int64, error) {
	tag, err := w.s.pool.Exec(ctx, `WITH old AS (SELECT r.id FROM runs r WHERE r.account = $1 AND r.ended_at < $2 AND r.state <> 'interrupted'
			AND NOT r.expired ORDER BY r.id LIMIT 100),
		gone AS (DELETE FROM events e USING old WHERE e.account = $1 AND e.run = old.id)
		UPDATE runs r SET expired = true FROM old WHERE r.account = $1 AND r.id = old.id`, account, before)
	return tag.RowsAffected(), err
}

// Over gives those of some runs, by their ID in the engine, that ended before a
// time and cannot go on.
func (w *Worker) Over(ctx context.Context, account string, runIDs []string, before time.Time) ([]string, error) {
	rows, err := w.s.pool.Query(ctx, `SELECT run_id FROM runs WHERE account = $1 AND run_id = ANY($2) AND ended_at < $3 AND state <> 'interrupted'`, account, runIDs, before)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowTo[string])
}

// Forget deletes the keys of requests that count no more.
func (w *Worker) Forget(ctx context.Context, account string) error {
	_, err := w.s.pool.Exec(ctx, `DELETE FROM requests WHERE account = $1 AND made_at < now() - interval '1 day'`, account)
	return err
}

// clean replaces what a text column refuses.
func clean(text string) string {
	return strings.ReplaceAll(strings.ToValidUTF8(text, "\uFFFD"), "\x00", "\uFFFD")
}
