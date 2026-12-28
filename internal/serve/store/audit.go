package store

import (
	"context"
	"time"

	"github.com/jackc/pgx/v5"
)

// Entry is a line of the audit log.
type Entry struct {
	ID                                    int64
	At                                    time.Time
	Actor, Source, Action, Object, Result string
}

type rowQuerier interface {
	QueryRow(ctx context.Context, sql string, args ...any) pgx.Row
}

// audit adds a line to the audit log, in the transaction of the change it is
// about: neither is kept without the other. The caller gives the entry to
// audited once the transaction is over.
func audit(ctx context.Context, q rowQuerier, account string, by Actor, action, object, result string) (Entry, error) {
	e := Entry{Actor: by.Name, Source: by.Source, Action: action, Object: object, Result: result}
	err := q.QueryRow(ctx, `INSERT INTO audit (account, actor, source, action, object, result) VALUES ($1, $2, $3, $4, $5, $6) RETURNING id, at`,
		account, by.Name, by.Source, action, object, result).Scan(&e.ID, &e.At)
	return e, err
}

// audit adds a line that is about no other change.
func (s *Store) audit(ctx context.Context, account string, by Actor, action, object, result string) error {
	e, err := audit(ctx, s.pool, account, by, action, object, result)
	if err == nil {
		s.audited(account, e)
	}
	return err
}

// audited tells of an entry that is kept.
func (s *Store) audited(account string, e Entry) {
	if s.o.Audited != nil && e.ID != 0 {
		s.o.Audited(account, e)
	}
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
