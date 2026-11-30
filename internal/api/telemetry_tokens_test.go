package api

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/asterism-dev/observatory/internal/store"
)

type telemetryTokenTest struct {
	ID, Name, Token, CreatedBy string
	LastUsedAt                 *time.Time
}

func (e *env) createTelemetryToken(tok string, acc uuid.UUID, name string) telemetryTokenTest {
	e.t.Helper()
	rec := e.send("POST", accTokensPath(acc), tok, `{"name":"`+name+`"}`)
	if rec.Code != 201 {
		e.t.Fatalf("create token: %d %s", rec.Code, rec.Body.String())
	}
	var got telemetryTokenTest
	decode(e.t, rec, &got)
	return got
}

func (e *env) grafana(header string) (uuid.UUID, int) {
	req := httptest.NewRequest("GET", "/grafana/prometheus/api/v1/query", nil)
	if header != "" {
		req.Header.Set("Authorization", header)
	}
	acc, _, status := e.api.grafanaAuth(req)
	return acc, status
}

func TestTokenNeedsAccountRights(t *testing.T) {
	e := newEnv(t)
	_, ownerTok := e.user("alice")
	bob, bobTok := e.user("bob")
	carol, carolTok := e.user("carol")
	org := e.createOrg(ownerTok, "Acme")
	acc := e.orgAccount(org)
	e.addMember(org, bob, store.RoleMember)
	e.addMember(org, carol, store.RoleAdmin)
	e.bindAccount(acc, bob, "member")

	for _, rec := range []*httptest.ResponseRecorder{e.do("GET", accTokensPath(acc), bobTok), e.send("POST", accTokensPath(acc), bobTok, `{"name":"g"}`)} {
		if rec.Code != 403 {
			t.Fatalf("member: %d", rec.Code)
		}
	}
	e.denyIn(acc, carol.ID, "telemetry:token:create")
	if rec := e.do("GET", accTokensPath(acc), carolTok); rec.Code != 200 {
		t.Fatalf("admin without create lists: %d", rec.Code)
	}
	if rec := e.send("POST", accTokensPath(acc), carolTok, `{"name":"g"}`); rec.Code != 403 {
		t.Fatalf("admin with deny: %d %s", rec.Code, rec.Body.String())
	}
	es := e.audit("telemetry:token:create")
	if len(es) != 2 {
		t.Fatalf("denied audits: %+v", es)
	}
	for _, a := range es {
		if a.Result != store.ResultDenied {
			t.Fatalf("audit: %+v", a)
		}
	}
}

func TestTokenCreateAdmin(t *testing.T) {
	e := newEnv(t)
	alice, tok := e.user("alice")
	org := e.createOrg(tok, "Acme")
	acc := e.orgAccount(org)

	created := e.createTelemetryToken(tok, acc, "grafana-prod")
	if !strings.HasPrefix(created.Token, "obs_grafana_") || created.Name != "grafana-prod" || created.CreatedBy != alice.ID.String() {
		t.Fatalf("created: %+v", created)
	}
	for _, body := range []string{`{"name":""}`, `{"name":"` + strings.Repeat("a", 65) + `"}`, `{}`} {
		if rec := e.send("POST", accTokensPath(acc), tok, body); rec.Code != 400 {
			t.Fatalf("%s: %d", body, rec.Code)
		}
	}
	if rec := e.send("POST", accTokensPath(acc), tok, `{"name":"grafana-prod"}`); rec.Code != 409 {
		t.Fatalf("duplicate: %d", rec.Code)
	}

	rec := e.do("GET", accTokensPath(acc), tok)
	if rec.Code != 200 || strings.Contains(rec.Body.String(), created.Token) || strings.Contains(rec.Body.String(), `"token"`) {
		t.Fatalf("list: %d %s", rec.Code, rec.Body.String())
	}
	var list []telemetryTokenTest
	decode(t, rec, &list)
	if len(list) != 1 || list[0].ID != created.ID || list[0].Name != "grafana-prod" {
		t.Fatalf("list: %+v", list)
	}

	got, status := e.grafana("Bearer " + created.Token)
	if status != http.StatusOK || got != acc {
		t.Fatalf("auth: %v %d", got, status)
	}
	decode(t, e.do("GET", accTokensPath(acc), tok), &list)
	if list[0].LastUsedAt == nil {
		t.Fatal("last used not touched")
	}
	if es := e.audit(store.ActionGrafanaTokenCreate); len(es) != 1 || es[0].Details["name"] != "grafana-prod" || es[0].Resource != "obs:telemetry:"+acc.String()+":token/"+created.ID {
		t.Fatalf("audit: %+v", es)
	}
}

func TestTokenRevoke(t *testing.T) {
	e := newEnv(t)
	_, tok := e.user("alice")
	_, otherTok := e.user("bob")
	org := e.createOrg(tok, "Acme")
	acc, other := e.orgAccount(org), e.orgAccount(e.createOrg(otherTok, "Other"))
	created := e.createTelemetryToken(tok, acc, "g")
	if _, status := e.grafana("Bearer " + created.Token); status != 200 {
		t.Fatal(status)
	}

	if rec := e.do("DELETE", accTokensPath(other)+"/"+created.ID, otherTok); rec.Code != 404 {
		t.Fatalf("other org: %d", rec.Code)
	}
	if rec := e.do("DELETE", accTokensPath(acc)+"/"+created.ID, tok); rec.Code != 204 {
		t.Fatalf("revoke: %d", rec.Code)
	}
	if rec := e.do("DELETE", accTokensPath(acc)+"/"+created.ID, tok); rec.Code != 404 {
		t.Fatalf("revoke again: %d", rec.Code)
	}
	if _, status := e.grafana("Bearer " + created.Token); status != 401 {
		t.Fatalf("revoked token: %d", status)
	}
	if rec := e.do("GET", accTokensPath(acc), tok); rec.Body.String() != "[]\n" {
		t.Fatalf("list: %s", rec.Body.String())
	}
	if es := e.audit(store.ActionGrafanaTokenRevoke); len(es) != 1 || es[0].ActorKind != store.ActorUser || es[0].Details["name"] != "g" {
		t.Fatalf("audit: %+v", es)
	}
	e.createTelemetryToken(tok, acc, "g")
}

func TestTokenDiesWithCreatorAccess(t *testing.T) {
	e := newEnv(t)
	_, ownerTok := e.user("alice")
	bob, bobTok := e.user("bob")
	carol, carolTok := e.user("carol")
	dave, daveTok := e.user("dave")
	org := e.createOrg(ownerTok, "Acme")
	e.addMember(org, bob, store.RoleAdmin)
	e.addMember(org, carol, store.RoleAdmin)
	e.addMember(org, dave, store.RoleAdmin)
	acc := e.orgAccount(org)
	now := time.Now()
	e.api.now = func() time.Time { return now }

	demoted := e.createTelemetryToken(bobTok, acc, "bob")
	denied := e.createTelemetryToken(carolTok, acc, "carol")
	removed := e.createTelemetryToken(daveTok, acc, "dave")
	for _, tok := range []string{demoted.Token, denied.Token, removed.Token} {
		if _, status := e.grafana("Bearer " + tok); status != 200 {
			t.Fatal(status)
		}
	}

	if rec := e.send("PATCH", "/api/orgs/"+org.String()+"/members/"+bob.ID.String(), ownerTok, `{"role":"member"}`); rec.Code != 204 {
		t.Fatalf("demote: %d %s", rec.Code, rec.Body.String())
	}
	if rec := e.do("DELETE", "/api/orgs/"+org.String()+"/members/"+dave.ID.String(), ownerTok); rec.Code != 204 {
		t.Fatalf("remove: %d %s", rec.Code, rec.Body.String())
	}
	e.denyIn(acc, carol.ID, "telemetry:token:create")
	if _, status := e.grafana("Bearer " + demoted.Token); status != 200 {
		t.Fatalf("within cache: %d", status)
	}

	now = now.Add(61 * time.Second)
	for _, tok := range []string{demoted.Token, denied.Token, removed.Token} {
		if _, status := e.grafana("Bearer " + tok); status != 401 {
			t.Fatalf("after expiry: %d", status)
		}
		if _, err := e.store.TelemetryTokenBySecret(context.Background(), tok); !errors.Is(err, store.ErrNotFound) {
			t.Fatalf("not revoked: %v", err)
		}
	}
	if es := e.audit(store.ActionGrafanaTokenRevoke); len(es) != 3 || es[0].ActorKind != store.ActorSystem {
		t.Fatalf("audit: %+v", es)
	}
}

// A creator who holds token:create only from some addresses keeps the token; a request from elsewhere is refused, not revoking it.
func TestTokenSurvivesCreatorCondition(t *testing.T) {
	e := newEnv(t)
	_, ownerTok := e.user("alice")
	bob, bobTok := e.user("bob")
	org := e.createOrg(ownerTok, "Acme")
	acc := e.orgAccount(org)
	e.addMember(org, bob, store.RoleMember)
	var role uuid.UUID
	if err := e.pool.QueryRow(context.Background(), `INSERT INTO roles (org_id, name) VALUES ($1, 'office') RETURNING id`, org).Scan(&role); err != nil {
		t.Fatal(err)
	}
	// httptest requests come from 192.0.2.1.
	e.exec(`INSERT INTO policy_rules (role_id, position, effect, actions, resources, conditions) VALUES ($1, 0, 'allow', '{telemetry:token:*}', '{obs:telemetry:*:*}',
		'[{"op":"IpAddress","key":"obs:SourceIp","values":["192.0.2.0/24"]}]')`, role)
	e.exec(`INSERT INTO account_bindings (account_id, user_id, role_id) VALUES ($1, $2, $3)`, acc, bob.ID, role)
	e.reloadIAM()
	created := e.createTelemetryToken(bobTok, acc, "office")

	req := httptest.NewRequest("GET", "/grafana/prometheus/api/v1/query", nil)
	req.RemoteAddr = "203.0.113.9:4000"
	req.Header.Set("Authorization", "Bearer "+created.Token)
	if _, _, status := e.api.grafanaAuth(req); status != 401 {
		t.Fatalf("outside the condition: %d", status)
	}
	if _, err := e.store.TelemetryTokenBySecret(context.Background(), created.Token); err != nil {
		t.Fatalf("revoked on a failed condition: %v", err)
	}
	if _, status := e.grafana("Bearer " + created.Token); status != 200 {
		t.Fatalf("inside the condition: %d", status)
	}
}

func TestGrafanaAuthIgnoresCookies(t *testing.T) {
	e := newEnv(t)
	_, tok := e.user("alice")
	org := e.createOrg(tok, "Acme")
	created := e.createTelemetryToken(tok, e.orgAccount(org), "g")

	req := httptest.NewRequest("GET", "/grafana/prometheus/api/v1/query", nil)
	req.AddCookie(&http.Cookie{Name: "obs_session", Value: tok})
	if _, _, status := e.api.grafanaAuth(req); status != 401 {
		t.Fatalf("cookie: %d", status)
	}
	req.AddCookie(&http.Cookie{Name: "obs_session", Value: created.Token})
	if _, _, status := e.api.grafanaAuth(req); status != 401 {
		t.Fatalf("token cookie: %d", status)
	}
	for _, h := range []string{"", "Bearer " + tok, "Basic " + created.Token, created.Token, "Bearer"} {
		if _, status := e.grafana(h); status != 401 {
			t.Fatalf("%q: %d", h, status)
		}
	}
	if _, status := e.grafana("bearer " + created.Token); status != 200 {
		t.Fatalf("lower-case scheme: %d", status)
	}
}

func TestTokenRevokedWhenCreatorRemoved(t *testing.T) {
	e := newEnv(t)
	_, ownerTok := e.user("alice")
	bob, bobTok := e.user("bob")
	carol, carolTok := e.user("carol")
	org := e.createOrg(ownerTok, "Acme")
	e.addMember(org, bob, store.RoleAdmin)
	e.addMember(org, carol, store.RoleAdmin)
	acc := e.orgAccount(org)
	removed := e.createTelemetryToken(bobTok, acc, "bob")
	left := e.createTelemetryToken(carolTok, acc, "carol")
	kept := e.createTelemetryToken(ownerTok, acc, "alice")

	// Neither token is used before its creator goes, so only the membership change can revoke it.
	if rec := e.do("DELETE", "/api/orgs/"+org.String()+"/members/"+bob.ID.String(), ownerTok); rec.Code != 204 {
		t.Fatalf("remove: %d %s", rec.Code, rec.Body.String())
	}
	if rec := e.do("DELETE", "/api/orgs/"+org.String()+"/members/"+carol.ID.String(), carolTok); rec.Code != 204 {
		t.Fatalf("leave: %d %s", rec.Code, rec.Body.String())
	}
	var list []telemetryTokenTest
	decode(t, e.do("GET", accTokensPath(acc), ownerTok), &list)
	if len(list) != 1 || list[0].ID != kept.ID {
		t.Fatalf("list: %+v", list)
	}
	es := e.audit(store.ActionGrafanaTokenRevoke)
	if len(es) != 2 {
		t.Fatalf("audit: %+v", es)
	}
	for _, a := range es {
		if a.ActorKind != store.ActorSystem || (a.Details["name"] != "bob" && a.Details["name"] != "carol") {
			t.Fatalf("audit: %+v", a)
		}
	}

	e.addMember(org, bob, store.RoleAdmin)
	e.addMember(org, carol, store.RoleAdmin)
	for _, tok := range []string{removed.Token, left.Token} {
		if _, status := e.grafana("Bearer " + tok); status != 401 {
			t.Fatalf("revived after re-add: %d", status)
		}
	}
}
