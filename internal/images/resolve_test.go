package images_test

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/asterism-dev/observatory/internal/db/dbtest"
	"github.com/asterism-dev/observatory/internal/images"
	"github.com/asterism-dev/observatory/internal/store"
)

const digest = "sha256:0000000000000000000000000000000000000000000000000000000000000001"

func TestParseRef(t *testing.T) {
	ok := map[string]images.Ref{
		"tools":                {Name: "tools"},
		"tools:v1":             {Name: "tools", Tag: "v1"},
		"tools@" + digest:      {Name: "tools", Digest: digest},
		"me/tools":             {Qualifier: "me", Name: "tools"},
		"core/tools:v1":        {Qualifier: "core", Name: "tools", Tag: "v1"},
		"org/tools@" + digest:  {Qualifier: "org", Name: "tools", Digest: digest},
		"observatory/standard": {Qualifier: "observatory", Name: "standard"},
	}
	for in, want := range ok {
		if got, err := images.ParseRef(in); err != nil || got != want {
			t.Errorf("%q: %+v %v", in, got, err)
		}
	}
	for _, in := range []string{"", ":v1", "tools@sha256:abc", "tools:", "/tools", "a/b/c", "tools:v1@" + digest} {
		if _, err := images.ParseRef(in); err == nil {
			t.Errorf("%q: expected error", in)
		}
	}
}

type fixture struct {
	s       *store.Store
	org     store.Org
	user    uuid.UUID
	def, ml store.Account
	// denied names images the Use check refuses.
	denied map[uuid.UUID]bool
	r      images.Resolver
}

func newFixture(t *testing.T) *fixture {
	t.Helper()
	ctx := context.Background()
	s := store.New(dbtest.New(t))
	res, err := s.Login(ctx, store.Identity{Subject: "u", Email: "u@x.io", Name: "u"})
	if err != nil {
		t.Fatal(err)
	}
	f := &fixture{s: s, user: res.User.ID, denied: map[uuid.UUID]bool{}}
	if f.org, err = s.CreateOrg(ctx, "O", f.user); err != nil {
		t.Fatal(err)
	}
	if _, err := s.CreateAccount(ctx, f.org.ID, "ml", nil); err != nil {
		t.Fatal(err)
	}
	snap, err := s.IAMSnapshot(ctx)
	if err != nil {
		t.Fatal(err)
	}
	accounts := snap.Accounts
	for _, a := range accounts {
		switch {
		case a.OrgID == f.org.ID && a.Name == "default":
			f.def = a
		case a.OrgID == f.org.ID && a.Name == "ml":
			f.ml = a
		}
	}
	f.r = images.Resolver{Store: s,
		Account: func(org uuid.UUID, name string) (store.Account, bool) {
			for _, a := range accounts {
				if a.OrgID == org && a.Name == name && !a.Platform {
					return a, true
				}
			}
			return store.Account{}, false
		},
		Use: func(img store.Image) bool { return !f.denied[img.ID] }}
	return f
}

func (f *fixture) image(t *testing.T, acc store.Account, name string) store.Image {
	t.Helper()
	img, err := f.s.CreateImage(context.Background(), store.Image{OrgID: f.org.ID, AccountID: acc.ID, Name: name, CreatedBy: f.user})
	if err != nil {
		t.Fatal(err)
	}
	return img
}

func (f *fixture) setDefault(t *testing.T, acc store.Account, img store.Image, tag string) {
	t.Helper()
	if err := f.s.SetImageDefault(context.Background(), store.ImageDefault{OrgID: f.org.ID, AccountID: acc.ID, ImageID: img.ID, Tag: tag}); err != nil {
		t.Fatal(err)
	}
}

func (f *fixture) tag(t *testing.T, img store.Image, tag string) {
	t.Helper()
	if err := f.s.AddImageVersion(context.Background(), store.ImageVersion{ImageID: img.ID, Digest: digest, Source: store.VersionFromPush}); err != nil {
		t.Fatal(err)
	}
	if err := f.s.SetImageTag(context.Background(), img.ID, tag, digest); err != nil {
		t.Fatal(err)
	}
}

func TestResolveBareNameInAccountFirst(t *testing.T) {
	f := newFixture(t)
	own := f.image(t, f.def, "tools")
	other := f.image(t, f.ml, "tools")
	f.tag(t, own, "latest")
	f.tag(t, other, "latest")
	ctx := context.Background()
	got, err := f.r.Resolve(ctx, f.def, "tools")
	if err != nil || got.Image.ID != own.ID || got.Digest != digest || got.Source != images.SourceExplicit {
		t.Fatalf("bare: %+v %v", got, err)
	}
	got, err = f.r.Resolve(ctx, f.def, "ml/tools:latest")
	if err != nil || got.Image.ID != other.ID {
		t.Fatalf("qualified: %+v %v", got, err)
	}
	only := f.image(t, f.ml, "only")
	f.tag(t, only, "latest")
	if _, err := f.r.Resolve(ctx, f.def, "only"); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("bare name of another account: %v", err)
	}
}

func TestResolveTags(t *testing.T) {
	f := newFixture(t)
	img := f.image(t, f.def, "tools")
	ctx := context.Background()
	if _, err := f.r.Resolve(ctx, f.def, "tools:v9"); err == nil || !strings.Contains(err.Error(), `tag "v9": not found`) {
		t.Fatalf("missing tag: %v", err)
	}
	if _, err := f.r.Resolve(ctx, f.def, "tools@"+digest); err == nil || !strings.Contains(err.Error(), "not found") {
		t.Fatalf("unknown digest: %v", err)
	}
	f.tag(t, img, "latest")
	got, err := f.r.Resolve(ctx, f.def, "tools@"+digest)
	if err != nil || got.Digest != digest || got.Image.ID != img.ID {
		t.Fatalf("digest: %+v %v", got, err)
	}
}

func TestResolveAccountDefault(t *testing.T) {
	f := newFixture(t)
	mine, theirs := f.image(t, f.def, "mine"), f.image(t, f.ml, "theirs")
	f.tag(t, mine, "latest")
	f.tag(t, theirs, "latest")
	f.setDefault(t, f.ml, theirs, "latest")
	ctx := context.Background()
	if got, err := f.r.Resolve(ctx, f.def, ""); err != nil || got.Source != images.SourcePlatform || got.Image != nil {
		t.Fatalf("no default: %+v %v", got, err)
	}
	f.setDefault(t, f.def, mine, "latest")
	got, err := f.r.Resolve(ctx, f.def, "")
	if err != nil || got.Source != images.SourceAccountDefault || got.Image.ID != mine.ID || got.Digest != digest {
		t.Fatalf("default: %+v %v", got, err)
	}
	f.denied[mine.ID] = true
	if got, err := f.r.Resolve(ctx, f.def, ""); err != nil || got.Source != images.SourcePlatform || got.Image != nil {
		t.Fatalf("default without the use right: %+v %v", got, err)
	}
	if got, err := f.r.Resolve(ctx, f.ml, ""); err != nil || got.Image.ID != theirs.ID {
		t.Fatalf("ml default: %+v %v", got, err)
	}
}

func TestResolvePlatform(t *testing.T) {
	f := newFixture(t)
	ctx := context.Background()
	for _, ref := range []string{"", "platform/standard", "observatory/standard", "standard"} {
		got, err := f.r.Resolve(ctx, f.def, ref)
		if err != nil || got.Image != nil || got.Digest != "" || got.Source != images.SourcePlatform {
			t.Fatalf("%q: %+v %v", ref, got, err)
		}
	}
	for _, ref := range []string{"platform/standard:v2", "standard@" + digest} {
		if _, err := f.r.Resolve(ctx, f.def, ref); !errors.Is(err, images.ErrPlatformPinned) {
			t.Fatalf("%q: %v", ref, err)
		}
	}
	platform, err := f.s.PlatformImage(ctx)
	if err != nil {
		t.Fatal(err)
	}
	f.setDefault(t, f.def, platform, "")
	if got, err := f.r.Resolve(ctx, f.def, ""); err != nil || got.Image != nil || got.Source != images.SourceAccountDefault {
		t.Fatalf("platform default: %+v %v", got, err)
	}
}

func TestResolveBrokenDefaultFallsBack(t *testing.T) {
	f := newFixture(t)
	img := f.image(t, f.def, "all")
	f.tag(t, img, "latest")
	f.setDefault(t, f.def, img, "")
	ctx := context.Background()
	got, err := f.r.Resolve(ctx, f.def, "")
	if err != nil || got.Source != images.SourceAccountDefault || got.Digest != digest || got.Tag != "latest" {
		t.Fatalf("empty tag: %+v %v", got, err)
	}
	f.setDefault(t, f.def, img, "v1")
	if got, err := f.r.Resolve(ctx, f.def, ""); err != nil || got.Source != images.SourcePlatform {
		t.Fatalf("missing tag: %+v %v", got, err)
	}
}

func TestResolveNoUseRight(t *testing.T) {
	f := newFixture(t)
	own, other := f.image(t, f.def, "secret"), f.image(t, f.ml, "internal")
	f.tag(t, own, "latest")
	f.tag(t, other, "latest")
	f.denied[own.ID], f.denied[other.ID] = true, true
	for _, ref := range []string{"secret", "default/secret", "secret:latest", "ml/internal", "nope/internal"} {
		if _, err := f.r.Resolve(context.Background(), f.def, ref); !errors.Is(err, store.ErrNotFound) {
			t.Fatalf("%q: %v", ref, err)
		}
	}
}
