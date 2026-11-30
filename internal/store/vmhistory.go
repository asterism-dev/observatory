package store

import (
	"context"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
)

const (
	DeleteReasonUser    = "user"
	DeleteReasonExpired = "expired"
)

// VMHistory is a deleted VM; the node and creator ids turn nil once those are deleted.
type VMHistory struct {
	ID, OrgID, AccountID         uuid.UUID
	NodeID, CreatedBy, DeletedBy *uuid.UUID
	Name, ImageRef, Reason       string
	CPUs, MemoryMB, DiskGB       int
	CreatedAt, DeletedAt         time.Time
}

// VMHistory lists the account's deleted VMs, the latest deletion first.
func (s *Store) VMHistory(ctx context.Context, account uuid.UUID) ([]VMHistory, error) {
	rows, err := s.q.Query(ctx, `
		SELECT id, org_id, account_id, node_id, created_by, deleted_by, name, image_ref, reason, cpus, memory_mb, disk_gb, created_at, deleted_at
		FROM vm_history WHERE account_id = $1 ORDER BY deleted_at DESC`, account)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(r pgx.CollectableRow) (h VMHistory, err error) {
		err = r.Scan(&h.ID, &h.OrgID, &h.AccountID, &h.NodeID, &h.CreatedBy, &h.DeletedBy, &h.Name, &h.ImageRef, &h.Reason,
			&h.CPUs, &h.MemoryMB, &h.DiskGB, &h.CreatedAt, &h.DeletedAt)
		return
	})
}
