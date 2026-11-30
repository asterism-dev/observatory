package api

import (
	"testing"

	"github.com/asterism-dev/observatory/internal/store"
)

func TestSubscriptionTaggedWithCreator(t *testing.T) {
	e := newEnv(t)
	alice, tok := e.user("alice")
	org := e.createOrg(tok, "Acme")
	owner := map[string]string{"team": "core", store.OwnerTag: alice.ID.String()}
	for _, c := range []struct {
		body string
		want map[string]string
	}{
		{`{"kind":"claude","source":"setup-token","tags":{"team":"core"},"token":"` + dummyAccess + `"}`, owner},
		{gcloudBody(adcJSON("authorized_user", dummyGRefres, ""), `,"tags":{"team":"core"}`), owner},
		{githubBody(`,"tags":{"team":"core"}`), map[string]string{"team": "core"}},
	} {
		id := e.connect(tok, org, c.body)
		var got map[string]string
		for _, v := range e.listIntegrations(tok, org).Integrations {
			if v.ID == id {
				got = v.Tags
			}
		}
		if len(got) != len(c.want) || got["team"] != "core" || got[store.OwnerTag] != c.want[store.OwnerTag] {
			t.Fatalf("%.40s: tags %v, want %v", c.body, got, c.want)
		}
	}

	_, state := func() (int, string) {
		rec := e.send("POST", e.integrationsPath(org)+"/claude/sign-in", tok, `{"replaceId":"`+e.listIntegrations(tok, org).Integrations[0].ID+`"}`)
		var got struct{ State string }
		decode(t, rec, &got)
		return rec.Code, got.State
	}()
	if rec := e.send("POST", e.integrationsPath(org)+"/claude/sign-in/finish", tok, `{"state":"`+state+`","code":"c"}`); rec.Code != 200 {
		t.Fatalf("replace by sign-in: %d %s", rec.Code, rec.Body)
	}
	if es := e.audit(store.ActionIntegrationSet); es[len(es)-1].Details["tags"] == nil {
		t.Fatalf("create audit without tags: %+v", es[len(es)-1])
	}
}

func TestSignInTaggedWithCreator(t *testing.T) {
	e := newEnv(t)
	alice, tok := e.user("alice")
	org := e.createOrg(tok, "Acme")
	rec := e.send("POST", e.integrationsPath(org)+"/claude/sign-in", tok, `{"tags":{"team":"core"}}`)
	var st struct{ State string }
	decode(t, rec, &st)
	if rec := e.send("POST", e.integrationsPath(org)+"/claude/sign-in/finish", tok, `{"state":"`+st.State+`","code":"c"}`); rec.Code != 201 {
		t.Fatalf("finish: %d %s", rec.Code, rec.Body)
	}
	l := e.listIntegrations(tok, org)
	if len(l.Integrations) != 1 || l.Integrations[0].Tags[store.OwnerTag] != alice.ID.String() || l.Integrations[0].Tags["team"] != "core" {
		t.Fatalf("signed-in integration: %+v", l.Integrations)
	}
}

func TestIntegrationOwnerTagReserved(t *testing.T) {
	e := newEnv(t)
	alice, tok := e.user("alice")
	org := e.createOrg(tok, "Acme")
	path := e.integrationsPath(org)
	for _, body := range []string{
		`{"kind":"claude","source":"setup-token","tags":{"obs:owner":"someone"},"token":"` + dummyAccess + `"}`,
		githubBody(`,"tags":{"obs:owner":"` + alice.ID.String() + `"}`),
		githubBody(`,"tags":{"obs:other":"x"}`),
	} {
		if rec := e.send("POST", path, tok, body); rec.Code != 400 {
			t.Fatalf("create %.60s: %d %s", body, rec.Code, rec.Body)
		}
	}
	claude := e.connect(tok, org, claudeSetupBody())
	gh := e.connect(tok, org, githubBody(""))
	for _, body := range []string{`{"tags":{"obs:owner":"someone"}}`, `{"tags":{"obs:owner":""}}`} {
		for _, id := range []string{claude, gh} {
			if rec := e.send("PUT", path+"/"+id+"/tags", tok, body); rec.Code != 400 {
				t.Fatalf("set %s on %s: %d", body, id, rec.Code)
			}
		}
	}
	// Replacing the client tags keeps the owner: an empty set does not drop it.
	for _, body := range []string{`{"tags":{}}`, `{"tags":{"env":"prod"}}`} {
		rec := e.send("PUT", path+"/"+claude+"/tags", tok, body)
		var got struct{ Tags map[string]string }
		decode(t, rec, &got)
		if rec.Code != 200 || got.Tags[store.OwnerTag] != alice.ID.String() {
			t.Fatalf("%s: %d %s", body, rec.Code, rec.Body)
		}
	}
	rec := e.send("PUT", path+"/"+gh+"/tags", tok, `{"tags":{"env":"prod"}}`)
	var got struct{ Tags map[string]string }
	decode(t, rec, &got)
	if rec.Code != 200 || len(got.Tags) != 1 || got.Tags["env"] != "prod" {
		t.Fatalf("github tags: %d %s", rec.Code, rec.Body)
	}
	for _, v := range e.listIntegrations(tok, org).Integrations {
		if v.ID == claude && (v.Tags[store.OwnerTag] != alice.ID.String() || v.Tags["env"] != "prod") {
			t.Fatalf("claude tags: %v", v.Tags)
		}
	}
}

// Env and integrations of another account are not found through this account's path, even for an org owner.
func TestEnvAndIntegrationsOfAnotherAccount404(t *testing.T) {
	e := newEnv(t)
	_, tok := e.user("alice")
	org := e.createOrg(tok, "Acme")
	a, b := e.orgAccount(org), e.newAccount(org, "other")
	envID := e.createEnv(tok, org, `{"name":"A","value":"x","kind":"env"}`)
	e.verifier.name = "first"
	igID := e.connect(tok, org, claudeSetupBody())
	for _, req := range []struct{ method, path, body string }{
		{"PATCH", accEnvPath(b) + "/" + envID, `{"name":"B"}`},
		{"PUT", accEnvPath(b) + "/" + envID + "/tags", `{"tags":{}}`},
		{"DELETE", accEnvPath(b) + "/" + envID, ""},
		{"PATCH", accIntegrationsPath(b) + "/" + igID, `{"mode":"vm"}`},
		{"PUT", accIntegrationsPath(b) + "/" + igID + "/token", `{"token":"` + dummyAccess + `"}`},
		{"PUT", accIntegrationsPath(b) + "/" + igID + "/tags", `{"tags":{}}`},
		{"POST", accIntegrationsPath(b) + "/" + igID + "/accounts", `{"source":"setup-token","token":"` + dummyAccess + `"}`},
		{"POST", accIntegrationsPath(b) + "/" + igID + "/accounts/" + igID + "/activate", ""},
		{"POST", accIntegrationsPath(b) + "/claude/sign-in", `{"replaceId":"` + igID + `"}`},
		{"DELETE", accIntegrationsPath(b) + "/" + igID, ""},
	} {
		if rec := e.send(req.method, req.path, tok, req.body); rec.Code != 404 {
			t.Errorf("%s %s in other account: %d %s", req.method, req.path, rec.Code, rec.Body)
		}
	}
	var envs envListJSON
	decode(t, e.do("GET", accEnvPath(b), tok), &envs)
	var igs integrationListJSON
	decode(t, e.do("GET", accIntegrationsPath(b), tok), &igs)
	if len(envs.Vars) != 0 || len(igs.Integrations) != 0 {
		t.Fatalf("other account lists: %+v %+v", envs, igs)
	}
	for _, p := range []string{"/api/orgs/" + org.String() + "/env", "/api/orgs/" + org.String() + "/integrations"} {
		if rec := e.do("GET", p, tok); rec.Code != 404 && rec.Code != 405 {
			t.Errorf("old route %s: %d", p, rec.Code)
		}
	}
	if l := e.listEnv(tok, org); len(l.Vars) != 1 || l.Vars[0].AccountID != a.String() {
		t.Fatalf("own account: %+v", l)
	}
}
