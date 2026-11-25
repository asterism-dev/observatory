package store

import (
	"context"
	"encoding/json"
	"time"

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
	ID, AccountID, UserID uuid.UUID
	Builtin               string
	RoleID                *uuid.UUID
	CreatedAt             time.Time
}

// PolicyRole is a custom role; Parents holds built-in keys or role ids.
type PolicyRole struct {
	ID, OrgID         uuid.UUID
	Name, Description string
	Rules             []policy.Rule
	Parents           []string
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

func collect[T any](ctx context.Context, q querier, sql string, scan pgx.RowToFunc[T]) ([]T, error) {
	rows, err := q.Query(ctx, sql)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, scan)
}

func readIAM(ctx context.Context, q querier) (IAMSnapshot, error) {
	var snap IAMSnapshot
	var err error
	if snap.Accounts, err = listAccounts(ctx, q); err != nil {
		return snap, err
	}

	if snap.Members, err = collect(ctx, q, `SELECT org_id, user_id, role FROM memberships`, func(r pgx.CollectableRow) (m MemberRole, err error) {
		err = r.Scan(&m.OrgID, &m.UserID, &m.Role)
		return
	}); err != nil {
		return snap, err
	}

	if snap.Bindings, err = collect(ctx, q, `SELECT `+accountBindingColumns+` FROM account_bindings`, func(r pgx.CollectableRow) (AccountBinding, error) { return scanBinding(r) }); err != nil {
		return snap, err
	}

	if snap.Roles, err = readPolicyRoles(ctx, q, nil); err != nil {
		return snap, err
	}

	if snap.Shares, err = collect(ctx, q, `SELECT owner_account_id, grantees, effect, actions, resources, conditions FROM account_shares ORDER BY created_at, id`, func(r pgx.CollectableRow) (sh policy.Share, err error) {
		var cond []byte
		if err = r.Scan(&sh.Owner, &sh.Grantees, &sh.Rule.Effect, &sh.Rule.Actions, &sh.Rule.Resources, &cond); err == nil {
			err = json.Unmarshal(cond, &sh.Rule.Conditions)
		}
		return
	}); err != nil {
		return snap, err
	}

	snap.Emails = map[uuid.UUID]string{}
	type emailRow struct {
		id    uuid.UUID
		email string
	}
	emails, err := collect(ctx, q, `SELECT id, email FROM users WHERE id IN (SELECT user_id FROM memberships UNION SELECT user_id FROM account_bindings)`, func(r pgx.CollectableRow) (e emailRow, err error) {
		err = r.Scan(&e.id, &e.email)
		return
	})
	if err != nil {
		return snap, err
	}
	for _, e := range emails {
		snap.Emails[e.id] = e.email
	}
	return snap, nil
}
