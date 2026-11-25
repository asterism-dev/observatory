package store_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"testing"

	"github.com/google/uuid"

	"github.com/asterism-dev/observatory/internal/db/dbtest"
	"github.com/asterism-dev/observatory/internal/store"
)

func TestDashboards(t *testing.T) {
	ctx := context.Background()
	pool := dbtest.New(t)
	s := store.New(pool)
	a, b := login(t, s, "a").User.ID, login(t, s, "b").User.ID
	org := mustCreateOrg(t, s, "D", a)
	execSQL(t, pool, `INSERT INTO memberships (org_id, user_id, role) VALUES ($1, $2, 'member')`, org.ID, b)
	acc := accountID(t, pool, org.ID, "default")
	var other uuid.UUID
	if err := pool.QueryRow(ctx, `INSERT INTO accounts (org_id, name) VALUES ($1, 'other') RETURNING id`, org.ID).Scan(&other); err != nil {
		t.Fatal(err)
	}

	if _, err := s.CreateDashboard(ctx, store.Dashboard{OrgID: org.ID, Name: "x", CreatedBy: a}); !errors.Is(err, store.ErrNoAccount) {
		t.Fatalf("no account: %v", err)
	}
	panels := json.RawMessage(`[{"title":"CPU","type":"stat","query":"up","unit":"none","width":"half"}]`)
	d, err := s.CreateDashboard(ctx, store.Dashboard{OrgID: org.ID, AccountID: acc, Tags: map[string]string{"env": "prod"}, Name: "ops", Panels: panels, CreatedBy: b})
	if err != nil {
		t.Fatal(err)
	}
	if d.ID == uuid.Nil || d.AccountID != acc || d.Tags["env"] != "prod" || d.CreatedBy != b || d.UpdatedAt.IsZero() {
		t.Fatalf("created %+v", d)
	}
	var gotPanels []map[string]string
	if err := json.Unmarshal(d.Panels, &gotPanels); err != nil || len(gotPanels) != 1 || gotPanels[0]["query"] != "up" {
		t.Fatalf("panels %s %v", d.Panels, err)
	}
	if _, err := s.AccountDashboard(ctx, other, d.ID); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("other account: %v", err)
	}
	empty, err := s.CreateDashboard(ctx, store.Dashboard{OrgID: org.ID, AccountID: acc, Name: "blank", CreatedBy: a})
	if err != nil || string(empty.Panels) != "[]" || empty.Tags == nil {
		t.Fatalf("nil panels: %+v %v", empty, err)
	}

	stale := d.UpdatedAt
	d.Name = "ops2"
	updated, err := s.UpdateDashboard(ctx, d, stale)
	if err != nil || updated.Name != "ops2" || !updated.UpdatedAt.After(stale) || updated.CreatedBy != b || updated.Tags["env"] != "prod" {
		t.Fatalf("update %+v %v", updated, err)
	}
	d.Name = "lost"
	if _, err := s.UpdateDashboard(ctx, d, stale); !errors.Is(err, store.ErrConflict) {
		t.Fatalf("stale update: %v", err)
	}
	if _, err := s.UpdateDashboard(ctx, store.Dashboard{ID: d.ID, AccountID: other, Name: "x"}, updated.UpdatedAt); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("other account update: %v", err)
	}
	if _, err := s.SetDashboardTags(ctx, other, d.ID, map[string]string{}); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("other account tags: %v", err)
	}
	if tagged, err := s.SetDashboardTags(ctx, acc, d.ID, map[string]string{"team": "x"}); err != nil || len(tagged.Tags) != 1 || tagged.Tags["team"] != "x" {
		t.Fatalf("tags %+v %v", tagged, err)
	}
	if list, err := s.AccountDashboards(ctx, acc); err != nil || len(list) != 2 {
		t.Fatalf("list %+v %v", list, err)
	}
	if list, err := s.AccountDashboards(ctx, other); err != nil || len(list) != 0 {
		t.Fatalf("other list %+v %v", list, err)
	}

	if err := s.DeleteDashboard(ctx, other, d.ID); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("other account delete: %v", err)
	}
	if err := s.DeleteDashboard(ctx, acc, d.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := s.AccountDashboard(ctx, acc, d.ID); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("after delete: %v", err)
	}

	if err := s.RemoveMember(ctx, org.ID, b); err != nil {
		t.Fatal(err)
	}
	if _, err := s.AccountDashboard(ctx, acc, empty.ID); err != nil {
		t.Fatalf("dashboard deleted with a member: %v", err)
	}
}

func TestDashboardLimit(t *testing.T) {
	ctx := context.Background()
	pool := dbtest.New(t)
	s := store.New(pool)
	a := login(t, s, "a").User.ID
	org := mustCreateOrg(t, s, "D", a)
	acc := accountID(t, pool, org.ID, "default")
	for i := range 50 {
		if _, err := s.CreateDashboard(ctx, store.Dashboard{OrgID: org.ID, AccountID: acc, Name: fmt.Sprint(i), CreatedBy: a}); err != nil {
			t.Fatalf("%d: %v", i, err)
		}
	}
	if _, err := s.CreateDashboard(ctx, store.Dashboard{OrgID: org.ID, AccountID: acc, Name: "51", CreatedBy: a}); !errors.Is(err, store.ErrLimitExceeded) {
		t.Fatalf("51st: %v", err)
	}
	var other uuid.UUID
	if err := pool.QueryRow(ctx, `INSERT INTO accounts (org_id, name) VALUES ($1, 'other') RETURNING id`, org.ID).Scan(&other); err != nil {
		t.Fatal(err)
	}
	if _, err := s.CreateDashboard(ctx, store.Dashboard{OrgID: org.ID, AccountID: other, Name: "1", CreatedBy: a}); err != nil {
		t.Fatalf("limit is per account: %v", err)
	}
}
