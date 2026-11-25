package store

import (
	"context"
	"encoding/json"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/asterism-dev/observatory/internal/policy"
)

type MemberRole struct {
	OrgID, UserID uuid.UUID
	Role          string
}

type AccountBinding struct {
	AccountID, UserID uuid.UUID
	Builtin           string
	RoleID            *uuid.UUID
}

// PolicyRole is a custom role; Parents holds built-in keys or role ids.
type PolicyRole struct {
	ID, OrgID uuid.UUID
	Name      string
	Rules     []policy.Rule
	Parents   []string
}

// IAMSnapshot is everything iam derives rights from.
type IAMSnapshot struct {
	Accounts []Account
	Members  []MemberRole
	Bindings []AccountBinding
	Roles    []PolicyRole
	Shares   []policy.Share
	Emails   map[uuid.UUID]string
}

func (s *Store) IAMSnapshot(ctx context.Context) (IAMSnapshot, error) {
	pool, ok := s.q.(*pgxpool.Pool)
	if !ok {
		return readIAM(ctx, s.q)
	}
	tx, err := pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly})
	if err != nil {
		return IAMSnapshot{}, err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	return readIAM(ctx, tx)
}

func collect[T any](ctx context.Context, q querier, sql string, scan func(pgx.Rows) (T, error)) ([]T, error) {
	rows, err := q.Query(ctx, sql)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []T
	for rows.Next() {
		v, err := scan(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, v)
	}
	return out, rows.Err()
}

func readIAM(ctx context.Context, q querier) (IAMSnapshot, error) {
	var snap IAMSnapshot
	accs, err := readAccounts(ctx, q)
	if err != nil {
		return snap, err
	}
	snap.Accounts = accs.Accounts

	if snap.Members, err = collect(ctx, q, `SELECT org_id, user_id, role FROM memberships`, func(r pgx.Rows) (m MemberRole, err error) {
		err = r.Scan(&m.OrgID, &m.UserID, &m.Role)
		return
	}); err != nil {
		return snap, err
	}

	if snap.Bindings, err = collect(ctx, q, `SELECT account_id, user_id, coalesce(builtin, ''), role_id FROM account_bindings`, func(r pgx.Rows) (b AccountBinding, err error) {
		err = r.Scan(&b.AccountID, &b.UserID, &b.Builtin, &b.RoleID)
		return
	}); err != nil {
		return snap, err
	}

	if snap.Roles, err = collect(ctx, q, `SELECT id, org_id, name FROM roles ORDER BY name, id`, func(r pgx.Rows) (p PolicyRole, err error) {
		err = r.Scan(&p.ID, &p.OrgID, &p.Name)
		return
	}); err != nil {
		return snap, err
	}
	byID := make(map[uuid.UUID]*PolicyRole, len(snap.Roles))
	for i := range snap.Roles {
		byID[snap.Roles[i].ID] = &snap.Roles[i]
	}

	type ruleRow struct {
		role uuid.UUID
		rule policy.Rule
	}
	rules, err := collect(ctx, q, `SELECT role_id, effect, actions, resources, conditions FROM policy_rules ORDER BY role_id, position`, func(r pgx.Rows) (rr ruleRow, err error) {
		var cond []byte
		if err = r.Scan(&rr.role, &rr.rule.Effect, &rr.rule.Actions, &rr.rule.Resources, &cond); err == nil {
			err = json.Unmarshal(cond, &rr.rule.Conditions)
		}
		return
	})
	if err != nil {
		return snap, err
	}
	for _, rr := range rules {
		if p := byID[rr.role]; p != nil {
			p.Rules = append(p.Rules, rr.rule)
		}
	}

	type parentRow struct {
		role   uuid.UUID
		parent string
	}
	parents, err := collect(ctx, q, `SELECT role_id, coalesce(parent_builtin, parent_role::text) FROM role_parents ORDER BY role_id, 2`, func(r pgx.Rows) (pr parentRow, err error) {
		err = r.Scan(&pr.role, &pr.parent)
		return
	})
	if err != nil {
		return snap, err
	}
	for _, pr := range parents {
		if p := byID[pr.role]; p != nil {
			p.Parents = append(p.Parents, pr.parent)
		}
	}

	if snap.Shares, err = collect(ctx, q, `SELECT owner_account_id, grantees, effect, actions, resources, conditions FROM account_shares ORDER BY created_at, id`, func(r pgx.Rows) (sh policy.Share, err error) {
		var cond []byte
		if err = r.Scan(&sh.Owner, &sh.Grantees, &sh.Rule.Effect, &sh.Rule.Actions, &sh.Rule.Resources, &cond); err == nil {
			err = json.Unmarshal(cond, &sh.Rule.Conditions)
		}
		return
	}); err != nil {
		return snap, err
	}

	snap.Emails = map[uuid.UUID]string{}
	emails, err := collect(ctx, q, `SELECT id, email FROM users WHERE id IN (SELECT user_id FROM memberships UNION SELECT user_id FROM account_bindings)`, func(r pgx.Rows) (e [2]string, err error) {
		var id uuid.UUID
		if err = r.Scan(&id, &e[1]); err == nil {
			e[0] = id.String()
		}
		return
	})
	if err != nil {
		return snap, err
	}
	for _, e := range emails {
		snap.Emails[uuid.MustParse(e[0])] = e[1]
	}
	return snap, nil
}
