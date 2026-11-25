package accounts

import (
	"context"
	"fmt"
	"log/slog"
	"regexp"
	"strings"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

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
	st := store.OnTx(tx)
	p, err := st.PolicySnapshot(ctx)
	if err != nil {
		return err
	}
	s, err := st.AccountSnapshot(ctx)
	if err != nil {
		return err
	}
	report := map[string][]entry{"renamed": {}, "dropped_rules": {}, "duplicate_integration_kinds": {}, "dropped_limits": {}, "dropped_image_defaults": {}}

	bind := func(acc, user uuid.UUID, builtin *string, role *uuid.UUID) error {
		_, err := tx.Exec(ctx, `INSERT INTO account_bindings (account_id, user_id, builtin, role_id) VALUES ($1, $2, $3, $4) ON CONFLICT DO NOTHING`, acc, user, builtin, role)
		return err
	}
	builtin := func(s string) *string { return &s }
	implicitAdmin := map[[2]uuid.UUID]bool{}
	for _, m := range p.Memberships {
		if m.Role == "owner" || m.Role == "admin" {
			implicitAdmin[[2]uuid.UUID{m.OrgID, m.UserID}] = true
		} else if def, ok := s.Default(m.OrgID); ok {
			if err := bind(def, m.UserID, builtin("member"), nil); err != nil {
				return err
			}
		}
	}
	teamMembers := map[uuid.UUID][]uuid.UUID{}
	for _, tm := range p.TeamMembers {
		teamMembers[tm.TeamID] = append(teamMembers[tm.TeamID], tm.UserID)
		acc, ok := s.OfTeam(tm.TeamID)
		if !ok || implicitAdmin[[2]uuid.UUID{tm.OrgID, tm.UserID}] {
			continue
		}
		key := "member"
		if tm.Admin {
			key = "admin"
		}
		if err := bind(acc, tm.UserID, builtin(key), nil); err != nil {
			return err
		}
	}

	for _, role := range p.Roles {
		pos := 0
		for _, r := range role.Rules {
			nr, ok := RewriteRule(r, role.OrgID, s)
			if !ok {
				report["dropped_rules"] = append(report["dropped_rules"], entry{"role_id": role.ID, "role": role.Name, "effect": r.Effect, "object": r.Object, "action": r.Action})
				continue
			}
			if _, err := tx.Exec(ctx, `INSERT INTO policy_rules (role_id, position, effect, actions, resources) VALUES ($1, $2, $3, $4, $5)`,
				role.ID, pos, nr.Effect, nr.Actions, nr.Resources); err != nil {
				return err
			}
			pos++
		}
	}
	for _, b := range p.Bindings {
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
			for _, acc := range s.InOrg(b.OrgID) {
				if err := bind(acc, u, nil, &b.RoleID); err != nil {
					return err
				}
			}
		}
	}

	for _, org := range orgsOf(s) {
		def, ok := s.Default(org)
		if !ok {
			continue
		}
		var teams []uuid.UUID
		for _, a := range s.Accounts {
			if a.OrgID == org && a.TeamID != nil {
				teams = append(teams, a.ID)
			}
		}
		if len(teams) == 0 {
			continue
		}
		if _, err := tx.Exec(ctx, `INSERT INTO account_shares (owner_account_id, grantees, effect, actions, resources) VALUES ($1, $2, 'allow', $3, $4)`,
			def, teams, SharedFromDefault, []string{"obs:*:${account}:*"}); err != nil {
			return err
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
	if err := collect(ctx, tx, report, "duplicate_integration_kinds", `SELECT jsonb_build_object('account_id', account_id, 'kind', kind, 'ids', array_agg(id ORDER BY created_at, id))
		FROM integrations WHERE account_id IS NOT NULL GROUP BY account_id, kind HAVING count(*) > 1`); err != nil {
		return err
	}

	if _, err := tx.Exec(ctx, `INSERT INTO accounts_migration (report) VALUES ($1)`, report); err != nil {
		return err
	}
	if err := st.Audit(ctx, store.AuditEntry{ActorKind: store.ActorSystem, Action: store.ActionAccountsMigrated, Result: store.ResultAllowed,
		Details: map[string]any{"report": report}}); err != nil {
		return err
	}
	if err := tx.Commit(ctx); err != nil {
		return err
	}
	slog.Info("accounts migration", "report", report)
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
	rows, err := tx.Query(ctx, `SELECT t.id, t.account_id, t.name, CASE WHEN t.scope = 'org' THEN 'org' ELSE lower(split_part(coalesce(u.email, ''), '@', 1)) END FROM (
			SELECT t.*, row_number() OVER (PARTITION BY account_id, name ORDER BY (scope = 'org') = own, created_at, id) AS rn FROM (
				SELECT t.*, `+own+` AS own FROM `+table+` t WHERE account_id IS NOT NULL WINDOW w AS (PARTITION BY account_id, name)
			) t
		) t LEFT JOIN users u ON u.id = coalesce(t.user_id, t.created_by) WHERE rn > 1 ORDER BY t.created_at, t.id`)
	if err != nil {
		return err
	}
	type clash struct {
		id, account  uuid.UUID
		name, handle string
	}
	clashes, err := pgx.CollectRows(rows, func(r pgx.CollectableRow) (c clash, err error) {
		return c, r.Scan(&c.id, &c.account, &c.name, &c.handle)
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
		report["renamed"] = append(report["renamed"], entry{"table": table, "id": c.id, "account_id": c.account, "from": c.name, "to": name})
	}
	return nil
}
