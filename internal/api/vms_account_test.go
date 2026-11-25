package api

import (
	"context"
	"fmt"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/asterism-dev/observatory/internal/store"
)

func (e *env) orgAccount(org uuid.UUID) uuid.UUID {
	e.t.Helper()
	var acc uuid.UUID
	if err := e.pool.QueryRow(context.Background(), `SELECT id FROM accounts WHERE org_id = $1 AND name = 'default'`, org).Scan(&acc); err != nil {
		e.t.Fatal(err)
	}
	return acc
}

func (e *env) newAccount(org uuid.UUID, name string) uuid.UUID {
	e.t.Helper()
	var acc uuid.UUID
	if err := e.pool.QueryRow(context.Background(), `INSERT INTO accounts (org_id, name) VALUES ($1, $2) RETURNING id`, org, name).Scan(&acc); err != nil {
		e.t.Fatal(err)
	}
	e.reloadIAM()
	return acc
}

func (e *env) bindAccount(acc uuid.UUID, u store.User, builtin string) {
	e.t.Helper()
	e.exec(`INSERT INTO account_bindings (account_id, user_id, builtin) VALUES ($1, $2, $3)`, acc, u.ID, builtin)
	e.reloadIAM()
}

func (e *env) moveNode(node string, acc uuid.UUID) {
	e.t.Helper()
	e.exec(`UPDATE nodes SET account_id = $1 WHERE id = $2`, acc, node)
}

func TestCreateVMInAccount(t *testing.T) {
	e := newEnv(t)
	_, ownerTok := e.user("alice")
	bob, bobTok := e.user("bob")
	carol, carolTok := e.user("carol")
	_, daveTok := e.user("dave")
	org := e.createOrg(ownerTok, "Acme")
	ml := e.newAccount(org, "ml")
	for _, u := range []store.User{bob, carol} {
		e.addMember(org, u, store.RoleMember)
	}
	e.bindAccount(ml, bob, "member")
	e.bindAccount(ml, carol, "viewer")
	node := e.enrolledNode(ownerTok, org, "n1")
	e.moveNode(node, ml)

	body := `{"name":"a","nodeId":"` + node + `","cpus":1,"memoryMB":512,"diskGB":10,"tags":{"cost-center":"42"}}`
	rec := e.send("POST", vmsPath(ml), bobTok, body)
	if rec.Code != 201 {
		t.Fatalf("create: %d %s", rec.Code, rec.Body)
	}
	var v struct {
		ID        string
		AccountID string
		Tags      map[string]string
		CanPower  bool
	}
	decode(t, rec, &v)
	if v.AccountID != ml.String() || v.Tags["cost-center"] != "42" || !v.CanPower {
		t.Fatalf("created: %+v", v)
	}
	var account, createdBy uuid.UUID
	var owned bool
	if err := e.pool.QueryRow(context.Background(), `SELECT account_id, created_by, user_id IS NOT NULL OR team_id IS NOT NULL FROM vms WHERE id = $1`, v.ID).
		Scan(&account, &createdBy, &owned); err != nil {
		t.Fatal(err)
	}
	if account != ml || createdBy != bob.ID || owned {
		t.Fatalf("row: account %s createdBy %s owned %v", account, createdBy, owned)
	}
	if got := e.listVMs(carolTok, ml); len(got.VMs) != 1 || got.VMs[0].ID != v.ID || got.VMs[0].CanPower {
		t.Fatalf("viewer list: %+v", got)
	}
	if rec := e.send("POST", vmsPath(ml), carolTok, strings.Replace(body, `"a"`, `"b"`, 1)); rec.Code != 403 {
		t.Fatalf("viewer create: %d %s", rec.Code, rec.Body)
	}
	if rec := e.do("GET", vmsPath(ml), daveTok); rec.Code != 404 {
		t.Fatalf("outsider list: %d", rec.Code)
	}
	if es := e.audit(store.ActionVMCreate); len(es) != 1 || es[0].Resource != "obs:compute:"+ml.String()+":vm/"+v.ID {
		t.Fatalf("audit: %+v", es)
	}

	tagsPath := vmsPath(ml) + "/" + v.ID + "/tags"
	many := map[string]string{}
	for i := range 51 {
		many[fmt.Sprint("k", i)] = "v"
	}
	manyJSON := `{"tags":{`
	for k := range many {
		manyJSON += `"` + k + `":"v",`
	}
	manyJSON = strings.TrimSuffix(manyJSON, ",") + `}}`
	for _, bad := range []string{`{"tags":{"obs:owner":"x"}}`, `{"tags":{"a b":"x"}}`, `{"tags":{"k":"` + strings.Repeat("x", 257) + `"}}`, manyJSON} {
		if rec := e.send("PUT", tagsPath, bobTok, bad); rec.Code != 400 {
			t.Errorf("bad tags %.40s: %d %s", bad, rec.Code, rec.Body)
		}
	}
	if rec := e.send("POST", vmsPath(ml), bobTok, strings.Replace(body, `"cost-center"`, `"obs:x"`, 1)); rec.Code != 400 {
		t.Fatalf("create with reserved tag: %d", rec.Code)
	}
	if rec := e.send("PUT", tagsPath, carolTok, `{"tags":{"a":"b"}}`); rec.Code != 403 {
		t.Fatalf("viewer tags: %d", rec.Code)
	}
	rec = e.send("PUT", tagsPath, bobTok, `{"tags":{"env":"prod"}}`)
	var tagged struct{ Tags map[string]string }
	decode(t, rec, &tagged)
	if rec.Code != 200 || len(tagged.Tags) != 1 || tagged.Tags["env"] != "prod" {
		t.Fatalf("set tags: %d %+v", rec.Code, tagged)
	}
}

func TestCreateVMWithSharedNode(t *testing.T) {
	e := newEnv(t)
	_, ownerTok := e.user("alice")
	bob, bobTok := e.user("bob")
	org := e.createOrg(ownerTok, "Acme")
	infra, ml := e.newAccount(org, "infra"), e.newAccount(org, "ml")
	e.addMember(org, bob, store.RoleMember)
	e.bindAccount(ml, bob, "member")
	node := e.enrolledNode(ownerTok, org, "n1")
	e.moveNode(node, infra)

	body := `{"name":"a","nodeId":"` + node + `","cpus":1,"memoryMB":512,"diskGB":10}`
	if rec := e.send("POST", vmsPath(ml), bobTok, body); rec.Code != 403 {
		t.Fatalf("without share: %d %s", rec.Code, rec.Body)
	}
	if nodes := e.listVMs(bobTok, ml).Nodes; len(nodes) != 0 {
		t.Fatalf("usable nodes without share: %+v", nodes)
	}
	e.exec(`INSERT INTO account_shares (owner_account_id, grantees, effect, actions, resources) VALUES ($1, $2, 'allow', '{compute:node:use}', $3)`,
		infra, []uuid.UUID{ml}, []string{"obs:compute:" + infra.String() + ":node/*"})
	e.reloadIAM()
	if nodes := e.listVMs(bobTok, ml).Nodes; len(nodes) != 1 || nodes[0].ID != node {
		t.Fatalf("usable nodes with share: %+v", nodes)
	}
	if rec := e.send("POST", vmsPath(ml), bobTok, body); rec.Code != 201 {
		t.Fatalf("with share: %d %s", rec.Code, rec.Body)
	}
}

func TestAccountRouteResourceInOtherAccount(t *testing.T) {
	e := newEnv(t)
	_, tok := e.user("alice")
	org := e.createOrg(tok, "Acme")
	a, b := e.orgAccount(org), e.newAccount(org, "other")
	v := e.createVM(tok, a, vmBody("a", e.enrolledNode(tok, org, "n1")))
	sn := e.takeSnapshot(tok, a, v.ID, `{"name":"s"}`)

	for _, req := range []struct{ method, path, body string }{
		{"GET", "/" + v.ID, ""},
		{"POST", "/" + v.ID + "/start", ""},
		{"PUT", "/" + v.ID + "/tags", `{"tags":{}}`},
		{"PUT", "/" + v.ID + "/auto-suspend", `{"minutes":0}`},
		{"PUT", "/" + v.ID + "/delete-after", `{"deleteAfter":null}`},
		{"GET", "/" + v.ID + "/snapshots", ""},
		{"POST", "/" + v.ID + "/snapshots/" + sn.ID + "/fork", `{"name":"f"}`},
		{"DELETE", "/" + v.ID, ""},
	} {
		if rec := e.send(req.method, vmsPath(b)+req.path, tok, req.body); rec.Code != 404 {
			t.Errorf("%s %s in other account: %d %s", req.method, req.path, rec.Code, rec.Body)
		}
	}
	if got := e.listVMs(tok, b); len(got.VMs) != 0 {
		t.Fatalf("other account lists the VM: %+v", got.VMs)
	}
	if rec := e.do("GET", vmsPath(a)+"/"+v.ID, tok); rec.Code != 200 {
		t.Fatalf("own account: %d", rec.Code)
	}
}

func TestForkIntoAccount(t *testing.T) {
	e := newEnv(t)
	_, ownerTok := e.user("alice")
	bob, bobTok := e.user("bob")
	org := e.createOrg(ownerTok, "Acme")
	ml := e.newAccount(org, "ml")
	e.addMember(org, bob, store.RoleMember)
	e.bindAccount(ml, bob, "member")
	node := e.enrolledNode(ownerTok, org, "n1")
	e.moveNode(node, ml)
	src := e.createVM(bobTok, ml, vmBody("src", node))
	sn := e.takeSnapshot(bobTok, ml, src.ID, `{"name":"s"}`)
	e.snapshotsReady()

	if err := e.store.SetLimits(context.Background(), org, "account:"+ml.String(), store.Limits{VMCount: new(1)}); err != nil {
		t.Fatal(err)
	}
	forkPath := snapshotsPath(ml, src.ID) + "/" + sn.ID + "/fork"
	if rec := e.send("POST", forkPath, bobTok, `{"name":"f"}`); rec.Code != 409 || !strings.Contains(rec.Body.String(), "limit") {
		t.Fatalf("fork over account limit: %d %s", rec.Code, rec.Body)
	}
	if err := e.store.SetLimits(context.Background(), org, "account:"+ml.String(), store.Limits{VMCount: new(2)}); err != nil {
		t.Fatal(err)
	}
	rec := e.send("POST", forkPath, bobTok, `{"name":"f"}`)
	if rec.Code != 201 {
		t.Fatalf("fork: %d %s", rec.Code, rec.Body)
	}
	var f struct{ ID, AccountID string }
	decode(t, rec, &f)
	var account, createdBy uuid.UUID
	var owned bool
	if err := e.pool.QueryRow(context.Background(), `SELECT account_id, created_by, user_id IS NOT NULL OR team_id IS NOT NULL FROM vms WHERE id = $1`, f.ID).
		Scan(&account, &createdBy, &owned); err != nil {
		t.Fatal(err)
	}
	if f.AccountID != ml.String() || account != ml || createdBy != bob.ID || owned {
		t.Fatalf("fork row: %+v account %s createdBy %s owned %v", f, account, createdBy, owned)
	}
}

// createTeam makes an old-model team, whose account the triggers create, for legacy team-scoped fixtures.
func (e *env) createTeam(_ string, org uuid.UUID, name string) uuid.UUID {
	e.t.Helper()
	var team uuid.UUID
	if err := e.pool.QueryRow(context.Background(), `INSERT INTO teams (org_id, name) VALUES ($1, $2) RETURNING id`, org, name).Scan(&team); err != nil {
		e.t.Fatal(err)
	}
	e.reload()
	e.reloadIAM()
	return team
}

func (e *env) teamAccount(team uuid.UUID) uuid.UUID {
	e.t.Helper()
	var acc uuid.UUID
	if err := e.pool.QueryRow(context.Background(), `SELECT id FROM accounts WHERE team_id = $1`, team).Scan(&acc); err != nil {
		e.t.Fatal(err)
	}
	return acc
}

// legacyVM is a VM with an old-model user owner, for the env and integration views that move to accounts later.
func (e *env) legacyVM(org uuid.UUID, owner uuid.UUID, node, name string) string {
	e.t.Helper()
	v, err := e.store.CreateVM(context.Background(), store.VM{OrgID: org, AccountID: e.orgAccount(org), NodeID: uuid.MustParse(node), UserID: &owner,
		Name: name, CPUs: 1, MemoryMB: 512, DiskGB: 10, CreatedBy: owner})
	if err != nil {
		e.t.Fatal(err)
	}
	return v.ID.String()
}
