package api

import (
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/asterism-dev/observatory/internal/store"
)

type deleteAtTest struct {
	ID       string
	DeleteAt *time.Time
}

type historyTest struct {
	VMs []struct {
		ID, Name, Reason string
		CreatedBy        struct{ ID, Name string }
		DeletedBy        *struct{ ID, Name string }
	}
}

func (e *env) history(tok string, acc uuid.UUID) historyTest {
	e.t.Helper()
	rec := e.do("GET", vmsPath(acc)+"/history", tok)
	if rec.Code != 200 {
		e.t.Fatalf("history: %d %s", rec.Code, rec.Body.String())
	}
	var h historyTest
	decode(e.t, rec, &h)
	return h
}

func withDeleteAfter(body, v string) string {
	return body[:len(body)-1] + `,"deleteAfter":"` + v + `"}`
}

func TestVMCreateDeleteAfter(t *testing.T) {
	e := newEnv(t)
	_, tok := e.user("alice")
	org := e.createOrg(tok, "Acme")
	node := e.enrolledNode(tok, org, "n1")
	rec := e.send("POST", vmsPath(e.orgAccount(org)), tok, withDeleteAfter(vmBody("a", node), "2h"))
	if rec.Code != 201 {
		t.Fatalf("create: %d %s", rec.Code, rec.Body.String())
	}
	var got deleteAtTest
	decode(t, rec, &got)
	if got.DeleteAt == nil || time.Until(*got.DeleteAt) < 119*time.Minute || time.Until(*got.DeleteAt) > 121*time.Minute {
		t.Fatalf("deleteAt: %+v", got)
	}
	for _, bad := range []string{"4m", "2w", ""} {
		if rec := e.send("POST", vmsPath(e.orgAccount(org)), tok, withDeleteAfter(vmBody("b", node), bad)); rec.Code != 400 {
			t.Fatalf("%s: %d", bad, rec.Code)
		}
	}
	if l := e.listVMs(tok, e.orgAccount(org)); len(l.VMs) != 1 {
		t.Fatalf("invalid deleteAfter created a VM: %+v", l.VMs)
	}
}

func TestSetDeleteAfter(t *testing.T) {
	e := newEnv(t)
	_, tok := e.user("alice")
	org := e.createOrg(tok, "Acme")
	v := e.createVM(tok, e.orgAccount(org), vmBody("a", e.enrolledNode(tok, org, "n1")))
	path := vmsPath(e.orgAccount(org)) + "/" + v.ID + "/delete-after"
	rec := e.send("PUT", path, tok, `{"deleteAfter":"1d"}`)
	var got deleteAtTest
	if decode(t, rec, &got); rec.Code != 200 || got.DeleteAt == nil {
		t.Fatalf("set: %d %s", rec.Code, rec.Body.String())
	}
	rec = e.send("PUT", path, tok, `{"deleteAfter":null}`)
	got = deleteAtTest{}
	if decode(t, rec, &got); rec.Code != 200 || got.DeleteAt != nil {
		t.Fatalf("clear: %d %s", rec.Code, rec.Body.String())
	}
	if rec := e.send("PUT", path, tok, `{"deleteAfter":"3m"}`); rec.Code != 400 {
		t.Fatalf("3m: %d", rec.Code)
	}
	if es := e.audit("vm:delete-after"); len(es) != 2 || es[0].Details["deleteAt"] != nil || es[1].Details["deleteAt"] == nil {
		t.Fatalf("audit: %+v", es)
	}
}

func TestSetDeleteAfterPermission(t *testing.T) {
	e := newEnv(t)
	_, ownerTok := e.user("alice")
	bob, bobTok := e.user("bob")
	carol, carolTok := e.user("carol")
	org := e.createOrg(ownerTok, "Acme")
	acc := e.orgAccount(org)
	e.addMember(org, bob, store.RoleMember)
	e.addMember(org, carol, store.RoleMember)
	e.bindRule(org, acc, bob, "allow", "compute:vm:read", "compute:vm:power")
	e.bindAccount(acc, carol, "member")
	v := e.createVM(carolTok, acc, vmBody("t1", e.enrolledNode(ownerTok, org, "n1")))
	path := vmsPath(acc) + "/" + v.ID + "/delete-after"
	if rec := e.send("PUT", path, bobTok, `{"deleteAfter":null}`); rec.Code != 403 {
		t.Fatalf("without compute:vm:delete: %d", rec.Code)
	}
	if rec := e.send("PUT", path, carolTok, `{"deleteAfter":"1h"}`); rec.Code != 200 {
		t.Fatalf("member: %d %s", rec.Code, rec.Body.String())
	}
}

func TestVMHistory(t *testing.T) {
	e := newEnv(t)
	_, aliceTok := e.user("alice")
	bob, bobTok := e.user("bob")
	carol, carolTok := e.user("carol")
	dave, daveTok := e.user("dave")
	org := e.createOrg(aliceTok, "Acme")
	for _, u := range []store.User{bob, carol, dave} {
		e.addMember(org, u, store.RoleMember)
	}
	acc, core := e.orgAccount(org), e.newAccount(org, "core")
	e.bindAccount(acc, bob, "member")
	e.bindAccount(core, carol, "member")
	e.bindAccount(acc, dave, "member")
	e.bindRule(org, acc, dave, "deny", "compute:vm:read")
	node, coreNode := e.enrolledNode(aliceTok, org, "n1"), e.enrolledNode(aliceTok, org, "n2")
	e.moveNode(coreNode, core)
	mine := e.createVM(bobTok, acc, vmBody("bobs", node))
	coreVM := e.createVM(carolTok, core, vmBody("cores", coreNode))
	e.createVM(bobTok, acc, vmBody("live", node))
	for _, d := range []struct {
		tok, id string
		acc     uuid.UUID
	}{{bobTok, mine.ID, acc}, {carolTok, coreVM.ID, core}} {
		if rec := e.do("DELETE", vmsPath(d.acc)+"/"+d.id, d.tok); rec.Code != 204 {
			t.Fatalf("delete: %d %s", rec.Code, rec.Body.String())
		}
	}
	names := func(h historyTest) map[string]bool {
		m := map[string]bool{}
		for _, v := range h.VMs {
			m[v.Name] = true
		}
		return m
	}
	bh := e.history(bobTok, acc)
	if n := names(bh); len(n) != 1 || !n["bobs"] {
		t.Fatalf("bob: %+v", bh)
	}
	if v := bh.VMs[0]; v.Reason != "user" || v.DeletedBy == nil || v.DeletedBy.ID != bob.ID.String() || v.CreatedBy.Name != "bob" {
		t.Fatalf("bobs row: %+v", v)
	}
	if rec := e.do("GET", vmsPath(core)+"/history", bobTok); rec.Code != 404 {
		t.Fatalf("bob in core: %d", rec.Code)
	}
	if n := names(e.history(daveTok, acc)); len(n) != 0 {
		t.Fatalf("denied member sees: %+v", n)
	}
	if n := names(e.history(aliceTok, core)); len(n) != 1 || !n["cores"] {
		t.Fatalf("org admin sees: %+v", n)
	}

	if rec := e.do("DELETE", "/api/orgs/"+org.String()+"/members/"+carol.ID.String(), aliceTok); rec.Code != 204 {
		t.Fatalf("remove carol: %d %s", rec.Code, rec.Body.String())
	}
	for _, v := range e.history(aliceTok, core).VMs {
		if v.Name == "cores" && (v.CreatedBy.ID != carol.ID.String() || v.CreatedBy.Name != "") {
			t.Fatalf("removed creator: %+v", v)
		}
	}
}
