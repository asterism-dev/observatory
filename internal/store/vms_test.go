package store_test

import (
	"context"
	"errors"
	"sync"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/asterism-dev/observatory/internal/authz"
	"github.com/asterism-dev/observatory/internal/db/dbtest"
	"github.com/asterism-dev/observatory/internal/proto"
	"github.com/asterism-dev/observatory/internal/store"
)

type vmEnv struct {
	s    *store.Store
	pool *pgxpool.Pool
	org  store.Org
	user uuid.UUID
	team store.Team
	node store.Node
	// acc is the org's default account, teamAcc the team's account.
	acc, teamAcc uuid.UUID
}

func newVMEnv(t *testing.T) vmEnv {
	t.Helper()
	ctx := context.Background()
	pool := dbtest.New(t)
	s := store.New(pool)
	a := login(t, s, "a")
	org, _ := s.CreateOrg(ctx, "A", a.User.ID)
	team, _ := s.CreateTeam(ctx, org.ID, "core")
	node, tok, err := s.CreateNode(ctx, store.Node{OrgID: org.ID, Name: "n1", CreatedBy: a.User.ID})
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := s.EnrollNode(ctx, tok); err != nil {
		t.Fatal(err)
	}
	e := vmEnv{s: s, pool: pool, org: org, user: a.User.ID, team: team, node: node}
	if err := pool.QueryRow(ctx, "SELECT id FROM accounts WHERE org_id = $1 AND name = 'default'", org.ID).Scan(&e.acc); err != nil {
		t.Fatal(err)
	}
	if err := pool.QueryRow(ctx, "SELECT id FROM accounts WHERE team_id = $1", team.ID).Scan(&e.teamAcc); err != nil {
		t.Fatal(err)
	}
	return e
}

// vm is in the default account, or in the team's account for owner team.
func (e vmEnv) vm(name string, owner *uuid.UUID, cpus, mem, disk int) store.VM {
	v := store.VM{OrgID: e.org.ID, AccountID: e.acc, NodeID: e.node.ID, Name: name, CPUs: cpus, MemoryMB: mem, DiskGB: disk, CreatedBy: e.user}
	if owner != nil && *owner == e.team.ID {
		v.AccountID = e.teamAcc
	}
	return v
}

func TestVMLimitsBoundary(t *testing.T) {
	ctx := context.Background()
	dims := []string{"vcpu", "ram", "disk", "count"}
	for _, scopeKind := range []string{"org", "account"} {
		for _, dim := range dims {
			t.Run(scopeKind+"/"+dim, func(t *testing.T) {
				e := newVMEnv(t)
				scope := "org"
				if scopeKind == "account" {
					scope = "account:" + e.acc.String()
				}
				const limit = 3
				var l store.Limits
				sizes := [3]int{1, 1, 1}
				switch dim {
				case "vcpu":
					l.VCPU, sizes[0] = ip(limit), limit
				case "ram":
					l.RAMMB, sizes[1] = ip(limit), limit
				case "disk":
					l.DiskGB, sizes[2] = ip(limit), limit
				case "count":
					l.VMCount = ip(1)
				}
				if err := e.s.SetLimits(ctx, e.org.ID, scope, l); err != nil {
					t.Fatal(err)
				}
				if _, err := e.s.CreateVM(ctx, e.vm("a", nil, sizes[0], sizes[1], sizes[2])); err != nil {
					t.Fatalf("exactly at limit: %v", err)
				}
				if _, err := e.s.CreateVM(ctx, e.vm("b", nil, 1, 1, 1)); !errors.Is(err, store.ErrLimitExceeded) {
					t.Fatalf("one over: %v", err)
				}
			})
		}
	}
}

func TestVMLimitsPerAccount(t *testing.T) {
	ctx := context.Background()
	e := newVMEnv(t)
	var ml uuid.UUID
	if err := e.pool.QueryRow(ctx, "INSERT INTO accounts (org_id, name) VALUES ($1, 'ml') RETURNING id", e.org.ID).Scan(&ml); err != nil {
		t.Fatal(err)
	}
	inML := func(name string) store.VM { v := e.vm(name, nil, 1, 1, 1); v.AccountID = ml; return v }
	if err := e.s.SetLimits(ctx, e.org.ID, "account:"+ml.String(), store.Limits{VMCount: ip(1)}); err != nil {
		t.Fatal(err)
	}
	var stored uuid.UUID
	if err := e.pool.QueryRow(ctx, "SELECT account_id FROM limits WHERE scope = $1", "account:"+ml.String()).Scan(&stored); err != nil || stored != ml {
		t.Fatalf("account limit row: %v %v", stored, err)
	}
	if err := e.s.SetLimits(ctx, e.org.ID, "account:"+uuid.NewString(), store.Limits{VMCount: ip(1)}); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("unknown account: %v", err)
	}
	if err := e.s.SetLimits(ctx, e.org.ID, "org", store.Limits{VMCount: ip(4)}); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"d1", "d2"} {
		if _, err := e.s.CreateVM(ctx, e.vm(name, nil, 1, 1, 1)); err != nil {
			t.Fatalf("default-account vm %s must not count against ml: %v", name, err)
		}
	}
	v, err := e.s.CreateVM(ctx, inML("m1"))
	if err != nil || v.AccountID != ml || v.UserID != nil || v.TeamID != nil || v.CreatedBy != e.user {
		t.Fatalf("ml vm: %+v %v", v, err)
	}
	var le *store.LimitError
	if _, err := e.s.CreateVM(ctx, inML("m2")); !errors.As(err, &le) || le.Scope != "account:"+ml.String() {
		t.Fatalf("account over: %v", err)
	}
	if err := e.s.SetLimits(ctx, e.org.ID, "account:"+ml.String(), store.Limits{VMCount: ip(3)}); err != nil {
		t.Fatal(err)
	}
	if _, err := e.s.CreateVM(ctx, inML("m2")); err != nil {
		t.Fatal(err)
	}
	if _, err := e.s.CreateVM(ctx, inML("m3")); !errors.As(err, &le) || le.Scope != store.ScopeOrg {
		t.Fatalf("org over: %v", err)
	}
	if _, err := e.s.CreateVM(ctx, store.VM{OrgID: e.org.ID, AccountID: uuid.New(), NodeID: e.node.ID, Name: "x", CPUs: 1, MemoryMB: 1, DiskGB: 1}); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("unknown account: %v", err)
	}
}

func TestVMConcurrentCreateAtBoundary(t *testing.T) {
	ctx := context.Background()
	e := newVMEnv(t)
	if err := e.s.SetLimits(ctx, e.org.ID, "org", store.Limits{VMCount: ip(1)}); err != nil {
		t.Fatal(err)
	}
	errs := make([]error, 2)
	var wg sync.WaitGroup
	for i, name := range []string{"x", "y"} {
		wg.Add(1)
		go func() {
			defer wg.Done()
			_, errs[i] = e.s.CreateVM(ctx, e.vm(name, nil, 1, 1, 1))
		}()
	}
	wg.Wait()
	ok := 0
	for _, err := range errs {
		if err == nil {
			ok++
		} else if !errors.Is(err, store.ErrLimitExceeded) {
			t.Fatalf("unexpected: %v", err)
		}
	}
	if ok != 1 {
		t.Fatalf("want exactly one success, got %d (%v)", ok, errs)
	}
}

func TestVMLifecycleAndNodeScoping(t *testing.T) {
	ctx := context.Background()
	e := newVMEnv(t)
	other, _ := e.s.CreateOrg(ctx, "B", login(t, e.s, "b").User.ID)
	foreign, _, _ := e.s.CreateNode(ctx, store.Node{OrgID: other.ID, Name: "fn", CreatedBy: e.user})
	v := e.vm("a", nil, 1, 1, 1)
	v.NodeID = foreign.ID
	if _, err := e.s.CreateVM(ctx, v); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("foreign node: %v", err)
	}

	pending, _, _ := e.s.CreateNode(ctx, store.Node{OrgID: e.org.ID, Name: "pending", CreatedBy: e.user})
	v.NodeID = pending.ID
	if _, err := e.s.CreateVM(ctx, v); !errors.Is(err, store.ErrNotEnrolled) {
		t.Fatalf("pending node: %v", err)
	}

	vm, err := e.s.CreateVM(ctx, e.vm("a", nil, 1, 1, 1))
	if err != nil || vm.Power != proto.PowerRunning || vm.State != proto.StatePending || vm.Provisioned {
		t.Fatalf("create: %+v %v", vm, err)
	}
	if _, err := e.s.CreateVM(ctx, e.vm("a", nil, 1, 1, 1)); !errors.Is(err, store.ErrConflict) {
		t.Fatalf("dup name: %v", err)
	}
	if _, err := e.s.VM(ctx, other.ID, vm.ID); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("cross-org: %v", err)
	}

	got, err := e.s.SetVMPower(ctx, e.org.ID, vm.ID, proto.PowerStopped, proto.StopHard)
	if err != nil || got.Power != proto.PowerStopped || got.StopMode != proto.StopHard || got.Generation != vm.Generation+1 {
		t.Fatalf("power: %+v %v", got, err)
	}
	if _, err := e.s.SetVMPower(ctx, e.org.ID, vm.ID, proto.PowerHibernated, ""); !errors.Is(err, store.ErrNotRunning) {
		t.Fatalf("hibernate stopped: %v", err)
	}
	if _, err := e.s.SetVMPower(ctx, e.org.ID, uuid.New(), proto.PowerPaused, ""); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("pause missing: %v", err)
	}

	st := proto.VMStatus{ID: vm.ID.String(), State: proto.StateRunning, IP: "10.0.0.2"}
	if err := e.s.SetVMStatus(ctx, foreign.ID, st); err != nil {
		t.Fatal(err)
	}
	if got, _ := e.s.VM(ctx, e.org.ID, vm.ID); got.State != proto.StatePending || got.IP != "" {
		t.Fatalf("other node's status applied: %+v", got)
	}
	if err := e.s.SetVMStatus(ctx, e.node.ID, st); err != nil {
		t.Fatal(err)
	}
	got, _ = e.s.VM(ctx, e.org.ID, vm.ID)
	if got.State != proto.StateRunning || got.IP != "10.0.0.2" || !got.Provisioned {
		t.Fatalf("status: %+v", got)
	}
	if err := e.s.SetVMStatus(ctx, e.node.ID, proto.VMStatus{ID: vm.ID.String(), State: proto.StateError, Error: "boom"}); err != nil {
		t.Fatal(err)
	}
	if got, _ := e.s.VM(ctx, e.org.ID, vm.ID); !got.Provisioned || got.Error != "boom" {
		t.Fatalf("provisioned must stay: %+v", got)
	}
	if on, _ := e.s.VMsOnNode(ctx, e.node.ID); len(on) != 1 {
		t.Fatalf("on node: %+v", on)
	}

	if err := e.s.DeleteVM(ctx, other.ID, vm.ID, nil, store.DeleteReasonUser); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("cross-org delete: %v", err)
	}
	if err := e.s.DeleteVM(ctx, e.org.ID, vm.ID, nil, store.DeleteReasonUser); err != nil {
		t.Fatal(err)
	}
	if vms, _ := e.s.VMs(ctx, e.org.ID); len(vms) != 0 {
		t.Fatalf("left: %+v", vms)
	}
}

func TestVMOwnersCannotBeRemoved(t *testing.T) {
	ctx := context.Background()
	e := newVMEnv(t)
	b := login(t, e.s, "b")
	execSQL(t, e.pool, `INSERT INTO memberships (org_id, user_id, role) VALUES ($1, $2, 'member')`, e.org.ID, b.User.ID)
	v := e.vm("bvm", nil, 1, 1, 1)
	v.UserID = &b.User.ID
	vm, err := e.s.CreateVM(ctx, v)
	if err != nil {
		t.Fatal(err)
	}
	if err := e.s.RemoveMember(ctx, e.org.ID, b.User.ID); !errors.Is(err, store.ErrOwnsResources) {
		t.Fatalf("member: %v", err)
	}
	tv := e.vm("tvm", &e.team.ID, 1, 1, 1)
	tv.TeamID = &e.team.ID
	tvm, err := e.s.CreateVM(ctx, tv)
	if err != nil {
		t.Fatal(err)
	}
	if err := e.s.DeleteTeam(ctx, e.org.ID, e.team.ID); !errors.Is(err, store.ErrOwnsResources) {
		t.Fatalf("team: %v", err)
	}
	_ = e.s.DeleteVM(ctx, e.org.ID, vm.ID, nil, store.DeleteReasonUser)
	_ = e.s.DeleteVM(ctx, e.org.ID, tvm.ID, nil, store.DeleteReasonUser)
	if err := e.s.RemoveMember(ctx, e.org.ID, b.User.ID); err != nil {
		t.Fatal(err)
	}
	if err := e.s.DeleteTeam(ctx, e.org.ID, e.team.ID); err != nil {
		t.Fatal(err)
	}
}

func TestPolicySnapshotLoadsVMs(t *testing.T) {
	ctx := context.Background()
	e := newVMEnv(t)
	uv, teamv := e.vm("u", nil, 1, 1, 1), e.vm("t", &e.team.ID, 1, 1, 1)
	uv.UserID, teamv.TeamID = &e.user, &e.team.ID
	u, err := e.s.CreateVM(ctx, uv)
	if err != nil {
		t.Fatal(err)
	}
	tv, err := e.s.CreateVM(ctx, teamv)
	if err != nil {
		t.Fatal(err)
	}
	p, err := e.s.PolicySnapshot(ctx)
	if err != nil {
		t.Fatal(err)
	}
	got := map[uuid.UUID]authz.VMRef{}
	for _, v := range p.VMs {
		got[v.ID] = v
	}
	if r := got[u.ID]; r.OrgID != e.org.ID || r.UserID == nil || *r.UserID != e.user || r.TeamID != nil {
		t.Errorf("user vm: %+v", r)
	}
	if r := got[tv.ID]; r.OrgID != e.org.ID || r.TeamID == nil || *r.TeamID != e.team.ID || r.UserID != nil {
		t.Errorf("team vm: %+v", r)
	}
}

func TestSetVMStatusImage(t *testing.T) {
	ctx := context.Background()
	e := newVMEnv(t)
	vm, err := e.s.CreateVM(ctx, e.vm("a", nil, 1, 512, 10))
	if err != nil {
		t.Fatal(err)
	}
	for _, image := range []string{"v1", ""} {
		st := proto.VMStatus{ID: vm.ID.String(), State: proto.StateRunning, Image: image}
		if err := e.s.SetVMStatus(ctx, e.node.ID, st); err != nil {
			t.Fatal(err)
		}
		if got, _ := e.s.VM(ctx, e.org.ID, vm.ID); got.Image != "v1" {
			t.Fatalf("after status %q: image %q", image, got.Image)
		}
	}
}
