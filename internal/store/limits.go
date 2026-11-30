package store

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
)

var ErrLimitExceedsOrg = errors.New("limit exceeds org limit")

const ScopeOrg = "org"

func AccountScope(account uuid.UUID) string { return "account:" + account.String() }

// Limits holds nil for unlimited.
type Limits struct{ VCPU, RAMMB, DiskGB, VMCount, SnapshotCount, ImageStorageGB *int }

func (l Limits) fields() [6]*int {
	return [6]*int{l.VCPU, l.RAMMB, l.DiskGB, l.VMCount, l.SnapshotCount, l.ImageStorageGB}
}

// exceeds reports whether any non-null value of l is above the matching non-null value of org.
func (l Limits) exceeds(org Limits) bool {
	o := org.fields()
	for i, v := range l.fields() {
		if v != nil && o[i] != nil && *v > *o[i] {
			return true
		}
	}
	return false
}

var limitNames = [6][2]string{{"vCPU", ""}, {"RAM", " MB"}, {"disk", " GB"}, {"VM count", ""}, {"snapshot count", ""}, {"image storage", " GB"}}

// LimitError names the limit an operation would cross; it matches ErrLimitExceeded.
type LimitError struct {
	Scope      string // "org" or an AccountScope
	Name, Unit string
	Limit, Got int
}

func (e *LimitError) Error() string {
	owner := "the org's"
	if strings.HasPrefix(e.Scope, "account:") {
		owner = "the account's"
	}
	return fmt.Sprintf("%s %s limit of %d%s would be exceeded (%d%s)", owner, e.Name, e.Limit, e.Unit, e.Got, e.Unit)
}

func (e *LimitError) Is(target error) bool { return target == ErrLimitExceeded }

// exceeded returns the first dimension in which l is above max, else nil.
func (l Limits) exceeded(scope string, max Limits) error {
	m := max.fields()
	for i, v := range l.fields() {
		if v != nil && m[i] != nil && *v > *m[i] {
			return &LimitError{Scope: scope, Name: limitNames[i][0], Unit: limitNames[i][1], Limit: *m[i], Got: *v}
		}
	}
	return nil
}

// Limits returns the stored rows by scope; scopes without a row are absent (all unlimited).
func (s *Store) Limits(ctx context.Context, orgID uuid.UUID) (map[string]Limits, error) {
	rows, err := s.q.Query(ctx, `SELECT coalesce('account:' || account_id, 'org'), vcpu, ram_mb, disk_gb, vm_count, snapshot_count, image_storage_gb FROM limits WHERE org_id = $1`, orgID)
	if err != nil {
		return nil, err
	}
	out := map[string]Limits{}
	for rows.Next() {
		var scope string
		var l Limits
		if err := rows.Scan(&scope, &l.VCPU, &l.RAMMB, &l.DiskGB, &l.VMCount, &l.SnapshotCount, &l.ImageStorageGB); err != nil {
			return nil, err
		}
		out[scope] = l
	}
	return out, rows.Err()
}

// SetLimits takes the org lock so account ≤ org holds under concurrent org and account changes.
func (s *Store) SetLimits(ctx context.Context, orgID uuid.UUID, scope string, l Limits) error {
	return s.InTx(ctx, func(tx *Store) error {
		if err := tx.LockOrg(ctx, orgID); err != nil {
			return err
		}
		var account *uuid.UUID
		if scope == ScopeOrg {
			var below bool
			err := tx.q.QueryRow(ctx, `
				SELECT EXISTS (SELECT 1 FROM limits WHERE org_id = $1 AND account_id IS NOT NULL
					AND (vcpu > $2::int OR ram_mb > $3::int OR disk_gb > $4::int OR vm_count > $5::int OR snapshot_count > $6::int OR image_storage_gb > $7::int))`,
				orgID, l.VCPU, l.RAMMB, l.DiskGB, l.VMCount, l.SnapshotCount, l.ImageStorageGB).Scan(&below)
			if err != nil {
				return err
			}
			if below {
				return ErrLimitExceedsOrg
			}
		} else {
			id, err := tx.checkScopeInOrg(ctx, orgID, scope)
			if err != nil {
				return err
			}
			account = &id
			var org Limits
			err = tx.q.QueryRow(ctx, "SELECT vcpu, ram_mb, disk_gb, vm_count, snapshot_count, image_storage_gb FROM limits WHERE org_id = $1 AND account_id IS NULL", orgID).
				Scan(&org.VCPU, &org.RAMMB, &org.DiskGB, &org.VMCount, &org.SnapshotCount, &org.ImageStorageGB)
			if err != nil && !errors.Is(err, pgx.ErrNoRows) {
				return err
			}
			if l.exceeds(org) {
				return ErrLimitExceedsOrg
			}
		}
		conflict := "(account_id)"
		if account == nil {
			conflict = "(org_id) WHERE account_id IS NULL"
		}
		_, err := tx.q.Exec(ctx, `
			INSERT INTO limits (org_id, account_id, vcpu, ram_mb, disk_gb, vm_count, snapshot_count, image_storage_gb)
			VALUES ($1, $2, $3, $4, $5, $6, $7, $8)
			ON CONFLICT `+conflict+` DO UPDATE SET vcpu = EXCLUDED.vcpu, ram_mb = EXCLUDED.ram_mb,
				disk_gb = EXCLUDED.disk_gb, vm_count = EXCLUDED.vm_count, snapshot_count = EXCLUDED.snapshot_count,
				image_storage_gb = EXCLUDED.image_storage_gb`,
			orgID, account, l.VCPU, l.RAMMB, l.DiskGB, l.VMCount, l.SnapshotCount, l.ImageStorageGB)
		return err
	})
}

// checkScopeInOrg wants a canonical account:<uuid> naming an account of the org and returns the account.
func (s *Store) checkScopeInOrg(ctx context.Context, orgID uuid.UUID, scope string) (uuid.UUID, error) {
	raw, _ := strings.CutPrefix(scope, "account:")
	id, err := uuid.Parse(raw)
	if err != nil || scope != AccountScope(id) {
		return uuid.Nil, ErrNotFound
	}
	var one int
	if err := s.q.QueryRow(ctx, "SELECT 1 FROM accounts WHERE org_id = $1 AND id = $2", orgID, id).Scan(&one); errors.Is(err, pgx.ErrNoRows) {
		return uuid.Nil, ErrNotFound
	} else if err != nil {
		return uuid.Nil, err
	}
	return id, nil
}
