package api

import (
	"context"
	"strings"
	"testing"

	"github.com/asterism-dev/observatory/internal/store"
)

// Only the owner may change a subscription: another member could otherwise switch it to vm mode and put the raw token into the owner's VMs.
func TestOwnerOnlyChangesOwnSubscription(t *testing.T) {
	e := newEnv(t)
	_, aliceTok := e.user("alice")
	bob, bobTok := e.user("bob")
	org := e.createOrg(aliceTok, "Acme")
	e.addMember(org, bob, store.RoleMember)
	e.bindAccount(e.orgAccount(org), bob, "member")
	e.verifier.name = "first"
	id := e.connect(aliceTok, org, claudeSetupBody())
	acc := e.addAccount(aliceTok, org, id, "second")
	path := e.integrationsPath(org) + "/" + id
	for _, c := range []struct{ method, path, body string }{
		{"PATCH", path, `{"mode":"vm"}`},
		{"PATCH", path, `{"autoSwitch":true}`},
		{"PUT", path + "/token", `{"source":"setup-token","token":"` + dummyAccess + `"}`},
		{"POST", path + "/accounts", `{"source":"setup-token","token":"` + dummyAccess + `"}`},
		{"POST", path + "/accounts/" + acc + "/activate", ""},
		{"PUT", path + "/accounts/order", `{"ids":["` + acc + `","` + id + `"]}`},
		{"POST", e.integrationsPath(org) + "/claude/sign-in", `{"replaceId":"` + id + `"}`},
		{"POST", e.integrationsPath(org) + "/claude/sign-in", `{"addToId":"` + id + `"}`},
		{"POST", e.integrationsPath(org) + "/claude/sign-in", `{"replaceAccountId":"` + acc + `"}`},
	} {
		if rec := e.send(c.method, c.path, bobTok, c.body); rec.Code != 403 {
			t.Errorf("%s %s by another member: %d %s", c.method, c.path, rec.Code, rec.Body)
		}
	}
	if l, _ := e.claudeAccounts(aliceTok, org); len(l) != 2 || !l[0].Active {
		t.Fatalf("changed: %+v", l)
	}
	if rec := e.send("PATCH", path, aliceTok, `{"autoSwitch":true}`); rec.Code != 204 {
		t.Fatalf("owner: %d", rec.Code)
	}
	if rec := e.do("DELETE", path, bobTok); rec.Code != 204 {
		t.Fatalf("delete stays with the delete right: %d", rec.Code)
	}
}

// Until images move to accounts, a recipe sees only its image's account, and never another user's subscription.
func TestRecipeSeesOnlyImageAccount(t *testing.T) {
	e := newEnv(t).withBuilds()
	_, aliceTok := e.user("alice")
	bob, bobTok := e.user("bob")
	org := e.createOrg(aliceTok, "Acme")
	e.addMember(org, bob, store.RoleMember)
	team := e.createTeam(aliceTok, org, "core")
	e.makeTeamAdmin(aliceTok, org, team, bob)
	e.connect(aliceTok, org, claudeSetupBody())
	e.createEnv(aliceTok, org, `{"name":"A_SECRET","value":"alice-only","kind":"secret"}`)

	teamImg := e.createImage(bobTok, org, `{"name":"t","scope":"team","teamId":"`+team.String()+`"}`)
	if rec := e.putRecipe(bobTok, org, teamImg, recipeTar(t, dockerfile), `[{"kind":"secret","scope":"org","name":"A_SECRET"}]`); rec.Code != 422 {
		t.Fatalf("secret of another account: %d %s", rec.Code, rec.Body)
	}
	userImg := e.createImage(bobTok, org, `{"name":"u","scope":"user"}`)
	if rec := e.putRecipe(bobTok, org, userImg, recipeTar(t, dockerfile), `[{"kind":"integration","scope":"org","name":"claude"}]`); rec.Code != 422 {
		t.Fatalf("alice's subscription: %d %s", rec.Code, rec.Body)
	}

	if rec := e.putRecipe(bobTok, org, userImg, recipeTar(t, dockerfile), ""); rec.Code != 200 {
		t.Fatalf("recipe: %d %s", rec.Code, rec.Body)
	}
	b, _ := e.running(bobTok, org, userImg)
	// A revision stored before this rule must still not hand alice's token to bob's build.
	e.exec(`UPDATE recipe_revisions SET refs = '[{"Kind":"integration","Scope":"org","Name":"claude"}]' WHERE image_id = $1`, userImg)
	ctx := context.Background()
	v, err := e.store.VM(ctx, org, *b.VMID)
	if err != nil {
		t.Fatal(err)
	}
	env, tokens, err := e.sched.BootEnv(ctx, v)
	if err != nil {
		t.Fatal(err)
	}
	if len(tokens) != 0 || strings.Contains(strings.Join(mapStrings(env), " "), dummyAccess) {
		t.Fatalf("bob's build got alice's subscription: %v %+v", env, tokens)
	}
}

func mapStrings(m map[string]string) []string {
	var out []string
	for _, v := range m {
		out = append(out, v)
	}
	return out
}
