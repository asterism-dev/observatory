package db_test

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/asterism-dev/observatory/internal/accounts"
	"github.com/asterism-dev/observatory/internal/db"
	"github.com/asterism-dev/observatory/internal/db/dbtest"
	"github.com/asterism-dev/observatory/internal/iam"
	"github.com/asterism-dev/observatory/internal/policy"
	"github.com/asterism-dev/observatory/internal/store"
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
	// The migration audits once per org.
	if _, err := pool.Exec(ctx, `INSERT INTO orgs (name) VALUES ('acme')`); err != nil {
		t.Fatal(err)
	}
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
	if v := version(t, pool); v != 39 || calls != 2 {
		t.Fatalf("version %d, hook calls %d; want 39, 2", v, calls)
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
	if err := pool.QueryRow(ctx, `SELECT count(DISTINCT account_id) FROM image_defaults`).Scan(&n); err != nil || n != 3 {
		t.Fatalf("defaults kept: %d %v", n, err)
	}
}

func TestMigrateFromOldModel(t *testing.T) {
	ctx := context.Background()
	pool := dbtest.NewAt(t, 34)
	id := func(sql string, args ...any) uuid.UUID {
		t.Helper()
		var v uuid.UUID
		if err := pool.QueryRow(ctx, sql, args...).Scan(&v); err != nil {
			t.Fatalf("%s: %v", sql, err)
		}
		return v
	}
	exec := func(sql string, args ...any) {
		t.Helper()
		if _, err := pool.Exec(ctx, sql, args...); err != nil {
			t.Fatalf("%s: %v", sql, err)
		}
	}
	owner := id(`INSERT INTO users (subject, email, name) VALUES ('o', 'o@x.io', 'o') RETURNING id`)
	member := id(`INSERT INTO users (subject, email, name) VALUES ('m', 'm@x.io', 'm') RETURNING id`)
	org := id(`INSERT INTO orgs (name) VALUES ('acme') RETURNING id`)
	exec(`INSERT INTO memberships (org_id, user_id, role) VALUES ($1, $2, 'owner'), ($1, $3, 'member')`, org, owner, member)
	team := id(`INSERT INTO teams (org_id, name) VALUES ($1, 'ml') RETURNING id`, org)
	exec(`INSERT INTO team_members (team_id, user_id, admin) VALUES ($1, $2, false)`, team, member)
	def := id(`SELECT id FROM accounts WHERE org_id = $1 AND name = 'default'`, org)
	ml := id(`SELECT id FROM accounts WHERE team_id = $1`, team)
	node := id(`INSERT INTO nodes (org_id, name) VALUES ($1, 'n') RETURNING id`, org)
	vm := id(`INSERT INTO vms (org_id, node_id, team_id, name, cpus, memory_mb, disk_gb, created_by) VALUES ($1, $2, $3, 'tv', 1, 512, 5, $4) RETURNING id`, org, node, team, member)
	role := id(`INSERT INTO roles (org_id, name) VALUES ($1, 'ops') RETURNING id`, org)
	exec(`INSERT INTO role_rules (role_id, position, effect, object, action) VALUES ($1, 0, 'allow', 'org/vms/*', 'vm:power')`, role)
	exec(`INSERT INTO role_bindings (org_id, subject, role_id) VALUES ($1, 'team:' || $2::text, $3)`, org, team, role)
	env := func(scope string, user *uuid.UUID) uuid.UUID {
		return id(`INSERT INTO env_vars (org_id, kind, scope, user_id, name, nonce, ciphertext, created_by, updated_by)
			VALUES ($1, 'secret', $2, $3, 'TOKEN', '\x00', '\x00', $4, $4) RETURNING id`, org, scope, user, owner)
	}
	orgEnv, memberEnv := env("org", nil), env("user", &member)
	image := func(name string) uuid.UUID {
		return id(`INSERT INTO images (org_id, scope, user_id, name, created_by) VALUES ($1, 'user', $2, $3, $2) RETURNING id`, org, member, name)
	}
	usedImage, privateImage := image("used"), image("private")
	exec(`UPDATE vms SET image_id = $1 WHERE id = $2`, usedImage, vm)
	exec(`INSERT INTO limits (org_id, scope, vcpu) VALUES ($1, 'org', 8), ($1, 'team:' || $2::text, 4), ($1, 'user:' || $3::text, 2)`, org, team, member)

	if err := db.Migrate(ctx, pool.Config().ConnString(), db.Hook{After: 34, Run: accounts.Materialize}); err != nil {
		t.Fatal(err)
	}
	if v := version(t, pool); v != 39 {
		t.Fatalf("version %d, want 39", v)
	}

	type binding struct {
		acc, user uuid.UUID
		grant     string
	}
	rows, _ := pool.Query(ctx, `SELECT account_id, user_id, coalesce(builtin, role_id::text) FROM account_bindings`)
	got, err := pgx.CollectRows(rows, func(r pgx.CollectableRow) (b binding, err error) {
		err = r.Scan(&b.acc, &b.user, &b.grant)
		return
	})
	want := []binding{{def, member, "member"}, {ml, member, "member"}, {def, member, role.String()}, {ml, member, role.String()}}
	if err != nil || len(got) != len(want) {
		t.Fatalf("bindings = %+v %v, want %+v", got, err, want)
	}
	for _, w := range want {
		if !slices.Contains(got, w) {
			t.Errorf("missing binding %+v", w)
		}
	}
	var vmAcc uuid.UUID
	if err := pool.QueryRow(ctx, `SELECT account_id FROM vms WHERE id = $1`, vm).Scan(&vmAcc); err != nil || vmAcc != ml {
		t.Errorf("team VM account = %v %v, want %v", vmAcc, err, ml)
	}
	var orgName, memberName string
	if err := pool.QueryRow(ctx, `SELECT (SELECT name FROM env_vars WHERE id = $1), (SELECT name FROM env_vars WHERE id = $2)`, orgEnv, memberEnv).Scan(&orgName, &memberName); err != nil {
		t.Fatal(err)
	}
	if memberName != "TOKEN" || orgName != "TOKEN_ORG" {
		t.Errorf("env names: org %q, member %q", orgName, memberName)
	}
	type limit struct {
		acc  *uuid.UUID
		vcpu int
	}
	rows, _ = pool.Query(ctx, `SELECT account_id, vcpu FROM limits ORDER BY vcpu`)
	limits, err := pgx.CollectRows(rows, func(r pgx.CollectableRow) (l limit, err error) {
		err = r.Scan(&l.acc, &l.vcpu)
		return
	})
	if err != nil || len(limits) != 2 || limits[0].acc == nil || *limits[0].acc != ml || limits[0].vcpu != 4 || limits[1].acc != nil || limits[1].vcpu != 8 {
		t.Errorf("limits = %+v %v, want team row on %v and the org row", limits, err, ml)
	}
	rights, err := iam.New(ctx, store.New(pool).IAMSnapshot)
	if err != nil {
		t.Fatal(err)
	}
	// The share from default carries the formerly org-wide variable to the team VM, never a member's formerly private one.
	for envID, want := range map[uuid.UUID]bool{orgEnv: true, memberEnv: false} {
		if got := rights.Can(member, ml, "secrets:env:use", policy.NewID("secrets", def, "env", envID.String()), policy.ResourceContext(nil, owner)).Allowed; got != want {
			t.Errorf("team VM creator may use env %v = %v, want %v", envID, got, want)
		}
	}
	// A formerly private image of default reaches the team account only when a team VM runs on it.
	for imageID, want := range map[uuid.UUID]bool{usedImage: true, privateImage: false} {
		if got := rights.Can(member, ml, "images:image:use", policy.NewID("images", def, "image", imageID.String()), policy.ResourceContext(nil, member)).Allowed; got != want {
			t.Errorf("team account may use image %v = %v, want %v", imageID, got, want)
		}
	}
	var gone bool
	if err := pool.QueryRow(ctx, `SELECT to_regclass('teams') IS NULL AND to_regclass('role_bindings') IS NULL`).Scan(&gone); err != nil || !gone {
		t.Errorf("old tables still there: %v", err)
	}
}

// A database migrated without the hook has no old tables left to read, so the hook only marks the migration done.
func TestMaterializeAfterDropIsNoop(t *testing.T) {
	ctx := context.Background()
	pool := dbtest.New(t)
	if err := db.Migrate(ctx, pool.Config().ConnString(), db.Hook{After: 34, Run: accounts.Materialize}); err != nil {
		t.Fatal(err)
	}
	var report string
	if err := pool.QueryRow(ctx, `SELECT report::text FROM accounts_migration`).Scan(&report); err != nil || report != "{}" {
		t.Fatalf("marker report = %q, %v", report, err)
	}
}
