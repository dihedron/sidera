package store

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/dihedron/sidera/internal/fleet"
	"github.com/dihedron/sidera/internal/lang"
)

// ErrOfProject is returned for a change of a fleet whose hosts are in a project.
var ErrOfProject = errors.New("the fleet belongs to a project: change it there")

// ErrInUse is returned for an object that others still name.
var ErrInUse = errors.New("something still uses it")

// inUse is known, for a statement that removes a row.
func inUse(tag pgconn.CommandTag, err error) error {
	var pe *pgconn.PgError
	if errors.As(err, &pe) && pe.Code == "23503" {
		return ErrInUse
	}
	return one(tag, err)
}

// Project is a directory with courses, or a branch of a Git repository.
type Project struct {
	ID              int64
	Name, Directory string
	URL, Branch     string
	Approval        bool       // a new commit waits for somebody to approve it
	Approved        string     // the commit that runs use, or ""
	AskedAt         time.Time  // to look for commits
	HeardAt         *time.Time // the AskedAt that a worker did it for
	LookedAt        *time.Time
	Error           string // why a worker could not look for commits
}

const projectColumns = `id, name, directory, url, branch, approval, approved, asked_at, heard_at, looked_at, error`

// Waits tells whether a worker has yet to look for commits.
func (p Project) Waits() bool {
	return p.URL != "" && (p.HeardAt == nil || p.HeardAt.Before(p.AskedAt))
}

func (p Project) object() Object { return Object{Kind: OfProject, ID: p.ID} }

// AddProject adds a project, whose directory must be absolute.
func (s *Store) AddProject(ctx context.Context, account string, by Actor, name, directory string) (id int64, err error) {
	if err := CheckName(name); err != nil {
		return 0, err
	}
	if s.o.GitOnly {
		return 0, errors.New("a project is a Git repository: a directory of the machine is for the development mode")
	}
	if !filepath.IsAbs(directory) {
		return 0, fmt.Errorf("the directory %q: want an absolute path", directory)
	}
	err = s.change(ctx, account, by, Administer, Account, "add project", name+" "+directory, func(tx pgx.Tx) error {
		return tx.QueryRow(ctx, `INSERT INTO projects (account, name, directory) VALUES ($1, $2, $3) RETURNING id`, account, name, filepath.Clean(directory)).Scan(&id)
	})
	return id, err
}

// RemoveProject removes a project that no fleet and no voyage names. Its
// files stay.
func (s *Store) RemoveProject(ctx context.Context, account string, by Actor, id int64) error {
	return s.remove(ctx, account, by, Account, Object{Kind: OfProject, ID: id}, `DELETE FROM projects WHERE account = $1 AND id = $2`)
}

// remove removes an object, with the grants on it.
func (s *Store) remove(ctx context.Context, account string, by Actor, on, o Object, statement string) error {
	return s.change(ctx, account, by, Administer, on, "remove "+string(o.Kind), o.String(), func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `DELETE FROM grants WHERE account = $1 AND kind = $2 AND object = $3`, account, o.Kind, o.ID); err != nil {
			return err
		}
		return inUse(tx.Exec(ctx, statement, account, o.ID))
	})
}

// Projects lists the projects that the actor may see.
func (s *Store) Projects(ctx context.Context, account string, by Actor) ([]Project, error) {
	rows, err := s.pool.Query(ctx, `SELECT `+projectColumns+` FROM projects WHERE account = $1 ORDER BY name`, account)
	return visible(ctx, s, account, by, rows, err, Project.object)
}

// visible reads the rows that the actor may see.
func visible[T any](ctx context.Context, s *Store, account string, by Actor, rows pgx.Rows, err error, object func(T) Object) ([]T, error) {
	if err != nil {
		return nil, err
	}
	all, err := pgx.CollectRows(rows, pgx.RowToStructByPos[T])
	if err != nil || by.server {
		return all, err
	}
	grants, err := grantsOf(ctx, s.pool, account, by.ID)
	if err != nil {
		return nil, err
	}
	return slices.DeleteFunc(all, func(x T) bool { return !Allow(grants, See, object(x)) }), nil
}

// Fleet is a collection of hosts. Project and Source are nil when its hosts
// are in the database.
type Fleet struct {
	ID      int64
	Name    string
	Project *int64
	Source  *string // a file of the project, or plugin:NAME
}

func (f Fleet) object() Object { return Object{Kind: OfFleet, ID: f.ID} }

// checkFile refuses a path that leaves its project.
func checkFile(file string) error {
	if !filepath.IsLocal(filepath.FromSlash(file)) || path.Clean(file) != file || strings.ContainsAny(file, "\\\x00") {
		return fmt.Errorf("the file %q: want a path in the project, with /", file)
	}
	return nil
}

var pluginName = regexp.MustCompile(`^[a-z][a-z0-9_-]{0,62}$`)

// AddFleet adds a fleet whose hosts are in the database.
func (s *Store) AddFleet(ctx context.Context, account string, by Actor, name string) (int64, error) {
	return s.addFleet(ctx, account, by, EditFleet, name, nil, nil)
}

// AddProjectFleet adds a fleet that a file or a plugin of a project lists.
func (s *Store) AddProjectFleet(ctx context.Context, account string, by Actor, name string, project int64, source string) (int64, error) {
	if p, ok := strings.CutPrefix(source, lang.PluginSource); ok {
		if !pluginName.MatchString(p) {
			return 0, fmt.Errorf("invalid plugin name %q", p)
		}
	} else if err := checkFile(source); err != nil {
		return 0, err
	}
	return s.addFleet(ctx, account, by, Administer, name, &project, &source)
}

// addFleet adds a fleet: one of the database if project and source are nil,
// or else one that a file of the project describes.
func (s *Store) addFleet(ctx context.Context, account string, by Actor, action Action, name string, project *int64, source *string) (id int64, err error) {
	if err := CheckName(name); err != nil {
		return 0, err
	}
	err = s.change(ctx, account, by, action, Account, "add fleet", name, func(tx pgx.Tx) error {
		return tx.QueryRow(ctx, `INSERT INTO fleets (account, name, project_id, source) VALUES ($1, $2, $3, $4) RETURNING id`, account, name, project, source).Scan(&id)
	})
	return id, err
}

// RemoveFleet removes a fleet that no voyage names.
func (s *Store) RemoveFleet(ctx context.Context, account string, by Actor, id int64) error {
	o := Object{Kind: OfFleet, ID: id}
	return s.remove(ctx, account, by, o, o, `DELETE FROM fleets WHERE account = $1 AND id = $2`)
}

// Fleets lists the fleets that the actor may see.
func (s *Store) Fleets(ctx context.Context, account string, by Actor) ([]Fleet, error) {
	rows, err := s.pool.Query(ctx, `SELECT id, name, project_id, source FROM fleets WHERE account = $1 ORDER BY name`, account)
	return visible(ctx, s, account, by, rows, err, Fleet.object)
}

// PutHost adds a host to a fleet of the database, or replaces the one of the
// same name. spec is an entry of "hosts" in a fleet file in JSON.
func (s *Store) PutHost(ctx context.Context, account string, by Actor, fleet int64, spec []byte) error {
	return s.put(ctx, account, by, fleet, "host", spec, `INSERT INTO hosts (account, fleet_id, name, spec) VALUES ($1, $2, $3, $4)
		ON CONFLICT (account, fleet_id, name) DO UPDATE SET spec = excluded.spec`)
}

// PutGroup is PutHost for a group.
func (s *Store) PutGroup(ctx context.Context, account string, by Actor, fleet int64, spec []byte) error {
	return s.put(ctx, account, by, fleet, "group", spec, `INSERT INTO host_groups (account, fleet_id, name, spec) VALUES ($1, $2, $3, $4)
		ON CONFLICT (account, fleet_id, name) DO UPDATE SET spec = excluded.spec`)
}

// put adds a host or a group to a fleet, or replaces it; spec is its JSON,
// and what says which of the two it is.
func (s *Store) put(ctx context.Context, account string, by Actor, id int64, what string, spec []byte, statement string) error {
	var named struct{ Name string }
	if err := json.Unmarshal(spec, &named); err != nil {
		return fmt.Errorf("the %s: %w", what, err)
	}
	return s.edit(ctx, account, by, id, "set "+what+" "+named.Name, func(tx pgx.Tx) error {
		_, err := tx.Exec(ctx, statement, account, id, named.Name, spec)
		return err
	})
}

// RemoveHost takes a host out of a fleet.
func (s *Store) RemoveHost(ctx context.Context, account string, by Actor, fleet int64, name string) error {
	return s.edit(ctx, account, by, fleet, "remove host "+name, func(tx pgx.Tx) error {
		return one(tx.Exec(ctx, `DELETE FROM hosts WHERE account = $1 AND fleet_id = $2 AND name = $3`, account, fleet, name))
	})
}

// RemoveGroup removes a group that no host is in.
func (s *Store) RemoveGroup(ctx context.Context, account string, by Actor, fleet int64, name string) error {
	return s.edit(ctx, account, by, fleet, "remove group "+name, func(tx pgx.Tx) error {
		return one(tx.Exec(ctx, `DELETE FROM host_groups WHERE account = $1 AND fleet_id = $2 AND name = $3`, account, fleet, name))
	})
}

// edit changes a fleet of the database, which must still be one that a run
// can load afterwards. Changes of one fleet wait for each other.
func (s *Store) edit(ctx context.Context, account string, by Actor, id int64, what string, f func(pgx.Tx) error) error {
	o := Object{Kind: OfFleet, ID: id}
	return s.change(ctx, account, by, EditFleet, o, what, o.String(), func(tx pgx.Tx) error {
		var project *int64
		if err := tx.QueryRow(ctx, `SELECT project_id FROM fleets WHERE account = $1 AND id = $2 FOR UPDATE`, account, id).Scan(&project); err != nil {
			return err
		}
		if project != nil {
			return ErrOfProject
		}
		if err := f(tx); err != nil {
			return err
		}
		raw, err := fleetJSON(ctx, tx, account, id)
		if err != nil {
			return err
		}
		b := fleet.NewBuilder()
		if err := b.AddJSON(raw); err != nil {
			return err
		}
		_, err = b.Build()
		return err
	})
}

type rower interface {
	QueryRow(ctx context.Context, sql string, args ...any) pgx.Row
}

// fleetJSON is a fleet of the database in the form of a JSON fleet file,
// ordered by name.
func fleetJSON(ctx context.Context, q rower, account string, id int64) (raw []byte, err error) {
	err = q.QueryRow(ctx, `SELECT jsonb_build_object(
		'groups', (SELECT coalesce(jsonb_agg(g.spec ORDER BY g.name), '[]') FROM host_groups g WHERE g.account = $1 AND g.fleet_id = $2),
		'hosts', (SELECT coalesce(jsonb_agg(h.spec ORDER BY h.name), '[]') FROM hosts h WHERE h.account = $1 AND h.fleet_id = $2))`, account, id).Scan(&raw)
	return raw, err
}

// FleetJSON is a fleet of the database as a fleet file in JSON.
func (s *Store) FleetJSON(ctx context.Context, account string, by Actor, id int64) ([]byte, error) {
	if err := s.Allowed(ctx, account, by, See, Object{Kind: OfFleet, ID: id}); err != nil {
		return nil, err
	}
	return fleetJSON(ctx, s.pool, account, id)
}

// Voyage is a course tied to a fleet.
type Voyage struct {
	ID      int64
	Name    string
	Project int64
	File    string // of the project
	Entry   string
	Fleet   int64
	Params  map[string]string // that whoever runs it cannot give
	Limit   string
}

func (v Voyage) object() Object {
	return Object{Kind: OfVoyage, ID: v.ID, Project: v.Project, Fleet: v.Fleet}
}

const voyageColumns = `id, name, project_id, file, entry, fleet_id, params, hosts`

// check refuses a voyage that cannot be, and fills in what is empty: the entry
// is then "main".
func (v *Voyage) check() error {
	if err := errors.Join(CheckName(v.Name), checkFile(v.File), checkParams(v.Params)); err != nil {
		return err
	}
	if v.Entry == "" {
		v.Entry = lang.DefaultEntry
	}
	if v.Limit != "" {
		if _, err := fleet.Parse(v.Limit); err != nil {
			return err
		}
	}
	if v.Params == nil {
		v.Params = map[string]string{}
	}
	return nil
}

// AddVoyage adds a voyage; an empty entry is "main".
func (s *Store) AddVoyage(ctx context.Context, account string, by Actor, v Voyage) (id int64, err error) {
	if err := v.check(); err != nil {
		return 0, err
	}
	err = s.change(ctx, account, by, Administer, Account, "add voyage", v.Name, func(tx pgx.Tx) error {
		return tx.QueryRow(ctx, `INSERT INTO voyages (account, name, project_id, file, entry, fleet_id, params, hosts) VALUES ($1, $2, $3, $4, $5, $6, $7, $8) RETURNING id`,
			account, v.Name, v.Project, v.File, v.Entry, v.Fleet, v.Params, v.Limit).Scan(&id)
	})
	return id, err
}

// ChangeVoyage replaces all of a voyage but its ID. Its roles stay, and the
// runs that were asked for before do what the voyage was then. It takes the
// right to add one: with a role on the voyage alone, somebody could make it a
// course of another project, on another fleet.
func (s *Store) ChangeVoyage(ctx context.Context, account string, by Actor, v Voyage) error {
	if err := v.check(); err != nil {
		return err
	}
	return s.change(ctx, account, by, Administer, Account, "change voyage", fmt.Sprintf("voyage %d, %s", v.ID, v.Name), func(tx pgx.Tx) error {
		return one(tx.Exec(ctx, `UPDATE voyages SET name = $3, project_id = $4, file = $5, entry = $6, fleet_id = $7, params = $8, hosts = $9 WHERE account = $1 AND id = $2`,
			account, v.ID, v.Name, v.Project, v.File, v.Entry, v.Fleet, v.Params, v.Limit))
	})
}

// RemoveVoyage removes a voyage. Its runs stay.
func (s *Store) RemoveVoyage(ctx context.Context, account string, by Actor, id int64) error {
	o := Object{Kind: OfVoyage, ID: id}
	return s.remove(ctx, account, by, o, o, `DELETE FROM voyages WHERE account = $1 AND id = $2`)
}

// Voyages lists the voyages that the actor may see.
func (s *Store) Voyages(ctx context.Context, account string, by Actor) ([]Voyage, error) {
	rows, err := s.pool.Query(ctx, `SELECT `+voyageColumns+` FROM voyages WHERE account = $1 ORDER BY name`, account)
	return visible(ctx, s, account, by, rows, err, Voyage.object)
}

// voyage reads a voyage, without asking who may see it.
func voyage(ctx context.Context, q querier, account string, id int64) (Voyage, error) {
	rows, err := q.Query(ctx, `SELECT `+voyageColumns+` FROM voyages WHERE account = $1 AND id = $2`, account, id)
	if err != nil {
		return Voyage{}, err
	}
	v, err := pgx.CollectExactlyOneRow(rows, pgx.RowToStructByPos[Voyage])
	return v, known(err)
}
