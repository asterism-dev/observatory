package store

import (
	"context"
	"encoding/json"
	"errors"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
)

const maxDashboards = 50

// Dashboard panels are stored as given; the API validates their shape.
type Dashboard struct {
	ID, OrgID, AccountID uuid.UUID
	Tags                 map[string]string
	Name                 string
	Panels               json.RawMessage
	CreatedBy            uuid.UUID
	CreatedAt, UpdatedAt time.Time
}

const dashboardCols = "id, org_id, account_id, tags, name, panels, created_by, created_at, updated_at"

func scanDashboard(r pgx.Row) (d Dashboard, err error) {
	err = r.Scan(&d.ID, &d.OrgID, &d.AccountID, &d.Tags, &d.Name, &d.Panels, &d.CreatedBy, &d.CreatedAt, &d.UpdatedAt)
	if errors.Is(err, pgx.ErrNoRows) {
		err = ErrNotFound
	}
	return d, err
}

func dashboardPanels(d Dashboard) json.RawMessage {
	if len(d.Panels) == 0 {
		return json.RawMessage("[]")
	}
	return d.Panels
}

// CreateDashboard allows maxDashboards per account.
func (s *Store) CreateDashboard(ctx context.Context, d Dashboard) (Dashboard, error) {
	if d.AccountID == uuid.Nil {
		return Dashboard{}, ErrNoAccount
	}
	if d.Tags == nil {
		d.Tags = map[string]string{}
	}
	err := s.InTx(ctx, func(tx *Store) error {
		var lock uuid.UUID
		if err := tx.q.QueryRow(ctx, "SELECT id FROM accounts WHERE id = $1 FOR UPDATE", d.AccountID).Scan(&lock); err != nil {
			if errors.Is(err, pgx.ErrNoRows) {
				return ErrNotFound
			}
			return err
		}
		var n int
		if err := tx.q.QueryRow(ctx, "SELECT count(*) FROM dashboards WHERE account_id = $1", d.AccountID).Scan(&n); err != nil {
			return err
		}
		if n >= maxDashboards {
			return ErrLimitExceeded
		}
		var err error
		d, err = scanDashboard(tx.q.QueryRow(ctx, `
			INSERT INTO dashboards (org_id, account_id, tags, scope, name, panels, created_by) VALUES ($1, $2, $3, 'org', $4, $5, $6)
			RETURNING `+dashboardCols, d.OrgID, d.AccountID, d.Tags, d.Name, dashboardPanels(d), d.CreatedBy))
		return err
	})
	return d, err
}

// AccountDashboard returns ErrNotFound for a dashboard of another account.
func (s *Store) AccountDashboard(ctx context.Context, account, id uuid.UUID) (Dashboard, error) {
	return scanDashboard(s.q.QueryRow(ctx, "SELECT "+dashboardCols+" FROM dashboards WHERE account_id = $1 AND id = $2", account, id))
}

func (s *Store) AccountDashboards(ctx context.Context, account uuid.UUID) ([]Dashboard, error) {
	rows, err := s.q.Query(ctx, "SELECT "+dashboardCols+" FROM dashboards WHERE account_id = $1 ORDER BY name, id", account)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(r pgx.CollectableRow) (Dashboard, error) { return scanDashboard(r) })
}

// UpdateDashboard saves name and panels; ErrConflict when the dashboard changed since expectUpdatedAt.
func (s *Store) UpdateDashboard(ctx context.Context, d Dashboard, expectUpdatedAt time.Time) (Dashboard, error) {
	err := s.InTx(ctx, func(tx *Store) error {
		// clock_timestamp, not now(): a transaction started earlier must not move updated_at backwards.
		updated, err := scanDashboard(tx.q.QueryRow(ctx, `
			UPDATE dashboards SET name = $3, panels = $4, updated_at = clock_timestamp()
			WHERE account_id = $1 AND id = $2 AND updated_at = $5 RETURNING `+dashboardCols,
			d.AccountID, d.ID, d.Name, dashboardPanels(d), expectUpdatedAt))
		if errors.Is(err, ErrNotFound) {
			if _, err := tx.AccountDashboard(ctx, d.AccountID, d.ID); err != nil {
				return err
			}
			return ErrConflict
		}
		d = updated
		return err
	})
	return d, err
}

func (s *Store) SetDashboardTags(ctx context.Context, account, id uuid.UUID, tags map[string]string) (Dashboard, error) {
	return scanDashboard(s.q.QueryRow(ctx, "UPDATE dashboards SET tags = $3 WHERE account_id = $1 AND id = $2 RETURNING "+dashboardCols, account, id, tags))
}

func (s *Store) DeleteDashboard(ctx context.Context, account, id uuid.UUID) error {
	tag, err := s.q.Exec(ctx, "DELETE FROM dashboards WHERE account_id = $1 AND id = $2", account, id)
	if err == nil && tag.RowsAffected() == 0 {
		err = ErrNotFound
	}
	return err
}
