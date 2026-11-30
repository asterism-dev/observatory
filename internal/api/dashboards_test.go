package api

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/asterism-dev/observatory/internal/store"
)

type dashboardTest struct {
	ID        uuid.UUID
	Name      string
	AccountID uuid.UUID
	Tags      map[string]string
	Panels    []map[string]any
	CreatedBy uuid.UUID
	CreatedAt time.Time
	UpdatedAt string
	CanEdit   bool
	CanDelete bool
}

const testPanels = `[{"title":"CPU","type":"timeseries","query":"rate(system_cpu_time_seconds_total[5m])","unit":"percent","width":"half"}]`

func dashboardPath(acc, id uuid.UUID) string { return accDashboardsPath(acc) + "/" + id.String() }

func (e *env) createDashboard(tok string, acc uuid.UUID, body string) dashboardTest {
	e.t.Helper()
	rec := e.send("POST", accDashboardsPath(acc), tok, body)
	if rec.Code != 201 {
		e.t.Fatalf("create dashboard %s: %d %s", body, rec.Code, rec.Body.String())
	}
	var d dashboardTest
	decode(e.t, rec, &d)
	return d
}

func (e *env) listDashboards(tok string, acc uuid.UUID) []dashboardTest {
	e.t.Helper()
	rec := e.do("GET", accDashboardsPath(acc), tok)
	if rec.Code != 200 {
		e.t.Fatalf("list dashboards: %d %s", rec.Code, rec.Body.String())
	}
	var got []dashboardTest
	decode(e.t, rec, &got)
	return got
}

func (e *env) getDashboard(tok string, acc, id uuid.UUID) (dashboardTest, int) {
	e.t.Helper()
	rec := e.do("GET", dashboardPath(acc, id), tok)
	var d dashboardTest
	if rec.Code == 200 {
		decode(e.t, rec, &d)
	}
	return d, rec.Code
}

// putDashboard renames d, keeping its panels, with the updatedAt the caller last saw.
func (e *env) putDashboard(tok string, d dashboardTest, name string) (dashboardTest, int) {
	e.t.Helper()
	raw, _ := json.Marshal(map[string]any{"name": name, "panels": d.Panels, "updatedAt": d.UpdatedAt})
	rec := e.send("PUT", dashboardPath(d.AccountID, d.ID), tok, string(raw))
	var got dashboardTest
	if rec.Code == 200 {
		decode(e.t, rec, &got)
	}
	return got, rec.Code
}

func listed(ds []dashboardTest, id uuid.UUID) *dashboardTest {
	for i := range ds {
		if ds[i].ID == id {
			return &ds[i]
		}
	}
	return nil
}

func TestDashboardAccountRights(t *testing.T) {
	e := newEnv(t)
	owner, ownerTok := e.user("alice")
	bob, bobTok := e.user("bob")
	carol, carolTok := e.user("carol")
	_, daveTok := e.user("dave")
	org := e.createOrg(ownerTok, "Acme")
	acc := e.newAccount(org, "ml")
	e.addMember(org, bob, store.RoleMember)
	e.addMember(org, carol, store.RoleMember)
	e.bindAccount(acc, bob, "member")
	e.bindAccount(acc, carol, "viewer")

	d := e.createDashboard(bobTok, acc, `{"name":"Shop","panels":`+testPanels+`,"tags":{"team":"shop"}}`)
	if d.AccountID != acc || d.CreatedBy != bob.ID || !d.CanEdit || !d.CanDelete || d.Tags["team"] != "shop" || len(d.Panels) != 1 {
		t.Fatalf("created: %+v", d)
	}
	got := listed(e.listDashboards(carolTok, acc), d.ID)
	if got == nil || got.CanEdit || got.CanDelete || got.Name != "Shop" {
		t.Fatalf("viewer list: %+v", got)
	}
	if _, code := e.getDashboard(carolTok, acc, d.ID); code != 200 {
		t.Fatalf("viewer get: %d", code)
	}
	if rec := e.send("POST", accDashboardsPath(acc), carolTok, `{"name":"X","panels":[]}`); rec.Code != 403 {
		t.Fatalf("viewer create: %d", rec.Code)
	}
	if _, code := e.putDashboard(carolTok, d, "Hijack"); code != 403 {
		t.Fatalf("viewer put: %d", code)
	}
	if rec := e.do("DELETE", dashboardPath(acc, d.ID), carolTok); rec.Code != 403 {
		t.Fatalf("viewer delete: %d", rec.Code)
	}
	if es := e.audit("telemetry:dashboard:edit"); len(es) != 1 || es[0].Result != store.ResultDenied || es[0].Resource != "obs:telemetry:"+acc.String()+":dashboard/"+d.ID.String() {
		t.Fatalf("denied audit: %+v", es)
	}
	if _, code := e.getDashboard(daveTok, acc, d.ID); code != 404 {
		t.Fatalf("outsider get: %d", code)
	}

	d, code := e.putDashboard(ownerTok, d, "Shop 2")
	if code != 200 || d.Name != "Shop 2" || !d.CanEdit {
		t.Fatalf("org owner edit: %d %+v", code, d)
	}
	if es := e.audit(store.ActionDashboardUpdate); len(es) != 1 || es[0].ActorID != owner.ID.String() || es[0].Details["name"] != "Shop 2" {
		t.Fatalf("update audit: %+v", es)
	}
	if rec := e.do("DELETE", dashboardPath(acc, d.ID), bobTok); rec.Code != 204 {
		t.Fatalf("member delete: %d %s", rec.Code, rec.Body.String())
	}
	if es := e.audit(store.ActionDashboardCreate); len(es) != 1 || es[0].ActorID != bob.ID.String() || es[0].Resource != "obs:telemetry:"+acc.String()+":dashboard/"+d.ID.String() {
		t.Fatalf("create audit: %+v", es)
	}
	if es := e.audit(store.ActionDashboardDelete); len(es) != 1 || es[0].ActorID != bob.ID.String() {
		t.Fatalf("delete audit: %+v", es)
	}
}

func TestDashboardTags(t *testing.T) {
	e := newEnv(t)
	_, tok := e.user("alice")
	org := e.createOrg(tok, "Acme")
	acc := e.orgAccount(org)
	if rec := e.send("POST", accDashboardsPath(acc), tok, `{"name":"A","panels":[],"tags":{"obs:x":"1"}}`); rec.Code != 400 {
		t.Fatalf("reserved tag: %d", rec.Code)
	}
	d := e.createDashboard(tok, acc, `{"name":"A","panels":[]}`)
	if d.Tags == nil || len(d.Tags) != 0 {
		t.Fatalf("tags: %+v", d.Tags)
	}
	rec := e.send("PUT", dashboardPath(acc, d.ID)+"/tags", tok, `{"tags":{"env":"prod"}}`)
	if rec.Code != 200 {
		t.Fatalf("set tags: %d %s", rec.Code, rec.Body)
	}
	if got, _ := e.getDashboard(tok, acc, d.ID); got.Tags["env"] != "prod" {
		t.Fatalf("stored tags: %+v", got.Tags)
	}
	if rec := e.send("PUT", dashboardPath(acc, d.ID)+"/tags", tok, `{"tags":{"obs:x":"1"}}`); rec.Code != 400 {
		t.Fatalf("reserved tag: %d", rec.Code)
	}
	if rec := e.send("PUT", dashboardPath(acc, uuid.New())+"/tags", tok, `{"tags":{"obs:x":"1"}}`); rec.Code != 404 {
		t.Fatalf("unknown dashboard: %d", rec.Code)
	}
	if es := e.audit("dashboard:tag"); len(es) != 1 || es[0].Details["tags"] == nil {
		t.Fatalf("tag audit: %+v", es)
	}
}

func TestDashboardStaleUpdate(t *testing.T) {
	e := newEnv(t)
	_, ownerTok := e.user("alice")
	org := e.createOrg(ownerTok, "Acme")
	acc := e.orgAccount(org)
	d := e.createDashboard(ownerTok, acc, `{"name":"A","panels":[]}`)

	first, code := e.putDashboard(ownerTok, d, "B")
	if code != 200 || first.UpdatedAt == d.UpdatedAt {
		t.Fatalf("first save: %d %+v", code, first)
	}
	if _, code := e.putDashboard(ownerTok, d, "C"); code != 409 {
		t.Fatalf("stale save: %d", code)
	}
	if got, _ := e.getDashboard(ownerTok, acc, d.ID); got.Name != "B" || got.UpdatedAt != first.UpdatedAt {
		t.Fatalf("lost update: %+v", got)
	}
	if rec := e.send("PUT", dashboardPath(acc, d.ID), ownerTok, `{"name":"D","panels":[]}`); rec.Code != 400 {
		t.Fatalf("missing updatedAt: %d", rec.Code)
	}
	if _, code := e.putDashboard(ownerTok, first, "E"); code != 200 {
		t.Fatalf("fresh save: %d", code)
	}
}

func TestDashboardPanelValidation(t *testing.T) {
	e := newEnv(t)
	_, ownerTok := e.user("alice")
	org := e.createOrg(ownerTok, "Acme")
	acc := e.orgAccount(org)
	panel := func(override string) string {
		return `{"title":"T","type":"stat","query":"up","unit":"none","width":"full"` + override + `}`
	}
	many := strings.TrimSuffix(strings.Repeat(panel("")+",", 21), ",")
	cases := []struct{ name, panels, field string }{
		{"A", `[` + panel(`,"type":"pie"`) + `]`, "panels[0].type"},
		{"A", `[` + panel("") + `,` + panel(`,"unit":"furlongs"`) + `]`, "panels[1].unit"},
		{"A", `[` + panel(`,"width":"third"`) + `]`, "panels[0].width"},
		{"A", `[` + panel(`,"query":"  "`) + `]`, "panels[0].query"},
		{"A", `[` + panel(`,"query":"`+strings.Repeat("x", 4097)+`"`) + `]`, "panels[0].query"},
		{"A", `[` + panel(`,"title":"`+strings.Repeat("x", 101)+`"`) + `]`, "panels[0].title"},
		{"A", `[` + many + `]`, "panels"},
		{"", `[]`, "name"},
		{strings.Repeat("n", 101), `[]`, "name"},
	}
	for _, c := range cases {
		rec := e.send("POST", accDashboardsPath(acc), ownerTok, `{"name":"`+c.name+`","panels":`+c.panels+`}`)
		var got struct{ Error, Field string }
		decode(t, rec, &got)
		if rec.Code != 400 || got.Field != c.field || got.Error == "" {
			t.Errorf("%s: %d %s", c.field, rec.Code, rec.Body.String())
		}
	}
	twenty := strings.TrimSuffix(strings.Repeat(panel(`,"extra":"dropped"`)+",", 20), ",")
	d := e.createDashboard(ownerTok, acc, `{"name":"`+strings.Repeat("n", 100)+`","panels":[`+twenty+`]}`)
	if len(d.Panels) != 20 || d.Panels[0]["extra"] != nil || d.Panels[0]["query"] != "up" {
		t.Fatalf("stored panels: %+v", d.Panels)
	}
}

func TestDashboardLimit(t *testing.T) {
	e := newEnv(t)
	owner, ownerTok := e.user("alice")
	org := e.createOrg(ownerTok, "Acme")
	acc := e.orgAccount(org)
	for i := range 50 {
		if _, err := e.store.CreateDashboard(context.Background(), store.Dashboard{OrgID: org, AccountID: acc, Name: "d" + string(rune('a'+i%26)), CreatedBy: owner.ID}); err != nil {
			t.Fatal(err)
		}
	}
	if rec := e.send("POST", accDashboardsPath(acc), ownerTok, `{"name":"one too many","panels":[]}`); rec.Code != 409 {
		t.Fatalf("51st dashboard: %d %s", rec.Code, rec.Body.String())
	}
}

func TestDashboardUpdateValidation(t *testing.T) {
	e := newEnv(t)
	_, ownerTok := e.user("alice")
	org := e.createOrg(ownerTok, "Acme")
	acc := e.orgAccount(org)
	d := e.createDashboard(ownerTok, acc, `{"name":"A","panels":[]}`)
	for body, field := range map[string]string{
		`{"name":"A","panels":[{"title":"T","type":"pie","query":"up","unit":"none","width":"full"}],"updatedAt":"` + d.UpdatedAt + `"}`: "panels[0].type",
		`{"name":"A","panels":[]}`: "updatedAt",
		`{"name":"a\u0007","panels":[],"updatedAt":"` + d.UpdatedAt + `"}`: "name",
	} {
		rec := e.send("PUT", dashboardPath(acc, d.ID), ownerTok, body)
		var got struct{ Error, Field string }
		decode(t, rec, &got)
		if rec.Code != 400 || got.Field != field || field == "name" && !strings.Contains(got.Error, "without control characters") {
			t.Errorf("%s: %d %s", field, rec.Code, rec.Body.String())
		}
	}
	if got, _ := e.getDashboard(ownerTok, acc, d.ID); got.UpdatedAt != d.UpdatedAt {
		t.Fatalf("invalid PUT changed the dashboard: %+v", got)
	}
}
