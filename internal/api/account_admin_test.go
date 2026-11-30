package api

import (
	"context"
	"slices"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/asterism-dev/observatory/internal/store"
)

func accountsPath(org uuid.UUID) string { return "/api/orgs/" + org.String() + "/accounts" }

func accPath(acc uuid.UUID, rest string) string { return "/api/accounts/" + acc.String() + rest }

func (e *env) createAccount(tok string, org uuid.UUID, name string) uuid.UUID {
	e.t.Helper()
	rec := e.send("POST", accountsPath(org), tok, `{"name":"`+name+`"}`)
	if rec.Code != 201 {
		e.t.Fatalf("create account: %d %s", rec.Code, rec.Body.String())
	}
	var got struct{ ID uuid.UUID }
	decode(e.t, rec, &got)
	return got.ID
}

// customRole inserts a role of org with one rule on one action and resource.
func (e *env) customRole(org uuid.UUID, name, effect, action, resource string) uuid.UUID {
	e.t.Helper()
	var role uuid.UUID
	if err := e.pool.QueryRow(context.Background(), `INSERT INTO roles (org_id, name) VALUES ($1, $2) RETURNING id`, org, name).Scan(&role); err != nil {
		e.t.Fatal(err)
	}
	e.exec(`INSERT INTO policy_rules (role_id, position, effect, actions, resources) VALUES ($1, 0, $2, $3, $4)`, role, effect, []string{action}, []string{resource})
	return role
}

func (e *env) bindRole(acc uuid.UUID, u store.User, role uuid.UUID) {
	e.t.Helper()
	e.exec(`INSERT INTO account_bindings (account_id, user_id, role_id) VALUES ($1, $2, $3)`, acc, u.ID, role)
	e.reloadIAM()
}

func (e *env) bindingsOf(u store.User) []string {
	e.t.Helper()
	rows, err := e.pool.Query(context.Background(), `SELECT a.name || ':' || coalesce(b.builtin, b.role_id::text) FROM account_bindings b JOIN accounts a ON a.id = b.account_id WHERE b.user_id = $1 ORDER BY 1`, u.ID)
	if err != nil {
		e.t.Fatal(err)
	}
	defer rows.Close()
	out := []string{}
	for rows.Next() {
		var s string
		if err := rows.Scan(&s); err != nil {
			e.t.Fatal(err)
		}
		out = append(out, s)
	}
	return out
}

func TestAccountCRUD(t *testing.T) {
	e := newEnv(t)
	owner, ownerTok := e.user("alice")
	admin, adminTok := e.user("bob")
	member, memberTok := e.user("carol")
	_, strangerTok := e.user("dave")
	org := e.createOrg(ownerTok, "Acme")
	e.addMember(org, admin, store.RoleAdmin)
	e.addMember(org, member, store.RoleMember)

	ml := e.createAccount(ownerTok, org, "ml")
	if es := e.audit(store.ActionAccountCreate); len(es) != 1 || es[0].Resource != "account/"+ml.String() || *es[0].OrgID != org {
		t.Fatalf("audit: %+v", es)
	}
	e.createAccount(adminTok, org, "web")
	if rec := e.send("POST", accountsPath(org), memberTok, `{"name":"x"}`); rec.Code != 403 {
		t.Fatalf("member creates: %d", rec.Code)
	}
	if rec := e.send("POST", accountsPath(org), ownerTok, `{"name":"ml"}`); rec.Code != 409 {
		t.Fatalf("duplicate: %d", rec.Code)
	}
	for _, body := range []string{`{"name":""}`, `{"name":"a\u0000b"}`, `nope`} {
		if rec := e.send("POST", accountsPath(org), ownerTok, body); rec.Code != 400 {
			t.Fatalf("%s: %d", body, rec.Code)
		}
	}
	if rec := e.send("POST", accountsPath(org), strangerTok, `{"name":"x"}`); rec.Code != 404 {
		t.Fatalf("stranger: %d", rec.Code)
	}

	var list []struct{ ID, Name string }
	decode(t, e.do("GET", accountsPath(org), memberTok), &list)
	if len(list) != 3 || list[0].Name != "default" || list[1].Name != "ml" || list[2].Name != "web" {
		t.Fatalf("list: %+v", list)
	}
	var me struct{ Accounts []struct{ ID, Role string } }
	decode(t, e.do("GET", "/api/me", ownerTok), &me)
	if !slices.ContainsFunc(me.Accounts, func(a struct{ ID, Role string }) bool { return a.ID == ml.String() && a.Role == "admin" }) {
		t.Fatalf("owner lacks the new account: %+v", me.Accounts)
	}

	path := accountsPath(org) + "/" + ml.String()
	if rec := e.send("PATCH", path, memberTok, `{"name":"ml2"}`); rec.Code != 403 {
		t.Fatalf("member renames: %d", rec.Code)
	}
	if rec := e.send("PATCH", path, adminTok, `{"name":"ml2"}`); rec.Code != 200 || !strings.Contains(rec.Body.String(), `"name":"ml2"`) {
		t.Fatalf("rename: %d %s", rec.Code, rec.Body.String())
	}
	if rec := e.send("PATCH", path, adminTok, `{"name":"web"}`); rec.Code != 409 {
		t.Fatalf("rename clash: %d", rec.Code)
	}
	// The image resolver reads these qualifiers as the platform account.
	for _, name := range []string{"platform", "observatory"} {
		if rec := e.send("POST", accountsPath(org), ownerTok, `{"name":"`+name+`"}`); rec.Code != 400 || !strings.Contains(rec.Body.String(), "reserved") {
			t.Fatalf("create %s: %d %s", name, rec.Code, rec.Body)
		}
		if rec := e.send("PATCH", path, ownerTok, `{"name":"`+name+`"}`); rec.Code != 400 || !strings.Contains(rec.Body.String(), "reserved") {
			t.Fatalf("rename to %s: %d %s", name, rec.Code, rec.Body)
		}
	}
	def := e.orgAccount(org)
	if rec := e.send("PATCH", accountsPath(org)+"/"+def.String(), ownerTok, `{"name":"main"}`); rec.Code != 409 {
		t.Fatalf("rename default: %d", rec.Code)
	}
	if rec := e.do("DELETE", accountsPath(org)+"/"+def.String(), ownerTok); rec.Code != 409 {
		t.Fatalf("delete default: %d", rec.Code)
	}
	if rec := e.do("DELETE", path, memberTok); rec.Code != 403 {
		t.Fatalf("member deletes: %d", rec.Code)
	}
	other := e.createOrg(strangerTok, "Other")
	if rec := e.do("DELETE", accountsPath(other)+"/"+ml.String(), strangerTok); rec.Code != 404 {
		t.Fatalf("foreign org path: %d", rec.Code)
	}
	if rec := e.do("DELETE", path, ownerTok); rec.Code != 204 {
		t.Fatalf("delete: %d %s", rec.Code, rec.Body.String())
	}
	decode(t, e.do("GET", accountsPath(org), ownerTok), &list)
	if len(list) != 2 {
		t.Fatalf("after delete: %+v", list)
	}
	if es := e.audit(store.ActionAccountDelete); len(es) != 1 || es[0].Result != store.ResultAllowed || es[0].ActorID != owner.ID.String() {
		t.Fatalf("delete audit: %+v", es)
	}

	// The owner of a personal org may add accounts there too.
	e.createAccount(ownerTok, e.personalOrg(owner), "side")
}

func TestNewAccountGetsDefaultShare(t *testing.T) {
	e := newEnv(t)
	_, ownerTok := e.user("alice")
	org := e.createOrg(ownerTok, "Acme")
	ml := e.createAccount(ownerTok, org, "ml")
	var (
		owner              uuid.UUID
		grantees           []uuid.UUID
		actions, resources []string
	)
	if err := e.pool.QueryRow(context.Background(), `SELECT owner_account_id, grantees, actions, resources FROM account_shares WHERE $1 = ANY(grantees)`, ml).
		Scan(&owner, &grantees, &actions, &resources); err != nil {
		t.Fatal(err)
	}
	if owner != e.orgAccount(org) || !slices.Equal(grantees, []uuid.UUID{ml}) || !slices.Equal(resources, []string{"obs:*:${account}:*"}) ||
		!slices.Equal(actions, []string{"compute:node:use", "compute:network:use", "images:image:use", "secrets:env:use", "integrations:integration:use"}) {
		t.Fatalf("share: %v %v %v %v", owner, grantees, actions, resources)
	}
	if rec := e.do("DELETE", accountsPath(org)+"/"+ml.String(), ownerTok); rec.Code != 204 {
		t.Fatalf("delete: %d", rec.Code)
	}
	var n int
	if err := e.pool.QueryRow(context.Background(), `SELECT count(*) FROM account_shares WHERE $1 = ANY(grantees) OR grantees = '{}'`, ml).Scan(&n); err != nil || n != 0 {
		t.Fatalf("share left after delete: %d %v", n, err)
	}
}

func TestDeleteAccountRefusedWhenNotEmpty(t *testing.T) {
	e := newEnv(t)
	owner, ownerTok := e.user("alice")
	org := e.createOrg(ownerTok, "Acme")
	ml := e.createAccount(ownerTok, org, "ml")
	v, err := e.store.CreateEnvVar(context.Background(), store.EnvVar{OrgID: org, AccountID: ml, Kind: store.EnvSecret, Name: "A", CreatedBy: owner.ID, UpdatedBy: owner.ID}, "x")
	if err != nil {
		t.Fatal(err)
	}
	path := accountsPath(org) + "/" + ml.String()
	if rec := e.do("DELETE", path, ownerTok); rec.Code != 409 {
		t.Fatalf("delete non-empty: %d %s", rec.Code, rec.Body.String())
	}
	e.exec(`DELETE FROM env_vars WHERE id = $1`, v.ID)
	e.exec(`INSERT INTO dashboards (org_id, account_id, name, created_by) VALUES ($1, $2, 'd', $3)`, org, ml, owner.ID)
	if rec := e.do("DELETE", path, ownerTok); rec.Code != 409 {
		t.Fatalf("delete with dashboard: %d %s", rec.Code, rec.Body.String())
	}
	e.exec(`DELETE FROM dashboards WHERE account_id = $1`, ml)
	if rec := e.do("DELETE", path, ownerTok); rec.Code != 204 {
		t.Fatalf("delete empty: %d %s", rec.Code, rec.Body.String())
	}
}

func TestBindingEscalationRefused(t *testing.T) {
	e := newEnv(t)
	_, ownerTok := e.user("alice")
	bob, bobTok := e.user("bob")
	carol, carolTok := e.user("carol")
	dave, daveTok := e.user("dave")
	outsider, _ := e.user("erin")
	iamer, iamerTok := e.user("frank")
	orgAdmin, orgAdminTok := e.user("gina")
	org := e.createOrg(ownerTok, "Acme")
	for _, u := range []store.User{bob, carol, dave, iamer} {
		e.addMember(org, u, store.RoleMember)
	}
	e.addMember(org, orgAdmin, store.RoleAdmin)
	ml := e.createAccount(ownerTok, org, "ml")
	e.bindAccount(ml, bob, "admin")
	binder := e.customRole(org, "binder", "allow", "iam:binding:*", "obs:iam:${account}:*")
	e.bindRole(ml, dave, binder)
	e.bindRole(ml, iamer, e.customRole(org, "iam", "allow", "iam:*", "obs:iam:${account}:*"))
	wide := e.customRole(org, "wide", "allow", "iam:*", "obs:iam:*:*")
	path := accPath(ml, "/bindings")
	body := func(u store.User, kind, v string) string {
		return `{"userId":"` + u.ID.String() + `","` + kind + `":"` + v + `"}`
	}

	if rec := e.send("POST", path, daveTok, body(carol, "builtin", "admin")); rec.Code != 403 {
		t.Fatalf("binder grants admin: %d %s", rec.Code, rec.Body.String())
	}
	// A built-in role grants what it holds: binding rights alone hand out none of it.
	for _, builtin := range []string{"viewer", "member"} {
		if rec := e.send("POST", path, daveTok, body(carol, "builtin", builtin)); rec.Code != 403 {
			t.Fatalf("binder grants %s: %d %s", builtin, rec.Code, rec.Body.String())
		}
		if rec := e.send("POST", path, daveTok, body(dave, "builtin", builtin)); rec.Code != 403 {
			t.Fatalf("binder self-grants %s: %d %s", builtin, rec.Code, rec.Body.String())
		}
	}
	if rec := e.send("POST", path, iamerTok, body(iamer, "builtin", "admin")); rec.Code != 403 {
		t.Fatalf("iam holder self-grants admin: %d %s", rec.Code, rec.Body.String())
	}
	for _, builtin := range []string{"viewer", "member", "admin"} {
		if rec := e.send("POST", path, orgAdminTok, body(carol, "builtin", builtin)); rec.Code != 201 {
			t.Fatalf("org admin grants %s: %d %s", builtin, rec.Code, rec.Body.String())
		}
	}
	if rec := e.send("POST", path, bobTok, body(carol, "roleId", wide.String())); rec.Code != 403 {
		t.Fatalf("account admin grants wider role: %d %s", rec.Code, rec.Body.String())
	}
	if rec := e.send("POST", path, bobTok, body(carol, "builtin", "admin")); rec.Code != 409 {
		t.Fatalf("account admin grants admin again: %d %s", rec.Code, rec.Body.String())
	}
	if rec := e.send("POST", path, ownerTok, body(dave, "roleId", wide.String())); rec.Code != 201 {
		t.Fatalf("owner grants wide: %d %s", rec.Code, rec.Body.String())
	}
	if rec := e.send("POST", path, ownerTok, body(outsider, "builtin", "member")); rec.Code != 400 {
		t.Fatalf("non-member: %d %s", rec.Code, rec.Body.String())
	}
	for _, b := range []string{body(carol, "builtin", "boss"), `{"userId":"` + carol.ID.String() + `"}`,
		`{"userId":"` + carol.ID.String() + `","builtin":"member","roleId":"` + wide.String() + `"}`, body(carol, "roleId", uuid.NewString())} {
		if rec := e.send("POST", path, ownerTok, b); rec.Code != 400 && rec.Code != 404 {
			t.Fatalf("%s: %d", b, rec.Code)
		}
	}
	if rec := e.send("POST", path, carolTok, body(dave, "builtin", "viewer")); rec.Code != 201 {
		t.Fatalf("carol is admin in ml now: %d %s", rec.Code, rec.Body.String())
	}

	var list []struct {
		ID, UserID, Builtin string
		RoleID              *string
	}
	decode(t, e.do("GET", path, bobTok), &list)
	if len(list) != 8 {
		t.Fatalf("list: %+v", list)
	}
	if got := e.bindingsOf(carol); !slices.Equal(got, []string{"ml:admin", "ml:member", "ml:viewer"}) {
		t.Fatalf("carol: %v", got)
	}
	var id string
	for _, b := range list {
		if b.UserID == carol.ID.String() && b.Builtin == "member" {
			id = b.ID
		}
	}
	if rec := e.do("DELETE", path+"/"+id, bobTok); rec.Code != 204 {
		t.Fatalf("unbind: %d %s", rec.Code, rec.Body.String())
	}
	if rec := e.do("DELETE", path+"/"+id, bobTok); rec.Code != 404 {
		t.Fatalf("unbind twice: %d", rec.Code)
	}
	if es := e.audit("iam:binding:create"); len(es) == 0 || es[0].Resource != "obs:iam:"+ml.String()+":binding/"+list[len(list)-1].ID || es[0].Result != store.ResultAllowed {
		t.Fatalf("audit: %+v", es)
	}
}

// Built-in roles grant on every account's resources and are checked like any rule: resource scope and narrow denies count.
func TestBuiltinGrantNeedsScopeAndNoDeny(t *testing.T) {
	e := newEnv(t)
	_, ownerTok := e.user("alice")
	local, localTok := e.user("bob")
	restricted, restrictedTok := e.user("carol")
	target, _ := e.user("dave")
	org := e.createOrg(ownerTok, "Acme")
	for _, u := range []store.User{local, restricted, target} {
		e.addMember(org, u, store.RoleMember)
	}
	acc := e.orgAccount(org)
	path := accPath(acc, "/bindings")
	e.bindRole(acc, local, e.customRole(org, "local", "allow", "*", "obs:*:${account}:*"))
	if rec := e.send("POST", path, localTok, `{"userId":"`+local.ID.String()+`","builtin":"member"}`); rec.Code != 403 {
		t.Fatalf("own-account-only writer self-grants member: %d %s", rec.Code, rec.Body.String())
	}
	e.bindAccount(acc, restricted, "admin")
	e.bindRole(acc, restricted, e.customRole(org, "keep-prod", "deny", "compute:vm:delete", "obs:compute:${account}:vm/"+uuid.NewString()))
	if rec := e.send("POST", path, restrictedTok, `{"userId":"`+target.ID.String()+`","builtin":"member"}`); rec.Code != 403 {
		t.Fatalf("admin with a narrow deny grants member: %d %s", rec.Code, rec.Body.String())
	}
}

func TestShareWithinOrgOnly(t *testing.T) {
	e := newEnv(t)
	_, ownerTok := e.user("alice")
	bob, bobTok := e.user("bob")
	_, otherTok := e.user("carol")
	org := e.createOrg(ownerTok, "Acme")
	e.addMember(org, bob, store.RoleMember)
	ml := e.createAccount(ownerTok, org, "ml")
	e.bindAccount(ml, bob, "admin")
	def := e.orgAccount(org)
	foreign := e.orgAccount(e.createOrg(otherTok, "Other"))
	path := accPath(ml, "/shares")
	share := func(grantee uuid.UUID, rule string) string {
		return `{"grantees":["` + grantee.String() + `"],"rule":` + rule + `}`
	}
	useNodes := `{"effect":"allow","actions":["compute:node:use"],"resources":["obs:compute:${account}:node/*"]}`

	if rec := e.send("POST", path, bobTok, share(foreign, useNodes)); rec.Code != 400 {
		t.Fatalf("foreign grantee: %d %s", rec.Code, rec.Body.String())
	}
	if rec := e.send("POST", path, bobTok, share(ml, useNodes)); rec.Code != 400 {
		t.Fatalf("self grantee: %d", rec.Code)
	}
	for _, rule := range []string{`{"effect":"maybe","actions":["x"],"resources":["obs:*:*:*"]}`, `{"effect":"allow","actions":["compute:node:use"],"resources":["bad"]}`} {
		if rec := e.send("POST", path, bobTok, share(def, rule)); rec.Code != 400 {
			t.Fatalf("%s: %d", rule, rec.Code)
		}
	}
	if rec := e.send("POST", path, bobTok, share(def, `{"effect":"allow","actions":["iam:*"],"resources":["obs:iam:*:*"]}`)); rec.Code != 403 {
		t.Fatalf("escalating share: %d %s", rec.Code, rec.Body.String())
	}
	rec := e.send("POST", path, bobTok, share(def, useNodes))
	if rec.Code != 201 {
		t.Fatalf("share: %d %s", rec.Code, rec.Body.String())
	}
	var created struct {
		ID       string
		Grantees []string
	}
	decode(t, rec, &created)
	if !slices.Equal(created.Grantees, []string{def.String()}) {
		t.Fatalf("created: %s", rec.Body.String())
	}
	if rec := e.send("POST", path, ownerTok, share(def, `{"effect":"allow","actions":["iam:*"],"resources":["obs:iam:*:*"]}`)); rec.Code != 201 {
		t.Fatalf("owner exempt: %d %s", rec.Code, rec.Body.String())
	}
	if rec := e.send("PUT", path+"/"+created.ID, bobTok, share(foreign, useNodes)); rec.Code != 400 {
		t.Fatalf("update to foreign: %d", rec.Code)
	}
	if rec := e.send("PUT", path+"/"+created.ID, bobTok, share(def, `{"effect":"allow","actions":["compute:network:use"],"resources":["obs:compute:${account}:network/*"]}`)); rec.Code != 200 {
		t.Fatalf("update: %d %s", rec.Code, rec.Body.String())
	}
	var list []struct {
		ID   string
		Rule struct{ Actions []string }
	}
	decode(t, e.do("GET", path, bobTok), &list)
	if len(list) != 2 || list[0].ID != created.ID || !slices.Equal(list[0].Rule.Actions, []string{"compute:network:use"}) {
		t.Fatalf("list: %+v", list)
	}
	if rec := e.do("DELETE", path+"/"+created.ID, bobTok); rec.Code != 204 {
		t.Fatalf("delete: %d", rec.Code)
	}
	if rec := e.do("DELETE", accPath(def, "/shares/")+list[1].ID, ownerTok); rec.Code != 404 {
		t.Fatalf("delete via other account: %d", rec.Code)
	}
}

func TestRoleRulesValidated(t *testing.T) {
	e := newEnv(t)
	_, ownerTok := e.user("alice")
	member, memberTok := e.user("bob")
	org := e.createOrg(ownerTok, "Acme")
	e.addMember(org, member, store.RoleMember)
	path := rolesPath(org)

	for _, body := range []string{
		`{"name":"r","rules":[{"effect":"maybe","actions":["compute:vm:read"],"resources":["obs:*:*:*"]}]}`,
		`{"name":"r","rules":[{"effect":"allow","actions":["compute:vm:read"],"resources":[]}]}`,
		`{"name":"r","rules":[{"effect":"allow","actions":["compute:vm:read"],"resources":["vm/*"]}]}`,
		`{"name":"r","rules":[{"effect":"allow","actions":["compute:vm:read"],"resources":["obs:*:*:*"],"conditions":[{"op":"Nope","key":"k","values":["v"]}]}]}`,
		`{"name":"r","parents":["nope"]}`,
		`{"name":"r","parents":["` + uuid.NewString() + `"]}`,
		`{"name":""}`,
	} {
		if rec := e.send("POST", path, ownerTok, body); rec.Code != 400 {
			t.Fatalf("%s: %d %s", body, rec.Code, rec.Body.String())
		}
	}
	if rec := e.send("POST", path, memberTok, `{"name":"r"}`); rec.Code != 403 {
		t.Fatalf("member writes: %d", rec.Code)
	}
	a := e.createRole(ownerTok, org, `{"name":"a","description":"reads","parents":["viewer"],"rules":[{"effect":"allow","actions":["compute:vm:connect"],"resources":["obs:compute:${account}:vm/*"],"conditions":[{"op":"StringEquals","key":"obs:ResourceTag/env","values":["dev"]}]}]}`)
	b := e.createRole(ownerTok, org, `{"name":"b","parents":["`+a.String()+`"]}`)
	if rec := e.send("PUT", rolePath(org, a), ownerTok, `{"name":"a","parents":["`+b.String()+`"]}`); rec.Code != 409 {
		t.Fatalf("cycle: %d %s", rec.Code, rec.Body.String())
	}
	if rec := e.send("POST", path, ownerTok, `{"name":"a"}`); rec.Code != 409 {
		t.Fatalf("duplicate: %d", rec.Code)
	}

	var roles []struct {
		ID, Key, Name, Description string
		Builtin                    bool
		Parents                    []string
		Rules                      []struct {
			Effect, Actions any
			Conditions      []struct{ Op string }
		}
	}
	decode(t, e.do("GET", path, memberTok), &roles)
	if len(roles) != 5 || roles[0].Key != "viewer" || !roles[0].Builtin || roles[3].ID != a.String() || roles[3].Description != "reads" ||
		!slices.Equal(roles[3].Parents, []string{"viewer"}) || len(roles[3].Rules) != 1 || roles[3].Rules[0].Conditions[0].Op != "StringEquals" {
		t.Fatalf("list: %+v", roles)
	}
	var actions []string
	decode(t, e.do("GET", "/api/orgs/"+org.String()+"/actions", memberTok), &actions)
	if !slices.Contains(actions, "iam:binding:create") || !slices.Contains(actions, "compute:vm:read") {
		t.Fatalf("actions: %v", actions)
	}
	if rec := e.do("DELETE", rolePath(org, a), ownerTok); rec.Code != 204 {
		t.Fatalf("delete: %d", rec.Code)
	}
	if es := e.audit(store.ActionRoleDelete); len(es) != 1 || es[0].Result != store.ResultAllowed {
		t.Fatalf("audit: %+v", es)
	}
}

// An org admin holds iam:* only per account, so a role granting it org-wide may not be bound or widened by them.
func TestRoleUpdateEscalationRefused(t *testing.T) {
	e := newEnv(t)
	_, ownerTok := e.user("alice")
	admin, adminTok := e.user("bob")
	carol, _ := e.user("carol")
	org := e.createOrg(ownerTok, "Acme")
	e.addMember(org, admin, store.RoleAdmin)
	e.addMember(org, carol, store.RoleMember)
	role := e.createRole(adminTok, org, `{"name":"r","rules":[{"effect":"allow","actions":["compute:vm:read"],"resources":["obs:*:*:*"]}]}`)
	e.bindRole(e.orgAccount(org), carol, role)
	wide := `{"name":"r","rules":[{"effect":"allow","actions":["iam:*"],"resources":["obs:iam:*:*"]}]}`
	if rec := e.send("PUT", rolePath(org, role), adminTok, wide); rec.Code != 403 {
		t.Fatalf("admin widens bound role: %d %s", rec.Code, rec.Body.String())
	}
	if rec := e.send("PUT", rolePath(org, role), ownerTok, wide); rec.Code != 204 {
		t.Fatalf("owner widens: %d %s", rec.Code, rec.Body.String())
	}
}

func TestInviteAppliesBindings(t *testing.T) {
	e := newEnv(t)
	_, ownerTok := e.user("alice")
	admin, adminTok := e.user("bob")
	joiner, joinerTok := e.user("carol")
	plain, plainTok := e.user("dave")
	late, lateTok := e.user("erin")
	_, otherTok := e.user("frank")
	org := e.createOrg(ownerTok, "Acme")
	e.addMember(org, admin, store.RoleAdmin)
	ml := e.createAccount(ownerTok, org, "ml")
	foreign := e.orgAccount(e.createOrg(otherTok, "Other"))
	invites := "/api/orgs/" + org.String() + "/invites"
	accept := func(tok, token string) int {
		return e.send("POST", "/api/invites/accept", tok, `{"token":"`+token+`"}`).Code
	}
	inviteWith := func(tok, bindings string) string {
		rec := e.send("POST", invites, tok, `{"role":"member","bindings":`+bindings+`}`)
		if rec.Code != 201 {
			t.Fatalf("invite %s: %d %s", bindings, rec.Code, rec.Body.String())
		}
		var got struct{ Token string }
		decode(t, rec, &got)
		return got.Token
	}

	for _, b := range []string{`[{"account":"` + foreign.String() + `","builtin":"member"}]`, `[{"account":"` + ml.String() + `","builtin":"boss"}]`,
		`[{"account":"` + ml.String() + `"}]`, `[{"account":"` + ml.String() + `","roleId":"` + uuid.NewString() + `"}]`} {
		if rec := e.send("POST", invites, ownerTok, `{"role":"member","bindings":`+b+`}`); rec.Code != 400 {
			t.Fatalf("%s: %d %s", b, rec.Code, rec.Body.String())
		}
	}

	tok := inviteWith(ownerTok, `[{"account":"`+ml.String()+`","builtin":"admin"}]`)
	if code := accept(joinerTok, tok); code != 200 {
		t.Fatalf("accept: %d", code)
	}
	if got := e.bindingsOf(joiner); !slices.Equal(got, []string{"ml:admin"}) {
		t.Fatalf("joiner bindings: %v", got)
	}
	if code := accept(plainTok, e.invite(org, ownerTok, "member")); code != 200 {
		t.Fatalf("plain accept: %d", code)
	}
	if got := e.bindingsOf(plain); !slices.Equal(got, []string{"default:member"}) {
		t.Fatalf("plain bindings: %v", got)
	}
	var me struct{ Accounts []struct{ ID string } }
	decode(t, e.do("GET", "/api/me", joinerTok), &me)
	if !slices.ContainsFunc(me.Accounts, func(a struct{ ID string }) bool { return a.ID == ml.String() }) {
		t.Fatalf("joiner rights not reloaded: %+v", me)
	}

	// The inviter must still be able to grant the bindings at accept time.
	reader := e.customRole(org, "reader", "allow", "compute:vm:read", "obs:*:*:*")
	held := inviteWith(adminTok, `[{"account":"`+ml.String()+`","roleId":"`+reader.String()+`"}]`)
	e.bindRole(ml, admin, e.customRole(org, "no-read", "deny", "compute:vm:read", "obs:*:*:*"))
	if code := accept(lateTok, held); code != 400 {
		t.Fatalf("inviter lost the right: %d", code)
	}
	if e.role(org, late) != "" || len(e.bindingsOf(late)) != 0 {
		t.Fatal("late joined")
	}
}

func TestLimitsListAccounts(t *testing.T) {
	e := newEnv(t)
	_, rootTok := e.user("root")
	_, ownerTok := e.user("alice")
	admin, adminTok := e.user("bob")
	member, memberTok := e.user("carol")
	org := e.createOrg(ownerTok, "Acme")
	e.addMember(org, admin, store.RoleAdmin)
	e.addMember(org, member, store.RoleMember)
	ml := e.createAccount(ownerTok, org, "ml")
	e.bindAccount(ml, member, "admin")
	base := "/api/orgs/" + org.String() + "/limits"

	if rec := e.send("PUT", base, ownerTok, `{"vcpu":10}`); rec.Code != 403 {
		t.Fatalf("owner sets org row: %d", rec.Code)
	}
	if rec := e.send("PUT", base, rootTok, `{"vcpu":10}`); rec.Code != 204 {
		t.Fatalf("platform admin sets org row: %d %s", rec.Code, rec.Body.String())
	}
	if rec := e.send("PUT", accPath(ml, "/limits"), adminTok, `{"vcpu":4}`); rec.Code != 204 {
		t.Fatalf("org admin sets account: %d %s", rec.Code, rec.Body.String())
	}
	if rec := e.send("PUT", accPath(ml, "/limits"), memberTok, `{"vcpu":1}`); rec.Code != 403 {
		t.Fatalf("account admin sets account: %d", rec.Code)
	}
	if rec := e.send("PUT", accPath(ml, "/limits"), ownerTok, `{"vcpu":11}`); rec.Code != 400 {
		t.Fatalf("above org: %d", rec.Code)
	}
	if rec := e.send("PUT", base+"/team:"+uuid.NewString(), ownerTok, `{"vcpu":1}`); rec.Code != 404 && rec.Code != 405 && rec.Code != 400 {
		t.Fatalf("old scope route: %d", rec.Code)
	}

	var got struct {
		Org      map[string]*int
		Accounts map[string]map[string]*int
	}
	rec := e.do("GET", base, memberTok)
	decode(t, rec, &got)
	if rec.Code != 200 || *got.Org["vcpu"] != 10 || len(got.Accounts) != 1 || *got.Accounts[ml.String()]["vcpu"] != 4 || !strings.Contains(rec.Body.String(), `"ramMb":null`) {
		t.Fatalf("get: %d %s", rec.Code, rec.Body.String())
	}
}
