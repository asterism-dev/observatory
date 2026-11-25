package api

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/asterism-dev/observatory/internal/store"
)

func accDashboardsPath(acc uuid.UUID) string { return "/api/accounts/" + acc.String() + "/dashboards" }

func accLogsPath(acc uuid.UUID) string { return "/api/accounts/" + acc.String() + "/logs" }

func accTokensPath(acc uuid.UUID) string {
	return "/api/accounts/" + acc.String() + "/telemetry-tokens"
}

func TestDashboardScopeByAccount(t *testing.T) {
	d := newDashQueryEnv(t)
	vmOnly := `{observatory_vm=~"` + d.vmA + `"}`
	nodeA := `{observatory_vm="",observatory_node=~"` + d.nodeA + `"}`
	for _, c := range []struct {
		who, tok string
		filters  []string
	}{{"member", d.bobTok, []string{vmOnly}}, {"org owner", d.aliceTok, []string{vmOnly, nodeA}}} {
		rec := d.send("POST", accDashboardsPath(d.accA)+"/query", c.tok, d.rangeBody("up"))
		if rec.Code != 200 {
			t.Fatalf("%s: %d %s", c.who, rec.Code, rec.Body)
		}
		_, forms := d.upstream()
		checkScope(t, forms[len(forms)-1], d.org, c.filters...)
		if strings.Contains(rec.Body.String(), d.vmB) {
			t.Fatalf("%s sees a VM of another account: %s", c.who, rec.Body)
		}
	}
	d.denyIn(d.accA, d.bob.ID, "compute:vm:metrics")
	if rec := d.send("POST", accDashboardsPath(d.accA)+"/query", d.bobTok, `{"query":"up"}`); rec.Code != 200 || strings.TrimSpace(rec.Body.String()) != `{"series":[]}` {
		t.Fatalf("denied metrics: %d %s", rec.Code, rec.Body)
	}
	if rec := d.send("POST", accDashboardsPath(d.accB)+"/query", d.bobTok, `{"query":"up"}`); rec.Code != 404 {
		t.Fatalf("other account: %d", rec.Code)
	}
}

func TestDashboardOfAnotherAccount404(t *testing.T) {
	e := newEnv(t)
	_, tok := e.user("alice")
	bob, bobTok := e.user("bob")
	org := e.createOrg(tok, "Acme")
	a, b := e.orgAccount(org), e.newAccount(org, "b")
	e.addMember(org, bob, store.RoleMember)
	e.bindAccount(a, bob, "member")
	e.bindAccount(b, bob, "member")
	rec := e.send("POST", accDashboardsPath(b), tok, `{"name":"B","panels":[]}`)
	if rec.Code != 201 {
		t.Fatalf("create: %d %s", rec.Code, rec.Body)
	}
	var d struct{ ID, UpdatedAt string }
	decode(t, rec, &d)
	p := accDashboardsPath(a) + "/" + d.ID
	for _, c := range []struct{ method, path, body string }{
		{"GET", p, ""}, {"PUT", p, `{"name":"x","panels":[],"updatedAt":"` + d.UpdatedAt + `"}`}, {"DELETE", p, ""}, {"PUT", p + "/tags", `{"tags":{}}`},
	} {
		if rec := e.send(c.method, c.path, bobTok, c.body); rec.Code != 404 {
			t.Fatalf("%s %s: %d", c.method, c.path, rec.Code)
		}
	}
	var list []struct{ ID string }
	decode(t, e.do("GET", accDashboardsPath(a), bobTok), &list)
	if len(list) != 0 {
		t.Fatalf("listed in a: %+v", list)
	}
}

func TestLogsPerAccount(t *testing.T) {
	d := newDashQueryEnv(t)
	d.api.telemetry.LogsURL = d.api.telemetry.MetricsURL
	vmRow := func(id string) string {
		return `{"observatory.vm":"` + id + `","last":"2026-11-21T10:00:00Z","streams":"1","name":"{}"}`
	}
	d.reply = strings.Join([]string{vmRow(d.vmA), vmRow(d.vmB), nodeGroupRow(d.nodeA, "n1", "2026-11-21T10:00:00Z"), nodeGroupRow(d.nodeB, "n2", "2026-11-21T10:00:00Z")}, "\n")
	groups := func(tok string) []string {
		rec := d.do("GET", accLogsPath(d.accA)+"/groups", tok)
		if rec.Code != 200 {
			t.Fatalf("groups: %d %s", rec.Code, rec.Body)
		}
		var got struct{ Groups []logGroupTest }
		decode(t, rec, &got)
		var ids []string
		for _, g := range got.Groups {
			ids = append(ids, g.Kind+":"+g.ID.String())
		}
		return ids
	}
	if got := groups(d.bobTok); len(got) != 1 || got[0] != "vm:"+d.vmA {
		t.Fatalf("member groups: %v", got)
	}
	if got := groups(d.aliceTok); len(got) != 2 || !strings.Contains(strings.Join(got, ","), "node:"+d.nodeA) {
		t.Fatalf("owner groups: %v", got)
	}
	d.reply = ""
	for _, p := range []string{"/groups/vm/" + d.vmB + "/streams", "/groups/vm/" + d.vmB + "/entries", "/groups/node/" + d.nodeA + "/entries"} {
		if rec := d.do("GET", accLogsPath(d.accA)+p, d.bobTok); rec.Code != 404 {
			t.Fatalf("%s: %d", p, rec.Code)
		}
	}
	if rec := d.do("GET", accLogsPath(d.accA)+"/groups/vm/"+d.vmA+"/entries", d.bobTok); rec.Code != 200 {
		t.Fatalf("own vm entries: %d %s", rec.Code, rec.Body)
	}
	if rec := d.send("POST", accLogsPath(d.accA)+"/query", d.bobTok, `{"query":"*","groups":[{"kind":"vm","id":"`+d.vmB+`"}]}`); rec.Code != 404 {
		t.Fatalf("query of a foreign vm: %d", rec.Code)
	}
	paths, _ := d.upstream()
	n := len(paths)
	if rec := d.send("POST", accLogsPath(d.accA)+"/query", d.bobTok, `{"query":"*"}`); rec.Code != 200 {
		t.Fatalf("query: %d %s", rec.Code, rec.Body)
	}
	_, forms := d.upstream()
	f := forms[n].Get("extra_filters")
	if !strings.Contains(f, d.vmA) || strings.Contains(f, d.vmB) || strings.Contains(f, d.nodeA) {
		t.Fatalf("query scope: %q", f)
	}
	d.denyIn(d.accA, d.bob.ID, "telemetry:logs:read")
	if rec := d.do("GET", accLogsPath(d.accA)+"/groups", d.bobTok); rec.Code != 403 {
		t.Fatalf("without logs:read: %d", rec.Code)
	}
	if rec := d.do("GET", accLogsPath(d.accB)+"/groups", d.bobTok); rec.Code != 404 {
		t.Fatalf("other account: %d", rec.Code)
	}
}

func TestTelemetryTokenRevokedWhenCreatorLosesAdmin(t *testing.T) {
	e := newEnv(t)
	_, ownerTok := e.user("alice")
	bob, bobTok := e.user("bob")
	org := e.createOrg(ownerTok, "Acme")
	acc := e.newAccount(org, "ml")
	e.addMember(org, bob, store.RoleMember)
	e.bindAccount(acc, bob, "member")
	if rec := e.send("POST", accTokensPath(acc), bobTok, `{"name":"g"}`); rec.Code != 403 {
		t.Fatalf("member creates: %d", rec.Code)
	}
	e.exec(`UPDATE account_bindings SET builtin = 'admin' WHERE account_id = $1 AND user_id = $2`, acc, bob.ID)
	e.reloadIAM()
	now := time.Now()
	e.api.now = func() time.Time { return now }
	rec := e.send("POST", accTokensPath(acc), bobTok, `{"name":"g"}`)
	if rec.Code != 201 {
		t.Fatalf("admin creates: %d %s", rec.Code, rec.Body)
	}
	var created telemetryTokenTest
	decode(t, rec, &created)
	if got, status := e.grafana("Bearer " + created.Token); status != 200 || got != acc {
		t.Fatalf("auth: %v %d", got, status)
	}
	e.exec(`UPDATE account_bindings SET builtin = 'member' WHERE account_id = $1 AND user_id = $2`, acc, bob.ID)
	e.reloadIAM()
	now = now.Add(61 * time.Second)
	if _, status := e.grafana("Bearer " + created.Token); status != 401 {
		t.Fatalf("after losing admin: %d", status)
	}
	if _, err := e.store.TelemetryTokenBySecret(context.Background(), created.Token); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("not revoked: %v", err)
	}
	es := e.audit(store.ActionGrafanaTokenRevoke)
	if len(es) != 1 || es[0].ActorKind != store.ActorSystem || es[0].Resource != "obs:telemetry:"+acc.String()+":token/"+created.ID {
		t.Fatalf("audit: %+v", es)
	}
}

func TestTelemetryTokenOfAnotherAccount404(t *testing.T) {
	e := newEnv(t)
	_, tok := e.user("alice")
	org := e.createOrg(tok, "Acme")
	a, b := e.orgAccount(org), e.newAccount(org, "b")
	rec := e.send("POST", accTokensPath(b), tok, `{"name":"g"}`)
	if rec.Code != 201 {
		t.Fatalf("create: %d %s", rec.Code, rec.Body)
	}
	var created telemetryTokenTest
	decode(t, rec, &created)
	if rec := e.do("DELETE", accTokensPath(a)+"/"+created.ID, tok); rec.Code != 404 {
		t.Fatalf("revoke via other account: %d", rec.Code)
	}
	var list []telemetryTokenTest
	decode(t, e.do("GET", accTokensPath(a), tok), &list)
	if len(list) != 0 {
		t.Fatalf("listed in a: %+v", list)
	}
	// Names are unique per account, not per org.
	if rec := e.send("POST", accTokensPath(a), tok, `{"name":"g"}`); rec.Code != 201 {
		t.Fatalf("same name in a: %d %s", rec.Code, rec.Body)
	}
}
