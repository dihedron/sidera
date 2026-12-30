package web

import (
	"cmp"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strconv"
	"strings"

	"github.com/dihedron/sidera/internal/serve/store"
)

// listed is a project in the list, and whether the person may remove it.
type listed struct {
	store.Project
	Remove bool
}

// projects shows the projects, with the form for a new one if the person may
// add it.
func (s *server) projects(w http.ResponseWriter, r *http.Request, by *asker) error {
	projects, err := s.Store.Projects(r.Context(), s.Account, by.Actor)
	if err != nil {
		return err
	}
	all := make([]listed, len(projects))
	for i, p := range projects {
		all[i].Project = p
		if all[i].Remove, err = s.may(r, by, store.Administer, store.Object{Kind: store.OfProject, ID: p.ID}); err != nil {
			return err
		}
	}
	add, err := s.may(r, by, store.Administer, store.Account)
	if err == nil {
		s.page(w, r, by, http.StatusOK, "projects", "Projects", map[string]any{"Projects": all, "Add": add})
	}
	return err
}

// addProject adds a project: a Git repository, on the branch main if no other
// is named, or a directory of the server.
func (s *server) addProject(w http.ResponseWriter, r *http.Request, by *asker) error {
	name, url, directory := r.FormValue("name"), strings.TrimSpace(r.FormValue("url")), strings.TrimSpace(r.FormValue("directory"))
	if (url == "") == (directory == "") {
		return errors.New("a project is a Git repository or a directory: fill in one of them")
	}
	if url == "" {
		_, err := s.Store.AddProject(r.Context(), s.Account, by.Actor, name, directory)
		if err == nil {
			s.to(w, r, "/projects")
		}
		return err
	}
	n, err := s.Store.AddGitProject(r.Context(), s.Account, by.Actor, name, url, cmp.Or(strings.TrimSpace(r.FormValue("branch")), "main"))
	if err == nil {
		s.to(w, r, "/projects/"+strconv.FormatInt(n, 10))
	}
	return err
}

// projectView is a project, and what the person may do with it.
type projectView struct {
	store.Project
	Revisions           []store.Revision
	Approve, Administer bool
	Notify              rulesView
}

// projectOf is the project of the request with its latest commits, and what
// the person may do with it.
func (s *server) projectOf(r *http.Request, by *asker) (*projectView, error) {
	n, err := id(r)
	if err != nil {
		return nil, err
	}
	p, err := s.Store.ProjectOf(r.Context(), s.Account, by.Actor, n)
	if err != nil {
		return nil, err
	}
	v := &projectView{Project: p}
	if v.Revisions, err = s.Store.Revisions(r.Context(), s.Account, by.Actor, n, 20); err != nil {
		return nil, err
	}
	for action, may := range map[store.Action]*bool{store.Approve: &v.Approve, store.Administer: &v.Administer} {
		if *may, err = s.may(r, by, action, store.Object{Kind: store.OfProject, ID: n}); err != nil {
			return nil, err
		}
	}
	return v, nil
}

// project shows a project.
func (s *server) project(w http.ResponseWriter, r *http.Request, by *asker) error {
	v, err := s.projectOf(r, by)
	if err == nil {
		v.Notify, err = s.rulesFor(r, by, "project "+strconv.FormatInt(v.ID, 10))
	}
	if err == nil {
		s.page(w, r, by, http.StatusOK, "project", "Project "+v.Name, v)
	}
	return err
}

// projectState is the part of the page of a project that changes as commits
// arrive.
func (s *server) projectState(w http.ResponseWriter, r *http.Request, by *asker) error {
	v, err := s.projectOf(r, by)
	if err == nil {
		s.render(w, r, http.StatusOK, "project", "commits", v)
	}
	return err
}

// changeProject makes a change of a project, and shows it again.
func (s *server) changeProject(w http.ResponseWriter, r *http.Request, f func(project int64) error) error {
	n, err := id(r)
	if err == nil {
		err = f(n)
	}
	if err == nil {
		s.to(w, r, "/projects/"+strconv.FormatInt(n, 10))
	}
	return err
}

// approve approves a commit; base is the one the person saw it compared with.
func (s *server) approve(w http.ResponseWriter, r *http.Request, by *asker) error {
	return s.changeProject(w, r, func(n int64) error {
		return s.Store.Approve(r.Context(), s.Account, by.Actor, n, r.FormValue("commit"), r.FormValue("base"))
	})
}

// approval sets whether new commits wait for a person or are approved by
// themselves.
func (s *server) approval(w http.ResponseWriter, r *http.Request, by *asker) error {
	return s.changeProject(w, r, func(n int64) error {
		return s.Store.SetApproval(r.Context(), s.Account, by.Actor, n, r.FormValue("by") == "person")
	})
}

func (s *server) look(w http.ResponseWriter, r *http.Request, by *asker) error {
	return s.changeProject(w, r, func(n int64) error { return s.Store.Look(r.Context(), s.Account, by.Actor, n) })
}

// removeProject removes a project and goes back to the list.
func (s *server) removeProject(w http.ResponseWriter, r *http.Request, by *asker) error {
	n, err := id(r)
	if err == nil {
		err = s.Store.RemoveProject(r.Context(), s.Account, by.Actor, n)
	}
	if err == nil {
		s.to(w, r, "/projects")
	}
	return err
}

// fleets shows the fleets, with the form for a new one if the person may add
// it.
func (s *server) fleets(w http.ResponseWriter, r *http.Request, by *asker) error {
	fleets, err := s.Store.Fleets(r.Context(), s.Account, by.Actor)
	if err != nil {
		return err
	}
	projects, err := s.Store.Projects(r.Context(), s.Account, by.Actor)
	if err != nil {
		return err
	}
	add, err := s.may(r, by, store.EditFleet, store.Account)
	if err == nil {
		s.page(w, r, by, http.StatusOK, "fleets", "Fleets", map[string]any{"Fleets": fleets, "Projects": projects, "Add": add})
	}
	return err
}

// addFleet adds a fleet: one of the database, or one that a file of a project
// describes if a project is chosen.
func (s *server) addFleet(w http.ResponseWriter, r *http.Request, by *asker) error {
	var (
		n   int64
		err error
	)
	if r.FormValue("project") == "" {
		n, err = s.Store.AddFleet(r.Context(), s.Account, by.Actor, r.FormValue("name"))
	} else {
		project, perr := number(r, "project")
		if perr != nil {
			return perr
		}
		n, err = s.Store.AddProjectFleet(r.Context(), s.Account, by.Actor, r.FormValue("name"), project, r.FormValue("source"))
	}
	if err == nil {
		s.to(w, r, "/fleets/"+strconv.FormatInt(n, 10))
	}
	return err
}

// member is a host or a group of a fleet of the database.
type member struct{ Name, Address, Groups, Spec string }

// members are the hosts or the groups of a fleet for the page, each with its
// JSON to edit.
func members(raw []json.RawMessage) ([]member, error) {
	var out []member
	for _, b := range raw {
		var h struct {
			Name, Address string
			Groups        []string
		}
		if err := json.Unmarshal(b, &h); err != nil {
			return nil, err
		}
		out = append(out, member{h.Name, h.Address, strings.Join(h.Groups, ", "), string(b)})
	}
	return out, nil
}

// fleet shows a fleet. The hosts and groups of one from a project are in its
// file, and are not listed.
func (s *server) fleet(w http.ResponseWriter, r *http.Request, by *asker) error {
	n, err := id(r)
	if err != nil {
		return err
	}
	fleets, err := s.Store.Fleets(r.Context(), s.Account, by.Actor)
	if err != nil {
		return err
	}
	i := slices.IndexFunc(fleets, func(f store.Fleet) bool { return f.ID == n })
	if i < 0 {
		return store.ErrNotFound // or not theirs to see
	}
	data := map[string]any{"Fleet": fleets[i]}
	o := store.Object{Kind: store.OfFleet, ID: n}
	for name, action := range map[string]store.Action{"Edit": store.EditFleet, "Administer": store.Administer} {
		if data[name], err = s.may(r, by, action, o); err != nil {
			return err
		}
	}
	if fleets[i].Project == nil {
		raw, err := s.Store.FleetJSON(r.Context(), s.Account, by.Actor, n)
		if err != nil {
			return err
		}
		var all struct{ Hosts, Groups []json.RawMessage }
		if err := json.Unmarshal(raw, &all); err != nil {
			return err
		}
		if data["Hosts"], err = members(all.Hosts); err != nil {
			return err
		}
		if data["Groups"], err = members(all.Groups); err != nil {
			return err
		}
	}
	s.page(w, r, by, http.StatusOK, "fleet", "Fleet "+fleets[i].Name, data)
	return nil
}

// putInFleet adds or replaces a host or a group: its fields, and any other in
// JSON.
func (s *server) putInFleet(w http.ResponseWriter, r *http.Request, by *asker) error {
	n, err := id(r)
	if err != nil {
		return err
	}
	spec := map[string]any{}
	if more := strings.TrimSpace(r.FormValue("more")); more != "" {
		if err := json.Unmarshal([]byte(more), &spec); err != nil {
			return fmt.Errorf("the other settings: want a JSON object: %w", err)
		}
		if spec == nil { // null
			return errors.New("the other settings: want a JSON object")
		}
	}
	for _, name := range []string{"name", "address", "user"} {
		if v := strings.TrimSpace(r.FormValue(name)); v != "" {
			spec[name] = v
		}
	}
	if groups := strings.FieldsFunc(r.FormValue("groups"), func(c rune) bool { return c == ',' || c == ' ' }); len(groups) > 0 {
		spec["groups"] = groups
	}
	b, err := json.Marshal(spec)
	if err != nil {
		return err
	}
	put := s.Store.PutHost
	if r.FormValue("kind") == "group" {
		put = s.Store.PutGroup
	}
	if err := put(r.Context(), s.Account, by.Actor, n, b); err != nil {
		return err
	}
	s.to(w, r, "/fleets/"+strconv.FormatInt(n, 10))
	return nil
}

// takeFromFleet removes a host or a group from a fleet.
func (s *server) takeFromFleet(w http.ResponseWriter, r *http.Request, by *asker) error {
	n, err := id(r)
	if err != nil {
		return err
	}
	take := s.Store.RemoveHost
	if r.FormValue("kind") == "group" {
		take = s.Store.RemoveGroup
	}
	if err := take(r.Context(), s.Account, by.Actor, n, r.FormValue("name")); err != nil {
		return err
	}
	s.to(w, r, "/fleets/"+strconv.FormatInt(n, 10))
	return nil
}

// removeFleet removes a fleet and goes back to the list.
func (s *server) removeFleet(w http.ResponseWriter, r *http.Request, by *asker) error {
	n, err := id(r)
	if err == nil {
		err = s.Store.RemoveFleet(r.Context(), s.Account, by.Actor, n)
	}
	if err == nil {
		s.to(w, r, "/fleets")
	}
	return err
}

// audit shows a page of the audit log, the newest first; before is the last
// entry of the page above.
func (s *server) audit(w http.ResponseWriter, r *http.Request, by *asker) error {
	before, _ := strconv.ParseInt(r.FormValue("before"), 10, 64)
	entries, err := s.Store.Audit(r.Context(), s.Account, by.Actor, before, perPage)
	if err != nil {
		return err
	}
	data := map[string]any{"Entries": entries}
	if len(entries) == perPage {
		data["Next"] = entries[len(entries)-1].ID
	}
	s.page(w, r, by, http.StatusOK, "audit", "Audit log", data)
	return nil
}
