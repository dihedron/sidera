package store

import (
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"net/netip"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/dihedron/sidera/internal/redact"
)

// Program is the provider of the users that are programs, which call the API
// with tokens (.specs/sidera-serve-api.md) and cannot sign in to the pages.
const Program = "program"

// What a token may be.
const (
	MaxTokens    = 5 // of a program, so that one can be replaced while it is in use
	MaxTokenDays = 365
	maxNetworks  = 20
)

// ErrToken is the answer to every token that does not count, whatever the
// reason: the audit log has it.
var ErrToken = errors.New("the token is not valid")

// Token is a token of a program, without the token itself, which only its
// first reader has seen.
type Token struct {
	ID       int64
	Name     string
	Networks []netip.Prefix // from where it counts; none: from everywhere
	MadeAt   time.Time
	EndsAt   time.Time
	UsedAt   *time.Time // to the hour; nil: never
}

// Ended says whether the token counts no more.
func (t Token) Ended() bool { return !time.Now().Before(t.EndsAt) }

// EndsSoon says whether it is time to replace the token.
func (t Token) EndsSoon() bool { return !t.Ended() && time.Until(t.EndsAt) < 14*24*time.Hour }

// Caller is a program that asked with a token.
type Caller struct {
	Actor
	Program User
	Token   Token
}

// ParseNetworks reads networks and single addresses, separated by commas or
// white space.
func ParseNetworks(text string) ([]netip.Prefix, error) {
	out := []netip.Prefix{} // not null
	for _, word := range strings.FieldsFunc(text, func(r rune) bool { return r == ',' || r == ' ' || r == '\n' || r == '\r' || r == '\t' }) {
		p, err := netip.ParsePrefix(word)
		if a, e := netip.ParseAddr(word); e == nil {
			p, err = netip.PrefixFrom(a, a.BitLen()), nil
		}
		// a zone, or IPv4 inside IPv6, would never match
		if err != nil || p.Addr().Is4In6() || strings.Contains(word, "%") {
			return nil, fmt.Errorf("the network %q: want one such as 192.0.2.0/24, or an address", word)
		}
		if out = append(out, p.Masked()); len(out) > maxNetworks {
			return nil, fmt.Errorf("want at most %d networks", maxNetworks)
		}
	}
	return out, nil
}

// AddProgram adds a program. It may do nothing until it has a role, and has no
// token yet.
func (s *Store) AddProgram(ctx context.Context, account string, by Actor, name string) (id int64, err error) {
	if err := CheckName(name); err != nil {
		return 0, err
	}
	err = s.change(ctx, account, by, Administer, Account, "add program", name, func(tx pgx.Tx) error {
		return tx.QueryRow(ctx, `INSERT INTO users (account, provider, subject, name) VALUES ($1, 'program', $2, $2) RETURNING id`, account, name).Scan(&id)
	})
	return id, err
}

// ProgramOf is a program with its tokens, those that end first at the top.
func (s *Store) ProgramOf(ctx context.Context, account string, by Actor, id int64) (u User, tokens []Token, err error) {
	if err := s.Allowed(ctx, account, by, Administer, Account); err != nil {
		return u, nil, err
	}
	rows, err := s.pool.Query(ctx, `SELECT `+userColumns+` FROM users WHERE account = $1 AND id = $2 AND provider = 'program'`, account, id)
	if err != nil {
		return u, nil, err
	}
	if u, err = pgx.CollectExactlyOneRow(rows, scanUser); err != nil {
		return u, nil, known(err)
	}
	rows, err = s.pool.Query(ctx, `SELECT id, name, networks, made_at, ends_at, used_at FROM tokens WHERE account = $1 AND user_id = $2 ORDER BY ends_at, id`, account, id)
	if err != nil {
		return u, nil, err
	}
	tokens, err = pgx.CollectRows(rows, pgx.RowToStructByPos[Token])
	return u, tokens, err
}

// programName is the name of a program for the audit log; its number if there
// is no such program, which the change itself then finds out.
func (s *Store) programName(ctx context.Context, account string, id int64) (name string, err error) {
	err = s.pool.QueryRow(ctx, `SELECT name FROM users WHERE account = $1 AND id = $2 AND provider = 'program'`, account, id).Scan(&name)
	if errors.Is(err, pgx.ErrNoRows) {
		return Subject{User: id}.String(), nil
	}
	return name, err
}

// AddToken makes a token for a program that counts for some days, and from
// some networks or, without any, from everywhere. It returns the token, which
// the database does not hold.
func (s *Store) AddToken(ctx context.Context, account string, by Actor, program int64, name string, days int, networks []netip.Prefix) (string, error) {
	if err := CheckName(name); err != nil {
		return "", err
	}
	if days < 1 || days > MaxTokenDays {
		return "", fmt.Errorf("a token counts for 1 to %d days", MaxTokenDays)
	}
	of, err := s.programName(ctx, account, program)
	if err != nil {
		return "", err
	}
	if networks == nil {
		networks = []netip.Prefix{} // not null
	}
	token := redact.TokenPrefix + rand.Text() + rand.Text()
	err = s.change(ctx, account, by, Administer, Account, "add token", of+"/"+name, func(tx pgx.Tx) error {
		// two at once wait here for each other, and are then counted
		if err := tx.QueryRow(ctx, `SELECT id FROM users WHERE account = $1 AND id = $2 AND provider = 'program' FOR UPDATE`, account, program).Scan(&program); err != nil {
			return err
		}
		var have int
		if err := tx.QueryRow(ctx, `SELECT count(*) FROM tokens WHERE account = $1 AND user_id = $2`, account, program).Scan(&have); err != nil {
			return err
		}
		if have >= MaxTokens {
			return fmt.Errorf("a program has at most %d tokens: take one away first", MaxTokens)
		}
		_, err := tx.Exec(ctx, `INSERT INTO tokens (account, user_id, name, hash, networks, ends_at) VALUES ($1, $2, $3, $4, $5, now() + $6 * interval '1 day')`,
			account, program, name, key("token", token), networks, days)
		return err
	})
	if err != nil {
		return "", err
	}
	return token, nil
}

// RemoveToken takes a token away from a program. It counts no more from the
// next request on.
func (s *Store) RemoveToken(ctx context.Context, account string, by Actor, program, token int64) error {
	of, err := s.programName(ctx, account, program)
	if err != nil {
		return err
	}
	name := fmt.Sprint(token)
	err = s.pool.QueryRow(ctx, `SELECT name FROM tokens WHERE account = $1 AND user_id = $2 AND id = $3`, account, program, token).Scan(&name)
	if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		return err
	}
	return s.change(ctx, account, by, Administer, Account, "remove token", of+"/"+name, func(tx pgx.Tx) error {
		return one(tx.Exec(ctx, `DELETE FROM tokens WHERE account = $1 AND user_id = $2 AND id = $3`, account, program, token))
	})
}

// Call gives the program that a token belongs to; ErrToken if the token does
// not count, or not from source, the address that the request comes from.
func (s *Store) Call(ctx context.Context, account, token, source string) (*Caller, error) {
	var (
		c            = Caller{Actor: Actor{Name: "?", Source: source, program: true}}
		u            = &c.Program
		t            = &c.Token
		ended, stale bool
	)
	err := s.pool.QueryRow(ctx, `SELECT u.id, u.name, u.provider, u.disabled, t.id, t.name, t.networks, t.made_at, t.ends_at, t.used_at,
			t.ends_at <= now(), t.used_at IS NULL OR t.used_at < now() - interval '1 hour'
		FROM tokens t JOIN users u ON u.account = t.account AND u.id = t.user_id WHERE t.account = $1 AND t.hash = $2`, account, key("token", token)).
		Scan(&u.ID, &u.Name, &u.Provider, &u.Disabled, &t.ID, &t.Name, &t.Networks, &t.MadeAt, &t.EndsAt, &t.UsedAt, &ended, &stale)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, errors.Join(ErrToken, s.refused(ctx, account, c.Actor, "unknown"))
	}
	if err != nil {
		return nil, err
	}
	c.ID, c.Name = u.ID, u.Name+"/"+t.Name
	why := ""
	switch {
	case u.Disabled:
		why = "the program is disabled"
	case ended:
		why = "it has ended"
	case !within(t.Networks, source):
		why = "not from this address"
	}
	if why != "" {
		return nil, errors.Join(ErrToken, s.refused(ctx, account, c.Actor, why))
	}
	if stale {
		if _, err := s.pool.Exec(ctx, `UPDATE tokens SET used_at = now() WHERE account = $1 AND id = $2`, account, t.ID); err != nil {
			return nil, err
		}
	}
	return &c, nil
}

// within says whether an address is in one of the networks, or there are none.
func within(networks []netip.Prefix, source string) bool {
	if len(networks) == 0 {
		return true
	}
	a, err := netip.ParseAddr(source)
	if err != nil {
		return false
	}
	for _, n := range networks {
		if n.Contains(a.Unmap().WithZone("")) {
			return true
		}
	}
	return false
}

// refused writes to the audit log that a token was refused, at most once a
// minute for an address, or for the network of an IPv6 one, whose owner has
// all its addresses: anybody can send tokens, and the log is never emptied.
func (s *Store) refused(ctx context.Context, account string, by Actor, why string) error {
	from := by.Source
	if a, err := netip.ParseAddr(from); err == nil && a.Is6() && !a.Is4In6() {
		from = netip.PrefixFrom(a.WithZone(""), 64).Masked().String()
	}
	tag, err := s.pool.Exec(ctx, `INSERT INTO attempts AS a (account, who, failures, last_at) VALUES ($1, $2, 1, now())
		ON CONFLICT (account, who) DO UPDATE SET last_at = now() WHERE a.last_at < now() - interval '1 minute'`, account, key("refused token", from))
	if err != nil || tag.RowsAffected() == 0 {
		return err
	}
	if _, err := s.pool.Exec(ctx, `DELETE FROM attempts WHERE account = $1 AND last_at < now() - $2 * interval '1 second'`, account, forget.Seconds()); err != nil {
		return err
	}
	return s.audit(ctx, account, by, "call with a token", why, "denied")
}
