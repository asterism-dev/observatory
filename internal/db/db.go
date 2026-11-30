package db

import (
	"context"
	"database/sql"
	"embed"
	"fmt"
	"io/fs"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/jackc/pgx/v5/stdlib"
	"github.com/pressly/goose/v3"
)

//go:embed migrations/*.sql
var migrations embed.FS

func Open(ctx context.Context, url string) (*pgxpool.Pool, error) {
	pool, err := pgxpool.New(ctx, url)
	if err != nil {
		return nil, fmt.Errorf("open pool: %w", err)
	}
	if err := pool.Ping(ctx); err != nil {
		pool.Close()
		return nil, fmt.Errorf("ping database: %w", err)
	}
	return pool, nil
}

// Hook runs Go code once the schema is at version After, before later migrations apply; Run must be idempotent.
type Hook struct {
	After int64
	Run   func(ctx context.Context, pool *pgxpool.Pool) error
}

// Migrate applies every migration; a failing hook stops at its version so the next call reruns it.
func Migrate(ctx context.Context, url string, hooks ...Hook) error {
	provider, conn, err := newProvider(url)
	if err != nil {
		return err
	}
	defer conn.Close()
	if len(hooks) > 0 {
		pool, err := Open(ctx, url)
		if err != nil {
			return err
		}
		defer pool.Close()
		for _, h := range hooks {
			if _, err := provider.UpTo(ctx, h.After); err != nil {
				return fmt.Errorf("migrate to %d: %w", h.After, err)
			}
			if err := h.Run(ctx, pool); err != nil {
				return fmt.Errorf("migration hook after %d: %w", h.After, err)
			}
		}
	}
	if _, err := provider.Up(ctx); err != nil {
		return fmt.Errorf("migrate: %w", err)
	}
	return nil
}

// MigrateTo applies migrations up to version only.
func MigrateTo(ctx context.Context, url string, version int64) error {
	provider, conn, err := newProvider(url)
	if err != nil {
		return err
	}
	defer conn.Close()
	if _, err := provider.UpTo(ctx, version); err != nil {
		return fmt.Errorf("migrate to %d: %w", version, err)
	}
	return nil
}

func newProvider(url string) (*goose.Provider, *sql.DB, error) {
	cfg, err := pgx.ParseConfig(url)
	if err != nil {
		return nil, nil, fmt.Errorf("parse database url: %w", err)
	}
	conn := stdlib.OpenDB(*cfg)
	migrationsFS, err := fs.Sub(migrations, "migrations")
	if err != nil {
		conn.Close()
		return nil, nil, err
	}
	provider, err := goose.NewProvider(goose.DialectPostgres, conn, migrationsFS)
	if err != nil {
		conn.Close()
		return nil, nil, fmt.Errorf("create migration provider: %w", err)
	}
	return provider, conn, nil
}
