package api

import (
	"context"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/asterism-dev/observatory/internal/auth"
	"github.com/asterism-dev/observatory/internal/policy"
	"github.com/asterism-dev/observatory/internal/store"
)

// accountRoutes exposes accountFromPath and authorize until real account routes exist.
func (e *env) accountRoutes() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /t/{account}", func(w http.ResponseWriter, r *http.Request) {
		acc, ok := e.api.accountFromPath(w, r)
		if !ok {
			return
		}
		ctx := policy.Context{"obs:SourceIp": {"10.9.9.9"}}
		if a := r.URL.Query().Get("action"); a != "" && !e.api.authorize(w, r, acc.ID, a, policy.NewID("compute", acc.ID, "vm", uuid.Nil.String()), ctx) {
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"id": acc.ID})
	})
	return (&auth.Handler{Store: e.store}).Require(mux)
}

func (e *env) get(h http.Handler, path, token string) *httptest.ResponseRecorder {
	req := httptest.NewRequest("GET", path, nil)
	req.Header.Set("Authorization", "Bearer "+token)
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	return rec
}

func (e *env) reloadIAM() {
	e.t.Helper()
	if err := e.api.iam.Reload(context.Background()); err != nil {
		e.t.Fatal(err)
	}
}

func (e *env) defaultAccount(u store.User) (acc, org uuid.UUID) {
	e.t.Helper()
	if err := e.pool.QueryRow(context.Background(), `SELECT a.id, a.org_id FROM accounts a JOIN orgs o ON o.id = a.org_id
		WHERE o.personal_for = $1 AND a.name = 'default'`, u.ID).Scan(&acc, &org); err != nil {
		e.t.Fatal(err)
	}
	return acc, org
}

func TestAccountRouteForeignAccount404(t *testing.T) {
	e := newEnv(t)
	alice, aliceTok := e.user("alice")
	bob, _ := e.user("bob")
	h := e.accountRoutes()
	own, _ := e.defaultAccount(alice)
	foreign, _ := e.defaultAccount(bob)

	if rec := e.get(h, "/t/"+own.String(), aliceTok); rec.Code != 200 {
		t.Fatalf("own account: %d %s", rec.Code, rec.Body)
	}
	for _, p := range []string{foreign.String(), uuid.NewString(), "nope", strings.ToUpper(own.String())} {
		rec := e.get(h, "/t/"+p, aliceTok)
		if rec.Code != 404 || !strings.Contains(rec.Body.String(), `"error":"not found"`) {
			t.Fatalf("%s: %d %s", p, rec.Code, rec.Body)
		}
	}
}

func TestAccountFromPathPlatformAndBinding(t *testing.T) {
	e := newEnv(t)
	alice, _ := e.user("alice")
	bob, bobTok := e.user("bob")
	h := e.accountRoutes()
	var platform uuid.UUID
	if err := e.pool.QueryRow(context.Background(), `SELECT id FROM accounts WHERE platform`).Scan(&platform); err != nil {
		t.Fatal(err)
	}
	if rec := e.get(h, "/t/"+platform.String(), bobTok); rec.Code != 200 {
		t.Fatalf("platform: %d", rec.Code)
	}
	acc, _ := e.defaultAccount(alice)
	if rec := e.get(h, "/t/"+acc.String(), bobTok); rec.Code != 404 {
		t.Fatalf("unbound: %d", rec.Code)
	}
	e.exec(`INSERT INTO account_bindings (account_id, user_id, builtin) VALUES ($1, $2, 'viewer')`, acc, bob.ID)
	e.reloadIAM()
	if rec := e.get(h, "/t/"+acc.String(), bobTok); rec.Code != 200 {
		t.Fatalf("viewer binding: %d", rec.Code)
	}
}

func TestAuthorizeAccount(t *testing.T) {
	e := newEnv(t)
	alice, _ := e.user("alice")
	bob, bobTok := e.user("bob")
	carol, carolTok := e.user("carol")
	h := e.accountRoutes()
	acc, org := e.defaultAccount(alice)
	e.exec(`INSERT INTO account_bindings (account_id, user_id, builtin) VALUES ($1, $2, 'viewer')`, acc, bob.ID)
	var role uuid.UUID
	if err := e.pool.QueryRow(context.Background(), `INSERT INTO roles (org_id, name) VALUES ($1, 'net') RETURNING id`, org).Scan(&role); err != nil {
		t.Fatal(err)
	}
	// httptest requests come from 192.0.2.1 without TLS; the caller's SourceIp must be overwritten.
	e.exec(`INSERT INTO policy_rules (role_id, position, effect, actions, resources, conditions) VALUES ($1, 0, 'allow', '{compute:vm:read}', '{obs:*:*:*}',
		'[{"op":"IpAddress","key":"obs:SourceIp","values":["192.0.2.0/24"]},{"op":"Bool","key":"obs:SecureTransport","values":["false"]},{"op":"DateGreaterThan","key":"obs:CurrentTime","values":["2020-01-01T00:00:00Z"]}]')`, role)
	e.exec(`INSERT INTO account_bindings (account_id, user_id, role_id) VALUES ($1, $2, $3)`, acc, carol.ID, role)
	e.reloadIAM()

	path := "/t/" + acc.String() + "?action="
	if rec := e.get(h, path+"compute:vm:read", bobTok); rec.Code != 200 {
		t.Fatalf("viewer read: %d", rec.Code)
	}
	if rec := e.get(h, path+"compute:vm:read", carolTok); rec.Code != 200 {
		t.Fatalf("request keys: %d", rec.Code)
	}
	if rec := e.get(h, path+"compute:vm:create", bobTok); rec.Code != 403 {
		t.Fatalf("viewer create: %d", rec.Code)
	}
	denied := e.audit("compute:vm:create")
	want := policy.NewID("compute", acc, "vm", uuid.Nil.String()).String()
	if len(denied) != 1 || denied[0].Result != store.ResultDenied || denied[0].Resource != want || denied[0].OrgID == nil || *denied[0].OrgID != org {
		t.Fatalf("audit: %+v", denied)
	}
}

func TestMeListsAccounts(t *testing.T) {
	e := newEnv(t)
	alice, _ := e.user("alice")
	bob, bobTok := e.user("bob")
	acc, org := e.defaultAccount(alice)
	e.exec(`INSERT INTO account_bindings (account_id, user_id, builtin) VALUES ($1, $2, 'viewer')`, acc, bob.ID)
	e.reloadIAM()
	own, _ := e.defaultAccount(bob)

	var got struct {
		Orgs     []struct{ ID string }
		Accounts []struct {
			ID, OrgID, Name, Role string
			Platform              bool
			Permissions           []string
		}
	}
	decode(t, e.do("GET", "/api/me", bobTok), &got)
	if len(got.Orgs) != 1 || len(got.Accounts) != 2 {
		t.Fatalf("me: %+v", got)
	}
	for _, a := range got.Accounts {
		switch a.ID {
		case own.String():
			if a.Role != "admin" || a.Name != "default" || a.Platform || !slices.Contains(a.Permissions, "compute:node:create") {
				t.Fatalf("own: %+v", a)
			}
		case acc.String():
			if a.Role != "viewer" || a.OrgID != org.String() || !slices.Contains(a.Permissions, "compute:vm:read") || slices.Contains(a.Permissions, "compute:vm:create") {
				t.Fatalf("shared: %+v", a)
			}
		default:
			t.Fatalf("unexpected account %+v", a)
		}
	}
}

func TestMePermissionsSkipConditionalAllows(t *testing.T) {
	e := newEnv(t)
	alice, _ := e.user("alice")
	carol, carolTok := e.user("carol")
	acc, org := e.defaultAccount(alice)
	var role uuid.UUID
	if err := e.pool.QueryRow(context.Background(), `INSERT INTO roles (org_id, name) VALUES ($1, 'cond') RETURNING id`, org).Scan(&role); err != nil {
		t.Fatal(err)
	}
	e.exec(`INSERT INTO policy_rules (role_id, position, effect, actions, resources, conditions) VALUES ($1, 0, 'allow', '{compute:vm:read}', '{obs:*:*:*}',
		'[{"op":"NotIpAddress","key":"obs:SourceIp","values":["10.0.0.0/8"]}]')`, role)
	e.exec(`INSERT INTO account_bindings (account_id, user_id, role_id) VALUES ($1, $2, $3)`, acc, carol.ID, role)
	e.reloadIAM()

	var got struct {
		Accounts []struct {
			ID, Role    string
			Permissions []string
		}
	}
	decode(t, e.do("GET", "/api/me", carolTok), &got)
	for _, a := range got.Accounts {
		if a.ID == acc.String() && (a.Role != "custom" || len(a.Permissions) != 0) {
			t.Fatalf("conditional allow listed: %+v", a)
		}
	}
}
