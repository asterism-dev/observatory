package api

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/asterism-dev/observatory/internal/fleet"
	"github.com/asterism-dev/observatory/internal/integrations"
	"github.com/asterism-dev/observatory/internal/store"
)

const (
	dummyGitHub = "ghp_dummy0000000000000000"
	dummyAccess = "sk-ant-oat01-dummyaccess0000"
	dummyRefres = "sk-ant-ort01-dummyrefresh000"
)

type fakeVerifier struct {
	mu   sync.Mutex
	got  []string
	err  error
	name string
}

func (f *fakeVerifier) Verify(_ context.Context, _ integrations.Kind, _ integrations.Source, token string) (integrations.Account, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.got = append(f.got, token)
	if f.err != nil {
		return integrations.Account{}, f.err
	}
	name := f.name
	if name == "" {
		name = "octocat"
	}
	return integrations.Account{Name: name, Scopes: "repo"}, nil
}

type fakeOAuth struct {
	mu        sync.Mutex
	codes     []string
	noRefresh bool
}

func (*fakeOAuth) AuthorizeURL(state, challenge string) string {
	return "https://claude.test/authorize?state=" + state + "&code_challenge=" + challenge
}

func (f *fakeOAuth) Exchange(_ context.Context, code, _, verifier string) (integrations.OAuthTokens, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.codes = append(f.codes, code)
	if verifier == "" {
		return integrations.OAuthTokens{}, integrations.ErrRejected
	}
	refresh := dummyRefres
	if f.noRefresh {
		refresh = ""
	}
	return integrations.OAuthTokens{Access: dummyAccess, Refresh: refresh, ExpiresAt: time.Now().Add(8 * time.Hour), Email: "me@example.com"}, nil
}

func (*fakeOAuth) Refresh(context.Context, string) (integrations.OAuthTokens, error) {
	return integrations.OAuthTokens{}, integrations.ErrUnreachable
}

func accIntegrationsPath(acc uuid.UUID) string {
	return "/api/accounts/" + acc.String() + "/integrations"
}

// integrationsPath is the integrations collection of org's default account.
func (e *env) integrationsPath(org uuid.UUID) string { return accIntegrationsPath(e.orgAccount(org)) }

type integrationListJSON struct {
	Integrations []struct {
		ID, Kind, Source, AccountID, Mode, Account, Status string
		Tags                                               map[string]string
		WasInVM                                            bool `json:"wasInVm"`
		CanEdit, CanDelete, CanUse                         bool
	}
}

func (e *env) listIntegrations(tok string, org uuid.UUID) integrationListJSON {
	e.t.Helper()
	rec := e.do("GET", e.integrationsPath(org), tok)
	if rec.Code != 200 {
		e.t.Fatalf("list integrations: %d %s", rec.Code, rec.Body.String())
	}
	var got integrationListJSON
	decode(e.t, rec, &got)
	return got
}

func (e *env) connect(tok string, org uuid.UUID, body string) string {
	e.t.Helper()
	rec := e.send("POST", e.integrationsPath(org), tok, body)
	if rec.Code != 201 {
		e.t.Fatalf("connect %s: %d %s", body, rec.Code, rec.Body.String())
	}
	var got struct{ ID string }
	decode(e.t, rec, &got)
	return got.ID
}

func githubBody(extra string) string {
	return `{"kind":"github","source":"pat","token":"` + dummyGitHub + `"` + extra + `}`
}

func captureLogs(t *testing.T) *bytes.Buffer {
	var buf bytes.Buffer
	prev := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&buf, &slog.HandlerOptions{Level: slog.LevelDebug})))
	t.Cleanup(func() { slog.SetDefault(prev) })
	return &buf
}

func noSecrets(t *testing.T, what, s string) {
	t.Helper()
	for _, bad := range []string{dummyGitHub, dummyAccess, dummyRefres, "obsph_"} {
		if strings.Contains(s, bad) {
			t.Fatalf("%s contains %q: %s", what, bad, s)
		}
	}
}

func (e *env) allAudit() []store.AuditEntry {
	e.t.Helper()
	es, err := e.store.AuditEntries(context.Background(), store.AuditFilter{Limit: 1000})
	if err != nil {
		e.t.Fatal(err)
	}
	return es
}

func (e *env) noSecretsInAudit() {
	e.t.Helper()
	for _, a := range e.allAudit() {
		noSecrets(e.t, "audit "+a.Action, a.Resource+" "+strings.Join(detailStrings(a.Details), " "))
	}
}

func TestIntegrationsConnectAndList(t *testing.T) {
	logs := captureLogs(t)
	e := newEnv(t)
	_, ownerTok := e.user("alice")
	bob, bobTok := e.user("bob")
	org := e.createOrg(ownerTok, "Acme")
	e.addMember(org, bob, store.RoleMember)
	e.bindAccount(e.orgAccount(org), bob, "member")

	rec := e.send("POST", e.integrationsPath(org), bobTok, githubBody(""))
	noSecrets(t, "connect", rec.Body.String())
	if rec.Code != 201 {
		t.Fatalf("connect: %d %s", rec.Code, rec.Body.String())
	}
	var created struct{ ID, Account string }
	decode(t, rec, &created)
	if created.Account != "octocat" {
		t.Fatalf("account: %+v", created)
	}
	rec = e.do("GET", e.integrationsPath(org), bobTok)
	noSecrets(t, "list", rec.Body.String())
	var list integrationListJSON
	decode(t, rec, &list)
	acc := e.orgAccount(org)
	if len(list.Integrations) != 1 || list.Integrations[0].ID != created.ID || list.Integrations[0].Kind != "github" || list.Integrations[0].AccountID != acc.String() ||
		len(list.Integrations[0].Tags) != 0 || list.Integrations[0].Mode != "proxy" || list.Integrations[0].Account != "octocat" ||
		!list.Integrations[0].CanEdit || !list.Integrations[0].CanDelete || !list.Integrations[0].CanUse {
		t.Fatalf("list: %s", rec.Body.String())
	}
	// Nothing is private inside an account.
	if got := e.listIntegrations(ownerTok, org); len(got.Integrations) != 1 {
		t.Fatalf("owner does not see bob's integration: %+v", got)
	}
	es := e.audit(store.ActionIntegrationSet)
	if len(es) != 1 || es[0].Resource != "obs:integrations:"+acc.String()+":integration/"+created.ID || es[0].Details["account"] != "octocat" || es[0].Details["created"] != true ||
		es[0].Details["kind"] != "github" || es[0].Details["mode"] != "proxy" {
		t.Fatalf("audit: %+v", es)
	}
	e.noSecretsInAudit()
	noSecrets(t, "logs", logs.String())
}

func TestConnectTrimsToken(t *testing.T) {
	e := newEnv(t)
	_, ownerTok := e.user("alice")
	org := e.createOrg(ownerTok, "Acme")
	rec := e.send("POST", e.integrationsPath(org), ownerTok, `{"kind":"github","source":"pat","token":" `+dummyGitHub+`\n"}`)
	if rec.Code != 201 || len(e.verifier.got) != 1 || e.verifier.got[0] != dummyGitHub {
		t.Fatalf("trim: %d %s %q", rec.Code, rec.Body.String(), e.verifier.got)
	}
	rec = e.send("POST", e.integrationsPath(org), ownerTok, `{"kind":"linear","source":"api-key","token":"ghp_dummy 000000000000"}`)
	if rec.Code != 400 || len(e.verifier.got) != 1 {
		t.Fatalf("inner space: %d %s %q", rec.Code, rec.Body.String(), e.verifier.got)
	}
	noSecrets(t, "error", rec.Body.String())
	for _, body := range []string{
		`{"kind":"nope","source":"pat","token":"` + dummyGitHub + `"}`,
		`{"kind":"github","source":"api-key","token":"` + dummyGitHub + `"}`,
		`{"kind":"claude","source":"oauth","token":"` + dummyAccess + `"}`,
		`{"kind":"linear","source":"api-key","mode":"both","token":"` + dummyGitHub + `"}`,
	} {
		if rec := e.send("POST", e.integrationsPath(org), ownerTok, body); rec.Code != 400 {
			t.Fatalf("%s: %d %s", body, rec.Code, rec.Body.String())
		}
	}
}

func TestIntegrationsVerifyFailures(t *testing.T) {
	e := newEnv(t)
	_, ownerTok := e.user("alice")
	org := e.createOrg(ownerTok, "Acme")
	for _, c := range []struct {
		err  error
		code int
		msg  string
	}{
		{integrations.ErrRejected, 400, "verification failed: provider rejected the token"},
		{integrations.ErrUnreachable, 502, "provider unreachable"},
	} {
		e.verifier.err = c.err
		rec := e.send("POST", e.integrationsPath(org), ownerTok, githubBody(""))
		var got struct{ Error string }
		decode(t, rec, &got)
		if rec.Code != c.code || got.Error != c.msg {
			t.Fatalf("%v: %d %s", c.err, rec.Code, rec.Body.String())
		}
	}
	e.verifier.err = nil
	rec := e.send("POST", e.integrationsPath(org), ownerTok, githubBody(`,"dryRun":true`))
	var got struct{ Account, ID string }
	decode(t, rec, &got)
	if rec.Code != 200 || got.Account != "octocat" || got.ID != "" {
		t.Fatalf("dry run: %d %s", rec.Code, rec.Body.String())
	}
	if l := e.listIntegrations(ownerTok, org); len(l.Integrations) != 0 {
		t.Fatalf("stored: %+v", l)
	}
	if es := e.audit(store.ActionIntegrationSet); len(es) != 0 {
		t.Fatalf("audited: %+v", es)
	}
}

func TestIntegrationsPermissions(t *testing.T) {
	e := newEnv(t)
	_, ownerTok := e.user("alice")
	bob, bobTok := e.user("bob")
	carol, carolTok := e.user("carol")
	_, daveTok := e.user("dave")
	org := e.createOrg(ownerTok, "Acme")
	acc := e.orgAccount(org)
	e.addMember(org, bob, store.RoleMember)
	e.addMember(org, carol, store.RoleMember)
	e.bindAccount(acc, bob, "member")
	e.bindAccount(acc, carol, "viewer")

	id := e.connect(bobTok, org, githubBody(""))
	if rec := e.send("POST", e.integrationsPath(org), bobTok, githubBody("")); rec.Code != 409 {
		t.Fatalf("second github: %d %s", rec.Code, rec.Body.String())
	}
	if rec := e.send("POST", e.integrationsPath(org), carolTok, githubBody("")); rec.Code != 403 {
		t.Fatalf("viewer connects: %d", rec.Code)
	}
	if es := e.audit("integrations:integration:set"); len(es) != 1 || es[0].Result != store.ResultDenied || es[0].Resource != "obs:integrations:"+acc.String()+":integration/-" {
		t.Fatalf("denied audit: %+v", es[0])
	}
	if l := e.listIntegrations(carolTok, org); len(l.Integrations) != 1 || l.Integrations[0].CanEdit || l.Integrations[0].CanDelete || l.Integrations[0].CanUse {
		t.Fatalf("viewer list: %+v", l)
	}
	for _, c := range []struct{ method, path, body string }{
		{"PATCH", e.integrationsPath(org) + "/" + id, `{"mode":"vm"}`},
		{"PUT", e.integrationsPath(org) + "/" + id + "/token", `{"token":"` + dummyGitHub + `"}`},
		{"PUT", e.integrationsPath(org) + "/" + id + "/tags", `{"tags":{"a":"b"}}`},
		{"DELETE", e.integrationsPath(org) + "/" + id, ""},
	} {
		if rec := e.send(c.method, c.path, carolTok, c.body); rec.Code != 403 {
			t.Fatalf("viewer %s: %d", c.method, rec.Code)
		}
		if rec := e.send(c.method, c.path, daveTok, c.body); rec.Code != 404 {
			t.Fatalf("outsider %s: %d", c.method, rec.Code)
		}
	}
	e.bindRule(org, acc, bob, "deny", "integrations:integration:delete")
	if rec := e.do("DELETE", e.integrationsPath(org)+"/"+id, bobTok); rec.Code != 403 {
		t.Fatalf("denied delete: %d", rec.Code)
	}
	if rec := e.do("DELETE", e.integrationsPath(org)+"/"+id, ownerTok); rec.Code != 204 {
		t.Fatalf("delete: %d", rec.Code)
	}
	if es := e.audit(store.ActionIntegrationDelete); len(es) != 1 || es[0].Result != store.ResultAllowed || es[0].Details["kind"] != "github" {
		t.Fatalf("delete audit: %+v", es)
	}
}

func TestIntegrationReplaceAndMode(t *testing.T) {
	e := newEnv(t)
	_, ownerTok := e.user("alice")
	org := e.createOrg(ownerTok, "Acme")
	id := e.connect(ownerTok, org, githubBody(""))
	path := e.integrationsPath(org) + "/" + id

	e.verifier.name = "hubot"
	rec := e.send("PUT", path+"/token", ownerTok, `{"token":"ghp_dummy1111111111111111"}`)
	var got struct{ Account string }
	decode(t, rec, &got)
	if rec.Code != 200 || got.Account != "hubot" {
		t.Fatalf("replace: %d %s", rec.Code, rec.Body.String())
	}
	if es := e.audit(store.ActionIntegrationSet); len(es) != 2 || es[0].Details["replaced"] != true || es[0].Details["account"] != "hubot" {
		t.Fatalf("replace audit: %+v", es)
	}
	if rec := e.send("PATCH", path, ownerTok, `{"mode":"vm"}`); rec.Code != 204 {
		t.Fatalf("mode: %d %s", rec.Code, rec.Body.String())
	}
	l := e.listIntegrations(ownerTok, org)
	if len(l.Integrations) != 1 || l.Integrations[0].Mode != "vm" || !l.Integrations[0].WasInVM || l.Integrations[0].Account != "hubot" {
		t.Fatalf("after mode: %+v", l)
	}
	if es := e.audit(store.ActionIntegrationSet); len(es) != 3 || es[0].Details["mode"] != "vm" || es[0].Details["previousMode"] != "proxy" {
		t.Fatalf("mode audit: %+v", es)
	}
	if rec := e.send("PATCH", path, ownerTok, `{"mode":"nope"}`); rec.Code != 400 {
		t.Fatalf("invalid mode: %d", rec.Code)
	}
	e.noSecretsInAudit()
}

func TestOAuthStateBoundToUser(t *testing.T) {
	e := newEnv(t)
	_, aliceTok := e.user("alice")
	bob, bobTok := e.user("bob")
	org := e.createOrg(aliceTok, "Acme")
	other := e.createOrg(aliceTok, "Other")
	e.addMember(org, bob, store.RoleMember)
	e.bindAccount(e.orgAccount(org), bob, "member")
	now := time.Now()
	e.api.signIns = integrations.NewSignIns[signIn](10*time.Minute, func() time.Time { return now })

	start := func(body string) string {
		rec := e.send("POST", e.integrationsPath(org)+"/claude/sign-in", aliceTok, body)
		var got struct{ URL, State string }
		decode(t, rec, &got)
		if rec.Code != 200 || got.State == "" || !strings.Contains(got.URL, got.State) {
			t.Fatalf("start: %d %s", rec.Code, rec.Body.String())
		}
		return got.State
	}
	finish := func(o uuid.UUID, tok, state, code string) int {
		rec := e.send("POST", e.integrationsPath(o)+"/claude/sign-in/finish", tok, `{"state":"`+state+`","code":"`+code+`"}`)
		noSecrets(t, "finish", rec.Body.String())
		return rec.Code
	}
	state := start(`{}`)
	if c := finish(org, bobTok, state, "code1"); c != 400 {
		t.Fatalf("other user: %d", c)
	}
	if c := finish(other, aliceTok, state, "code1"); c != 400 {
		t.Fatalf("other org: %d", c)
	}
	if c := finish(org, aliceTok, state, "code1#wrongstate"); c != 400 {
		t.Fatalf("state mismatch: %d", c)
	}
	rec := e.send("POST", e.integrationsPath(org)+"/claude/sign-in/finish", aliceTok, `{"state":"`+state+`","code":"code1#`+state+`"}`)
	var got struct{ ID, Account string }
	decode(t, rec, &got)
	if rec.Code != 201 || got.Account != "me@example.com" {
		t.Fatalf("finish: %d %s", rec.Code, rec.Body.String())
	}
	if strings.Join(e.oauth.codes, ",") != "code1" {
		t.Fatalf("exchange codes: %q", e.oauth.codes)
	}
	if c := finish(org, aliceTok, state, "code1"); c != 400 {
		t.Fatalf("reused: %d", c)
	}
	l := e.listIntegrations(aliceTok, org)
	if len(l.Integrations) != 1 || l.Integrations[0].Kind != "claude" || l.Integrations[0].Source != "oauth" || l.Integrations[0].Account != "me@example.com" {
		t.Fatalf("list: %+v", l)
	}

	state = start(`{"replaceId":"` + got.ID + `"}`)
	now = now.Add(11 * time.Minute)
	if c := finish(org, aliceTok, state, "code2"); c != 400 {
		t.Fatalf("expired: %d", c)
	}

	rec = e.send("POST", e.integrationsPath(org)+"/claude/sign-in", aliceTok, `{"replaceId":"`+got.ID+`"}`)
	var st struct{ State string }
	decode(t, rec, &st)
	if c := finish(org, aliceTok, st.State, "code3"); c != 200 {
		t.Fatalf("replace finish: %d", c)
	}
	if es := e.audit(store.ActionIntegrationSet); len(es) != 2 || es[0].Details["replaced"] != true || es[0].Details["source"] != "oauth" {
		t.Fatalf("audit: %+v", es)
	}
	e.noSecretsInAudit()
}

func TestVMIntegrationsLine(t *testing.T) {
	e := newEnv(t)
	alice, ownerTok := e.user("alice")
	bob, bobTok := e.user("bob")
	carol, carolTok := e.user("carol")
	org := e.createOrg(ownerTok, "Acme")
	acc := e.orgAccount(org)
	e.addMember(org, bob, store.RoleMember)
	e.addMember(org, carol, store.RoleMember)
	e.bindRule(org, acc, bob, "allow", "compute:vm:read")
	node := e.enrolledNode(ownerTok, org, "n1")
	vm := struct{ ID string }{e.legacyVM(org, alice.ID, node, "v")}
	id := e.connect(ownerTok, org, githubBody(""))
	path := vmsPath(acc) + "/" + vm.ID + "/integrations"

	get := func(tok string) string {
		rec := e.do("GET", path, tok)
		noSecrets(t, "vm integrations", rec.Body.String())
		if rec.Code != 200 {
			t.Fatalf("get: %d %s", rec.Code, rec.Body.String())
		}
		return strings.TrimSpace(rec.Body.String())
	}
	if got := get(ownerTok); got != `{"integrations":[{"kind":"github","id":"`+id+`","mode":"proxy"}]}` {
		t.Fatalf("owner: %s", got)
	}
	if got := get(bobTok); got != `{"integrations":[{"kind":"github"}]}` {
		t.Fatalf("without integration read: %s", got)
	}
	if rec := e.do("GET", path, carolTok); rec.Code != 404 {
		t.Fatalf("not in the account: %d", rec.Code)
	}
}

func TestVMEgressInfoCountsIntegrations(t *testing.T) {
	e := newEnv(t)
	alice, ownerTok := e.user("alice")
	org := e.createOrg(ownerTok, "Acme")
	node := e.enrolledNode(ownerTok, org, "n1")
	vm := struct{ ID string }{e.legacyVM(org, alice.ID, node, "v")}
	id := e.connect(ownerTok, org, githubBody(""))
	type info struct {
		Secrets int
		Hosts   []string
	}
	get := func() info {
		rec := e.do("GET", vmsPath(e.orgAccount(org))+"/"+vm.ID+"/egress", ownerTok)
		noSecrets(t, "egress", rec.Body.String())
		var got info
		decode(t, rec, &got)
		return got
	}
	if got := get(); got.Secrets != 1 || strings.Join(got.Hosts, ",") != "api.github.com,github.com,uploads.github.com" {
		t.Fatalf("proxy: %+v", got)
	}
	if rec := e.send("PATCH", e.integrationsPath(org)+"/"+id, ownerTok, `{"mode":"vm"}`); rec.Code != 204 {
		t.Fatalf("mode: %d", rec.Code)
	}
	if got := get(); got.Secrets != 0 {
		t.Fatalf("vm mode: %+v", got)
	}
}

func TestSignInStartAndFinishGuards(t *testing.T) {
	e := newEnv(t)
	_, aliceTok := e.user("alice")
	bob, bobTok := e.user("bob")
	org := e.createOrg(aliceTok, "Acme")
	e.addMember(org, bob, store.RoleMember)
	e.bindAccount(e.orgAccount(org), bob, "viewer")
	path := e.integrationsPath(org) + "/claude/sign-in"
	start := func(tok, body string) (int, string) {
		rec := e.send("POST", path, tok, body)
		var got struct{ State string }
		decode(t, rec, &got)
		return rec.Code, got.State
	}

	e.oauth.noRefresh = true
	_, state := start(aliceTok, `{}`)
	rec := e.send("POST", path+"/finish", aliceTok, `{"state":"`+state+`","code":"c"}`)
	if rec.Code != 502 || len(e.listIntegrations(aliceTok, org).Integrations) != 0 || len(e.audit(store.ActionIntegrationSet)) != 0 {
		t.Fatalf("no refresh: %d %s", rec.Code, rec.Body.String())
	}
	noSecrets(t, "no refresh", rec.Body.String())
	e.oauth.noRefresh = false

	e.connect(aliceTok, org, `{"kind":"claude","source":"setup-token","token":"`+dummyAccess+`"}`)
	if c, _ := start(aliceTok, `{}`); c != 409 {
		t.Fatalf("already connected: %d", c)
	}
	if c, _ := start(bobTok, `{}`); c != 403 {
		t.Fatalf("viewer starts: %d", c)
	}
	if c, _ := start(aliceTok, `{"tags":{"obs:owner":"x"}}`); c != 400 {
		t.Fatalf("reserved tag: %d", c)
	}

	orgGitHub := e.connect(aliceTok, org, githubBody(""))
	if c, _ := start(aliceTok, `{"replaceId":"`+orgGitHub+`"}`); c != 400 {
		t.Fatalf("replace non-claude: %d", c)
	}
	if c, _ := start(bobTok, `{"replaceId":"`+orgGitHub+`"}`); c != 403 {
		t.Fatalf("replace non-claude without rights: %d", c)
	}
}

func claudeSetupBody() string {
	return `{"kind":"claude","source":"setup-token","token":"` + dummyAccess + `"}`
}

type accountJSON struct {
	ID, Account, Source, Status string
	Position                    int
	Active                      bool
}

type claudeListJSON struct {
	Integrations []struct {
		ID         string
		Mode       string
		AutoSwitch bool
		Accounts   []accountJSON
		LastSwitch *struct{ FromID, ToID, From, To string }
	}
}

func (e *env) claudeAccounts(tok string, org uuid.UUID) ([]accountJSON, string) {
	e.t.Helper()
	rec := e.do("GET", e.integrationsPath(org), tok)
	if rec.Code != 200 {
		e.t.Fatalf("list: %d %s", rec.Code, rec.Body.String())
	}
	var got claudeListJSON
	decode(e.t, rec, &got)
	if len(got.Integrations) != 1 {
		e.t.Fatalf("list: %s", rec.Body.String())
	}
	return got.Integrations[0].Accounts, rec.Body.String()
}

func (e *env) addAccount(tok string, org uuid.UUID, id, name string) string {
	e.t.Helper()
	e.verifier.name = name
	rec := e.send("POST", e.integrationsPath(org)+"/"+id+"/accounts", tok, `{"source":"setup-token","token":"`+dummyAccess+`"}`)
	noSecrets(e.t, "add account", rec.Body.String())
	if rec.Code != 201 {
		e.t.Fatalf("add account: %d %s", rec.Code, rec.Body.String())
	}
	var got struct{ ID string }
	decode(e.t, rec, &got)
	return got.ID
}

func TestAddAccountRefusedOutsideOwnedProxy(t *testing.T) {
	e := newEnv(t)
	_, tok := e.user("alice")
	org := e.createOrg(tok, "Acme")
	id := e.connect(tok, org, `{"kind":"claude","source":"setup-token","mode":"vm","token":"`+dummyAccess+`"}`)
	rec := e.send("POST", e.integrationsPath(org)+"/"+id+"/accounts", tok, `{"source":"setup-token","token":"`+dummyAccess+`"}`)
	var got struct{ Error string }
	decode(t, rec, &got)
	if rec.Code != 409 || got.Error != store.ErrMultiAccountNotAllowed.Error() {
		t.Fatalf("vm mode: %d %s", rec.Code, rec.Body.String())
	}
	gh := e.connect(tok, org, githubBody(""))
	if rec := e.send("POST", e.integrationsPath(org)+"/"+gh+"/accounts", tok, `{"source":"setup-token","token":"`+dummyAccess+`"}`); rec.Code != 400 {
		t.Fatalf("github: %d %s", rec.Code, rec.Body.String())
	}
}

func TestAddAccountAuditsNoToken(t *testing.T) {
	logs := captureLogs(t)
	e := newEnv(t)
	_, tok := e.user("alice")
	org := e.createOrg(tok, "Acme")
	e.verifier.name = "first"
	id := e.connect(tok, org, claudeSetupBody())
	if rec := e.send("POST", e.integrationsPath(org)+"/"+id+"/accounts", tok, `{"source":"oauth","token":"`+dummyAccess+`"}`); rec.Code != 400 {
		t.Fatalf("oauth paste: %d", rec.Code)
	}
	acc := e.addAccount(tok, org, id, "second")
	es := e.audit(store.ActionIntegrationSet)
	if len(es) != 2 || es[0].Details["action"] != "account-add" || es[0].Details["account"] != "second" || es[0].Details["accountId"] != acc {
		t.Fatalf("audit: %+v", es)
	}
	e.verifier.name = "second"
	if rec := e.send("POST", e.integrationsPath(org)+"/"+id+"/accounts", tok, `{"source":"setup-token","token":"`+dummyAccess+`"}`); rec.Code != 409 {
		t.Fatalf("same email: %d", rec.Code)
	}
	e.verifier.name = "renamed"
	rec := e.send("PUT", e.integrationsPath(org)+"/"+id+"/accounts/"+acc+"/token", tok, `{"source":"setup-token","token":"`+dummyAccess+`"}`)
	if rec.Code != 200 {
		t.Fatalf("replace: %d %s", rec.Code, rec.Body.String())
	}
	if es := e.audit(store.ActionIntegrationSet); es[0].Details["action"] != "account-replace" || es[0].Details["account"] != "renamed" {
		t.Fatalf("replace audit: %+v", es[0])
	}
	e.noSecretsInAudit()
	noSecrets(t, "logs", logs.String())
}

func TestListShowsAccountsWithoutSecrets(t *testing.T) {
	e := newEnv(t)
	_, tok := e.user("alice")
	org := e.createOrg(tok, "Acme")
	e.verifier.name = "first"
	id := e.connect(tok, org, claudeSetupBody())
	acc := e.addAccount(tok, org, id, "second")
	list, body := e.claudeAccounts(tok, org)
	noSecrets(t, "list", body)
	if len(list) != 2 || list[0].ID != id || !list[0].Active || list[0].Account != "first" || list[0].Position != 0 ||
		list[1].ID != acc || list[1].Active || list[1].Account != "second" || list[1].Source != "setup-token" || list[1].Status != "ok" {
		t.Fatalf("accounts: %s", body)
	}
	if !strings.Contains(body, `"lastSwitch":null`) || !strings.Contains(body, `"usage":{"fiveHourPct":null`) {
		t.Fatalf("shape: %s", body)
	}
	if rec := e.send("PATCH", e.integrationsPath(org)+"/"+id, tok, `{"autoSwitch":true}`); rec.Code != 204 {
		t.Fatalf("auto switch: %d", rec.Code)
	}
	until := time.Now().Add(time.Hour)
	if _, err := e.store.RecordUsage(context.Background(), store.UsageObservation{Account: uuid.MustParse(id), LimitedUntil: &until,
		Source: "proxy", ObservedAt: time.Now()}, time.Now()); err != nil {
		t.Fatal(err)
	}
	rec := e.do("GET", e.integrationsPath(org), tok)
	var got claudeListJSON
	decode(t, rec, &got)
	ls := got.Integrations[0].LastSwitch
	if ls == nil || ls.FromID != id || ls.From != "first" || ls.ToID != acc || ls.To != "second" {
		t.Fatalf("last switch: %s", rec.Body.String())
	}
}

func TestActivateAndOrder(t *testing.T) {
	e := newEnv(t)
	_, tok := e.user("alice")
	org := e.createOrg(tok, "Acme")
	e.verifier.name = "first"
	id := e.connect(tok, org, claudeSetupBody())
	acc := e.addAccount(tok, org, id, "second")
	path := e.integrationsPath(org) + "/" + id + "/accounts"
	if rec := e.do("POST", path+"/"+acc+"/activate", tok); rec.Code != 204 {
		t.Fatalf("activate: %d %s", rec.Code, rec.Body.String())
	}
	if list, _ := e.claudeAccounts(tok, org); list[0].Active || !list[1].Active {
		t.Fatalf("after activate: %+v", list)
	}
	if es := e.audit(store.ActionIntegrationSet); es[0].Details["action"] != "account-activate" || es[0].Details["account"] != "second" {
		t.Fatalf("activate audit: %+v", es[0])
	}
	if rec := e.send("PUT", path+"/order", tok, `{"ids":["`+acc+`"]}`); rec.Code != 400 {
		t.Fatalf("incomplete order: %d", rec.Code)
	}
	if rec := e.send("PUT", path+"/order", tok, `{"ids":["`+acc+`","`+id+`"]}`); rec.Code != 204 {
		t.Fatalf("order: %d %s", rec.Code, rec.Body.String())
	}
	if list, _ := e.claudeAccounts(tok, org); list[0].ID != acc || list[1].ID != id {
		t.Fatalf("after order: %+v", list)
	}
	if es := e.audit(store.ActionIntegrationSet); es[0].Details["action"] != "account-order" {
		t.Fatalf("order audit: %+v", es[0])
	}
	if rec := e.do("DELETE", path+"/"+acc, tok); rec.Code != 204 {
		t.Fatalf("remove active: %d", rec.Code)
	}
	if list, _ := e.claudeAccounts(tok, org); len(list) != 1 || list[0].ID != id || !list[0].Active {
		t.Fatalf("after remove: %+v", list)
	}
	if es := e.audit(store.ActionIntegrationSet); es[0].Details["action"] != "account-remove" || es[0].Details["account"] != "second" {
		t.Fatalf("remove audit: %+v", es[0])
	}
	if rec := e.do("DELETE", path+"/"+id, tok); rec.Code != 204 {
		t.Fatalf("remove last: %d", rec.Code)
	}
	if l := e.listIntegrations(tok, org); len(l.Integrations) != 0 {
		t.Fatalf("integration kept: %+v", l)
	}
	if es := e.audit(store.ActionIntegrationDelete); len(es) != 1 || es[0].Details["action"] != "account-remove" || es[0].Details["account"] != "first" {
		t.Fatalf("last remove audit: %+v", es)
	}
}

func TestOtherAccountCannotTouchAccounts(t *testing.T) {
	e := newEnv(t)
	_, aliceTok := e.user("alice")
	bob, bobTok := e.user("bob")
	org := e.createOrg(aliceTok, "Acme")
	e.addMember(org, bob, store.RoleMember)
	ml := e.newAccount(org, "ml")
	e.bindAccount(ml, bob, "member")
	e.verifier.name = "first"
	id := e.connect(aliceTok, org, claudeSetupBody())
	acc := e.addAccount(aliceTok, org, id, "second")
	rec := e.send("POST", accIntegrationsPath(ml), bobTok, claudeSetupBody())
	if rec.Code != 201 {
		t.Fatalf("bob connects: %d %s", rec.Code, rec.Body.String())
	}
	var bobs struct{ ID string }
	decode(t, rec, &bobs)
	path := accIntegrationsPath(ml) + "/" + id + "/accounts"
	for _, c := range []struct{ method, path, body string }{
		{"POST", path, `{"source":"setup-token","token":"` + dummyAccess + `"}`},
		{"PUT", path + "/" + acc + "/token", `{"source":"setup-token","token":"` + dummyAccess + `"}`},
		{"POST", path + "/" + acc + "/activate", ""},
		{"PUT", path + "/order", `{"ids":["` + acc + `","` + id + `"]}`},
		{"DELETE", path + "/" + acc, ""},
		// An account of alice's integration addressed through bob's own one.
		{"POST", accIntegrationsPath(ml) + "/" + bobs.ID + "/accounts/" + acc + "/activate", ""},
		{"DELETE", accIntegrationsPath(ml) + "/" + bobs.ID + "/accounts/" + acc, ""},
		{"POST", e.integrationsPath(org) + "/" + id + "/accounts/" + acc + "/activate", ""},
	} {
		if rec := e.send(c.method, c.path, bobTok, c.body); rec.Code != 404 {
			t.Fatalf("%s %s: %d", c.method, c.path, rec.Code)
		}
	}
	for _, body := range []string{`{"addToId":"` + id + `"}`, `{"replaceAccountId":"` + acc + `"}`, `{"replaceId":"` + id + `"}`} {
		if rec := e.send("POST", accIntegrationsPath(ml)+"/claude/sign-in", bobTok, body); rec.Code != 404 {
			t.Fatalf("sign-in %s: %d", body, rec.Code)
		}
	}
	if list, _ := e.claudeAccounts(aliceTok, org); len(list) != 2 || !list[0].Active {
		t.Fatalf("changed: %+v", list)
	}
}

func TestModePatchRefusedWithTwoAccounts(t *testing.T) {
	e := newEnv(t)
	_, tok := e.user("alice")
	org := e.createOrg(tok, "Acme")
	e.verifier.name = "first"
	id := e.connect(tok, org, claudeSetupBody())
	e.addAccount(tok, org, id, "second")
	rec := e.send("PATCH", e.integrationsPath(org)+"/"+id, tok, `{"mode":"vm"}`)
	var got struct{ Error string }
	decode(t, rec, &got)
	if rec.Code != 409 || got.Error != store.ErrMultiAccountNotAllowed.Error() {
		t.Fatalf("mode: %d %s", rec.Code, rec.Body.String())
	}
}

func TestAutoSwitchPatch(t *testing.T) {
	e := newEnv(t)
	_, tok := e.user("alice")
	bob, bobTok := e.user("bob")
	org := e.createOrg(tok, "Acme")
	e.addMember(org, bob, store.RoleMember)
	e.verifier.name = "first"
	id := e.connect(tok, org, claudeSetupBody())
	path := e.integrationsPath(org) + "/" + id
	list := func() claudeListJSON {
		rec := e.do("GET", e.integrationsPath(org), tok)
		var got claudeListJSON
		decode(t, rec, &got)
		return got
	}
	if l := list(); l.Integrations[0].AutoSwitch {
		t.Fatal("auto switch on by default")
	}
	if rec := e.send("PATCH", path, tok, `{"autoSwitch":true}`); rec.Code != 204 {
		t.Fatalf("on: %d %s", rec.Code, rec.Body.String())
	}
	if l := list(); !l.Integrations[0].AutoSwitch || l.Integrations[0].Mode != "proxy" {
		t.Fatalf("after on: %+v", l)
	}
	es := e.audit(store.ActionIntegrationSet)
	if len(es) == 0 || es[0].Details["action"] != "auto-switch" || es[0].Details["autoSwitch"] != true {
		t.Fatalf("audit: %+v", es)
	}
	if rec := e.send("PATCH", path, tok, `{"autoSwitch":false,"mode":"vm"}`); rec.Code != 204 {
		t.Fatalf("off and vm: %d %s", rec.Code, rec.Body.String())
	}
	if l := list(); l.Integrations[0].AutoSwitch || l.Integrations[0].Mode != "vm" {
		t.Fatalf("after off: %+v", l)
	}
	if rec := e.send("PATCH", path, tok, `{}`); rec.Code != 400 {
		t.Fatalf("empty: %d", rec.Code)
	}
	if rec := e.send("PATCH", path, bobTok, `{"autoSwitch":true}`); rec.Code != 404 {
		t.Fatalf("other member: %d", rec.Code)
	}
	gh := e.connect(tok, org, githubBody(""))
	if rec := e.send("PATCH", e.integrationsPath(org)+"/"+gh, tok, `{"autoSwitch":true}`); rec.Code != 400 {
		t.Fatalf("github: %d", rec.Code)
	}
	e.noSecretsInAudit()
}

func TestAccountSignIn(t *testing.T) {
	e := newEnv(t)
	_, tok := e.user("alice")
	org := e.createOrg(tok, "Acme")
	e.verifier.name = "first"
	id := e.connect(tok, org, claudeSetupBody())
	path := e.integrationsPath(org) + "/claude/sign-in"
	start := func(body string) (int, string) {
		rec := e.send("POST", path, tok, body)
		var got struct{ State string }
		decode(t, rec, &got)
		return rec.Code, got.State
	}
	finish := func(state string) (int, string) {
		rec := e.send("POST", path+"/finish", tok, `{"state":"`+state+`","code":"c"}`)
		noSecrets(t, "finish", rec.Body.String())
		var got struct{ ID string }
		decode(t, rec, &got)
		return rec.Code, got.ID
	}
	if c, _ := start(`{"addToId":"` + id + `","replaceId":"` + id + `"}`); c != 400 {
		t.Fatalf("both: %d", c)
	}
	c, state := start(`{"addToId":"` + id + `"}`)
	if c != 200 {
		t.Fatalf("add start: %d", c)
	}
	c, acc := finish(state)
	if c != 201 || acc == "" || acc == id {
		t.Fatalf("add finish: %d %s", c, acc)
	}
	list, _ := e.claudeAccounts(tok, org)
	if len(list) != 2 || list[1].ID != acc || list[1].Source != "oauth" || list[1].Account != "me@example.com" || list[1].Active {
		t.Fatalf("after add: %+v", list)
	}
	if es := e.audit(store.ActionIntegrationSet); es[0].Details["action"] != "account-add" || es[0].Details["account"] != "me@example.com" {
		t.Fatalf("add audit: %+v", es[0])
	}
	c, state = start(`{"replaceAccountId":"` + id + `"}`)
	if c != 200 {
		t.Fatalf("replace start: %d", c)
	}
	// The first account would take the email the added one already has.
	if c, _ := finish(state); c != 409 {
		t.Fatalf("replace duplicate email: %d", c)
	}
	if rec := e.do("DELETE", e.integrationsPath(org)+"/"+id+"/accounts/"+acc, tok); rec.Code != 204 {
		t.Fatalf("remove: %d", rec.Code)
	}
	_, state = start(`{"replaceAccountId":"` + id + `"}`)
	if c, _ := finish(state); c != 200 {
		t.Fatalf("replace finish: %d", c)
	}
	if list, _ := e.claudeAccounts(tok, org); len(list) != 1 || list[0].Source != "oauth" || list[0].Account != "me@example.com" {
		t.Fatalf("after replace: %+v", list)
	}
	if es := e.audit(store.ActionIntegrationSet); es[0].Details["action"] != "account-replace" {
		t.Fatalf("replace audit: %+v", es[0])
	}
	gh := e.connect(tok, org, githubBody(""))
	if c, _ := start(`{"addToId":"` + gh + `"}`); c != 400 {
		t.Fatalf("add to github: %d", c)
	}
	e.noSecretsInAudit()
}

const (
	dummyGAccess = "ya29.dummyaccess0000"
	dummyGSecret = "dummyclientsecret0000"
	dummyGRefres = "1//dummygrefresh0000"
)

type fakeGoogle struct {
	mu      sync.Mutex
	adcs    []string
	err     error
	email   string
	access  string
	emailOf []string
}

func (f *fakeGoogle) Refresh(_ context.Context, adc string) (integrations.OAuthTokens, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.adcs = append(f.adcs, adc)
	if f.err != nil {
		return integrations.OAuthTokens{}, f.err
	}
	access := f.access
	if access == "" {
		access = dummyGAccess
	}
	return integrations.OAuthTokens{Access: access, Refresh: adc, ExpiresAt: time.Now().Add(time.Hour)}, nil
}

func (f *fakeGoogle) Email(_ context.Context, access string) (string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.emailOf = append(f.emailOf, access)
	if f.email == "" {
		return "me@example.com", nil
	}
	return f.email, nil
}

func (f *fakeGoogle) calls() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return len(f.adcs)
}

func adcJSON(typ, refresh, project string) string {
	return `{"type":"` + typ + `","client_id":"cid.apps.googleusercontent.com","client_secret":"` + dummyGSecret + `","refresh_token":"` + refresh +
		`","quota_project_id":"` + project + `"}`
}

func gcloudBody(adc, extra string) string {
	tok, _ := json.Marshal(adc)
	return `{"kind":"gcloud","source":"adc","token":` + string(tok) + extra + `}`
}

func noGcloudSecrets(t *testing.T, what, s string) {
	t.Helper()
	for _, bad := range []string{dummyGAccess, dummyGSecret, dummyGRefres, "ya29.", "obsph_"} {
		if strings.Contains(s, bad) {
			t.Fatalf("%s contains %q: %s", what, bad, s)
		}
	}
}

type gcloudListJSON struct {
	Integrations []struct {
		ID, Kind, Source, Mode, Account, Status string
		QuotaProject                            *string
	}
}

func (e *env) gcloudList(tok string, org uuid.UUID) gcloudListJSON {
	e.t.Helper()
	rec := e.do("GET", e.integrationsPath(org), tok)
	noGcloudSecrets(e.t, "list", rec.Body.String())
	var got gcloudListJSON
	decode(e.t, rec, &got)
	return got
}

func (e *env) resolvedFor(u store.User, org uuid.UUID) []store.ResolvedIntegration {
	e.t.Helper()
	vm := store.VM{OrgID: org, AccountID: e.orgAccount(org), CreatedBy: u.ID}
	res, err := e.store.ResolveVMIntegrations(context.Background(), vm, fleet.MayUse(e.api.iam, vm))
	if err != nil {
		e.t.Fatal(err)
	}
	return res
}

func TestConnectGcloud(t *testing.T) {
	logs := captureLogs(t)
	e := newEnv(t)
	alice, tok := e.user("alice")
	org := e.createOrg(tok, "Acme")
	adc := adcJSON("authorized_user", dummyGRefres, "bna-trader-tf-state")

	rec := e.send("POST", e.integrationsPath(org), tok, gcloudBody(adc, `,"dryRun":true`))
	noGcloudSecrets(t, "dry run", rec.Body.String())
	if rec.Code != 200 || !strings.Contains(rec.Body.String(), "me@example.com") {
		t.Fatalf("dry run: %d %s", rec.Code, rec.Body.String())
	}
	if l := e.gcloudList(tok, org); len(l.Integrations) != 0 {
		t.Fatalf("dry run stored: %+v", l)
	}

	rec = e.send("POST", e.integrationsPath(org), tok, gcloudBody(adc, ""))
	noGcloudSecrets(t, "connect", rec.Body.String())
	var created struct{ ID, Account string }
	decode(t, rec, &created)
	if rec.Code != 201 || created.Account != "me@example.com" {
		t.Fatalf("connect: %d %s", rec.Code, rec.Body.String())
	}
	want := integrations.ADC{ClientID: "cid.apps.googleusercontent.com", ClientSecret: dummyGSecret, RefreshToken: dummyGRefres}.Marshal()
	if e.google.adcs[len(e.google.adcs)-1] != want || e.google.emailOf[len(e.google.emailOf)-1] != dummyGAccess {
		t.Fatalf("google calls: %d refreshes, %d emails", len(e.google.adcs), len(e.google.emailOf))
	}
	l := e.gcloudList(tok, org)
	if len(l.Integrations) != 1 || l.Integrations[0].Kind != "gcloud" || l.Integrations[0].Source != "adc" || l.Integrations[0].Mode != "proxy" ||
		l.Integrations[0].QuotaProject == nil || *l.Integrations[0].QuotaProject != "bna-trader-tf-state" {
		t.Fatalf("list: %+v", l)
	}
	res := e.resolvedFor(alice, org)
	if len(res) != 1 || res[0].Token != dummyGAccess || res[0].AccessExpiresAt == nil || res[0].QuotaProject != "bna-trader-tf-state" {
		t.Fatalf("resolved: %v", res)
	}
	es := e.audit(store.ActionIntegrationSet)
	if len(es) != 1 || es[0].Details["created"] != true || es[0].Details["kind"] != "gcloud" || es[0].Details["account"] != "me@example.com" {
		t.Fatalf("audit: %+v", es)
	}
	for _, a := range e.allAudit() {
		noGcloudSecrets(t, "audit", strings.Join(detailStrings(a.Details), " "))
	}
	noGcloudSecrets(t, "logs", logs.String())
}

func TestConnectGcloudRejects(t *testing.T) {
	logs := captureLogs(t)
	e := newEnv(t)
	_, tok := e.user("alice")
	org := e.createOrg(tok, "Acme")
	adc := adcJSON("authorized_user", dummyGRefres, "")
	for _, c := range []struct{ name, body, msg string }{
		{"service account", gcloudBody(adcJSON("service_account", dummyGRefres, ""), ""), "invalid token"},
		{"vm mode", gcloudBody(adc, `,"mode":"vm"`), "gcloud integrations use proxy mode only"},
		{"bad quota project", gcloudBody(adc, `,"quotaProject":"Bad"`), "invalid quota project"},
		{"bad quota project in file", gcloudBody(adcJSON("authorized_user", dummyGRefres, "x"), ""), "invalid quota project"},
	} {
		rec := e.send("POST", e.integrationsPath(org), tok, c.body)
		var got struct{ Error string }
		decode(t, rec, &got)
		if rec.Code != 400 || got.Error != c.msg {
			t.Fatalf("%s: %d %s", c.name, rec.Code, rec.Body.String())
		}
	}
	if n := e.google.calls(); n != 0 {
		t.Fatalf("google called %d times", n)
	}
	e.google.err = fmt.Errorf("%w: gcloud: invalid_grant", integrations.ErrInvalidGrant)
	rec := e.send("POST", e.integrationsPath(org), tok, gcloudBody(adc, ""))
	var got struct{ Error string }
	decode(t, rec, &got)
	if rec.Code != 400 || got.Error != "verification failed: provider rejected the token" {
		t.Fatalf("invalid grant: %d %s", rec.Code, rec.Body.String())
	}
	if l := e.gcloudList(tok, org); len(l.Integrations) != 0 {
		t.Fatalf("stored: %+v", l)
	}
	noGcloudSecrets(t, "logs", logs.String())
}

func TestReplaceGcloud(t *testing.T) {
	e := newEnv(t)
	alice, tok := e.user("alice")
	org := e.createOrg(tok, "Acme")
	id := e.connect(tok, org, gcloudBody(adcJSON("authorized_user", dummyGRefres, "bna-trader-tf-state"), ""))
	before := e.resolvedFor(alice, org)

	e.google.email, e.google.access = "other@example.com", "ya29.dummyaccess1111"
	newADC, _ := json.Marshal(adcJSON("authorized_user", "1//dummygrefresh1111", "ignored-project"))
	rec := e.send("PUT", e.integrationsPath(org)+"/"+id+"/token", tok, `{"token":`+string(newADC)+`}`)
	noGcloudSecrets(t, "replace", rec.Body.String())
	if rec.Code != 200 || !strings.Contains(rec.Body.String(), "other@example.com") {
		t.Fatalf("replace: %d %s", rec.Code, rec.Body.String())
	}
	after := e.resolvedFor(alice, org)
	if len(after) != 1 || after[0].Placeholder != before[0].Placeholder || after[0].Token != "ya29.dummyaccess1111" ||
		after[0].Account != "other@example.com" || after[0].QuotaProject != "bna-trader-tf-state" {
		t.Fatalf("after replace: %v %s %s", after, after[0].Account, after[0].QuotaProject)
	}

	rec = e.send("PUT", e.integrationsPath(org)+"/"+id+"/token", tok, `{"token":`+string(newADC)+`,"quotaProject":"other-project"}`)
	if rec.Code != 200 {
		t.Fatalf("replace with project: %d %s", rec.Code, rec.Body.String())
	}
	if p := e.gcloudList(tok, org).Integrations[0].QuotaProject; p == nil || *p != "other-project" {
		t.Fatalf("quota project: %v", p)
	}
	n := e.google.calls()
	if rec := e.send("PUT", e.integrationsPath(org)+"/"+id+"/token", tok, `{"token":`+string(newADC)+`,"quotaProject":"Bad"}`); rec.Code != 400 || e.google.calls() != n {
		t.Fatalf("bad project: %d", rec.Code)
	}
}

func TestPatchQuotaProject(t *testing.T) {
	e := newEnv(t)
	_, tok := e.user("alice")
	org := e.createOrg(tok, "Acme")
	id := e.connect(tok, org, gcloudBody(adcJSON("authorized_user", dummyGRefres, ""), ""))
	path := e.integrationsPath(org) + "/" + id
	if p := e.gcloudList(tok, org).Integrations[0].QuotaProject; p == nil || *p != "" {
		t.Fatalf("initial: %v", p)
	}
	if rec := e.send("PATCH", path, tok, `{"quotaProject":"bna-trader-tf-state"}`); rec.Code != 204 {
		t.Fatalf("set: %d %s", rec.Code, rec.Body.String())
	}
	if p := e.gcloudList(tok, org).Integrations[0].QuotaProject; p == nil || *p != "bna-trader-tf-state" {
		t.Fatalf("after set: %v", p)
	}
	es := e.audit(store.ActionIntegrationSet)
	if len(es) != 2 || es[0].Details["action"] != "quota-project" || es[0].Details["quotaProject"] != "bna-trader-tf-state" {
		t.Fatalf("audit: %+v", es)
	}
	if rec := e.send("PATCH", path, tok, `{"quotaProject":"Bad"}`); rec.Code != 400 {
		t.Fatalf("invalid: %d", rec.Code)
	}
	gh := e.connect(tok, org, githubBody(""))
	if rec := e.send("PATCH", e.integrationsPath(org)+"/"+gh, tok, `{"quotaProject":"bna-trader-tf-state"}`); rec.Code != 400 {
		t.Fatalf("github: %d", rec.Code)
	}
	for _, v := range e.gcloudList(tok, org).Integrations {
		if v.Kind == "github" && v.QuotaProject != nil {
			t.Fatalf("github shows quota project: %+v", v)
		}
	}
}

func TestGcloudModeChangeRefused(t *testing.T) {
	e := newEnv(t)
	_, tok := e.user("alice")
	org := e.createOrg(tok, "Acme")
	id := e.connect(tok, org, gcloudBody(adcJSON("authorized_user", dummyGRefres, ""), ""))
	for _, body := range []string{`{"mode":"vm"}`, `{"mode":"proxy"}`, `{"autoSwitch":true}`, `{"mode":"vm","quotaProject":"bna-trader-tf-state"}`} {
		if rec := e.send("PATCH", e.integrationsPath(org)+"/"+id, tok, body); rec.Code != 400 {
			t.Fatalf("%s: %d %s", body, rec.Code, rec.Body.String())
		}
	}
	l := e.gcloudList(tok, org)
	if l.Integrations[0].Mode != "proxy" || *l.Integrations[0].QuotaProject != "" {
		t.Fatalf("changed: %+v", l)
	}
}
