package api

import (
	"archive/tar"
	"cmp"
	"compress/gzip"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"path"
	"regexp"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/google/uuid"

	"github.com/asterism-dev/observatory/internal/auth"
	"github.com/asterism-dev/observatory/internal/images"
	"github.com/asterism-dev/observatory/internal/integrations"
	"github.com/asterism-dev/observatory/internal/policy"
	"github.com/asterism-dev/observatory/internal/store"
)

// ManifestDeleter removes a manifest from the registry; without one, deleting versions only drops their rows.
type ManifestDeleter interface {
	DeleteManifest(ctx context.Context, repo, digest string) error
}

const (
	maxRecipeBytes = 50 << 20
	maxRecipeFiles = 1000
	maxRecipeText  = 1 << 20
	platformRef    = "platform/standard"
	latestTag      = "latest"
)

var tagPattern = regexp.MustCompile(`^[A-Za-z0-9_][A-Za-z0-9_.-]{0,127}$`)

// httpError aborts a commit with a status and message of its own.
type httpError struct {
	status int
	msg    string
}

func (e httpError) Error() string { return e.msg }

// codedError adds a machine-readable code clients act on without matching the message.
type codedError struct {
	httpError
	code string
}

const (
	codeWidenDeletesVersions = "widen_deletes_versions"
	codeRecipeChanged        = "recipe_changed"
	codeRecipeHasSource      = "recipe_has_source"
)

var errRecipeChanged = httpError{http.StatusConflict, "the recipe changed since your base revision, reload it"}

var errRecipeHasSource = codedError{httpError{http.StatusConflict, "the recipe files come from GitHub; change them there"}, codeRecipeHasSource}

func imageRepo(id uuid.UUID) string { return "i/" + id.String() }

func imageID(img store.Image) policy.ID {
	return policy.NewID("images", img.AccountID, "image", img.ID.String())
}

func imageContext(img store.Image) policy.Context { return resourceContext(img.Tags, img.CreatedBy) }

func imageAudit(r *http.Request, action string, img store.Image) store.AuditEntry {
	e := auditEntry(r, &img.OrgID, action, imageID(img).String(), store.ResultAllowed)
	e.Details = map[string]any{"imageId": img.ID, "name": img.Name, "accountId": img.AccountID}
	return e
}

func validDescription(s string) bool {
	return utf8.RuneCountInString(s) <= 1000 && store.SanitizeText(s) == s
}

// loadImage loads {id} of the path account, or the platform image, which every account lists; anything else is 404.
func (h *api) loadImage(w http.ResponseWriter, r *http.Request) (store.Account, store.Image, bool) {
	acc, ok := h.accountFromPath(w, r)
	if !ok {
		return acc, store.Image{}, false
	}
	id, ok := pathID(w, r, "id")
	if !ok {
		return acc, store.Image{}, false
	}
	img, err := h.store.AnyImage(r.Context(), id)
	if errors.Is(err, store.ErrNotFound) || err == nil && img.AccountID != acc.ID && !img.Platform {
		writeError(w, http.StatusNotFound, "not found")
		return acc, store.Image{}, false
	} else if err != nil {
		serverError(w, "image", err)
		return acc, store.Image{}, false
	}
	return acc, img, true
}

// imageFromPath is loadImage with action checked; the platform image only allows reads.
func (h *api) imageFromPath(w http.ResponseWriter, r *http.Request, action string) (store.Account, store.Image, bool) {
	acc, img, ok := h.loadImage(w, r)
	if !ok {
		return acc, img, false
	}
	if img.Platform && action != "images:image:read" {
		writeError(w, http.StatusForbidden, "the platform image is read-only")
		return acc, img, false
	}
	return acc, img, h.authorize(w, r, acc.ID, action, imageID(img), imageContext(img))
}

// imageRef is the qualified reference users type for img, with tag or digest when given.
func (h *api) imageRef(img store.Image, tag, digest string) string {
	acc, _ := h.iam.Account(img.AccountID)
	ref := acc.Name + "/" + img.Name
	if digest != "" {
		return ref + "@" + digest
	}
	if tag != "" {
		return ref + ":" + tag
	}
	return ref
}

type imageJSON struct {
	ID             uuid.UUID         `json:"id"`
	AccountID      uuid.UUID         `json:"accountId"`
	Name           string            `json:"name"`
	Description    string            `json:"description"`
	Ref            string            `json:"ref"`
	Repository     string            `json:"repository,omitempty"`
	Tags           map[string]string `json:"tags"`
	Platform       bool              `json:"platform"`
	RecipeRevision *int              `json:"recipeRevision"`
	VersionTags    map[string]string `json:"versionTags"`
	LatestDigest   string            `json:"latestDigest"`
	SizeBytes      int64             `json:"sizeBytes"`
	LastBuildState string            `json:"lastBuildState"`
	PushError      string            `json:"pushError"`
	CreatedBy      uuid.UUID         `json:"createdBy"`
	CreatedAt      time.Time         `json:"createdAt"`
	CanEdit        bool              `json:"canEdit"`
	CanBuild       bool              `json:"canBuild"`
	Source         *imageSourceJSON  `json:"source"`

	AutoSchedule     string     `json:"autoSchedule"`
	AutoOnBaseChange bool       `json:"autoOnBaseChange"`
	AutoError        string     `json:"autoError"`
	AutoLastAt       *time.Time `json:"autoLastAt"`
	AutoRevision     *int       `json:"autoRevision"`
	// AutoNeedsApproval: the current revision is by someone else than the user automatic builds run as and not approved yet.
	AutoNeedsApproval bool `json:"autoNeedsApproval"`
}

type imageSourceJSON struct {
	Repo string `json:"repo"`
	Ref  string `json:"ref"`
	Path string `json:"path"`
}

// ponytail: three queries per image; join them in the store if image lists get long.
func (h *api) imageJSON(r *http.Request, acting uuid.UUID, img store.Image) (imageJSON, error) {
	ctx := r.Context()
	j := imageJSON{ID: img.ID, AccountID: img.AccountID, Name: img.Name, Description: img.Description, Ref: h.imageRef(img, "", ""), Tags: img.Tags,
		Platform: img.Platform, RecipeRevision: img.RecipeRevision, VersionTags: map[string]string{}, PushError: img.PushError,
		CreatedBy: img.CreatedBy, CreatedAt: img.CreatedAt, AutoSchedule: img.AutoSchedule, AutoOnBaseChange: img.AutoOnBaseChange,
		AutoError: img.AutoError, AutoLastAt: img.AutoLastAt, AutoRevision: img.AutoRevision}
	if img.Source != (store.ImageSource{}) {
		j.Source = &imageSourceJSON{Repo: img.Source.Repo, Ref: img.Source.Ref, Path: img.Source.Path}
	}
	if img.Platform {
		return j, nil
	}
	if img.RecipeRevision != nil && (img.AutoSchedule != "" || img.AutoOnBaseChange) {
		author, err := h.store.RecipeRevisionAuthor(ctx, img.ID, *img.RecipeRevision)
		if err != nil {
			return j, err
		}
		j.AutoNeedsApproval = needsApproval(img, author)
	}
	j.Repository = imageRepo(img.ID)
	j.CanEdit = h.can(r, acting, "images:image:edit", imageID(img), imageContext(img))
	j.CanBuild = h.can(r, acting, "images:image:build", imageID(img), imageContext(img))
	var err error
	if j.VersionTags, err = h.store.ImageTags(ctx, img.ID); err != nil {
		return j, err
	}
	if j.LatestDigest = j.VersionTags[latestTag]; j.LatestDigest != "" {
		v, err := h.store.ImageVersion(ctx, img.ID, j.LatestDigest)
		if err != nil {
			return j, err
		}
		j.SizeBytes = v.SizeBytes
	}
	builds, err := h.store.ImageBuilds(ctx, img.ID)
	if len(builds) > 0 {
		j.LastBuildState = builds[0].State
	}
	return j, err
}

// listImages shows the account's images and the platform's.
func (h *api) listImages(w http.ResponseWriter, r *http.Request) {
	acc, ok := h.accountFromPath(w, r)
	if !ok {
		return
	}
	ctx := r.Context()
	platform, err := h.store.PlatformImage(ctx)
	if err != nil {
		serverError(w, "platform image", err)
		return
	}
	list, err := h.store.AccountImages(ctx, acc.ID)
	if err != nil {
		serverError(w, "images", err)
		return
	}
	if acc.ID != platform.AccountID {
		shared, err := h.store.AccountImages(ctx, platform.AccountID)
		if err != nil {
			serverError(w, "platform images", err)
			return
		}
		list = append(shared, list...)
	}
	out := []imageJSON{}
	for _, img := range list {
		if !h.can(r, acc.ID, "images:image:read", imageID(img), imageContext(img)) {
			continue
		}
		j, err := h.imageJSON(r, acc.ID, img)
		if err != nil {
			serverError(w, "image", err)
			return
		}
		out = append(out, j)
	}
	writeJSON(w, http.StatusOK, out)
}

func (h *api) createImage(w http.ResponseWriter, r *http.Request) {
	acc, ok := h.accountFromPath(w, r)
	if !ok {
		return
	}
	var body struct {
		Name, Description string
		Tags              map[string]string
	}
	if !readJSON(w, r, &body) {
		return
	}
	if !vmNamePattern.MatchString(body.Name) {
		writeError(w, http.StatusBadRequest, "invalid name")
		return
	}
	if !validDescription(body.Description) {
		writeError(w, http.StatusBadRequest, "invalid description")
		return
	}
	if err := validateTags(body.Tags); err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	if !h.authorize(w, r, acc.ID, "images:image:create", policy.NewID("images", acc.ID, "image", "-"), requestTagContext(nil, body.Tags)) {
		return
	}
	p, _ := auth.PrincipalFrom(r.Context())
	img := store.Image{OrgID: acc.OrgID, AccountID: acc.ID, Tags: body.Tags, Name: body.Name, Description: body.Description, CreatedBy: p.User.ID}
	if !h.commit(w, r, func(tx *store.Store) error {
		var err error
		if img, err = tx.CreateImage(r.Context(), img); err != nil {
			return err
		}
		e := imageAudit(r, store.ActionImageCreate, img)
		if len(img.Tags) > 0 {
			e.Details["tags"] = img.Tags
		}
		return tx.Audit(r.Context(), e)
	}) {
		return
	}
	writeJSON(w, http.StatusCreated, map[string]any{"id": img.ID})
}

func (h *api) writeImage(w http.ResponseWriter, r *http.Request, acting uuid.UUID, img store.Image) {
	j, err := h.imageJSON(r, acting, img)
	if err != nil {
		serverError(w, "image", err)
		return
	}
	writeJSON(w, http.StatusOK, j)
}

func (h *api) getImage(w http.ResponseWriter, r *http.Request) {
	if acc, img, ok := h.imageFromPath(w, r, "images:image:read"); ok {
		h.writeImage(w, r, acc.ID, img)
	}
}

func (h *api) setImageTags(w http.ResponseWriter, r *http.Request) {
	acc, img, ok := h.loadImage(w, r)
	if !ok {
		return
	}
	var body struct{ Tags map[string]string }
	if !readJSON(w, r, &body) {
		return
	}
	if err := validateTags(body.Tags); err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	if img.Platform {
		writeError(w, http.StatusForbidden, "the platform image is read-only")
		return
	}
	if !h.authorize(w, r, acc.ID, "images:image:tag", imageID(img), requestTagContext(imageContext(img), body.Tags)) {
		return
	}
	if body.Tags == nil {
		body.Tags = map[string]string{}
	}
	if !h.commit(w, r, func(tx *store.Store) error {
		var err error
		if img, err = tx.SetImageTags(r.Context(), acc.ID, img.ID, body.Tags); err != nil {
			return err
		}
		e := imageAudit(r, store.ActionImageUpdate, img)
		e.Details["tags"] = body.Tags
		return tx.Audit(r.Context(), e)
	}) {
		return
	}
	h.writeImage(w, r, acc.ID, img)
}

func describeRef(ref store.RecipeRef) string { return ref.Kind + " " + ref.Name }

func (h *api) updateImage(w http.ResponseWriter, r *http.Request) {
	acc, old, ok := h.imageFromPath(w, r, "images:image:edit")
	if !ok {
		return
	}
	ctx := r.Context()
	var body struct {
		Name, Description *string
		AutoSchedule      *string
		AutoOnBaseChange  *bool
		ApproveRevision   *int
	}
	if !readJSON(w, r, &body) {
		return
	}
	v := old
	auto := body.AutoSchedule != nil || body.AutoOnBaseChange != nil
	if auto || body.ApproveRevision != nil {
		if body.AutoSchedule != nil {
			if !slices.Contains([]string{"", store.AutoDaily, store.AutoWeekly}, *body.AutoSchedule) {
				writeError(w, http.StatusBadRequest, "invalid autoSchedule")
				return
			}
			v.AutoSchedule = *body.AutoSchedule
		}
		if body.AutoOnBaseChange != nil {
			v.AutoOnBaseChange = *body.AutoOnBaseChange
		}
		// Automatic builds run as whoever set them up, so that person needs the build right too.
		if !h.authorize(w, r, acc.ID, "images:image:build", imageID(old), imageContext(old)) {
			return
		}
		if old.RecipeRevision == nil && old.Source == (store.ImageSource{}) && (v.AutoSchedule != "" || v.AutoOnBaseChange) {
			writeError(w, http.StatusUnprocessableEntity, "the image has no recipe")
			return
		}
	}
	if body.Name != nil {
		if !vmNamePattern.MatchString(*body.Name) {
			writeError(w, http.StatusBadRequest, "invalid name")
			return
		}
		v.Name = *body.Name
	}
	if body.Description != nil {
		if !validDescription(*body.Description) {
			writeError(w, http.StatusBadRequest, "invalid description")
			return
		}
		v.Description = *body.Description
	}
	if !h.commit(w, r, func(tx *store.Store) error {
		p, _ := auth.PrincipalFrom(ctx)
		if auto {
			if err := tx.SetImageAuto(ctx, old.ID, v.AutoSchedule, v.AutoOnBaseChange, p.User.ID); err != nil {
				return err
			}
		}
		// Only the revision the client showed is approved, never one saved since.
		if body.ApproveRevision != nil {
			if err := tx.ApproveImageRevision(ctx, old.ID, *body.ApproveRevision, p.User.ID); errors.Is(err, store.ErrConflict) {
				return codedError{httpError{http.StatusConflict, errRecipeChanged.msg}, codeRecipeChanged}
			} else if err != nil {
				return err
			}
		}
		var err error
		if v, err = tx.UpdateImage(ctx, v); err != nil {
			return err
		}
		e := imageAudit(r, store.ActionImageUpdate, v)
		e.Details["previousName"] = old.Name
		if auto {
			e.Details["autoSchedule"], e.Details["autoOnBaseChange"] = v.AutoSchedule, v.AutoOnBaseChange
		}
		if body.ApproveRevision != nil {
			e.Details["approvedRevision"] = *body.ApproveRevision
		}
		return tx.Audit(ctx, e)
	}) {
		return
	}
	h.writeImage(w, r, acc.ID, v)
}

func (h *api) putImageSource(w http.ResponseWriter, r *http.Request) {
	var body struct{ GitHub *store.ImageSource }
	if !readJSON(w, r, &body) {
		return
	}
	if body.GitHub == nil {
		writeError(w, http.StatusUnprocessableEntity, "a source needs github")
		return
	}
	if err := validateGitHubSource(*body.GitHub); err != nil {
		writeError(w, http.StatusUnprocessableEntity, err.Error())
		return
	}
	h.setImageSource(w, r, *body.GitHub)
}

func (h *api) deleteImageSource(w http.ResponseWriter, r *http.Request) {
	h.setImageSource(w, r, store.ImageSource{})
}

// setImageSource needs the build right too: automatic builds of the source run as the caller.
func (h *api) setImageSource(w http.ResponseWriter, r *http.Request, src store.ImageSource) {
	acc, img, ok := h.imageFromPath(w, r, "images:image:edit")
	if !ok || !h.authorize(w, r, acc.ID, "images:image:build", imageID(img), imageContext(img)) {
		return
	}
	ctx := r.Context()
	p, _ := auth.PrincipalFrom(ctx)
	if !h.commit(w, r, func(tx *store.Store) error {
		if err := tx.SetImageSource(ctx, img.ID, src, p.User.ID); err != nil {
			return err
		}
		e := imageAudit(r, store.ActionImageUpdate, img)
		e.Details["source"] = sourceString(src)
		return tx.Audit(ctx, e)
	}) {
		return
	}
	img, err := h.store.ImageByID(ctx, img.ID)
	if err != nil {
		serverError(w, "image", err)
		return
	}
	h.writeImage(w, r, acc.ID, img)
}

func (h *api) deleteImage(w http.ResponseWriter, r *http.Request) {
	_, img, ok := h.imageFromPath(w, r, "images:image:delete")
	if !ok {
		return
	}
	var digests []string
	if !h.commit(w, r, func(tx *store.Store) error {
		vs, err := tx.ImageVersions(r.Context(), img.ID)
		if err != nil {
			return err
		}
		for _, v := range vs {
			digests = append(digests, v.Digest)
		}
		// Defaults, tags and builds go with the image; VMs only keep their digest and are untouched.
		if err := tx.DeleteImage(r.Context(), img.AccountID, img.ID); err != nil {
			return err
		}
		return tx.Audit(r.Context(), imageAudit(r, store.ActionImageDelete, img))
	}) {
		return
	}
	h.deleteManifests(r.Context(), img.ID, digests)
	w.WriteHeader(http.StatusNoContent)
}

// deleteManifests runs after the rows are gone; a failure only leaves an unreachable manifest behind.
func (h *api) deleteManifests(ctx context.Context, image uuid.UUID, digests []string) {
	if h.manifests == nil {
		return
	}
	ctx = context.WithoutCancel(ctx)
	for _, d := range digests {
		if err := h.manifests.DeleteManifest(ctx, imageRepo(image), d); err != nil {
			slog.Warn("delete manifest", "image", image, "digest", d, "err", err)
		}
	}
}

// ownedImageVersions lists the version digests per image owned by a team or user, before their rows cascade away.
func ownedImageVersions(ctx context.Context, s *store.Store, org uuid.UUID, scope store.EnvScope, owner uuid.UUID) (map[uuid.UUID][]string, error) {
	list, err := s.ListImages(ctx, org)
	if err != nil {
		return nil, err
	}
	out := map[uuid.UUID][]string{}
	for _, img := range list {
		if img.Scope != scope || *img.OwnerID != owner {
			continue
		}
		vs, err := s.ImageVersions(ctx, img.ID)
		if err != nil {
			return nil, err
		}
		for _, v := range vs {
			out[img.ID] = append(out[img.ID], v.Digest)
		}
	}
	return out, nil
}

type recipeRefJSON struct {
	Kind string `json:"kind"`
	Name string `json:"name"`
}

func toRefJSON(refs []store.RecipeRef) []recipeRefJSON {
	out := []recipeRefJSON{}
	for _, ref := range refs {
		out = append(out, recipeRefJSON(ref))
	}
	return out
}

// refTarget is what a recipe reference gives a build: a variable or an integration of the image's account, with the use right it takes.
type refTarget struct {
	ref    store.RecipeRef
	found  bool
	action string
	id     policy.ID
	ctx    policy.Context
}

// recipeTargets resolves refs for a build of img by user; integrations owned by someone else are never found.
func recipeTargets(ctx context.Context, s *store.Store, img store.Image, user uuid.UUID, refs []store.RecipeRef) ([]refTarget, error) {
	envs, err := s.ImageEnvVars(ctx, img.ID)
	if err != nil {
		return nil, err
	}
	igs, err := s.ImageIntegrations(ctx, img.ID, user)
	if err != nil {
		return nil, err
	}
	out := make([]refTarget, 0, len(refs))
	for _, ref := range refs {
		t := refTarget{ref: ref}
		if ref.Kind == "secret" {
			if i := slices.IndexFunc(envs, func(v store.EnvVar) bool { return v.Name == ref.Name }); i >= 0 {
				t.found, t.action, t.id, t.ctx = true, "secrets:env:use", envID(envs[i]), resourceContext(envs[i].Tags, envs[i].CreatedBy)
			}
		} else if g, ok := store.RecipeIntegration(igs, ref.Name, user); ok {
			t.found, t.action, t.id, t.ctx = true, "integrations:integration:use", integrationID(g), resourceContext(g.Tags, g.CreatedBy)
		}
		out = append(out, t)
	}
	return out, nil
}

// checkRefs validates requested references for img: each must exist in the image's account and be usable by the caller.
func (h *api) checkRefs(w http.ResponseWriter, r *http.Request, img store.Image, in []recipeRefJSON) ([]store.RecipeRef, bool) {
	refs := []store.RecipeRef{}
	for _, j := range in {
		ref := store.RecipeRef(j)
		if (j.Kind != "secret" && j.Kind != "integration") || j.Name == "" {
			writeError(w, http.StatusUnprocessableEntity, "invalid reference")
			return nil, false
		}
		if j.Kind == "integration" && j.Name == string(integrations.GCloud) {
			writeError(w, http.StatusUnprocessableEntity, "gcloud cannot be used in builds")
			return nil, false
		}
		if !slices.Contains(refs, ref) {
			refs = append(refs, ref)
		}
	}
	p, _ := auth.PrincipalFrom(r.Context())
	targets, err := recipeTargets(r.Context(), h.store, img, p.User.ID, refs)
	if err != nil {
		serverError(w, "recipe references", err)
		return nil, false
	}
	for _, t := range targets {
		if !t.found {
			writeError(w, http.StatusUnprocessableEntity, "unknown reference "+describeRef(t.ref))
			return nil, false
		}
		if !h.authorize(w, r, img.AccountID, t.action, t.id, t.ctx) {
			return nil, false
		}
	}
	return refs, true
}

func currentRevision(img store.Image) int {
	if img.RecipeRevision == nil {
		return 0
	}
	return *img.RecipeRevision
}

func validRecipePath(p string) bool {
	return p != "" && p != "." && p != ".." && !strings.HasPrefix(p, "../") && !path.IsAbs(p) && path.Clean(p) == p &&
		utf8.ValidString(p) && store.SanitizeText(p) == p
}

func checkRecipe(files []store.RecipeFile) *httpError {
	total := 0
	seen := map[string]bool{}
	for _, f := range files {
		total += len(f.Content)
		switch {
		case !validRecipePath(f.Path):
			return &httpError{http.StatusUnprocessableEntity, fmt.Sprintf("invalid path %q", f.Path)}
		case f.Mode > 0o777:
			return &httpError{http.StatusUnprocessableEntity, fmt.Sprintf("invalid mode for %q", f.Path)}
		case seen[f.Path]:
			return &httpError{http.StatusUnprocessableEntity, fmt.Sprintf("duplicate path %q", f.Path)}
		}
		seen[f.Path] = true
	}
	for _, f := range files {
		for dir := path.Dir(f.Path); dir != "."; dir = path.Dir(dir) {
			if seen[dir] {
				return &httpError{http.StatusUnprocessableEntity, fmt.Sprintf("%q is a file, so %q cannot be in it", dir, f.Path)}
			}
		}
	}
	switch {
	case len(files) > maxRecipeFiles:
		return &httpError{http.StatusRequestEntityTooLarge, fmt.Sprintf("a recipe holds at most %d files", maxRecipeFiles)}
	case total > maxRecipeBytes:
		return &httpError{http.StatusRequestEntityTooLarge, "a recipe holds at most 50 MB"}
	case !seen["Dockerfile"]:
		return &httpError{http.StatusUnprocessableEntity, "the recipe needs a Dockerfile at its root"}
	}
	return nil
}

func bodyError(err error, what string) *httpError {
	if _, ok := errors.AsType[*http.MaxBytesError](err); ok {
		return &httpError{http.StatusRequestEntityTooLarge, "a recipe holds at most 50 MB"}
	}
	return &httpError{http.StatusBadRequest, "invalid " + what}
}

// readRecipeTar reads a gzipped tar of regular files and directories, stopping as soon as a limit is crossed.
func readRecipeTar(rd io.Reader) ([]store.RecipeFile, *httpError) {
	zr, err := gzip.NewReader(rd)
	if err != nil {
		return nil, bodyError(err, "gzip")
	}
	tr := tar.NewReader(zr)
	var files []store.RecipeFile
	total := int64(0)
	for entries := 0; ; entries++ {
		hdr, err := tr.Next()
		if errors.Is(err, io.EOF) {
			return files, nil
		}
		if err != nil {
			return nil, bodyError(err, "tar")
		}
		if entries > 2*maxRecipeFiles || len(files) > maxRecipeFiles {
			return nil, &httpError{http.StatusRequestEntityTooLarge, fmt.Sprintf("a recipe holds at most %d files", maxRecipeFiles)}
		}
		switch hdr.Typeflag {
		case tar.TypeDir, tar.TypeXGlobalHeader:
			continue
		case tar.TypeReg:
		default:
			return nil, &httpError{http.StatusUnprocessableEntity, fmt.Sprintf("%q is not a regular file", hdr.Name)}
		}
		if total += hdr.Size; total > maxRecipeBytes {
			return nil, &httpError{http.StatusRequestEntityTooLarge, "a recipe holds at most 50 MB"}
		}
		content, err := io.ReadAll(tr)
		if err != nil {
			return nil, bodyError(err, "tar")
		}
		files = append(files, store.RecipeFile{Path: strings.TrimPrefix(hdr.Name, "./"), Mode: uint32(hdr.Mode) & 0o777, Content: content})
	}
}

func (h *api) putRecipe(w http.ResponseWriter, r *http.Request) {
	_, img, ok := h.imageFromPath(w, r, "images:image:edit")
	if !ok {
		return
	}
	if img.Source != (store.ImageSource{}) {
		writeJSON(w, errRecipeHasSource.status, map[string]string{"error": errRecipeHasSource.msg, "code": errRecipeHasSource.code})
		return
	}
	var in []recipeRefJSON
	if raw := r.Header.Get("X-Observatory-Refs"); raw != "" {
		if err := json.Unmarshal([]byte(raw), &in); err != nil {
			writeError(w, http.StatusBadRequest, "invalid X-Observatory-Refs")
			return
		}
	}
	refs, ok := h.checkRefs(w, r, img, in)
	if !ok {
		return
	}
	// Tar headers and gzip framing add a little on top of the content limit.
	files, he := readRecipeTar(http.MaxBytesReader(w, r.Body, maxRecipeBytes+4<<20))
	if he != nil {
		writeError(w, he.status, he.msg)
		return
	}
	h.saveRecipe(w, r, img, nil, files, refs, "")
}

func (h *api) editRecipe(w http.ResponseWriter, r *http.Request) {
	_, img, ok := h.imageFromPath(w, r, "images:image:edit")
	if !ok {
		return
	}
	var body struct {
		Base int
		Put  []struct {
			Path    string
			Mode    uint32
			Content []byte
		}
		Delete []string
		Refs   *[]recipeRefJSON
	}
	// Base64 content needs 4/3 of the recipe limit.
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, maxRecipeBytes*4/3+1<<20)).Decode(&body); err != nil {
		he := bodyError(err, "body")
		writeError(w, he.status, he.msg)
		return
	}
	sourced := img.Source != (store.ImageSource{})
	if sourced && (len(body.Put) > 0 || len(body.Delete) > 0) {
		writeJSON(w, errRecipeHasSource.status, map[string]string{"error": errRecipeHasSource.msg, "code": errRecipeHasSource.code})
		return
	}
	// A references edit on a sourced image makes the editor the user automatic builds run as.
	if sourced && !h.authorize(w, r, img.AccountID, "images:image:build", imageID(img), imageContext(img)) {
		return
	}
	if body.Base != currentRevision(img) {
		writeError(w, http.StatusConflict, errRecipeChanged.msg)
		return
	}
	base := store.RecipeRevision{}
	if body.Base != 0 {
		var err error
		if base, err = h.store.RecipeRevision(r.Context(), img.ID, body.Base); err != nil {
			serverError(w, "recipe revision", err)
			return
		}
	}
	files := map[string]store.RecipeFile{}
	for _, f := range base.Files {
		files[f.Path] = f
	}
	for _, p := range body.Delete {
		if _, ok := files[p]; !ok {
			writeError(w, http.StatusUnprocessableEntity, fmt.Sprintf("no file %q", p))
			return
		}
		delete(files, p)
	}
	for _, f := range body.Put {
		if f.Mode == 0 {
			f.Mode = 0o644
		}
		files[f.Path] = store.RecipeFile{Path: f.Path, Mode: f.Mode, Content: f.Content}
	}
	refs := base.Refs
	if body.Refs != nil {
		if refs, ok = h.checkRefs(w, r, img, *body.Refs); !ok {
			return
		}
	}
	list := make([]store.RecipeFile, 0, len(files))
	for _, f := range files {
		list = append(list, f)
	}
	source := ""
	if sourced {
		source = base.Source
	}
	h.saveRecipe(w, r, img, &body.Base, list, refs, source)
}

// saveRecipe stores files as the next revision; with base set, only if base is still the current one.
func (h *api) saveRecipe(w http.ResponseWriter, r *http.Request, img store.Image, base *int, files []store.RecipeFile, refs []store.RecipeRef, source string) {
	if he := checkRecipe(files); he != nil {
		writeError(w, he.status, he.msg)
		return
	}
	ctx := r.Context()
	p, _ := auth.PrincipalFrom(ctx)
	var n int
	if !h.commit(w, r, func(tx *store.Store) error {
		cur, err := tx.LockImage(ctx, img.AccountID, img.ID)
		if err != nil {
			return err
		}
		if (base != nil && *base != currentRevision(cur)) || cur.Source != img.Source {
			return errRecipeChanged
		}
		if n, err = tx.AddRecipeRevision(ctx, store.RecipeRevision{ImageID: img.ID, Files: files, Refs: refs, Source: source, CreatedBy: p.User.ID}); err != nil {
			return err
		}
		if cur.Source != (store.ImageSource{}) {
			if err := tx.SetImageSource(ctx, img.ID, cur.Source, p.User.ID); err != nil {
				return err
			}
		}
		e := imageAudit(r, store.ActionImageRecipe, img)
		e.Details["revision"], e.Details["files"], e.Details["refs"] = n, len(files), toRefJSON(refs)
		return tx.Audit(ctx, e)
	}) {
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"revision": n})
}

func (h *api) getRecipe(w http.ResponseWriter, r *http.Request) {
	_, img, ok := h.imageFromPath(w, r, "images:image:read")
	if !ok {
		return
	}
	type fileJSON struct {
		Path    string  `json:"path"`
		Mode    uint32  `json:"mode"`
		Size    int     `json:"size"`
		Content *string `json:"content"`
	}
	files, refs := []fileJSON{}, []recipeRefJSON{}
	var createdAt *time.Time
	var createdBy *uuid.UUID
	source := ""
	if img.RecipeRevision != nil {
		rev, err := h.store.RecipeRevision(r.Context(), img.ID, *img.RecipeRevision)
		if err != nil {
			serverError(w, "recipe revision", err)
			return
		}
		for _, f := range rev.Files {
			j := fileJSON{Path: f.Path, Mode: f.Mode, Size: len(f.Content)}
			if len(f.Content) <= maxRecipeText && utf8.Valid(f.Content) {
				s := string(f.Content)
				j.Content = &s
			}
			files = append(files, j)
		}
		refs, createdAt, createdBy, source = toRefJSON(rev.Refs), &rev.CreatedAt, &rev.CreatedBy, rev.Source
	}
	writeJSON(w, http.StatusOK, map[string]any{"revision": img.RecipeRevision, "files": files, "refs": refs, "createdAt": createdAt, "createdBy": createdBy, "source": source})
}

// ponytail: loads the whole revision to serve one file; add a single-file store query if recipes get big.
func (h *api) getRecipeFile(w http.ResponseWriter, r *http.Request) {
	_, img, ok := h.imageFromPath(w, r, "images:image:read")
	if !ok {
		return
	}
	if img.RecipeRevision != nil {
		rev, err := h.store.RecipeRevision(r.Context(), img.ID, *img.RecipeRevision)
		if err != nil {
			serverError(w, "recipe revision", err)
			return
		}
		for _, f := range rev.Files {
			if f.Path == r.PathValue("path") {
				w.Header().Set("Content-Type", "application/octet-stream")
				w.Header().Set("X-Content-Type-Options", "nosniff")
				w.Header().Set("Content-Disposition", "attachment")
				_, _ = w.Write(f.Content)
				return
			}
		}
	}
	writeError(w, http.StatusNotFound, "not found")
}

func (h *api) listImageVersions(w http.ResponseWriter, r *http.Request) {
	_, img, ok := h.imageFromPath(w, r, "images:image:read")
	if !ok {
		return
	}
	vs, err := h.store.ImageVersions(r.Context(), img.ID)
	if err != nil {
		serverError(w, "image versions", err)
		return
	}
	tags, err := h.store.ImageTags(r.Context(), img.ID)
	if err != nil {
		serverError(w, "image tags", err)
		return
	}
	type versionJSON struct {
		Digest    string     `json:"digest"`
		Source    string     `json:"source"`
		Revision  *int       `json:"revision"`
		BuildID   *uuid.UUID `json:"buildId"`
		SizeBytes int64      `json:"sizeBytes"`
		CreatedAt time.Time  `json:"createdAt"`
		Tags      []string   `json:"tags"`
	}
	out := []versionJSON{}
	for _, v := range vs {
		j := versionJSON{v.Digest, v.Source, v.Revision, v.BuildID, v.SizeBytes, v.CreatedAt, []string{}}
		for tag, d := range tags {
			if d == v.Digest {
				j.Tags = append(j.Tags, tag)
			}
		}
		slices.Sort(j.Tags)
		out = append(out, j)
	}
	writeJSON(w, http.StatusOK, out)
}

func (h *api) deleteImageVersion(w http.ResponseWriter, r *http.Request) {
	_, img, ok := h.imageFromPath(w, r, "images:image:edit")
	if !ok {
		return
	}
	digest := r.PathValue("digest")
	if !h.commit(w, r, func(tx *store.Store) error {
		if err := tx.DeleteImageVersion(r.Context(), img.ID, digest); err != nil {
			return err
		}
		e := imageAudit(r, store.ActionImageVersionDelete, img)
		e.Details["digest"] = digest
		return tx.Audit(r.Context(), e)
	}) {
		return
	}
	h.deleteManifests(r.Context(), img.ID, []string{digest})
	w.WriteHeader(http.StatusNoContent)
}

// tagFromPath refuses latest, which only builds and pushes move.
func tagFromPath(w http.ResponseWriter, r *http.Request) (string, bool) {
	tag := r.PathValue("tag")
	if tag == latestTag || !tagPattern.MatchString(tag) {
		writeError(w, http.StatusUnprocessableEntity, "invalid tag; latest is set by builds and pushes")
		return "", false
	}
	return tag, true
}

func (h *api) setImageTag(w http.ResponseWriter, r *http.Request) {
	_, img, ok := h.imageFromPath(w, r, "images:image:edit")
	if !ok {
		return
	}
	tag, ok := tagFromPath(w, r)
	if !ok {
		return
	}
	var body struct{ Digest string }
	if !readJSON(w, r, &body) {
		return
	}
	h.commitTag(w, r, img, tag, body.Digest, func(tx *store.Store) error { return tx.SetImageTag(r.Context(), img.ID, tag, body.Digest) })
}

func (h *api) deleteImageTag(w http.ResponseWriter, r *http.Request) {
	_, img, ok := h.imageFromPath(w, r, "images:image:edit")
	if !ok {
		return
	}
	tag, ok := tagFromPath(w, r)
	if !ok {
		return
	}
	h.commitTag(w, r, img, tag, "", func(tx *store.Store) error { return tx.DeleteImageTag(r.Context(), img.ID, tag) })
}

func (h *api) commitTag(w http.ResponseWriter, r *http.Request, img store.Image, tag, digest string, fn func(tx *store.Store) error) {
	if !h.commit(w, r, func(tx *store.Store) error {
		if err := fn(tx); err != nil {
			return err
		}
		e := imageAudit(r, store.ActionImageTag, img)
		e.Details["tag"], e.Details["digest"] = tag, digest
		return tx.Audit(r.Context(), e)
	}) {
		return
	}
	h.tags.Kick(img.ID)
	w.WriteHeader(http.StatusNoContent)
}

func (h *api) resolver(r *http.Request, acting uuid.UUID) images.Resolver {
	return images.Resolver{Store: h.store, Account: h.iam.AccountByName, Use: func(img store.Image) bool {
		return h.can(r, acting, "images:image:use", imageID(img), imageContext(img))
	}}
}

// defaultFromPath checks action on the path account's images for its one default image.
func (h *api) defaultFromPath(w http.ResponseWriter, r *http.Request, action string) (store.Account, bool) {
	acc, ok := h.accountFromPath(w, r)
	return acc, ok && h.authorize(w, r, acc.ID, action, policy.NewID("images", acc.ID, "image", "-"), nil)
}

func (h *api) getImageDefault(w http.ResponseWriter, r *http.Request) {
	acc, ok := h.defaultFromPath(w, r, "images:image:list")
	if !ok {
		return
	}
	ctx := r.Context()
	type configuredJSON struct {
		Ref     string `json:"ref"`
		Removed bool   `json:"removed"`
	}
	var configured *configuredJSON
	d, err := h.store.ImageDefault(ctx, acc.ID)
	if err != nil && !errors.Is(err, store.ErrNotFound) {
		serverError(w, "image default", err)
		return
	}
	if err == nil {
		img, err := h.store.AnyImage(ctx, d.ImageID)
		if err != nil {
			serverError(w, "image", err)
			return
		}
		// The row outlives the version or tag it names; resolving then falls back to the platform image.
		removed := false
		if !img.Platform {
			if d.Digest != "" {
				_, err = h.store.ImageVersion(ctx, img.ID, d.Digest)
			} else {
				_, err = h.store.ResolveImageTag(ctx, img.ID, cmp.Or(d.Tag, latestTag))
			}
			if removed = errors.Is(err, store.ErrNotFound); err != nil && !removed {
				serverError(w, "image default", err)
				return
			}
		}
		configured = &configuredJSON{h.imageRef(img, d.Tag, d.Digest), removed}
	}
	res, err := h.resolver(r, acc.ID).Resolve(ctx, acc, "")
	if err != nil {
		serverError(w, "resolve default", err)
		return
	}
	effective := map[string]any{"ref": platformRef, "source": res.Source, "digest": res.Digest}
	if res.Image != nil {
		ref := h.imageRef(*res.Image, res.Tag, "")
		if res.Tag == "" {
			ref = h.imageRef(*res.Image, "", res.Digest)
		}
		effective["ref"], effective["imageId"] = ref, res.Image.ID
	}
	writeJSON(w, http.StatusOK, map[string]any{"configured": configured, "effective": effective})
}

func (h *api) setImageDefault(w http.ResponseWriter, r *http.Request) {
	acc, ok := h.defaultFromPath(w, r, "images:image:default")
	if !ok {
		return
	}
	ctx := r.Context()
	var body struct{ Ref string }
	if !readJSON(w, r, &body) {
		return
	}
	parsed, err := images.ParseRef(body.Ref)
	if err != nil {
		writeError(w, http.StatusUnprocessableEntity, err.Error())
		return
	}
	// The resolver only finds images the caller may use, so the use right is checked here.
	res, err := h.resolver(r, acc.ID).Resolve(ctx, acc, body.Ref)
	if errors.Is(err, store.ErrNotFound) || errors.Is(err, images.ErrPlatformPinned) {
		writeError(w, http.StatusUnprocessableEntity, err.Error())
		return
	} else if err != nil {
		serverError(w, "resolve image", err)
		return
	}
	d := store.ImageDefault{OrgID: acc.OrgID, AccountID: acc.ID}
	if res.Image == nil {
		platform, err := h.store.PlatformImage(ctx)
		if err != nil {
			serverError(w, "platform image", err)
			return
		}
		d.ImageID = platform.ID
	} else {
		d.ImageID = res.Image.ID
		if parsed.Digest != "" {
			d.Digest = res.Digest
		} else {
			d.Tag = res.Tag
		}
	}
	h.commitDefault(w, r, acc, func(tx *store.Store) error { return tx.SetImageDefault(ctx, d) }, map[string]any{"imageId": d.ImageID, "tag": d.Tag, "digest": d.Digest})
}

func (h *api) clearImageDefault(w http.ResponseWriter, r *http.Request) {
	acc, ok := h.defaultFromPath(w, r, "images:image:default")
	if !ok {
		return
	}
	h.commitDefault(w, r, acc, func(tx *store.Store) error { return tx.ClearImageDefault(r.Context(), acc.ID) }, map[string]any{"cleared": true})
}

func (h *api) commitDefault(w http.ResponseWriter, r *http.Request, acc store.Account, fn func(tx *store.Store) error, details map[string]any) {
	if !h.commit(w, r, func(tx *store.Store) error {
		if err := fn(tx); err != nil {
			return err
		}
		e := auditEntry(r, &acc.OrgID, store.ActionImageDefault, policy.NewID("images", acc.ID, "image", "-").String(), store.ResultAllowed)
		e.Details = details
		return tx.Audit(r.Context(), e)
	}) {
		return
	}
	w.WriteHeader(http.StatusNoContent)
}
