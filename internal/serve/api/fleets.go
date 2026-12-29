package api

import (
	"encoding/json"
	"net/http"
	"slices"

	"github.com/dihedron/sidera/internal/serve/store"
)

type fleet struct {
	named
	Project int64  `json:"project_id,omitzero"` // whose Source lists the hosts
	Source  string `json:"source,omitempty"`
}

func fleetOf(f store.Fleet) fleet {
	out := fleet{named: named{f.ID, f.Name}}
	if f.Project != nil && f.Source != nil {
		out.Project, out.Source = *f.Project, *f.Source
	}
	return out
}

// fleets lists the fleets that the program may see, by name.
func (s *server) fleets(w http.ResponseWriter, r *http.Request, by *store.Caller) error {
	q, err := query(r, "limit", "after")
	if err != nil {
		return err
	}
	all, err := s.Store.Fleets(r.Context(), s.Account, by.Actor)
	if err != nil {
		return err
	}
	out, err := part(q, all, func(f store.Fleet) int64 { return f.ID }, fleetOf)
	if err != nil {
		return err
	}
	return s.ok(w, r, out)
}

// fleetIn is the fleet in the path, if the program may see it.
func (s *server) fleetIn(r *http.Request, by *store.Caller) (store.Fleet, error) {
	n, err := id(r)
	if err != nil {
		return store.Fleet{}, err
	}
	all, err := s.Store.Fleets(r.Context(), s.Account, by.Actor)
	if err != nil {
		return store.Fleet{}, err
	}
	i := slices.IndexFunc(all, func(f store.Fleet) bool { return f.ID == n })
	if i < 0 {
		return store.Fleet{}, store.ErrNotFound
	}
	return all[i], nil
}

// fleet gives a fleet with its hosts and groups, as a fleet file in JSON has
// them; without, if they are in a project.
func (s *server) fleet(w http.ResponseWriter, r *http.Request, by *store.Caller) error {
	f, err := s.fleetIn(r, by)
	if err != nil {
		return err
	}
	out := struct {
		fleet
		Hosts  []json.RawMessage `json:"hosts,omitempty"`
		Groups []json.RawMessage `json:"groups,omitempty"`
	}{fleet: fleetOf(f)}
	if f.Project == nil {
		raw, err := s.Store.FleetJSON(r.Context(), s.Account, by.Actor, f.ID)
		if err != nil {
			return seen(err)
		}
		if err := json.Unmarshal(raw, &out); err != nil {
			return err
		}
	}
	return s.ok(w, r, out)
}

// putHost adds a host to a fleet, or replaces the one of that name. The body
// is what host() takes; its name is in the path.
func (s *server) putHost(w http.ResponseWriter, r *http.Request, by *store.Caller) error {
	f, err := s.fleetIn(r, by)
	if err != nil {
		return err
	}
	var in map[string]json.RawMessage
	if _, err := read(r, &in, false); err != nil {
		return err
	}
	if in == nil {
		return bad("invalid_body", "The body: want a JSON object.")
	}
	name, err := json.Marshal(r.PathValue("name"))
	if err != nil {
		return err
	}
	if own, there := in["name"]; there && string(own) != string(name) {
		return bad("invalid_body", "The body has another name than the path: leave it out.")
	}
	in["name"] = name
	spec, err := json.Marshal(in)
	if err != nil {
		return err
	}
	if err := s.Store.PutHost(r.Context(), s.Account, by.Actor, f.ID, spec); err != nil {
		return err
	}
	return s.ok(w, r, json.RawMessage(spec))
}

// removeHost takes a host out of a fleet.
func (s *server) removeHost(w http.ResponseWriter, r *http.Request, by *store.Caller) error {
	f, err := s.fleetIn(r, by)
	if err != nil {
		return err
	}
	if err := s.Store.RemoveHost(r.Context(), s.Account, by.Actor, f.ID, r.PathValue("name")); err != nil {
		return err
	}
	w.WriteHeader(http.StatusNoContent)
	return nil
}
