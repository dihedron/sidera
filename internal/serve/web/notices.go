package web

import (
	"errors"
	"net/http"
	"slices"
	"strconv"
	"strings"

	"github.com/dihedron/sidera/internal/serve/store"
)

// rulesView is the list of the rules that count for something, with the last
// message of each.
type rulesView struct {
	On     string // "voyage 3", "project 3" or "account"
	Rules  []store.Rule
	Change bool // the person may
}

// Waits tells whether a message is on its way, so that the list is asked for
// again.
func (v rulesView) Waits() bool {
	return slices.ContainsFunc(v.Rules, func(r store.Rule) bool { return r.LastState == "due" })
}

// Of is what a rule is for, as rulesView.On.
func (rulesView) Of(r store.Rule) string { return ruleOn(r) }

func ruleOn(r store.Rule) string {
	switch {
	case r.Voyage != nil:
		return "voyage " + strconv.FormatInt(*r.Voyage, 10)
	case r.Project != nil:
		return "project " + strconv.FormatInt(*r.Project, 10)
	}
	return "account"
}

// ruleFor is a new rule for what on says, as ruleOn does.
func ruleFor(on string) (r store.Rule, err error) {
	kind, number, _ := strings.Cut(on, " ")
	if on == "account" {
		return r, nil
	}
	n, err := strconv.ParseInt(number, 10, 64)
	switch {
	case err != nil:
		return r, store.ErrNotFound
	case kind == "voyage":
		r.Voyage = &n
	case kind == "project":
		r.Project = &n
	default:
		return r, store.ErrNotFound
	}
	return r, nil
}

// rulePage is the page that has the rules of the same thing as r.
func rulePage(r store.Rule) string {
	switch {
	case r.Voyage != nil:
		return "/voyages/" + strconv.FormatInt(*r.Voyage, 10)
	case r.Project != nil:
		return "/projects/" + strconv.FormatInt(*r.Project, 10)
	}
	return "/notices"
}

// rulesFor are the rules that count for what a page is about.
func (s *server) rulesFor(r *http.Request, by *asker, on string) (v rulesView, err error) {
	of, err := ruleFor(on)
	if err != nil {
		return v, err
	}
	v.On = on
	if v.Change, err = s.may(r, by, store.Administer, store.Account); err != nil {
		return v, err
	}
	switch {
	case of.Voyage != nil:
		v.Rules, err = s.Store.RulesOfVoyage(r.Context(), s.Account, by.Actor, *of.Voyage)
	case of.Project != nil:
		v.Rules, err = s.Store.Rules(r.Context(), s.Account, by.Actor, store.Object{Kind: store.OfProject, ID: *of.Project})
	default:
		v.Rules, err = s.Store.Rules(r.Context(), s.Account, by.Actor, store.Account)
	}
	return v, err
}

// rules is the list of rules alone, while a message is on its way.
func (s *server) rules(w http.ResponseWriter, r *http.Request, by *asker) error {
	v, err := s.rulesFor(r, by, r.FormValue("on"))
	if err == nil {
		s.render(w, r, http.StatusOK, "notices", "rules", v)
	}
	return err
}

// notices shows the rules for everything, the channels, and what was not sent.
func (s *server) notices(w http.ResponseWriter, r *http.Request, by *asker) error {
	rules, err := s.rulesFor(r, by, "account")
	if err != nil {
		return err
	}
	channels, err := s.Store.Channels(r.Context(), s.Account, by.Actor)
	if err != nil {
		return err
	}
	unsent, err := s.Store.Unsent(r.Context(), s.Account, by.Actor)
	if err == nil {
		s.page(w, r, by, http.StatusOK, "notices", "Notifications", map[string]any{"Notify": rules, "Channels": channels, "Unsent": unsent})
	}
	return err
}

// newRule shows the form for a new rule, with the events that most want.
func (s *server) newRule(w http.ResponseWriter, r *http.Request, by *asker) error {
	rule, err := ruleFor(r.FormValue("on"))
	if err != nil {
		return err
	}
	for _, e := range store.NoticeEvents {
		if e.Default {
			rule.Events = append(rule.Events, e.Name)
		}
	}
	// their names are for the title only: AddRule has the last word
	switch {
	case rule.Voyage != nil:
		v, err := s.Store.VoyageOf(r.Context(), s.Account, by.Actor, *rule.Voyage)
		if err != nil {
			return err
		}
		rule.VoyageOf = v.Name
	case rule.Project != nil:
		p, err := s.Store.ProjectOf(r.Context(), s.Account, by.Actor, *rule.Project)
		if err != nil {
			return err
		}
		rule.ProjectOf = p.Name
	}
	return s.ruleFields(w, r, by, "New rule for ", rule)
}

// editRule shows the form with what a rule is now.
func (s *server) editRule(w http.ResponseWriter, r *http.Request, by *asker) error {
	n, err := id(r)
	if err != nil {
		return err
	}
	rule, err := s.Store.RuleOf(r.Context(), s.Account, by.Actor, n)
	if err != nil {
		return err
	}
	return s.ruleFields(w, r, by, "Change a rule for ", rule)
}

// eventChoice is an event in the form.
type eventChoice struct {
	store.NoticeEvent
	Chosen bool
}

// ruleFields is the form for a rule, for those who may add one.
func (s *server) ruleFields(w http.ResponseWriter, r *http.Request, by *asker, title string, rule store.Rule) error {
	channels, err := s.Store.Channels(r.Context(), s.Account, by.Actor) // an administrator's to read
	if err != nil {
		return err
	}
	switch {
	case rule.Voyage != nil:
		title += "the voyage " + rule.VoyageOf
	case rule.Project != nil:
		title += "the project " + rule.ProjectOf
	default:
		title += "everything"
	}
	var events []eventChoice
	for _, e := range store.NoticeEvents {
		if rule.Voyage == nil || e.Name != store.EventCommit { // a project has commits, a voyage has none
			events = append(events, eventChoice{e, slices.Contains(rule.Events, e.Name)})
		}
	}
	s.page(w, r, by, http.StatusOK, "rule-edit", title, map[string]any{
		"Title": title, "Rule": rule, "On": ruleOn(rule), "Events": events, "Channels": channels,
		"Mail": slices.ContainsFunc(channels, store.Channel.Mail), "Addresses": strings.Join(rule.Addresses, "\n"), "Most": store.MaxAddresses,
	})
	return nil
}

// ruleFrom reads the form into a rule.
func ruleFrom(r *http.Request, rule *store.Rule) error {
	if err := r.ParseForm(); err != nil {
		return err
	}
	rule.Events, rule.Channel = r.Form["event"], r.FormValue("channel")
	rule.Addresses = strings.FieldsFunc(r.FormValue("addresses"), func(c rune) bool { return strings.ContainsRune(" \t\r\n,;", c) })
	return nil
}

// addRule adds a rule, and shows what it is for.
func (s *server) addRule(w http.ResponseWriter, r *http.Request, by *asker) error {
	rule, err := ruleFor(r.FormValue("on"))
	if err != nil {
		return err
	}
	if err := ruleFrom(r, &rule); err != nil {
		return err
	}
	if _, err := s.Store.AddRule(r.Context(), s.Account, by.Actor, rule); err != nil {
		return err
	}
	s.to(w, r, rulePage(rule))
	return nil
}

// changeRule replaces what a rule tells, and to whom.
func (s *server) changeRule(w http.ResponseWriter, r *http.Request, by *asker) error {
	return s.withRule(w, r, by, func(rule store.Rule) error {
		if err := ruleFrom(r, &rule); err != nil {
			return err
		}
		return s.Store.ChangeRule(r.Context(), s.Account, by.Actor, rule)
	})
}

// actOnRule sends a test message to a rule, or removes it.
func (s *server) actOnRule(w http.ResponseWriter, r *http.Request, by *asker) error {
	return s.withRule(w, r, by, func(rule store.Rule) error {
		switch r.PathValue("action") {
		case "test":
			return s.Store.TestRule(r.Context(), s.Account, by.Actor, rule.ID)
		case "remove":
			return s.Store.RemoveRule(r.Context(), s.Account, by.Actor, rule.ID)
		}
		return store.ErrNotFound
	})
}

// withRule makes a change of the rule of a request, and shows what the rule is
// for. The store checks the rights, and writes down who has none.
func (s *server) withRule(w http.ResponseWriter, r *http.Request, by *asker, f func(store.Rule) error) error {
	n, err := id(r)
	if err != nil {
		return err
	}
	rule, err := s.Store.RuleOf(r.Context(), s.Account, by.Actor, n) // before it is gone
	if err != nil && !errors.Is(err, store.ErrDenied) {
		return err
	}
	rule.ID = n
	if err := f(rule); err != nil {
		return err
	}
	s.to(w, r, rulePage(rule))
	return nil
}
