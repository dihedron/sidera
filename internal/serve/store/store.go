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
type Store struct{ pool *pgxpool.Pool }

// Open connects to the database, as state.url and state.password do, and
// makes or upgrades the tables.
func Open(ctx context.Context, url, password string) (*Store, error) {
	cfg, err := dbos.PoolConfig(url, password)
	if err != nil {
		return nil, err
	}
	cfg.ConnConfig.RuntimeParams["search_path"] = schema
	pool, err := pgxpool.NewWithConfig(ctx, cfg)
	if err != nil {
		return nil, fmt.Errorf("store: %w", err)
	}
	s := &Store{pool: pool}
	if err := s.migrate(ctx); err != nil {
		pool.Close()
		return nil, fmt.Errorf("store: %w", err)
	}
	return s, nil
}

// Close ends the connections.
func (s *Store) Close() { s.pool.Close() }

// migrate runs the migrations that the database has not had, all or none.
func (s *Store) migrate(ctx context.Context) error {
	files, err := fs.Glob(migrations, "migrations/*.sql")
	if err != nil {
		return err
	}
	slices.Sort(files)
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
		return nil
	})
}

// Actor is who asks for a change. The zero value may do nothing.
type Actor struct {
	ID     int64
	Name   string
	Source string // the address it comes from
	server bool
}

// Server is the server itself, which needs no grant.
func Server() Actor { return Actor{Name: "sidera serve", Source: "local", server: true} }

// change runs f if the actor may do action on o, in one transaction with its
// entry in the audit log. A change that is refused or fails has an entry too.
func (s *Store) change(ctx context.Context, account string, by Actor, action Action, o Object, what, on string, f func(pgx.Tx) error) error {
	err := pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error {
		if err := allowed(ctx, tx, account, by, action, o); err != nil {
			return err
		}
		if err := f(tx); err != nil {
			return known(err)
		}
		return audit(ctx, tx, account, by, what, on, "ok")
	})
	if err == nil {
		return nil
	}
	result := "failed"
	if errors.Is(err, ErrDenied) {
		result = "denied"
	}
	// the request may be gone; its entry is written all the same
	return errors.Join(err, audit(context.WithoutCancel(ctx), s.pool, account, by, what, on, result))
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
	}
	return err
}

// one is ErrNotFound for a statement that found no row.
func one(tag pgconn.CommandTag, err error) error {
	if err == nil && tag.RowsAffected() == 0 {
		return ErrNotFound
	}
	return err
}
