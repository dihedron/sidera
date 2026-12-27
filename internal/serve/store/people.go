package store

import (
	"context"

	"github.com/jackc/pgx/v5"
)

// Group is a group, with the names of its members.
type Group struct {
	ID      int64
	Name    string
	Members []string
}

// Groups lists the groups of an account.
func (s *Store) Groups(ctx context.Context, account string, by Actor) ([]Group, error) {
	if err := s.Allowed(ctx, account, by, Administer, Account); err != nil {
		return nil, err
	}
	rows, err := s.pool.Query(ctx, `SELECT g.id, g.name, ARRAY(SELECT u.name FROM members m JOIN users u ON u.account = m.account AND u.id = m.user_id
			WHERE m.account = $1 AND m.group_id = g.id ORDER BY u.name) FROM groups g WHERE g.account = $1 ORDER BY g.name`, account)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowToStructByPos[Group])
}

// Holding is a grant with who holds it: a user, or a group.
type Holding struct {
	User, Group int64 // one of them is 0
	Holder      string
	Role        Role
	Kind        Kind
	ID          int64
	On          string // the name of the object; "" for the account
}

// Holdings lists every grant of an account.
func (s *Store) Holdings(ctx context.Context, account string, by Actor) ([]Holding, error) {
	if err := s.Allowed(ctx, account, by, Administer, Account); err != nil {
		return nil, err
	}
	rows, err := s.pool.Query(ctx, `SELECT coalesce(g.user_id, 0), coalesce(g.group_id, 0), coalesce(u.name, t.name), g.role, g.kind, g.object, coalesce(p.name, f.name, v.name, '')
		FROM grants g
		LEFT JOIN users u ON u.account = g.account AND u.id = g.user_id
		LEFT JOIN groups t ON t.account = g.account AND t.id = g.group_id
		LEFT JOIN projects p ON p.account = g.account AND g.kind = 'project' AND p.id = g.object
		LEFT JOIN fleets f ON f.account = g.account AND g.kind = 'fleet' AND f.id = g.object
		LEFT JOIN voyages v ON v.account = g.account AND g.kind = 'voyage' AND v.id = g.object
		WHERE g.account = $1 ORDER BY 3, g.role, g.kind, g.object`, account)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowToStructByPos[Holding])
}

// Roles are the roles that can be granted on a kind of object.
func Roles(kind Kind) []Role { return grantable[kind] }
