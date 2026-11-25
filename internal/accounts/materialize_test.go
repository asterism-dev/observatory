package accounts_test

import (
	"context"
	"encoding/json"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/asterism-dev/observatory/internal/accounts"
	"github.com/asterism-dev/observatory/internal/db/dbtest"
)

func TestMaterialize(t *testing.T) {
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
	user := func(email string) uuid.UUID {
		return id(`INSERT INTO users (subject, email, name) VALUES ($1, $1, $1) RETURNING id`, email)
	}
	alice, bob, carol, dave := user("alice@example.com"), user("Bob@example.com"), user("carol@example.com"), user("dave@example.com")
	org := id(`INSERT INTO orgs (name) VALUES ('acme') RETURNING id`)
	exec(`INSERT INTO memberships (org_id, user_id, role) VALUES ($1, $2, 'owner'), ($1, $3, 'member'), ($1, $4, 'member'), ($1, $5, 'member')`, org, alice, bob, carol, dave)
	team := id(`INSERT INTO teams (org_id, name) VALUES ($1, 'ml') RETURNING id`, org)
	exec(`INSERT INTO team_members (team_id, user_id, admin) VALUES ($1, $2, true), ($1, $3, false)`, team, carol, dave)
	def := id(`SELECT id FROM accounts WHERE org_id = $1 AND name = 'default'`, org)
	ml := id(`SELECT id FROM accounts WHERE team_id = $1`, team)

	role := id(`INSERT INTO roles (org_id, name) VALUES ($1, 'careful') RETURNING id`, org)
	exec(`INSERT INTO role_rules (role_id, position, effect, object, action) VALUES
		($1, 0, 'deny', 'org/vms/*', 'vm:delete'), ($1, 1, 'allow', 'org', 'member:invite'), ($1, 2, 'allow', 'org/team-vms/*', 'vm:power')`, role)
	exec(`INSERT INTO role_bindings (org_id, subject, role_id) VALUES ($1, 'user:' || $2::text, $4), ($1, 'team:' || $3::text, $4)`, org, bob, team, role)

	claude := uuid.New()
	exec(`INSERT INTO integrations (id, org_id, kind, scope, user_id, placeholder, created_by, updated_by)
		VALUES ($1, $2, 'claude', 'user', $3, 'p1', $3, $3)`, claude, org, bob)
	env := func(name string, owner *uuid.UUID) uuid.UUID {
		return id(`INSERT INTO env_vars (org_id, kind, scope, user_id, name, nonce, ciphertext, created_by, updated_by)
			VALUES ($1, 'secret', CASE WHEN $2::uuid IS NULL THEN 'org' ELSE 'user' END, $2, $3, '\x00', '\x00', coalesce($2, $4), coalesce($2, $4)) RETURNING id`,
			org, owner, name, alice)
	}
	firstEnv, secondEnv := env("GITHUB_TOKEN", &bob), env("GITHUB_TOKEN", &dave)
	// Only bob shadows the org item, so his own item keeps the name as his VMs see it today.
	orgAPIKey, bobAPIKey := env("API_KEY", nil), env("API_KEY", &bob)
	orgPort, bobPort, davePort := env("PORT", nil), env("PORT", &bob), env("PORT", &dave)
	longName := strings.Repeat("a", 60)
	firstLast := user("first.last@example.com")
	exec(`INSERT INTO images (org_id, scope, name, created_by) VALUES ($1, 'org', $2, $3)`, org, longName, alice)
	userImage := id(`INSERT INTO images (org_id, scope, user_id, name, created_by) VALUES ($1, 'user', $2, $3, $2) RETURNING id`, org, firstLast, longName)
	exec(`INSERT INTO limits (org_id, scope, vcpu) VALUES ($1, 'team:' || $2::text, 4), ($1, 'user:' || $3::text, 2)`, org, team, bob)

	if err := accounts.Materialize(ctx, pool); err != nil {
		t.Fatal(err)
	}

	type binding struct {
		acc, user uuid.UUID
		builtin   string
	}
	rows, _ := pool.Query(ctx, `SELECT account_id, user_id, coalesce(builtin, role_id::text) FROM account_bindings`)
	got, err := pgx.CollectRows(rows, func(r pgx.CollectableRow) (b binding, err error) {
		return b, r.Scan(&b.acc, &b.user, &b.builtin)
	})
	if err != nil {
		t.Fatal(err)
	}
	r := role.String()
	want := []binding{
		{def, bob, "member"}, {def, carol, "member"}, {def, dave, "member"}, {ml, carol, "admin"}, {ml, dave, "member"},
		{def, bob, r}, {ml, bob, r}, {def, carol, r}, {ml, carol, r}, {def, dave, r}, {ml, dave, r},
	}
	for _, w := range want {
		if !slices.Contains(got, w) {
			t.Errorf("missing binding %+v", w)
		}
	}
	if len(got) != len(want) {
		t.Errorf("bindings = %+v, want exactly %+v", got, want)
	}

	var effects, actions, resources []string
	if err := pool.QueryRow(ctx, `SELECT array_agg(effect ORDER BY position), array_agg(actions[1] ORDER BY position), array_agg(resources[1] ORDER BY position)
		FROM policy_rules WHERE role_id = $1`, role).Scan(&effects, &actions, &resources); err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(effects, []string{"deny", "allow"}) || !slices.Equal(actions, []string{"compute:vm:delete", "compute:vm:power"}) ||
		!slices.Equal(resources, []string{"obs:compute:${account}:vm/*", "obs:compute:" + ml.String() + ":vm/*"}) {
		t.Errorf("rules = %v %v %v", effects, actions, resources)
	}

	var owner uuid.UUID
	var grantees []uuid.UUID
	var shared []string
	if err := pool.QueryRow(ctx, `SELECT owner_account_id, grantees, actions FROM account_shares`).Scan(&owner, &grantees, &shared); err != nil {
		t.Fatal(err)
	}
	if owner != def || !slices.Equal(grantees, []uuid.UUID{ml}) || !slices.Contains(shared, "compute:node:use") {
		t.Errorf("share = %v %v %v", owner, grantees, shared)
	}

	var tag string
	if err := pool.QueryRow(ctx, `SELECT tags->>'obs:owner' FROM integrations WHERE id = $1`, claude).Scan(&tag); err != nil || tag != bob.String() {
		t.Errorf("owner tag = %q, %v", tag, err)
	}

	names := map[uuid.UUID]string{}
	rows, _ = pool.Query(ctx, `SELECT id, name FROM env_vars`)
	var envID uuid.UUID
	var name string
	if _, err := pgx.ForEachRow(rows, []any{&envID, &name}, func() error { names[envID] = name; return nil }); err != nil {
		t.Fatal(err)
	}
	if names[firstEnv] != "GITHUB_TOKEN" || names[secondEnv] != "GITHUB_TOKEN_DAVE" ||
		names[bobAPIKey] != "API_KEY" || names[orgAPIKey] != "API_KEY_ORG" ||
		names[orgPort] != "PORT" || names[bobPort] != "PORT_BOB" || names[davePort] != "PORT_DAVE" {
		t.Errorf("env names = %v", names)
	}

	var imageName string
	if err := pool.QueryRow(ctx, `SELECT name FROM images WHERE id = $1`, userImage).Scan(&imageName); err != nil {
		t.Fatal(err)
	}
	if !regexp.MustCompile(`^[a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?$`).MatchString(imageName) || !strings.HasSuffix(imageName, "-first-last") {
		t.Errorf("renamed image = %q, want a valid name ending in -first-last", imageName)
	}

	var limitAcc *uuid.UUID
	var limits int
	if err := pool.QueryRow(ctx, `SELECT (SELECT account_id FROM limits WHERE scope LIKE 'team:%'), count(*) FROM limits`).Scan(&limitAcc, &limits); err != nil {
		t.Fatal(err)
	}
	if limitAcc == nil || *limitAcc != ml || limits != 1 {
		t.Errorf("limits: team account %v, %d rows", limitAcc, limits)
	}

	var report map[string][]json.RawMessage
	if err := pool.QueryRow(ctx, `SELECT report FROM accounts_migration`).Scan(&report); err != nil {
		t.Fatal(err)
	}
	for key, n := range map[string]int{"renamed": 5, "dropped_rules": 1, "dropped_limits": 1, "duplicate_integration_kinds": 0, "dropped_image_defaults": 0} {
		if len(report[key]) != n {
			t.Errorf("report %s = %s, want %d entries", key, report[key], n)
		}
	}

	if err := accounts.Materialize(ctx, pool); err != nil {
		t.Fatal(err)
	}
	if n := count(t, pool, `SELECT count(*) FROM audit_log WHERE action = 'accounts:migrated' AND org_id IS NULL`); n != 1 {
		t.Errorf("audit rows = %d, want 1 after a second run", n)
	}
	if n := count(t, pool, `SELECT count(*) FROM account_bindings`); n != len(want) {
		t.Errorf("second run changed bindings: %d", n)
	}
}

func count(t *testing.T, pool *pgxpool.Pool, sql string) int {
	t.Helper()
	var n int
	if err := pool.QueryRow(context.Background(), sql).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}
