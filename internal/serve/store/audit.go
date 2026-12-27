package store

import (
	"context"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
)

// Entry is a line of the audit log.
type Entry struct {
	ID                                    int64
	At                                    time.Time
	Actor, Source, Action, Object, Result string
}

type execer interface {
	Exec(ctx context.Context, sql string, args ...any) (pgconn.CommandTag, error)
}

// audit adds a line to the audit log, in the transaction of the change it is
// about: neither is kept without the other.
func audit(ctx context.Context, x execer, account string, by Actor, action, object, result string) error {
	_, err := x.Exec(ctx, `INSERT INTO audit (account, actor, source, action, object, result) VALUES ($1, $2, $3, $4, $5, $6)`,
		account, by.Name, by.Source, action, object, result)
	return err
}

// Audit gives the newest entries of the audit log that are older than before,
// or the newest of all if before is 0. It takes the rights of an
// administrator of the account.
func (s *Store) Audit(ctx context.Context, account string, by Actor, before int64, limit int) ([]Entry, error) {
	if err := allowed(ctx, s.pool, account, by, Administer, Account); err != nil {
		return nil, err
	}
	rows, err := s.pool.Query(ctx, `SELECT id, at, actor, source, action, object, result FROM audit
		WHERE account = $1 AND ($2 = 0 OR id < $2) ORDER BY id DESC LIMIT $3`, account, before, limit)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowToStructByPos[Entry])
}
