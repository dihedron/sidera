package web

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"html/template"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/dihedron/sidera/internal/serve/store"
	"github.com/dihedron/sidera/pkg/engine"
)

const perPage = 50

// voyages is the first page: the voyages and the latest runs.
func (s *server) voyages(w http.ResponseWriter, r *http.Request, by *asker) error {
	voyages, err := s.Store.Voyages(r.Context(), s.Account, by.Actor)
	if err != nil {
		return err
	}
	runs, err := s.Store.Runs(r.Context(), s.Account, by.Actor, 0, 10)
	if err != nil {
		return err
	}
	s.page(w, r, by, http.StatusOK, "voyages", "Voyages", map[string]any{"Voyages": voyages, "Runs": runs})
	return nil
}

// newVoyage shows the form for a voyage, with the projects and the fleets
// that the person can see.
func (s *server) newVoyage(w http.ResponseWriter, r *http.Request, by *asker) error {
	projects, err := s.Store.Projects(r.Context(), s.Account, by.Actor)
	if err != nil {
		return err
	}
	fleets, err := s.Store.Fleets(r.Context(), s.Account, by.Actor)
	if err != nil {
		return err
	}
	s.page(w, r, by, http.StatusOK, "voyage-new", "New voyage", map[string]any{"Projects": projects, "Fleets": fleets})
	return nil
}

// addVoyage adds a voyage. The parameters it sets come one to a line, as
// NAME=VALUE.
func (s *server) addVoyage(w http.ResponseWriter, r *http.Request, by *asker) error {
	project, err := number(r, "project")
	if err != nil {
		return err
	}
	fleet, err := number(r, "fleet")
	if err != nil {
		return err
	}
	v := store.Voyage{Name: r.FormValue("name"), Project: project, File: r.FormValue("file"), Entry: r.FormValue("entry"), Fleet: fleet, Limit: r.FormValue("limit"), Params: map[string]string{}}
	for line := range strings.Lines(r.FormValue("params")) {
		if line = strings.TrimSpace(line); line == "" {
			continue
		}
		name, value, ok := strings.Cut(line, "=")
		if !ok {
			return errors.New("the fixed values: want NAME=VALUE on each line")
		}
		v.Params[strings.TrimSpace(name)] = strings.TrimSpace(value)
	}
	id, err := s.Store.AddVoyage(r.Context(), s.Account, by.Actor, v)
	if err != nil {
		return err
	}
	s.to(w, r, "/voyages/"+strconv.FormatInt(id, 10))
	return nil
}

// voyage shows a voyage and its runs, with the buttons for what the person
// may do.
func (s *server) voyage(w http.ResponseWriter, r *http.Request, by *asker) error {
	n, err := id(r)
	if err != nil {
		return err
	}
	v, err := s.Store.VoyageOf(r.Context(), s.Account, by.Actor, n)
	if err != nil {
		return err
	}
	operate, err := s.Store.Can(r.Context(), s.Account, by.Actor, store.Operate, v)
	if err != nil {
		return err
	}
	administer, err := s.Store.Can(r.Context(), s.Account, by.Actor, store.Administer, v)
	if err != nil {
		return err
	}
	runs, err := s.Store.RunsOf(r.Context(), s.Account, by.Actor, n, 0, perPage)
	if err != nil {
		return err
	}
	s.page(w, r, by, http.StatusOK, "voyage", "Voyage "+v.Name, map[string]any{"Voyage": v, "Operate": operate, "Administer": administer, "Runs": runs})
	return nil
}

// removeVoyage removes a voyage and goes back to the first page.
func (s *server) removeVoyage(w http.ResponseWriter, r *http.Request, by *asker) error {
	n, err := id(r)
	if err == nil {
		err = s.Store.RemoveVoyage(r.Context(), s.Account, by.Actor, n)
	}
	if err == nil {
		s.to(w, r, "/")
	}
	return err
}

// field is a parameter in the form that starts a voyage.
type field struct {
	engine.Param
	Hint string // the default, as text
}

// voyageForm is the form that starts a voyage: a part of its page, as a worker
// has to read the course first.
func (s *server) voyageForm(w http.ResponseWriter, r *http.Request, by *asker) error {
	n, err := id(r)
	if err != nil {
		return err
	}
	v, err := s.Store.VoyageOf(r.Context(), s.Account, by.Actor, n)
	if err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(r.Context(), 40*time.Second)
	defer cancel()
	data := map[string]any{"Voyage": v}
	c, err := s.Store.Course(ctx, s.Account, by.Actor, n)
	var ce *store.CourseError
	switch {
	case errors.As(err, &ce):
		data["Error"] = ce.Text
	case errors.Is(err, context.DeadlineExceeded):
		data["Error"] = "No worker has read the course. Is one running?"
	case err != nil:
		return err
	default:
		fields := []field{}
		for _, p := range c.Params {
			if _, fixed := v.Params[p.Name]; fixed {
				continue
			}
			f := field{Param: p}
			switch d := p.Default.(type) {
			case nil:
			case string:
				f.Hint = d
			default:
				b, err := json.Marshal(d)
				if err != nil {
					return err
				}
				f.Hint = string(b)
			}
			fields = append(fields, f)
		}
		data["Fields"], data["Warnings"], data["Effects"] = fields, c.Warnings, c.Effects()
	}
	s.render(w, r, http.StatusOK, "voyage", "form", data)
	return nil
}

// ask queues a run with the parameters of the form, whose fields are named
// p.NAME.
func (s *server) ask(w http.ResponseWriter, r *http.Request, by *asker) error {
	n, err := id(r)
	if err != nil {
		return err
	}
	if err := r.ParseForm(); err != nil {
		return err
	}
	params := map[string]string{}
	for name, values := range r.PostForm {
		// an empty field is one that keeps its default
		if name, ok := strings.CutPrefix(name, "p."); ok && values[0] != "" {
			params[name] = values[0]
		}
	}
	return s.start(w, r, by, n, r.PostFormValue("mode"), params)
}

// start queues a run and goes to its page.
func (s *server) start(w http.ResponseWriter, r *http.Request, by *asker, voyage int64, mode string, params map[string]string) error {
	run, err := s.Store.Ask(r.Context(), s.Account, by.Actor, voyage, mode, params)
	if err != nil {
		return err
	}
	s.to(w, r, "/runs/"+strconv.FormatInt(run, 10))
	return nil
}

// runs shows a page of runs, the newest first; before is the last one of the
// page above.
func (s *server) runs(w http.ResponseWriter, r *http.Request, by *asker) error {
	before, _ := strconv.ParseInt(r.FormValue("before"), 10, 64)
	runs, err := s.Store.Runs(r.Context(), s.Account, by.Actor, before, perPage)
	if err != nil {
		return err
	}
	data := map[string]any{"Runs": runs}
	if len(runs) == perPage {
		data["Next"] = runs[len(runs)-1].ID
	}
	s.page(w, r, by, http.StatusOK, "runs", "Runs", data)
	return nil
}

// runView is a run, and what the person may do with it.
type runView struct {
	*store.Run
	Operate bool
	Ended   bool
}

// runOf is the run of the request, and whether the person may operate it. A
// voyage that is gone, or that they cannot see, leaves them the run to look
// at.
func (s *server) runOf(r *http.Request, by *asker) (*runView, error) {
	n, err := id(r)
	if err != nil {
		return nil, err
	}
	run, err := s.Store.Run(r.Context(), s.Account, by.Actor, n)
	if err != nil {
		return nil, err
	}
	v := &runView{Run: run, Ended: run.State != store.Queued && run.State != store.Running}
	if run.VoyageID != nil {
		voyage, err := s.Store.VoyageOf(r.Context(), s.Account, by.Actor, *run.VoyageID)
		if err == nil {
			v.Operate, err = s.Store.Can(r.Context(), s.Account, by.Actor, store.Operate, voyage)
		}
		if err != nil && !errors.Is(err, store.ErrNotFound) {
			return nil, err
		}
	}
	return v, nil
}

// run shows a run.
func (s *server) run(w http.ResponseWriter, r *http.Request, by *asker) error {
	v, err := s.runOf(r, by)
	if err == nil {
		s.page(w, r, by, http.StatusOK, "run", fmt.Sprintf("Run %d", v.ID), v)
	}
	return err
}

// runState is the part of the page of a run that changes while it runs.
func (s *server) runState(w http.ResponseWriter, r *http.Request, by *asker) error {
	v, err := s.runOf(r, by)
	if err == nil {
		s.render(w, r, http.StatusOK, "run", "state", v)
	}
	return err
}

// cancel asks for the end of a run, and shows its state.
func (s *server) cancel(w http.ResponseWriter, r *http.Request, by *asker) error {
	n, err := id(r)
	if err == nil {
		err = s.Store.Cancel(r.Context(), s.Account, by.Actor, n)
	}
	if err != nil {
		return err
	}
	return s.runState(w, r, by)
}

// resume queues an interrupted run again. With rerun, the person says that
// the operations that were under way may be done a second time.
func (s *server) resume(w http.ResponseWriter, r *http.Request, by *asker) error {
	n, err := id(r)
	if err == nil {
		err = s.Store.Resume(r.Context(), s.Account, by.Actor, n, r.FormValue("rerun") == "yes")
	}
	if err == nil {
		s.to(w, r, "/runs/"+strconv.FormatInt(n, 10))
	}
	return err
}

// applySimulated applies a voyage with the parameters and the commits of a
// simulation.
func (s *server) applySimulated(w http.ResponseWriter, r *http.Request, by *asker) error {
	v, err := s.runOf(r, by)
	if err != nil {
		return err
	}
	if v.VoyageID == nil || v.Mode != store.Simulate || v.State != store.Succeeded {
		return store.ErrState
	}
	voyage, err := s.Store.VoyageOf(r.Context(), s.Account, by.Actor, *v.VoyageID)
	if err != nil {
		return err
	}
	params := map[string]string{}
	for name, value := range v.Params {
		fixed, ok := voyage.Params[name]
		if !ok {
			params[name] = value
		} else if fixed != value {
			return fmt.Errorf("the voyage has another value for %s since the simulation: simulate it again", name)
		}
	}
	for name := range voyage.Params {
		if _, ok := v.Params[name]; !ok {
			return fmt.Errorf("the voyage sets %s since the simulation: simulate it again", name)
		}
	}
	run, err := s.Store.AskAgain(r.Context(), s.Account, by.Actor, v.Run, params)
	if err == nil {
		s.to(w, r, "/runs/"+strconv.FormatInt(run, 10))
	}
	return err
}

// happening is an event as a page shows it.
type happening struct {
	At                time.Time
	Class, What, Host string
	Text, Details     string
}

// show makes a line of an event; false if the page leaves it out.
func show(raw []byte) (h happening, ok bool, err error) {
	var e engine.Event
	if err := json.Unmarshal(raw, &e); err != nil {
		return h, false, err
	}
	text := func(name string) string {
		switch v := e.Attrs[name].(type) {
		case nil:
			return ""
		case string:
			return v
		default:
			b, _ := json.Marshal(v) // it was JSON a moment ago
			return string(b)
		}
	}
	h = happening{At: e.TS, What: string(e.Type), Host: strings.TrimPrefix(text("host"), "-")} // "-" is the controller
	switch e.Type {
	case engine.RunStart:
		h.What = map[string]string{"apply": "apply", "check": "simulate"}[text("mode")]
		h.Text = text("course")
		if e.Attrs["resumed"] == true {
			h.What = "resume"
		}
	case engine.FleetBuilt:
		h.What, h.Text = "fleet", "hosts: "+text("hosts")
	case engine.OpEnd:
		h.What, h.Text, h.Details = text("op"), "ok", text("diff")
		switch {
		case e.Attrs["ok"] == false:
			h.Class, h.Text = "is-failed", "failed: "+text("error")
		case e.Attrs["skipped"] == true:
			h.Class, h.Text = "is-changed", "would run"
		case e.Attrs["changed"] == true:
			h.Class, h.Text = "is-changed", "changed"
		}
	case engine.Log:
		if text("level") == "debug" {
			return h, false, nil
		}
		h.Text = text("msg")
	case engine.Warn:
		h.Class, h.What, h.Text = "is-changed", "warning", strings.TrimSpace(text("msg")+" "+text("error"))
	case engine.RunEnd:
		h.What, h.Text = "end", text("main")
		if e := text("error"); e != "" {
			h.Class, h.Text = "is-failed", e
		}
	default:
		return h, false, nil
	}
	return h, true, nil
}

// how often live looks for events, and how long it is silent at most.
const (
	look  = 500 * time.Millisecond
	alive = 15 * time.Second
)

// live sends the events of a run as they come, and "state" when that changes.
// It ends with the run. A browser that comes back says what it had last.
func (s *server) live(w http.ResponseWriter, r *http.Request, by *asker) error {
	n, err := id(r)
	if err != nil {
		return err
	}
	var (
		part int
		seq  int64
	)
	if last := r.Header.Get("Last-Event-ID"); last != "" {
		if _, err := fmt.Sscanf(last, "%d.%d", &part, &seq); err != nil {
			return errors.New("invalid Last-Event-ID")
		}
	}
	ctx := r.Context()
	run, err := s.Store.Run(ctx, s.Account, by.Actor, n)
	if err != nil {
		return err
	}
	w.Header().Set("Content-Type", "text/event-stream")
	out := http.NewResponseController(w)
	page := template.Must(s.pages["run"].Clone()) // which nothing may execute
	state, sent := run.State, time.Now()
	for {
		if err = s.still(ctx, by.user, by.token); err != nil {
			break
		}
		// the state first: the events of a run that ended are all there
		if run, err = s.Store.Run(ctx, s.Account, by.Actor, n); err != nil {
			break
		}
		var events []store.Event
		if events, err = s.Store.Events(ctx, s.Account, by.Actor, n, part, seq, 500); err != nil {
			break
		}
		var b bytes.Buffer
		if len(events) > 0 {
			var lines bytes.Buffer
			for _, e := range events {
				part, seq = e.Part, e.Seq
				h, ok, err := show(e.Event)
				if err != nil {
					s.Log.ErrorContext(ctx, "an event is not shown", "run", n, "part", part, "seq", seq, "error", err)
				}
				if ok {
					if err := page.ExecuteTemplate(&lines, "event", h); err != nil {
						return err
					}
				}
			}
			fmt.Fprintf(&b, "id: %d.%d\n", part, seq)
			for line := range bytes.Lines(lines.Bytes()) {
				fmt.Fprintf(&b, "data: %s\n", bytes.TrimRight(line, "\r\n"))
			}
			b.WriteString("\n")
		}
		if run.State != state {
			state = run.State
			b.WriteString("event: state\ndata: -\n\n")
		}
		over := len(events) == 0 && !slices.Contains([]string{store.Queued, store.Running}, state)
		if over {
			b.WriteString("event: end\ndata: -\n\n")
		} else if b.Len() == 0 && time.Since(sent) >= alive {
			b.WriteString(": still here\n\n")
		}
		if b.Len() > 0 {
			if _, err := w.Write(b.Bytes()); err != nil || out.Flush() != nil {
				return nil // nobody is there
			}
			sent = time.Now()
		}
		if over {
			return nil
		}
		if len(events) > 0 {
			continue
		}
		select {
		case <-ctx.Done():
			return nil
		case <-time.After(look):
		}
	}
	if ctx.Err() == nil {
		// the headers are gone: the browser comes back, and hears it then
		s.Log.ErrorContext(ctx, "the events of a run stop", "run", n, "error", err)
	}
	return nil
}
