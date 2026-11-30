package accounts

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"maps"
	"regexp"
	"slices"
	"strings"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/asterism-dev/observatory/internal/policy"
	"github.com/asterism-dev/observatory/internal/store"
)

type entry = map[string]any

// Materialize writes the account model's bindings, rules and shares from the old model; it runs once, marked by accounts_migration.
func Materialize(ctx context.Context, pool *pgxpool.Pool) error {
	tx, err := pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	// A second hub starting at the same time waits here and then sees the marker.
	if _, err := tx.Exec(ctx, `LOCK TABLE accounts_migration IN EXCLUSIVE MODE`); err != nil {
		return err
	}
	var done bool
	if err := tx.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM accounts_migration)`).Scan(&done); err != nil || done {
		return err
	}
	// A database migrated past 00039 without this hook has no old model left to materialize.
	var dropped bool
	if err := tx.QueryRow(ctx, `SELECT to_regclass('teams') IS NULL`).Scan(&dropped); err != nil {
		return err
	}
	if dropped {
		if _, err := tx.Exec(ctx, `INSERT INTO accounts_migration (report) VALUES ('{}')`); err != nil {
			return err
		}
		return tx.Commit(ctx)
	}
	m, err := readOldModel(ctx, tx)
	if err != nil {
		return err
	}
	before, err := readVMInputs(ctx, tx)
	if err != nil {
		return err
	}
	report := map[string][]entry{"renamed": {}, "renamed_accounts": {}, "changed_vms": {}, "dropped_rules": {}, "duplicate_integration_kinds": {}, "dropped_limits": {}, "dropped_image_defaults": {}}
	if err := collect(ctx, tx, report, "renamed_accounts", `SELECT jsonb_build_object('org_id', a.org_id, 'account_id', a.id, 'from', t.name, 'to', a.name)
		FROM accounts a JOIN teams t ON t.id = a.team_id WHERE a.name <> t.name ORDER BY t.created_at, t.id`); err != nil {
		return err
	}

	bind := func(acc, user uuid.UUID, builtin *string, role *uuid.UUID) error {
		_, err := tx.Exec(ctx, `INSERT INTO account_bindings (account_id, user_id, builtin, role_id) VALUES ($1, $2, $3, $4) ON CONFLICT DO NOTHING`, acc, user, builtin, role)
		return err
	}
	builtin := func(s string) *string { return &s }
	implicitAdmin := map[[2]uuid.UUID]bool{}
	for _, ms := range m.memberships {
		if ms.Role == "owner" || ms.Role == "admin" {
			implicitAdmin[[2]uuid.UUID{ms.Org, ms.User}] = true
		} else if def, ok := m.defaultOf(ms.Org); ok {
			if err := bind(def, ms.User, builtin("member"), nil); err != nil {
				return err
			}
		}
	}
	teamMembers := map[uuid.UUID][]uuid.UUID{}
	for _, tm := range m.teamMembers {
		teamMembers[tm.Team] = append(teamMembers[tm.Team], tm.User)
		acc, ok := m.ofTeam(tm.Team)
		if !ok || implicitAdmin[[2]uuid.UUID{tm.Org, tm.User}] {
			continue
		}
		key := "member"
		if tm.Admin {
			key = "admin"
		}
		if err := bind(acc, tm.User, builtin(key), nil); err != nil {
			return err
		}
	}

	pos := map[uuid.UUID]int{}
	for _, r := range m.rules {
		nr, ok := rewriteRule(r.oldRule, r.Org, m)
		if !ok {
			report["dropped_rules"] = append(report["dropped_rules"], entry{"org_id": r.Org.String(), "role_id": r.Role, "role": r.Name, "effect": r.Effect, "object": r.Object, "action": r.Action})
			continue
		}
		if _, err := tx.Exec(ctx, `INSERT INTO policy_rules (role_id, position, effect, actions, resources) VALUES ($1, $2, $3, $4, $5)`,
			r.Role, pos[r.Role], nr.Effect, nr.Actions, nr.Resources); err != nil {
			return err
		}
		pos[r.Role]++
	}
	for _, b := range m.bindings {
		kindOf, id, _ := strings.Cut(b.Subject, ":")
		subject, err := uuid.Parse(id)
		if err != nil {
			continue
		}
		var users []uuid.UUID
		switch kindOf {
		case "user":
			users = []uuid.UUID{subject}
		case "team":
			users = teamMembers[subject]
		}
		for _, u := range users {
			for _, acc := range m.inOrg(b.Org) {
				if err := bind(acc, u, nil, &b.Role); err != nil {
					return err
				}
			}
		}
	}

	for _, org := range m.orgs() {
		def, ok := m.defaultOf(org)
		if !ok {
			continue
		}
		teams := m.teamAccounts(org)
		if len(teams) == 0 {
			continue
		}
		// Each action reaches only what team VMs used from the org before, listed by id.
		for _, s := range []struct{ action, typ, ids string }{
			{"compute:node:use", "node", `SELECT id FROM nodes WHERE account_id = $1`},
			{"compute:network:use", "network", `SELECT id FROM networks WHERE account_id = $1`},
			// Formerly private images stay private unless a team VM runs on one, so its next pull still works.
			{"images:image:use", "image", `SELECT id FROM images i WHERE account_id = $1 AND (scope = 'org' OR EXISTS (SELECT 1 FROM vms v WHERE v.image_id = i.id AND v.team_id IS NOT NULL))`},
			{"secrets:env:use", "env", `SELECT id FROM env_vars WHERE account_id = $1 AND scope = 'org'`},
			{"integrations:integration:use", "integration", `SELECT id FROM integrations WHERE account_id = $1 AND scope = 'org'`},
		} {
			service, _, _ := strings.Cut(s.action, ":")
			if _, err := tx.Exec(ctx, `INSERT INTO account_shares (owner_account_id, grantees, effect, actions, resources)
				SELECT $1, $2, 'allow', ARRAY[$3::text], array_agg(format('obs:%s:%s:%s/%s', $4::text, $1::uuid, $5::text, id) ORDER BY id)
				FROM (`+s.ids+`) r HAVING count(*) > 0`, def, teams, s.action, service, s.typ); err != nil {
				return err
			}
		}
	}

	if _, err := tx.Exec(ctx, `UPDATE integrations SET tags = tags || jsonb_build_object('obs:owner', user_id::text) WHERE scope = 'user' AND kind IN ('claude', 'gcloud')`); err != nil {
		return err
	}
	if err := collect(ctx, tx, report, "dropped_limits", `DELETE FROM limits WHERE scope LIKE 'user:%' RETURNING jsonb_build_object('org_id', org_id, 'scope', scope)`); err != nil {
		return err
	}
	if _, err := tx.Exec(ctx, `UPDATE limits SET account_id = account_for(org_id, substr(scope, 6)::uuid, false) WHERE scope LIKE 'team:%'`); err != nil {
		return err
	}
	if _, err := tx.Exec(ctx, `UPDATE image_defaults SET account_id = account_for(org_id, team_id, false)`); err != nil {
		return err
	}
	// ponytail: without an org default the remaining defaults have no creation time, so the lowest team/user id wins.
	if err := collect(ctx, tx, report, "dropped_image_defaults", `DELETE FROM image_defaults d USING (
			SELECT ctid, row_number() OVER (PARTITION BY account_id ORDER BY scope <> 'org', team_id, user_id) AS rn FROM image_defaults WHERE account_id IS NOT NULL
		) r WHERE d.ctid = r.ctid AND r.rn > 1
		RETURNING jsonb_build_object('org_id', d.org_id, 'scope', d.scope, 'team_id', d.team_id, 'user_id', d.user_id, 'image_id', d.image_id)`); err != nil {
		return err
	}
	for _, table := range []string{"env_vars", "images", "dashboards"} {
		if err := renameClashes(ctx, tx, table, report); err != nil {
			return err
		}
	}
	if err := collect(ctx, tx, report, "duplicate_integration_kinds", `SELECT jsonb_build_object('org_id', org_id, 'account_id', account_id, 'kind', kind, 'ids', array_agg(id ORDER BY created_at, id))
		FROM integrations WHERE account_id IS NOT NULL GROUP BY org_id, account_id, kind HAVING count(*) > 1`); err != nil {
		return err
	}
	after, err := readVMInputs(ctx, tx)
	if err != nil {
		return err
	}
	report["changed_vms"] = changedVMs(before, after)

	if _, err := tx.Exec(ctx, `INSERT INTO accounts_migration (report) VALUES ($1)`, report); err != nil {
		return err
	}
	for _, org := range m.orgs() {
		own := map[string][]entry{}
		for key, entries := range report {
			own[key] = []entry{}
			for _, e := range entries {
				if e["org_id"] == org.String() {
					own[key] = append(own[key], e)
				}
			}
		}
		if err := store.OnTx(tx).Audit(ctx, store.AuditEntry{ActorKind: store.ActorSystem, OrgID: &org, Action: store.ActionAccountsMigrated, Result: store.ResultAllowed,
			Details: map[string]any{"report": own}}); err != nil {
			return err
		}
	}
	logged, err := json.Marshal(report)
	if err != nil {
		return err
	}
	if err := tx.Commit(ctx); err != nil {
		return err
	}
	slog.Info("accounts migration", "report", string(logged))
	return nil
}

// collect appends every row of sql, a single jsonb object column, to report[key].
func collect(ctx context.Context, tx pgx.Tx, report map[string][]entry, key, sql string) error {
	rows, err := tx.Query(ctx, sql)
	if err != nil {
		return err
	}
	entries, err := pgx.CollectRows(rows, pgx.RowTo[entry])
	report[key] = append(report[key], entries...)
	return err
}

var (
	envNameUnsafe   = regexp.MustCompile(`[^A-Z0-9_]`)
	imageNameUnsafe = regexp.MustCompile(`[^a-z0-9-]`)
)

// renameClashes keeps a name used twice in one account on the org item, else the oldest, except env one user shadows (their VMs see it today); others get a handle.
func renameClashes(ctx context.Context, tx pgx.Tx, table string, report map[string][]entry) error {
	own := "false"
	if table == "env_vars" {
		own = "bool_or(scope = 'org') OVER w AND min(user_id::text) OVER w = max(user_id::text) OVER w"
	}
	rows, err := tx.Query(ctx, `SELECT t.id, t.account_id, coalesce(t.org_id::text, ''), t.name, CASE WHEN t.scope = 'org' THEN 'org' ELSE lower(split_part(coalesce(u.email, ''), '@', 1)) END FROM (
			SELECT t.*, row_number() OVER (PARTITION BY account_id, name ORDER BY (scope = 'org') = own, created_at, id) AS rn FROM (
				SELECT t.*, `+own+` AS own FROM `+table+` t WHERE account_id IS NOT NULL WINDOW w AS (PARTITION BY account_id, name)
			) t
		) t LEFT JOIN users u ON u.id = coalesce(t.user_id, t.created_by) WHERE rn > 1 ORDER BY t.created_at, t.id`)
	if err != nil {
		return err
	}
	type clash struct {
		id, account       uuid.UUID
		org, name, handle string
	}
	clashes, err := pgx.CollectRows(rows, func(r pgx.CollectableRow) (c clash, err error) {
		return c, r.Scan(&c.id, &c.account, &c.org, &c.name, &c.handle)
	})
	if err != nil {
		return err
	}
	for _, c := range clashes {
		sep, handle, short := "-", c.handle, c.id.String()[:4]
		switch table {
		case "env_vars":
			// Env names must stay valid variable names.
			sep, handle, short = "_", envNameUnsafe.ReplaceAllString(strings.ToUpper(handle), "_"), strings.ToUpper(short)
		case "images":
			// Image names follow the VM name rule (api vmNamePattern): [a-z0-9-], at most 63 characters, no dash at either end.
			handle = strings.Trim(imageNameUnsafe.ReplaceAllString(handle[:min(len(handle), 40)], "-"), "-")
		}
		fit := func(suffix string) string {
			base := c.name
			if table == "images" && len(base)+len(suffix) > 63 {
				base = strings.TrimRight(base[:max(0, 63-len(suffix))], "-")
			}
			return base + suffix
		}
		suffix := sep + handle
		if handle == "" {
			suffix = sep + short
		}
		name := fit(suffix)
		var taken bool
		if err := tx.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM `+table+` WHERE account_id = $1 AND name = $2)`, c.account, name).Scan(&taken); err != nil {
			return err
		}
		if taken && handle != "" {
			name = fit(suffix + sep + short)
		}
		if _, err := tx.Exec(ctx, `UPDATE `+table+` SET name = $2 WHERE id = $1`, c.id, name); err != nil {
			return fmt.Errorf("rename %s %s: %w", table, c.id, err)
		}
		report["renamed"] = append(report["renamed"], entry{"org_id": c.org, "table": table, "id": c.id, "account_id": c.account, "from": c.name, "to": name})
	}
	return nil
}

type oldRule struct{ Effect, Object, Action string }

type (
	oldAccount struct {
		ID, Org uuid.UUID
		Team    *uuid.UUID
		Name    string
	}
	oldMembership struct {
		Org, User uuid.UUID
		Role      string
	}
	oldTeamMember struct {
		Org, Team, User uuid.UUID
		Admin           bool
	}
	oldRoleRule struct {
		Role, Org uuid.UUID
		Name      string
		oldRule
	}
	oldBinding struct {
		Org     uuid.UUID
		Subject string
		Role    uuid.UUID
	}
)

// oldModel is the org/team permission model as it stood at schema version 34.
type oldModel struct {
	accounts    []oldAccount
	memberships []oldMembership
	teamMembers []oldTeamMember
	rules       []oldRoleRule
	bindings    []oldBinding
}

func readAll[T any](ctx context.Context, tx pgx.Tx, sql string) ([]T, error) {
	rows, err := tx.Query(ctx, sql)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowToStructByPos[T])
}

func readOldModel(ctx context.Context, tx pgx.Tx) (m oldModel, err error) {
	if m.accounts, err = readAll[oldAccount](ctx, tx, `SELECT id, org_id, team_id, name FROM accounts WHERE NOT platform`); err != nil {
		return
	}
	if m.memberships, err = readAll[oldMembership](ctx, tx, `SELECT org_id, user_id, role FROM memberships`); err != nil {
		return
	}
	if m.teamMembers, err = readAll[oldTeamMember](ctx, tx, `SELECT t.org_id, tm.Team_id, tm.User_id, tm.Admin FROM team_members tm JOIN teams t ON t.id = tm.Team_id`); err != nil {
		return
	}
	if m.rules, err = readAll[oldRoleRule](ctx, tx, `SELECT r.id, r.org_id, r.name, rr.effect, rr.object, rr.action
		FROM role_rules rr JOIN roles r ON r.id = rr.role_id ORDER BY r.id, rr.position`); err != nil {
		return
	}
	m.bindings, err = readAll[oldBinding](ctx, tx, `SELECT org_id, subject, role_id FROM role_bindings`)
	return
}

func (m oldModel) defaultOf(org uuid.UUID) (uuid.UUID, bool) {
	for _, a := range m.accounts {
		if a.Org == org && a.Team == nil && a.Name == "default" {
			return a.ID, true
		}
	}
	return uuid.Nil, false
}

func (m oldModel) ofTeam(team uuid.UUID) (uuid.UUID, bool) {
	for _, a := range m.accounts {
		if a.Team != nil && *a.Team == team {
			return a.ID, true
		}
	}
	return uuid.Nil, false
}

func (m oldModel) inOrg(org uuid.UUID) []uuid.UUID {
	var ids []uuid.UUID
	for _, a := range m.accounts {
		if a.Org == org {
			ids = append(ids, a.ID)
		}
	}
	return ids
}

func (m oldModel) teamAccounts(org uuid.UUID) []uuid.UUID {
	var ids []uuid.UUID
	for _, a := range m.accounts {
		if a.Org == org && a.Team != nil {
			ids = append(ids, a.ID)
		}
	}
	return ids
}

func (m oldModel) orgs() []uuid.UUID {
	seen := map[uuid.UUID]bool{}
	var out []uuid.UUID
	for _, a := range m.accounts {
		if !seen[a.Org] {
			seen[a.Org] = true
			out = append(out, a.Org)
		}
	}
	return out
}

type kind struct{ service, typ string }

// objectMap maps an old object prefix to the resource type it becomes; scope says how the account is found.
var objectMap = map[string]struct {
	kind
	scope string // "org" (default account), "team" (the team's account) or "user" (default account)
}{
	"org/vms":               {kind{"compute", "vm"}, "org"},
	"org/team-vms":          {kind{"compute", "vm"}, "team"},
	"org/disks":             {kind{"compute", "disk"}, "org"},
	"org/team-disks":        {kind{"compute", "disk"}, "team"},
	"org/nodes":             {kind{"compute", "node"}, "org"},
	"org/networks":          {kind{"compute", "network"}, "org"},
	"org/env":               {kind{"secrets", "env"}, "org"},
	"org/team-env":          {kind{"secrets", "env"}, "team"},
	"org/user-env":          {kind{"secrets", "env"}, "user"},
	"org/integrations":      {kind{"integrations", "integration"}, "org"},
	"org/team-integrations": {kind{"integrations", "integration"}, "team"},
	"org/user-integrations": {kind{"integrations", "integration"}, "user"},
	"org/images":            {kind{"images", "image"}, "org"},
	"org/team-images":       {kind{"images", "image"}, "team"},
	"org/user-images":       {kind{"images", "image"}, "user"},
	"org/dashboards":        {kind{"telemetry", "dashboard"}, "org"},
	"org/team-dashboards":   {kind{"telemetry", "dashboard"}, "team"},
	"org/user-dashboards":   {kind{"telemetry", "dashboard"}, "user"},
	"org/logs":              {kind{"telemetry", "logs"}, "org"},
	"org/settings":          {kind{"telemetry", "token"}, "org"},
}

// actionMap maps an old action prefix to its new service and type; prefixes absent here stay org-level.
var actionMap = map[string]kind{
	"vm": {"compute", "vm"}, "disk": {"compute", "disk"}, "node": {"compute", "node"}, "network": {"compute", "network"},
	"env": {"secrets", "env"}, "integration": {"integrations", "integration"}, "image": {"images", "image"},
	"dashboard": {"telemetry", "dashboard"}, "logs": {"telemetry", "logs"},
}

// newAction maps an old action ("vm:power", "vm:*", "*") to new action patterns; false for org-level actions.
func newAction(act string) ([]string, kind, bool) {
	if act == "*" {
		out := make([]string, len(policy.Services))
		for i, s := range policy.Services {
			out[i] = s + ":*"
		}
		return out, kind{}, true
	}
	if act == "telemetry:token" {
		return []string{"telemetry:token:create"}, kind{"telemetry", "token"}, true
	}
	prefix, verb, _ := strings.Cut(act, ":")
	k, ok := actionMap[prefix]
	if !ok {
		return nil, kind{}, false
	}
	action := k.service + ":" + k.typ + ":"
	// The old list verb was the only right to see items; the new list routes show only what the caller may read.
	if verb == "list" {
		return []string{action + "read", action + "list"}, k, true
	}
	return []string{action + verb}, k, true
}

// rewriteRule turns one old rule of org into a new rule; ${account} stands for the account the role is bound in.
func rewriteRule(r oldRule, org uuid.UUID, m oldModel) (policy.Rule, bool) {
	actions, k, ok := newAction(r.Action)
	if !ok {
		return policy.Rule{}, false
	}
	effect := policy.Allow
	if r.Effect == string(policy.Deny) {
		effect = policy.Deny
	}
	if r.Object == "org/*" {
		svc, typ := "*", "*"
		if k.service != "" {
			svc, typ = k.service, k.typ+"/*"
		}
		return policy.Rule{Effect: effect, Actions: actions, Resources: []string{"obs:" + svc + ":${account}:" + typ}}, true
	}
	prefix, rest := r.Object, ""
	if i := strings.LastIndex(r.Object, "/"); i > len("org") {
		if _, known := objectMap[r.Object[:i]]; known {
			prefix, rest = r.Object[:i], r.Object[i+1:]
		}
	}
	o, ok := objectMap[strings.TrimSuffix(prefix, "*")]
	if !ok || k.service != "" && k != o.kind {
		return policy.Rule{}, false
	}
	// A scope maps to the accounts that hold it, so a rule never reaches resources its old scope did not.
	var accounts []string
	id := "*"
	switch {
	case o.scope == "org" && rest == "*":
		accounts = []string{"${account}"}
	case o.scope == "org" && rest != "":
		accounts, id = []string{"${account}"}, rest
	case o.scope == "team" && rest == "*":
		for _, a := range m.teamAccounts(org) {
			accounts = append(accounts, a.String())
		}
	case o.scope == "team":
		team, err := uuid.Parse(rest)
		if acc, found := m.ofTeam(team); err == nil && found {
			accounts = []string{acc.String()}
		}
	default:
		if acc, found := m.defaultOf(org); found {
			accounts = []string{acc.String()}
		}
	}
	if len(accounts) == 0 {
		return policy.Rule{}, false
	}
	resources := make([]string, len(accounts))
	for i, acc := range accounts {
		resources[i] = "obs:" + o.service + ":" + acc + ":" + o.typ + "/" + id
	}
	return policy.Rule{Effect: effect, Actions: actions, Resources: resources}, true
}

// SharedFromDefault is the share every new account gets from default.
var SharedFromDefault = []string{"compute:node:use", "compute:network:use", "images:image:use", "secrets:env:use", "integrations:integration:use"}

type (
	// vmSource is a variable (Name) or an integration (Name = kind); Owner is its team or user, uuid.Nil for the org.
	vmSource struct {
		ID, Org  uuid.UUID
		Account  *uuid.UUID
		Scope    string
		Owner    uuid.UUID
		Name     string
		OwnerTag string
	}
	vmOwner struct {
		ID, Org   uuid.UUID
		Account   *uuid.UUID
		Scope     string
		Owner     uuid.UUID
		CreatedBy *uuid.UUID
		Name      string
	}
	vmInputs struct {
		vms       []vmOwner
		env, ints []vmSource
	}
)

func readVMInputs(ctx context.Context, tx pgx.Tx) (in vmInputs, err error) {
	if in.vms, err = readAll[vmOwner](ctx, tx, `SELECT id, org_id, account_id, CASE WHEN team_id IS NULL THEN 'user' ELSE 'team' END, coalesce(team_id, user_id), created_by, name
		FROM vms WHERE kind = 'vm' ORDER BY org_id, name`); err != nil {
		return
	}
	const owner = `coalesce(team_id, user_id, '00000000-0000-0000-0000-000000000000'::uuid)`
	if in.env, err = readAll[vmSource](ctx, tx, `SELECT id, org_id, account_id, scope, `+owner+`, name, '' FROM env_vars ORDER BY created_at, id`); err != nil {
		return
	}
	in.ints, err = readAll[vmSource](ctx, tx, `SELECT id, org_id, account_id, scope, `+owner+`, kind, coalesce(tags->>'obs:owner', '') FROM integrations ORDER BY created_at, id`)
	return
}

// changedVMs compares, per VM, the old resolution (own scope over org scope) with the new one (own account, then what default shares).
func changedVMs(before, after vmInputs) []entry {
	shared := map[uuid.UUID]bool{}
	for _, src := range slices.Concat(before.env, before.ints) {
		if src.Scope == "org" {
			shared[src.ID] = true
		}
	}
	out := []entry{}
	for _, v := range before.vms {
		e := entry{}
		if d := diffSources(oldSources(before.env, v), newSources(after.env, v, shared)); len(d) > 0 {
			e["env"] = d
		}
		if d := diffSources(oldSources(before.ints, v), newSources(after.ints, v, shared)); len(d) > 0 {
			e["integrations"] = d
		}
		if len(e) > 0 {
			e["org_id"], e["vm_id"], e["vm"], e["account_id"] = v.Org.String(), v.ID, v.Name, v.Account
			out = append(out, e)
		}
	}
	return out
}

// oldSources mirrors the old ResolveVMEnv/ResolveVMIntegrations: the VM owner's own scope beats the org scope.
func oldSources(srcs []vmSource, v vmOwner) map[string]uuid.UUID {
	out, own := map[string]uuid.UUID{}, map[string]bool{}
	for _, s := range srcs {
		mine := s.Scope == v.Scope && s.Owner == v.Owner
		if s.Org != v.Org || !mine && s.Scope != "org" || own[s.Name] {
			continue
		}
		if _, taken := out[s.Name]; taken && !mine {
			continue
		}
		out[s.Name], own[s.Name] = s.ID, mine
	}
	return out
}

// newSources mirrors the new resolution: all of the own account first, then the creator's own subscription; other accounts only through the share.
func newSources(srcs []vmSource, v vmOwner, shared map[uuid.UUID]bool) map[string]uuid.UUID {
	out, rank := map[string]uuid.UUID{}, map[string][2]bool{}
	if v.Account == nil {
		return out
	}
	for _, s := range srcs {
		foreign := s.Account == nil || *s.Account != *v.Account
		mine := v.CreatedBy != nil && s.OwnerTag == v.CreatedBy.String()
		if s.Org != v.Org || foreign && (v.CreatedBy == nil || !shared[s.ID]) || s.OwnerTag != "" && !mine {
			continue
		}
		r := [2]bool{foreign, !mine}
		if w, ok := rank[s.Name]; ok && !(!r[0] && w[0] || r[0] == w[0] && !r[1] && w[1]) {
			continue
		}
		out[s.Name], rank[s.Name] = s.ID, r
	}
	return out
}

// diffSources lists names a VM gains, loses, or now resolves from another row; never values.
func diffSources(old, cur map[string]uuid.UUID) entry {
	d := entry{}
	add := func(key, name string) {
		names, _ := d[key].([]string)
		d[key] = append(names, name)
	}
	for _, name := range slices.Sorted(maps.Keys(cur)) {
		if id, ok := old[name]; !ok {
			add("added", name)
		} else if id != cur[name] {
			add("changed", name)
		}
	}
	for _, name := range slices.Sorted(maps.Keys(old)) {
		if _, ok := cur[name]; !ok {
			add("removed", name)
		}
	}
	return d
}
