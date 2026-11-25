package store

import (
	"context"
	"errors"
	"slices"
	"strconv"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/asterism-dev/observatory/internal/authz"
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

func TestPolicySnapshot(t *testing.T) {
	ctx := context.Background()
	pool := dbtest.New(t)
	s := New(pool)
	var org, user, team, emptyTeam, parent, child uuid.UUID
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	must(pool.QueryRow(ctx, `INSERT INTO users (subject,email,name) VALUES ('s','e','n') RETURNING id`).Scan(&user))
	must(pool.QueryRow(ctx, `INSERT INTO orgs (name) VALUES ('o') RETURNING id`).Scan(&org))
	mustExec(ctx, t, pool, `INSERT INTO memberships (org_id,user_id,role) VALUES ($1,$2,'admin')`, org, user)
	must(pool.QueryRow(ctx, `INSERT INTO teams (org_id,name) VALUES ($1,'t') RETURNING id`, org).Scan(&team))
	mustExec(ctx, t, pool, `INSERT INTO team_members (team_id,user_id,admin) VALUES ($1,$2,true)`, team, user)
	must(pool.QueryRow(ctx, `INSERT INTO teams (org_id,name) VALUES ($1,'empty') RETURNING id`, org).Scan(&emptyTeam))
	must(pool.QueryRow(ctx, `INSERT INTO roles (org_id,name,description) VALUES ($1,'parent','pd') RETURNING id`, org).Scan(&parent))
	must(pool.QueryRow(ctx, `INSERT INTO roles (org_id,name) VALUES ($1,'child') RETURNING id`, org).Scan(&child))
	mustExec(ctx, t, pool, `INSERT INTO role_rules (role_id,position,effect,object,action) VALUES
		($1,1,'deny','vms/*','vm:delete'), ($1,0,'allow','vms','vm:read')`, child)
	mustExec(ctx, t, pool, `INSERT INTO role_parents (role_id,parent_builtin) VALUES ($1,'member')`, parent)
	mustExec(ctx, t, pool, `INSERT INTO role_parents (role_id,parent_role) VALUES ($1,$2)`, child, parent)
	mustExec(ctx, t, pool, `INSERT INTO role_bindings (org_id,subject,role_id) VALUES ($1,$2,$3)`, org, authz.TeamSubject(team), child)

	p, err := s.PolicySnapshot(ctx)
	must(err)
	if len(p.Memberships) != 1 || p.Memberships[0] != (authz.MemberRole{OrgID: org, UserID: user, Role: "admin"}) {
		t.Errorf("memberships: %+v", p.Memberships)
	}
	if len(p.TeamMembers) != 1 || p.TeamMembers[0] != (authz.TeamMember{OrgID: org, TeamID: team, UserID: user, Admin: true}) {
		t.Errorf("team members: %+v", p.TeamMembers)
	}
	if len(p.Teams) != 2 || !slices.Contains(p.Teams, authz.TeamRef{OrgID: org, ID: emptyTeam}) {
		t.Errorf("teams: %+v", p.Teams)
	}
	if len(p.Bindings) != 1 || p.Bindings[0] != (authz.Binding{OrgID: org, Subject: authz.TeamSubject(team), RoleID: child}) {
		t.Errorf("bindings: %+v", p.Bindings)
	}
	if len(p.Roles) != 2 {
		t.Fatalf("roles: %+v", p.Roles)
	}
	for _, r := range p.Roles {
		switch r.ID {
		case parent:
			if r.OrgID != org || r.Name != "parent" || r.Description != "pd" || len(r.Rules) != 0 ||
				len(r.Parents) != 1 || r.Parents[0] != "member" {
				t.Errorf("parent role: %+v", r)
			}
		case child:
			want := []authz.Rule{{Effect: authz.Allow, Object: "vms", Action: "vm:read"}, {Effect: authz.Deny, Object: "vms/*", Action: "vm:delete"}}
			if len(r.Rules) != 2 || r.Rules[0] != want[0] || r.Rules[1] != want[1] {
				t.Errorf("child rules not ordered by position: %+v", r.Rules)
			}
			if len(r.Parents) != 1 || r.Parents[0] != parent.String() {
				t.Errorf("child parents: %+v", r.Parents)
			}
		default:
			t.Errorf("unexpected role %s", r.ID)
		}
	}
}

func TestPolicySnapshotSeesOwnTransaction(t *testing.T) {
	ctx := context.Background()
	pool := dbtest.New(t)
	s := New(pool)
	var org uuid.UUID
	if err := pool.QueryRow(ctx, `INSERT INTO orgs (name) VALUES ('o') RETURNING id`).Scan(&org); err != nil {
		t.Fatal(err)
	}
	err := s.InTx(ctx, func(tx *Store) error {
		mustExec(ctx, t, tx.q, `INSERT INTO roles (org_id,name) VALUES ($1,'r')`, org)
		p, err := tx.PolicySnapshot(ctx)
		if err != nil {
			return err
		}
		if len(p.Roles) != 1 {
			t.Errorf("tx snapshot missed uncommitted role: %+v", p.Roles)
		}
		outside, err := s.PolicySnapshot(ctx)
		if err != nil {
			return err
		}
		if len(outside.Roles) != 0 {
			t.Errorf("outside snapshot saw uncommitted role: %+v", outside.Roles)
		}
		return nil
	})
	if err != nil {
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
