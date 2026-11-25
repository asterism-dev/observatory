package store

import (
	"context"
	"errors"
	"slices"
	"strconv"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/asterism-dev/observatory/internal/db/dbtest"
	"github.com/asterism-dev/observatory/internal/policy"
)

type execer interface {
	Exec(ctx context.Context, sql string, args ...any) (pgconn.CommandTag, error)
}

func mustExec(ctx context.Context, t *testing.T, q execer, sql string, args ...any) {
	t.Helper()
	if _, err := q.Exec(ctx, sql, args...); err != nil {
		t.Fatal(err)
	}
}

func TestRoleStore(t *testing.T) {
	ctx := context.Background()
	pool := dbtest.New(t)
	s := New(pool)
	var org, orgB, user, outsider, acc uuid.UUID
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	must(pool.QueryRow(ctx, `INSERT INTO users (subject,email,name) VALUES ('s','e','n') RETURNING id`).Scan(&user))
	must(pool.QueryRow(ctx, `INSERT INTO users (subject,email,name) VALUES ('o','o','o') RETURNING id`).Scan(&outsider))
	must(pool.QueryRow(ctx, `INSERT INTO orgs (name) VALUES ('a') RETURNING id`).Scan(&org))
	must(pool.QueryRow(ctx, `INSERT INTO orgs (name) VALUES ('b') RETURNING id`).Scan(&orgB))
	mustExec(ctx, t, pool, `INSERT INTO memberships (org_id,user_id,role) VALUES ($1,$2,'member'), ($3,$4,'owner')`, org, user, orgB, outsider)
	must(pool.QueryRow(ctx, `SELECT id FROM accounts WHERE org_id = $1`, org).Scan(&acc))

	rules := []policy.Rule{{Effect: policy.Allow, Actions: []string{"compute:vm:read"}, Resources: []string{"obs:*:*:*"}},
		{Effect: policy.Deny, Actions: []string{"compute:vm:delete"}, Resources: []string{"obs:compute:${account}:vm/*"},
			Conditions: []policy.Condition{{Op: "StringEquals", Key: "obs:ResourceTag/env", Values: []string{"prod"}}}}}
	a, err := s.CreateRole(ctx, PolicyRole{OrgID: org, Name: "a", Description: "d", Rules: rules, Parents: []string{"viewer"}})
	must(err)
	if a.ID == uuid.Nil || a.OrgID != org {
		t.Fatalf("created: %+v", a)
	}
	if _, err := s.CreateRole(ctx, PolicyRole{OrgID: org, Name: "a"}); !errors.Is(err, ErrConflict) {
		t.Fatalf("duplicate name: %v", err)
	}
	b, err := s.CreateRole(ctx, PolicyRole{OrgID: org, Name: "b", Parents: []string{a.ID.String()}})
	must(err)
	foreign, err := s.CreateRole(ctx, PolicyRole{OrgID: orgB, Name: "f"})
	must(err)
	for _, parent := range []string{foreign.ID.String(), "owner", "nope"} {
		if _, err := s.CreateRole(ctx, PolicyRole{OrgID: org, Name: "c", Parents: []string{parent}}); !errors.Is(err, ErrInvalidParent) {
			t.Fatalf("parent %s: %v", parent, err)
		}
	}
	for _, parent := range []uuid.UUID{a.ID, b.ID} {
		if err := s.UpdateRole(ctx, PolicyRole{ID: a.ID, OrgID: org, Name: "a", Parents: []string{parent.String()}}); !errors.Is(err, ErrConflict) {
			t.Fatalf("cycle via %s: %v", parent, err)
		}
	}
	if err := s.UpdateRole(ctx, PolicyRole{ID: foreign.ID, OrgID: org, Name: "x"}); !errors.Is(err, ErrNotFound) {
		t.Fatalf("update foreign: %v", err)
	}
	must(s.UpdateRole(ctx, PolicyRole{ID: b.ID, OrgID: org, Name: "b2", Rules: rules[:1], Parents: []string{"admin"}}))
	roles, err := s.Roles(ctx, org)
	must(err)
	if len(roles) != 2 || roles[0].ID != a.ID || roles[0].Description != "d" || len(roles[0].Rules) != 2 || roles[0].Rules[1].Conditions[0].Values[0] != "prod" ||
		roles[1].Name != "b2" || len(roles[1].Rules) != 1 || !slices.Equal(roles[1].Parents, []string{"admin"}) {
		t.Fatalf("roles: %+v", roles)
	}

	// Chains deeper than maxRoleDepth are refused.
	prev := b.ID
	for i := range maxRoleDepth - 1 {
		r, err := s.CreateRole(ctx, PolicyRole{OrgID: org, Name: "chain" + strconv.Itoa(i), Parents: []string{prev.String()}})
		must(err)
		prev = r.ID
	}
	if _, err := s.CreateRole(ctx, PolicyRole{OrgID: org, Name: "too deep", Parents: []string{prev.String()}}); !errors.Is(err, ErrInvalid) {
		t.Fatalf("depth: %v", err)
	}
	must(s.UpdateRole(ctx, PolicyRole{ID: b.ID, OrgID: org, Name: "b2"}))

	bu, err := s.CreateAccountBinding(ctx, AccountBinding{AccountID: acc, UserID: user, RoleID: &a.ID})
	must(err)
	if _, err := s.CreateAccountBinding(ctx, AccountBinding{AccountID: acc, UserID: user, RoleID: &a.ID}); !errors.Is(err, ErrConflict) {
		t.Fatalf("duplicate binding: %v", err)
	}
	if _, err := s.CreateAccountBinding(ctx, AccountBinding{AccountID: acc, UserID: outsider, Builtin: "member"}); !errors.Is(err, ErrNotMember) {
		t.Fatalf("outsider: %v", err)
	}
	if _, err := s.CreateAccountBinding(ctx, AccountBinding{AccountID: acc, UserID: user, RoleID: &foreign.ID}); !errors.Is(err, ErrInvalid) {
		t.Fatalf("foreign role binding: %v", err)
	}
	if _, err := s.CreateAccountBinding(ctx, AccountBinding{AccountID: acc, UserID: user, Builtin: "viewer"}); err != nil {
		t.Fatal(err)
	}
	bs, err := s.AccountBindings(ctx, acc)
	must(err)
	if len(bs) != 2 || bs[0].ID != bu.ID || *bs[0].RoleID != a.ID || bs[1].Builtin != "viewer" {
		t.Fatalf("bindings: %+v", bs)
	}
	if err := s.DeleteRole(ctx, orgB, a.ID); !errors.Is(err, ErrNotFound) {
		t.Fatalf("delete via other org: %v", err)
	}
	must(s.DeleteRole(ctx, org, a.ID))
	if bs, _ := s.AccountBindings(ctx, acc); len(bs) != 1 {
		t.Fatalf("bindings survive role delete: %+v", bs)
	}
	if _, err := s.DeleteAccountBinding(ctx, acc, bu.ID); !errors.Is(err, ErrNotFound) {
		t.Fatalf("delete gone binding: %v", err)
	}
}
