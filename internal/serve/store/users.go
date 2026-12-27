package store

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"errors"
	"fmt"
	"regexp"
	"strings"
	"sync"
	"time"

	"github.com/jackc/pgx/v5"
)

// User is somebody who can sign in.
type User struct {
	ID         int64
	Name       string
	Provider   string
	MustChange bool // the password, before anything else
	Disabled   bool
}

const userColumns = `id, name, provider, must_change, disabled`

var userName = regexp.MustCompile(`^[a-z0-9][a-z0-9._@-]{0,63}$`)

// checkName refuses a name that a user or an object cannot have.
func checkName(name string) error {
	if !userName.MatchString(name) {
		return fmt.Errorf("the name %q: want at most 64 of a-z, 0-9 and . _ @ -, starting with a letter or a digit", name)
	}
	return nil
}

// AddUser adds a local user, who must change the password at the first
// sign-in.
func (s *Store) AddUser(ctx context.Context, account string, by Actor, name, password string) (id int64, err error) {
	if err := errors.Join(checkName(name), checkNewPassword(name, password)); err != nil {
		return 0, err
	}
	hash, err := hashPassword(ctx, password)
	if err != nil {
		return 0, err
	}
	err = s.change(ctx, account, by, Administer, Account, "add user", name, func(tx pgx.Tx) (err error) {
		id, err = addUser(ctx, tx, account, name, hash)
		return err
	})
	return id, err
}

func addUser(ctx context.Context, tx pgx.Tx, account, name, hash string) (id int64, err error) {
	err = tx.QueryRow(ctx, `INSERT INTO users (account, subject, name, password_hash, must_change) VALUES ($1, $2, $2, $3, true) RETURNING id`, account, name, hash).Scan(&id)
	return id, err
}

// FirstUser makes the administrator of an account that has no user, with a
// password that it returns; "" if there are users.
func (s *Store) FirstUser(ctx context.Context, account, name string) (string, error) {
	password := rand.Text()
	hash, err := hashPassword(ctx, password)
	if err != nil {
		return "", err
	}
	var kept Entry
	err = pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error {
		return keepAdministrator(ctx, tx, account, func() error {
			var some bool
			if err := tx.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM users WHERE account = $1)`, account).Scan(&some); err != nil || some {
				password = ""
				return err
			}
			id, err := addUser(ctx, tx, account, name, hash)
			if err != nil {
				return err
			}
			if _, err := tx.Exec(ctx, `INSERT INTO grants (account, user_id, role, kind, object) VALUES ($1, $2, 'administrator', 'account', 0)`, account, id); err != nil {
				return err
			}
			kept, err = audit(ctx, tx, account, Server(), "add user", name+", the first administrator", "ok")
			return err
		})
	})
	if err != nil {
		return "", err
	}
	s.audited(account, kept)
	return password, nil
}

// Users lists the users of an account.
func (s *Store) Users(ctx context.Context, account string, by Actor) ([]User, error) {
	if err := allowed(ctx, s.pool, account, by, Administer, Account); err != nil {
		return nil, err
	}
	rows, err := s.pool.Query(ctx, `SELECT `+userColumns+` FROM users WHERE account = $1 ORDER BY name`, account)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowToStructByPos[User])
}

// SetDisabled disables a user, whose sessions end, or enables it again.
func (s *Store) SetDisabled(ctx context.Context, account string, by Actor, user int64, disabled bool) error {
	what := "enable user"
	if disabled {
		what = "disable user"
	}
	return s.change(ctx, account, by, Administer, Account, what, Subject{User: user}.String(), func(tx pgx.Tx) error {
		return keepAdministrator(ctx, tx, account, func() error {
			if err := one(tx.Exec(ctx, `UPDATE users SET disabled = $3 WHERE account = $1 AND id = $2`, account, user, disabled)); err != nil {
				return err
			}
			return endSessions(ctx, tx, account, user)
		})
	})
}

// ResetPassword gives a local user a new password, which it must change.
func (s *Store) ResetPassword(ctx context.Context, account string, by Actor, user int64, password string) error {
	return s.setPassword(ctx, account, by, user, password, "reset password", true)
}

// setPassword gives a local user a new password and ends all their sessions.
// With must, they have to choose another one when they sign in.
func (s *Store) setPassword(ctx context.Context, account string, by Actor, user int64, password, what string, must bool) error {
	if err := checkNewPassword("", password); err != nil {
		return err
	}
	hash, err := hashPassword(ctx, password)
	if err != nil {
		return err
	}
	return s.change(ctx, account, by, Administer, Account, what, Subject{User: user}.String(), func(tx pgx.Tx) error {
		if err := one(tx.Exec(ctx, `UPDATE users SET password_hash = $3, must_change = $4 WHERE account = $1 AND id = $2 AND provider = 'local'`, account, user, hash, must)); err != nil {
			return err
		}
		return endSessions(ctx, tx, account, user)
	})
}

// ChangePassword changes the password of a user who knows the old one. All
// its sessions end.
func (s *Store) ChangePassword(ctx context.Context, account, name, old, password, source string) error {
	u, err := s.SignIn(ctx, account, name, old, source)
	if err != nil {
		return err
	}
	if password == old {
		return errors.New("the new password is the old one")
	}
	if err := checkNewPassword(u.Name, password); err != nil {
		return err
	}
	by := Server() // everybody may change their own
	by.Name, by.Source = u.Name, source
	return s.setPassword(ctx, account, by, u.ID, password, "change password", false)
}

// AddGroup adds a group.
func (s *Store) AddGroup(ctx context.Context, account string, by Actor, name string) (id int64, err error) {
	if err := checkName(name); err != nil {
		return 0, err
	}
	err = s.change(ctx, account, by, Administer, Account, "add group", name, func(tx pgx.Tx) error {
		return tx.QueryRow(ctx, `INSERT INTO groups (account, name) VALUES ($1, $2) RETURNING id`, account, name).Scan(&id)
	})
	return id, err
}

// SetMember puts a user in a group, or takes it out.
func (s *Store) SetMember(ctx context.Context, account string, by Actor, group, user int64, in bool) error {
	what := "remove member"
	if in {
		what = "add member"
	}
	return s.change(ctx, account, by, Administer, Account, what, fmt.Sprintf("user %d, group %d", user, group), func(tx pgx.Tx) error {
		if in {
			_, err := tx.Exec(ctx, `INSERT INTO members (account, group_id, user_id) VALUES ($1, $2, $3)`, account, group, user)
			return err
		}
		return keepAdministrator(ctx, tx, account, func() error {
			return one(tx.Exec(ctx, `DELETE FROM members WHERE account = $1 AND group_id = $2 AND user_id = $3`, account, group, user))
		})
	})
}

// ErrSignIn is the answer to a wrong name, a wrong password and a disabled
// user alike.
var ErrSignIn = errors.New("the name or the password is wrong")

// WaitError is the answer to a sign-in that comes too soon after others that
// failed. The password was not looked at.
type WaitError struct{ For time.Duration }

func (e *WaitError) Error() string {
	return fmt.Sprintf("too many sign-ins failed: wait %s", e.For.Round(time.Second))
}

// The first failures are free; then each doubles the wait, from one second.
// Those of a user are capped low, as anybody can keep a user out with them.
const (
	freeUser, freeSource = 5, 20
	maxUser, maxSource   = 30 * time.Second, 15 * time.Minute
	forget               = 24 * time.Hour
)

// attempt counts a sign-in as failed before the password is looked at, so
// that many at once count too. It is a WaitError if it comes too soon.
func (s *Store) attempt(ctx context.Context, account string, who []byte, free int, longest time.Duration) error {
	const wait = `least(power(2, least(a.failures - $3, 20)), $4) * interval '1 second'`
	tag, err := s.pool.Exec(ctx, `INSERT INTO attempts AS a (account, who, failures, last_at) VALUES ($1, $2, 1, now())
		ON CONFLICT (account, who) DO UPDATE SET last_at = now(), failures = CASE WHEN a.last_at < now() - $5 * interval '1 second' THEN 1 ELSE a.failures + 1 END
		WHERE a.failures < $3 OR a.last_at + `+wait+` <= now()`, account, who, free, longest.Seconds(), forget.Seconds())
	if err != nil || tag.RowsAffected() == 1 {
		return err
	}
	var left float64
	err = s.pool.QueryRow(ctx, `SELECT extract(epoch FROM a.last_at + `+wait+` - now())::float8 FROM attempts a WHERE a.account = $1 AND a.who = $2`,
		account, who, free, longest.Seconds()).Scan(&left)
	if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		return err
	}
	return &WaitError{max(time.Second, time.Duration(left*float64(time.Second)))}
}

func key(kind, who string) []byte {
	sum := sha256.Sum256([]byte(kind + "\x00" + who))
	return sum[:]
}

// nobody is the hash that is checked for a user that does not exist, so that
// the answer takes as long.
var nobody = sync.OnceValues(func() (string, error) { return hashPassword(context.Background(), rand.Text()) })

// SignIn checks the name and the password of a local user. source is the
// address it comes from.
func (s *Store) SignIn(ctx context.Context, account, name, password, source string) (*User, error) {
	name = strings.ToLower(name)
	who := Actor{Name: name, Source: source}
	if !userName.MatchString(name) || len(password) > maxPassword {
		who.Name = "?" // it may be a password in the wrong field
		return nil, errors.Join(ErrSignIn, s.audit(ctx, account, who, "sign in", "", "denied"))
	}
	byUser, bySource := key("user", name), key("source", source)
	if err := s.attempt(ctx, account, bySource, freeSource, maxSource); err != nil {
		return nil, err
	}
	if err := s.attempt(ctx, account, byUser, freeUser, maxUser); err != nil {
		return nil, err
	}
	var (
		u    User
		hash *string
	)
	err := s.pool.QueryRow(ctx, `SELECT `+userColumns+`, password_hash FROM users WHERE account = $1 AND subject = $2 AND provider = 'local'`, account, name).
		Scan(&u.ID, &u.Name, &u.Provider, &u.MustChange, &u.Disabled, &hash)
	exists := err == nil && hash != nil
	if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		return nil, err
	}
	if !exists {
		h, err := nobody()
		if err != nil {
			return nil, err
		}
		hash = &h
	}
	ok, err := checkPassword(ctx, password, *hash)
	if err != nil {
		return nil, err
	}
	if !ok || !exists || u.Disabled {
		return nil, errors.Join(ErrSignIn, s.audit(ctx, account, who, "sign in", "", "denied"))
	}
	if _, err := s.pool.Exec(ctx, `DELETE FROM attempts WHERE account = $1 AND (who = $2 OR last_at < now() - $3 * interval '1 second')`, account, byUser, forget.Seconds()); err != nil {
		return nil, err
	}
	// of the address, this attempt only: whoever has one password must not
	// buy more guesses at others with it
	if _, err := s.pool.Exec(ctx, `UPDATE attempts SET failures = greatest(failures - 1, 0) WHERE account = $1 AND who = $2`, account, bySource); err != nil {
		return nil, err
	}
	return &u, s.audit(ctx, account, who, "sign in", "", "ok")
}

// How long a session lasts, and how long without use.
const (
	sessionLife = 8 * time.Hour
	sessionIdle = 30 * time.Minute
)

// NewSession starts a session and returns its token, which the database does
// not hold.
func (s *Store) NewSession(ctx context.Context, account string, user int64) (string, error) {
	token := rand.Text()
	if _, err := s.pool.Exec(ctx, `DELETE FROM sessions WHERE account = $1 AND created_at < now() - $2 * interval '1 second'`, account, sessionLife.Seconds()); err != nil {
		return "", err
	}
	_, err := s.pool.Exec(ctx, `INSERT INTO sessions (account, token_hash, user_id) VALUES ($1, $2, $3)`, account, key("session", token), user)
	return token, known(err)
}

// Session gives the user of a session, which counts as used; ErrNotFound if
// it has ended.
func (s *Store) Session(ctx context.Context, account, token string) (*User, error) {
	rows, err := s.pool.Query(ctx, `UPDATE sessions s SET seen_at = now() FROM users u
		WHERE s.account = $1 AND s.token_hash = $2 AND u.account = s.account AND u.id = s.user_id AND NOT u.disabled
			AND s.created_at > now() - $3 * interval '1 second' AND s.seen_at > now() - $4 * interval '1 second'
		RETURNING u.id, u.name, u.provider, u.must_change, u.disabled`, account, key("session", token), sessionLife.Seconds(), sessionIdle.Seconds())
	if err != nil {
		return nil, err
	}
	u, err := pgx.CollectExactlyOneRow(rows, pgx.RowToAddrOfStructByPos[User])
	return u, known(err)
}

// EndSession signs out.
func (s *Store) EndSession(ctx context.Context, account, token string) error {
	_, err := s.pool.Exec(ctx, `DELETE FROM sessions WHERE account = $1 AND token_hash = $2`, account, key("session", token))
	return err
}

func endSessions(ctx context.Context, tx pgx.Tx, account string, user int64) error {
	_, err := tx.Exec(ctx, `DELETE FROM sessions WHERE account = $1 AND user_id = $2`, account, user)
	return err
}
