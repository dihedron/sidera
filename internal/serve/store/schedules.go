package store

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
)

// What the schedules of a voyage may be.
const (
	MaxSchedules = 20
	MaxLate      = 24 * 60 // minutes
)

// Schedule has a voyage run at set times, with the rights of a program
// (.specs/sidera-serve-schedules.md).
type Schedule struct {
	ID          int64
	Voyage      int64
	Name        string
	Spec, Zone  string // as ParseTimes takes them
	Mode        string
	Params      map[string]string // besides those that the voyage sets
	Program     int64
	Late        int // the minutes after which a time that was missed is left out
	Enabled     bool
	NextAt      *time.Time // nil: it is off, or no time is left
	LastAt      *time.Time // the last time that came
	LastRun     *int64     // what it started; nil: nothing
	LastNote    string     // why it started nothing
	ProgramName string
	VoyageName  string
}

const scheduleQuery = `SELECT c.id, c.voyage_id, c.name, c.spec, c.zone, c.mode, c.params, c.program, c.late, c.enabled, c.next_at, c.last_at, c.last_run, c.last_note, u.name, v.name
	FROM schedules c JOIN users u ON u.account = c.account AND u.id = c.program JOIN voyages v ON v.account = c.account AND v.id = c.voyage_id
	WHERE c.account = $1 `

// schedules reads those of a query that begins with scheduleQuery.
func schedules(rows pgx.Rows, err error) ([]Schedule, error) {
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowToStructByPos[Schedule])
}

// Schedules are those of a voyage, for whoever may see it.
func (s *Store) Schedules(ctx context.Context, account string, by Actor, voyage int64) ([]Schedule, error) {
	if _, err := s.VoyageOf(ctx, account, by, voyage); err != nil {
		return nil, err
	}
	return schedules(s.pool.Query(ctx, scheduleQuery+`AND c.voyage_id = $2 ORDER BY c.name`, account, voyage))
}

// SchedulesOf are those that have the rights of a program.
func (s *Store) SchedulesOf(ctx context.Context, account string, by Actor, program int64) ([]Schedule, error) {
	if err := s.Allowed(ctx, account, by, Administer, Account); err != nil {
		return nil, err
	}
	return schedules(s.pool.Query(ctx, scheduleQuery+`AND c.program = $2 ORDER BY v.name, c.name`, account, program))
}

// ScheduleOf is one of them, to change it.
func (s *Store) ScheduleOf(ctx context.Context, account string, by Actor, id int64) (Schedule, error) {
	if err := s.Allowed(ctx, account, by, Administer, Account); err != nil {
		return Schedule{}, err
	}
	all, err := schedules(s.pool.Query(ctx, scheduleQuery+`AND c.id = $2`, account, id))
	if err == nil && len(all) == 0 {
		return Schedule{}, ErrNotFound
	}
	if err != nil {
		return Schedule{}, err
	}
	return all[0], nil
}

// by is the program of a schedule, as who asks for a run.
func (c *Schedule) by() Actor {
	return Actor{ID: c.Program, Name: c.ProgramName, Source: "schedule", program: true}
}

// asking is the request that a schedule makes.
func (c *Schedule) asking() Asking {
	return Asking{Voyage: c.Voyage, Mode: c.Mode, Params: c.Params, schedule: c}
}

// check refuses a schedule whose runs would all be refused as things are, and
// gives its voyage and its times.
func (s *Store) check(ctx context.Context, account string, c *Schedule) (v Voyage, t *Times, err error) {
	if err := CheckName(c.Name); err != nil {
		return v, nil, err
	}
	if c.Late < 1 || c.Late > MaxLate {
		return v, nil, fmt.Errorf("a time may be late by 1 to %d minutes", MaxLate)
	}
	if t, err = ParseTimes(c.Spec, c.Zone); err != nil {
		return v, nil, err
	}
	if v, err = s.ofVoyage(ctx, account, c.Voyage); err != nil {
		return v, nil, err
	}
	if _, err := c.asking().values(v); err != nil {
		return v, nil, err
	}
	if c.Params == nil {
		c.Params = map[string]string{}
	}
	err = s.pool.QueryRow(ctx, `SELECT name FROM users WHERE account = $1 AND id = $2 AND provider = 'program'`, account, c.Program).Scan(&c.ProgramName)
	if errors.Is(err, pgx.ErrNoRows) {
		return v, nil, errors.New("choose a program: a schedule has its rights")
	}
	if err != nil {
		return v, nil, err
	}
	err = s.Allowed(ctx, account, c.by(), Operate, v.object())
	if errors.Is(err, ErrDenied) { // not as ErrDenied: it is not the person who may not
		err = fmt.Errorf("the program %s may not run the voyage %s: grant it the role of operator first", c.ProgramName, v.Name)
	}
	return v, t, err
}

// String is the schedule in the audit log.
func (c *Schedule) String() string {
	return fmt.Sprintf("schedule %s of voyage %s", c.Name, c.VoyageName)
}

// mayPlan is ErrDenied, with its entry in the audit log, for whoever may not
// change schedules. It comes before the errors of what they ask for.
func (s *Store) mayPlan(ctx context.Context, account string, by Actor, what, on string) error {
	err := s.Allowed(ctx, account, by, Administer, Account)
	if errors.Is(err, ErrDenied) {
		return errors.Join(err, s.audit(ctx, account, by, what, on, "denied"))
	}
	return err
}

// AddSchedule adds a schedule, which is on. It takes the right to add a voyage.
func (s *Store) AddSchedule(ctx context.Context, account string, by Actor, c Schedule) (id int64, err error) {
	if err := s.mayPlan(ctx, account, by, "add schedule", fmt.Sprintf("voyage %d", c.Voyage)); err != nil {
		return 0, err
	}
	v, times, err := s.check(ctx, account, &c)
	if err != nil {
		return 0, err
	}
	c.VoyageName = v.Name
	err = s.change(ctx, account, by, Administer, Account, "add schedule", c.String()+c.does(), func(tx pgx.Tx) error {
		// two at once wait here for each other, and are then counted
		var have int
		if err := tx.QueryRow(ctx, `SELECT id FROM voyages WHERE account = $1 AND id = $2 FOR NO KEY UPDATE`, account, c.Voyage).Scan(&c.Voyage); err != nil {
			return err
		}
		if err := tx.QueryRow(ctx, `SELECT count(*) FROM schedules WHERE account = $1 AND voyage_id = $2`, account, c.Voyage).Scan(&have); err != nil {
			return err
		}
		if have >= MaxSchedules {
			return fmt.Errorf("a voyage has at most %d schedules", MaxSchedules)
		}
		next, err := following(ctx, tx, times)
		if err != nil {
			return err
		}
		return tx.QueryRow(ctx, `INSERT INTO schedules (account, voyage_id, name, spec, zone, mode, params, program, late, next_at) VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10) RETURNING id`,
			account, c.Voyage, c.Name, c.Spec, c.Zone, c.Mode, c.Params, c.Program, c.Late, next).Scan(&id)
	})
	return id, err
}

// does is what a schedule does, for the audit log.
func (c *Schedule) does() string {
	return fmt.Sprintf(": %s at %s, %s, as %s", c.Mode, c.Spec, c.Zone, c.ProgramName)
}

// ChangeSchedule replaces all of a schedule but its voyage, whether it is on,
// and what happened the last time.
func (s *Store) ChangeSchedule(ctx context.Context, account string, by Actor, c Schedule) error {
	if err := s.mayPlan(ctx, account, by, "change schedule", fmt.Sprint(c.ID)); err != nil {
		return err
	}
	old, err := s.ScheduleOf(ctx, account, by, c.ID)
	if err != nil {
		return err
	}
	c.Voyage, c.VoyageName = old.Voyage, old.VoyageName
	_, times, err := s.check(ctx, account, &c)
	if err != nil {
		return err
	}
	return s.change(ctx, account, by, Administer, Account, "change schedule", c.String()+c.does(), func(tx pgx.Tx) error {
		next, err := following(ctx, tx, times)
		if err != nil {
			return err
		}
		return one(tx.Exec(ctx, `UPDATE schedules SET name = $3, spec = $4, zone = $5, mode = $6, params = $7, program = $8, late = $9, next_at = CASE WHEN enabled THEN $10::timestamptz END
			WHERE account = $1 AND id = $2`, account, c.ID, c.Name, c.Spec, c.Zone, c.Mode, c.Params, c.Program, c.Late, next))
	})
}

// EnableSchedule turns a schedule on or off. The times that pass while it is
// off start nothing, also later.
func (s *Store) EnableSchedule(ctx context.Context, account string, by Actor, id int64, enabled bool) error {
	what := "turn off schedule"
	if enabled {
		what = "turn on schedule"
	}
	if err := s.mayPlan(ctx, account, by, what, fmt.Sprint(id)); err != nil {
		return err
	}
	c, err := s.ScheduleOf(ctx, account, by, id)
	if err != nil {
		return err
	}
	return s.change(ctx, account, by, Administer, Account, what, c.String(), func(tx pgx.Tx) error {
		// as it is now: somebody may have changed it since
		if err := tx.QueryRow(ctx, `SELECT spec, zone FROM schedules WHERE account = $1 AND id = $2 FOR UPDATE`, account, id).Scan(&c.Spec, &c.Zone); err != nil {
			return err
		}
		var next *time.Time
		if enabled {
			times, err := ParseTimes(c.Spec, c.Zone)
			if err != nil {
				return err
			}
			if next, err = following(ctx, tx, times); err != nil {
				return err
			}
		}
		return one(tx.Exec(ctx, `UPDATE schedules SET enabled = $3, next_at = $4 WHERE account = $1 AND id = $2`, account, id, enabled, next))
	})
}

// RemoveSchedule removes a schedule. Its runs stay.
func (s *Store) RemoveSchedule(ctx context.Context, account string, by Actor, id int64) error {
	if err := s.mayPlan(ctx, account, by, "remove schedule", fmt.Sprint(id)); err != nil {
		return err
	}
	c, err := s.ScheduleOf(ctx, account, by, id)
	if err != nil {
		return err
	}
	return s.change(ctx, account, by, Administer, Account, "remove schedule", c.String(), func(tx pgx.Tx) error {
		return one(tx.Exec(ctx, `DELETE FROM schedules WHERE account = $1 AND id = $2`, account, id))
	})
}

// following is the first of the times after now, by the clock of the database;
// nil if there is none.
func following(ctx context.Context, tx pgx.Tx, times *Times) (*time.Time, error) {
	var now time.Time
	if err := tx.QueryRow(ctx, `SELECT now()`).Scan(&now); err != nil {
		return nil, err
	}
	return optional(times.Next(now)), nil
}

func optional(t time.Time) *time.Time {
	if t.IsZero() {
		return nil
	}
	return &t
}

// Came is a time of a schedule that came.
type Came struct {
	Schedule Schedule
	Run      int64  // what it started, or 0
	Why      string // it started nothing
	Err      error  // of the database, for the log
}

// errLeftOut is why a time starts nothing though nothing is wrong with the
// schedule.
var errLeftOut = errors.New("left out")

// errBusy is errLeftOut because the run before is not over. Nobody is told of
// it: they are of that run, if it needs somebody.
var errBusy = fmt.Errorf("%w: the run before", errLeftOut)

// Come asks for the run of one schedule whose time has come, or gives nil. All
// of it is one transaction: with several workers a time comes once, and one
// that a worker dies with comes again.
func (w *Worker) Come(ctx context.Context, account string) (*Came, error) {
	var (
		came *Came
		kept Entry
	)
	err := pgx.BeginFunc(ctx, w.s.pool, func(tx pgx.Tx) error {
		all, err := schedules(tx.Query(ctx, scheduleQuery+`AND c.next_at <= now() ORDER BY c.next_at, c.id LIMIT 1 FOR UPDATE OF c SKIP LOCKED`, account))
		if err != nil || len(all) == 0 {
			return err
		}
		c := all[0]
		var now time.Time
		if err := tx.QueryRow(ctx, `SELECT now()`).Scan(&now); err != nil {
			return err
		}
		came = &Came{Schedule: c}
		at, next := *c.NextAt, (*time.Time)(nil)
		times, err := ParseTimes(c.Spec, c.Zone)
		if err == nil {
			next = optional(times.Next(now))
			if at, err = onTime(times, at, now, time.Duration(c.Late)*time.Minute); err == nil {
				came.Run, err = c.start(ctx, tx, account)
			}
		}
		var last *int64
		what, on, result := c.Mode, c.String(), "ok"
		if err == nil {
			last = &came.Run
		} else {
			came.Why = err.Error()
			if Broken(err) {
				came.Err, came.Why = err, "the server could not ask for the run: its log says why"
			}
			what, on = "leave out", on+": "+came.Why
			switch {
			case errors.Is(err, ErrDenied):
				result = "denied"
			case !errors.Is(err, errLeftOut):
				result = "failed"
			}
			if !errors.Is(err, errBusy) {
				if err := c.tellLeftOut(ctx, tx, account); err != nil {
					return err
				}
			}
		}
		if err := one(tx.Exec(ctx, `UPDATE schedules SET next_at = $3, last_at = $4, last_run = $5, last_note = $6 WHERE account = $1 AND id = $2`, account, c.ID, next, at, last, came.Why)); err != nil {
			return err
		}
		kept, err = audit(ctx, tx, account, c.by(), what, on, result)
		return err
	})
	if err != nil {
		return nil, err
	}
	w.s.audited(account, kept)
	return came, nil
}

// onTime is the time to run for: due, or the first one after it that is not too
// late, as others may have passed since. With an error it is the time that was
// left out.
func onTime(times *Times, due, now time.Time, late time.Duration) (time.Time, error) {
	if now.Sub(due) <= late {
		return due, nil
	}
	if at := times.Next(now.Add(-late)); !at.IsZero() && !at.After(now) {
		return at, nil
	}
	return due, fmt.Errorf("%w: no worker looked at it for %s, and it may be late by %s at most", errLeftOut, now.Sub(due).Round(time.Minute), late)
}

// start asks for the run of a schedule, whose row the transaction has locked.
// What an error undoes is this alone.
func (c *Schedule) start(ctx context.Context, tx pgx.Tx, account string) (run int64, err error) {
	var busy int64
	var state string
	err = tx.QueryRow(ctx, `SELECT id, state FROM runs WHERE account = $1 AND schedule_id = $2 AND state IN ('queued', 'running', 'waiting', 'interrupted') ORDER BY id DESC LIMIT 1`, account, c.ID).Scan(&busy, &state)
	if err == nil {
		return 0, fmt.Errorf("%w, %d, is %s", errBusy, busy, state)
	}
	if !errors.Is(err, pgx.ErrNoRows) {
		return 0, err
	}
	err = pgx.BeginFunc(ctx, tx, func(tx pgx.Tx) error {
		v, err := voyage(ctx, tx, account, c.Voyage)
		if err != nil {
			return err
		}
		if err := allowed(ctx, tx, account, c.by(), Operate, v.object()); err != nil {
			return c.explain(ctx, tx, account, err)
		}
		params, err := c.asking().values(v)
		if err != nil {
			return err
		}
		run, err = enqueue(ctx, tx, account, c.by(), c.asking(), v, params)
		return err
	})
	return run, err
}

// explain says in words why a program may not run its voyage.
func (c *Schedule) explain(ctx context.Context, tx pgx.Tx, account string, denied error) error {
	if !errors.Is(denied, ErrDenied) {
		return denied
	}
	var disabled bool
	if err := tx.QueryRow(ctx, `SELECT disabled FROM users WHERE account = $1 AND id = $2`, account, c.Program).Scan(&disabled); err != nil {
		return err
	}
	if disabled {
		return fmt.Errorf("%w: the program %s is disabled", ErrDenied, c.ProgramName)
	}
	return fmt.Errorf("%w: the program %s has lost the role to run the voyage", ErrDenied, c.ProgramName)
}
