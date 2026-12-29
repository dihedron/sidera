// Package store keeps what "sidera serve" knows in PostgreSQL: people, their
// rights and the audit log (.specs/sidera-serve.md §5). Every function that
// reads or writes a table takes the account, and every change checks the
// rights of who makes it and is audited in the same transaction.
package store

import (
	"context"
	"embed"
	"errors"
	"fmt"
	"io/fs"
	"net"
	"slices"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/dihedron/sidera/internal/durability/dbos"
)

// DefaultAccount is the one account there is, until there are more.
const DefaultAccount = "default"

const schema = "sidera_serve"

//go:embed migrations/*.sql
var migrations embed.FS

// The errors that a caller tells apart.
var (
	ErrDenied   = errors.New("not allowed")
	ErrNotFound = errors.New("not found")
	ErrExists   = errors.New("it exists already")
)

// Store is the database of the server. It is safe for concurrent use.
type Store struct {
	pool *pgxpool.Pool
	o    Options
}

// Options say how a store is opened. The zero value is that of the development
// mode.
type Options struct {
	// NoMigrate leaves the tables as they are: they are those of a worker,
	// whose database user may make them.
	NoMigrate bool
	// WebUser is a database user that gets the rights that the web role needs,
	// and no other; "" for none.
	WebUser string
	// GitOnly refuses projects that are directories of the machine, whose
	// files nobody approves.
	GitOnly bool
	// Emergency is the one local user who can sign in, as others come from
	// providers; "" for all of them.
	Emergency string
	// Audited is told of each entry of the audit log once it is kept; nil:
	// nobody is. An action never waits long for it and never fails with it.
	Audited func(account string, e Entry)
}

// Open connects to the database, as state.url and state.password do, and
// makes or upgrades the tables.
func Open(ctx context.Context, url, password string, o Options) (*Store, error) {
	cfg, err := dbos.PoolConfig(url, password)
	if err != nil {
		return nil, err
	}
	cfg.ConnConfig.RuntimeParams["search_path"] = schema
	pool, err := pgxpool.NewWithConfig(ctx, cfg)
	if err != nil {
		return nil, fmt.Errorf("store: %w", err)
	}
	s := &Store{pool: pool, o: o}
	if err := s.migrate(ctx); err != nil {
		pool.Close()
		return nil, fmt.Errorf("store: %w", err)
	}
	return s, nil
}

// Close ends the connections.
func (s *Store) Close() { s.pool.Close() }

// Ping fails when the database does not answer.
func (s *Store) Ping(ctx context.Context) error { return s.pool.Ping(ctx) }

// migrate runs the migrations that the database has not had, all or none. With
// NoMigrate it only checks that the tables are those that this sidera knows.
func (s *Store) migrate(ctx context.Context) error {
	files, err := fs.Glob(migrations, "migrations/*.sql")
	if err != nil {
		return err
	}
	slices.Sort(files)
	if s.o.NoMigrate {
		var have int
		if err := s.pool.QueryRow(ctx, `SELECT coalesce(max(version), 0) FROM migrations`).Scan(&have); err != nil {
			return fmt.Errorf("the tables cannot be read: start a worker first, which makes them and gives state.web_user its rights: %w", err)
		}
		if have != len(files) {
			return fmt.Errorf("the tables have version %d and this sidera knows %d: start a worker of the same sidera first", have, len(files))
		}
		return nil
	}
	return pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error {
		// one server at a time; the lock ends with the transaction
		if _, err := tx.Exec(ctx, `SELECT pg_advisory_xact_lock(hashtextextended('sidera serve migrate', 0))`); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `CREATE SCHEMA IF NOT EXISTS `+schema); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `CREATE TABLE IF NOT EXISTS migrations (version integer PRIMARY KEY)`); err != nil {
			return err
		}
		var have int
		if err := tx.QueryRow(ctx, `SELECT coalesce(max(version), 0) FROM migrations`).Scan(&have); err != nil {
			return err
		}
		if have > len(files) {
			return fmt.Errorf("the tables are of a newer sidera (version %d, this one knows %d)", have, len(files))
		}
		for i, name := range files[have:] {
			sql, err := migrations.ReadFile(name)
			if err != nil {
				return err
			}
			if _, err := tx.Exec(ctx, string(sql)); err != nil {
				return fmt.Errorf("%s: %w", name, err)
			}
			if _, err := tx.Exec(ctx, `INSERT INTO migrations (version) VALUES ($1)`, have+i+1); err != nil {
				return err
			}
		}
		return s.grantWeb(ctx, tx)
	})
}

// grantWeb gives the database user of the web role what it needs: it reads and
// writes the tables, only adds to the audit log, and sees neither the version
// change nor anything of the runs that is sealed, which other schemas have.
func (s *Store) grantWeb(ctx context.Context, tx pgx.Tx) error {
	if s.o.WebUser == "" {
		return nil
	}
	user := pgx.Identifier{s.o.WebUser}.Sanitize()
	for _, sql := range []string{
		`REVOKE ALL ON ALL TABLES IN SCHEMA ` + schema + ` FROM ` + user,
		`GRANT USAGE ON SCHEMA ` + schema + ` TO ` + user,
		`GRANT SELECT, INSERT, UPDATE, DELETE ON ALL TABLES IN SCHEMA ` + schema + ` TO ` + user,
		`REVOKE UPDATE, DELETE ON audit FROM ` + user,
		`REVOKE INSERT, UPDATE, DELETE ON migrations FROM ` + user,
	} {
		if _, err := tx.Exec(ctx, sql); err != nil {
			return fmt.Errorf("the rights of the database user %s: %w", s.o.WebUser, err)
		}
	}
	return nil
}

// Actor is who asks for a change. The zero value may do nothing.
type Actor struct {
	ID     int64
	Name   string
	Source string // the address it comes from
	server bool
	// program is for one that is no person: whatever its roles and those of its
	// groups, it never administers nor approves.
	program bool
}

// Server is the server itself, which needs no grant.
func Server() Actor { return Actor{Name: "sidera serve", Source: "local", server: true} }

// change runs f if the actor may do action on o, in one transaction with its
// entry in the audit log. A change that is refused or fails has an entry too.
func (s *Store) change(ctx context.Context, account string, by Actor, action Action, o Object, what, on string, f func(pgx.Tx) error) error {
	var kept Entry
	err := pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) (err error) {
		if err := allowed(ctx, tx, account, by, action, o); err != nil {
			return err
		}
		if err := f(tx); err != nil {
			return known(err)
		}
		kept, err = audit(ctx, tx, account, by, what, on, "ok")
		return err
	})
	if err == nil {
		s.audited(account, kept)
		return nil
	}
	if errors.Is(err, errRepeated) {
		return err // nothing was tried: the entry of the first one is there
	}
	result := "failed"
	if errors.Is(err, ErrDenied) {
		result = "denied"
	}
	// the request may be gone; its entry is written all the same
	return errors.Join(err, s.audit(context.WithoutCancel(ctx), account, by, what, on, result))
}

// known gives the errors of the database that a caller tells apart.
func known(err error) error {
	var pe *pgconn.PgError
	switch {
	case errors.Is(err, pgx.ErrNoRows):
		return ErrNotFound
	case errors.As(err, &pe) && pe.Code == "23505": // unique_violation
		return ErrExists
	case errors.As(err, &pe) && pe.Code == "23503": // foreign_key_violation
		return ErrNotFound
	case errors.As(err, &pe) && pe.Code == "22P05": // untranslatable_character
		return errors.New("a text has the character NUL in it")
	}
	return err
}

// Broken says whether an error is of the database or the way to it, and so
// nothing for whoever asked to read.
func Broken(err error) bool {
	var (
		pe *pgconn.PgError
		ce *pgconn.ConnectError
		ne net.Error
	)
	return errors.As(err, &pe) || errors.As(err, &ce) || errors.As(err, &ne) || errors.Is(err, context.DeadlineExceeded)
}

// one is ErrNotFound for a statement that found no row.
func one(tag pgconn.CommandTag, err error) error {
	if err == nil && tag.RowsAffected() == 0 {
		return ErrNotFound
	}
	return err
}
