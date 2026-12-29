package store

import (
	"context"

	"github.com/jackc/pgx/v5"
)

// Group is a group, with the names of its members.
type Group struct {
	ID       int64
	Name     string
	Provider string
	Members  []Member
}

// String is the group in the audit log and in lists, with its provider beside
// it as in User.String.
func (g Group) String() string { return User{Name: g.Name, Provider: g.Provider}.String() }

// Member is a user of a group.
type Member struct {
	ID   int64
	Name string // with the provider, as User.String
}

// Groups lists the groups of an account.
func (s *Store) Groups(ctx context.Context, account string, by Actor) ([]Group, error) {
	if err := s.Allowed(ctx, account, by, Administer, Account); err != nil {
		return nil, err
	}
	rows, err := s.pool.Query(ctx, `SELECT id, name, provider FROM groups WHERE account = $1 ORDER BY name, provider`, account)
	if err != nil {
		return nil, err
	}
	at := map[int64]int{}
	groups, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (g Group, err error) {
		err = row.Scan(&g.ID, &g.Name, &g.Provider)
		at[g.ID] = len(at)
		return g, err
	})
	if err != nil {
		return nil, err
	}
	rows, err = s.pool.Query(ctx, `SELECT m.group_id, u.id, u.name, u.provider FROM members m JOIN users u ON u.account = m.account AND u.id = m.user_id
		WHERE m.account = $1 ORDER BY u.name, u.provider, u.id`, account)
	if err != nil {
		return nil, err
	}
	var (
		group int64
		u     User
	)
	_, err = pgx.ForEachRow(rows, []any{&group, &u.ID, &u.Name, &u.Provider}, func() error {
		if i, known := at[group]; known {
			groups[i].Members = append(groups[i].Members, Member{u.ID, u.String()})
		}
		return nil
	})
	return groups, err
}

// Holding is a grant with who holds it: a user, or a group.
type Holding struct {
	User, Group int64  // one of them is 0
	Name        string // of the user or the group
	Provider    string
	Role        Role
	Kind        Kind
	ID          int64
	On          string // the name of the object; "" for the account
}

// Holder is the user or the group, with its provider as in User.String.
func (h Holding) Holder() string { return User{Name: h.Name, Provider: h.Provider}.String() }

// Holdings lists every grant of an account.
func (s *Store) Holdings(ctx context.Context, account string, by Actor) ([]Holding, error) {
	if err := s.Allowed(ctx, account, by, Administer, Account); err != nil {
		return nil, err
	}
	rows, err := s.pool.Query(ctx, `SELECT coalesce(g.user_id, 0), coalesce(g.group_id, 0), coalesce(u.name, t.name), coalesce(u.provider, t.provider), g.role, g.kind, g.object, coalesce(p.name, f.name, v.name, '')
		FROM grants g
		LEFT JOIN users u ON u.account = g.account AND u.id = g.user_id
		LEFT JOIN groups t ON t.account = g.account AND t.id = g.group_id
		LEFT JOIN projects p ON p.account = g.account AND g.kind = 'project' AND p.id = g.object
		LEFT JOIN fleets f ON f.account = g.account AND g.kind = 'fleet' AND f.id = g.object
		LEFT JOIN voyages v ON v.account = g.account AND g.kind = 'voyage' AND v.id = g.object
		WHERE g.account = $1 ORDER BY 3, 4, g.role, g.kind, g.object`, account)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowToStructByPos[Holding])
}

// Roles are the roles that can be granted on a kind of object.
func Roles(kind Kind) []Role { return grantable[kind] }
