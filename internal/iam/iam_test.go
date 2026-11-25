package iam_test

import (
	"context"
	"errors"
	"testing"

	"github.com/google/uuid"

	"github.com/asterism-dev/observatory/internal/iam"
	"github.com/asterism-dev/observatory/internal/policy"
	"github.com/asterism-dev/observatory/internal/store"
)

func snapshot() (store.IAMSnapshot, map[string]uuid.UUID) {
	id := map[string]uuid.UUID{}
	for _, n := range []string{"org", "owner", "bob", "carol", "a1", "a2", "platform", "ops", "base"} {
		id[n] = uuid.New()
	}
	snap := store.IAMSnapshot{
		Accounts: []store.Account{
			{ID: id["a1"], OrgID: id["org"], Name: "default"},
			{ID: id["a2"], OrgID: id["org"], Name: "team"},
			{ID: id["platform"], Platform: true, Name: "platform"},
		},
		Members: []store.MemberRole{{OrgID: id["org"], UserID: id["owner"], Role: "owner"}, {OrgID: id["org"], UserID: id["bob"], Role: "member"}},
		Bindings: []store.AccountBinding{
			{AccountID: id["a1"], UserID: id["bob"], Builtin: "member"},
			{AccountID: id["a2"], UserID: id["carol"], RoleID: ptr(id["ops"])},
		},
		Roles: []store.PolicyRole{
			{ID: id["ops"], OrgID: id["org"], Name: "ops", Parents: []string{"member", id["base"].String()},
				Rules: []policy.Rule{{Effect: policy.Deny, Actions: []string{"compute:vm:delete"}, Resources: []string{"obs:compute:${account}:vm/*"}}}},
			{ID: id["base"], OrgID: id["org"], Name: "base", Parents: []string{id["ops"].String()},
				Rules: []policy.Rule{{Effect: policy.Allow, Actions: []string{"x:y:z"}, Resources: []string{"obs:x:*:*"}}}},
		},
		Shares: []policy.Share{
			{Owner: id["a1"], Grantees: []uuid.UUID{id["a2"]}, Rule: policy.Rule{Effect: policy.Allow, Actions: []string{"compute:vm:read"}, Resources: []string{"obs:compute:*:*"}}},
			{Owner: id["a2"], Grantees: []uuid.UUID{id["a1"]}, Rule: policy.Rule{Effect: policy.Allow, Actions: []string{"compute:vm:read"}, Resources: []string{"obs:compute:*:*"}}},
		},
		Emails: map[uuid.UUID]string{id["owner"]: "o@x.io"},
	}
	return snap, id
}

func ptr(u uuid.UUID) *uuid.UUID { return &u }

func TestServiceRights(t *testing.T) {
	snap, id := snapshot()
	s, err := iam.New(context.Background(), func(context.Context) (store.IAMSnapshot, error) { return snap, nil })
	if err != nil {
		t.Fatal(err)
	}

	o := s.Rights(id["owner"])
	if o.UserID != id["owner"].String() || o.UserEmail != "o@x.io" {
		t.Fatalf("owner identity = %q %q", o.UserID, o.UserEmail)
	}
	if len(o.Accounts[id["a1"]]) != len(policy.BuiltinRole("admin")) || len(o.Accounts[id["a2"]]) == 0 {
		t.Fatalf("owner is admin in every org account: %v", o.Accounts)
	}
	if _, ok := o.Accounts[id["platform"]]; ok {
		t.Fatal("owner must not get the platform account")
	}

	b := s.Rights(id["bob"])
	if len(b.Accounts) != 1 || len(b.Accounts[id["a1"]]) != len(policy.BuiltinRole("member")) {
		t.Fatalf("bob = %v", b.Accounts)
	}
	if len(b.Shares) != 2 || b.Shares[0].Owner != id["a2"] || b.Shares[1].Owner != id["platform"] {
		t.Fatalf("bob shares = %v", b.Shares)
	}
	platformImage := policy.NewID("images", id["platform"], "image", "std")
	if !s.Can(id["bob"], id["a1"], "images:image:use", platformImage, nil).Allowed || s.Can(id["bob"], id["a1"], "images:image:edit", platformImage, nil).Allowed {
		t.Fatal("every account uses, but does not edit, platform images")
	}

	c := s.Rights(id["carol"])
	if got, want := len(c.Accounts[id["a2"]]), 1+len(policy.BuiltinRole("member"))+1; got != want {
		t.Fatalf("carol rules = %d, want %d (cycle-safe flatten)", got, want)
	}
	if len(c.Shares) != 2 || c.Shares[0].Owner != id["a1"] {
		t.Fatalf("carol shares = %v", c.Shares)
	}
	if !s.Can(id["carol"], id["a2"], "compute:vm:read", policy.ID{Service: "compute", Account: id["a1"], Path: "vm/1"}, nil).Allowed {
		t.Fatal("carol reads a1 through the share")
	}
	if s.Can(id["carol"], id["a2"], "compute:vm:delete", policy.ID{Service: "compute", Account: id["a2"], Path: "vm/1"}, nil).Allowed {
		t.Fatal("deny from role must apply")
	}

	if r, ok := s.Member(id["org"], id["bob"]); !ok || r != "member" {
		t.Fatalf("member = %q %v", r, ok)
	}
	if len(s.AccountsOf(id["bob"])) != 1 || len(s.AccountsOf(id["owner"])) != 2 {
		t.Fatal("AccountsOf")
	}
	if s.OrgOf(id["a2"]) != id["org"] {
		t.Fatal("OrgOf")
	}
	if len(s.Rights(uuid.New()).Accounts) != 0 {
		t.Fatal("unknown user has no rights")
	}
}

func TestServiceReloadKeepsOldOnError(t *testing.T) {
	snap, id := snapshot()
	fail := false
	s, err := iam.New(context.Background(), func(context.Context) (store.IAMSnapshot, error) {
		if fail {
			return store.IAMSnapshot{}, errors.New("boom")
		}
		return snap, nil
	})
	if err != nil {
		t.Fatal(err)
	}
	fail = true
	if err := s.Reload(context.Background()); err == nil {
		t.Fatal("want error")
	}
	if len(s.Rights(id["bob"]).Accounts) != 1 {
		t.Fatal("old state must stay")
	}
}

func TestOnReloadRunsAfterSuccessfulSwap(t *testing.T) {
	snap, id := snapshot()
	fail := false
	s, err := iam.New(context.Background(), func(context.Context) (store.IAMSnapshot, error) {
		if fail {
			return store.IAMSnapshot{}, errors.New("boom")
		}
		return snap, nil
	})
	if err != nil {
		t.Fatal(err)
	}
	calls := 0
	s.OnReload(func(context.Context) {
		calls++
		if len(s.Rights(id["bob"]).Accounts) != 1 {
			t.Error("hook runs before the swap")
		}
	})
	if err := s.Reload(context.Background()); err != nil || calls != 1 {
		t.Fatalf("reload: %v, %d calls", err, calls)
	}
	fail = true
	if err := s.Reload(context.Background()); err == nil || calls != 1 {
		t.Fatalf("failed reload: %v, %d calls", err, calls)
	}
}

func TestOnReloadRunsEveryHook(t *testing.T) {
	snap, _ := snapshot()
	s, err := iam.New(context.Background(), func(context.Context) (store.IAMSnapshot, error) { return snap, nil })
	if err != nil {
		t.Fatal(err)
	}
	var ran []int
	s.OnReload(func(context.Context) { ran = append(ran, 1) })
	s.OnReload(func(context.Context) { ran = append(ran, 2) })
	if err := s.Reload(context.Background()); err != nil || len(ran) != 2 {
		t.Fatalf("reload: %v, hooks ran %v", err, ran)
	}
}
