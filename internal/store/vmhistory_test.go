package store_test

import (
	"context"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/asterism-dev/observatory/internal/db"
	"github.com/asterism-dev/observatory/internal/db/dbtest"
	"github.com/asterism-dev/observatory/internal/store"
)

func TestDeleteVMWritesHistory(t *testing.T) {
	ctx := context.Background()
	e := newVMEnv(t)
	v := e.vm("a", nil, 2, 1024, 20)
	at := time.Now().Add(time.Hour)
	v.DeleteAt = &at
	vm, err := e.s.CreateVM(ctx, v)
	if err != nil {
		t.Fatal(err)
	}
	if err := e.s.DeleteVM(ctx, e.org.ID, vm.ID, &e.user, store.DeleteReasonUser); err != nil {
		t.Fatal(err)
	}
	h, err := e.s.VMHistory(ctx, e.acc)
	if err != nil || len(h) != 1 {
		t.Fatalf("history: %+v %v", h, err)
	}
	r := h[0]
	if r.ID != vm.ID || r.Name != "a" || r.CPUs != 2 || r.MemoryMB != 1024 || r.DiskGB != 20 || r.AccountID != e.acc || r.UserID != nil || r.TeamID != nil ||
		*r.CreatedBy != e.user || *r.DeletedBy != e.user || r.Reason != "user" || !r.DeletedAt.After(r.CreatedAt) || *r.NodeID != e.node.ID {
		t.Fatalf("row: %+v", r)
	}
	if exp, _ := e.s.ExpiredVMs(ctx, time.Now().Add(48*time.Hour)); len(exp) != 0 {
		t.Fatalf("deleted VM still expires: %+v", exp)
	}
}

func TestDeleteVMExpiredReason(t *testing.T) {
	ctx := context.Background()
	e := newVMEnv(t)
	vm, _ := e.s.CreateVM(ctx, e.vm("a", &e.team.ID, 1, 512, 10))
	if err := e.s.DeleteVM(ctx, e.org.ID, vm.ID, nil, store.DeleteReasonExpired); err != nil {
		t.Fatal(err)
	}
	if h, _ := e.s.VMHistory(ctx, e.acc); len(h) != 0 {
		t.Fatalf("other account's history: %+v", h)
	}
	h, _ := e.s.VMHistory(ctx, e.teamAcc)
	if len(h) != 1 || h[0].DeletedBy != nil || h[0].Reason != "expired" || h[0].AccountID != e.teamAcc {
		t.Fatalf("history: %+v", h)
	}
}

func TestBuilderVMNoHistory(t *testing.T) {
	ctx := context.Background()
	e := newVMEnv(t)
	v := e.vm("b", nil, 1, 512, 10)
	v.Kind = store.VMKindBuilder
	vm, _ := e.s.CreateVM(ctx, v)
	if err := e.s.DeleteVM(ctx, e.org.ID, vm.ID, nil, store.DeleteReasonUser); err != nil {
		t.Fatal(err)
	}
	if h, _ := e.s.VMHistory(ctx, e.org.ID); len(h) != 0 {
		t.Fatalf("builder history: %+v", h)
	}
}

func TestExpiredVMs(t *testing.T) {
	ctx := context.Background()
	e := newVMEnv(t)
	now := time.Now()
	past, future := now.Add(-time.Minute), now.Add(time.Hour)
	mk := func(name string, at *time.Time, kind string) store.VM {
		v := e.vm(name, nil, 1, 512, 10)
		v.DeleteAt, v.Kind = at, kind
		vm, err := e.s.CreateVM(ctx, v)
		if err != nil {
			t.Fatal(err)
		}
		return vm
	}
	want := mk("past", &past, "")
	mk("future", &future, "")
	mk("never", nil, "")
	mk("builder", &past, store.VMKindBuilder)
	got, err := e.s.ExpiredVMs(ctx, now)
	if err != nil || len(got) != 1 || got[0].ID != want.ID {
		t.Fatalf("expired: %+v %v", got, err)
	}
}

func TestSetDeleteAt(t *testing.T) {
	ctx := context.Background()
	e := newVMEnv(t)
	vm, _ := e.s.CreateVM(ctx, e.vm("a", nil, 1, 512, 10))
	at := time.Now().Add(time.Hour).Truncate(time.Microsecond)
	got, err := e.s.SetDeleteAt(ctx, e.org.ID, vm.ID, &at)
	if err != nil || got.DeleteAt == nil || !got.DeleteAt.Equal(at) || got.Generation != vm.Generation {
		t.Fatalf("set: %+v %v", got, err)
	}
	got, err = e.s.SetDeleteAt(ctx, e.org.ID, vm.ID, nil)
	if err != nil || got.DeleteAt != nil {
		t.Fatalf("clear: %+v %v", got, err)
	}
}

func TestUserTeamIDs(t *testing.T) {
	ctx := context.Background()
	e := newVMEnv(t)
	other, _ := e.s.CreateTeam(ctx, e.org.ID, "other")
	if err := e.s.SetTeamMember(ctx, e.org.ID, e.team.ID, e.user, false); err != nil {
		t.Fatal(err)
	}
	ids, err := e.s.UserTeamIDs(ctx, e.org.ID, e.user)
	if err != nil || len(ids) != 1 || ids[0] != e.team.ID || ids[0] == other.ID {
		t.Fatalf("teams: %v %v", ids, err)
	}
}

func TestVMHistoryFromBeforeAccountsKeepsItsAccount(t *testing.T) {
	ctx := context.Background()
	pool := dbtest.NewAt(t, 34)
	s := store.New(pool)
	a := login(t, s, "a")
	org := mustCreateOrg(t, s, "A", a.User.ID)
	team, err := s.CreateTeam(ctx, org.ID, "core")
	if err != nil {
		t.Fatal(err)
	}
	userRow, teamRow := uuid.New(), uuid.New()
	execSQL(t, pool, `INSERT INTO vm_history (id, org_id, user_id, team_id, name, cpus, memory_mb, disk_gb, created_at, reason)
		VALUES ($1, $3, $4, NULL, 'u', 1, 512, 10, now(), 'user'), ($2, $3, NULL, $5, 't', 1, 512, 10, now(), 'user')`, userRow, teamRow, org.ID, a.User.ID, team.ID)
	if err := db.Migrate(ctx, pool.Config().ConnString()); err != nil {
		t.Fatal(err)
	}
	var def, teamAcc uuid.UUID
	if err := pool.QueryRow(ctx, "SELECT id FROM accounts WHERE org_id = $1 AND name = 'default'", org.ID).Scan(&def); err != nil {
		t.Fatal(err)
	}
	if err := pool.QueryRow(ctx, "SELECT id FROM accounts WHERE team_id = $1", team.ID).Scan(&teamAcc); err != nil {
		t.Fatal(err)
	}
	for acc, want := range map[uuid.UUID]uuid.UUID{def: userRow, teamAcc: teamRow} {
		if h, err := s.VMHistory(ctx, acc); err != nil || len(h) != 1 || h[0].ID != want {
			t.Fatalf("history of %s: %+v %v", acc, h, err)
		}
	}
}
