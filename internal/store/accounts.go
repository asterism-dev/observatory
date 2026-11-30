package store

import (
	"context"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
)

// Account is a resource owner; OrgID is the zero uuid for the platform account.
type Account struct {
	ID       uuid.UUID
	OrgID    uuid.UUID
	Name     string
	Platform bool
}

func listAccounts(ctx context.Context, q querier) ([]Account, error) {
	return collect(ctx, q, `SELECT id, coalesce(org_id, '00000000-0000-0000-0000-000000000000'::uuid), name, platform FROM accounts`, func(r pgx.CollectableRow) (a Account, err error) {
		err = r.Scan(&a.ID, &a.OrgID, &a.Name, &a.Platform)
		return
	})
}
