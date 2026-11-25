package db_test

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/asterism-dev/observatory/internal/accounts"
	"github.com/asterism-dev/observatory/internal/db"
	"github.com/asterism-dev/observatory/internal/db/dbtest"
)

func TestAuditLogIsAppendOnly(t *testing.T) {
	ctx := context.Background()
	pool := dbtest.New(t)

	if _, err := pool.Exec(ctx, `INSERT INTO audit_log (actor_kind, actor_id, action, result) VALUES ('system','s','test','allowed')`); err != nil {
		t.Fatal(err)
	}
	for _, stmt := range []string{`UPDATE audit_log SET action='x'`, `DELETE FROM audit_log`} {
		if _, err := pool.Exec(ctx, stmt); err == nil || !strings.Contains(err.Error(), "append-only") {
			t.Fatalf("%s: want append-only error, got %v", stmt, err)
		}
	}
}

func version(t *testing.T, pool *pgxpool.Pool) int64 {
	t.Helper()
	var v int64
	if err := pool.QueryRow(context.Background(), `SELECT max(version_id) FROM goose_db_version`).Scan(&v); err != nil {
		t.Fatal(err)
	}
	return v
}

func TestMigrateMaterialisesOnce(t *testing.T) {
	ctx := context.Background()
	pool := dbtest.NewAt(t, 1)
	url := pool.Config().ConnString()
	hook := db.Hook{After: 34, Run: accounts.Materialize}
	for range 2 {
		if err := db.Migrate(ctx, url, hook); err != nil {
			t.Fatal(err)
		}
	}
	var runs int
	if err := pool.QueryRow(ctx, `SELECT count(*) FROM audit_log WHERE action = 'accounts:migrated'`).Scan(&runs); err != nil {
		t.Fatal(err)
	}
	if runs != 1 {
		t.Fatalf("materialised %d times, want once", runs)
	}
}

func TestMigrateResumesAfterFailedHook(t *testing.T) {
	ctx := context.Background()
	pool := dbtest.NewAt(t, 1)
	url := pool.Config().ConnString()
	boom := errors.New("boom")
	calls := 0
	hook := db.Hook{After: 33, Run: func(context.Context, *pgxpool.Pool) error {
		calls++
		if calls == 1 {
			return boom
		}
		return nil
	}}
	if err := db.Migrate(ctx, url, hook); !errors.Is(err, boom) {
		t.Fatalf("first migrate = %v, want boom", err)
	}
	if v := version(t, pool); v != 33 {
		t.Fatalf("after failed hook at version %d, want 33", v)
	}
	if err := db.Migrate(ctx, url, hook); err != nil {
		t.Fatal(err)
	}
	if v := version(t, pool); v != 34 || calls != 2 {
		t.Fatalf("version %d, hook calls %d; want 34, 2", v, calls)
	}
}
