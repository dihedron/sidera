// Package worker does the runs that people ask "sidera serve" for: each is a
// child process, whose events go to the database (.specs/sidera-serve.md
// §4.2).
package worker

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
	"sync"
	"time"

	"github.com/dihedron/sidera/internal/durability/dbos"
	"github.com/dihedron/sidera/internal/module"
	"github.com/dihedron/sidera/internal/plugin"
	"github.com/dihedron/sidera/internal/serve/store"
)

// Options say what a worker does.
type Options struct {
	Store   *store.Store
	Account string
	// Command starts a child, which calls Child.
	Command []string
	// AtOnce is how many runs go on at once.
	AtOnce int
	// State is the database that records runs, so that they can be resumed.
	State, Password string
	Key             []byte
	// Dir has the files of the projects from Git.
	Dir    string
	Log    *slog.Logger
	Stderr io.Writer   // of the children
	Git    *module.Git // nil for the git of this machine
	// Allow says which plugins may start, by the lockfile of a project; nil:
	// all that are installed may.
	Allow func(plugin.Pin) error
	// Keep is how long the events of a run stay after its end; 0 for ever.
	Keep time.Duration
	// Records is how long what a run would need to be resumed stays after its
	// end; 0 for a week.
	Records time.Duration
	// Notices tells people what happens; nil: nobody is told.
	Notices Notifier
	// Agent is the socket of the SPIFFE agent that gives runs an identity, and
	// Processes tells it which run a process is; "" and nil for none.
	Agent     string
	Processes *Processes
}

const (
	poll   = time.Second            // for new runs, and for a request to cancel
	flush  = 250 * time.Millisecond // of events to the database
	rescue = 5 * time.Second        // for the runs of workers that are gone, and the schedules that are due
	most   = 1000                   // events that wait; then the run does

	// recordsFor is how long the records of a run stay after its end, of which
	// only a run that can be resumed has a use: as state.keep of sidera.yaml.
	recordsFor = 7 * 24 * time.Hour
)

// Run does runs until ctx ends. It stops those that still go on, and leaves
// them to be resumed by the next worker.
func Run(ctx context.Context, o Options) error {
	for {
		err := o.serve(ctx)
		if ctx.Err() != nil {
			return nil
		}
		o.Log.Error("the worker lost its database, and starts again", "error", err)
		select {
		case <-ctx.Done():
			return nil
		case <-time.After(poll):
		}
	}
}

// serve is the life of one store.Worker. Its runs have stopped when it
// returns.
func (o Options) serve(ctx context.Context) error {
	w, err := o.Store.Worker(ctx)
	if err != nil {
		return err
	}
	defer w.Close()
	var runs sync.WaitGroup
	defer runs.Wait()
	ctx, stop := context.WithCancel(ctx)
	defer stop()
	runs.Go(func() { o.answer(ctx, w) })
	runs.Go(func() { o.look(ctx, w) })
	runs.Go(func() { o.expire(ctx, w) })
	runs.Go(func() { o.tell(ctx, w) })
	slots := make(chan struct{}, o.AtOnce)
	tick := time.NewTicker(poll)
	defer tick.Stop()
	var recovered time.Time
	for {
		if err := alive(ctx, w); err != nil {
			return err
		}
		if time.Since(recovered) >= rescue {
			n, err := w.Recover(ctx, o.Account)
			if err != nil {
				return err
			}
			if n > 0 {
				o.Log.Warn("took over the runs of a worker that is gone", "runs", n)
			}
			late, err := w.Overdue(ctx, o.Account)
			if err != nil {
				return err
			}
			if late > 0 {
				o.Log.Info("nobody answered the questions of runs in time", "runs", late)
			}
			if _, err := w.Remind(ctx, o.Account); err != nil {
				return err
			}
			if err := o.come(ctx, w); err != nil {
				return err
			}
			recovered = time.Now()
		}
		for free := true; free; {
			select {
			case slots <- struct{}{}:
			default:
				free = false
				continue
			}
			j, err := w.Take(ctx, o.Account)
			if err != nil {
				return err
			}
			if j == nil {
				<-slots
				break
			}
			runs.Go(func() {
				defer func() { <-slots }()
				o.follow(ctx, w, j)
			})
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-tick.C:
		}
	}
}

// come asks for the runs of all schedules whose time has come.
func (o Options) come(ctx context.Context, w *store.Worker) error {
	for {
		c, err := w.Come(ctx, o.Account)
		if err != nil || c == nil {
			return err
		}
		log := o.Log.With("voyage", c.Schedule.VoyageName, "schedule", c.Schedule.Name)
		switch {
		case c.Err != nil:
			log.Error("a schedule could not ask for its run", "error", c.Err)
		case c.Run == 0:
			log.Warn("a schedule started nothing", "why", c.Why)
		default:
			log.Info("a schedule asked for a run", "run", c.Run)
		}
	}
}

// alive tells the store that the worker is alive, within ten seconds.
func alive(ctx context.Context, w *store.Worker) error {
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	return w.Alive(ctx)
}

// follow does one run and records it.
func (o Options) follow(ctx context.Context, w *store.Worker, j *store.Job) {
	log := o.Log.With("run", j.ID, "run_id", j.RunID, "part", j.Part)
	run, stop := context.WithCancel(ctx)
	defer stop()
	lines, err := o.child(run, j)
	if err != nil {
		if ctx.Err() == nil {
			e := &end{State: store.Failed, Message: "the run did not start: " + err.Error()}
			if j.Resume && j.Mode == store.Apply {
				e.State = store.Interrupted // it can still be resumed
			}
			o.end(ctx, w, j, e, nil, log)
		}
		return
	}
	log.Info("a run starts", "voyage", j.Voyage, "mode", j.Mode, "by", j.AskedName)
	var events []store.Event
	var ended *end
	tick := time.NewTicker(flush)
	defer tick.Stop()
	last := time.Now()
	for ended == nil {
		in := lines
		if len(events) >= most {
			in = nil
		}
		select {
		case l := <-in:
			if l.End != nil {
				ended = l.End
				break
			}
			var e struct{ Seq int64 }
			if err := json.Unmarshal(l.Event, &e); err != nil {
				log.Error("an event is not JSON", "error", err)
				continue
			}
			events = append(events, store.Event{Part: j.Part, Seq: e.Seq, Event: l.Event})
		case <-tick.C:
			if len(events) == 0 && time.Since(last) < poll {
				continue
			}
			last = time.Now()
			cancel, err := w.Append(context.WithoutCancel(ctx), o.Account, j.ID, events)
			switch {
			case errors.Is(err, store.ErrState):
				log.Error("the run is another worker's now")
				stop()
				for l := range lines { // until its end
					if l.End != nil {
						return
					}
				}
			case err != nil:
				log.Error("events are not recorded yet", "error", err)
				if ctx.Err() != nil {
					events = nil // nobody will take them: the run can still stop
				}
			default:
				events = nil
			}
			if cancel {
				stop()
			}
		}
	}
	o.end(ctx, w, j, ended, events, log)
}

// end records the end of a run, however long the database takes to answer; a
// worker that stops waits for half a minute.
func (o Options) end(ctx context.Context, w *store.Worker, j *store.Job, e *end, events []store.Event, log *slog.Logger) {
	var stopped time.Time
	for !o.finish(ctx, w, j, e, events, log) { // which may itself wait for the database
		switch {
		case ctx.Err() == nil:
		case stopped.IsZero():
			stopped = time.Now()
		case time.Since(stopped) > 30*time.Second:
			return
		}
		time.Sleep(poll)
	}
}

// finish says whether there is nothing left to do for a run that ended.
func (o Options) finish(ctx context.Context, w *store.Worker, j *store.Job, e *end, events []store.Event, log *slog.Logger) bool {
	on := context.WithoutCancel(ctx)
	if ctx.Err() != nil && (e.Away || e.State == store.Interrupted || j.Mode == store.Simulate && e.State == store.Aborted) {
		// the worker stopped it, not a person: it stays this worker's, and
		// so the next one resumes it
		if _, err := w.Append(on, o.Account, j.ID, events); err != nil {
			log.Error("the last events of a run are lost", "error", err)
		}
		log.Info("a run waits for the next worker")
		return true
	}
	if e.Away {
		// the course is not to blame: a run that somebody asked for does not
		// end because the database moved to another machine at that moment
		again, err := w.Again(on, o.Account, j.ID, events)
		if err != nil && !errors.Is(err, store.ErrState) {
			log.Error("a run is not back in the queue yet", "error", err)
			return false
		}
		if again {
			log.Warn("a run starts again, as nothing of it was done", "error", e.Message)
			return true
		}
	}
	var err error
	if e.Question != nil {
		err = w.Wait(on, o.Account, j.ID, *e.Question, e.Changed, events)
	} else {
		err = w.Finish(on, o.Account, j.ID, e.State, e.Message, e.Changed, events)
	}
	switch {
	case err == nil:
		log.Info("a run ended", "state", e.State, "changed", e.Changed)
		if e.State != store.Interrupted && e.State != store.Waiting {
			if err := errors.Join(os.RemoveAll(filepath.Join(o.dir(j), j.RunID)), os.RemoveAll(o.hosts(j))); err != nil {
				log.Error("files of a run stay", "error", err)
			}
		}
		return true
	case errors.Is(err, store.ErrState):
		log.Error("the run is another worker's now")
		return true
	default:
		log.Error("the end of a run is not recorded yet", "error", err)
		return false
	}
}

// dir has the files of the runs of a project. A resumed run finds them again,
// also on another machine that has the project at another place.
func (Options) dir(j *store.Job) string { return filepath.Join(j.Directory, ".sidera", "serve") }

func (o Options) hosts(j *store.Job) string { return filepath.Join(o.dir(j), j.RunID+".json") }

// child starts a process for a run. The channel gives what it writes, always
// with an end; it stops when ctx ends.
func (o Options) child(ctx context.Context, j *store.Job) (<-chan line, error) {
	if err := o.checkouts(ctx, j); err != nil {
		return nil, err
	}
	if err := o.allowed(j.Directory); err != nil {
		return nil, err
	}
	s := &spec{Job: j, Dir: o.dir(j), State: o.State, Password: o.Password, Key: o.Key, Agent: o.Agent}
	if err := os.MkdirAll(s.Dir, 0o700); err != nil {
		return nil, err
	}
	if j.Hosts != nil {
		s.Hosts = o.hosts(j)
		if err := os.WriteFile(s.Hosts, j.Hosts, 0o600); err != nil {
			return nil, err
		}
	}
	simulation := j.Mode == store.Simulate
	return o.start(ctx, s, func(why error) *end {
		e := &end{State: store.Interrupted, Message: fmt.Sprintf("the process of the run ended before the run: %v", why)}
		if simulation {
			e.State = store.Failed
		}
		return e
	})
}

// start starts a child for s. lost is its end, if it does not tell of it.
func (o Options) start(ctx context.Context, s *spec, lost func(error) *end) (<-chan line, error) {
	cmd := exec.CommandContext(ctx, o.Command[0], o.Command[1:]...) //nolint:gosec // this binary
	cmd.Stderr = o.Stderr
	stdin, err := cmd.StdinPipe()
	if err != nil {
		return nil, err
	}
	// the end of its input stops it, here and when this process dies
	cmd.Cancel = stdin.Close
	cmd.WaitDelay = grace + 5*time.Second
	r, out := io.Pipe()
	cmd.Stdout = out
	if err := cmd.Start(); err != nil {
		return nil, err
	}
	o.Processes.add(cmd.Process, s.Job) // before it knows what to do, and so before it asks
	waited := make(chan error, 1)
	go func() {
		err := json.NewEncoder(stdin).Encode(s) //nolint:gosec // to our own child, and nowhere else
		err = errors.Join(err, cmd.Wait())
		o.Processes.remove(cmd.Process)
		waited <- err
		_ = out.Close()
	}()
	lines := make(chan line)
	go func() {
		defer close(lines)
		d := json.NewDecoder(r)
		for {
			var l line
			err := d.Decode(&l)
			if err != nil {
				_, _ = io.Copy(io.Discard, r) // until it ends
				why := <-waited
				if why == nil && !errors.Is(err, io.EOF) {
					why = err
				}
				l.End = lost(why)
			}
			lines <- l
			if l.End != nil {
				_, _ = io.Copy(io.Discard, r)
				return
			}
		}
	}()
	return lines, nil
}

// allowed fails if the project in dir pins a plugin that may not start. The
// child then starts none but those that it pins, with those hashes.
func (o Options) allowed(dir string) error {
	if o.Allow == nil {
		return nil
	}
	lock, err := plugin.ReadLock(dir)
	if err != nil {
		return err
	}
	for _, p := range lock.Plugins {
		if err := o.Allow(p); err != nil {
			return err
		}
	}
	return nil
}

// expire deletes the events of old runs, if they are not kept for ever, their
// records for a resume, the keys of old requests and old notices, now and every hour, until ctx ends.
func (o Options) expire(ctx context.Context, w *store.Worker) {
	for {
		if err := w.Forget(ctx, o.Account); err != nil && ctx.Err() == nil {
			o.Log.Error("old requests are not deleted", "error", err)
		}
		if err := w.Tidy(ctx, o.Account); err != nil && ctx.Err() == nil {
			o.Log.Error("old notices are not deleted", "error", err)
		}
		if n, err := o.clean(ctx, w); err != nil && ctx.Err() == nil {
			o.Log.Error("the records of old runs are not deleted", "error", err)
		} else if n > 0 {
			o.Log.Info("deleted the records of old runs", "runs", n)
		}
		var n int64
		var err error
		if o.Keep != 0 {
			n, err = w.Expire(ctx, o.Account, time.Now().Add(-o.Keep))
		}
		if err != nil && ctx.Err() == nil {
			o.Log.Error("old events are not deleted", "error", err)
		}
		if n > 0 {
			o.Log.Info("deleted the events of old runs", "runs", n)
			continue
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(time.Hour):
		}
	}
}

// clean deletes what the engine recorded of runs that ended a while ago.
func (o Options) clean(ctx context.Context, w *store.Worker) (int, error) {
	before := time.Now().Add(-cmp.Or(o.Records, recordsFor))
	return dbos.Clean(ctx, dbos.Config{URL: o.State, Password: o.Password, Key: o.Key, Log: o.Log}, before, func(ctx context.Context, runIDs []string) ([]string, error) {
		return w.Over(ctx, o.Account, runIDs, before)
	})
}

// answer describes the courses that somebody asks about, until ctx ends.
func (o Options) answer(ctx context.Context, w *store.Worker) {
	for ctx.Err() == nil {
		q, err := w.Question(ctx, o.Account)
		if err == nil && q != nil {
			course, text := o.describe(ctx, q)
			if ctx.Err() != nil {
				return // another worker will
			}
			err = w.Answer(ctx, o.Account, q, course, text)
		}
		if err != nil && ctx.Err() == nil {
			o.Log.Error("a course is not described", "error", err)
		}
		if err != nil || q == nil {
			select {
			case <-ctx.Done():
			case <-time.After(flush):
			}
		}
	}
}

// describe has a child process read the course of a voyage, on the approved
// commit of its project. It gives either the course, as JSON, or a text for
// the person that says why there is none.
func (o Options) describe(ctx context.Context, q *store.Question) (course json.RawMessage, text string) {
	if q.Refused != "" {
		return nil, q.Refused
	}
	if q.URL != "" {
		if q.Commit == "" {
			return nil, "No commit of the project is approved yet."
		}
		var err error
		if q.Directory, err = o.checkout(ctx, q.Project, q.URL, q.Commit); err != nil {
			return nil, err.Error()
		}
	}
	// also to be read, a course has the plugins of its project started
	if err := o.allowed(q.Directory); err != nil {
		return nil, err.Error()
	}
	ctx, cancel := context.WithTimeout(ctx, grace)
	defer cancel()
	lines, err := o.start(ctx, &spec{Question: q}, func(why error) *end {
		return &end{Message: fmt.Sprintf("the course was not read: %v", why)}
	})
	if err != nil {
		return nil, err.Error()
	}
	for l := range lines {
		if l.End != nil {
			return l.Course, l.End.Message
		}
	}
	return nil, "" // it always has an end
}
