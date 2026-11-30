package images

import (
	"context"
	"errors"
	"fmt"

	"github.com/google/uuid"

	"github.com/asterism-dev/observatory/internal/store"
)

const (
	SourceExplicit       = "explicit"
	SourceAccountDefault = "account-default"
	SourcePlatform       = "platform"

	// PlatformQualifier names the platform account in references; observatory/ is how references named it before accounts.
	PlatformQualifier = "platform"
	legacyQualifier   = "observatory"
	latestTag         = "latest"
)

var (
	ErrPlatformPinned  = errors.New("platform image is not pinnable")
	ErrDefaultUnusable = errors.New("the account's default image is not usable; pass an image or change the default")
)

type Resolved struct {
	Image  *store.Image
	Digest string
	Tag    string
	Source string
}

// Resolver finds the image a reference names for an account.
type Resolver struct {
	Store *store.Store
	// Account returns the account of org with that name.
	Account func(org uuid.UUID, name string) (store.Account, bool)
	// Use reports whether the caller, acting in the resolving account, may use img.
	Use func(img store.Image) bool
}

// Resolve looks a bare name up in acc, then in the platform account; other accounts only when the reference names them.
func (r Resolver) Resolve(ctx context.Context, acc store.Account, ref string) (Resolved, error) {
	if ref == "" {
		return r.accountDefault(ctx, acc)
	}
	p, err := ParseRef(ref)
	if err != nil {
		return Resolved{}, err
	}
	img, err := r.find(ctx, acc, p)
	if err != nil {
		return Resolved{}, err
	}
	if img.Platform {
		if p.Tag != "" || p.Digest != "" {
			return Resolved{}, ErrPlatformPinned
		}
		return Resolved{Source: SourcePlatform}, nil
	}
	return r.pin(ctx, Resolved{Image: &img, Tag: p.Tag, Digest: p.Digest, Source: SourceExplicit})
}

func (r Resolver) find(ctx context.Context, acc store.Account, p Ref) (store.Image, error) {
	var search []uuid.UUID
	switch p.Qualifier {
	case "":
		search = append(search, acc.ID, uuid.Nil)
	case PlatformQualifier, legacyQualifier:
		search = append(search, uuid.Nil)
	default:
		if a, ok := r.Account(acc.OrgID, p.Qualifier); ok {
			search = append(search, a.ID)
		}
	}
	for _, id := range search {
		if id == uuid.Nil {
			platform, err := r.Store.PlatformImage(ctx)
			if err != nil {
				return store.Image{}, err
			}
			id = platform.AccountID
		}
		img, err := r.Store.ImageByName(ctx, id, p.Name)
		if errors.Is(err, store.ErrNotFound) {
			continue
		} else if err != nil {
			return store.Image{}, err
		}
		// An image the caller may not use counts as missing, so names in other accounts do not leak.
		if r.Use(img) {
			return img, nil
		}
	}
	name := p.Name
	if p.Qualifier != "" {
		name = p.Qualifier + "/" + name
	}
	return store.Image{}, fmt.Errorf("image %q: %w", name, store.ErrNotFound)
}

// pin checks the digest or resolves the tag (latest when none) to one.
func (r Resolver) pin(ctx context.Context, res Resolved) (Resolved, error) {
	if res.Digest != "" {
		if _, err := r.Store.ImageVersion(ctx, res.Image.ID, res.Digest); errors.Is(err, store.ErrNotFound) {
			return Resolved{}, fmt.Errorf("digest %q: %w", res.Digest, store.ErrNotFound)
		} else if err != nil {
			return Resolved{}, err
		}
		return res, nil
	}
	if res.Tag == "" {
		res.Tag = latestTag
	}
	var err error
	if res.Digest, err = r.Store.ResolveImageTag(ctx, res.Image.ID, res.Tag); errors.Is(err, store.ErrNotFound) {
		return Resolved{}, fmt.Errorf("tag %q: %w", res.Tag, store.ErrNotFound)
	}
	return res, err
}

// accountDefault uses the platform image only without a default; a default whose version is gone or whose image is no
// longer usable from the account is ErrDefaultUnusable, so a VM never silently boots another image.
func (r Resolver) accountDefault(ctx context.Context, acc store.Account) (Resolved, error) {
	d, err := r.Store.ImageDefault(ctx, acc.ID)
	if errors.Is(err, store.ErrNotFound) {
		return Resolved{Source: SourcePlatform}, nil
	} else if err != nil {
		return Resolved{}, err
	}
	img, err := r.Store.AnyImage(ctx, d.ImageID)
	if err != nil {
		return Resolved{}, err
	}
	if !r.Use(img) {
		return Resolved{}, ErrDefaultUnusable
	}
	if img.Platform {
		return Resolved{Source: SourceAccountDefault}, nil
	}
	res, err := r.pin(ctx, Resolved{Image: &img, Tag: d.Tag, Digest: d.Digest, Source: SourceAccountDefault})
	if errors.Is(err, store.ErrNotFound) {
		return Resolved{}, ErrDefaultUnusable
	}
	return res, err
}
