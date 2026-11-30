package accounts_test

import (
	"bytes"
	"context"
	"encoding/json"
	"log/slog"
	"reflect"
	"regexp"
	"slices"
	"strconv"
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
	orgImage := id(`INSERT INTO images (org_id, scope, name, created_by) VALUES ($1, 'org', $2, $3) RETURNING id`, org, longName, alice)
	userImage := id(`INSERT INTO images (org_id, scope, user_id, name, created_by) VALUES ($1, 'user', $2, $3, $2) RETURNING id`, org, firstLast, longName)
	teamUsedImage := id(`INSERT INTO images (org_id, scope, user_id, name, created_by) VALUES ($1, 'user', $2, 'tool', $2) RETURNING id`, org, dave)
	exec(`INSERT INTO limits (org_id, scope, vcpu) VALUES ($1, 'team:' || $2::text, 4), ($1, 'user:' || $3::text, 2)`, org, team, bob)
	// dave's github is older than the org's, so it wins in default once both live there.
	exec(`INSERT INTO integrations (id, org_id, kind, source, scope, user_id, placeholder, nonce, ciphertext, created_by, updated_by)
		VALUES ($1, $2, 'github', 'pat', 'user', $3, 'p3', '\x00', '\x00', $3, $3)`, uuid.New(), org, dave)
	exec(`INSERT INTO integrations (id, org_id, kind, source, scope, placeholder, nonce, ciphertext, created_by, updated_by)
		VALUES ($1, $2, 'github', 'pat', 'org', 'p2', '\x00', '\x00', $3, $3)`, uuid.New(), org, alice)
	node := id(`INSERT INTO nodes (org_id, name) VALUES ($1, 'n') RETURNING id`, org)
	vm := func(name string, user, team, by uuid.UUID) {
		exec(`INSERT INTO vms (org_id, node_id, user_id, team_id, name, cpus, memory_mb, disk_gb, created_by)
			VALUES ($1, $2, nullif($3::uuid, $6::uuid), nullif($4::uuid, $6::uuid), $5, 1, 512, 5, $7)`, org, node, user, team, name, uuid.Nil, by)
	}
	vm("bobvm", bob, uuid.Nil, bob)
	vm("carolvm", carol, uuid.Nil, carol)
	vm("mlvm", uuid.Nil, team, carol)
	exec(`INSERT INTO vms (org_id, node_id, team_id, name, cpus, memory_mb, disk_gb) VALUES ($1, $2, $3, 'ghostvm', 1, 512, 5)`, org, node, team)
	exec(`INSERT INTO integrations (id, org_id, kind, scope, team_id, placeholder, created_by, updated_by) VALUES ($1, $2, 'claude', 'team', $3, 'p4', $4, $4)`, uuid.New(), org, team, carol)
	exec(`UPDATE vms SET image_id = $1 WHERE name = 'mlvm'`, teamUsedImage)
	beta := id(`INSERT INTO orgs (name) VALUES ('beta') RETURNING id`)
	exec(`INSERT INTO teams (org_id, name) VALUES ($1, 'default')`, beta)
	exec(`INSERT INTO teams (org_id, name) VALUES ($1, 'platform')`, beta)
	exec(`INSERT INTO teams (org_id, name) VALUES ($1, 'observatory')`, beta)

	var logged bytes.Buffer
	prev := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&logged, nil)))
	err := accounts.Materialize(ctx, pool)
	slog.SetDefault(prev)
	if err != nil {
		t.Fatal(err)
	}
	_, raw, _ := strings.Cut(logged.String(), `msg="accounts migration" report=`)
	raw, err = strconv.QuotedPrefix(raw)
	if err == nil {
		raw, err = strconv.Unquote(raw)
	}
	var logReport map[string][]json.RawMessage
	if err != nil || json.Unmarshal([]byte(raw), &logReport) != nil || len(logReport["changed_vms"]) != 4 {
		t.Errorf("logged report is not JSON: %v %s", err, logged.String())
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

	type share struct {
		owner     uuid.UUID
		grantees  []uuid.UUID
		resources []string
	}
	rows, _ = pool.Query(ctx, `SELECT owner_account_id, grantees, actions[1], resources FROM account_shares`)
	shares := map[string]share{}
	var sh share
	var action string
	if _, err := pgx.ForEachRow(rows, []any{&sh.owner, &sh.grantees, &action, &sh.resources}, func() error { shares[action] = sh; return nil }); err != nil {
		t.Fatal(err)
	}
	envRes := func(e uuid.UUID) string { return "obs:secrets:" + def.String() + ":env/" + e.String() }
	if s := shares["secrets:env:use"]; s.owner != def || !slices.Equal(s.grantees, []uuid.UUID{ml}) ||
		!slices.Equal(slices.Sorted(slices.Values(s.resources)), slices.Sorted(slices.Values([]string{envRes(orgAPIKey), envRes(orgPort)}))) {
		t.Errorf("env share = %+v, want the org-wide variables only", s)
	}
	imageRes := func(i uuid.UUID) string { return "obs:images:" + def.String() + ":image/" + i.String() }
	if s := shares["images:image:use"]; !slices.Equal(slices.Sorted(slices.Values(s.resources)), slices.Sorted(slices.Values([]string{imageRes(orgImage), imageRes(teamUsedImage)}))) {
		t.Errorf("image share = %+v, want the org image and the one a team VM runs on", s)
	}
	if s := shares["compute:node:use"]; !slices.Equal(s.resources, []string{"obs:compute:" + def.String() + ":node/" + node.String()}) {
		t.Errorf("node share = %+v", s)
	}
	if len(shares) != 4 {
		t.Errorf("shares = %+v, want node, image, env and integration (no networks)", shares)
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
	for key, n := range map[string]int{"renamed": 5, "dropped_rules": 1, "dropped_limits": 1, "duplicate_integration_kinds": 1, "dropped_image_defaults": 0,
		"renamed_accounts": 3, "changed_vms": 4} {
		if len(report[key]) != n {
			t.Errorf("report %s = %s, want %d entries", key, report[key], n)
		}
	}
	type change struct {
		VM           string              `json:"vm"`
		Env          map[string][]string `json:"env"`
		Integrations map[string][]string `json:"integrations"`
	}
	changes := map[string]change{}
	for _, raw := range report["changed_vms"] {
		var c change
		if err := json.Unmarshal(raw, &c); err != nil {
			t.Fatal(err)
		}
		changes[c.VM] = c
	}
	// bob's VM now also sees the others' variables of default, and PORT resolves to the org's row instead of his.
	// The team VM gets only the formerly org-wide variables, one of them renamed.
	for name, want := range map[string]change{
		"bobvm": {VM: "bobvm", Env: map[string][]string{"added": {"API_KEY_ORG", "GITHUB_TOKEN_DAVE", "PORT_BOB", "PORT_DAVE"}, "changed": {"PORT"}},
			Integrations: map[string][]string{"changed": {"github"}}},
		"carolvm": {VM: "carolvm", Env: map[string][]string{"added": {"API_KEY_ORG", "GITHUB_TOKEN", "GITHUB_TOKEN_DAVE", "PORT_BOB", "PORT_DAVE"}, "changed": {"API_KEY"}},
			Integrations: map[string][]string{"changed": {"github"}}},
		"mlvm": {VM: "mlvm", Env: map[string][]string{"added": {"API_KEY_ORG"}, "removed": {"API_KEY"}}},
		// Without a creator a team VM keeps its own account's integration but gets nothing through a share.
		"ghostvm": {VM: "ghostvm", Env: map[string][]string{"removed": {"API_KEY", "PORT"}}, Integrations: map[string][]string{"removed": {"github"}}},
	} {
		if got := changes[name]; !reflect.DeepEqual(got, want) {
			t.Errorf("changed %s = %+v, want %+v", name, got, want)
		}
	}
	// The image resolver reads platform/ and observatory/ as the platform account, so teams with those names get a suffix too.
	for i, name := range []string{"default", "platform", "observatory"} {
		var renamedAccount map[string]any
		if err := json.Unmarshal(append(report["renamed_accounts"], nil, nil, nil)[i], &renamedAccount); err != nil || renamedAccount["from"] != name || renamedAccount["to"] != name+"-team" {
			t.Errorf("renamed account %d = %v %v", i, renamedAccount, err)
		}
	}

	if err := accounts.Materialize(ctx, pool); err != nil {
		t.Fatal(err)
	}
	// Each org's owners see their own part of the report.
	for o, want := range map[uuid.UUID][2]int{org: {5, 0}, beta: {0, 3}} {
		var renamed, accs int
		if err := pool.QueryRow(ctx, `SELECT jsonb_array_length(details->'report'->'renamed'), jsonb_array_length(details->'report'->'renamed_accounts')
			FROM audit_log WHERE action = 'accounts:migrated' AND org_id = $1`, o).Scan(&renamed, &accs); err != nil || [2]int{renamed, accs} != want {
			t.Errorf("audit row of org %v: renamed %d, renamed accounts %d, %v; want %v", o, renamed, accs, err, want)
		}
	}
	if n := count(t, pool, `SELECT count(*) FROM audit_log WHERE action = 'accounts:migrated'`); n != 2 {
		t.Errorf("audit rows = %d, want one per org after a second run", n)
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
