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
	if v := version(t, pool); v != 38 || calls != 2 {
		t.Fatalf("version %d, hook calls %d; want 38, 2", v, calls)
	}
}

// Materialisation leaves one default per account, so an org default and team defaults share (org, scope) once 00037 normalises them.
func TestImageDefaultsPerAccountMigration(t *testing.T) {
	ctx := context.Background()
	pool := dbtest.NewAt(t, 36)
	exec := func(sql string, args ...any) {
		t.Helper()
		if _, err := pool.Exec(ctx, sql, args...); err != nil {
			t.Fatal(err)
		}
	}
	var user, org, img string
	if err := pool.QueryRow(ctx, `INSERT INTO users (subject, email, name) VALUES ('u', 'u@x.io', 'u') RETURNING id`).Scan(&user); err != nil {
		t.Fatal(err)
	}
	if err := pool.QueryRow(ctx, `INSERT INTO orgs (name) VALUES ('O') RETURNING id`).Scan(&org); err != nil {
		t.Fatal(err)
	}
	if err := pool.QueryRow(ctx, `INSERT INTO images (org_id, scope, name, created_by) VALUES ($1, 'org', 'i', $2) RETURNING id`, org, user).Scan(&img); err != nil {
		t.Fatal(err)
	}
	exec(`INSERT INTO image_defaults (org_id, scope, image_id, account_id) SELECT $1, 'org', $2, id FROM accounts WHERE org_id = $1 AND name = 'default'`, org, img)
	for _, name := range []string{"a", "b"} {
		exec(`INSERT INTO teams (org_id, name) VALUES ($1, $2)`, org, name)
		exec(`INSERT INTO image_defaults (org_id, scope, team_id, image_id, account_id) SELECT $1, 'team', t.id, $2, a.id
			FROM teams t JOIN accounts a ON a.team_id = t.id WHERE t.org_id = $1 AND t.name = $3`, org, img, name)
	}
	if err := db.Migrate(ctx, pool.Config().ConnString()); err != nil {
		t.Fatal(err)
	}
	var n int
	if err := pool.QueryRow(ctx, `SELECT count(DISTINCT account_id) FROM image_defaults WHERE scope = 'org' AND team_id IS NULL`).Scan(&n); err != nil || n != 3 {
		t.Fatalf("defaults kept: %d %v", n, err)
	}
}
