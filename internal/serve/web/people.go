package web

import (
	"errors"
	"net/http"
	"slices"
	"strconv"
	"strings"

	"github.com/dihedron/sidera/internal/serve/store"
)

// choice is an entry of a list in a form.
type choice struct{ Value, Text string }

// objects are what a role can be granted on, "KIND ID" each.
func (s *server) objects(r *http.Request, by *asker) ([]choice, error) {
	out := []choice{{"account 0", "everything"}}
	projects, err := s.Store.Projects(r.Context(), s.Account, by.Actor)
	if err != nil {
		return nil, err
	}
	for _, p := range projects {
		out = append(out, choice{"project " + strconv.FormatInt(p.ID, 10), "project " + p.Name})
	}
	fleets, err := s.Store.Fleets(r.Context(), s.Account, by.Actor)
	if err != nil {
		return nil, err
	}
	for _, f := range fleets {
		out = append(out, choice{"fleet " + strconv.FormatInt(f.ID, 10), "fleet " + f.Name})
	}
	voyages, err := s.Store.Voyages(r.Context(), s.Account, by.Actor)
	if err != nil {
		return nil, err
	}
	for _, v := range voyages {
		out = append(out, choice{"voyage " + strconv.FormatInt(v.ID, 10), "voyage " + v.Name})
	}
	return out, nil
}

// people shows the users, the groups and who has which role on what.
func (s *server) people(w http.ResponseWriter, r *http.Request, by *asker) error {
	users, err := s.Store.Users(r.Context(), s.Account, by.Actor)
	if err != nil {
		return err
	}
	groups, err := s.Store.Groups(r.Context(), s.Account, by.Actor)
	if err != nil {
		return err
	}
	holdings, err := s.Store.Holdings(r.Context(), s.Account, by.Actor)
	if err != nil {
		return err
	}
	objects, err := s.objects(r, by)
	if err != nil {
		return err
	}
	isProgram := func(u store.User) bool { return u.Provider == store.Program }
	people, programs := slices.DeleteFunc(slices.Clone(users), isProgram), []store.User{}
	for _, u := range users {
		if isProgram(u) {
			programs = append(programs, u)
		}
	}
	s.page(w, r, by, http.StatusOK, "people", "People and roles", map[string]any{
		"Users": people, "Programs": programs, "Everybody": users, "Groups": groups, "Holdings": holdings, "Objects": objects, "Roles": store.Roles(store.OfAccount), "Me": by.ID,
		"Emergency": s.Emergency, "Ways": s.groupsOf(),
	})
	return nil
}

// groupsOf are the providers that a new group can be of: sidera itself first.
func (s *server) groupsOf() []choice {
	out := []choice{{store.Local, "sidera, with members chosen here"}}
	for _, p := range s.Providers {
		out = append(out, choice{p.Name(), p.Title() + ", with the members that it has there"})
	}
	return out
}

// done shows the people again after a change.
func (s *server) done(w http.ResponseWriter, r *http.Request, err error) error {
	if err == nil {
		s.to(w, r, "/people")
	}
	return err
}

func (s *server) addUser(w http.ResponseWriter, r *http.Request, by *asker) error {
	_, err := s.Store.AddUser(r.Context(), s.Account, by.Actor, r.FormValue("name"), r.FormValue("password"))
	return s.done(w, r, err)
}

// changeUser disables or enables a user, or gives them a new password.
func (s *server) changeUser(w http.ResponseWriter, r *http.Request, by *asker) error {
	n, err := id(r)
	if err != nil {
		return err
	}
	switch r.PathValue("action") {
	case "disable":
		err = s.Store.SetDisabled(r.Context(), s.Account, by.Actor, n, true)
	case "enable":
		err = s.Store.SetDisabled(r.Context(), s.Account, by.Actor, n, false)
	case "password":
		err = s.Store.ResetPassword(r.Context(), s.Account, by.Actor, n, r.FormValue("password"))
	default:
		err = store.ErrNotFound
	}
	return s.done(w, r, err)
}

func (s *server) addGroup(w http.ResponseWriter, r *http.Request, by *asker) error {
	of := r.FormValue("provider")
	if of == "" {
		of = store.Local
	}
	if of != store.Local && s.provider(of) == nil {
		return errors.New("choose where the members come from")
	}
	_, err := s.Store.AddGroup(r.Context(), s.Account, by.Actor, of, r.FormValue("name"))
	return s.done(w, r, err)
}

// member adds a user to a group, or takes them out.
func (s *server) member(w http.ResponseWriter, r *http.Request, by *asker) error {
	group, err := id(r)
	if err != nil {
		return err
	}
	action := r.PathValue("action")
	if action != "add" && action != "take" {
		return store.ErrNotFound
	}
	user, err := number(r, "user")
	if err != nil {
		return err
	}
	return s.done(w, r, s.Store.SetMember(r.Context(), s.Account, by.Actor, group, user, action == "add"))
}

// numbered reads "KIND ID".
func numbered(text string) (kind string, n int64, err error) {
	kind, rest, _ := strings.Cut(text, " ")
	n, err = strconv.ParseInt(rest, 10, 64)
	return kind, n, err
}

// grant gives a role on an object to a user or a group, or takes it back.
func (s *server) grant(w http.ResponseWriter, r *http.Request, by *asker) error {
	who, n, err := numbered(r.FormValue("who"))
	if err != nil {
		return errors.New("choose a user or a group")
	}
	to := store.Subject{User: n}
	if who == "group" {
		to = store.Subject{Group: n}
	}
	kind, n, err := numbered(r.FormValue("on"))
	if err != nil {
		return errors.New("choose what the role is on")
	}
	o, role := store.Object{Kind: store.Kind(kind), ID: n}, store.Role(r.FormValue("role"))
	switch r.PathValue("action") {
	case "add":
		err = s.Store.Grant(r.Context(), s.Account, by.Actor, to, role, o)
	case "take":
		err = s.Store.Revoke(r.Context(), s.Account, by.Actor, to, role, o)
	default:
		err = store.ErrNotFound
	}
	return s.done(w, r, err)
}
