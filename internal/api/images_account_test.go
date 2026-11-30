package api

import (
	"context"
	"slices"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/asterism-dev/observatory/internal/store"
)

func accImagesPath(acc uuid.UUID) string { return "/api/accounts/" + acc.String() + "/images" }

func (e *env) createImageIn(tok string, acc uuid.UUID, name string) uuid.UUID {
	e.t.Helper()
	rec := e.send("POST", accImagesPath(acc), tok, `{"name":"`+name+`"}`)
	if rec.Code != 201 {
		e.t.Fatalf("create image %s: %d %s", name, rec.Code, rec.Body.String())
	}
	var got struct{ ID uuid.UUID }
	decode(e.t, rec, &got)
	return got.ID
}

func (e *env) shareImages(owner, grantee uuid.UUID) {
	e.t.Helper()
	e.exec(`INSERT INTO account_shares (owner_account_id, grantees, effect, actions, resources) VALUES ($1, $2, 'allow', '{images:image:use}', $3)`,
		owner, []uuid.UUID{grantee}, []string{"obs:images:" + owner.String() + ":image/*"})
	e.reloadIAM()
}

// denyIn binds user in acc to a role denying action on everything.
func (e *env) denyIn(acc, user uuid.UUID, action string) {
	e.t.Helper()
	var role uuid.UUID
	if err := e.pool.QueryRow(context.Background(), `INSERT INTO roles (org_id, name) SELECT org_id, $2 FROM accounts WHERE id = $1 RETURNING id`, acc, "deny "+action).Scan(&role); err != nil {
		e.t.Fatal(err)
	}
	e.exec(`INSERT INTO policy_rules (role_id, position, effect, actions, resources) VALUES ($1, 0, 'deny', $2, '{obs:*:*:*}')`, role, []string{action})
	e.exec(`INSERT INTO account_bindings (account_id, user_id, role_id) VALUES ($1, $2, $3)`, acc, user, role)
	e.reloadIAM()
}

func TestCreateVMWithPlatformImage(t *testing.T) {
	e := newEnv(t)
	_, tok := e.user("alice")
	org := e.createOrg(tok, "Acme")
	acc := e.orgAccount(org)
	node := e.enrolledNode(tok, org, "n1")
	for i, ref := range []string{"platform/standard", "standard", ""} {
		got := e.createVM(tok, acc, imageVMBody("p"+string(rune('a'+i)), node, ref))
		if v := e.vmImage(org, got.ID); got.ImageSource != "platform" || v.ImageRef != "platform/standard" || v.ImageID != nil || v.ImageDigest != "" {
			t.Fatalf("%q: %+v stored %+v", ref, got, v)
		}
	}
	if rec := e.send("POST", vmsPath(acc), tok, imageVMBody("x", node, "platform/standard:v1")); rec.Code != 422 {
		t.Fatalf("pinned platform image: %d %s", rec.Code, rec.Body)
	}
	// The account's own image wins over the platform image of the same name.
	own := e.createImageIn(tok, acc, "standard")
	d := e.addVersion(own, 1, "latest")
	got := e.createVM(tok, acc, imageVMBody("own", node, "standard"))
	if v := e.vmImage(org, got.ID); got.ImageSource != "explicit" || v.ImageID == nil || *v.ImageID != own || v.ImageDigest != d {
		t.Fatalf("own standard: %+v stored %+v", got, v)
	}
	var list []struct {
		ID       uuid.UUID
		Platform bool
		Ref      string
	}
	decode(t, e.do("GET", accImagesPath(acc), tok), &list)
	if len(list) != 2 || !slices.ContainsFunc(list, func(i struct {
		ID       uuid.UUID
		Platform bool
		Ref      string
	}) bool {
		return i.Platform && i.Ref == "platform/standard"
	}) {
		t.Fatalf("list: %+v", list)
	}
}

func TestImageByNameInAccount(t *testing.T) {
	e := newEnv(t)
	_, tok := e.user("alice")
	bob, bobTok := e.user("bob")
	org := e.createOrg(tok, "Acme")
	a, infra := e.orgAccount(org), e.newAccount(org, "infra")
	e.addMember(org, bob, store.RoleMember)
	e.bindAccount(a, bob, "member")
	node := e.enrolledNode(tok, org, "n1")
	da := e.addVersion(e.createImageIn(tok, a, "base"), 1, "latest")
	db := e.addVersion(e.createImageIn(tok, infra, "base"), 2, "latest")
	dt := e.addVersion(e.createImageIn(tok, infra, "tool"), 3, "latest")

	if got := e.createVM(bobTok, a, imageVMBody("a1", node, "base")); e.vmImage(org, got.ID).ImageDigest != da {
		t.Fatalf("bare name resolved outside the account: %+v", got)
	}
	for _, ref := range []string{"tool", "infra/tool", "infra/base", "nope/base"} {
		if rec := e.send("POST", vmsPath(a), bobTok, imageVMBody("x", node, ref)); rec.Code != 422 {
			t.Fatalf("%s without share: %d %s", ref, rec.Code, rec.Body)
		}
	}
	e.shareImages(infra, a)
	if rec := e.send("POST", vmsPath(a), bobTok, imageVMBody("x", node, "tool")); rec.Code != 422 {
		t.Fatalf("bare name of a shared account: %d %s", rec.Code, rec.Body)
	}
	for ref, want := range map[string]string{"infra/tool": dt, "infra/base": db, "default/base": da} {
		got := e.createVM(bobTok, a, imageVMBody("v"+want[len(want)-4:], node, ref))
		if v := e.vmImage(org, got.ID); v.ImageDigest != want {
			t.Fatalf("%s: digest %s, want %s", ref, v.ImageDigest, want)
		}
	}
}

func TestRecipeRefNeedsUse(t *testing.T) {
	e := newEnv(t)
	_, tok := e.user("alice")
	bob, _ := e.user("bob")
	org := e.createOrg(tok, "Acme")
	ml, infra := e.newAccount(org, "ml"), e.newAccount(org, "infra")
	e.addMember(org, bob, store.RoleMember)
	e.bindAccount(ml, bob, "member")
	built := e.createImageIn(tok, ml, "app")
	base := e.createImageIn(tok, infra, "base")
	h := e.registryHandler("http://registry.invalid", fakeBuilds{"build": {ID: uuid.New(), ImageID: built, StartedBy: bob.ID}})
	if _, got := grant(t, h, "observatory", "build", repoScope(base, "pull")); len(got) != 0 {
		t.Fatalf("base of another account without share: %v", got)
	}
	e.shareImages(infra, ml)
	if _, got := grant(t, h, "observatory", "build", repoScope(base, "pull,push")); !slices.Equal(got["i/"+base.String()], []string{"pull"}) {
		t.Fatalf("shared base: %v", got)
	}
}

func TestRegistryTokenPerAccount(t *testing.T) {
	e := newEnv(t)
	alice, tok := e.user("alice")
	bob, _ := e.user("bob")
	carol, _ := e.user("carol")
	org := e.createOrg(tok, "Acme")
	ml, infra := e.newAccount(org, "ml"), e.newAccount(org, "infra")
	for _, u := range []store.User{bob, carol} {
		e.addMember(org, u, store.RoleMember)
	}
	e.bindAccount(ml, bob, "member")
	e.bindAccount(ml, carol, "viewer")
	mlImg, infraImg := e.createImageIn(tok, ml, "app"), e.createImageIn(tok, infra, "base")
	h := e.registryHandler("http://registry.invalid", nil)
	cred := map[string]string{}
	for _, u := range []store.User{alice, bob, carol} {
		cred[u.Name] = e.registryCredential(e.cliSession(u))
	}
	for _, c := range []struct {
		user  string
		image uuid.UUID
		want  []string
	}{
		{"alice", mlImg, []string{"pull", "push"}},
		{"alice", infraImg, []string{"pull", "push"}},
		{"bob", mlImg, []string{"pull", "push"}},
		{"bob", infraImg, nil},
		{"carol", mlImg, nil},
	} {
		if _, got := grant(t, h, "observatory", cred[c.user], repoScope(c.image, "pull,push")); !slices.Equal(got["i/"+c.image.String()], c.want) {
			t.Errorf("%s on %s: %v, want %v", c.user, c.image, got, c.want)
		}
	}
	e.exec(`INSERT INTO limits (org_id, account_id, image_storage_gb) VALUES ($1, $2, 0)`, org, ml)
	if _, got := grant(t, h, "observatory", cred["bob"], repoScope(mlImg, "pull,push")); !slices.Equal(got["i/"+mlImg.String()], []string{"pull"}) {
		t.Fatalf("over the account limit: %v", got)
	}
	if _, got := grant(t, h, "observatory", cred["alice"], repoScope(infraImg, "pull,push")); !slices.Equal(got["i/"+infraImg.String()], []string{"pull", "push"}) {
		t.Fatalf("other account keeps pushing: %v", got)
	}
}

// Images of another account are not found through this account's path, even for an org owner.
func TestImagesOfAnotherAccount404(t *testing.T) {
	e := newEnv(t)
	_, tok := e.user("alice")
	org := e.createOrg(tok, "Acme")
	a, b := e.orgAccount(org), e.newAccount(org, "other")
	img := e.createImageIn(tok, a, "base")
	d := e.addVersion(img, 1, "latest")
	p := accImagesPath(b) + "/" + img.String()
	for _, req := range []struct{ method, path, body string }{
		{"GET", p, ""},
		{"PATCH", p, `{"description":"x"}`},
		{"PUT", p + "/tags", `{"tags":{"obs:x":"y"}}`},
		{"GET", p + "/recipe", ""},
		{"POST", p + "/recipe/edits", `{"base":0}`},
		{"GET", p + "/versions", ""},
		{"DELETE", p + "/versions/" + d, ""},
		{"PUT", p + "/tags/v1", `{"digest":"` + d + `"}`},
		{"POST", p + "/builds", ""},
		{"GET", p + "/builds", ""},
		{"DELETE", p, ""},
	} {
		if rec := e.send(req.method, req.path, tok, req.body); rec.Code != 404 {
			t.Errorf("%s %s in other account: %d %s", req.method, req.path, rec.Code, rec.Body)
		}
	}
	var list []struct{ ID uuid.UUID }
	decode(t, e.do("GET", accImagesPath(b), tok), &list)
	if slices.ContainsFunc(list, func(i struct{ ID uuid.UUID }) bool { return i.ID == img }) {
		t.Fatalf("other account lists the image: %+v", list)
	}
	if rec := e.send("PUT", "/api/accounts/"+b.String()+"/image-default", tok, `{"ref":"base"}`); rec.Code != 422 {
		t.Fatalf("default to another account's image by bare name: %d %s", rec.Code, rec.Body)
	}
	if rec := e.do("GET", "/api/orgs/"+org.String()+"/images", tok); rec.Code != 404 && rec.Code != 405 {
		t.Fatalf("old route: %d", rec.Code)
	}
}

// Builder VMs run user Dockerfiles, so they only go on nodes the starter may use in the image's account.
func TestBuilderNeedsNodeUse(t *testing.T) {
	e := newEnv(t).withBuilds()
	_, tok := e.user("alice")
	org := e.createOrg(tok, "Acme")
	infra, ml := e.newAccount(org, "infra"), e.newAccount(org, "ml")
	e.moveNode(e.node(org).String(), infra)
	img := e.createImageIn(tok, ml, "app")
	if rec := e.putRecipe(tok, org, img, recipeTar(t, dockerfile), ""); rec.Code != 200 {
		t.Fatalf("recipe: %d %s", rec.Code, rec.Body)
	}
	id := e.startBuild(tok, org, img)
	e.tick()
	if b := e.build(id); b.State != store.BuildQueued || b.VMID != nil {
		t.Fatalf("builder on a node of another account without share: %+v", b)
	}
	e.exec(`INSERT INTO account_shares (owner_account_id, grantees, effect, actions, resources) VALUES ($1, $2, 'allow', '{compute:node:use}', $3)`,
		infra, []uuid.UUID{ml}, []string{"obs:compute:" + infra.String() + ":node/*"})
	e.reloadIAM()
	e.tick()
	if b := e.build(id); b.State != store.BuildRunning || b.VMID == nil {
		t.Fatalf("builder with a shared node: %+v", b)
	}
}

// An account default that is no longer usable from the account fails VM creation instead of falling back to the platform image.
func TestImageDefaultRecheckedOnUse(t *testing.T) {
	e := newEnv(t)
	_, tok := e.user("alice")
	org := e.createOrg(tok, "Acme")
	acc, infra := e.orgAccount(org), e.newAccount(org, "infra")
	d := e.addVersion(e.createImageIn(tok, infra, "base"), 1, "latest")
	node := e.enrolledNode(tok, org, "n1")
	e.shareImages(infra, acc)
	if rec := e.send("PUT", "/api/accounts/"+acc.String()+"/image-default", tok, `{"ref":"infra/base"}`); rec.Code != 204 {
		t.Fatalf("default: %d %s", rec.Code, rec.Body)
	}
	if got := e.createVM(tok, acc, vmBody("a", node)); e.vmImage(org, got.ID).ImageDigest != d {
		t.Fatalf("shared default: %+v", got)
	}
	e.exec(`DELETE FROM account_shares WHERE owner_account_id = $1`, infra)
	e.reloadIAM()
	rec := e.send("POST", "/api/accounts/"+acc.String()+"/vms", tok, vmBody("b", node))
	if rec.Code != 422 || !strings.Contains(rec.Body.String(), "the account's default image is not usable; pass an image or change the default") {
		t.Fatalf("create with an unusable default: %d %s", rec.Code, rec.Body)
	}
	if rec := e.send("POST", "/api/accounts/"+acc.String()+"/vms", tok, `{"name":"c","nodeId":"`+node+`","cpus":1,"memoryMB":512,"diskGB":10,"image":"platform/standard"}`); rec.Code != 201 {
		t.Fatalf("create with an explicit image: %d %s", rec.Code, rec.Body)
	}
}
