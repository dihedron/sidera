package store

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"regexp"
	"strconv"
	"strings"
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
	Waiting     = "waiting"     // for the answer of a person
	Interrupted = "interrupted" // it can be resumed
	Succeeded   = "succeeded"
	Failed      = "failed"
	Aborted     = "aborted"
	Refused     = "refused" // before anything ran
)

// States are all of them.
var States = []string{Queued, Running, Waiting, Interrupted, Succeeded, Failed, Aborted, Refused}

// Run is a run that somebody asked for.
type Run struct {
	ID       int64
	VoyageID *int64 // nil when the voyage is gone
	Voyage   string
	Mode     string
	Params   map[string]string
	// Commit is that of the project, and FleetCommit that of the fleet's;
	// if it is a directory, or if the fleet is in the database.
	Commit, FleetCommit string
	State               string
	Message             string
	AskedBy             int64
	AskedName           string
	AskedAt             time.Time
	Cancel              bool
	Resume              bool
	Rerun               bool
	RunID               string
	Part                int
	StartedAt           *time.Time
	EndedAt             *time.Time
	Changed             int
	Expired             bool         // its events are deleted
	AsAsked             Voyage       // the voyage when the run was asked for: it may have changed since
	ScheduleID          *int64       // nil: a person or a program asked for it
	Schedule            string       // its name then; it may be gone
	Question            *RunQuestion // that the run waits with, or waited with last
	Reply               *RunReply    // to Question; nil: none yet
	Askers              []int64      // those who asked for it before AskedBy resumed it
}

const runColumns = `id, voyage_id, voyage, mode, params, commit, fleet_commit, state, message, asked_by, asked_name, asked_at, cancel, resume, rerun, run_id, part, started_at, ended_at, changed, expired, as_asked, schedule_id, schedule, question, reply, askers`

// Asking is a request for a run.
type Asking struct {
	Voyage int64
	Mode   string
	Params map[string]string // for this run: not those that the voyage has
	// Of is a simulation to apply, instead of the three above: with its
	// parameters, and with the same commits.
	Of *Run
	// Key, if it is not "", makes the same request within a day give the same
	// run again. Hash tells whether it is the same.
	Key  string
	Hash []byte

	schedule *Schedule // that asks; nil for somebody
}

// The answers to a request for a run that a caller tells apart.
var (
	ErrMoved       = errors.New("another commit has been approved since")
	ErrChanged     = errors.New("the voyage has changed since the simulation: simulate it again")
	ErrNoCommit    = errors.New("no commit of the project is approved yet")
	ErrFixed       = errors.New("the voyage sets the parameter")
	ErrPlainSecret = errors.New("want a reference to a secret, such as vault:kv/db#password, never its value")
	ErrKeyReused   = errors.New("the key was used for another request")
	ErrTooMany     = fmt.Errorf("%d runs that the program asked for wait already", MaxQueued)
	errRepeated    = errors.New("the request came before")
)

// MaxQueued is how many runs that a program asked for may wait.
const MaxQueued = 50

// Ask asks for a run of a voyage.
func (s *Store) Ask(ctx context.Context, account string, by Actor, voyage int64, mode string, params map[string]string) (id int64, err error) {
	id, _, err = s.Start(ctx, account, by, Asking{Voyage: voyage, Mode: mode, Params: params})
	return id, err
}

// AskAgain asks to apply what a simulation did, with the same commits, or
// gives ErrMoved.
func (s *Store) AskAgain(ctx context.Context, account string, by Actor, simulation *Run) (id int64, err error) {
	id, _, err = s.Start(ctx, account, by, Asking{Of: simulation})
	return id, err
}

// Start queues a run, or gives the one that the same request got before; again
// tells which.
func (s *Store) Start(ctx context.Context, account string, by Actor, a Asking) (id int64, again bool, err error) {
	if a.Key != "" {
		if id, err := s.repeated(ctx, account, by, a); err != nil || id != 0 {
			return id, id != 0, err
		}
	}
	if a.Of != nil {
		if a.Of.VoyageID == nil || a.Of.Mode != Simulate || a.Of.State != Succeeded {
			return 0, false, ErrState
		}
		a.Voyage, a.Mode = *a.Of.VoyageID, Apply
	}
	id, err = s.ask(ctx, account, by, a)
	if errors.Is(err, errRepeated) { // both came at once, and the other one was first
		id, err = s.repeated(ctx, account, by, a)
		return id, true, err
	}
	return id, false, err
}

// repeated is the run that a request with the same key got; 0 if there was
// none.
func (s *Store) repeated(ctx context.Context, account string, by Actor, a Asking) (id int64, err error) {
	var hash []byte
	err = s.pool.QueryRow(ctx, `SELECT run, hash FROM requests WHERE account = $1 AND user_id = $2 AND key = $3 AND made_at >= now() - interval '1 day'`, account, by.ID, a.Key).Scan(&id, &hash)
	if errors.Is(err, pgx.ErrNoRows) {
		return 0, nil
	}
	if err == nil && !bytes.Equal(hash, a.Hash) {
		return 0, ErrKeyReused
	}
	return id, err
}

// asSimulated are the parameters of a simulation but for those that its voyage
// sets. The voyage must be what it was, but for its name: with another course
// or other hosts it would not do what was shown.
func asSimulated(v Voyage, simulation *Run) (map[string]string, error) {
	was := simulation.AsAsked
	if v.Project != was.Project || v.File != was.File || v.Entry != was.Entry || v.Fleet != was.Fleet || v.Limit != was.Limit {
		return nil, ErrChanged
	}
	params := map[string]string{}
	for name, value := range simulation.Params {
		fixed, ok := v.Params[name]
		if !ok {
			params[name] = value
		} else if fixed != value {
			return nil, fmt.Errorf("%w (%s)", ErrChanged, name)
		}
	}
	for name := range v.Params {
		if _, ok := simulation.Params[name]; !ok {
			return nil, fmt.Errorf("%w (%s)", ErrChanged, name)
		}
	}
	return params, nil
}

// ask queues a run of a voyage.
func (s *Store) ask(ctx context.Context, account string, by Actor, a Asking) (id int64, err error) {
	v, err := s.ofVoyage(ctx, account, a.Voyage)
	if err != nil {
		return 0, err
	}
	params, err := a.values(v)
	if err != nil {
		return 0, err
	}
	err = s.change(ctx, account, by, Operate, v.object(), a.Mode, "voyage "+v.Name, func(tx pgx.Tx) (err error) {
		id, err = enqueue(ctx, tx, account, by, a, v, params)
		return err
	})
	return id, err
}

// values are the parameters of the run: those given and those that the voyage
// sets, which nobody can change.
func (a Asking) values(v Voyage) (all map[string]string, err error) {
	if a.Mode != Apply && a.Mode != Simulate {
		return nil, fmt.Errorf("unknown mode %q: want %s or %s", a.Mode, Simulate, Apply)
	}
	params := a.Params
	if a.Of != nil {
		if params, err = asSimulated(v, a.Of); err != nil {
			return nil, err
		}
	}
	if all = maps.Clone(params); all == nil {
		all = map[string]string{}
	}
	for name, value := range v.Params {
		if _, given := params[name]; given {
			return nil, fmt.Errorf("%w %s", ErrFixed, name)
		}
		all[name] = value
	}
	return all, checkParams(all)
}

// enqueue adds the run to the queue, with the commits that are approved now.
// The caller has checked the rights. A simulation is refused when a commit has
// changed since, as it would not do what was shown.
func enqueue(ctx context.Context, tx pgx.Tx, account string, by Actor, a Asking, v Voyage, params map[string]string) (id int64, err error) {
	if by.program {
		if err := queue(ctx, tx, account, by.ID); err != nil {
			return 0, err
		}
	}
	// the commits of now: one that is approved before the run starts is not its
	var commit, fleetCommit string
	var none bool
	if err := tx.QueryRow(ctx, `SELECT p.approved, coalesce(q.approved, ''), p.url <> '' AND p.approved = '' OR coalesce(q.url <> '' AND q.approved = '', false)
		FROM projects p JOIN fleets f ON f.account = p.account AND f.id = $3 LEFT JOIN projects q ON q.account = f.account AND q.id = f.project_id
		WHERE p.account = $1 AND p.id = $2`, account, v.Project, v.Fleet).Scan(&commit, &fleetCommit, &none); err != nil {
		return 0, err
	}
	if none {
		return 0, ErrNoCommit
	}
	if a.Of != nil && (a.Of.Commit != commit || a.Of.FleetCommit != fleetCommit) {
		return 0, fmt.Errorf("%w the simulation: simulate it again", ErrMoved)
	}
	var schedule *int64
	name := ""
	if a.schedule != nil {
		schedule, name = &a.schedule.ID, a.schedule.Name
	}
	if err := tx.QueryRow(ctx, `INSERT INTO runs (account, voyage_id, voyage, mode, params, asked_by, asked_name, commit, fleet_commit, as_asked, schedule_id, schedule)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12) RETURNING id`,
		account, v.ID, v.Name, a.Mode, params, by.ID, by.Name, commit, fleetCommit, v, schedule, name).Scan(&id); err != nil || a.Key == "" {
		return id, err
	}
	// a second one at the same time waits here for the first, and finds its row
	tag, err := tx.Exec(ctx, `INSERT INTO requests AS r (account, user_id, key, hash, run) VALUES ($1, $2, $3, $4, $5)
		ON CONFLICT (account, user_id, key) DO UPDATE SET hash = excluded.hash, run = excluded.run, made_at = now() WHERE r.made_at < now() - interval '1 day'`,
		account, by.ID, a.Key, a.Hash, id)
	if err == nil && tag.RowsAffected() == 0 {
		return 0, errRepeated
	}
	return id, err
}

// queue refuses a program that has asked for too many runs which wait. Its
// requests go one after the other from here on, so that all are counted.
func queue(ctx context.Context, tx pgx.Tx, account string, program int64) error {
	var waiting int
	if err := tx.QueryRow(ctx, `SELECT id FROM users WHERE account = $1 AND id = $2 FOR NO KEY UPDATE`, account, program).Scan(&program); err != nil {
		return err
	}
	if err := tx.QueryRow(ctx, `SELECT count(*) FROM runs WHERE account = $1 AND state = 'queued' AND asked_by = $2`, account, program).Scan(&waiting); err != nil {
		return err
	}
	if waiting >= MaxQueued {
		return ErrTooMany
	}
	return nil
}

// checkParams refuses a secret that is given as text: the database holds
// references only. The error does not repeat the value.
func checkParams(params map[string]string) error {
	names := redact.New()
	for name, value := range params {
		if _, err := secret.Parse(value); err != nil && names.Sensitive(name) {
			return fmt.Errorf("the parameter %s: %w", name, ErrPlainSecret)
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

// Over says whether nothing more happens to the run, unless somebody resumes
// it.
func (r *Run) Over() bool { return r.State != Queued && r.State != Running && r.State != Waiting }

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

// RunFilter says which runs are wanted.
type RunFilter struct {
	Voyage int64  // 0: of all that the actor may see
	State  string // "": in any
	Text   string // in the voyage's name, who asked, the schedule, the message, a commit or a value; "": any
	Before int64  // older than this run; 0: from the newest on
	Limit  int
}

// Runs lists runs that the actor may see, the newest first.
func (s *Store) Runs(ctx context.Context, account string, by Actor, f RunFilter) ([]Run, error) {
	ids, all := []int64{f.Voyage}, false
	if f.Voyage != 0 {
		if _, err := s.VoyageOf(ctx, account, by, f.Voyage); err != nil {
			return nil, err
		}
	} else {
		voyages, err := s.Voyages(ctx, account, by)
		if err != nil {
			return nil, err
		}
		ids = make([]int64, len(voyages))
		for i, v := range voyages {
			ids[i] = v.ID
		}
		// also the runs of voyages that are gone
		err = s.Allowed(ctx, account, by, See, Account)
		if all = err == nil; err != nil && !errors.Is(err, ErrDenied) {
			return nil, err
		}
	}
	rows, err := s.pool.Query(ctx, `SELECT `+runColumns+` FROM runs WHERE account = $1 AND (voyage_id = ANY($2) OR $3) AND ($4 = 0 OR id < $4) AND ($5 = '' OR state = $5)
		AND ($7 = '' OR strpos(lower(concat_ws(' ', voyage, asked_name, schedule, message, commit, fleet_commit, (SELECT string_agg(value, ' ') FROM jsonb_each_text(params)))), lower($7)) > 0)
		ORDER BY id DESC LIMIT $6`,
		account, ids, all, f.Before, f.State, f.Limit, strings.ToValidUTF8(strings.ReplaceAll(f.Text, "\x00", ""), ""))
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
		return state(one(tx.Exec(ctx, `UPDATE runs SET cancel = true, state = CASE WHEN state IN ('queued', 'waiting') THEN 'aborted' ELSE state END,
			message = CASE state WHEN 'queued' THEN 'cancelled before it started' WHEN 'waiting' THEN 'cancelled while it waited for an answer' ELSE message END,
			ended_at = CASE WHEN state IN ('queued', 'waiting') THEN now() ELSE ended_at END
			WHERE account = $1 AND id = $2 AND state IN ('queued', 'waiting', 'running')`, account, id)))
	})
}

// GiveUp ends a run that was interrupted: nobody will resume it, and it no
// longer holds up its schedule. Cancel does not do this, as a program may ask
// twice when the first answer is lost.
func (s *Store) GiveUp(ctx context.Context, account string, by Actor, id int64) error {
	return s.operate(ctx, account, by, id, "give up", func(tx pgx.Tx) error {
		return state(one(tx.Exec(ctx, `UPDATE runs SET state = 'aborted', message = 'given up by ' || $3::text || CASE message WHEN '' THEN '' ELSE '; before that: ' || message END
			WHERE account = $1 AND id = $2 AND state = 'interrupted'`, account, id, by.Name)))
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
		return state(one(tx.Exec(ctx, `UPDATE runs SET state = 'queued', resume = true, rerun = $3, cancel = false, message = '', ended_at = NULL, askers = array_append(askers, asked_by), asked_by = $4, asked_name = $5
			WHERE account = $1 AND id = $2 AND state = 'interrupted'`, account, id, rerun, by.ID, by.Name)))
	})
}

// state turns "not found" into ErrState, for a change that looks for a run in
// a certain state: the run is there, but not in that state.
func state(err error) error {
	if errors.Is(err, ErrNotFound) {
		return ErrState
	}
	return err
}

// operate makes a change to a run, for somebody who may operate its voyage.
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

// HostSummary is what the operations of a run did on one host.
type HostSummary struct {
	Host       string // "-": the controller
	Operations int
	Changed    int // in a simulation, those that would change something
	Failed     int
}

// readableEvent is an event that PostgreSQL can look into: it refuses to, for
// one with \u0000 anywhere, which a host may print. An escaped backslash before
// a "u0000" stays what it is: \x01 stands for it meanwhile, which no JSON has.
const readableEvent = `replace(replace(replace(event::text, '\\', E'\x01'), '\u0000', '\ufffd'), E'\x01', '\\')::json`

// Outcome sums up the events of a run: what it did on each host, by name, and
// what the course returned, as JSON; nil for nothing. What a resumed run took
// over from before counts once. Both are empty once the events are deleted.
func (s *Store) Outcome(ctx context.Context, account string, by Actor, run int64) (hosts []HostSummary, returned json.RawMessage, err error) {
	if _, err := s.Run(ctx, account, by, run); err != nil {
		return nil, nil, err
	}
	rows, err := s.pool.Query(ctx, `SELECT coalesce(e->'attrs'->>'host', '-'), count(*),
			count(*) FILTER (WHERE e->'attrs'->>'changed' = 'true' OR e->'attrs'->>'skipped' = 'true'),
			count(*) FILTER (WHERE e->'attrs'->>'ok' = 'false')
		FROM (SELECT `+readableEvent+` AS e FROM events WHERE account = $1 AND run = $2) x
		WHERE e->>'type' = 'op.end' AND e->'attrs'->>'replayed' IS DISTINCT FROM 'true' GROUP BY 1 ORDER BY 1`, account, run)
	if err != nil {
		return nil, nil, err
	}
	if hosts, err = pgx.CollectRows(rows, pgx.RowToStructByPos[HostSummary]); err != nil {
		return nil, nil, err
	}
	err = s.pool.QueryRow(ctx, `SELECT e->'attrs'->'main' FROM (SELECT part, seq, `+readableEvent+` AS e FROM events WHERE account = $1 AND run = $2) x
		WHERE e->>'type' = 'run.end' ORDER BY part DESC, seq DESC LIMIT 1`, account, run).Scan(&returned)
	if errors.Is(err, pgx.ErrNoRows) {
		err = nil
	}
	return hosts, returned, err
}

// Actions are the events of what an operation did: what ran on its host, with the
// texts of its scripts, and what it asked services for. at is the end of the operation, or a script that
// cleaned up when the run ended. A task does one operation at a time, so they are
// those of its task since the operation began.
func (s *Store) Actions(ctx context.Context, account string, by Actor, run int64, at Place) ([]Event, error) {
	if _, err := s.Run(ctx, account, by, run); err != nil {
		return nil, err
	}
	rows, err := s.pool.Query(ctx, `WITH e AS MATERIALIZED (
			SELECT part, seq, event, r->>'type' AS type, r->>'task_id' AS task, r->'attrs'->>'script_sha256' AS hash
			FROM (SELECT part, seq, event, `+readableEvent+` AS r FROM events WHERE account = $1 AND run = $2 AND part = $3 AND seq <= $4) x),
		op AS MATERIALIZED (SELECT o.type, o.task, (SELECT max(b.seq) FROM e b WHERE b.type = 'op.start' AND b.task IS NOT DISTINCT FROM o.task) AS began
			FROM e o WHERE o.seq = $4),
		ran AS MATERIALIZED (SELECT e.seq, e.hash FROM e, op WHERE e.type IN ('exec', 'request') AND e.task IS NOT DISTINCT FROM op.task
			AND (op.type = 'exec' AND e.seq = $4 OR op.type = 'op.end' AND e.seq > op.began))
		SELECT part, seq, event FROM e
		WHERE seq IN (SELECT seq FROM ran) OR type = 'script' AND hash IN (SELECT hash FROM ran) ORDER BY seq`, account, run, at.Part, at.Seq)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowToStructByPos[Event])
}

// Place is where a reader of the events of a run is: at the last one that it
// had. The zero value is before all of them.
type Place struct {
	Part int
	Seq  int64
}

// String is the place as a client keeps it.
func (p Place) String() string { return fmt.Sprintf("%d.%d", p.Part, p.Seq) }

var place = regexp.MustCompile(`^(\d{1,9})\.(\d{1,18})$`)

// ParsePlace reads what String gave.
func ParsePlace(text string) (p Place, err error) {
	m := place.FindStringSubmatch(text)
	if m == nil {
		return p, errors.New("want the id of an event, such as 1.42")
	}
	// they fit: the pattern counts the digits
	p.Part, _ = strconv.Atoi(m[1])
	p.Seq, _ = strconv.ParseInt(m[2], 10, 64)
	return p, nil
}

// How often Follow looks for something new, and how much it takes at once.
const (
	followEvery = 500 * time.Millisecond
	followMost  = 500
)

// Follow gives f the events of a run after a place as they come, with the run
// as it is then: at once, and then twice a second also when there is nothing
// new, so that f can see to its reader. over says that nothing follows, and
// Follow ends with it, or with an error of f. The rights of the actor count
// each time.
func (s *Store) Follow(ctx context.Context, account string, by Actor, run int64, from Place, f func(r *Run, events []Event, over bool) error) error {
	for {
		// the state first: the events of a run that is over are all there
		r, err := s.Run(ctx, account, by, run)
		if err != nil {
			return err
		}
		events, err := s.Events(ctx, account, by, run, from.Part, from.Seq, followMost)
		if err != nil {
			return err
		}
		if n := len(events); n > 0 {
			from = Place{events[n-1].Part, events[n-1].Seq}
		}
		over := len(events) == 0 && r.Over()
		if err := f(r, events, over); err != nil || over {
			return err
		}
		if len(events) > 0 {
			continue
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(followEvery):
		}
	}
}
