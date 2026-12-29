package store

import (
	"context"
	"crypto/aes"
	"crypto/cipher"
	"crypto/hkdf"
	"crypto/sha256"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/jackc/pgx/v5"
)

// Local is the provider of the users whose passwords are here.
const Local = "local"

// Identity is what a provider says of a person: a subject that it never gives
// to somebody else, a name for people to read, and all their groups.
type Identity struct {
	Provider, Subject, Name string
	Groups                  []string
}

// ErrNotAllowed is the answer to a person who is known to the provider, and
// is disabled here or in none of the groups that may use sidera.
var ErrNotAllowed = errors.New("your account may not use sidera: ask its administrators")

// check refuses an identity that cannot be told from another one.
func (id Identity) check() error {
	if id.Provider == "" || id.Provider == Local || id.Provider == Program || id.Subject == "" || len(id.Subject) > 255 {
		return fmt.Errorf("the provider %q gave a subject that is empty or longer than 255 bytes", id.Provider)
	}
	if !utf8.ValidString(id.Subject+id.Name) || strings.ContainsRune(id.Subject, 0) {
		return fmt.Errorf("the provider %q gave a subject or a name that is no text", id.Provider)
	}
	return nil
}

// shown is a name that a provider gave, in the form that pages and the audit
// log may show: one line, not endless.
func shown(name string) string {
	name = strings.Map(func(r rune) rune {
		if !unicode.IsPrint(r) {
			return -1
		}
		return r
	}, name)
	if r := []rune(name); len(r) > 100 {
		name = string(r[:100])
	}
	return strings.TrimSpace(name)
}

// KnowGroups adds the groups of a provider that are not known yet, so that
// roles can be granted to them before anybody of them signs in. Only the
// groups that are known here are read from an identity.
func (s *Store) KnowGroups(ctx context.Context, account, provider string, names []string) error {
	for _, name := range names {
		if _, err := s.pool.Exec(ctx, `INSERT INTO groups (account, provider, name) VALUES ($1, $2, $3) ON CONFLICT DO NOTHING`, account, provider, name); err != nil {
			return err
		}
	}
	return nil
}

// Enter lets a person in whom a provider knows, if one of their groups is in
// allow. Whoever comes for the first time becomes a user, without any role.
func (s *Store) Enter(ctx context.Context, account string, id Identity, allow []string, source string) (*User, error) {
	if err := id.check(); err != nil {
		return nil, err
	}
	who := Actor{Name: User{Name: shown(id.Name), Provider: id.Provider}.String(), Source: source}
	if !slices.ContainsFunc(id.Groups, func(g string) bool { return slices.Contains(allow, g) }) {
		return nil, errors.Join(ErrNotAllowed, s.audit(ctx, account, who, "sign in", "in no group that may", "denied"))
	}
	var u User
	err := pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error {
		rows, err := tx.Query(ctx, `INSERT INTO users (account, provider, subject, name, last_seen_at) VALUES ($1, $2, $3, $4, now())
			ON CONFLICT (account, provider, subject) DO UPDATE SET name = excluded.name, last_seen_at = CASE WHEN users.disabled THEN users.last_seen_at ELSE now() END
			RETURNING `+userColumns, account, id.Provider, id.Subject, shown(id.Name))
		if err != nil {
			return err
		}
		if u, err = pgx.CollectExactlyOneRow(rows, scanUser); err != nil || u.Disabled {
			return err
		}
		return setGroups(ctx, tx, account, u.ID, id)
	})
	if err != nil {
		return nil, err
	}
	if u.Disabled {
		return nil, errors.Join(ErrNotAllowed, s.audit(ctx, account, who, "sign in", "", "denied"))
	}
	return &u, s.audit(ctx, account, who, "sign in", "", "ok")
}

// setGroups replaces the groups that a user has from the provider, as a whole.
// Groups that are not known here are left out: an organisation has thousands.
// It may take the last administrator away, as what the provider says counts;
// the emergency user is for that.
func setGroups(ctx context.Context, tx pgx.Tx, account string, user int64, id Identity) error {
	groups := append([]string{}, id.Groups...) // not null
	if _, err := tx.Exec(ctx, `DELETE FROM members m USING groups g WHERE m.account = $1 AND m.user_id = $2
		AND g.account = m.account AND g.id = m.group_id AND g.provider = $3 AND g.name <> ALL ($4)`, account, user, id.Provider, groups); err != nil {
		return err
	}
	_, err := tx.Exec(ctx, `INSERT INTO members (account, group_id, user_id) SELECT account, id, $2 FROM groups
		WHERE account = $1 AND provider = $3 AND name = ANY ($4) ON CONFLICT DO NOTHING`, account, user, id.Provider, groups)
	return err
}

// How long a session goes on before its provider is asked again, and how long
// after its last answer if it gives none any more.
const (
	askEvery   = 5 * time.Minute
	withoutAny = askEvery + 30*time.Minute
)

// ToAsk says whether the provider of a session has to be asked about its user
// now, and gives what it needs for that. Of requests that come at once, one is
// told so: the others go on meanwhile.
func (s *Store) ToAsk(ctx context.Context, account, token string) (state []byte, now bool, err error) {
	err = s.pool.QueryRow(ctx, `UPDATE sessions SET asked_at = now() WHERE account = $1 AND token_hash = $2
		AND asked_at < now() - $3 * interval '1 second' RETURNING state`, account, key("session", token), askEvery.Seconds()).Scan(&state)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, false, nil
	}
	if err != nil {
		return nil, false, err
	}
	state, err = unseal(token, state)
	return state, true, err
}

// Answered keeps what the provider said of the user of a session when it was
// asked again, and what it needs the next time. It is ErrNotAllowed, and all
// sessions of the user are over, if they are somebody else by now, or in no
// group of allow.
func (s *Store) Answered(ctx context.Context, account, token string, u *User, id Identity, state []byte, allow []string) error {
	if id.Provider != u.Provider || id.Subject != u.subject || !slices.ContainsFunc(id.Groups, func(g string) bool { return slices.Contains(allow, g) }) {
		return errors.Join(ErrNotAllowed, s.Left(ctx, account, u))
	}
	sealed, err := seal(token, state)
	if err != nil {
		return err
	}
	return pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `UPDATE sessions SET state = $3, answered_at = now() WHERE account = $1 AND token_hash = $2`, account, key("session", token), sealed); err != nil {
			return err
		}
		return setGroups(ctx, tx, account, u.ID, id)
	})
}

// Left ends the sessions of a user whom the provider no longer knows, and
// takes them out of its groups, so that no run of theirs starts any more.
func (s *Store) Left(ctx context.Context, account string, u *User) error {
	err := pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error {
		if err := setGroups(ctx, tx, account, u.ID, Identity{Provider: u.Provider}); err != nil {
			return err
		}
		return endSessions(ctx, tx, account, u.ID)
	})
	if err != nil {
		return err
	}
	return s.audit(ctx, account, Server(), "end sessions", u.String()+", whom the provider no longer lets in", "ok")
}

// Ended ends the session that the provider calls sid, or if sid is "" all of a
// subject, and says how many there were.
func (s *Store) Ended(ctx context.Context, account, provider, subject, sid string) (int64, error) {
	if sid == "" && subject == "" {
		return 0, errors.New("neither a session nor a subject")
	}
	tag, err := s.pool.Exec(ctx, `DELETE FROM sessions s USING users u WHERE s.account = $1 AND u.account = s.account AND u.id = s.user_id AND u.provider = $2
		AND ($3 = '' OR u.subject = $3) AND ($4 = '' OR s.sid = $4)`, account, provider, subject, sid)
	if err != nil {
		return 0, err
	}
	by := Server()
	by.Name = shown(provider)
	return tag.RowsAffected(), s.audit(ctx, account, by, "end sessions", fmt.Sprintf("%d, which ended at the provider", tag.RowsAffected()), "ok")
}

// sealer encrypts with a key from the token of a session. The database has only
// a hash of the token, so a copy of it opens nothing.
func sealer(token string) (cipher.AEAD, error) {
	k, err := hkdf.Key(sha256.New, []byte(token), nil, "sidera session state", 32)
	if err != nil {
		return nil, err
	}
	b, err := aes.NewCipher(k)
	if err != nil {
		return nil, err
	}
	return cipher.NewGCMWithRandomNonce(b)
}

// seal encrypts the state of a session; nil stays nil.
func seal(token string, state []byte) ([]byte, error) {
	if state == nil {
		return nil, nil
	}
	a, err := sealer(token)
	if err != nil {
		return nil, err
	}
	return a.Seal(nil, nil, state, nil), nil //nolint:gosec // this AEAD makes a random nonce itself, and wants none
}

// unseal is the way back from seal.
func unseal(token string, sealed []byte) ([]byte, error) {
	if sealed == nil {
		return nil, nil
	}
	a, err := sealer(token)
	if err != nil {
		return nil, err
	}
	state, err := a.Open(nil, nil, sealed, nil)
	if err != nil {
		return nil, errors.New("the state of a session does not open")
	}
	return state, nil
}
