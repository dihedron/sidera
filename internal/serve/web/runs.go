package web

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"html/template"
	"maps"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/dihedron/sidera/internal/lang"
	"github.com/dihedron/sidera/internal/redact"
	"github.com/dihedron/sidera/internal/secret"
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
	runs, err := s.Store.Runs(r.Context(), s.Account, by.Actor, store.RunFilter{Limit: 10})
	if err != nil {
		return err
	}
	summaries, err := s.Store.Summaries(r.Context(), s.Account, voyages)
	if err != nil {
		return err
	}
	waiting, err := s.Store.WaitingFor(r.Context(), s.Account, by.Actor)
	if err != nil {
		return err
	}
	add, err := s.may(r, by, store.Administer, store.Account)
	if err != nil {
		return err
	}
	var unsent []store.Unsent
	if add {
		if unsent, err = s.Store.Unsent(r.Context(), s.Account, by.Actor); err != nil {
			return err
		}
	}
	s.page(w, r, by, http.StatusOK, "voyages", "Voyages", map[string]any{"Voyages": voyages, "Summaries": summaries, "Runs": runs, "Waiting": waiting, "Add": add, "Unsent": len(unsent)})
	return nil
}

// newVoyage shows the form for a new voyage.
func (s *server) newVoyage(w http.ResponseWriter, r *http.Request, by *asker) error {
	return s.voyageFields(w, r, by, "New voyage", store.Voyage{File: "main.star", Entry: lang.DefaultEntry})
}

// editVoyage shows the form with what a voyage is now.
func (s *server) editVoyage(w http.ResponseWriter, r *http.Request, by *asker) error {
	n, err := id(r)
	if err != nil {
		return err
	}
	v, err := s.Store.VoyageOf(r.Context(), s.Account, by.Actor, n)
	if err != nil {
		return err
	}
	return s.voyageFields(w, r, by, "Edit "+v.Name, v)
}

// voyageFields is the form for a voyage, for those who may add one.
func (s *server) voyageFields(w http.ResponseWriter, r *http.Request, by *asker, title string, v store.Voyage) error {
	if err := s.Store.Allowed(r.Context(), s.Account, by.Actor, store.Administer, store.Account); err != nil {
		return err
	}
	projects, err := s.Store.Projects(r.Context(), s.Account, by.Actor)
	if err != nil {
		return err
	}
	fleets, err := s.Store.Fleets(r.Context(), s.Account, by.Actor)
	if err != nil {
		return err
	}
	s.page(w, r, by, http.StatusOK, "voyage-edit", title, map[string]any{"Title": title, "Voyage": v, "Params": showParams(v.Params), "Projects": projects, "Fleets": fleets})
	return nil
}

// voyageFrom reads the form for a voyage. The parameters it sets come one to
// a line, as NAME=VALUE.
func voyageFrom(r *http.Request) (v store.Voyage, err error) {
	project, err := number(r, "project")
	if err != nil {
		return v, err
	}
	fleet, err := number(r, "fleet")
	if err != nil {
		return v, err
	}
	v = store.Voyage{Name: r.FormValue("name"), Project: project, File: r.FormValue("file"), Entry: r.FormValue("entry"), Fleet: fleet, Limit: r.FormValue("limit")}
	v.Params, err = readParams(r.FormValue("params"))
	return v, err
}

// readParams reads values of parameters, one NAME=VALUE to a line.
func readParams(text string) (map[string]string, error) {
	params := map[string]string{}
	for line := range strings.Lines(text) {
		if line = strings.TrimSpace(line); line == "" {
			continue
		}
		name, value, ok := strings.Cut(line, "=")
		if !ok {
			return nil, errors.New("the values: want NAME=VALUE on each line")
		}
		params[strings.TrimSpace(name)] = strings.TrimSpace(value)
	}
	return params, nil
}

// showParams is what readParams reads.
func showParams(params map[string]string) string {
	var b strings.Builder
	for _, name := range slices.Sorted(maps.Keys(params)) {
		fmt.Fprintf(&b, "%s=%s\n", name, params[name])
	}
	return b.String()
}

// addVoyage adds a voyage.
func (s *server) addVoyage(w http.ResponseWriter, r *http.Request, by *asker) error {
	v, err := voyageFrom(r)
	if err != nil {
		return err
	}
	id, err := s.Store.AddVoyage(r.Context(), s.Account, by.Actor, v)
	if err != nil {
		return err
	}
	s.to(w, r, "/voyages/"+strconv.FormatInt(id, 10))
	return nil
}

// changeVoyage replaces what a voyage is.
func (s *server) changeVoyage(w http.ResponseWriter, r *http.Request, by *asker) error {
	n, err := id(r)
	if err != nil {
		return err
	}
	v, err := voyageFrom(r)
	if err != nil {
		return err
	}
	v.ID = n
	if err := s.Store.ChangeVoyage(r.Context(), s.Account, by.Actor, v); err != nil {
		return err
	}
	s.to(w, r, "/voyages/"+strconv.FormatInt(n, 10))
	return nil
}

// voyage shows a voyage and its runs, with the buttons for what the person
// may do. What its course says of itself is that of the last time, until a
// worker has read it again. With again, the form that starts it has the values
// of that run.
func (s *server) voyage(w http.ResponseWriter, r *http.Request, by *asker) error {
	v, data, err := s.about(r, by)
	if err != nil {
		return err
	}
	c, err := s.Store.LastCourse(r.Context(), s.Account, v)
	if err != nil {
		return err
	}
	if c != nil {
		data["Course"], data["More"], data["Effect"] = c, more(c), effectOf(c)
	}
	data["Loading"] = true
	if data["Administer"], err = s.Store.Can(r.Context(), s.Account, by.Actor, store.Administer, v); err != nil {
		return err
	}
	if data["Runs"], err = s.Store.Runs(r.Context(), s.Account, by.Actor, store.RunFilter{Voyage: v.ID, Limit: perPage}); err != nil {
		return err
	}
	if data["Schedules"], err = s.Store.Schedules(r.Context(), s.Account, by.Actor, v.ID); err != nil {
		return err
	}
	if data["Notify"], err = s.rulesFor(r, by, "voyage "+strconv.FormatInt(v.ID, 10)); err != nil {
		return err
	}
	if data["Change"], err = s.may(r, by, store.Administer, store.Account); err != nil {
		return err
	}
	if p, ok := data["Project"].(store.Project); ok && s.Identity && data["Change"] == true {
		data["Identity"] = true
		data["Entry"] = entry(p.Name, v.Name)
	}
	s.page(w, r, by, http.StatusOK, "voyage", "Voyage "+v.Name, data)
	return nil
}

// entry is what SPIRE needs to give the runs of a voyage an identity, as the
// module spire of the library takes it, with an ID for each mode; "" if a name
// has an @, which a SPIFFE ID cannot have. Replacing it could give two voyages
// the same ID. The names are safe in YAML (store.CheckName).
func entry(project, voyage string) string {
	name := project + "/" + voyage
	if strings.Contains(name, "@") {
		return ""
	}
	var b strings.Builder
	for _, mode := range []string{store.Apply, store.Simulate} {
		fmt.Fprintf(&b, "- path: /sidera/%s/%s\n  selectors:\n    - \"sidera:voyage:%s\"\n    - \"sidera:mode:%s\"\n", name, mode, name, mode)
	}
	return b.String()
}

// about is the voyage of a request, and what the top of its page says of it
// without its course.
func (s *server) about(r *http.Request, by *asker) (store.Voyage, map[string]any, error) {
	n, err := id(r)
	if err != nil {
		return store.Voyage{}, nil, err
	}
	v, err := s.Store.VoyageOf(r.Context(), s.Account, by.Actor, n)
	if err != nil {
		return v, nil, err
	}
	operate, err := s.Store.Can(r.Context(), s.Account, by.Actor, store.Operate, v)
	if err != nil {
		return v, nil, err
	}
	data := map[string]any{"Voyage": v, "Operate": operate}
	// a role on the voyage alone does not show its project and its fleet
	projects, err := s.Store.Projects(r.Context(), s.Account, by.Actor)
	if err != nil {
		return v, nil, err
	}
	if i := slices.IndexFunc(projects, func(p store.Project) bool { return p.ID == v.Project }); i >= 0 {
		data["Project"] = projects[i]
	}
	fleets, err := s.Store.Fleets(r.Context(), s.Account, by.Actor)
	if err != nil {
		return v, nil, err
	}
	if i := slices.IndexFunc(fleets, func(f store.Fleet) bool { return f.ID == v.Fleet }); i >= 0 {
		data["Fleet"] = fleets[i]
	}
	if again, err := strconv.ParseInt(r.FormValue("again"), 10, 64); err == nil {
		data["Again"] = again
	}
	return v, data, nil
}

// more is what a course says of itself after its summary, which the page shows
// above it.
func more(c *engine.Course) string {
	rest, _ := strings.CutPrefix(c.Doc, c.Summary)
	return strings.TrimSpace(rest)
}

// effect is what a course may do, for a person: in two words, and in full.
type effect struct {
	Text, Badge string
	Operations  []operation
	Claimed     bool // one of them reads or ensures by the word of its author only
}

type operation struct{ Name, Effect, Where string }

// effectOf sums up the operations that a course and its modules may call by
// the strongest of them.
func effectOf(c *engine.Course) effect {
	seen := map[operation]bool{}
	has := map[string]bool{}
	e := effect{}
	for _, m := range c.Modules {
		for _, u := range m.Operations {
			o := operation{u.Name, u.Effect, u.On}
			if u.Claimed {
				o.Name += "*"
				e.Claimed = true
			}
			has[u.Effect] = true
			if !seen[o] {
				seen[o] = true
				e.Operations = append(e.Operations, o)
			}
		}
	}
	slices.SortFunc(e.Operations, func(a, b operation) int { return strings.Compare(a.Name, b.Name) })
	switch {
	case has["unknown"]:
		e.Text, e.Badge = "Unknown", "badge badge-warning"
	case has["acts"]:
		e.Text, e.Badge = "Runs actions", "badge badge-warning"
	case has["ensures"]:
		e.Text, e.Badge = "Makes changes", "badge badge-info"
	case has["reads"]:
		e.Text, e.Badge = "Read-only", "badge badge-success"
	default:
		e.Text, e.Badge = "No operations", "badge"
	}
	return e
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
	Hint   string // the default, as text
	Given  string // the value of the run to repeat
	Secret bool   // it takes a reference and no value
}

// plainText says whether a default is a text that refers to no secret: a parameter
// with such a one is none, whatever its name, as the directory "secrets".
func plainText(v any) bool {
	text, ok := v.(string)
	if !ok || text == "" {
		return false
	}
	_, err := secret.Parse(text)
	return err != nil
}

// voyageForm is the top of the page of a voyage once a worker has read the
// course: what it does, and the form that starts it. With again, that has the
// values of that run of the voyage; those that the course or the voyage no
// longer lets one choose are left out.
func (s *server) voyageForm(w http.ResponseWriter, r *http.Request, by *asker) error {
	v, data, err := s.about(r, by)
	if err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(r.Context(), 40*time.Second)
	defer cancel()
	var given map[string]string
	if again, ok := data["Again"].(int64); ok {
		run, err := s.Store.Run(ctx, s.Account, by.Actor, again)
		if err != nil {
			return err
		}
		if run.VoyageID == nil || *run.VoyageID != v.ID {
			return store.ErrNotFound
		}
		given = run.Params
	}
	c, err := s.Store.Course(ctx, s.Account, by.Actor, v.ID)
	var ce *store.CourseError
	switch {
	case errors.As(err, &ce):
		data["Error"] = ce.Text
	case errors.Is(err, context.DeadlineExceeded):
		data["Error"] = "No worker has read the course. Is one running?"
	case err != nil:
		return err
	default:
		names := redact.New()
		var required, optional []field
		for _, p := range c.Params {
			if _, fixed := v.Params[p.Name]; fixed {
				continue
			}
			f := field{Param: p, Given: given[p.Name], Secret: p.Type == "secret" || names.Sensitive(p.Name) && !plainText(p.Default)}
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
			if p.Required {
				required = append(required, f)
			} else {
				optional = append(optional, f)
			}
		}
		data["Course"], data["More"], data["Effect"], data["Required"], data["Optional"] = c, more(c), effectOf(c), required, optional
	}
	s.render(w, r, http.StatusOK, "voyage", "about", data)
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

// runs shows a page of runs, the newest first: all, or those of a voyage, in a
// state, or with a text. before is the last one of the page above.
func (s *server) runs(w http.ResponseWriter, r *http.Request, by *asker) error {
	before, _ := strconv.ParseInt(r.FormValue("before"), 10, 64)
	f := store.RunFilter{Before: before, Limit: perPage, State: r.FormValue("state"), Text: strings.TrimSpace(r.FormValue("text"))}
	f.Voyage, _ = strconv.ParseInt(r.FormValue("voyage"), 10, 64)
	voyages, err := s.Store.Voyages(r.Context(), s.Account, by.Actor)
	if err != nil {
		return err
	}
	runs, err := s.Store.Runs(r.Context(), s.Account, by.Actor, f)
	if err != nil {
		return err
	}
	data := map[string]any{"Runs": runs, "Filter": f, "States": store.States, "Voyages": voyages}
	if len(runs) == perPage {
		q := url.Values{"before": {strconv.FormatInt(runs[len(runs)-1].ID, 10)}}
		for _, name := range []string{"voyage", "state", "text"} {
			if v := r.FormValue(name); v != "" {
				q.Set(name, v)
			}
		}
		data["Next"] = "/runs?" + q.Encode()
	}
	s.page(w, r, by, http.StatusOK, "runs", "Runs", data)
	return nil
}

// runView is a run, and what the person may do with it.
type runView struct {
	*store.Run
	Operate bool
	Answer  bool // the question that it waits with
	Ended   bool
	// Hosts and Returned are there once the run has ended.
	Hosts    []store.HostSummary
	Returned string // what the course returned: a text as it is, the rest as JSON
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
	v := &runView{Run: run, Ended: run.Over()}
	if run.VoyageID != nil {
		voyage, err := s.Store.VoyageOf(r.Context(), s.Account, by.Actor, *run.VoyageID)
		if err == nil {
			v.Operate, err = s.Store.Can(r.Context(), s.Account, by.Actor, store.Operate, voyage)
		}
		if err != nil && !errors.Is(err, store.ErrNotFound) {
			return nil, err
		}
	}
	if v.Answer, err = s.Store.CanAnswer(r.Context(), s.Account, by.Actor, run); err != nil || !v.Ended {
		return v, err
	}
	hosts, returned, err := s.Store.Outcome(r.Context(), s.Account, by.Actor, n)
	if err != nil {
		return nil, err
	}
	v.Hosts, v.Returned = hosts, readable(returned)
	return v, nil
}

// readable is a value of a course for people: a text as it is, and anything
// else as JSON with a line for each field. It is "" for none.
func readable(value json.RawMessage) string {
	var text string
	if len(value) == 0 || json.Unmarshal(value, &text) == nil {
		return text
	}
	var b bytes.Buffer
	if json.Indent(&b, value, "", "  ") != nil {
		return string(value)
	}
	return b.String()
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

// answer says yes or no to the question that a run waits with, and shows its
// state.
func (s *server) answer(w http.ResponseWriter, r *http.Request, by *asker) error {
	n, err := id(r)
	if err != nil {
		return err
	}
	yes := r.FormValue("answer") == "yes"
	if !yes && r.FormValue("answer") != "no" {
		return errors.New("the answer: want yes or no")
	}
	if err := s.Store.Answer(r.Context(), s.Account, by.Actor, n, r.FormValue("step"), yes, r.FormValue("comment")); err != nil {
		return err
	}
	return s.runState(w, r, by)
}

// giveUp ends an interrupted run for good, and shows its state.
func (s *server) giveUp(w http.ResponseWriter, r *http.Request, by *asker) error {
	n, err := id(r)
	if err == nil {
		err = s.Store.GiveUp(r.Context(), s.Account, by.Actor, n)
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
	run, err := s.Store.AskAgain(r.Context(), s.Account, by.Actor, v.Run)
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
	// Stdout and Stderr are what a command printed; ID tells the tabs that show
	// them from those of the other events of the page.
	Stdout, Stderr, ID string
	// Commands says that something ran on the host, which the browser asks for
	// at this event of this run.
	Commands bool
	Requests bool // the same, of requests to services
	Run      int64
	Place    store.Place
}

// doing is an operation under way: whether something of it ran on its host, and
// what the last script that failed printed.
type doing struct {
	started, ran   bool
	asked          bool // it made a request to a service
	stdout, stderr string
}

// show makes a line of an event; false if the page leaves it out. What a command
// printed is in its result. One that fails has none, but the event of its
// script came right before: tasks keeps what that printed, by task, for the
// events that follow, and whether there was any such event. A task does one
// operation at a time.
// shortcut: a browser that connects again in the middle of an operation does not
// get what it printed when it failed, until the page is loaded again.
func show(raw []byte, tasks map[string]*doing) (h happening, ok bool, err error) {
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
	case engine.OpStart:
		tasks[e.TaskID] = &doing{started: true}
		if text("question") == "" {
			return h, false, nil
		}
		h.Class, h.What, h.Text = "is-changed", "question", text("name")
	case engine.OpEnd:
		h.What, h.Text, h.Details = text("op"), "ok", text("diff")
		d := tasks[e.TaskID]
		if d == nil {
			d = &doing{}
		}
		delete(tasks, e.TaskID)
		// one whose start was not seen may have run something: the answer says
		h.Commands = h.Host != "" && e.Attrs["replayed"] != true && (d.ran || !d.started)
		h.Requests = e.Attrs["replayed"] != true && d.asked
		switch {
		case e.Attrs["ok"] == false:
			h.Class, h.Text = "is-failed", "failed: "+text("error")
			h.Stdout, h.Stderr = d.stdout, d.stderr
		case text("reason") == "would_ask":
			h.Class, h.Text = "is-changed", "would ask: "+text("name")
		case e.Attrs["skipped"] == true:
			h.Class, h.Text = "is-changed", "would run"
		case e.Attrs["changed"] == true:
			h.Class, h.Text = "is-changed", "changed"
		}
		if out, ok := e.Attrs["out"].(map[string]any); ok && text("op") == "approve" {
			h.Text = strings.TrimSuffix(fmt.Sprintf("yes, by %v: %v", out["by"], out["comment"]), ": ")
		} else if ok { // that of another operation can be of any type
			h.Stdout, _ = out["stdout"].(string)
			h.Stderr, _ = out["stderr"].(string)
		}
	case engine.Exec:
		if wait := text("wait"); wait != "" {
			h.What, h.Text = text("op"), wait
			if why := text("error"); why != "" {
				h.Class, h.Text = "is-failed", wait+": "+why
			}
			return h, true, nil
		}
		if e.Attrs["at_end"] == true {
			h.What, h.Text, h.Commands = "cleaning up", text("script"), true
			h.Stdout, h.Stderr = text("stdout"), text("stderr")
			return h, true, nil
		}
		d := tasks[e.TaskID]
		if d == nil {
			d = &doing{}
			tasks[e.TaskID] = d
		}
		// the events of older runs do not say what ran
		for _, what := range []string{"args", "bytes", "features"} {
			d.ran = d.ran || e.Attrs[what] != nil
		}
		if code := text("exit_code"); code != "" && code != "0" {
			d.stdout, d.stderr = text("stdout"), text("stderr")
		}
		return h, false, nil
	case engine.Request:
		if tasks[e.TaskID] == nil {
			tasks[e.TaskID] = &doing{}
		}
		tasks[e.TaskID].asked = true
		return h, false, nil
	case engine.Log:
		if text("level") == "debug" {
			return h, false, nil
		}
		h.Text = text("msg")
	case engine.Warn:
		h.Class, h.What, h.Text = "is-changed", "warning", strings.TrimSpace(text("msg")+" "+text("error"))
	case engine.RunEnd:
		h.What, h.Text = "end", text("main")
		if why := text("error"); why != "" {
			h.Class, h.Text = "is-failed", why
		}
		if e.Attrs["waiting"] == true {
			h.Class, h.What = "is-changed", "waiting"
		}
	default:
		return h, false, nil
	}
	return h, true, nil
}

// alive is how long live is silent at most.
const alive = 15 * time.Second

// live sends the events of a run as they come, and "state" when that changes.
// It ends with the run. A browser that comes back says what it had last.
func (s *server) live(w http.ResponseWriter, r *http.Request, by *asker) error {
	n, err := id(r)
	if err != nil {
		return err
	}
	var from store.Place
	if last := r.Header.Get("Last-Event-ID"); last != "" {
		if from, err = store.ParsePlace(last); err != nil {
			return err
		}
	}
	ctx := r.Context()
	if _, err := s.Store.Run(ctx, s.Account, by.Actor, n); err != nil {
		return err
	}
	w.Header().Set("Content-Type", "text/event-stream")
	out := http.NewResponseController(w)
	page := template.Must(s.pages["run"].Clone()) // which nothing may execute
	// what the page shows: the run may have gone on since
	state, sent := r.URL.Query().Get("state"), time.Now()
	gone, tasks := errors.New("nobody is there"), map[string]*doing{}
	err = s.Store.Follow(ctx, s.Account, by.Actor, n, from, func(run *store.Run, events []store.Event, over bool) error {
		if err := s.still(ctx, by.user, by.token); err != nil {
			return err
		}
		var b bytes.Buffer
		if len(events) > 0 {
			var lines bytes.Buffer
			for _, e := range events {
				h, ok, err := show(e.Event, tasks)
				if err != nil {
					s.Log.ErrorContext(ctx, "an event is not shown", "run", n, "part", e.Part, "seq", e.Seq, "error", err)
				}
				if ok {
					h.ID, h.Run, h.Place = fmt.Sprintf("%d-%d", e.Part, e.Seq), n, store.Place{Part: e.Part, Seq: e.Seq}
					if err := page.ExecuteTemplate(&lines, "event", h); err != nil {
						return err
					}
				}
			}
			last := events[len(events)-1]
			fmt.Fprintf(&b, "id: %s\n", store.Place{Part: last.Part, Seq: last.Seq})
			for line := range bytes.Lines(lines.Bytes()) {
				fmt.Fprintf(&b, "data: %s\n", bytes.TrimRight(line, "\r\n"))
			}
			b.WriteString("\n")
		}
		if run.State != state {
			state = run.State
			b.WriteString("event: state\ndata: -\n\n")
		}
		if over {
			b.WriteString("event: end\ndata: -\n\n")
		} else if b.Len() == 0 && time.Since(sent) >= alive {
			b.WriteString(": still here\n\n")
		}
		if b.Len() > 0 {
			if _, err := w.Write(b.Bytes()); err != nil || out.Flush() != nil {
				return gone
			}
			sent = time.Now()
		}
		return nil
	})
	if err != nil && !errors.Is(err, gone) && ctx.Err() == nil {
		// the headers are gone: the browser comes back, and hears it then
		s.Log.ErrorContext(ctx, "the events of a run stop", "run", n, "error", err)
	}
	return nil
}
