package api

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"time"

	"github.com/dihedron/sidera/internal/serve/store"
	"github.com/dihedron/sidera/pkg/engine"
)

// list is a part of a list. Next, given as "after", asks for the part that
// follows; without it, this is the last one.
type list[T any] struct {
	Items []T    `json:"items"`
	Next  string `json:"next,omitempty"`
}

// part is what a query asks for of a list that is there as a whole. It goes on
// after a thing and not after a name, whose order only the database knows.
func part[T, U any](q url.Values, all []T, id func(T) int64, show func(T) U) (out list[U], err error) {
	n, err := limit(q)
	if err != nil {
		return out, err
	}
	at := 0
	if after := q.Get("after"); after != "" {
		at = 1 + slices.IndexFunc(all, func(x T) bool { return strconv.FormatInt(id(x), 10) == after })
		if at == 0 {
			return out, bad("invalid_query", "after: it is not in the list any more; begin again.")
		}
	}
	end := min(at+n, len(all))
	out.Items = []U{}
	for _, x := range all[at:end] {
		out.Items = append(out.Items, show(x))
	}
	if end < len(all) {
		out.Next = strconv.FormatInt(id(all[end-1]), 10)
	}
	return out, nil
}

type voyage struct {
	named
	Course  string            `json:"course"` // FILE:FUNCTION
	Project int64             `json:"project_id"`
	Fleet   int64             `json:"fleet_id"`
	Limit   string            `json:"limit,omitempty"`
	Params  map[string]string `json:"params"` // that nobody else can give
}

func voyageOf(v store.Voyage) voyage {
	return voyage{named{v.ID, v.Name}, v.File + ":" + v.Entry, v.Project, v.Fleet, v.Limit, v.Params}
}

// voyages lists the voyages that the program may see, by name.
func (s *server) voyages(w http.ResponseWriter, r *http.Request, by *store.Caller) error {
	q, err := query(r, "limit", "after")
	if err != nil {
		return err
	}
	all, err := s.Store.Voyages(r.Context(), s.Account, by.Actor)
	if err != nil {
		return err
	}
	out, err := part(q, all, func(v store.Voyage) int64 { return v.ID }, voyageOf)
	if err != nil {
		return err
	}
	return s.ok(w, r, out)
}

// voyageIn is the voyage in the path, if the program may see it.
func (s *server) voyageIn(r *http.Request, by *store.Caller) (store.Voyage, error) {
	n, err := id(r)
	if err != nil {
		return store.Voyage{}, err
	}
	v, err := s.Store.VoyageOf(r.Context(), s.Account, by.Actor, n)
	return v, seen(err)
}

func (s *server) voyage(w http.ResponseWriter, r *http.Request, by *store.Caller) error {
	v, err := s.voyageIn(r, by)
	if err != nil {
		return err
	}
	return s.ok(w, r, voyageOf(v))
}

type course struct {
	Params   []engine.Param `json:"params"` // but for those that the voyage sets
	Effects  string         `json:"effects"`
	Warnings []string       `json:"warnings"`
}

// course tells which values a run of a voyage takes. A worker reads the course
// for that.
func (s *server) course(w http.ResponseWriter, r *http.Request, by *store.Caller) error {
	v, err := s.voyageIn(r, by)
	if err != nil {
		return err
	}
	if may, err := s.Store.Can(r.Context(), s.Account, by.Actor, store.Operate, v); err != nil {
		return err
	} else if !may {
		return store.ErrDenied
	}
	ctx, cancel := context.WithTimeout(r.Context(), 40*time.Second)
	defer cancel()
	c, err := s.Store.Course(ctx, s.Account, by.Actor, v.ID)
	var ce *store.CourseError
	switch {
	case errors.As(err, &ce):
		return &refusal{http.StatusUnprocessableEntity, "course_does_not_load", ce.Text}
	case errors.Is(err, context.DeadlineExceeded):
		return &refusal{http.StatusServiceUnavailable, "no_worker", "No worker has read the course."}
	case err != nil:
		return err
	}
	out := course{Params: []engine.Param{}, Effects: c.Effects(), Warnings: append([]string{}, c.Warnings...)}
	for _, p := range c.Params {
		if _, fixed := v.Params[p.Name]; !fixed {
			out.Params = append(out.Params, p)
		}
	}
	return s.ok(w, r, out)
}

type run struct {
	ID     int64 `json:"id"`
	Voyage struct {
		ID   int64  `json:"id,omitzero"` // none: the voyage is gone
		Name string `json:"name"`
	} `json:"voyage"`
	Mode        string            `json:"mode"`
	State       string            `json:"state"`
	Message     string            `json:"message,omitempty"`
	Params      map[string]string `json:"params"` // as text
	Commit      string            `json:"commit,omitempty"`
	FleetCommit string            `json:"fleet_commit,omitempty"`
	Changes     int               `json:"changes"`
	AskedBy     string            `json:"asked_by"`
	AskedAt     time.Time         `json:"asked_at"`
	StartedAt   *time.Time        `json:"started_at,omitempty"`
	EndedAt     *time.Time        `json:"ended_at,omitempty"`
	URL         string            `json:"url"`
	Question    *question         `json:"question,omitempty"` // that a waiting run has
}

// question is what a run waits with. Only a person can answer it, on the page
// of the run.
type question struct {
	Message      string    `json:"message"`
	SecondPerson bool      `json:"second_person"`
	AskedAt      time.Time `json:"asked_at"`
	Until        time.Time `json:"until"`
}

// runOf is a run as the API gives it, with the address of its page.
func (s *server) runOf(r *http.Request, x *store.Run) run {
	base := s.PublicURL
	if base == "" {
		base = "http://" + r.Host
	}
	utc := func(t *time.Time) *time.Time {
		if t == nil {
			return nil
		}
		u := t.UTC()
		return &u
	}
	out := run{ID: x.ID, Mode: x.Mode, State: x.State, Message: x.Message, Params: x.Params, Commit: x.Commit, FleetCommit: x.FleetCommit, Changes: x.Changed,
		AskedBy: x.AskedName, AskedAt: x.AskedAt.UTC(), StartedAt: utc(x.StartedAt), EndedAt: utc(x.EndedAt), URL: base + "/runs/" + strconv.FormatInt(x.ID, 10)}
	if q := x.Question; q != nil && x.State == store.Waiting {
		out.Question = &question{q.Message, q.SecondPerson, q.Asked.UTC(), q.Until.UTC()}
	}
	out.Voyage.Name = x.Voyage
	if x.VoyageID != nil {
		out.Voyage.ID = *x.VoyageID
	}
	return out
}

// runs lists runs that the program may see, the newest first.
func (s *server) runs(w http.ResponseWriter, r *http.Request, by *store.Caller) error {
	q, err := query(r, "limit", "after", "voyage", "state")
	if err != nil {
		return err
	}
	f := store.RunFilter{State: q.Get("state")}
	n, err := limit(q)
	if err != nil {
		return err
	}
	f.Limit = n + 1 // one more tells whether there is more
	const most = 1<<63 - 1
	if f.Before, err = natural(q, "after", 0, most); err != nil {
		return err
	}
	if f.Voyage, err = natural(q, "voyage", 0, most); err != nil {
		return err
	}
	if q.Has("voyage") && f.Voyage == 0 {
		return store.ErrNotFound
	}
	if q.Has("state") && !slices.Contains(store.States, f.State) {
		return bad("invalid_query", "state: want one of %q.", store.States)
	}
	runs, err := s.Store.Runs(r.Context(), s.Account, by.Actor, f)
	if err != nil {
		return seen(err)
	}
	out := list[run]{Items: []run{}}
	for i := range runs[:min(n, len(runs))] {
		out.Items = append(out.Items, s.runOf(r, &runs[i]))
	}
	if len(runs) > n {
		out.Next = strconv.FormatInt(runs[n-1].ID, 10)
	}
	return s.ok(w, r, out)
}

// runIn is the run in the path, if the program may see it.
func (s *server) runIn(r *http.Request, by *store.Caller) (*store.Run, error) {
	n, err := id(r)
	if err != nil {
		return nil, err
	}
	x, err := s.Store.Run(r.Context(), s.Account, by.Actor, n)
	return x, seen(err)
}

// run gives a run: at once, or with "wait" when it is over, or after that many
// seconds, whichever comes first.
func (s *server) run(w http.ResponseWriter, r *http.Request, by *store.Caller) error {
	q, err := query(r, "wait")
	if err != nil {
		return err
	}
	wait, err := natural(q, "wait", 0, 60)
	if err != nil {
		return err
	}
	x, err := s.runIn(r, by)
	if err != nil {
		return err
	}
	if wait > 0 && !x.Over() {
		done := s.meter.follow(by.ID)
		if done == nil {
			return errFollowing
		}
		defer done()
		enough := time.After(time.Duration(wait) * time.Second)
		for waiting := true; waiting && !x.Over(); {
			select {
			case <-r.Context().Done():
				return r.Context().Err()
			case <-enough:
				waiting = false
			case <-time.After(500 * time.Millisecond):
			}
			if x, err = s.runIn(r, by); err != nil {
				return err
			}
		}
	}
	return s.ok(w, r, s.runOf(r, x))
}

// start queues a run and answers with it: 201 for a new one, and 200 for the
// one that the same request got before.
func (s *server) start(w http.ResponseWriter, r *http.Request, by *store.Caller, a store.Asking) error {
	n, again, err := s.Store.Start(r.Context(), s.Account, by.Actor, a)
	if err != nil {
		return err
	}
	x, err := s.Store.Run(r.Context(), s.Account, by.Actor, n)
	if err != nil {
		return seen(err)
	}
	status := http.StatusCreated
	if again {
		status = http.StatusOK
	}
	w.Header().Set("Location", "/api/v1/runs/"+strconv.FormatInt(n, 10))
	s.write(w, r, status, "application/json", s.runOf(r, x))
	return nil
}

// ask asks for a run of a voyage.
func (s *server) ask(w http.ResponseWriter, r *http.Request, by *store.Caller) error {
	v, err := s.voyageIn(r, by)
	if err != nil {
		return err
	}
	var in struct {
		Mode   string                     `json:"mode"`
		Params map[string]json.RawMessage `json:"params"`
	}
	body, err := read(r, &in, false)
	if err != nil {
		return err
	}
	a := store.Asking{Voyage: v.ID, Mode: in.Mode}
	if a.Params, err = texts(in.Params); err != nil {
		return err
	}
	if err := once(r, body, &a); err != nil {
		return err
	}
	return s.start(w, r, by, a)
}

// nothing is the body of a request that takes none, or an empty object.
type nothing struct{}

// apply applies what a simulation showed.
func (s *server) apply(w http.ResponseWriter, r *http.Request, by *store.Caller) error {
	x, err := s.runIn(r, by)
	if err != nil {
		return err
	}
	if _, err := read(r, &nothing{}, true); err != nil {
		return err
	}
	a := store.Asking{Of: x}
	if err := once(r, nil, &a); err != nil {
		return err
	}
	return s.start(w, r, by, a)
}

// changed answers with a run after a change of it.
func (s *server) changed(w http.ResponseWriter, r *http.Request, by *store.Caller) error {
	x, err := s.runIn(r, by)
	if err != nil {
		return err
	}
	return s.ok(w, r, s.runOf(r, x))
}

// cancel stops a run. One that goes on takes a moment to stop.
func (s *server) cancel(w http.ResponseWriter, r *http.Request, by *store.Caller) error {
	x, err := s.runIn(r, by)
	if err != nil {
		return err
	}
	if _, err := read(r, &nothing{}, true); err != nil {
		return err
	}
	if err := s.Store.Cancel(r.Context(), s.Account, by.Actor, x.ID); err != nil {
		return err
	}
	return s.changed(w, r, by)
}

// resume goes on with a run that was interrupted.
func (s *server) resume(w http.ResponseWriter, r *http.Request, by *store.Caller) error {
	x, err := s.runIn(r, by)
	if err != nil {
		return err
	}
	var in struct {
		// Rerun does the operations again that were cut short and are not safe
		// to repeat.
		Rerun bool `json:"rerun"`
	}
	if _, err := read(r, &in, true); err != nil {
		return err
	}
	if err := s.Store.Resume(r.Context(), s.Account, by.Actor, x.ID, in.Rerun); err != nil {
		return err
	}
	return s.changed(w, r, by)
}
