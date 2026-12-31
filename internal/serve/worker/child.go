package worker

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"sync/atomic"
	"syscall"
	"time"

	"github.com/dihedron/sidera/internal/identity"
	"github.com/dihedron/sidera/internal/lang"
	"github.com/dihedron/sidera/internal/serve/store"
	"github.com/dihedron/sidera/pkg/engine"
)

// spec is what a child reads: its run, and the database that records it; or a
// course to describe.
type spec struct {
	Question *store.Question // to describe a course, and run nothing
	Job      *store.Job
	Hosts    string // the file with the hosts of the database
	Dir      string // of the logbook
	State    string
	Password string
	Key      []byte
	Agent    string // the socket of the SPIFFE agent; "" for none
}

// line is what a child writes, one JSON value for each event, then its end.
type line struct {
	Event  json.RawMessage `json:"event,omitempty"`
	Course json.RawMessage `json:"course,omitempty"`
	End    *end            `json:"end,omitempty"`
}

type end struct {
	State   string `json:"state"`
	Message string `json:"message,omitempty"`
	Changed int    `json:"changed"`
	// Question: the run waits for the answer to it, in the state Waiting.
	Question *store.RunQuestion `json:"question,omitempty"`
	// Away: nothing was done, and not for a fault of the run: the database did
	// not answer, or the run was stopped while it got ready
	Away bool `json:"away,omitempty"`
}

// grace is how long a run may take to stop before it is killed.
const grace = 30 * time.Second

// busy is how long a child waits for the earlier one of its run to be gone.
const busy = grace + 10*time.Second

// Child does the run that in describes and tells of it on out. It stops the
// run when in ends, as it does when the worker dies.
func Child(in io.Reader, out io.Writer) error {
	ctx, cancel := signal.NotifyContext(context.Background(), syscall.SIGTERM)
	defer cancel()
	// Ctrl-C in a terminal reaches the worker too, which decides
	interrupt := make(chan os.Signal, 1)
	signal.Notify(interrupt, os.Interrupt)
	defer signal.Stop(interrupt)

	d := json.NewDecoder(in)
	var s spec
	if err := d.Decode(&s); err != nil {
		return fmt.Errorf("the run to do: %w", err)
	}
	var over atomic.Bool
	defer over.Store(true)
	go func() {
		_, _ = io.Copy(io.Discard, in)
		cancel()
		time.Sleep(grace)
		if !over.Load() {
			os.Exit(1) // it hangs, and there may be no worker left to kill it
		}
	}()
	enc := json.NewEncoder(out)
	if s.Question != nil {
		b, err := describe(ctx, s.Question)
		if err != nil {
			return enc.Encode(line{End: &end{State: store.Failed, Message: err.Error()}})
		}
		return enc.Encode(line{Course: b, End: &end{State: store.Succeeded}})
	}
	e := s.run(ctx, func(_ context.Context, e engine.Event) error {
		b, err := json.Marshal(e)
		if err != nil {
			return err
		}
		return enc.Encode(line{Event: b})
	})
	return enc.Encode(line{End: &e})
}

// describe reads a course without running it, and gives what the page of its
// voyage needs as JSON.
func describe(ctx context.Context, q *store.Question) ([]byte, error) {
	p, err := engine.Open(q.Directory, engine.Options{})
	if err != nil {
		return nil, err
	}
	c, err := p.Course(ctx, filepath.Join(q.Directory, filepath.FromSlash(q.File)), q.Entry)
	if err != nil {
		return nil, err
	}
	return json.Marshal(c)
}

// run runs the job and turns the result into the state of the run.
func (s *spec) run(ctx context.Context, events func(context.Context, engine.Event) error) end {
	r, err := s.start(ctx, events)
	out := end{State: store.Succeeded}
	if r != nil {
		out.Changed = r.Changed
	}
	if err == nil {
		return out
	}
	out.State, out.Message = store.Failed, err.Error()
	var e *engine.Error
	switch {
	case errors.Is(err, engine.ErrRunEnded):
		out.Message = "the run ended when its worker was lost, which did not record how"
	case !errors.As(err, &e):
	case r != nil && r.Waiting != nil:
		q := r.Waiting
		out.State, out.Message = store.Waiting, ""
		out.Question = &store.RunQuestion{Step: q.Step, Message: q.Message, SecondPerson: q.SecondPerson, Asked: q.Asked, Until: q.Until}
	case e.Kind == engine.Interrupted:
		out.State = store.Interrupted
	case e.Kind == engine.Aborted:
		// one that is recorded is interrupted, once it has begun
		out.State, out.Away = store.Aborted, s.Job.Mode == store.Apply && ctx.Err() != nil
	case e.Kind == engine.Usage || e.Kind == engine.Incompatible || e.Kind == engine.Away:
		out.State, out.Away = store.Refused, e.Kind == engine.Away
		if s.Job.Resume && s.Job.Mode == store.Apply {
			out.State = store.Interrupted // it can still be resumed
		}
	}
	return out
}

// untimed is the EventTimeout of a run: its worker reads the events as fast as
// the database takes them, and a run whose events are lost is worse than one
// that waits.
const untimed = -1

// token is where the run has its identity from: the agent that the
// configuration of the server names, which asks the worker what this process
// is. What the project says of an agent does not count here.
func (s *spec) token() identity.Source {
	if s.Agent == "" {
		return func(context.Context, string) ([]byte, error) {
			return nil, errors.New("this server gives runs no identity: its configuration has no identity.spiffe, and that of a project is for the command line")
		}
	}
	who := fmt.Sprintf("the voyage %s in the mode %s", voyage(s.Job), s.Job.Mode)
	return identity.SPIFFE{Socket: s.Agent, Who: who}.Source()
}

// start runs the course, or resumes it. A run may be asked to resume before
// it ever began: then it starts. One that another process still holds is
// waited for, as a worker that was lost may take a while to let go.
func (s *spec) start(ctx context.Context, events func(context.Context, engine.Event) error) (*engine.Result, error) {
	j := s.Job
	o := engine.Options{State: s.State, StatePassword: s.Password, StateKey: s.Key, Token: s.token(), Purpose: "voyage " + voyage(j)}
	p, err := engine.Open(j.Directory, o)
	if err != nil {
		return nil, err
	}
	agent := os.Getenv("SSH_AUTH_SOCK")
	if j.Resume && j.Mode == store.Apply {
		r := engine.Resume{RunID: j.RunID, RerunInFlight: j.Rerun, Params: j.Params, Dir: s.Dir, SSHAgent: agent, Events: events, EventTimeout: untimed}
		if a := j.Reply; a != nil {
			r.Answer = &engine.Answer{Step: a.Step, Yes: a.Yes, By: a.Name, Comment: a.Comment, At: a.At, Second: a.Second}
		}
		for until := time.Now().Add(busy); ; {
			res, err := p.Resume(ctx, r)
			switch {
			case errors.Is(err, engine.ErrUnknownRun): // it had not begun
			case errors.Is(err, engine.ErrBusy) && ctx.Err() == nil && time.Now().Before(until):
				continue // Resume waits for some seconds itself
			default:
				return res, err
			}
			break
		}
	}
	r := engine.Run{
		ID: j.RunID, File: filepath.Join(j.Directory, filepath.FromSlash(j.Course.File)), Entry: j.Course.Entry, Mode: engine.Apply, Params: j.Params,
		Fleet: []string{s.fleet()}, Limit: j.Course.Limit, Dir: s.Dir, SSHAgent: agent, Events: events, EventTimeout: untimed,
	}
	if j.Mode == store.Simulate {
		r.Mode = engine.Simulate
	}
	return p.Run(ctx, r)
}

// fleet is the fleet of the job, as --fleet takes it.
func (s *spec) fleet() string {
	source := s.Job.Fleet.Source
	switch {
	case source == nil:
		return s.Hosts
	case strings.HasPrefix(*source, lang.PluginSource):
		return *source
	default:
		return filepath.Join(s.Job.FleetDir, filepath.FromSlash(*source))
	}
}
