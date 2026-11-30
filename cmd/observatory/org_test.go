package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

const (
	memAda   = `{"id":"u1","email":"ada@example.com","name":"Ada Lovelace","role":"owner","joinedAt":"2026-10-01T09:00:00Z"}`
	memGrace = `{"id":"u2","email":"grace@example.com","name":"Grace Hopper","role":"member","joinedAt":"2026-11-02T10:30:00Z"}`
	roleCust = `{"id":"r1","name":"auditor","description":"read only","rules":[{"effect":"allow","actions":["compute:vm:read"],"resources":["obs:compute:${account}:vm/*"]}],"parents":[]}`
	roleBase = `{"key":"member","name":"Member","builtin":true,"rules":[]}`
)

func orgHub(t *testing.T) (*fakeHub, *cli, func() string, func() string) {
	h := newFakeHub(t)
	meOneOrg(h)
	h.on("GET /api/orgs/o1/members", 200, `[`+memAda+`,`+memGrace+`]`)
	h.on("GET /api/orgs/o1/accounts", 200, `[{"id":"a1","name":"default"},{"id":"a2","name":"infra"}]`)
	h.on("GET /api/orgs/o1/roles", 200, `[`+roleBase+`,`+roleCust+`]`)
	c, out, errb := newTestCLI(t, h)
	return h, c, out.String, errb.String
}

func mustRun(t *testing.T, c *cli, errb func() string, want int, args ...string) {
	t.Helper()
	if code := run(c, args); code != want {
		t.Fatalf("%v: exit %d, stderr %s", args, code, errb())
	}
}

func TestMemberListGolden(t *testing.T) {
	_, c, out, errb := orgHub(t)
	mustRun(t, c, errb, 0, "member", "list")
	golden(t, "member-list.golden", out())
}

func TestMemberRoleBody(t *testing.T) {
	h, c, _, errb := orgHub(t)
	h.on("PATCH /api/orgs/o1/members/u2", 204, "")
	mustRun(t, c, errb, 2, "member", "role", "grace@example.com", "boss")
	mustRun(t, c, errb, 0, "member", "role", "grace@example.com", "admin")
	if got := h.calls("PATCH /api/orgs/o1/members/u2")[0].Body; got != `{"role":"admin"}` {
		t.Errorf("body %s", got)
	}
}

func TestMemberRemoveConfirms(t *testing.T) {
	h, c, _, errb := orgHub(t)
	h.on("DELETE /api/orgs/o1/members/u2", 204, "")
	mustRun(t, c, errb, 2, "member", "remove", "u2")
	if len(h.calls("DELETE /api/orgs/o1/members/u2")) != 0 {
		t.Fatal("DELETE without confirmation")
	}
	mustRun(t, c, errb, 0, "member", "remove", "u2", "--yes")
}

func TestInviteCreateAndAccept(t *testing.T) {
	h, c, out, errb := orgHub(t)
	h.on("POST /api/orgs/o1/invites", 201, `{"id":"i1","token":"tok123","url":"https://hub/invite/tok123","expiresAt":"2026-11-26T00:00:00Z"}`)
	mustRun(t, c, errb, 0, "invite", "create", "--role", "admin", "--bind", "infra=admin", "--bind", "default=auditor")
	want := `{"role":"admin","bindings":[{"account":"a2","builtin":"admin"},{"account":"a1","roleId":"r1"}]}`
	if out() != "https://hub/invite/tok123\n" || h.calls("POST /api/orgs/o1/invites")[0].Body != want {
		t.Errorf("stdout %q body %s", out(), h.calls("POST /api/orgs/o1/invites")[0].Body)
	}
	mustRun(t, c, errb, 0, "invite", "create")
	if got := h.calls("POST /api/orgs/o1/invites")[1].Body; got != `{"role":"member","bindings":[]}` {
		t.Errorf("body %s", got)
	}
	mustRun(t, c, errb, 2, "invite", "create", "--bind", "infra")
	mustRun(t, c, errb, 5, "invite", "create", "--bind", "nope=viewer")
	h.on("GET /api/orgs/o1/invites", 200, `[{"id":"i1","role":"admin","bindings":[{"account":"a2","builtin":"admin"},{"account":"a1","roleId":"r1"}],"createdAt":"2026-11-19T10:00:00Z","expiresAt":"2026-11-26T10:00:00Z"}]`)
	mustRun(t, c, errb, 0, "invite", "list")
	if !strings.Contains(out(), "infra=admin, default=auditor") {
		t.Errorf("stdout %q", out())
	}
}

func TestInviteAcceptFromURL(t *testing.T) {
	h, c, out, errb := orgHub(t)
	h.on("POST /api/invites/accept", 200, `{"orgId":"o1","role":"member"}`)
	c.stdin = strings.NewReader("https://hub/invite/tok123\n")
	mustRun(t, c, errb, 0, "invite", "accept")
	if got := h.calls("POST /api/invites/accept")[0].Body; got != `{"token":"tok123"}` {
		t.Errorf("body %s", got)
	}
	if out() != "Joined orga.\n" {
		t.Errorf("stdout %q", out())
	}
}

func TestInviteAcceptRejectsArgv(t *testing.T) {
	h, c, _, errb := orgHub(t)
	mustRun(t, c, errb, 2, "invite", "accept", "tok123")
	if len(h.calls("POST /api/invites/accept")) != 0 {
		t.Fatal("request sent")
	}
}

func TestInviteAcceptFromStdin(t *testing.T) {
	h, c, _, errb := orgHub(t)
	h.on("POST /api/invites/accept", 200, `{"orgId":"o1","role":"member"}`)
	c.stdin = strings.NewReader("tok456\n")
	mustRun(t, c, errb, 0, "invite", "accept")
	if got := h.calls("POST /api/invites/accept")[0].Body; got != `{"token":"tok456"}` {
		t.Errorf("body %s", got)
	}
}

func TestRoleCreateFromFile(t *testing.T) {
	h, c, _, errb := orgHub(t)
	h.on("POST /api/orgs/o1/roles", 201, roleCust)
	dir := t.TempDir()
	good, bad := filepath.Join(dir, "good.json"), filepath.Join(dir, "bad.json")
	const body = `{"name":"auditor","description":"","rules":[{"effect":"allow","actions":["compute:vm:read"],"resources":["obs:compute:${account}:vm/*"]}],"parents":[]}`
	os.WriteFile(good, []byte(body+"\n"), 0o600)
	os.WriteFile(bad, []byte(`{"name":`), 0o600)
	mustRun(t, c, errb, 2, "role", "create", "--file", bad)
	if len(h.calls("POST /api/orgs/o1/roles")) != 0 {
		t.Fatal("request sent for invalid JSON")
	}
	mustRun(t, c, errb, 0, "role", "create", "--file", good)
	if got := h.calls("POST /api/orgs/o1/roles")[0].Body; got != body {
		t.Errorf("body %s", got)
	}
}

func TestRoleUpdateAndDelete(t *testing.T) {
	h, c, _, errb := orgHub(t)
	h.on("PUT /api/orgs/o1/roles/r1", 200, roleCust)
	h.on("DELETE /api/orgs/o1/roles/r1", 204, "")
	f := filepath.Join(t.TempDir(), "r.json")
	os.WriteFile(f, []byte(`{"name":"auditor"}`), 0o600)
	mustRun(t, c, errb, 0, "role", "update", "auditor", "--file", f)
	mustRun(t, c, errb, 2, "role", "delete", "auditor")
	mustRun(t, c, errb, 2, "role", "delete", "member", "--yes")
	mustRun(t, c, errb, 0, "role", "delete", "auditor", "--yes")
}

func TestBindingCommands(t *testing.T) {
	h, c, out, errb := orgHub(t)
	h.on("POST /api/accounts/a1/bindings", 201, `{"id":"b1","userId":"u2","builtin":"viewer","roleId":null,"createdAt":"2026-11-19T14:00:00Z"}`)
	h.on("GET /api/accounts/a1/bindings", 200, `[{"id":"b1","userId":"u2","builtin":"viewer","roleId":null,"createdAt":"2026-11-19T14:00:00Z"},{"id":"b2","userId":"u1","roleId":"r1","createdAt":"2026-11-19T14:00:00Z"}]`)
	h.on("DELETE /api/accounts/a1/bindings/b1", 204, "")
	mustRun(t, c, errb, 0, "binding", "add", "--user", "grace@example.com", "--role", "viewer")
	mustRun(t, c, errb, 0, "binding", "add", "--user", "Ada Lovelace", "--role", "auditor")
	calls := h.calls("POST /api/accounts/a1/bindings")
	if calls[0].Body != `{"userId":"u2","builtin":"viewer"}` || calls[1].Body != `{"userId":"u1","roleId":"r1"}` {
		t.Errorf("bodies %s %s", calls[0].Body, calls[1].Body)
	}
	mustRun(t, c, errb, 2, "binding", "add", "--user", "u2")
	mustRun(t, c, errb, 5, "binding", "add", "--user", "u2", "--role", "nope")
	mustRun(t, c, errb, 0, "binding", "list")
	for _, want := range []string{"Grace Hopper  viewer", "Ada Lovelace  auditor"} {
		if !strings.Contains(out(), want) {
			t.Errorf("missing %q in %s", want, out())
		}
	}
	mustRun(t, c, errb, 2, "binding", "delete", "b1")
	mustRun(t, c, errb, 0, "binding", "delete", "b1", "-y")
	if len(h.calls("DELETE /api/accounts/a1/bindings/b1")) != 1 {
		t.Error("no DELETE")
	}
}

func TestShareCommands(t *testing.T) {
	h, c, out, errb := orgHub(t)
	h.on("POST /api/accounts/a1/shares", 201, `{"id":"s1","grantees":["a2"],"rule":{"effect":"allow","actions":["images:image:use"],"resources":["*"]},"createdAt":"2026-11-19T14:00:00Z"}`)
	h.on("GET /api/accounts/a1/shares", 200, `[{"id":"s1","grantees":["a2"],"rule":{"effect":"allow","actions":["images:image:use"],"resources":["*"]},"createdAt":"2026-11-19T14:00:00Z"}]`)
	h.on("DELETE /api/accounts/a1/shares/s1", 204, "")
	f := filepath.Join(t.TempDir(), "rule.json")
	os.WriteFile(f, []byte(`{"effect":"allow","actions":["images:image:use"],"resources":["*"]}`), 0o600)
	mustRun(t, c, errb, 2, "share", "add", "--rule-file", f)
	mustRun(t, c, errb, 0, "share", "add", "--grantee", "infra", "--rule-file", f)
	if got := h.calls("POST /api/accounts/a1/shares")[0].Body; got != `{"grantees":["a2"],"rule":{"effect":"allow","actions":["images:image:use"],"resources":["*"]}}` {
		t.Errorf("body %s", got)
	}
	mustRun(t, c, errb, 0, "share", "list")
	if !strings.Contains(out(), "s1  infra     allow   images:image:use") {
		t.Errorf("stdout %s", out())
	}
	mustRun(t, c, errb, 0, "share", "delete", "s1", "-y")
}

func TestAccountAdministration(t *testing.T) {
	h, c, out, errb := orgHub(t)
	h.on("POST /api/orgs/o1/accounts", 201, `{"id":"a3","name":"ml"}`)
	h.on("PATCH /api/orgs/o1/accounts/a2", 200, `{"id":"a2","name":"ops"}`)
	h.on("DELETE /api/orgs/o1/accounts/a2", 204, "")
	mustRun(t, c, errb, 0, "account", "create", "ml")
	mustRun(t, c, errb, 0, "account", "rename", "infra", "ops")
	if got := h.calls("PATCH /api/orgs/o1/accounts/a2")[0].Body; got != `{"name":"ops"}` {
		t.Errorf("body %s", got)
	}
	mustRun(t, c, errb, 2, "account", "delete", "infra")
	mustRun(t, c, errb, 0, "account", "delete", "infra", "--yes")
	if !strings.Contains(out(), "Account ml created (a3).") || len(h.calls("DELETE /api/orgs/o1/accounts/a2")) != 1 {
		t.Errorf("stdout %s", out())
	}
}

func TestAccountListAndUse(t *testing.T) {
	h := newFakeHub(t)
	h.on("GET /api/me", 200, meAccountsBody)
	c, out, errb := newTestCLI(t, h)
	mustRun(t, c, errb.String, 0, "account", "list")
	golden(t, "account-list.golden", out.String())
	mustRun(t, c, errb.String, 0, "account", "use", "infra", "--org", "acme")
	cfg, err := loadConfig(c.cfgDir)
	if err != nil || cfg.Account != "a3" || cfg.Org != "o2" {
		t.Fatalf("config %+v %v", cfg, err)
	}
	c, out, errb = newTestCLI(t, h)
	if err := saveConfig(c.cfgDir, cfg); err != nil {
		t.Fatal(err)
	}
	mustRun(t, c, errb.String, 0, "account", "show")
	if !strings.Contains(out.String(), "name:        infra") || !strings.Contains(out.String(), "org:         acme") {
		t.Errorf("stdout %s", out.String())
	}
	mustRun(t, c, errb.String, 0, "org", "use", "ada")
	if cfg, _ := loadConfig(c.cfgDir); cfg.Account != "" || cfg.Org != "o1" {
		t.Errorf("org use keeps the account: %+v", cfg)
	}
}

const limitsBody = `{"org":{"vcpu":8,"ramMb":16384,"diskGb":100,"vmCount":10,"snapshotCount":null,"imageStorageGb":null},"accounts":{"a2":{"vcpu":4,"ramMb":null,"diskGb":null,"vmCount":null,"snapshotCount":null,"imageStorageGb":null}}}`

func TestLimitSetKeepsOtherValues(t *testing.T) {
	h, c, _, errb := orgHub(t)
	h.on("GET /api/me", 200, strings.TrimSuffix(meOneOrgBody, "]}")+`,{"id":"a2","orgId":"o1","name":"infra","platform":false,"role":"admin","permissions":[]}]}`)
	h.on("GET /api/orgs/o1/limits", 200, limitsBody)
	h.on("PUT /api/accounts/a2/limits", 204, "")
	h.on("PUT /api/orgs/o1/limits", 204, "")
	mustRun(t, c, errb, 0, "limit", "set", "--account", "infra", "--vms", "3")
	if got := h.calls("PUT /api/accounts/a2/limits")[0].Body; got != `{"vcpu":4,"ramMb":null,"diskGb":null,"vmCount":3,"snapshotCount":null,"imageStorageGb":null}` {
		t.Errorf("body %s", got)
	}
	c.g.account = ""
	mustRun(t, c, errb, 0, "limit", "set", "--vcpu", "16", "--images", "none")
	if got := h.calls("PUT /api/orgs/o1/limits")[0].Body; got != `{"vcpu":16,"ramMb":16384,"diskGb":100,"vmCount":10,"snapshotCount":null,"imageStorageGb":null}` {
		t.Errorf("body %s", got)
	}
	mustRun(t, c, errb, 2, "limit", "set", "--vcpu", "-1")
	mustRun(t, c, errb, 2, "limit", "set")
}

func TestLimitShow(t *testing.T) {
	h, c, out, errb := orgHub(t)
	h.on("GET /api/orgs/o1/limits", 200, limitsBody)
	mustRun(t, c, errb, 0, "limit", "show")
	if !strings.Contains(out(), "account infra") || !strings.Contains(out(), "16 GB") {
		t.Errorf("stdout %s", out())
	}
}

func TestSessionRevokeCurrentClearsToken(t *testing.T) {
	h, c, _, errb := orgHub(t)
	h.on("GET /api/me/sessions", 200, `[{"id":"s1","kind":"cli","userAgent":"observatory","ip":"10.0.0.1","lastUsedAt":"2026-11-19T14:00:00Z","expiresAt":"2026-12-19T14:00:00Z","current":true},{"id":"s2","kind":"web","userAgent":"Firefox","ip":"10.0.0.2","lastUsedAt":"2026-11-18T14:00:00Z","expiresAt":"2026-12-18T14:00:00Z","current":false}]`)
	h.on("DELETE /api/me/sessions/s1", 204, "")
	h.on("DELETE /api/me/sessions/s2", 204, "")
	mustRun(t, c, errb, 2, "session", "revoke", "s1")
	mustRun(t, c, errb, 0, "session", "revoke", "s2", "-y")
	if c.cfg.Token != "tok-test" {
		t.Fatal("token cleared by revoking another session")
	}
	mustRun(t, c, errb, 5, "session", "revoke", "nope", "-y")
	mustRun(t, c, errb, 0, "session", "revoke", "s1", "-y")
	cfg, err := loadConfig(c.cfgDir)
	if err != nil || cfg.Token != "" || c.cfg.Token != "" {
		t.Errorf("token not cleared: %+v %v", cfg, err)
	}
}
