package store

import (
	"context"
	"errors"
	"fmt"
	"slices"

	"github.com/jackc/pgx/v5"
)

// Role is what somebody is on an object (.specs/sidera-serve.md §4.5).
type Role string

// The roles.
const (
	Viewer        Role = "viewer"
	Operator      Role = "operator"
	FleetManager  Role = "fleet manager"
	Approver      Role = "approver"
	Administrator Role = "administrator"
)

// Action is what a role allows.
type Action string

// The actions.
const (
	See        Action = "see"
	Operate    Action = "operate" // simulate, apply, cancel, resume
	EditFleet  Action = "edit fleet"
	Approve    Action = "approve"
	Administer Action = "administer"
)

var allows = map[Role][]Action{
	Viewer:        {See},
	Operator:      {See, Operate},
	FleetManager:  {See, EditFleet},
	Approver:      {See, Approve},
	Administrator: {See, Operate, EditFleet, Approve, Administer},
}

// Kind is a kind of object.
type Kind string

// The kinds of objects that a role is granted on.
const (
	OfAccount Kind = "account"
	OfProject Kind = "project"
	OfFleet   Kind = "fleet"
	OfVoyage  Kind = "voyage"
)

// grantable are the roles that mean something on each kind.
var grantable = map[Kind][]Role{
	OfAccount: {Viewer, Operator, FleetManager, Approver, Administrator},
	OfProject: {Viewer, Operator, Approver, Administrator},
	OfFleet:   {Viewer, Operator, FleetManager, Administrator},
	OfVoyage:  {Viewer, Operator, Approver, Administrator},
}

// Object is what an action is done to. A voyage names its project and its
// fleet, whose roles count for it together.
type Object struct {
	Kind           Kind
	ID             int64
	Project, Fleet int64
}

// Account is the whole account.
var Account = Object{Kind: OfAccount}

// String is the object in the audit log and in errors: its kind and its
// number.
func (o Object) String() string {
	if o.Kind == OfAccount {
		return string(o.Kind)
	}
	return fmt.Sprintf("%s %d", o.Kind, o.ID)
}

// Grant is a role on an object.
type Grant struct {
	Role Role
	Kind Kind
	ID   int64
}

// Allow tells whether the grants of somebody allow action on o. Nothing is
// allowed unless granted.
func Allow(grants []Grant, action Action, o Object) bool {
	on := func(kind Kind, id int64) bool {
		return slices.ContainsFunc(grants, func(g Grant) bool {
			return g.Kind == kind && g.ID == id && slices.Contains(allows[g.Role], action)
		})
	}
	if on(OfAccount, 0) || o.Kind != OfAccount && o.ID != 0 && on(o.Kind, o.ID) {
		return true
	}
	if o.Kind == OfVoyage && action == Approve && o.Project != 0 && on(OfProject, o.Project) {
		return true // nobody is an approver of a fleet
	}
	// to administer a voyage takes a role on itself or on the account
	return o.Kind == OfVoyage && action != Administer && o.Project != 0 && o.Fleet != 0 && on(OfProject, o.Project) && on(OfFleet, o.Fleet)
}

type querier interface {
	Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error)
}

// grantsOf are the grants of a user and of its groups; none if it is disabled.
func grantsOf(ctx context.Context, q querier, account string, user int64) ([]Grant, error) {
	rows, err := q.Query(ctx, `SELECT g.role, g.kind, g.object FROM grants g JOIN users u ON u.account = g.account AND u.id = $2 AND NOT u.disabled
		WHERE g.account = $1 AND (g.user_id = u.id
			OR g.group_id IN (SELECT m.group_id FROM members m WHERE m.account = $1 AND m.user_id = u.id))`, account, user)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowToStructByPos[Grant])
}

// allowed is ErrDenied unless the grants of the actor permit the action on o.
// The server itself may do everything.
func allowed(ctx context.Context, q querier, account string, by Actor, action Action, o Object) error {
	if by.server {
		return nil
	}
	if by.program && (action == Administer || action == Approve) {
		return fmt.Errorf("%w: a program, to %s %s", ErrDenied, action, o)
	}
	grants, err := grantsOf(ctx, q, account, by.ID)
	if err != nil {
		return err
	}
	if !Allow(grants, action, o) {
		return fmt.Errorf("%w: to %s %s", ErrDenied, action, o)
	}
	return nil
}

// Allowed is ErrDenied unless the actor may do action on o.
func (s *Store) Allowed(ctx context.Context, account string, by Actor, action Action, o Object) error {
	return allowed(ctx, s.pool, account, by, action, o)
}

// Grants are the grants of a user and of its groups.
func (s *Store) Grants(ctx context.Context, account string, user int64) ([]Grant, error) {
	return grantsOf(ctx, s.pool, account, user)
}

// Subject is a user or a group: one of them is not 0.
type Subject struct{ User, Group int64 }

// String is the user or the group in the audit log, by number.
func (t Subject) String() string {
	if t.Group != 0 {
		return fmt.Sprintf("group %d", t.Group)
	}
	return fmt.Sprintf("user %d", t.User)
}

// args are the two columns of a grant, one of which is null.
func (t Subject) args() (user, group *int64) {
	if t.User != 0 {
		user = &t.User
	}
	if t.Group != 0 {
		group = &t.Group
	}
	return user, group
}

// ErrLastAdministrator is returned for a change that would leave the account
// without an administrator who can sign in.
var ErrLastAdministrator = errors.New("the account would have no administrator left")

// Grant gives a role on an object. It takes an administrator of the object. A
// program is no approver and no administrator.
func (s *Store) Grant(ctx context.Context, account string, by Actor, to Subject, role Role, o Object) error {
	if !slices.Contains(grantable[o.Kind], role) {
		return fmt.Errorf("%s is not a role on a %s", role, o.Kind)
	}
	if (to.User == 0) == (to.Group == 0) {
		return errors.New("a grant is for a user or for a group")
	}
	user, group := to.args()
	return s.change(ctx, account, by, Administer, o, "grant", fmt.Sprintf("%s on %s to %s", role, o, to), func(tx pgx.Tx) error {
		if role == Administrator || role == Approver {
			var program bool
			if err := tx.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM users WHERE account = $1 AND id = $2 AND provider = 'program')`, account, to.User).Scan(&program); err != nil {
				return err
			}
			if program {
				return fmt.Errorf("a program cannot be %s: that takes a person", role)
			}
		}
		_, err := tx.Exec(ctx, `INSERT INTO grants (account, user_id, group_id, role, kind, object) VALUES ($1, $2, $3, $4, $5, $6)`,
			account, user, group, role, o.Kind, o.ID)
		return err
	})
}

// Revoke takes a role back.
func (s *Store) Revoke(ctx context.Context, account string, by Actor, from Subject, role Role, o Object) error {
	user, group := from.args()
	return s.change(ctx, account, by, Administer, o, "revoke", fmt.Sprintf("%s on %s from %s", role, o, from), func(tx pgx.Tx) error {
		return keepAdministrator(ctx, tx, account, func() error {
			return one(tx.Exec(ctx, `DELETE FROM grants WHERE account = $1 AND user_id IS NOT DISTINCT FROM $2 AND group_id IS NOT DISTINCT FROM $3
				AND role = $4 AND kind = $5 AND object = $6`, account, user, group, role, o.Kind, o.ID))
		})
	})
}

// keepAdministrator makes a change that may take somebody's rights, and
// refuses it if nobody could administer the account afterwards. Two at once
// wait for each other, or each could take the other's last administrator.
func keepAdministrator(ctx context.Context, tx pgx.Tx, account string, f func() error) error {
	if _, err := tx.Exec(ctx, `SELECT pg_advisory_xact_lock(hashtextextended('sidera serve account ' || $1::text, 0))`, account); err != nil {
		return err
	}
	if err := f(); err != nil {
		return err
	}
	var left bool
	err := tx.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM users u JOIN grants g ON g.account = u.account
		WHERE u.account = $1 AND NOT u.disabled AND u.provider <> 'program' AND g.kind = 'account' AND g.role = 'administrator'
			AND (g.user_id = u.id OR g.group_id IN (SELECT m.group_id FROM members m WHERE m.account = $1 AND m.user_id = u.id)))`, account).Scan(&left)
	if err == nil && !left {
		return ErrLastAdministrator
	}
	return err
}
