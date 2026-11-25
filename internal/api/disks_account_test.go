package api

import (
	"context"
	"testing"

	"github.com/google/uuid"

	"github.com/asterism-dev/observatory/internal/store"
)

func accDisksPath(acc uuid.UUID) string { return "/api/accounts/" + acc.String() + "/disks" }

func TestDiskInAccount(t *testing.T) {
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

	rec := e.send("POST", accDisksPath(ml), bobTok, `{"name":"data","sizeGB":10,"tags":{"cost-center":"42"}}`)
	if rec.Code != 201 {
		t.Fatalf("create: %d %s", rec.Code, rec.Body)
	}
	var d struct {
		ID        string
		AccountID string
		Tags      map[string]string
		CanUse    bool
	}
	decode(t, rec, &d)
	if d.AccountID != ml.String() || d.Tags["cost-center"] != "42" || !d.CanUse {
		t.Fatalf("created: %+v", d)
	}
	var account, createdBy uuid.UUID
	var owned bool
	if err := e.pool.QueryRow(context.Background(), `SELECT account_id, created_by, user_id IS NOT NULL OR team_id IS NOT NULL FROM disks WHERE id = $1`, d.ID).
		Scan(&account, &createdBy, &owned); err != nil {
		t.Fatal(err)
	}
	if account != ml || createdBy != bob.ID || owned {
		t.Fatalf("row: account %s createdBy %s owned %v", account, createdBy, owned)
	}
	if got := e.listDisksIn(carolTok, ml); len(got) != 1 || got[0].ID != d.ID || got[0].CanUse {
		t.Fatalf("viewer list: %+v", got)
	}
	if rec := e.send("POST", accDisksPath(ml), carolTok, `{"name":"b","sizeGB":1}`); rec.Code != 403 {
		t.Fatalf("viewer create: %d %s", rec.Code, rec.Body)
	}
	if rec := e.do("GET", accDisksPath(ml), daveTok); rec.Code != 404 {
		t.Fatalf("outsider list: %d", rec.Code)
	}
	if rec := e.send("POST", accDisksPath(ml), bobTok, `{"name":"x","sizeGB":1,"tags":{"obs:x":"1"}}`); rec.Code != 400 {
		t.Fatalf("reserved tag: %d", rec.Code)
	}
	if es := e.audit(store.ActionDiskCreate); len(es) != 1 || es[0].Resource != "obs:compute:"+ml.String()+":disk/"+d.ID {
		t.Fatalf("audit: %+v", es)
	}

	tags := accDisksPath(ml) + "/" + d.ID + "/tags"
	if rec := e.send("PUT", tags, carolTok, `{"tags":{"a":"b"}}`); rec.Code != 403 {
		t.Fatalf("viewer tags: %d", rec.Code)
	}
	if rec := e.send("PUT", tags, bobTok, `{"tags":{"a b":"x"}}`); rec.Code != 400 {
		t.Fatalf("bad tags: %d", rec.Code)
	}
	rec = e.send("PUT", tags, bobTok, `{"tags":{"env":"prod"}}`)
	var tagged struct{ Tags map[string]string }
	decode(t, rec, &tagged)
	if rec.Code != 200 || len(tagged.Tags) != 1 || tagged.Tags["env"] != "prod" {
		t.Fatalf("set tags: %d %s", rec.Code, rec.Body)
	}
}

func (e *env) listDisksIn(tok string, acc uuid.UUID) []diskTest {
	e.t.Helper()
	rec := e.do("GET", accDisksPath(acc), tok)
	if rec.Code != 200 {
		e.t.Fatalf("list disks: %d %s", rec.Code, rec.Body)
	}
	var got struct{ Disks []diskTest }
	decode(e.t, rec, &got)
	return got.Disks
}

func TestDiskRouteOtherAccountNotFound(t *testing.T) {
	e := newEnv(t)
	_, tok := e.user("alice")
	org := e.createOrg(tok, "Acme")
	a, b := e.orgAccount(org), e.newAccount(org, "other")
	rec := e.send("POST", accDisksPath(a), tok, `{"name":"data","sizeGB":1}`)
	if rec.Code != 201 {
		t.Fatalf("create: %d %s", rec.Code, rec.Body)
	}
	var d diskTest
	decode(t, rec, &d)
	for _, req := range []struct{ method, path, body string }{
		{"GET", "", ""},
		{"POST", "/copy", `{"name":"c"}`},
		{"POST", "/grow", `{"sizeGB":2}`},
		{"POST", "/release", ""},
		{"PUT", "/tags", `{"tags":{}}`},
		{"DELETE", "", ""},
	} {
		if rec := e.send(req.method, accDisksPath(b)+"/"+d.ID+req.path, tok, req.body); rec.Code != 404 {
			t.Errorf("%s %s in other account: %d %s", req.method, req.path, rec.Code, rec.Body)
		}
	}
}

func TestAttachDiskFromOtherAccountRefused(t *testing.T) {
	e := newEnv(t)
	_, ownerTok := e.user("alice")
	bob, bobTok := e.user("bob")
	org := e.createOrg(ownerTok, "Acme")
	a, b := e.newAccount(org, "a"), e.newAccount(org, "b")
	e.addMember(org, bob, store.RoleMember)
	e.bindAccount(a, bob, "member")
	e.bindAccount(b, bob, "member")
	node := e.enrolledNode(ownerTok, org, "n1")
	e.moveNode(node, a)
	v := e.createVM(bobTok, a, vmBody("dev", node))
	foreign := e.createDiskIn(bobTok, b, "data")
	own := e.createDiskIn(bobTok, a, "own")

	attach := func(disk string) int {
		return e.send("PUT", vmsPath(a)+"/"+v.ID+"/disks", bobTok, `{"disks":[{"diskId":"`+disk+`","mountPath":"/data"}],"restartAllowed":true}`).Code
	}
	if code := attach(foreign.ID); code != 403 {
		t.Fatalf("foreign disk without share: %d", code)
	}
	e.exec(`INSERT INTO account_shares (owner_account_id, grantees, effect, actions, resources) VALUES ($1, $2, 'allow', '{compute:disk:use}', $3)`,
		b, []uuid.UUID{a}, []string{"obs:compute:" + b.String() + ":disk/*"})
	e.reloadIAM()
	if code := attach(foreign.ID); code != 409 {
		t.Fatalf("foreign disk with share: %d", code)
	}
	if code := attach(own.ID); code != 200 {
		t.Fatalf("own disk: %d", code)
	}
}

func (e *env) createDiskIn(tok string, acc uuid.UUID, name string) diskTest {
	e.t.Helper()
	rec := e.send("POST", accDisksPath(acc), tok, `{"name":"`+name+`","sizeGB":1}`)
	if rec.Code != 201 {
		e.t.Fatalf("create disk: %d %s", rec.Code, rec.Body)
	}
	var d diskTest
	decode(e.t, rec, &d)
	return d
}
