package api

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/google/uuid"

	"github.com/asterism-dev/observatory/internal/registry"
	"github.com/asterism-dev/observatory/internal/store"
)

type fakeManifests struct {
	mu        sync.Mutex
	deleted   []string
	manifests map[string]registry.Manifest
	errs      map[string]error  // Manifest fails for these digests
	tags      map[string]string // repo:tag -> digest, as mirrored by PutTag
	putErr    error
	block     chan struct{} // PutTag waits for it when set
	started   chan struct{}
}

func (f *fakeManifests) PutTag(_ context.Context, repo, tag, digest string) error {
	if f.block != nil {
		select {
		case f.started <- struct{}{}:
		default:
		}
		<-f.block
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.putErr != nil {
		return f.putErr
	}
	if f.tags == nil {
		f.tags = map[string]string{}
	}
	f.tags[repo+":"+tag] = digest
	return nil
}

func (f *fakeManifests) tag(repo, tag string) string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.tags[repo+":"+tag]
}

func (f *fakeManifests) Manifest(_ context.Context, repo, digest string) (registry.Manifest, error) {
	if err := f.errs[digest]; err != nil {
		return registry.Manifest{}, err
	}
	if m, ok := f.manifests[digest]; ok {
		return m, nil
	}
	return registry.Manifest{}, registry.ErrNotFound
}

func (f *fakeManifests) DeleteManifest(_ context.Context, repo, digest string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.deleted = append(f.deleted, repo+"@"+digest)
	return nil
}

func (e *env) withManifests() *fakeManifests {
	f := &fakeManifests{}
	e.api.manifests = f
	e.api.tags = NewTagSync(e.store, f)
	return f
}

type imageListJSON []struct {
	ID           uuid.UUID
	Name         string
	Ref          string
	Platform     bool
	AccountID    uuid.UUID
	Tags         map[string]string
	VersionTags  map[string]string
	LatestDigest string
	SizeBytes    int64
}

func (e *env) imagesPath(org uuid.UUID) string { return accImagesPath(e.orgAccount(org)) }

// imagePath serves id under its own account.
func (e *env) imagePath(id uuid.UUID) string {
	e.t.Helper()
	var acc uuid.UUID
	if err := e.pool.QueryRow(context.Background(), "SELECT account_id FROM images WHERE id = $1", id).Scan(&acc); err != nil {
		e.t.Fatal(err)
	}
	return accImagesPath(acc) + "/" + id.String()
}

// createImage creates in org's default account, or in the team's account for a body naming a teamId.
func (e *env) createImage(tok string, org uuid.UUID, body string) uuid.UUID {
	e.t.Helper()
	path := e.imagesPath(org)
	var b struct{ TeamID *uuid.UUID }
	if err := json.Unmarshal([]byte(body), &b); err == nil && b.TeamID != nil {
		path = accImagesPath(e.teamAccount(*b.TeamID))
	}
	rec := e.send("POST", path, tok, body)
	if rec.Code != 201 {
		e.t.Fatalf("create image %s: %d %s", body, rec.Code, rec.Body.String())
	}
	var got struct{ ID uuid.UUID }
	decode(e.t, rec, &got)
	return got.ID
}

func (e *env) listImages(tok string, org uuid.UUID) imageListJSON {
	e.t.Helper()
	rec := e.do("GET", e.imagesPath(org), tok)
	if rec.Code != 200 {
		e.t.Fatalf("list images: %d %s", rec.Code, rec.Body.String())
	}
	var got imageListJSON
	decode(e.t, rec, &got)
	return got
}

func digestN(n int) string { return fmt.Sprintf("sha256:%064x", n) }

func (e *env) addVersion(image uuid.UUID, n int, tags ...string) string {
	e.t.Helper()
	ctx := context.Background()
	d := digestN(n)
	if err := e.store.AddImageVersion(ctx, store.ImageVersion{ImageID: image, Digest: d, Source: store.VersionFromPush, SizeBytes: int64(n)}); err != nil {
		e.t.Fatal(err)
	}
	for _, tag := range tags {
		if err := e.store.SetImageTag(ctx, image, tag, d); err != nil {
			e.t.Fatal(err)
		}
	}
	return d
}

type tarEntry struct {
	name    string
	content []byte
}

func recipeTar(t *testing.T, entries ...tarEntry) []byte {
	t.Helper()
	var buf bytes.Buffer
	zw := gzip.NewWriter(&buf)
	tw := tar.NewWriter(zw)
	for _, en := range entries {
		if err := tw.WriteHeader(&tar.Header{Name: en.name, Mode: 0o644, Size: int64(len(en.content)), Typeflag: tar.TypeReg}); err != nil {
			t.Fatal(err)
		}
		if _, err := tw.Write(en.content); err != nil {
			t.Fatal(err)
		}
	}
	if err := tw.Close(); err != nil {
		t.Fatal(err)
	}
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func (e *env) putRecipe(tok string, org, id uuid.UUID, body []byte, refs string) *httptest.ResponseRecorder {
	req := httptest.NewRequest("PUT", e.imagePath(id)+"/recipe", bytes.NewReader(body))
	req.Header.Set("Authorization", "Bearer "+tok)
	req.Header.Set("Content-Type", "application/gzip")
	if refs != "" {
		req.Header.Set("X-Observatory-Refs", refs)
	}
	rec := httptest.NewRecorder()
	e.h.ServeHTTP(rec, req)
	return rec
}

var dockerfile = tarEntry{"Dockerfile", []byte("FROM scratch\n")}

func TestCreateImageInAccount(t *testing.T) {
	e := newEnv(t)
	_, aliceTok := e.user("alice")
	bob, bobTok := e.user("bob")
	carol, carolTok := e.user("carol")
	org := e.createOrg(aliceTok, "Acme")
	acc := e.orgAccount(org)
	team := e.createTeam(aliceTok, org, "core")
	for _, u := range []store.User{bob, carol} {
		e.addMember(org, u, store.RoleMember)
	}
	e.bindAccount(acc, bob, "member")
	e.bindAccount(acc, carol, "viewer")

	base := e.createImage(aliceTok, org, `{"name":"base","description":"shared","tags":{"team":"core"}}`)
	e.createImage(bobTok, org, `{"name":"mine"}`)
	if rec := e.send("POST", e.imagesPath(org), carolTok, `{"name":"nope"}`); rec.Code != 403 {
		t.Fatalf("viewer creates: %d", rec.Code)
	}
	e.createImage(aliceTok, org, `{"name":"base","teamId":"`+team.String()+`"}`)
	if rec := e.send("POST", e.imagesPath(org), aliceTok, `{"name":"base"}`); rec.Code != 409 {
		t.Fatalf("duplicate: %d", rec.Code)
	}
	for _, body := range []string{`{"name":"Bad Name"}`, `{"name":"x","tags":{"obs:owner":"x"}}`} {
		if rec := e.send("POST", e.imagesPath(org), aliceTok, body); rec.Code != 400 {
			t.Fatalf("invalid %s: %d", body, rec.Code)
		}
	}
	es := e.audit(store.ActionImageCreate)
	if len(es) != 3 || es[2].Resource != "obs:images:"+acc.String()+":image/"+base.String() || es[2].Details["tags"] == nil {
		t.Fatalf("audit: %+v", es)
	}
	var refs []string
	for _, i := range e.listImages(carolTok, org) {
		refs = append(refs, i.Ref)
	}
	if got := strings.Join(refs, ","); got != "platform/standard,default/base,default/mine" {
		t.Fatalf("viewer sees %s", got)
	}
	if rec := e.do("GET", e.imagePath(base), carolTok); rec.Code != 200 || !strings.Contains(rec.Body.String(), `"tags":{"team":"core"}`) {
		t.Fatalf("viewer reads: %d %s", rec.Code, rec.Body)
	}
}

func TestImageTags(t *testing.T) {
	e := newEnv(t)
	_, aliceTok := e.user("alice")
	bob, bobTok := e.user("bob")
	org := e.createOrg(aliceTok, "Acme")
	e.addMember(org, bob, store.RoleMember)
	e.bindAccount(e.orgAccount(org), bob, "viewer")
	id := e.createImage(aliceTok, org, `{"name":"base"}`)
	path := e.imagePath(id) + "/tags"
	for _, body := range []string{`{"tags":{"obs:owner":"x"}}`, `{"tags":{"a b":"x"}}`} {
		if rec := e.send("PUT", path, aliceTok, body); rec.Code != 400 {
			t.Fatalf("%s: %d", body, rec.Code)
		}
	}
	if rec := e.send("PUT", path, bobTok, `{"tags":{"env":"prod"}}`); rec.Code != 403 {
		t.Fatalf("viewer tags: %d", rec.Code)
	}
	rec := e.send("PUT", path, aliceTok, `{"tags":{"env":"prod"}}`)
	var got struct {
		Tags        map[string]string
		VersionTags map[string]string
	}
	if decode(t, rec, &got); rec.Code != 200 || got.Tags["env"] != "prod" || len(got.Tags) != 1 || got.VersionTags == nil {
		t.Fatalf("set: %d %s", rec.Code, rec.Body)
	}
}

func TestRecipeUploadTarLimits(t *testing.T) {
	e := newEnv(t)
	_, tok := e.user("alice")
	org := e.createOrg(tok, "Acme")
	id := e.createImage(tok, org, `{"name":"base","scope":"org"}`)

	if rec := e.putRecipe(tok, org, id, recipeTar(t, dockerfile, tarEntry{"big", make([]byte, 51<<20)}), ""); rec.Code != 413 {
		t.Fatalf("51 MB: %d %s", rec.Code, rec.Body.String())
	}
	if rec := e.putRecipe(tok, org, id, recipeTar(t, dockerfile, tarEntry{"../x", []byte("x")}), ""); rec.Code != 422 {
		t.Fatalf("../x: %d %s", rec.Code, rec.Body.String())
	}
	if rec := e.putRecipe(tok, org, id, recipeTar(t, dockerfile, tarEntry{"a", []byte("x")}, tarEntry{"a/b/c", []byte("x")}), ""); rec.Code != 422 {
		t.Fatalf("file under a file: %d %s", rec.Code, rec.Body.String())
	}
	if rec := e.putRecipe(tok, org, id, recipeTar(t, tarEntry{"sub/Dockerfile", []byte("FROM scratch\n")}), ""); rec.Code != 422 {
		t.Fatalf("missing Dockerfile: %d %s", rec.Code, rec.Body.String())
	}
	if rec := e.putRecipe(tok, org, id, recipeTar(t, dockerfile, tarEntry{"./bin/tool", []byte{0xff, 0xfe}}), ""); rec.Code != 200 || !strings.Contains(rec.Body.String(), `"revision":1`) {
		t.Fatalf("valid: %d %s", rec.Code, rec.Body.String())
	}
	rec := e.do("GET", e.imagePath(id)+"/recipe", tok)
	var got struct {
		Revision int
		Files    []struct {
			Path    string
			Size    int
			Content *string
		}
	}
	decode(t, rec, &got)
	if got.Revision != 1 || len(got.Files) != 2 || got.Files[0].Path != "Dockerfile" || got.Files[0].Content == nil ||
		*got.Files[0].Content != "FROM scratch\n" || got.Files[1].Path != "bin/tool" || got.Files[1].Content != nil || got.Files[1].Size != 2 {
		t.Fatalf("recipe: %s", rec.Body.String())
	}
	rec = e.do("GET", e.imagePath(id)+"/recipe/files/bin/tool", tok)
	if rec.Code != 200 || rec.Body.String() != "\xff\xfe" || rec.Header().Get("X-Content-Type-Options") != "nosniff" || rec.Header().Get("Content-Disposition") != "attachment" {
		t.Fatalf("raw file: %d %q %v", rec.Code, rec.Body.String(), rec.Header())
	}
}

func TestRecipeEditConflict(t *testing.T) {
	e := newEnv(t)
	_, tok := e.user("alice")
	org := e.createOrg(tok, "Acme")
	id := e.createImage(tok, org, `{"name":"base","scope":"org"}`)
	b64 := func(s string) string { return base64.StdEncoding.EncodeToString([]byte(s)) }
	path := e.imagePath(id) + "/recipe/edits"

	if rec := e.send("POST", path, tok, `{"base":0,"put":[{"path":"Dockerfile","content":"`+b64("FROM scratch\n")+`"},{"path":"a.sh","mode":493,"content":"`+b64("echo")+`"}]}`); rec.Code != 200 {
		t.Fatalf("first edit: %d %s", rec.Code, rec.Body.String())
	}
	if rec := e.send("POST", path, tok, `{"base":0,"delete":["a.sh"]}`); rec.Code != 409 {
		t.Fatalf("stale base: %d %s", rec.Code, rec.Body.String())
	}
	if rec := e.send("POST", path, tok, `{"base":1,"delete":["Dockerfile"]}`); rec.Code != 422 {
		t.Fatalf("delete Dockerfile: %d %s", rec.Code, rec.Body.String())
	}
	if rec := e.send("POST", path, tok, `{"base":1,"delete":["a.sh"]}`); rec.Code != 200 || !strings.Contains(rec.Body.String(), `"revision":2`) {
		t.Fatalf("second edit: %d %s", rec.Code, rec.Body.String())
	}
	rev, err := e.store.RecipeRevision(context.Background(), id, 1)
	if err != nil || len(rev.Files) != 2 || rev.Files[1].Path != "a.sh" || rev.Files[1].Mode != 0o755 {
		t.Fatalf("revision 1 must stay: %+v %v", rev, err)
	}
}

func TestRefsInImageAccount(t *testing.T) {
	e := newEnv(t)
	alice, aliceTok := e.user("alice")
	org := e.createOrg(aliceTok, "Acme")
	team := e.createTeam(aliceTok, org, "core")
	e.createEnv(aliceTok, org, `{"name":"ORG_TOKEN","value":"v","kind":"secret"}`)
	e.legacyEnv(org, alice.ID, store.EnvScopeTeam, team, "TEAM_TOKEN")
	orgImg := e.createImage(aliceTok, org, `{"name":"base"}`)
	teamImg := e.createImage(aliceTok, org, `{"name":"base","teamId":"`+team.String()+`"}`)
	ctx := recipeTar(t, dockerfile)
	for _, c := range []struct {
		img  uuid.UUID
		refs string
		want int
	}{
		{orgImg, `[{"kind":"secret","name":"TEAM_TOKEN"}]`, 422},
		{orgImg, `[{"kind":"secret","name":"MISSING"}]`, 422},
		{orgImg, `[{"kind":"integration","name":"github"}]`, 422},
		{orgImg, `[{"kind":"other","name":"ORG_TOKEN"}]`, 422},
		{orgImg, `[{"kind":"secret","name":"ORG_TOKEN"},{"kind":"secret","name":"ORG_TOKEN"}]`, 200},
		{teamImg, `[{"kind":"secret","name":"TEAM_TOKEN"}]`, 200},
		{teamImg, `[{"kind":"secret","name":"ORG_TOKEN"}]`, 422},
	} {
		if rec := e.putRecipe(aliceTok, org, c.img, ctx, c.refs); rec.Code != c.want {
			t.Fatalf("%s: %d %s", c.refs, rec.Code, rec.Body.String())
		}
	}
	var recipe struct{ Refs []recipeRefJSON }
	decode(t, e.do("GET", e.imagePath(orgImg)+"/recipe", aliceTok), &recipe)
	if len(recipe.Refs) != 1 || recipe.Refs[0] != (recipeRefJSON{"secret", "ORG_TOKEN"}) {
		t.Fatalf("refs: %+v", recipe.Refs)
	}
}

func TestRefsRefuseGcloud(t *testing.T) {
	e := newEnv(t)
	_, tok := e.user("alice")
	org := e.createOrg(tok, "Acme")
	e.connect(tok, org, gcloudBody(adcJSON("authorized_user", dummyGRefres, "my-project"), ""))
	img := e.createImage(tok, org, `{"name":"base","scope":"user"}`)
	rec := e.putRecipe(tok, org, img, recipeTar(t, dockerfile), `[{"kind":"integration","scope":"user","name":"gcloud"}]`)
	if rec.Code != 422 || !strings.Contains(rec.Body.String(), "gcloud cannot be used in builds") {
		t.Fatalf("gcloud reference: %d %s", rec.Code, rec.Body.String())
	}
}

func TestDeleteImageUsedByVMAndDefault(t *testing.T) {
	ctx := context.Background()
	e := newEnv(t)
	m := e.withManifests()
	alice, tok := e.user("alice")
	org := e.createOrg(tok, "Acme")
	acc := e.orgAccount(org)
	base := e.createImage(tok, org, `{"name":"base"}`)
	d := e.addVersion(base, 1, "latest")
	tools := e.createImage(tok, org, `{"name":"tools"}`)
	td := e.addVersion(tools, 2, "latest")
	defaults := "/api/accounts/" + acc.String() + "/image-default"
	if rec := e.send("PUT", defaults, tok, `{"ref":"default/tools@`+td+`"}`); rec.Code != 204 {
		t.Fatalf("set default: %d %s", rec.Code, rec.Body.String())
	}
	type defaultsJSON struct {
		Configured *struct {
			Ref     string
			Removed bool
		}
		Effective struct{ Ref, Source, Digest string }
	}
	get := func() defaultsJSON {
		t.Helper()
		rec := e.do("GET", defaults, tok)
		if rec.Code != 200 {
			t.Fatalf("get: %d %s", rec.Code, rec.Body.String())
		}
		var got defaultsJSON
		decode(t, rec, &got)
		return got
	}
	if got := get(); got.Configured == nil || got.Configured.Ref != "default/tools@"+td || got.Effective.Source != "account-default" || got.Effective.Digest != td {
		t.Fatalf("default: %+v", got)
	}

	node, ntok, err := e.store.CreateNode(ctx, store.Node{OrgID: org, Name: "n1", CreatedBy: alice.ID})
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := e.store.EnrollNode(ctx, ntok); err != nil {
		t.Fatal(err)
	}
	vm, err := e.store.CreateVM(ctx, store.VM{OrgID: org, AccountID: acc, NodeID: node.ID, Name: "v", CPUs: 1, MemoryMB: 1, DiskGB: 1, CreatedBy: alice.ID})
	if err != nil {
		t.Fatal(err)
	}
	e.exec("UPDATE vms SET image = $2 WHERE id = $1", vm.ID, "i/"+base.String()+"@"+d)

	if rec := e.do("DELETE", e.imagePath(tools)+"/versions/"+td, tok); rec.Code != 204 {
		t.Fatalf("delete version: %d %s", rec.Code, rec.Body.String())
	}
	if got := get(); got.Configured == nil || !got.Configured.Removed || got.Effective.Source != "platform" {
		t.Fatalf("default after version delete: %+v", got)
	}
	if rec := e.send("PUT", defaults, tok, `{"ref":"base"}`); rec.Code != 204 {
		t.Fatalf("set default: %d %s", rec.Code, rec.Body.String())
	}
	if rec := e.do("DELETE", e.imagePath(base), tok); rec.Code != 204 {
		t.Fatalf("delete image: %d %s", rec.Code, rec.Body.String())
	}
	got, err := e.store.VM(ctx, org, vm.ID)
	if err != nil || got.Image != "i/"+base.String()+"@"+d {
		t.Fatalf("vm changed: %+v %v", got, err)
	}
	if got := get(); got.Configured != nil || got.Effective.Source != "platform" || got.Effective.Ref != "platform/standard" {
		t.Fatalf("default after delete: %+v", got)
	}
	if len(m.deleted) != 2 || m.deleted[0] != "i/"+tools.String()+"@"+td || m.deleted[1] != "i/"+base.String()+"@"+d {
		t.Fatalf("manifests: %v", m.deleted)
	}
}

func TestPlatformImageReadOnly(t *testing.T) {
	e := newEnv(t)
	_, tok := e.user("alice")
	org := e.createOrg(tok, "Acme")
	e.listImages(tok, org)
	l := e.listImages(tok, org)
	if len(l) != 1 || !l[0].Platform || l[0].Ref != "platform/standard" {
		t.Fatalf("list: %+v", l)
	}
	var n int
	if err := e.pool.QueryRow(context.Background(), "SELECT count(*) FROM images WHERE platform").Scan(&n); err != nil || n != 1 {
		t.Fatalf("platform rows: %d %v", n, err)
	}
	id := l[0].ID
	// The platform image is reached through the caller's account, whose built-in share covers it.
	path := e.imagesPath(org) + "/" + id.String()
	if rec := e.do("GET", path, tok); rec.Code != 200 || !strings.Contains(rec.Body.String(), `"platform":true`) {
		t.Fatalf("get: %d %s", rec.Code, rec.Body.String())
	}
	if rec := e.do("GET", path+"/recipe", tok); rec.Code != 200 || !strings.Contains(rec.Body.String(), `"files":[]`) {
		t.Fatalf("recipe: %d %s", rec.Code, rec.Body.String())
	}
	for _, c := range []struct{ method, path, body string }{
		{"PATCH", "", `{"name":"mine"}`},
		{"DELETE", "", ""},
		{"POST", "/recipe/edits", `{"base":0}`},
		{"PUT", "/tags/v1", `{"digest":"` + digestN(1) + `"}`},
		{"DELETE", "/tags/v1", ""},
		{"DELETE", "/versions/" + digestN(1), ""},
		{"PUT", "/tags", `{"tags":{}}`},
		{"PUT", "/source", sourceBody},
		{"POST", "/builds", ""},
	} {
		if rec := e.send(c.method, path+c.path, tok, c.body); rec.Code != 403 || !strings.Contains(rec.Body.String(), "read-only") {
			t.Fatalf("%s %s: %d %s", c.method, c.path, rec.Code, rec.Body.String())
		}
	}
	if rec := e.putRecipe(tok, org, id, recipeTar(t, dockerfile), ""); rec.Code != 403 {
		t.Fatalf("recipe put: %d", rec.Code)
	}
	defaults := "/api/accounts/" + e.orgAccount(org).String() + "/image-default"
	if rec := e.send("PUT", defaults, tok, `{"ref":"platform/standard:v1"}`); rec.Code != 422 {
		t.Fatalf("pinned platform default: %d %s", rec.Code, rec.Body.String())
	}
	if rec := e.send("PUT", defaults, tok, `{"ref":"platform/standard"}`); rec.Code != 204 {
		t.Fatalf("platform default: %d %s", rec.Code, rec.Body.String())
	}
	if rec := e.do("GET", defaults, tok); !strings.Contains(rec.Body.String(), `"configured":{"ref":"platform/standard","removed":false}`) {
		t.Fatalf("get default: %s", rec.Body.String())
	}
}

func TestImageTagsAndVersions(t *testing.T) {
	e := newEnv(t)
	fm := e.withManifests()
	_, tok := e.user("alice")
	org := e.createOrg(tok, "Acme")
	id := e.createImage(tok, org, `{"name":"base","scope":"org"}`)
	d1 := e.addVersion(id, 1)
	d2 := e.addVersion(id, 2, "latest")
	tags := e.imagePath(id) + "/tags/"
	if rec := e.send("PUT", tags+"stable", tok, `{"digest":"`+d1+`"}`); rec.Code != 204 {
		t.Fatalf("set tag: %d %s", rec.Code, rec.Body.String())
	}
	e.api.tags.wait()
	if fm.tag(imageRepo(id), "stable") != d1 || fm.tag(imageRepo(id), "latest") != d2 {
		t.Fatalf("registry tags %v", fm.tags)
	}
	for _, c := range []struct{ method, tag, body string }{
		{"PUT", "latest", `{"digest":"` + d1 + `"}`},
		{"PUT", "bad%20tag", `{"digest":"` + d1 + `"}`},
		{"DELETE", "latest", ""},
	} {
		if rec := e.send(c.method, tags+c.tag, tok, c.body); rec.Code != 422 {
			t.Fatalf("%s %s: %d %s", c.method, c.tag, rec.Code, rec.Body.String())
		}
	}
	if rec := e.send("PUT", tags+"x", tok, `{"digest":"`+digestN(9)+`"}`); rec.Code != 404 {
		t.Fatalf("unknown digest: %d", rec.Code)
	}
	l := e.listImages(tok, org)
	if len(l) != 2 || l[1].LatestDigest != d2 || l[1].SizeBytes != 2 || l[1].VersionTags["stable"] != d1 {
		t.Fatalf("list: %+v", l)
	}
	rec := e.do("GET", e.imagePath(id)+"/versions", tok)
	var vs []struct {
		Digest string
		Tags   []string
	}
	decode(t, rec, &vs)
	if len(vs) != 2 {
		t.Fatalf("versions: %s", rec.Body.String())
	}
	if rec := e.do("DELETE", tags+"stable", tok); rec.Code != 204 {
		t.Fatalf("delete tag: %d", rec.Code)
	}
	if rec := e.do("DELETE", tags+"stable", tok); rec.Code != 404 {
		t.Fatalf("delete missing tag: %d", rec.Code)
	}
}

func TestImageDefaultsIntegrity(t *testing.T) {
	e := newEnv(t)
	_, aliceTok := e.user("alice")
	bob, bobTok := e.user("bob")
	org := e.createOrg(aliceTok, "Acme")
	acc, core := e.orgAccount(org), e.newAccount(org, "core")
	e.addMember(org, bob, store.RoleMember)
	e.bindAccount(acc, bob, "member")
	e.addVersion(e.createImageIn(aliceTok, core, "coreimg"), 1, "latest")
	e.addVersion(e.createImage(aliceTok, org, `{"name":"base"}`), 2, "latest")
	defaults := func(a uuid.UUID) string { return "/api/accounts/" + a.String() + "/image-default" }
	e.bindAccount(core, bob, "viewer")
	for _, c := range []struct {
		tok  string
		acc  uuid.UUID
		ref  string
		want int
	}{
		{bobTok, core, "coreimg", 403},
		{bobTok, acc, "core/coreimg", 422},
		{bobTok, acc, "coreimg", 422},
		{bobTok, acc, "nope", 422},
		{bobTok, acc, "platform/standard:v1", 422},
		{bobTok, acc, "base", 204},
		{aliceTok, core, "coreimg", 204},
	} {
		if rec := e.send("PUT", defaults(c.acc), c.tok, `{"ref":"`+c.ref+`"}`); rec.Code != c.want {
			t.Fatalf("%s %s: %d %s", c.acc, c.ref, rec.Code, rec.Body.String())
		}
	}
	if rec := e.do("DELETE", defaults(core), bobTok); rec.Code != 403 {
		t.Fatalf("viewer clears default: %d", rec.Code)
	}
	if rec := e.do("GET", defaults(acc), bobTok); !strings.Contains(rec.Body.String(), `"source":"account-default"`) {
		t.Fatalf("default: %s", rec.Body.String())
	}
	if rec := e.do("DELETE", defaults(acc), bobTok); rec.Code != 204 {
		t.Fatalf("clear default: %d", rec.Code)
	}
	if rec := e.do("GET", defaults(acc), bobTok); !strings.Contains(rec.Body.String(), `"source":"platform"`) {
		t.Fatalf("fallback: %s", rec.Body.String())
	}
	if es := e.audit(store.ActionImageDefault); len(es) != 3 || es[0].Resource != "obs:images:"+acc.String()+":image/-" {
		t.Fatalf("audit: %+v", es)
	}
}

// A former private image is an account resource; its creator leaving keeps it, its manifests and the account default.
func TestRemoveMemberKeepsPrivateImages(t *testing.T) {
	e := newEnv(t)
	m := e.withManifests()
	_, aliceTok := e.user("alice")
	bob, bobTok := e.user("bob")
	org := e.createOrg(aliceTok, "Acme")
	acc := e.orgAccount(org)
	e.addMember(org, bob, store.RoleMember)
	e.bindAccount(acc, bob, "member")
	id := e.createImage(bobTok, org, `{"name":"tools"}`)
	d := e.addVersion(id, 1, "latest")
	if rec := e.send("PUT", "/api/accounts/"+acc.String()+"/image-default", bobTok, `{"ref":"tools"}`); rec.Code != 204 {
		t.Fatalf("default: %d %s", rec.Code, rec.Body.String())
	}
	if rec := e.do("DELETE", "/api/orgs/"+org.String()+"/members/"+bob.ID.String(), aliceTok); rec.Code != 204 {
		t.Fatalf("remove: %d %s", rec.Code, rec.Body.String())
	}
	if _, err := e.store.AccountImage(context.Background(), acc, id); err != nil {
		t.Fatalf("image deleted with its creator: %v", err)
	}
	if _, err := e.store.ImageDefault(context.Background(), acc); err != nil {
		t.Fatalf("default dropped with its setter: %v", err)
	}
	if len(m.deleted) != 0 {
		t.Fatalf("manifests %v deleted, %s kept", m.deleted, d)
	}
}

// Deleting a team keeps the images of its account; legacy team-owned rows still cascade with their manifests.
func TestDeleteTeamDeletesImageManifests(t *testing.T) {
	e := newEnv(t)
	m := e.withManifests()
	_, aliceTok := e.user("alice")
	org := e.createOrg(aliceTok, "Acme")
	team := e.createTeam(aliceTok, org, "core")
	legacy := e.createImage(aliceTok, org, `{"name":"tools","teamId":"`+team.String()+`"}`)
	e.exec("UPDATE images SET scope = 'team', team_id = $2 WHERE id = $1", legacy, team)
	d := e.addVersion(legacy, 1, "latest")
	kept := e.createImage(aliceTok, org, `{"name":"kept","teamId":"`+team.String()+`"}`)
	e.addVersion(kept, 2)
	if rec := e.do("DELETE", teamPath(org, team), aliceTok); rec.Code != 204 {
		t.Fatalf("delete team: %d %s", rec.Code, rec.Body.String())
	}
	if _, err := e.store.ImageByID(context.Background(), legacy); err != store.ErrNotFound {
		t.Fatalf("legacy team image kept: %v", err)
	}
	if _, err := e.store.ImageByID(context.Background(), kept); err != nil {
		t.Fatalf("account image deleted: %v", err)
	}
	if len(m.deleted) != 1 || m.deleted[0] != "i/"+legacy.String()+"@"+d {
		t.Fatalf("manifests: %v", m.deleted)
	}
}

func (e *env) imageByID(id uuid.UUID) store.Image {
	e.t.Helper()
	img, err := e.store.ImageByID(context.Background(), id)
	if err != nil {
		e.t.Fatal(err)
	}
	return img
}

// editOnly adds a role to user in org's default account that denies building images.
func (e *env) editOnly(_ string, org, user uuid.UUID) {
	e.t.Helper()
	e.denyIn(e.orgAccount(org), user, "images:image:build")
}

const sourceBody = `{"github":{"repo":"o/r","ref":"main","path":"img"}}`

func TestImageSourceSetAndClear(t *testing.T) {
	e := newEnv(t)
	alice, tok := e.user("alice")
	org := e.createOrg(tok, "Acme")
	id := e.createImage(tok, org, `{"name":"base","scope":"org"}`)

	rec := e.send("PUT", e.imagePath(id)+"/source", tok, sourceBody)
	var got imageJSON
	decode(t, rec, &got)
	if rec.Code != 200 || got.Source == nil || *got.Source != (imageSourceJSON{Repo: "o/r", Ref: "main", Path: "img"}) {
		t.Fatalf("set: %d %s", rec.Code, rec.Body.String())
	}
	if i := e.imageByID(id); i.AutoBy == nil || *i.AutoBy != alice.ID || i.Source != (store.ImageSource{Repo: "o/r", Ref: "main", Path: "img"}) {
		t.Fatalf("stored: %+v", i)
	}
	if es := e.audit(store.ActionImageUpdate); len(es) != 1 || es[0].Details["source"] != "o/r@main:img" {
		t.Fatalf("audit: %+v", es)
	}

	rec = e.do("DELETE", e.imagePath(id)+"/source", tok)
	got = imageJSON{}
	if decode(t, rec, &got); rec.Code != 200 || got.Source != nil || !strings.Contains(rec.Body.String(), `"source":null`) {
		t.Fatalf("clear: %d %s", rec.Code, rec.Body.String())
	}
	if es := e.audit(store.ActionImageUpdate); len(es) != 2 || es[0].Details["source"] != "" {
		t.Fatalf("audit: %+v", es)
	}
	if i := e.imageByID(id); i.Source != (store.ImageSource{}) {
		t.Fatalf("not cleared: %+v", i.Source)
	}
}

func TestImageSourceValidation(t *testing.T) {
	e := newEnv(t)
	_, tok := e.user("alice")
	org := e.createOrg(tok, "Acme")
	id := e.createImage(tok, org, `{"name":"base","scope":"org"}`)
	bad := []string{`{}`, `{"github":{"repo":""}}`, `{"github":{"repo":"o"}}`, `{"github":{"repo":"o/r/x"}}`, `{"github":{"repo":"o/.."}}`,
		`{"github":{"repo":"o/."}}`, `{"github":{"repo":"-o/r"}}`, `{"github":{"repo":"o//r"}}`, `{"github":{"repo":"o/r","path":"../x"}}`,
		`{"github":{"repo":"o/r","path":"/abs"}}`, `{"github":{"repo":"o/r","ref":"a b"}}`, `{"github":{"repo":"o/r","ref":"a..b"}}`}
	for _, body := range bad {
		if rec := e.send("PUT", e.imagePath(id)+"/source", tok, body); rec.Code != 422 {
			t.Errorf("%s: %d %s", body, rec.Code, rec.Body.String())
		}
	}
	if rec := e.send("PUT", e.imagePath(id)+"/source", tok, `{"github":{"repo":"o/r"}}`); rec.Code != 200 {
		t.Fatalf("repo only: %d %s", rec.Code, rec.Body.String())
	}
}

func TestImageSourceNeedsBuildRight(t *testing.T) {
	e := newEnv(t)
	_, tok := e.user("alice")
	bob, bobTok := e.user("bob")
	org := e.createOrg(tok, "Acme")
	e.addMember(org, bob, store.RoleAdmin)
	e.editOnly(tok, org, bob.ID)
	id := e.createImage(tok, org, `{"name":"base","scope":"org"}`)

	if rec := e.send("PUT", e.imagePath(id)+"/source", bobTok, sourceBody); rec.Code != 403 {
		t.Fatalf("put: %d", rec.Code)
	}
	e.send("PUT", e.imagePath(id)+"/source", tok, sourceBody)
	if rec := e.do("DELETE", e.imagePath(id)+"/source", bobTok); rec.Code != 403 {
		t.Fatalf("delete: %d", rec.Code)
	}
}

func TestRecipeLockedBySource(t *testing.T) {
	e := newEnv(t)
	alice, tok := e.user("alice")
	bob, bobTok := e.user("bob")
	org := e.createOrg(tok, "Acme")
	e.addMember(org, bob, store.RoleAdmin)
	id := e.createImage(tok, org, `{"name":"base","scope":"org"}`)
	if rec := e.putRecipe(tok, org, id, recipeTar(t, dockerfile), ""); rec.Code != 200 {
		t.Fatalf("recipe: %d", rec.Code)
	}
	files := []store.RecipeFile{{Path: "Dockerfile", Mode: 0o644, Content: []byte("FROM alpine\n")}}
	if _, err := e.store.AddRecipeRevision(context.Background(), store.RecipeRevision{ImageID: id, Files: files, Source: "github:o/r@" + strings.Repeat("a", 40) + ":img", CreatedBy: alice.ID}); err != nil {
		t.Fatal(err)
	}
	e.send("PUT", e.imagePath(id)+"/source", tok, sourceBody)

	locked := func(rec *httptest.ResponseRecorder, what string) {
		t.Helper()
		var body struct{ Code string }
		if decode(t, rec, &body); rec.Code != 409 || body.Code != "recipe_has_source" {
			t.Fatalf("%s: %d %s", what, rec.Code, rec.Body.String())
		}
	}
	locked(e.putRecipe(tok, org, id, recipeTar(t, dockerfile), ""), "put")
	path := e.imagePath(id) + "/recipe/edits"
	locked(e.send("POST", path, tok, `{"base":2,"put":[{"path":"x","content":"eA=="}]}`), "edit put")
	locked(e.send("POST", path, tok, `{"base":2,"delete":["Dockerfile"]}`), "edit delete")

	if rec := e.send("POST", path, bobTok, `{"base":2,"refs":[]}`); rec.Code != 200 || !strings.Contains(rec.Body.String(), `"revision":3`) {
		t.Fatalf("refs edit: %d %s", rec.Code, rec.Body.String())
	}
	rev, err := e.store.RecipeRevision(context.Background(), id, 3)
	if err != nil || len(rev.Files) != 1 || string(rev.Files[0].Content) != "FROM alpine\n" || rev.Source != "github:o/r@"+strings.Repeat("a", 40)+":img" {
		t.Fatalf("revision 3: %+v %v", rev, err)
	}
	if i := e.imageByID(id); i.AutoBy == nil || *i.AutoBy != bob.ID || i.Source.Repo != "o/r" {
		t.Fatalf("image: %+v", i)
	}
	var recipe struct{ Source string }
	if decode(t, e.do("GET", e.imagePath(id)+"/recipe", tok), &recipe); recipe.Source != rev.Source {
		t.Fatalf("recipe source: %q", recipe.Source)
	}
}

func TestRefsEditOnSourcedImageMakesEditorAutoBy(t *testing.T) {
	e := newEnv(t)
	_, tok := e.user("alice")
	bob, bobTok := e.user("bob")
	org := e.createOrg(tok, "Acme")
	e.addMember(org, bob, store.RoleAdmin)
	e.editOnly(tok, org, bob.ID)
	sourced := e.createImage(tok, org, `{"name":"sourced","scope":"org"}`)
	plain := e.createImage(tok, org, `{"name":"plain","scope":"org"}`)
	for _, id := range []uuid.UUID{sourced, plain} {
		if rec := e.putRecipe(tok, org, id, recipeTar(t, dockerfile), ""); rec.Code != 200 {
			t.Fatalf("recipe: %d", rec.Code)
		}
	}
	e.send("PUT", e.imagePath(sourced)+"/source", tok, sourceBody)

	if rec := e.send("POST", e.imagePath(sourced)+"/recipe/edits", bobTok, `{"base":1,"refs":[]}`); rec.Code != 403 {
		t.Fatalf("sourced: %d %s", rec.Code, rec.Body.String())
	}
	if rec := e.send("POST", e.imagePath(plain)+"/recipe/edits", bobTok, `{"base":1,"refs":[]}`); rec.Code != 200 {
		t.Fatalf("plain: %d %s", rec.Code, rec.Body.String())
	}
}

func TestEditAfterSourceRemovedDropsSource(t *testing.T) {
	e := newEnv(t)
	alice, tok := e.user("alice")
	org := e.createOrg(tok, "Acme")
	id := e.createImage(tok, org, `{"name":"base","scope":"org"}`)
	files := []store.RecipeFile{{Path: "Dockerfile", Mode: 0o644, Content: []byte("FROM alpine\n")}}
	if _, err := e.store.AddRecipeRevision(context.Background(), store.RecipeRevision{ImageID: id, Files: files, Source: "github:o/r@" + strings.Repeat("a", 40) + ":img", CreatedBy: alice.ID}); err != nil {
		t.Fatal(err)
	}
	if rec := e.send("POST", e.imagePath(id)+"/recipe/edits", tok, `{"base":1,"put":[{"path":"x","content":"eA=="}]}`); rec.Code != 200 {
		t.Fatalf("edit: %d %s", rec.Code, rec.Body.String())
	}
	if rev, err := e.store.RecipeRevision(context.Background(), id, 2); err != nil || rev.Source != "" {
		t.Fatalf("revision 2: %q %v", rev.Source, err)
	}
}
