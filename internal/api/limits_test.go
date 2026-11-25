package api

import (
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/asterism-dev/observatory/internal/store"
)

type limitsResp struct {
	Org      map[string]*int            `json:"org"`
	Accounts map[string]map[string]*int `json:"accounts"`
}

func TestLimitsStack(t *testing.T) {
	e := newEnv(t)
	_, adminTok := e.user("root")
	owner, ownerTok := e.user("alice")
	member, memberTok := e.user("bob")
	org := e.createOrg(ownerTok, "Acme")
	e.addMember(org, member, store.RoleMember)
	ml := e.createAccount(ownerTok, org, "core")
	base := "/api/orgs/" + org.String() + "/limits"

	if rec := e.send("PUT", "/api/admin/orgs/"+org.String()+"/limits", adminTok, `{"vcpu":10,"diskGb":100,"imageStorageGb":20}`); rec.Code != 204 {
		t.Fatalf("admin set org: %d %s", rec.Code, rec.Body.String())
	}
	var got limitsResp
	rec := e.do("GET", base, ownerTok)
	decode(t, rec, &got)
	if rec.Code != 200 || *got.Org["vcpu"] != 10 || *got.Org["diskGb"] != 100 || *got.Org["imageStorageGb"] != 20 || got.Org["ramMb"] != nil || got.Org["vmCount"] != nil ||
		got.Accounts == nil || len(got.Accounts) != 0 {
		t.Fatalf("get: %d %s", rec.Code, rec.Body.String())
	}
	if !strings.Contains(rec.Body.String(), `"ramMb":null`) {
		t.Fatalf("null must be explicit: %s", rec.Body.String())
	}
	if rec := e.do("GET", base, memberTok); rec.Code != 200 {
		t.Fatalf("member read: %d", rec.Code)
	}

	accPathL := accPath(ml, "/limits")
	if rec := e.send("PUT", accPathL, ownerTok, `{"vcpu":4,"ramMb":null}`); rec.Code != 204 {
		t.Fatalf("set account: %d %s", rec.Code, rec.Body.String())
	}
	if es := e.audit(store.ActionLimitSet); len(es) != 2 || es[0].Result != store.ResultAllowed || es[0].ActorID != owner.ID.String() {
		t.Fatalf("audit: %+v", es)
	}
	decode(t, e.do("GET", base, ownerTok), &got)
	if *got.Accounts[ml.String()]["vcpu"] != 4 {
		t.Fatalf("get after set: %+v", got)
	}

	rec = e.send("PUT", accPathL, ownerTok, `{"vcpu":11}`)
	if rec.Code != 400 || !strings.Contains(rec.Body.String(), `"limit exceeds org limit"`) {
		t.Fatalf("above org: %d %s", rec.Code, rec.Body.String())
	}
	if rec := e.send("PUT", "/api/admin/orgs/"+org.String()+"/limits", adminTok, `{"vcpu":3}`); rec.Code != 400 {
		t.Fatalf("org below account: %d", rec.Code)
	}
	for _, body := range []string{`{"vcpu":-1}`, `{"vcpu":1.5}`, `{"vcpu":"3"}`, `{"vcpu":99999999999}`, `nope`} {
		if rec := e.send("PUT", accPathL, ownerTok, body); rec.Code != 400 {
			t.Fatalf("%s: %d", body, rec.Code)
		}
	}
	e.bindAccount(ml, member, "member")
	if rec := e.send("PUT", accPathL, memberTok, `{"vcpu":1}`); rec.Code != 403 {
		t.Fatalf("member set: %d", rec.Code)
	}
	if es := e.audit(store.ActionLimitSet); es[0].Result != store.ResultDenied || es[0].ActorID != member.ID.String() {
		t.Fatalf("denied audit: %+v", es[0])
	}
}

func TestLimitsForeignAccount(t *testing.T) {
	e := newEnv(t)
	_, aTok := e.user("alice")
	_, bTok := e.user("bob")
	e.createOrg(aTok, "A")
	foreign := e.createAccount(bTok, e.createOrg(bTok, "B"), "x")
	for _, acc := range []string{foreign.String(), uuid.NewString(), "nope", strings.ToUpper(foreign.String())} {
		if rec := e.send("PUT", "/api/accounts/"+acc+"/limits", aTok, `{"vcpu":1}`); rec.Code != 404 {
			t.Fatalf("%s: %d %s", acc, rec.Code, rec.Body.String())
		}
	}
}

func TestOrgLimitOnlyPlatformAdmin(t *testing.T) {
	e := newEnv(t)
	admin, adminTok := e.user("root")
	_, ownerTok := e.user("alice")
	org := e.createOrg(ownerTok, "Acme")

	if rec := e.send("PUT", "/api/orgs/"+org.String()+"/limits", ownerTok, `{"vcpu":1}`); rec.Code != 403 {
		t.Fatalf("owner sets org limit: %d", rec.Code)
	}
	if rec := e.send("PUT", "/api/admin/orgs/"+org.String()+"/limits", ownerTok, `{"vcpu":1}`); rec.Code != 403 {
		t.Fatalf("owner via admin api: %d", rec.Code)
	}
	if es := e.audit(store.ActionLimitSet); len(es) != 2 || es[0].Result != store.ResultDenied || es[1].Result != store.ResultDenied {
		t.Fatalf("denied audit: %+v", es)
	}
	if rec := e.send("PUT", "/api/orgs/"+org.String()+"/limits", adminTok, `{"vcpu":1}`); rec.Code != 204 {
		t.Fatalf("admin: %d %s", rec.Code, rec.Body.String())
	}
	es := e.audit(store.ActionLimitSet)
	if len(es) != 3 || es[0].Result != store.ResultAllowed || es[0].ActorID != admin.ID.String() || es[0].OrgID == nil || *es[0].OrgID != org {
		t.Fatalf("allowed audit: %+v", es)
	}
	if rec := e.send("PUT", "/api/admin/orgs/"+uuid.NewString()+"/limits", adminTok, `{}`); rec.Code != 404 {
		t.Fatalf("unknown org: %d", rec.Code)
	}
}
