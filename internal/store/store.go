package store

import (
	"context"
	"errors"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/asterism-dev/observatory/internal/seal"
)

var ErrNotFound = errors.New("not found")

type querier interface {
	Exec(ctx context.Context, sql string, args ...any) (pgconn.CommandTag, error)
	Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error)
	QueryRow(ctx context.Context, sql string, args ...any) pgx.Row
	Begin(ctx context.Context) (pgx.Tx, error)
}

type Store struct {
	q      querier
	master *seal.Key
}

func New(pool *pgxpool.Pool) *Store { return &Store{q: pool} }

// OnTx returns a Store whose queries run in tx; the caller commits.
func OnTx(tx pgx.Tx) *Store { return &Store{q: tx} }

// WithMasterKey returns a copy of s that wraps org keys with k.
func (s *Store) WithMasterKey(k seal.Key) *Store { return &Store{q: s.q, master: &k} }

// InTx runs fn in a transaction; on a Store already in one it becomes a savepoint.
func (s *Store) InTx(ctx context.Context, fn func(tx *Store) error) error {
	tx, err := s.q.Begin(ctx)
	if err != nil {
		return err
	}
	// Rollback after a successful Commit is a no-op.
	defer func() { _ = tx.Rollback(ctx) }()
	if err := fn(&Store{q: tx, master: s.master}); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

func isUniqueViolation(err error) bool {
	var pgErr *pgconn.PgError
	return errors.As(err, &pgErr) && pgErr.Code == "23505"
}
