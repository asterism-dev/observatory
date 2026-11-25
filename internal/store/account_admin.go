package store

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/asterism-dev/observatory/internal/policy"
)

var (
	ErrDefaultAccount = errors.New("the default account cannot be renamed or deleted")
	ErrAccountInUse   = errors.New("the account still owns resources")
	errGrantees       = fmt.Errorf("%w: grantees must be other accounts of the same org", ErrInvalid)
)

// OrgAccounts lists the accounts of org by name.
func (s *Store) OrgAccounts(ctx context.Context, org uuid.UUID) ([]Account, error) {
	rows, err := s.q.Query(ctx, "SELECT id, org_id, team_id, name, platform FROM accounts WHERE org_id = $1 ORDER BY name, id", org)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(r pgx.CollectableRow) (a Account, err error) {
		err = r.Scan(&a.ID, &a.OrgID, &a.TeamID, &a.Name, &a.Platform)
		return
	})
}

// CreateAccount adds an account to org; shared are the actions the org's default account shares with it on its own resources.
func (s *Store) CreateAccount(ctx context.Context, org uuid.UUID, name string, shared []string) (Account, error) {
	a := Account{OrgID: org, Name: name}
	err := s.InTx(ctx, func(tx *Store) error {
		err := tx.q.QueryRow(ctx, "INSERT INTO accounts (org_id, name) VALUES ($1, $2) RETURNING id", org, name).Scan(&a.ID)
		if isUniqueViolation(err) {
			return ErrConflict
		} else if err != nil || len(shared) == 0 {
			return err
		}
		_, err = tx.q.Exec(ctx, `INSERT INTO account_shares (owner_account_id, grantees, effect, actions, resources)
			SELECT id, ARRAY[$2::uuid], 'allow', $3, $4 FROM accounts WHERE org_id = $1 AND team_id IS NULL AND name = 'default'`,
			org, a.ID, shared, []string{"obs:*:${account}:*"})
		return err
	})
	if err != nil {
		return Account{}, err
	}
	return a, nil
}

// lockAccount row-locks a non-default account of org, so resources can't be added to it before commit.
func (s *Store) lockAccount(ctx context.Context, org, id uuid.UUID) error {
	var name string
	err := s.q.QueryRow(ctx, "SELECT name FROM accounts WHERE org_id = $1 AND id = $2 FOR UPDATE", org, id).Scan(&name)
	switch {
	case errors.Is(err, pgx.ErrNoRows):
		return ErrNotFound
	case err != nil:
		return err
	case name == "default":
		return ErrDefaultAccount
	}
	return nil
}

func (s *Store) RenameAccount(ctx context.Context, org, id uuid.UUID, name string) error {
	return s.InTx(ctx, func(tx *Store) error {
		if err := tx.lockAccount(ctx, org, id); err != nil {
			return err
		}
		_, err := tx.q.Exec(ctx, "UPDATE accounts SET name = $2 WHERE id = $1", id, name)
		if isUniqueViolation(err) {
			return ErrConflict
		}
		return err
	})
}

// DeleteAccount removes an empty account with its bindings, limits and shares, and drops it as a share grantee.
func (s *Store) DeleteAccount(ctx context.Context, org, id uuid.UUID) error {
	return s.InTx(ctx, func(tx *Store) error {
		if err := tx.lockAccount(ctx, org, id); err != nil {
			return err
		}
		var used bool
		if err := tx.q.QueryRow(ctx, `SELECT
				EXISTS (SELECT 1 FROM vms WHERE account_id = $1) OR EXISTS (SELECT 1 FROM disks WHERE account_id = $1 AND deleted_at IS NULL)
				OR EXISTS (SELECT 1 FROM images WHERE account_id = $1) OR EXISTS (SELECT 1 FROM env_vars WHERE account_id = $1)
				OR EXISTS (SELECT 1 FROM integrations WHERE account_id = $1) OR EXISTS (SELECT 1 FROM dashboards WHERE account_id = $1)
				OR EXISTS (SELECT 1 FROM networks WHERE account_id = $1) OR EXISTS (SELECT 1 FROM nodes WHERE account_id = $1)
				OR EXISTS (SELECT 1 FROM telemetry_tokens WHERE account_id = $1 AND revoked_at IS NULL)`, id).Scan(&used); err != nil {
			return err
		}
		if used {
			return ErrAccountInUse
		}
		if _, err := tx.q.Exec(ctx, "UPDATE account_shares SET grantees = array_remove(grantees, $1) WHERE $1 = ANY(grantees)", id); err != nil {
			return err
		}
		if _, err := tx.q.Exec(ctx, "DELETE FROM account_shares WHERE grantees = '{}'"); err != nil {
			return err
		}
		_, err := tx.q.Exec(ctx, "DELETE FROM accounts WHERE id = $1", id)
		return err
	})
}

const accountBindingColumns = "id, account_id, user_id, coalesce(builtin, ''), role_id, created_at"

func scanBinding(r pgx.Row) (b AccountBinding, err error) {
	err = r.Scan(&b.ID, &b.AccountID, &b.UserID, &b.Builtin, &b.RoleID, &b.CreatedAt)
	return
}

func (s *Store) AccountBindings(ctx context.Context, account uuid.UUID) ([]AccountBinding, error) {
	rows, err := s.q.Query(ctx, "SELECT "+accountBindingColumns+" FROM account_bindings WHERE account_id = $1 ORDER BY created_at, id", account)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(r pgx.CollectableRow) (AccountBinding, error) { return scanBinding(r) })
}

// CreateAccountBinding binds a built-in or a custom role of the account's org to an org member (else ErrNotMember).
func (s *Store) CreateAccountBinding(ctx context.Context, b AccountBinding) (AccountBinding, error) {
	var out AccountBinding
	err := s.InTx(ctx, func(tx *Store) error {
		// The share lock keeps a concurrent removal from leaving the binding behind.
		var one int
		err := tx.q.QueryRow(ctx, `SELECT 1 FROM memberships m JOIN accounts a ON a.org_id = m.org_id
			WHERE a.id = $1 AND m.user_id = $2 FOR SHARE OF m`, b.AccountID, b.UserID).Scan(&one)
		if errors.Is(err, pgx.ErrNoRows) {
			return ErrNotMember
		} else if err != nil {
			return err
		}
		if b.RoleID != nil {
			err := tx.q.QueryRow(ctx, `SELECT 1 FROM roles r JOIN accounts a ON a.org_id = r.org_id
				WHERE a.id = $1 AND r.id = $2 FOR SHARE OF r`, b.AccountID, *b.RoleID).Scan(&one)
			if errors.Is(err, pgx.ErrNoRows) {
				return fmt.Errorf("%w: unknown role", ErrInvalid)
			} else if err != nil {
				return err
			}
		}
		out, err = scanBinding(tx.q.QueryRow(ctx, `INSERT INTO account_bindings (account_id, user_id, builtin, role_id)
			VALUES ($1, $2, nullif($3, ''), $4) RETURNING `+accountBindingColumns, b.AccountID, b.UserID, b.Builtin, b.RoleID))
		if isUniqueViolation(err) {
			return ErrConflict
		}
		return err
	})
	return out, err
}

func (s *Store) DeleteAccountBinding(ctx context.Context, account, id uuid.UUID) (AccountBinding, error) {
	b, err := scanBinding(s.q.QueryRow(ctx, "DELETE FROM account_bindings WHERE account_id = $1 AND id = $2 RETURNING "+accountBindingColumns, account, id))
	if errors.Is(err, pgx.ErrNoRows) {
		return AccountBinding{}, ErrNotFound
	}
	return b, err
}

// AccountShare is a share row; the account owning the shared resources is Owner.
type AccountShare struct {
	ID        uuid.UUID
	Owner     uuid.UUID
	Grantees  []uuid.UUID
	Rule      policy.Rule
	CreatedBy *uuid.UUID
	CreatedAt time.Time
}

const shareColumns = "id, owner_account_id, grantees, effect, actions, resources, conditions, created_by, created_at"

func scanShare(r pgx.Row) (sh AccountShare, err error) {
	var cond []byte
	if err = r.Scan(&sh.ID, &sh.Owner, &sh.Grantees, &sh.Rule.Effect, &sh.Rule.Actions, &sh.Rule.Resources, &cond, &sh.CreatedBy, &sh.CreatedAt); err == nil {
		err = json.Unmarshal(cond, &sh.Rule.Conditions)
	}
	return
}

func conditionsJSON(c []policy.Condition) ([]byte, error) {
	if c == nil {
		c = []policy.Condition{}
	}
	return json.Marshal(c)
}

func (s *Store) AccountShares(ctx context.Context, owner uuid.UUID) ([]AccountShare, error) {
	rows, err := s.q.Query(ctx, "SELECT "+shareColumns+" FROM account_shares WHERE owner_account_id = $1 ORDER BY created_at, id", owner)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(r pgx.CollectableRow) (AccountShare, error) { return scanShare(r) })
}

// lockGrantees share-locks the grantees, which must be other accounts of owner's org, so none is deleted before commit.
func (s *Store) lockGrantees(ctx context.Context, owner uuid.UUID, grantees []uuid.UUID) error {
	want := slices.Compact(slices.SortedFunc(slices.Values(grantees), func(a, b uuid.UUID) int { return slices.Compare(a[:], b[:]) }))
	if len(want) == 0 || len(want) != len(grantees) {
		return errGrantees
	}
	rows, err := s.q.Query(ctx, `SELECT id FROM accounts WHERE id = ANY($2) AND id <> $1 AND NOT platform
		AND org_id = (SELECT org_id FROM accounts WHERE id = $1) FOR SHARE`, owner, want)
	if err != nil {
		return err
	}
	got, err := pgx.CollectRows(rows, pgx.RowTo[uuid.UUID])
	if err != nil {
		return err
	}
	if len(got) != len(want) {
		return errGrantees
	}
	return nil
}

func (s *Store) CreateAccountShare(ctx context.Context, sh AccountShare) (AccountShare, error) {
	var out AccountShare
	err := s.InTx(ctx, func(tx *Store) error {
		if err := tx.lockGrantees(ctx, sh.Owner, sh.Grantees); err != nil {
			return err
		}
		cond, err := conditionsJSON(sh.Rule.Conditions)
		if err != nil {
			return err
		}
		out, err = scanShare(tx.q.QueryRow(ctx, `INSERT INTO account_shares (owner_account_id, grantees, effect, actions, resources, conditions, created_by)
			VALUES ($1, $2, $3, $4, $5, $6, $7) RETURNING `+shareColumns, sh.Owner, sh.Grantees, sh.Rule.Effect, sh.Rule.Actions, sh.Rule.Resources, cond, sh.CreatedBy))
		return err
	})
	return out, err
}

func (s *Store) UpdateAccountShare(ctx context.Context, sh AccountShare) (AccountShare, error) {
	var out AccountShare
	err := s.InTx(ctx, func(tx *Store) error {
		if err := tx.lockGrantees(ctx, sh.Owner, sh.Grantees); err != nil {
			return err
		}
		cond, err := conditionsJSON(sh.Rule.Conditions)
		if err != nil {
			return err
		}
		out, err = scanShare(tx.q.QueryRow(ctx, `UPDATE account_shares SET grantees = $3, effect = $4, actions = $5, resources = $6, conditions = $7
			WHERE owner_account_id = $1 AND id = $2 RETURNING `+shareColumns, sh.Owner, sh.ID, sh.Grantees, sh.Rule.Effect, sh.Rule.Actions, sh.Rule.Resources, cond))
		if errors.Is(err, pgx.ErrNoRows) {
			return ErrNotFound
		}
		return err
	})
	return out, err
}

func (s *Store) DeleteAccountShare(ctx context.Context, owner, id uuid.UUID) error {
	tag, err := s.q.Exec(ctx, "DELETE FROM account_shares WHERE owner_account_id = $1 AND id = $2", owner, id)
	if err != nil {
		return err
	}
	if tag.RowsAffected() == 0 {
		return ErrNotFound
	}
	return nil
}
