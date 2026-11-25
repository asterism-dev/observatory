package store_test

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/asterism-dev/observatory/internal/db/dbtest"
	"github.com/asterism-dev/observatory/internal/store"
)

func newImageEnv(t *testing.T) (*store.Store, store.Org, uuid.UUID, store.Team) {
	t.Helper()
	s, u, org, team := newEnvStore(t)
	return s, org, u.User.ID, team
}

func newImage(t *testing.T, s *store.Store, org store.Org, user uuid.UUID, name string) store.Image {
	t.Helper()
	img, err := s.CreateImage(context.Background(), store.Image{OrgID: org.ID, AccountID: defaultAccount(t, s, org.ID), Name: name, CreatedBy: user})
	if err != nil {
		t.Fatal(err)
	}
	return img
}

func TestImageNameUniquePerAccount(t *testing.T) {
	ctx := context.Background()
	pool := dbtest.New(t)
	s := store.New(pool).WithMasterKey(testKey(1))
	a := login(t, s, "a").User.ID
	org := mustCreateOrg(t, s, "I", a)
	team, err := s.CreateTeam(ctx, org.ID, "core")
	if err != nil {
		t.Fatal(err)
	}
	def := defaultAccount(t, s, org.ID)
	var core uuid.UUID
	if err := pool.QueryRow(ctx, "SELECT id FROM accounts WHERE team_id = $1", team.ID).Scan(&core); err != nil {
		t.Fatal(err)
	}
	for _, acc := range []uuid.UUID{def, core} {
		if _, err := s.CreateImage(ctx, store.Image{OrgID: org.ID, AccountID: acc, Name: "tools", Tags: map[string]string{"k": "v"}, CreatedBy: a}); err != nil {
			t.Fatalf("%s: %v", acc, err)
		}
	}
	if _, err := s.CreateImage(ctx, store.Image{OrgID: org.ID, AccountID: def, Name: "tools", CreatedBy: a}); !errors.Is(err, store.ErrImageExists) {
		t.Fatalf("duplicate: %v", err)
	}
	if _, err := s.CreateImage(ctx, store.Image{OrgID: org.ID, Name: "x", CreatedBy: a}); !errors.Is(err, store.ErrNoAccount) {
		t.Fatalf("without account: %v", err)
	}
	got, err := s.ImageByName(ctx, core, "tools")
	if err != nil || got.AccountID != core || got.Tags["k"] != "v" || got.CreatedBy != a {
		t.Fatalf("by name: %+v %v", got, err)
	}
	if imgs, _ := s.AccountImages(ctx, core); len(imgs) != 1 || imgs[0].ID != got.ID {
		t.Fatalf("account list: %+v", imgs)
	}
	if _, err := s.AccountImage(ctx, def, got.ID); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("image of another account: %v", err)
	}
	other, _ := s.CreateImage(ctx, store.Image{OrgID: org.ID, AccountID: core, Name: "other", CreatedBy: a})
	other.Name = "tools"
	if _, err := s.UpdateImage(ctx, other); !errors.Is(err, store.ErrImageExists) {
		t.Fatalf("rename onto taken name: %v", err)
	}
	if tagged, err := s.SetImageTags(ctx, core, got.ID, map[string]string{"env": "prod"}); err != nil || len(tagged.Tags) != 1 || tagged.Tags["env"] != "prod" {
		t.Fatalf("tags: %+v %v", tagged, err)
	}
	if _, err := s.SetImageTags(ctx, def, got.ID, map[string]string{}); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("tags through another account: %v", err)
	}
}

func TestRecipeRevisionsIncrement(t *testing.T) {
	ctx := context.Background()
	s, org, user, _ := newImageEnv(t)
	img := newImage(t, s, org, user, "r")
	if img.RecipeRevision != nil {
		t.Fatalf("fresh image has revision %v", *img.RecipeRevision)
	}
	refs := []store.RecipeRef{{Kind: "secret", Name: "TOKEN"}}
	for want := 1; want <= 2; want++ {
		n, err := s.AddRecipeRevision(ctx, store.RecipeRevision{ImageID: img.ID, CreatedBy: user, Refs: refs,
			Files: []store.RecipeFile{{Path: "Dockerfile", Mode: 0o644, Content: []byte(fmt.Sprintf("FROM x # %d", want))}, {Path: "bin/run.sh", Mode: 0o755, Content: []byte{0, 1}}}})
		if err != nil || n != want {
			t.Fatalf("revision %d: got %d, %v", want, n, err)
		}
	}
	cur, _ := s.Image(ctx, org.ID, img.ID)
	if cur.RecipeRevision == nil || *cur.RecipeRevision != 2 {
		t.Fatalf("current: %v", cur.RecipeRevision)
	}
	rev, err := s.RecipeRevision(ctx, img.ID, 1)
	if err != nil || len(rev.Files) != 2 || rev.Files[0].Path != "Dockerfile" || string(rev.Files[0].Content) != "FROM x # 1" ||
		rev.Files[1].Mode != 0o755 || len(rev.Refs) != 1 || rev.Refs[0].Name != "TOKEN" {
		t.Fatalf("revision 1: %+v %v", rev, err)
	}
	if _, err := s.RecipeRevision(ctx, img.ID, 3); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("missing revision: %v", err)
	}
	if _, err := s.AddRecipeRevision(ctx, store.RecipeRevision{ImageID: uuid.New(), CreatedBy: user}); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("unknown image: %v", err)
	}
}

func TestOneBuildPerImage(t *testing.T) {
	ctx := context.Background()
	s, org, user, _ := newImageEnv(t)
	img := newImage(t, s, org, user, "b")
	other := newImage(t, s, org, user, "b2")
	b, err := s.CreateImageBuild(ctx, store.ImageBuild{ImageID: img.ID, Revision: 1, StartedBy: user})
	if err != nil || b.State != store.BuildQueued {
		t.Fatalf("create: %+v %v", b, err)
	}
	if _, err := s.CreateImageBuild(ctx, store.ImageBuild{ImageID: img.ID, Revision: 1, StartedBy: user}); !errors.Is(err, store.ErrBuildRunning) {
		t.Fatalf("second: %v", err)
	}
	if _, err := s.CreateImageBuild(ctx, store.ImageBuild{ImageID: other.ID, Revision: 1, StartedBy: user}); err != nil {
		t.Fatalf("other image: %v", err)
	}
	b.State = store.BuildFailed
	b.Error = "boom"
	if err := s.UpdateImageBuild(ctx, b); err != nil {
		t.Fatal(err)
	}
	if _, err := s.CreateImageBuild(ctx, store.ImageBuild{ImageID: img.ID, Revision: 2, StartedBy: user}); err != nil {
		t.Fatalf("after finish: %v", err)
	}
	bs, err := s.ImageBuilds(ctx, img.ID)
	if err != nil || len(bs) != 2 || bs[1].Error != "boom" {
		t.Fatalf("builds: %+v %v", bs, err)
	}
}

func TestDeleteVersionDropsTags(t *testing.T) {
	ctx := context.Background()
	s, org, user, _ := newImageEnv(t)
	img := newImage(t, s, org, user, "v")
	for _, d := range []string{"sha256:a", "sha256:b"} {
		for range 2 {
			if err := s.AddImageVersion(ctx, store.ImageVersion{ImageID: img.ID, Digest: d, Source: store.VersionFromPush, SizeBytes: 5, CreatedBy: &user}); err != nil {
				t.Fatal(err)
			}
		}
	}
	if vs, _ := s.ImageVersions(ctx, img.ID); len(vs) != 2 {
		t.Fatalf("idempotent add: %d versions", len(vs))
	}
	for tag, d := range map[string]string{"latest": "sha256:a", "stable": "sha256:a", "next": "sha256:b"} {
		if err := s.SetImageTag(ctx, img.ID, tag, d); err != nil {
			t.Fatal(err)
		}
	}
	if err := s.SetImageTag(ctx, img.ID, "ghost", "sha256:zzz"); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("tag unknown digest: %v", err)
	}
	if err := s.SetImageTag(ctx, img.ID, "latest", "sha256:b"); err != nil {
		t.Fatal(err)
	}
	if d, err := s.ResolveImageTag(ctx, img.ID, "latest"); err != nil || d != "sha256:b" {
		t.Fatalf("moved tag: %q %v", d, err)
	}
	if err := s.DeleteImageVersion(ctx, img.ID, "sha256:b"); err != nil {
		t.Fatal(err)
	}
	tags, _ := s.ImageTags(ctx, img.ID)
	if len(tags) != 1 || tags["stable"] != "sha256:a" {
		t.Fatalf("tags after delete: %v", tags)
	}
	if _, err := s.ResolveImageTag(ctx, img.ID, "next"); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("resolve dropped tag: %v", err)
	}
	if err := s.DeleteImageVersion(ctx, img.ID, "sha256:b"); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("delete twice: %v", err)
	}
	if err := s.DeleteImageVersions(ctx, img.ID); err != nil {
		t.Fatal(err)
	}
	if tags, _ := s.ImageTags(ctx, img.ID); len(tags) != 0 {
		t.Fatalf("tags after delete all: %v", tags)
	}
}

func TestBuildLogTruncation(t *testing.T) {
	ctx := context.Background()
	s, org, user, _ := newImageEnv(t)
	img := newImage(t, s, org, user, "l")
	b, err := s.CreateImageBuild(ctx, store.ImageBuild{ImageID: img.ID, Revision: 1, StartedBy: user})
	if err != nil {
		t.Fatal(err)
	}
	var all bytes.Buffer
	for i := 0; all.Len() < 12<<20; i++ {
		fmt.Fprintf(&all, "line %07d %s\n", i, strings.Repeat("x", 100))
	}
	raw := all.Bytes()
	for off := 0; off < len(raw); off += 1 << 20 {
		if _, err := s.AppendBuildLog(ctx, b.ID, raw[off:min(off+1<<20, len(raw))]); err != nil {
			t.Fatal(err)
		}
	}
	live, err := s.BuildLog(ctx, b.ID)
	if err != nil || !bytes.Equal(live, raw) {
		t.Fatalf("live log differs: %d vs %d bytes, %v", len(live), len(raw), err)
	}
	if err := s.FinishBuildLog(ctx, b.ID); err != nil {
		t.Fatal(err)
	}
	got, err := s.BuildLog(ctx, b.ID)
	if err != nil {
		t.Fatal(err)
	}
	const keep = 5 << 20
	if !bytes.HasPrefix(got, raw[:keep]) || !bytes.HasSuffix(got, raw[len(raw)-keep:]) || !bytes.Contains(got, []byte("\n--- log truncated ---\n")) {
		t.Fatalf("truncated log malformed: %d bytes", len(got))
	}
	if len(got) > 2*keep+64 {
		t.Fatalf("truncated log too long: %d", len(got))
	}

	small, _ := s.CreateImageBuild(ctx, store.ImageBuild{ImageID: newImage(t, s, org, user, "l2").ID, Revision: 1, StartedBy: user})
	_, _ = s.AppendBuildLog(ctx, small.ID, []byte("hello\n"))
	if err := s.FinishBuildLog(ctx, small.ID); err != nil {
		t.Fatal(err)
	}
	if got, _ := s.BuildLog(ctx, small.ID); string(got) != "hello\n" {
		t.Fatalf("small log: %q", got)
	}
}

func TestBuildLogLiveCap(t *testing.T) {
	ctx := context.Background()
	s, org, user, _ := newImageEnv(t)
	img := newImage(t, s, org, user, "cap")
	b, err := s.CreateImageBuild(ctx, store.ImageBuild{ImageID: img.ID, Revision: 1, StartedBy: user})
	if err != nil {
		t.Fatal(err)
	}
	chunk := bytes.Repeat([]byte("x"), 8<<20)
	for range store.BuildLogLiveCap/len(chunk) - 1 {
		if _, err := s.AppendBuildLog(ctx, b.ID, chunk); err != nil {
			t.Fatal(err)
		}
	}
	if n, err := s.AppendBuildLog(ctx, b.ID, append(chunk[:len(chunk)-3:len(chunk)-3], "abcdef"...)); err != nil || n != len(chunk) {
		t.Fatalf("crossing append accepted %d, %v", n, err)
	}
	for _, more := range []string{"over\n", "dropped\n"} {
		if n, err := s.AppendBuildLog(ctx, b.ID, []byte(more)); err != nil || n != 0 {
			t.Fatalf("append past the cap: %d, %v", n, err)
		}
	}
	got, err := s.BuildLog(ctx, b.ID)
	if err != nil {
		t.Fatal(err)
	}
	marker := "\n--- log limit reached, further output dropped ---\n"
	if len(got) != store.BuildLogLiveCap+len(marker) || !strings.HasSuffix(string(got), marker) {
		t.Fatalf("capped log: %d bytes, ends %q", len(got), got[max(0, len(got)-80):])
	}
}

func TestImageDefaultPerAccount(t *testing.T) {
	ctx := context.Background()
	s, org, user, _ := newImageEnv(t)
	acc := defaultAccount(t, s, org.ID)
	img := newImage(t, s, org, user, "d")
	keep := newImage(t, s, org, user, "keep")
	if _, err := s.ImageDefault(ctx, acc); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("no default yet: %v", err)
	}
	for _, d := range []store.ImageDefault{{OrgID: org.ID, AccountID: acc, ImageID: keep.ID, Tag: "v1"}, {OrgID: org.ID, AccountID: acc, ImageID: img.ID, Digest: "sha256:a"}} {
		if err := s.SetImageDefault(ctx, d); err != nil {
			t.Fatal(err)
		}
	}
	if d, err := s.ImageDefault(ctx, acc); err != nil || d.ImageID != img.ID || d.Digest != "sha256:a" || d.Tag != "" {
		t.Fatalf("after upsert: %+v %v", d, err)
	}
	if err := s.DeleteImage(ctx, acc, img.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := s.ImageDefault(ctx, acc); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("default of a deleted image: %v", err)
	}
	if err := s.SetImageDefault(ctx, store.ImageDefault{OrgID: org.ID, AccountID: acc, ImageID: keep.ID}); err != nil {
		t.Fatal(err)
	}
	if err := s.ClearImageDefault(ctx, acc); err != nil {
		t.Fatal(err)
	}
	if _, err := s.ImageDefault(ctx, acc); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("after clear: %v", err)
	}
	if err := s.DeleteImage(ctx, acc, img.ID); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("delete twice: %v", err)
	}
}

func TestOrgImageUsageCountsSharedLayersOnce(t *testing.T) {
	ctx := context.Background()
	pool := dbtest.New(t)
	s := store.New(pool).WithMasterKey(testKey(1))
	u := login(t, s, "usage").User.ID
	org := mustCreateOrg(t, s, "U", u)
	other := mustCreateOrg(t, s, "U2", u)
	a := newImage(t, s, org, u, "a")
	b := newImage(t, s, org, u, "b")
	foreign := newImage(t, s, other, u, "f")
	for _, v := range []struct {
		img    store.Image
		digest string
	}{{a, "sha256:v1"}, {a, "sha256:v2"}, {b, "sha256:v3"}, {foreign, "sha256:v4"}} {
		if err := s.AddImageVersion(ctx, store.ImageVersion{ImageID: v.img.ID, Digest: v.digest, Source: store.VersionFromPush}); err != nil {
			t.Fatal(err)
		}
		execSQL(t, pool, `INSERT INTO image_version_layers (image_id, version_digest, digest, size) VALUES ($1, $2, 'sha256:base', 100), ($1, $2, $3, 10)`,
			v.img.ID, v.digest, "sha256:own-"+v.digest)
	}
	got, err := s.OrgImageUsage(ctx, org.ID)
	if err != nil || got != 100+3*10 {
		t.Fatalf("usage: %d %v", got, err)
	}
	if got, _ := s.OrgImageUsage(ctx, uuid.New()); got != 0 {
		t.Fatalf("empty org: %d", got)
	}
}

func TestLimitsImageStorage(t *testing.T) {
	ctx := context.Background()
	s, org, user, team := newImageEnv(t)
	snap, err := s.AccountSnapshot(ctx)
	if err != nil {
		t.Fatal(err)
	}
	teamAcc, _ := snap.OfTeam(team.ID)
	teamScope := store.AccountScope(teamAcc)
	if err := s.SetLimits(ctx, org.ID, "org", store.Limits{ImageStorageGB: ip(10)}); err != nil {
		t.Fatal(err)
	}
	if err := s.SetLimits(ctx, org.ID, teamScope, store.Limits{ImageStorageGB: ip(11)}); !errors.Is(err, store.ErrLimitExceedsOrg) {
		t.Fatalf("team above org: %v", err)
	}
	if err := s.SetLimits(ctx, org.ID, teamScope, store.Limits{ImageStorageGB: ip(4)}); err != nil {
		t.Fatal(err)
	}
	if err := s.SetLimits(ctx, org.ID, "org", store.Limits{ImageStorageGB: ip(3)}); !errors.Is(err, store.ErrLimitExceedsOrg) {
		t.Fatalf("org below team: %v", err)
	}
	ls, err := s.Limits(ctx, org.ID)
	if err != nil || *ls["org"].ImageStorageGB != 10 || *ls[teamScope].ImageStorageGB != 4 || ls["org"].VCPU != nil {
		t.Fatalf("limits: %+v %v", ls, err)
	}
	_ = user
}

func TestImageStorageUsePerOrgAndAccount(t *testing.T) {
	ctx := context.Background()
	pool := dbtest.New(t)
	s := store.New(pool).WithMasterKey(testKey(1))
	u := login(t, s, "usage").User.ID
	org := mustCreateOrg(t, s, "U", u)
	def := defaultAccount(t, s, org.ID)
	var ml uuid.UUID
	if err := pool.QueryRow(ctx, `INSERT INTO accounts (org_id, name) VALUES ($1, 'ml') RETURNING id`, org.ID).Scan(&ml); err != nil {
		t.Fatal(err)
	}
	for i, acc := range []uuid.UUID{def, ml} {
		img, err := s.CreateImage(ctx, store.Image{OrgID: org.ID, AccountID: acc, Name: "i", CreatedBy: u})
		if err != nil {
			t.Fatal(err)
		}
		if err := s.AddImageVersion(ctx, store.ImageVersion{ImageID: img.ID, Digest: "sha256:v", Source: store.VersionFromPush,
			Layers: []store.ImageLayer{{Digest: fmt.Sprint("sha256:l", i), Size: 10}}}); err != nil {
			t.Fatal(err)
		}
	}
	if uses, err := s.ImageStorageUse(ctx, ml); err != nil || len(uses) != 0 {
		t.Fatalf("without limits: %+v %v", uses, err)
	}
	if err := s.SetLimits(ctx, org.ID, "org", store.Limits{ImageStorageGB: ip(5)}); err != nil {
		t.Fatal(err)
	}
	if err := s.SetLimits(ctx, org.ID, store.AccountScope(ml), store.Limits{ImageStorageGB: ip(1)}); err != nil {
		t.Fatal(err)
	}
	uses, err := s.ImageStorageUse(ctx, ml, store.ImageLayer{Digest: "sha256:new", Size: 5})
	if err != nil || len(uses) != 2 || uses[0] != (store.ImageStorage{Scope: "org", LimitGB: 5, Used: 25}) ||
		uses[1] != (store.ImageStorage{Scope: store.AccountScope(ml), LimitGB: 1, Used: 15}) {
		t.Fatalf("uses: %+v %v", uses, err)
	}
	if uses, err := s.ImageStorageUse(ctx, def); err != nil || len(uses) != 1 || uses[0].Used != 20 {
		t.Fatalf("default account: %+v %v", uses, err)
	}
}

func TestBuildLogFinishOnce(t *testing.T) {
	ctx := context.Background()
	s, org, user, _ := newImageEnv(t)
	b, err := s.CreateImageBuild(ctx, store.ImageBuild{ImageID: newImage(t, s, org, user, "f").ID, Revision: 1, StartedBy: user})
	if err != nil {
		t.Fatal(err)
	}
	_, _ = s.AppendBuildLog(ctx, b.ID, []byte("hello\n"))
	for range 2 {
		if err := s.FinishBuildLog(ctx, b.ID); err != nil {
			t.Fatal(err)
		}
	}
	if got, _ := s.BuildLog(ctx, b.ID); string(got) != "hello\n" {
		t.Fatalf("log after double finish: %q", got)
	}
	if _, err := s.AppendBuildLog(ctx, b.ID, []byte("late\n")); !errors.Is(err, store.ErrBuildLogFinished) {
		t.Fatalf("append after finish: %v", err)
	}
	if got, _ := s.BuildLog(ctx, b.ID); string(got) != "hello\n" {
		t.Fatalf("log after late append: %q", got)
	}
	if err := s.FinishBuildLog(ctx, uuid.New()); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("finish unknown: %v", err)
	}
	if _, err := s.AppendBuildLog(ctx, uuid.New(), []byte("x")); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("append unknown: %v", err)
	}
}

func TestImageSourceRoundTrip(t *testing.T) {
	ctx := context.Background()
	s, org, user, _ := newImageEnv(t)
	img := newImage(t, s, org, user, "src")
	want := store.ImageSource{Repo: "o/r", Ref: "main", Path: "img"}
	if err := s.SetImageSource(ctx, img.ID, want, user); err != nil {
		t.Fatal(err)
	}
	got, _ := s.Image(ctx, org.ID, img.ID)
	if got.Source != want || got.AutoBy == nil || *got.AutoBy != user || got.AutoError != "" {
		t.Fatalf("got %+v", got)
	}
	if err := s.SetImageSource(ctx, img.ID, store.ImageSource{}, user); err != nil {
		t.Fatal(err)
	}
	got, _ = s.Image(ctx, org.ID, img.ID)
	if got.Source != (store.ImageSource{}) {
		t.Fatalf("not cleared: %+v", got.Source)
	}
}

func TestSetImageSourceDropsForeignApproval(t *testing.T) {
	ctx := context.Background()
	s, org, a, _ := newImageEnv(t)
	b := login(t, s, "other").User.ID
	img := newImage(t, s, org, a, "appr")
	if _, err := s.AddRecipeRevision(ctx, store.RecipeRevision{ImageID: img.ID, CreatedBy: a}); err != nil {
		t.Fatal(err)
	}
	if err := s.ApproveImageRevision(ctx, img.ID, 1, a); err != nil {
		t.Fatal(err)
	}
	src := store.ImageSource{Repo: "o/r", Ref: "main"}
	if err := s.SetImageSource(ctx, img.ID, src, a); err != nil {
		t.Fatal(err)
	}
	got, _ := s.Image(ctx, org.ID, img.ID)
	if got.AutoRevision == nil || got.AutoApprovedAt == nil {
		t.Fatalf("same user lost approval: %+v", got)
	}
	if err := s.SetImageSource(ctx, img.ID, src, b); err != nil {
		t.Fatal(err)
	}
	got, _ = s.Image(ctx, org.ID, img.ID)
	if got.AutoRevision != nil || got.AutoApprovedAt != nil || got.AutoBy == nil || *got.AutoBy != b {
		t.Fatalf("foreign approval kept: %+v", got)
	}
}

func TestRecipeRevisionSource(t *testing.T) {
	ctx := context.Background()
	s, org, user, _ := newImageEnv(t)
	img := newImage(t, s, org, user, "revsrc")
	if _, err := s.AddRecipeRevision(ctx, store.RecipeRevision{ImageID: img.ID, CreatedBy: user}); err != nil {
		t.Fatal(err)
	}
	if _, err := s.AddRecipeRevision(ctx, store.RecipeRevision{ImageID: img.ID, CreatedBy: user, Source: "github:o/r@abc:img"}); err != nil {
		t.Fatal(err)
	}
	r1, _ := s.RecipeRevision(ctx, img.ID, 1)
	r2, _ := s.RecipeRevision(ctx, img.ID, 2)
	if r1.Source != "" || r2.Source != "github:o/r@abc:img" {
		t.Fatalf("sources %q %q", r1.Source, r2.Source)
	}
}

func TestAutoImagesIncludesSourcedWithoutRevision(t *testing.T) {
	ctx := context.Background()
	s, org, user, _ := newImageEnv(t)
	img := newImage(t, s, org, user, "auto")
	if err := s.SetImageAuto(ctx, img.ID, store.AutoDaily, false, user); err != nil {
		t.Fatal(err)
	}
	has := func() bool {
		imgs, err := s.AutoImages(ctx)
		if err != nil {
			t.Fatal(err)
		}
		for _, i := range imgs {
			if i.ID == img.ID {
				return true
			}
		}
		return false
	}
	if has() {
		t.Fatal("unsourced image without revision listed")
	}
	if err := s.SetImageSource(ctx, img.ID, store.ImageSource{Repo: "o/r", Ref: "main"}, user); err != nil {
		t.Fatal(err)
	}
	if !has() {
		t.Fatal("sourced image without revision not listed")
	}
}
