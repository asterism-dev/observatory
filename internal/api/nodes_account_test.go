package api

import (
	"testing"

	"github.com/google/uuid"

	"github.com/asterism-dev/observatory/internal/store"
)

func accNodesPath(acc uuid.UUID) string    { return "/api/accounts/" + acc.String() + "/nodes" }
func accNetworksPath(acc uuid.UUID) string { return "/api/accounts/" + acc.String() + "/networks" }

func (e *env) createNetworkIn(tok string, acc uuid.UUID, body string) networkTest {
	e.t.Helper()
	rec := e.send("POST", accNetworksPath(acc), tok, body)
	if rec.Code != 201 {
		e.t.Fatalf("create network %s: %d %s", body, rec.Code, rec.Body)
	}
	var got networkTest
	decode(e.t, rec, &got)
	return got
}

func TestNodeManagementNeedsAdmin(t *testing.T) {
	e := newEnv(t)
	_, ownerTok := e.user("alice")
	bob, bobTok := e.user("bob")
	carol, carolTok := e.user("carol")
	org := e.createOrg(ownerTok, "Acme")
	ml := e.newAccount(org, "ml")
	for _, u := range []store.User{bob, carol} {
		e.addMember(org, u, store.RoleMember)
	}
	e.bindAccount(ml, bob, "member")
	e.bindAccount(ml, carol, "admin")

	if rec := e.send("POST", accNodesPath(ml), bobTok, `{"name":"n1"}`); rec.Code != 403 {
		t.Fatalf("member create: %d %s", rec.Code, rec.Body)
	}
	rec := e.send("POST", accNodesPath(ml), carolTok, `{"name":"n1","tags":{"rack":"3"}}`)
	if rec.Code != 201 {
		t.Fatalf("admin create: %d %s", rec.Code, rec.Body)
	}
	var created struct {
		Node struct{ ID, AccountID string }
	}
	decode(t, rec, &created)
	id := created.Node.ID
	if created.Node.AccountID != ml.String() {
		t.Fatalf("created: %+v", created)
	}

	path := accNodesPath(ml) + "/" + id
	for _, c := range [][3]string{{"PATCH", "", `{"name":"x"}`}, {"POST", "/credential", ""}, {"DELETE", "", ""}, {"PUT", "/tags", `{"tags":{}}`}} {
		if rec := e.send(c[0], path+c[1], bobTok, c[2]); rec.Code != 403 {
			t.Fatalf("member %s%s: %d", c[0], c[1], rec.Code)
		}
	}
	if rec := e.do("GET", path, bobTok); rec.Code != 200 {
		t.Fatalf("member read: %d", rec.Code)
	}
	if rec := e.send("PUT", path+"/tags", carolTok, `{"tags":{"rack":"4"}}`); rec.Code != 200 {
		t.Fatalf("admin tags: %d %s", rec.Code, rec.Body)
	}
	if rec := e.send("PATCH", path, carolTok, `{"name":"n2"}`); rec.Code != 204 {
		t.Fatalf("admin rename: %d", rec.Code)
	}
	if rec := e.do("DELETE", path, carolTok); rec.Code != 204 {
		t.Fatalf("admin delete: %d", rec.Code)
	}
}

func TestNodeAndNetworkInOtherAccount(t *testing.T) {
	e := newEnv(t)
	_, tok := e.user("alice")
	org := e.createOrg(tok, "Acme")
	a, b := e.orgAccount(org), e.newAccount(org, "other")
	rec := e.send("POST", accNodesPath(a), tok, `{"name":"n1"}`)
	var node struct{ Node struct{ ID string } }
	decode(t, rec, &node)
	n := e.createNetworkIn(tok, a, `{"name":"web"}`)

	for _, req := range []struct{ method, path, body string }{
		{"GET", accNodesPath(b) + "/" + node.Node.ID, ""},
		{"PATCH", accNodesPath(b) + "/" + node.Node.ID, `{"name":"x"}`},
		{"POST", accNodesPath(b) + "/" + node.Node.ID + "/credential", ""},
		{"PUT", accNodesPath(b) + "/" + node.Node.ID + "/tags", `{"tags":{}}`},
		{"DELETE", accNodesPath(b) + "/" + node.Node.ID, ""},
		{"PUT", accNetworksPath(b) + "/" + n.ID + "/tags", `{"tags":{}}`},
		{"DELETE", accNetworksPath(b) + "/" + n.ID, ""},
	} {
		if rec := e.send(req.method, req.path, tok, req.body); rec.Code != 404 {
			t.Errorf("%s %s in other account: %d %s", req.method, req.path, rec.Code, rec.Body)
		}
	}
	var nodes []struct{ ID string }
	decode(t, e.do("GET", accNodesPath(b), tok), &nodes)
	var nets []networkTest
	decode(t, e.do("GET", accNetworksPath(b), tok), &nets)
	if len(nodes) != 0 || len(nets) != 0 {
		t.Fatalf("other account lists: %+v %+v", nodes, nets)
	}
	if rec := e.do("GET", accNodesPath(a)+"/"+node.Node.ID, tok); rec.Code != 200 {
		t.Fatalf("own account: %d", rec.Code)
	}
}

func TestAttachSharedNetwork(t *testing.T) {
	e := newEnv(t)
	_, ownerTok := e.user("alice")
	bob, bobTok := e.user("bob")
	_, eveTok := e.user("eve")
	org := e.createOrg(ownerTok, "Acme")
	other := e.createOrg(eveTok, "Other")
	infra, ml := e.newAccount(org, "infra"), e.newAccount(org, "ml")
	e.addMember(org, bob, store.RoleMember)
	e.bindAccount(ml, bob, "member")
	node := e.enrolledNode(ownerTok, org, "n1")
	e.moveNode(node, ml)
	n := e.createNetworkIn(ownerTok, infra, `{"name":"web"}`)
	foreign := e.createNetworkIn(eveTok, e.orgAccount(other), `{"name":"web"}`)
	v := e.createVM(bobTok, ml, vmBody("a", node))
	put := func(id string) int {
		return e.send("PUT", vmsPath(ml)+"/"+v.ID+"/networks", bobTok, `{"networkIds":["`+id+`"],"restartAllowed":true}`).Code
	}

	if code := put(n.ID); code != 403 {
		t.Fatalf("without share: %d", code)
	}
	e.exec(`INSERT INTO account_shares (owner_account_id, grantees, effect, actions, resources) VALUES ($1, $2, 'allow', '{compute:network:use}', $3)`,
		infra, []uuid.UUID{ml}, []string{"obs:compute:" + infra.String() + ":network/*"})
	e.reloadIAM()
	if code := put(n.ID); code != 200 {
		t.Fatalf("with share: %d", code)
	}
	if code := put(foreign.ID); code != 404 {
		t.Fatalf("network of another org: %d", code)
	}
}
