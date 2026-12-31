// Package dbos records runs in PostgreSQL with DBOS Transact, so that a run
// that stopped can go on (.specs/sidera-durability.md). It is the only
// package that imports DBOS.
//
// A run is a workflow, and so is each task of it. DBOS keeps their steps and
// finds the workflows that did not end; the bodies run where the scheduler
// runs them, again on resume, with the recorded outcomes of their steps.
package dbos

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"runtime"
	"strings"
	"sync"
	"time"

	sdk "github.com/dbos-inc/dbos-transact-golang/dbos"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/dihedron/sidera/internal/durability"
)

const (
	appName     = "sidera"
	mainTask    = "main"
	runName     = "sidera.run"
	taskName    = "sidera.task"
	startSuffix = " (start)"
	// foundMark is ahead of the call site in the record of a start that can be
	// found again (durability.StepSpec.Found); no path has it.
	foundMark = "\x00"
	endStep   = "end"
)

// Config says where runs are recorded.
type Config struct {
	URL      string // state.url
	Password string // state.password
	Key      []byte // state.key, KeySize bytes
	Schema   string // the schema of the tables; "sidera" if empty
	// NoMigrate leaves making the tables to an administrator.
	NoMigrate bool
	// Grace is how long a step waits for a database that does not answer
	// before the run ends as interrupted; a minute if 0.
	Grace time.Duration
	// Keep is how long the records of a run that ended stay; Start removes
	// older ones. They stay forever if 0.
	Keep time.Duration
	// Watch is how often the lock on the run is checked; 5 seconds if 0.
	Watch time.Duration
	Log   *slog.Logger
}

// filled is the configuration with its defaults.
func (cfg Config) filled() Config {
	if cfg.Log == nil {
		cfg.Log = slog.New(slog.DiscardHandler)
	}
	if cfg.Schema == "" {
		cfg.Schema = "sidera"
	}
	if cfg.Grace <= 0 {
		cfg.Grace = time.Minute
	}
	if cfg.Watch <= 0 {
		cfg.Watch = 5 * time.Second
	}
	return cfg
}

// Errors of Resume.
var (
	ErrUnknownRun = errors.New("no such run in the database")
	ErrRunEnded   = errors.New("the run ended: there is nothing to resume")
	ErrRunExists  = errors.New("the database has this run already")
)

// InFlight is an operation that had started when its run stopped, and is not
// safe to run twice.
type InFlight struct{ Task, Op, Host, Site string }

// inFlight describes a step by its name in the store.
func inFlight(task, name, site string) InFlight {
	op, host, _ := strings.Cut(name, "@")
	return InFlight{Task: task, Op: op, Host: host, Site: site}
}

// InFlightError stops a resume before it begins, or when an operation that
// could be found again is not.
type InFlightError struct{ Steps []InFlight }

// Error lists the operations, with their host and the line that called them,
// since a person must now find out what they did.
func (e *InFlightError) Error() string {
	var b strings.Builder
	b.WriteString("the run stopped during operations that are not safe to repeat, and may have been done:")
	for _, s := range e.Steps {
		fmt.Fprintf(&b, "\n  %s", s.Op)
		if s.Host != "" {
			fmt.Fprintf(&b, " on %s", s.Host)
		}
		fmt.Fprintf(&b, ", called at %s (task %s)", s.Site, s.Task)
	}
	return b.String()
}

// step is a recorded step.
type step struct {
	name    string
	outcome []byte
	started bool // it has a start of its own, a DBOS step before it
}

// task is what is known of a task: its records from an earlier part of the
// run, and its workflow in this one. It is used by one goroutine at a time.
type task struct {
	id      string
	steps   []step
	pending string // the start of a step without its outcome
	found   bool   // that step can be found again
	known   bool   // it has a workflow from an earlier part of the run
	ended   bool

	ready chan sdk.Context // the context of its workflow, once DBOS runs it
	ctx   sdk.Context
	over  chan struct{} // closed when the workflow may end
}

// Store records one run.
type Store struct {
	cfg    Config
	runID  string
	closed sync.Once
	seal   sealer
	pool   *pgxpool.Pool
	conn   *pgx.Conn // holds the lock on the run
	root   sdk.Context
	stop   context.CancelFunc // ends the watch on the lock
	quit   chan struct{}      // closed by Close: workflows not over stay unfinished
	wg     sync.WaitGroup

	mu    sync.Mutex
	tasks map[string]*task
	run   context.Context
	end   context.CancelCauseFunc
	rerun bool  // a person said to begin again what was cut short
	lost  error // set before Run: the reason to end it at once
}

var _ durability.Durability = (*Store)(nil)

// Start opens the database for a new run. header is recorded with it, sealed,
// and comes back from Resume.
func Start(ctx context.Context, cfg Config, runID string, header []byte) (*Store, error) {
	s, err := begun(ctx, cfg, runID, header)
	return s, away(ctx, err)
}

func begun(ctx context.Context, cfg Config, runID string, header []byte) (*Store, error) {
	s, err := open(ctx, cfg, runID)
	if err != nil {
		return nil, err
	}
	fail := func(err error) (*Store, error) { return nil, errors.Join(err, s.Close()) }
	known, err := s.workflows()
	if err != nil {
		return fail(err)
	}
	if len(known) > 0 {
		return fail(fmt.Errorf("run %s: %w", runID, ErrRunExists))
	}
	if err := sdk.Launch(s.root); err != nil {
		return fail(fmt.Errorf("state: %w", err))
	}
	if s.cfg.Keep > 0 {
		s.purge(s.cfg.Keep)
	}
	m := s.task(mainTask)
	if err := s.begin(m, s.seal.seal(s.place(mainTask, 0, "run", ""), header)); err != nil {
		return fail(err)
	}
	return s, nil
}

// Resume opens the database for a run that stopped, and returns its header.
// Every record is opened first: nothing starts on records that were changed.
// An operation in flight is an *InFlightError, unless rerun is set.
func Resume(ctx context.Context, cfg Config, runID string, rerun bool) (*Store, []byte, error) {
	s, header, err := resumed(ctx, cfg, runID, rerun)
	return s, header, away(ctx, err)
}

func resumed(ctx context.Context, cfg Config, runID string, rerun bool) (*Store, []byte, error) {
	s, err := open(ctx, cfg, runID)
	if err != nil {
		return nil, nil, err
	}
	header, err := s.load(rerun)
	if err == nil {
		if err = sdk.Launch(s.root); err != nil {
			err = fmt.Errorf("state: %w", err)
		}
	}
	if err != nil {
		return nil, nil, errors.Join(err, s.Close())
	}
	return s, header, nil
}

// open connects to the store for one run. The ID cannot have a slash, which
// divides it from the task in the names of the workflows.
func open(ctx context.Context, cfg Config, runID string) (*Store, error) {
	if runID == "" || strings.Contains(runID, "/") {
		return nil, fmt.Errorf("invalid run ID %q", runID)
	}
	seal, err := newSealer(cfg.Key)
	if err != nil {
		return nil, err
	}
	s, err := connect(ctx, cfg.filled(), runID)
	if err != nil {
		return nil, err
	}
	s.seal = seal
	return s, nil
}

// connect takes the lock on a run and prepares DBOS for it.
func connect(ctx context.Context, cfg Config, runID string) (*Store, error) {
	pc, err := PoolConfig(cfg.URL, cfg.Password)
	if err != nil {
		return nil, err
	}
	conn, err := lock(ctx, pc.ConnConfig, runID)
	if err != nil {
		return nil, err
	}
	// from here on, the database outlives a cancelled run: its last records
	// are still to be written
	life := context.WithoutCancel(ctx)
	pool, err := pgxpool.NewWithConfig(life, pc)
	if err != nil {
		_ = conn.Close(life)
		return nil, fmt.Errorf("state: %w", err)
	}
	s := &Store{cfg: cfg, runID: runID, pool: pool, conn: conn, quit: make(chan struct{}), tasks: map[string]*task{}, stop: func() {}}
	unlock, err := migrating(ctx, conn)
	if err != nil {
		return nil, errors.Join(err, s.Close())
	}
	s.root, err = newContext(life, cfg, pool, runID)
	unlock()
	if err != nil {
		return nil, errors.Join(err, s.Close())
	}
	sdk.RegisterWorkflow(s.root, s.runWorkflow, sdk.WithWorkflowName(runName))
	sdk.RegisterWorkflow(s.root, s.taskWorkflow, sdk.WithWorkflowName(taskName))
	watched, stop := context.WithCancel(life)
	s.stop = stop
	s.wg.Go(func() { watch(watched, conn, cfg.Watch, s.interrupt) })
	return s, nil
}

// newContext starts DBOS on the pool, as a client that knows a single run: it
// never takes up the work of another.
func newContext(ctx context.Context, cfg Config, pool *pgxpool.Pool, runID string) (sdk.Context, error) {
	ignoreEnv()
	c, err := sdk.NewContext(ctx, sdk.Config{
		AppName:        appName,
		SystemDBPool:   pool,
		DatabaseSchema: cfg.Schema,
		SkipMigrations: cfg.NoMigrate,
		Serializer:     asIs{},
		Logger:         slog.New(quiet{cfg.Log.Handler()}),
		// a process only ever picks up the workflows of its own run
		ApplicationVersion: runID,
		ExecutorID:         runID,
	})
	if err != nil {
		return nil, fmt.Errorf("state: %w", err)
	}
	return c, nil
}

// quiet passes on DBOS's warnings and errors only.
type quiet struct{ slog.Handler }

func (q quiet) Enabled(ctx context.Context, l slog.Level) bool {
	return l >= slog.LevelWarn && q.Handler.Enabled(ctx, l)
}
func (q quiet) WithAttrs(a []slog.Attr) slog.Handler { return quiet{q.Handler.WithAttrs(a)} }
func (q quiet) WithGroup(n string) slog.Handler      { return quiet{q.Handler.WithGroup(n)} }

func (s *Store) place(taskID string, position int, kind, name string) place {
	return place{Run: s.runID, Task: taskID, Position: position, Kind: kind, Name: name}
}

// workflowID is the name of a task's workflow: the run for the main task, and
// the run and the task for the others.
func (s *Store) workflowID(taskID string) string {
	if taskID == mainTask {
		return s.runID
	}
	return s.runID + "/" + taskID
}

// task is what the store knows about the task id, made at its first use.
func (s *Store) task(id string) *task {
	s.mu.Lock()
	defer s.mu.Unlock()
	t, ok := s.tasks[id]
	if !ok {
		t = &task{id: id, ready: make(chan sdk.Context, 1), over: make(chan struct{})}
		s.tasks[id] = t
	}
	return t
}

// workflows are those of this run, with their input and without their output.
func (s *Store) workflows() ([]sdk.WorkflowStatus, error) {
	ws, err := sdk.ListWorkflows(s.root, sdk.WithFilterAppVersion(s.runID), sdk.WithFilterLoadInput(true), sdk.WithFilterLoadOutput(false))
	if err != nil {
		return nil, fmt.Errorf("state: %w", err)
	}
	return ws, nil
}

// load reads and opens the records of the run.
func (s *Store) load(rerun bool) (header []byte, err error) {
	ws, err := s.workflows()
	if err != nil {
		return nil, err
	}
	found := false
	flight := &InFlightError{}
	s.rerun = rerun
	for _, w := range ws {
		id := mainTask
		if w.ID != s.runID {
			var ok bool
			if id, ok = strings.CutPrefix(w.ID, s.runID+"/"); !ok {
				return nil, fmt.Errorf("run %s: unexpected workflow %q", s.runID, w.ID)
			}
		} else {
			found = true
			in, _ := w.Input.(string)
			if header, err = s.seal.open(s.place(mainTask, 0, "run", ""), in); err != nil {
				return nil, fmt.Errorf("run %s: %w", s.runID, err)
			}
		}
		t := s.task(id)
		t.known = true
		if err := s.loadTask(t, w.ID, flight); err != nil {
			return nil, fmt.Errorf("run %s, task %s: %w", s.runID, id, err)
		}
	}
	switch {
	case !found:
		return nil, fmt.Errorf("run %s: %w", s.runID, ErrUnknownRun)
	case s.task(mainTask).ended:
		return nil, fmt.Errorf("run %s: %w", s.runID, ErrRunEnded)
	case len(flight.Steps) > 0 && !rerun:
		return nil, flight
	}
	return header, nil
}

// loadTask reads the records of a task into t, in order. Each must open at
// the place where it is found, so one that was changed, moved, added or taken
// away is an error. An operation that is not safe to repeat has a record of
// its start before that of its outcome; a start without an outcome was under
// way when the run stopped, and is added to flight.
func (s *Store) loadTask(t *task, workflowID string, flight *InFlightError) error {
	rows, err := sdk.GetWorkflowSteps(s.root, workflowID, sdk.WithStepsLoadOutput(true))
	if err != nil {
		return fmt.Errorf("state: %w", err)
	}
	var started InFlight
	for i, row := range rows {
		if row.StepID != i {
			return fmt.Errorf("record %d is missing", i)
		}
		out, _ := row.Output.(string)
		pos := len(t.steps)
		if name, ok := strings.CutSuffix(row.StepName, startSuffix); ok && t.pending == "" && !t.ended {
			b, err := s.seal.open(s.place(t.id, pos, "start", name), out)
			if err != nil {
				return fmt.Errorf("record %d: %w", i, err)
			}
			site, found := strings.CutPrefix(string(b), foundMark)
			t.pending, t.found, started = name, found, inFlight(t.id, name, site)
			continue
		}
		if t.ended || t.pending != "" && t.pending != row.StepName {
			return fmt.Errorf("record %d (%s) is out of place", i, row.StepName)
		}
		kind := "step"
		if row.StepName == endStep {
			kind = "end"
		}
		b, err := s.seal.open(s.place(t.id, pos, kind, row.StepName), out)
		if err != nil {
			return fmt.Errorf("record %d: %w", i, err)
		}
		if kind == "end" {
			t.ended = true
			continue
		}
		t.steps = append(t.steps, step{name: row.StepName, outcome: b, started: t.pending != ""})
		t.pending = ""
	}
	if t.pending != "" && !t.found {
		flight.Steps = append(flight.Steps, started)
	}
	return nil
}

func (s *Store) runWorkflow(c sdk.Context, _ string) (string, error)  { return s.workflow(c) }
func (s *Store) taskWorkflow(c sdk.Context, _ string) (string, error) { return s.workflow(c) }

// workflow is every workflow of a run: it lends its context to the task, and
// stays until the task is over. If the run is interrupted it does not return,
// and DBOS finds it unfinished, as after a crash.
func (s *Store) workflow(c sdk.Context) (string, error) {
	id, err := sdk.GetWorkflowID(c)
	if err != nil {
		return "", err
	}
	name := mainTask
	if id != s.runID {
		name = strings.TrimPrefix(id, s.runID+"/")
	}
	t := s.task(name)
	select {
	case t.ready <- c:
	default: // the task has its context: this would be a second execution
	}
	select {
	case <-t.over:
		return "", nil
	case <-s.quit:
		runtime.Goexit()
		return "", nil
	}
}

// begin waits for the workflow of t, which it starts unless DBOS does so for
// a task of an earlier part of the run.
func (s *Store) begin(t *task, input string) error {
	if !t.known {
		fn := s.taskWorkflow
		if t.id == mainTask {
			fn = s.runWorkflow
		}
		if _, err := sdk.RunWorkflow(s.root, fn, input, sdk.WithWorkflowID(s.workflowID(t.id))); err != nil {
			return fmt.Errorf("state: %w", err)
		}
	}
	timeout := time.NewTimer(s.cfg.Grace)
	defer timeout.Stop()
	select {
	case t.ctx = <-t.ready:
		return nil
	case <-timeout.C:
		return fmt.Errorf("state: task %s was not taken up within %s", t.id, s.cfg.Grace)
	}
}

// Interrupted tells whether the run stopped before its end, for whatever
// reason: it can be resumed.
func (s *Store) Interrupted() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return !s.tasks[mainTask].ended
}

// Last is the last recorded step of the main task, and its name; "" if there
// is none.
func (s *Store) Last() (durability.StepKey, string) {
	t := s.task(mainTask)
	n := len(t.steps) - 1
	if n < 0 {
		return durability.StepKey{}, ""
	}
	return durability.StepKey{TaskID: mainTask, Position: n}, t.steps[n].name
}

// interrupt ends the run: nothing is recorded any more.
func (s *Store) interrupt(err error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.lost == nil {
		s.lost = err
	}
	if s.end != nil {
		s.end(s.lost)
	}
}

// record writes one DBOS step of t.
func (s *Store) record(t *task, name, sealed string) error {
	done := make(chan error, 1)
	go func() {
		got, err := sdk.RunAsStep(t.ctx, func(context.Context) (string, error) { return sealed, nil }, sdk.WithStepName(name))
		if err == nil && got != sealed {
			err = errors.New("the database has another record in its place")
		}
		done <- err
	}()
	timeout := time.NewTimer(s.cfg.Grace)
	defer timeout.Stop()
	var err error
	select {
	case err = <-done:
	case <-timeout.C:
		err = fmt.Errorf("no answer within %s", s.cfg.Grace)
	}
	if err != nil {
		err = fmt.Errorf("state: cannot record %s of task %s: %w", name, t.id, err)
		s.interrupt(err)
	}
	return err
}

// skip steps over a DBOS step that is recorded.
func (s *Store) skip(t *task, name string) error {
	_, err := sdk.RunAsStep(t.ctx, func(context.Context) (string, error) {
		return "", errors.New("the record is gone")
	}, sdk.WithStepName(name))
	if err != nil {
		err = fmt.Errorf("state: replay %s of task %s: %w", name, t.id, err)
		s.interrupt(err)
	}
	return err
}

// Run runs main as the run.
func (s *Store) Run(ctx context.Context, _ durability.RunSpec, main func(context.Context) (durability.Value, error)) (durability.Value, error) {
	run, end := context.WithCancelCause(ctx)
	defer end(nil)
	s.mu.Lock()
	s.run, s.end = run, end
	if s.lost != nil {
		end(s.lost)
	}
	s.mu.Unlock()
	t := s.task(mainTask)
	if t.ctx == nil {
		if err := s.begin(t, ""); err != nil {
			return nil, err
		}
	}
	v, err := main(run)
	if run.Err() == nil {
		result := "ok"
		if err != nil {
			result = "failed"
		}
		_ = s.finish(t, result) // interrupts the run, if it fails
	}
	if run.Err() != nil {
		return nil, errors.Join(context.Cause(run), err)
	}
	// tasks of an earlier part that this one did not need
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, t := range s.tasks {
		select {
		case <-t.over:
		default:
			close(t.over)
		}
	}
	return v, err
}

// finish records that a task ended, and lets its workflow end.
func (s *Store) finish(t *task, result string) error {
	if err := s.record(t, endStep, s.seal.seal(s.place(t.id, len(t.steps), "end", endStep), []byte(result))); err != nil {
		return err
	}
	t.ended = true
	close(t.over)
	return nil
}

// Task runs body as a task of the run.
func (s *Store) Task(ctx context.Context, id string, body func(context.Context) (durability.Value, error)) (durability.Value, error) {
	if s.run.Err() != nil {
		return body(ctx) // it finds out itself, and nothing is recorded
	}
	t := s.task(id)
	replay := t.ended
	if !replay {
		if err := s.begin(t, ""); err != nil {
			s.interrupt(err)
			return nil, err
		}
	}
	v, err := body(ctx)
	if !replay && s.run.Err() == nil {
		if err := s.finish(t, ""); err != nil {
			return nil, err
		}
	}
	return v, err
}

// State tells what is recorded of a step.
func (s *Store) State(key durability.StepKey) durability.StepState {
	t := s.task(key.TaskID)
	switch {
	case key.Position < len(t.steps):
		return durability.StepRecorded
	case t.ended:
		return durability.StepBeyond
	case t.pending != "" && t.found && !s.rerun:
		return durability.StepStarted
	}
	return durability.StepNew
}

// stepName is the name of a step in the store: the operation, and its host if
// it has one.
func stepName(st durability.StepSpec) string {
	if st.Host == "" {
		return st.Name
	}
	return st.Name + "@" + st.Host
}

// Begin records that a step starts.
func (s *Store) Begin(st durability.StepSpec) error {
	t, name := s.task(st.Key.TaskID), stepName(st)
	if s.run.Err() != nil {
		return context.Cause(s.run)
	}
	if t.pending == name { // run again, or found again
		return nil
	}
	site := st.Site
	if st.Found {
		site = foundMark + site
	}
	if err := s.record(t, name+startSuffix, s.seal.seal(s.place(t.id, st.Key.Position, "start", name), []byte(site))); err != nil {
		return err
	}
	t.pending = name
	return nil
}

// Step returns the recorded outcome of a step, or makes it and records it.
func (s *Store) Step(ctx context.Context, st durability.StepSpec, call func(context.Context) (durability.Result, error)) (durability.Result, error) {
	t, name := s.task(st.Key.TaskID), stepName(st)
	diverged := func(got string) error {
		err := fmt.Errorf("the run does not go as recorded: step %s was %s, and is %s now", st.Key, got, name)
		s.interrupt(err)
		return err
	}
	switch s.State(st.Key) {
	case durability.StepBeyond:
		return nil, durability.ErrEnded
	case durability.StepRecorded:
		return s.replay(t, st, name, diverged)
	}
	if t.pending != "" {
		if t.pending != name {
			return nil, diverged(t.pending)
		}
		if err := s.skip(t, name+startSuffix); err != nil {
			return nil, err
		}
	}
	v, err := call(ctx)
	if errors.Is(err, durability.ErrInDoubt) {
		err = &InFlightError{Steps: []InFlight{inFlight(t.id, name, st.Site)}}
		s.interrupt(err)
	}
	if err != nil && s.run.Err() != nil {
		return nil, err // interrupted: it is not known how the step ended
	}
	b, encErr := st.Encode(v, err)
	if encErr != nil {
		v, err = nil, fmt.Errorf("task %s: %s: %w", t.id, name, encErr)
		if b, encErr = st.Encode(nil, err); encErr != nil {
			return nil, errors.Join(err, encErr)
		}
	}
	if recErr := s.record(t, name, s.seal.seal(s.place(t.id, st.Key.Position, "step", name), b)); recErr != nil {
		return nil, recErr
	}
	t.steps, t.pending = append(t.steps, step{name: name}), ""
	return v, err
}

// replay gives the recorded outcome of a step instead of running it. The
// course must ask for the same step as it did then, or diverged makes the
// error. DBOS counts the steps too, so it is taken past those of the record;
// a task that had ended has no workflow to keep in step.
func (s *Store) replay(t *task, st durability.StepSpec, name string, diverged func(string) error) (durability.Result, error) {
	rec := t.steps[st.Key.Position]
	if rec.name != name {
		return nil, diverged(rec.name)
	}
	if !t.ended {
		if rec.started {
			if err := s.skip(t, name+startSuffix); err != nil {
				return nil, err
			}
		}
		if err := s.skip(t, name); err != nil {
			return nil, err
		}
	}
	v, stepErr, err := st.Decode(rec.outcome)
	if err != nil {
		err = fmt.Errorf("task %s: step %d (%s): %w", t.id, st.Key.Position, name, err)
		s.interrupt(err)
		return nil, err
	}
	return v, stepErr
}

// Name is "postgres".
func (*Store) Name() string { return "postgres" }

// Close leaves the database. What did not end can be resumed.
func (s *Store) Close() (err error) {
	s.closed.Do(func() { err = s.close() })
	return err
}

// close ends the workflows, then DBOS, and only then the connection that
// holds the lock of the run.
func (s *Store) close() error {
	s.stop()
	s.wg.Wait()
	close(s.quit)
	var errs []error
	if s.root != nil {
		if err := sdk.Shutdown(s.root, 10*time.Second); err != nil {
			errs = append(errs, fmt.Errorf("state: %w", err))
		}
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	// last, so that nobody resumes the run while this process still writes
	_ = s.conn.Close(ctx) // a broken connection holds no lock
	s.pool.Close()
	return errors.Join(errs...)
}
