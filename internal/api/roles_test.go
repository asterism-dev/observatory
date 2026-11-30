package api

import (
	"slices"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/asterism-dev/observatory/internal/store"
)

func rolesPath(org uuid.UUID) string { return "/api/orgs/" + org.String() + "/roles" }

func rolePath(org, role uuid.UUID) string { return rolesPath(org) + "/" + role.String() }

func (e *env) createRole(tok string, org uuid.UUID, body string) uuid.UUID {
	e.t.Helper()
	rec := e.send("POST", rolesPath(org), tok, body)
	if rec.Code != 201 {
		e.t.Fatalf("create role: %d %s", rec.Code, rec.Body.String())
	}
	var got struct{ ID uuid.UUID }
	decode(e.t, rec, &got)
	return got.ID
}

func (e *env) roleCount(org uuid.UUID) int {
	e.t.Helper()
	var n int
	if err := e.pool.QueryRow(e.t.Context(), `SELECT count(*) FROM roles WHERE org_id = $1`, org).Scan(&n); err != nil {
		e.t.Fatal(err)
	}
	return n
}

type roleJSONT struct {
	ID          uuid.UUID
	Key, Name   string
	Description string
	Builtin     bool
	Rules       []struct {
		Effect             string
		Actions, Resources []string
	}
	Parents []string
}

func TestRoleCRUDAndAudit(t *testing.T) {
	e := newEnv(t)
	owner, ownerTok := e.user("alice")
	member, memberTok := e.user("bob")
	org := e.createOrg(ownerTok, "Acme")
	e.addMember(org, member, store.RoleMember)

	for _, body := range []string{
		`{"name":"x","description":"a\u0000b"}`,
		`{"name":"x","parents":["owner"]}`,
		`{"name":"x","rules":[` + strings.Repeat(`{"effect":"allow","actions":["compute:vm:read"],"resources":["obs:*:*:*"]},`, 200) + `{"effect":"allow","actions":["compute:vm:read"],"resources":["obs:*:*:*"]}]}`,
		`nope`,
	} {
		if rec := e.send("POST", rolesPath(org), ownerTok, body); rec.Code != 400 {
			t.Fatalf("%s: %d %s", body, rec.Code, rec.Body.String())
		}
	}
	if e.roleCount(org) != 0 {
		t.Fatal("invalid role stored")
	}

	rec := e.send("POST", rolesPath(org), ownerTok, `{"name":" vm reader ","description":"reads","rules":[{"effect":"allow","actions":["compute:vm:*"],"resources":["obs:compute:${account}:vm/*"]}],"parents":["member"]}`)
	var created roleJSONT
	decode(t, rec, &created)
	if rec.Code != 201 || created.Name != "vm reader" || created.Description != "reads" || !slices.Equal(created.Parents, []string{"member"}) ||
		len(created.Rules) != 1 || !slices.Equal(created.Rules[0].Actions, []string{"compute:vm:*"}) {
		t.Fatalf("create: %d %s", rec.Code, rec.Body.String())
	}
	if es := e.audit(store.ActionRoleCreate); len(es) != 1 || es[0].Result != store.ResultAllowed || es[0].ActorID != owner.ID.String() || es[0].Resource != "org/roles/"+created.ID.String() {
		t.Fatalf("create audit: %+v", es)
	}

	var list []roleJSONT
	rec = e.do("GET", rolesPath(org), memberTok)
	decode(t, rec, &list)
	if rec.Code != 200 || len(list) != 4 || !list[2].Builtin || list[2].Key != "admin" || len(list[2].Rules) == 0 || list[3].ID != created.ID || list[3].Builtin {
		t.Fatalf("list: %d %s", rec.Code, rec.Body.String())
	}

	if rec := e.send("PUT", rolePath(org, created.ID), ownerTok, `{"name":"lead","rules":[{"effect":"deny","actions":["compute:vm:delete"],"resources":["obs:*:*:*"]}],"parents":[]}`); rec.Code != 204 {
		t.Fatalf("update: %d %s", rec.Code, rec.Body.String())
	}
	decode(t, e.do("GET", rolesPath(org), ownerTok), &list)
	if got := list[3]; got.Name != "lead" || got.Description != "" || len(got.Rules) != 1 || got.Rules[0].Effect != "deny" || got.Parents == nil || len(got.Parents) != 0 {
		t.Fatalf("after update: %+v", got)
	}
	if es := e.audit(store.ActionRoleUpdate); len(es) != 1 || es[0].Result != store.ResultAllowed || es[0].Details["name"] != "lead" {
		t.Fatalf("update audit: %+v", es)
	}
	if rec := e.send("PUT", rolePath(org, uuid.New()), ownerTok, `{"name":"y"}`); rec.Code != 404 {
		t.Fatalf("update unknown: %d", rec.Code)
	}
	if rec := e.do("DELETE", rolePath(org, created.ID), memberTok); rec.Code != 403 {
		t.Fatalf("member delete: %d", rec.Code)
	}
	if rec := e.do("DELETE", rolePath(org, created.ID), ownerTok); rec.Code != 204 {
		t.Fatalf("delete: %d %s", rec.Code, rec.Body.String())
	}
	if rec := e.do("DELETE", rolePath(org, created.ID), ownerTok); rec.Code != 404 {
		t.Fatalf("delete again: %d", rec.Code)
	}
}

func TestRoleParentCycleRejected(t *testing.T) {
	e := newEnv(t)
	_, ownerTok := e.user("alice")
	org := e.createOrg(ownerTok, "Acme")
	a := e.createRole(ownerTok, org, `{"name":"a"}`)
	b := e.createRole(ownerTok, org, `{"name":"b","parents":["`+a.String()+`"]}`)
	c := e.createRole(ownerTok, org, `{"name":"c","parents":["`+b.String()+`"]}`)
	for _, parent := range []uuid.UUID{a, b, c} {
		if rec := e.send("PUT", rolePath(org, a), ownerTok, `{"name":"a","parents":["`+parent.String()+`"]}`); rec.Code != 409 {
			t.Fatalf("parent %s: %d %s", parent, rec.Code, rec.Body.String())
		}
	}
	if rec := e.send("PUT", rolePath(org, c), ownerTok, `{"name":"c","parents":["`+a.String()+`","viewer"]}`); rec.Code != 204 {
		t.Fatalf("non-cyclic: %d %s", rec.Code, rec.Body.String())
	}
}

func TestRoleParentFromOtherOrgRejected(t *testing.T) {
	e := newEnv(t)
	_, ownerTok := e.user("alice")
	_, otherTok := e.user("mallory")
	org := e.createOrg(ownerTok, "Acme")
	orgB := e.createOrg(otherTok, "Evil")
	foreign := e.createRole(otherTok, orgB, `{"name":"x"}`)
	mine := e.createRole(ownerTok, org, `{"name":"mine"}`)

	rec := e.send("POST", rolesPath(org), ownerTok, `{"name":"y","parents":["`+foreign.String()+`"]}`)
	if rec.Code != 400 || strings.Contains(rec.Body.String(), orgB.String()) {
		t.Fatalf("create: %d %s", rec.Code, rec.Body.String())
	}
	if rec := e.send("PUT", rolePath(org, mine), ownerTok, `{"name":"mine","parents":["`+foreign.String()+`"]}`); rec.Code != 400 {
		t.Fatalf("update: %d", rec.Code)
	}
	if rec := e.send("PUT", rolePath(org, foreign), ownerTok, `{"name":"hijack"}`); rec.Code != 404 {
		t.Fatalf("update foreign role: %d", rec.Code)
	}
	if rec := e.do("DELETE", rolePath(org, foreign), ownerTok); rec.Code != 404 {
		t.Fatalf("delete foreign role: %d", rec.Code)
	}
	if e.roleCount(org) != 1 || e.roleCount(orgB) != 1 {
		t.Fatal("roles changed")
	}
}

// Custom roles are account roles now: none of them reaches org administration.
func TestCustomRoleGrantsNoOrgAdministration(t *testing.T) {
	e := newEnv(t)
	_, ownerTok := e.user("alice")
	member, memberTok := e.user("bob")
	org := e.createOrg(ownerTok, "Acme")
	e.addMember(org, member, store.RoleMember)
	e.bindRole(e.orgAccount(org), member, e.customRole(org, "all", "allow", "*", "obs:*:*:*"))
	if rec := e.do("GET", "/api/orgs/"+org.String()+"/audit", memberTok); rec.Code != 403 {
		t.Fatalf("audit: %d", rec.Code)
	}
	if rec := e.send("POST", rolesPath(org), memberTok, `{"name":"x"}`); rec.Code != 403 {
		t.Fatalf("role write: %d", rec.Code)
	}
}

func TestBindRoleAppliesImmediately(t *testing.T) {
	e := newEnv(t)
	_, ownerTok := e.user("alice")
	member, memberTok := e.user("bob")
	org := e.createOrg(ownerTok, "Acme")
	e.addMember(org, member, store.RoleMember)
	acc := e.orgAccount(org)
	role := e.createRole(ownerTok, org, `{"name":"nodes","rules":[{"effect":"allow","actions":["compute:node:create"],"resources":["obs:compute:${account}:node/*"]}]}`)
	if rec := e.send("POST", accPath(acc, "/bindings"), ownerTok, `{"userId":"`+member.ID.String()+`","roleId":"`+role.String()+`"}`); rec.Code != 201 {
		t.Fatalf("bind: %d %s", rec.Code, rec.Body.String())
	}
	var me struct {
		Accounts []struct {
			ID          string
			Permissions []string
		}
	}
	decode(t, e.do("GET", "/api/me", memberTok), &me)
	i := slices.IndexFunc(me.Accounts, func(a struct {
		ID          string
		Permissions []string
	}) bool {
		return a.ID == acc.String()
	})
	if i < 0 || !slices.Contains(me.Accounts[i].Permissions, "compute:node:create") {
		t.Fatalf("binding not effective: %+v", me)
	}
}

// Deny-carrying roles decide what others may not do: account admins can't bind them, admins can't lift their own.
func TestDenyBindingsNeedOrgAdmins(t *testing.T) {
	e := newEnv(t)
	_, ownerTok := e.user("alice")
	admin, adminTok := e.user("bob")
	accAdmin, accAdminTok := e.user("carol")
	target, _ := e.user("dave")
	org := e.createOrg(ownerTok, "Acme")
	e.addMember(org, admin, store.RoleAdmin)
	e.addMember(org, accAdmin, store.RoleMember)
	e.addMember(org, target, store.RoleMember)
	acc := e.orgAccount(org)
	e.bindAccount(acc, accAdmin, "admin")
	deny := e.customRole(org, "no-delete", "deny", "compute:vm:delete", "obs:*:*:*")
	bind := func(tok string, u store.User) (int, string) {
		rec := e.send("POST", accPath(acc, "/bindings"), tok, `{"userId":"`+u.ID.String()+`","roleId":"`+deny.String()+`"}`)
		var got struct{ ID string }
		decode(t, rec, &got)
		return rec.Code, got.ID
	}
	if code, _ := bind(accAdminTok, target); code != 403 {
		t.Fatalf("account admin binds deny: %d", code)
	}
	if es := e.audit("iam:binding:create"); len(es) != 1 || es[0].Result != store.ResultDenied {
		t.Fatalf("denied audit: %+v", es)
	}
	code, _ := bind(adminTok, target)
	if code != 201 {
		t.Fatalf("org admin binds deny: %d", code)
	}
	_, own := bind(ownerTok, admin)
	if rec := e.do("DELETE", accPath(acc, "/bindings/"+own), adminTok); rec.Code != 403 {
		t.Fatalf("admin lifts own deny: %d", rec.Code)
	}
	if rec := e.do("DELETE", accPath(acc, "/bindings/"+own), ownerTok); rec.Code != 204 {
		t.Fatalf("owner lifts: %d", rec.Code)
	}
}

// Grant checks read the transaction's state, not the possibly stale in-memory rights.
func TestGrantChecksSeeUnreloadedState(t *testing.T) {
	e := newEnv(t)
	_, ownerTok := e.user("alice")
	bob, bobTok := e.user("bob")
	carol, _ := e.user("carol")
	org := e.createOrg(ownerTok, "Acme")
	e.addMember(org, bob, store.RoleMember)
	e.addMember(org, carol, store.RoleMember)
	acc := e.orgAccount(org)
	e.bindAccount(acc, bob, "admin")
	role := e.customRole(org, "no-iam", "deny", "iam:share:*", "obs:*:*:*")
	e.exec(`INSERT INTO account_bindings (account_id, user_id, role_id) VALUES ($1, $2, $3)`, acc, bob.ID, role)
	if rec := e.send("POST", accPath(acc, "/bindings"), bobTok, `{"userId":"`+carol.ID.String()+`","builtin":"admin"}`); rec.Code != 403 {
		t.Fatalf("grant with unreloaded deny: %d %s", rec.Code, rec.Body.String())
	}
}

// A deny bound to an org admin may only be lifted by an owner, whether through the binding or the role itself.
func TestAdminCannotLiftOwnDenyThroughRole(t *testing.T) {
	e := newEnv(t)
	_, ownerTok := e.user("alice")
	admin, adminTok := e.user("bob")
	org := e.createOrg(ownerTok, "Acme")
	e.addMember(org, admin, store.RoleAdmin)
	deny := `{"name":"no-delete","rules":[{"effect":"deny","actions":["compute:vm:delete"],"resources":["obs:*:*:*"]}]}`
	role := e.createRole(ownerTok, org, deny)
	other := e.createRole(ownerTok, org, `{"name":"other","rules":[{"effect":"deny","actions":["compute:vm:delete"],"resources":["obs:*:*:*"]}]}`)
	e.bindRole(e.orgAccount(org), admin, role)
	lifted := `{"name":"no-delete","rules":[]}`
	if rec := e.send("PUT", rolePath(org, role), adminTok, lifted); rec.Code != 403 {
		t.Fatalf("admin strips own deny: %d %s", rec.Code, rec.Body.String())
	}
	if rec := e.do("DELETE", rolePath(org, role), adminTok); rec.Code != 403 {
		t.Fatalf("admin deletes own deny role: %d %s", rec.Code, rec.Body.String())
	}
	if rec := e.send("PUT", rolePath(org, other), adminTok, `{"name":"other","rules":[]}`); rec.Code != 204 {
		t.Fatalf("admin edits a role not bound to them: %d %s", rec.Code, rec.Body.String())
	}
	if rec := e.send("PUT", rolePath(org, role), ownerTok, lifted); rec.Code != 204 {
		t.Fatalf("owner lifts: %d %s", rec.Code, rec.Body.String())
	}
}
