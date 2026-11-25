package api

import (
	"crypto/subtle"
	"errors"
	"log/slog"
	"maps"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/google/uuid"

	"github.com/asterism-dev/observatory/internal/auth"
	"github.com/asterism-dev/observatory/internal/authz"
	"github.com/asterism-dev/observatory/internal/fleet"
	"github.com/asterism-dev/observatory/internal/integrations"
	"github.com/asterism-dev/observatory/internal/policy"
	"github.com/asterism-dev/observatory/internal/store"
)

// Integrations holds the provider clients; tests and dev mode swap in fakes.
type Integrations struct {
	Verifier integrations.Verifier
	OAuth    integrations.ClaudeOAuth
	Google   integrations.GoogleOAuth
}

type signIn struct {
	Tags             map[string]string
	Mode             integrations.Mode
	ReplaceID        *uuid.UUID
	AddToID          *uuid.UUID // integration that gains the signed-in account
	ReplaceAccountID *uuid.UUID
}

const signInTTL = 10 * time.Minute

const gcloudProxyOnly = "gcloud integrations use proxy mode only"

func integrationObject(scope store.EnvScope, owner *uuid.UUID) string {
	switch scope {
	case store.EnvScopeTeam:
		return authz.TeamIntegrationsObject(*owner)
	case store.EnvScopeUser:
		return authz.UserIntegrationsObject(*owner)
	}
	return authz.ObjIntegrations
}

func integrationID(v store.Integration) policy.ID {
	return policy.NewID("integrations", v.AccountID, "integration", v.ID.String())
}

// ownedKind reports whether kind is a personal subscription, which is tagged with its creator so only they may use it.
func ownedKind(kind integrations.Kind) bool {
	return kind == integrations.Claude || kind == integrations.GCloud
}

// ownTags is tags with the owner tag set for a subscription kind.
func ownTags(kind integrations.Kind, tags map[string]string, user uuid.UUID) map[string]string {
	tags = maps.Clone(tags)
	if tags == nil {
		tags = map[string]string{}
	}
	if ownedKind(kind) {
		tags[store.OwnerTag] = user.String()
	}
	return tags
}

func integrationAudit(r *http.Request, action string, v store.Integration) store.AuditEntry {
	e := auditEntry(r, &v.OrgID, action, integrationID(v).String(), store.ResultAllowed)
	e.Details = map[string]any{"kind": v.Kind, "source": v.Source, "mode": v.Mode, "account": v.Account}
	return e
}

func accountAudit(r *http.Request, action string, v store.Integration, a store.IntegrationAccount) store.AuditEntry {
	e := integrationAudit(r, store.ActionIntegrationSet, v)
	e.Details["action"], e.Details["account"], e.Details["accountId"], e.Details["source"] = action, a.Account, a.ID, a.Source
	return e
}

// multiAccountAllowed mirrors the store's rule so a refused add fails before the provider is asked.
func multiAccountAllowed(w http.ResponseWriter, v store.Integration) bool {
	if v.Kind != integrations.Claude {
		writeError(w, http.StatusBadRequest, "not a claude integration")
		return false
	}
	if v.Tags[store.OwnerTag] == "" || v.Mode != integrations.ModeProxy {
		writeError(w, http.StatusConflict, store.ErrMultiAccountNotAllowed.Error())
		return false
	}
	return true
}

func validMode(m integrations.Mode) bool {
	return m == integrations.ModeProxy || m == integrations.ModeVM
}

// pastedSource reports whether src is a token the user may paste for kind; oauth tokens only come from the sign-in.
func pastedSource(kind integrations.Kind, src integrations.Source) bool {
	spec, ok := integrations.Kinds[kind]
	return ok && src != integrations.SourceOAuth && slices.Contains(spec.Sources, src)
}

// providerError maps verifier and OAuth errors to fixed messages; their texts name only kind and HTTP status.
func providerError(w http.ResponseWriter, err error, rejected string) {
	switch {
	case errors.Is(err, integrations.ErrRejected), errors.Is(err, integrations.ErrInvalidGrant):
		slog.Info("integration provider refused", "err", err)
		writeError(w, http.StatusBadRequest, rejected)
	case errors.Is(err, integrations.ErrUnreachable):
		slog.Warn("integration provider unreachable", "err", err)
		writeError(w, http.StatusBadGateway, "provider unreachable")
	default:
		serverError(w, "integration provider", err)
	}
}

func (h *api) verify(w http.ResponseWriter, r *http.Request, kind integrations.Kind, src integrations.Source, raw string) (string, integrations.Account, bool) {
	token, err := integrations.NormalizeToken(raw)
	if err != nil {
		writeError(w, http.StatusBadRequest, "invalid token")
		return "", integrations.Account{}, false
	}
	acc, err := h.ig.Verifier.Verify(r.Context(), kind, src, token)
	if err != nil {
		providerError(w, err, "verification failed: provider rejected the token")
		return "", integrations.Account{}, false
	}
	return token, acc, true
}

// verifyADC checks the pasted ADC file and quota project locally, then refreshes it at Google, which proves the grant works, and reads the email.
func (h *api) verifyADC(w http.ResponseWriter, r *http.Request, raw string, quotaProject *string) (store.IntegrationSecret, string, string, bool) {
	adc, err := integrations.ParseADC(raw)
	if err != nil {
		writeError(w, http.StatusBadRequest, "invalid token")
		return store.IntegrationSecret{}, "", "", false
	}
	project := adc.QuotaProject
	if quotaProject != nil {
		project = *quotaProject
	}
	if !integrations.ValidQuotaProject(project) {
		writeError(w, http.StatusBadRequest, store.ErrInvalidQuotaProject.Error())
		return store.IntegrationSecret{}, "", "", false
	}
	blob := adc.Marshal()
	t, err := h.ig.Google.Refresh(r.Context(), blob)
	if err != nil {
		providerError(w, err, "verification failed: provider rejected the token")
		return store.IntegrationSecret{}, "", "", false
	}
	email, err := h.ig.Google.Email(r.Context(), t.Access)
	if err != nil {
		providerError(w, err, "verification failed: provider rejected the token")
		return store.IntegrationSecret{}, "", "", false
	}
	return store.IntegrationSecret{Token: t.Access, Refresh: blob, AccessExpiresAt: &t.ExpiresAt}, email, project, true
}

// loadIntegration loads id within account; an integration of another account is not found.
func (h *api) loadIntegration(w http.ResponseWriter, r *http.Request, account, id uuid.UUID) (store.Integration, bool) {
	v, err := h.store.Integration(r.Context(), account, id)
	if errors.Is(err, store.ErrNotFound) {
		writeError(w, http.StatusNotFound, "not found")
		return store.Integration{}, false
	} else if err != nil {
		serverError(w, "integration", err)
		return store.Integration{}, false
	}
	return v, true
}

func (h *api) authorizeIntegration(w http.ResponseWriter, r *http.Request, action string, v store.Integration) bool {
	return h.authorize(w, r, v.AccountID, action, integrationID(v), resourceContext(v.Tags, v.CreatedBy))
}

// integrationFromPath loads {id} within {account} and authorizes action on it.
func (h *api) integrationFromPath(w http.ResponseWriter, r *http.Request, action string) (store.Integration, bool) {
	acc, ok := h.accountFromPath(w, r)
	if !ok {
		return store.Integration{}, false
	}
	id, ok := pathID(w, r, "id")
	if !ok {
		return store.Integration{}, false
	}
	v, ok := h.loadIntegration(w, r, acc.ID, id)
	return v, ok && h.authorizeIntegration(w, r, action, v)
}

// integrationConflict refuses a second integration of kind with the same owner, or both without one, in account.
func (h *api) integrationConflict(w http.ResponseWriter, r *http.Request, account uuid.UUID, kind integrations.Kind, tags map[string]string) bool {
	list, err := h.store.Integrations(r.Context(), account)
	if err != nil {
		serverError(w, "integrations", err)
		return true
	}
	// ponytail: checked here, not by an index, so two concurrent creates can both pass; a partial unique index if that matters.
	if slices.ContainsFunc(list, func(v store.Integration) bool {
		return v.Kind == kind && v.Tags[store.OwnerTag] == tags[store.OwnerTag]
	}) {
		writeError(w, http.StatusConflict, store.ErrConflict.Error())
		return true
	}
	return false
}

// findAccount returns v's account id, or writes 404 when v has no such account.
func (h *api) findAccount(w http.ResponseWriter, r *http.Request, v store.Integration, id uuid.UUID) (store.IntegrationAccount, bool) {
	list, err := h.store.IntegrationAccounts(r.Context(), v.AccountID, v.ID)
	if err != nil {
		serverError(w, "integration accounts", err)
		return store.IntegrationAccount{}, false
	}
	if i := slices.IndexFunc(list, func(a store.IntegrationAccount) bool { return a.ID == id }); i >= 0 {
		return list[i], true
	}
	writeError(w, http.StatusNotFound, "not found")
	return store.IntegrationAccount{}, false
}

// accountByID loads an account and its integration within account from the account id alone.
func (h *api) accountByID(w http.ResponseWriter, r *http.Request, account, id uuid.UUID) (store.Integration, store.IntegrationAccount, bool) {
	all, err := h.store.AccountIntegrationAccounts(r.Context(), account)
	if err != nil {
		serverError(w, "integration accounts", err)
		return store.Integration{}, store.IntegrationAccount{}, false
	}
	for integration, list := range all {
		for _, a := range list {
			if a.ID == id {
				v, ok := h.loadIntegration(w, r, account, integration)
				return v, a, ok
			}
		}
	}
	writeError(w, http.StatusNotFound, "not found")
	return store.Integration{}, store.IntegrationAccount{}, false
}

func (h *api) writableIntegrationFromPath(w http.ResponseWriter, r *http.Request) (store.Integration, bool) {
	return h.integrationFromPath(w, r, "integrations:integration:set")
}

func (h *api) integrationAccountFromPath(w http.ResponseWriter, r *http.Request) (store.Integration, store.IntegrationAccount, bool) {
	v, ok := h.writableIntegrationFromPath(w, r)
	if !ok {
		return v, store.IntegrationAccount{}, false
	}
	id, ok := pathID(w, r, "accountId")
	if !ok {
		return v, store.IntegrationAccount{}, false
	}
	a, ok := h.findAccount(w, r, v, id)
	return v, a, ok
}

func (h *api) listIntegrations(w http.ResponseWriter, r *http.Request) {
	acc, ok := h.accountFromPath(w, r)
	if !ok {
		return
	}
	ctx := r.Context()
	list, err := h.store.Integrations(ctx, acc.ID)
	if err != nil {
		serverError(w, "integrations", err)
		return
	}
	accounts, err := h.store.AccountIntegrationAccounts(ctx, acc.ID)
	if err != nil {
		serverError(w, "integration accounts", err)
		return
	}
	type usageJSON struct {
		FiveHourPct      *float64   `json:"fiveHourPct"`
		FiveHourResetsAt *time.Time `json:"fiveHourResetsAt"`
		WeekPct          *float64   `json:"weekPct"`
		WeekResetsAt     *time.Time `json:"weekResetsAt"`
		LimitedUntil     *time.Time `json:"limitedUntil"`
		Source           string     `json:"source"`
		At               *time.Time `json:"at"`
	}
	type accountJSON struct {
		ID        uuid.UUID           `json:"id"`
		Account   string              `json:"account"`
		Source    integrations.Source `json:"source"`
		Position  int                 `json:"position"`
		Active    bool                `json:"active"`
		Status    string              `json:"status"`
		LastError string              `json:"lastError"`
		Usage     usageJSON           `json:"usage"`
	}
	type switchJSON struct {
		At     time.Time  `json:"at"`
		FromID *uuid.UUID `json:"fromId"`
		From   string     `json:"from"`
		ToID   *uuid.UUID `json:"toId"`
		To     string     `json:"to"`
	}
	type integrationJSON struct {
		ID                uuid.UUID           `json:"id"`
		Kind              integrations.Kind   `json:"kind"`
		Source            integrations.Source `json:"source"`
		AccountID         uuid.UUID           `json:"accountId"`
		Tags              map[string]string   `json:"tags"`
		Mode              integrations.Mode   `json:"mode"`
		Account           string              `json:"account"`
		Scopes            string              `json:"scopes"`
		ProviderExpiresAt *time.Time          `json:"providerExpiresAt"`
		Status            string              `json:"status"`
		LastError         string              `json:"lastError"`
		WasInVM           bool                `json:"wasInVm"`
		UpdatedAt         time.Time           `json:"updatedAt"`
		CanEdit           bool                `json:"canEdit"`
		CanDelete         bool                `json:"canDelete"`
		CanUse            bool                `json:"canUse"`
		Accounts          []accountJSON       `json:"accounts,omitempty"`
		LastSwitch        *switchJSON         `json:"lastSwitch"`
		AutoSwitch        bool                `json:"autoSwitch"`
		QuotaProject      *string             `json:"quotaProject,omitempty"`
	}
	out := []integrationJSON{}
	for _, v := range list {
		id, rc := integrationID(v), resourceContext(v.Tags, v.CreatedBy)
		if !h.can(r, acc.ID, "integrations:integration:read", id, rc) {
			continue
		}
		j := integrationJSON{ID: v.ID, Kind: v.Kind, Source: v.Source, AccountID: v.AccountID, Tags: v.Tags, Mode: v.Mode, Account: v.Account, Scopes: v.ScopesInfo,
			ProviderExpiresAt: v.ProviderExpiresAt, Status: v.Status, LastError: v.LastError, WasInVM: v.WasInVM, UpdatedAt: v.UpdatedAt, AutoSwitch: v.AutoSwitch,
			CanEdit:   h.can(r, acc.ID, "integrations:integration:set", id, rc),
			CanDelete: h.can(r, acc.ID, "integrations:integration:delete", id, rc),
			CanUse:    h.can(r, acc.ID, "integrations:integration:use", id, rc)}
		if v.Kind == integrations.GCloud {
			j.QuotaProject = &v.QuotaProject
		}
		emails := map[uuid.UUID]string{}
		for _, a := range accounts[v.ID] {
			u := a.Usage
			j.Accounts = append(j.Accounts, accountJSON{ID: a.ID, Account: a.Account, Source: a.Source, Position: a.Position, Active: a.Active,
				Status: a.Status, LastError: a.LastError, Usage: usageJSON{FiveHourPct: u.FiveHourPct, FiveHourResetsAt: u.FiveHourResetsAt,
					WeekPct: u.WeekPct, WeekResetsAt: u.WeekResetsAt, LimitedUntil: a.LimitedUntil, Source: u.Source, At: u.At}})
			emails[a.ID] = a.Account
		}
		if v.LastSwitchAt != nil {
			// A removed account keeps its id here but loses its email.
			s := switchJSON{At: *v.LastSwitchAt, FromID: v.LastSwitchFrom, ToID: v.LastSwitchTo}
			if s.FromID != nil {
				s.From = emails[*s.FromID]
			}
			if s.ToID != nil {
				s.To = emails[*s.ToID]
			}
			j.LastSwitch = &s
		}
		out = append(out, j)
	}
	writeJSON(w, http.StatusOK, map[string]any{"integrations": out})
}

func (h *api) connectIntegration(w http.ResponseWriter, r *http.Request) {
	acc, ok := h.accountFromPath(w, r)
	if !ok {
		return
	}
	var body struct {
		Kind         integrations.Kind
		Source       integrations.Source
		Tags         map[string]string
		Mode         integrations.Mode
		Token        string
		DryRun       bool
		QuotaProject *string
	}
	if !readJSON(w, r, &body) {
		return
	}
	if body.Mode == "" {
		body.Mode = integrations.ModeProxy
	}
	switch {
	case !pastedSource(body.Kind, body.Source):
		writeError(w, http.StatusBadRequest, "invalid kind or source")
		return
	case !validMode(body.Mode):
		writeError(w, http.StatusBadRequest, "invalid mode")
		return
	case body.Kind == integrations.GCloud && body.Mode != integrations.ModeProxy:
		writeError(w, http.StatusBadRequest, gcloudProxyOnly)
		return
	}
	if err := validateTags(body.Tags); err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	if !h.authorize(w, r, acc.ID, "integrations:integration:set", policy.NewID("integrations", acc.ID, "integration", "-"), requestTagContext(nil, body.Tags)) {
		return
	}
	p, _ := auth.PrincipalFrom(r.Context())
	tags := ownTags(body.Kind, body.Tags, p.User.ID)
	if h.integrationConflict(w, r, acc.ID, body.Kind, tags) {
		return
	}
	var sec store.IntegrationSecret
	var pacc integrations.Account
	var project string
	if body.Kind == integrations.GCloud {
		sec, pacc.Name, project, ok = h.verifyADC(w, r, body.Token, body.QuotaProject)
	} else {
		sec.Token, pacc, ok = h.verify(w, r, body.Kind, body.Source, body.Token)
	}
	if !ok {
		return
	}
	if body.DryRun {
		writeJSON(w, http.StatusOK, map[string]any{"account": pacc.Name})
		return
	}
	v := store.Integration{OrgID: acc.OrgID, AccountID: acc.ID, Tags: tags, Kind: body.Kind, Source: body.Source, Mode: body.Mode,
		Account: pacc.Name, ScopesInfo: pacc.Scopes, ProviderExpiresAt: pacc.ExpiresAt, CreatedBy: p.User.ID, QuotaProject: project}
	if !h.commit(w, r, func(tx *store.Store) error {
		var err error
		if v, err = tx.CreateIntegration(r.Context(), v, sec); err != nil {
			return err
		}
		return tx.Audit(r.Context(), createdAudit(r, v))
	}) {
		return
	}
	h.fleet.NotifyOrg(acc.OrgID)
	writeJSON(w, http.StatusCreated, map[string]any{"id": v.ID, "account": v.Account})
}

func createdAudit(r *http.Request, v store.Integration) store.AuditEntry {
	e := integrationAudit(r, store.ActionIntegrationSet, v)
	e.Details["created"] = true
	if len(v.Tags) > 0 {
		e.Details["tags"] = v.Tags
	}
	return e
}

func (h *api) replaceIntegrationToken(w http.ResponseWriter, r *http.Request) {
	old, ok := h.writableIntegrationFromPath(w, r)
	if !ok {
		return
	}
	var body struct {
		Token        string
		Source       *integrations.Source
		QuotaProject *string
	}
	if !readJSON(w, r, &body) {
		return
	}
	src := old.Source
	if body.Source != nil {
		src = *body.Source
	}
	if !pastedSource(old.Kind, src) {
		writeError(w, http.StatusBadRequest, "invalid source")
		return
	}
	p, _ := auth.PrincipalFrom(r.Context())
	v := old
	var sec store.IntegrationSecret
	if old.Kind == integrations.GCloud {
		if body.QuotaProject == nil {
			body.QuotaProject = &old.QuotaProject
		}
		sec, v.Account, v.QuotaProject, ok = h.verifyADC(w, r, body.Token, body.QuotaProject)
	} else {
		var acc integrations.Account
		sec.Token, acc, ok = h.verify(w, r, old.Kind, src, body.Token)
		v.Account, v.ScopesInfo, v.ProviderExpiresAt = acc.Name, acc.Scopes, acc.ExpiresAt
	}
	if !ok {
		return
	}
	v.Source, v.UpdatedBy = src, p.User.ID
	if !h.commitReplace(w, r, old, v, sec) {
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"account": v.Account})
}

func (h *api) commitReplace(w http.ResponseWriter, r *http.Request, old, v store.Integration, sec store.IntegrationSecret) bool {
	if !h.commit(w, r, func(tx *store.Store) error {
		if err := tx.ReplaceIntegrationToken(r.Context(), old, v, sec); err != nil {
			return err
		}
		if v.QuotaProject != old.QuotaProject {
			if err := tx.SetIntegrationQuotaProject(r.Context(), old, v.QuotaProject, v.UpdatedBy); err != nil {
				return err
			}
		}
		e := integrationAudit(r, store.ActionIntegrationSet, v)
		e.Details["replaced"] = true
		return tx.Audit(r.Context(), e)
	}) {
		return false
	}
	h.fleet.NotifyOrg(old.OrgID)
	return true
}

func (h *api) setIntegrationMode(w http.ResponseWriter, r *http.Request) {
	old, ok := h.writableIntegrationFromPath(w, r)
	if !ok {
		return
	}
	var body struct {
		Mode         integrations.Mode
		AutoSwitch   *bool
		QuotaProject *string
	}
	if !readJSON(w, r, &body) {
		return
	}
	switch {
	case (body.Mode != "" || (body.AutoSwitch == nil && body.QuotaProject == nil)) && !validMode(body.Mode):
		writeError(w, http.StatusBadRequest, "invalid mode")
		return
	case body.AutoSwitch != nil && old.Kind != integrations.Claude:
		writeError(w, http.StatusBadRequest, "not a claude integration")
		return
	case body.Mode != "" && old.Kind == integrations.GCloud:
		writeError(w, http.StatusBadRequest, gcloudProxyOnly)
		return
	case body.QuotaProject != nil && old.Kind != integrations.GCloud:
		writeError(w, http.StatusBadRequest, "not a gcloud integration")
		return
	case body.QuotaProject != nil && !integrations.ValidQuotaProject(*body.QuotaProject):
		writeError(w, http.StatusBadRequest, store.ErrInvalidQuotaProject.Error())
		return
	}
	p, _ := auth.PrincipalFrom(r.Context())
	v := old
	if !h.commit(w, r, func(tx *store.Store) error {
		if body.Mode != "" {
			v.Mode = body.Mode
			if err := tx.SetIntegrationMode(r.Context(), old, body.Mode, p.User.ID); err != nil {
				return err
			}
			a := integrationAudit(r, store.ActionIntegrationSet, v)
			a.Details["previousMode"] = old.Mode
			if err := tx.Audit(r.Context(), a); err != nil {
				return err
			}
		}
		if body.QuotaProject != nil {
			v.QuotaProject = *body.QuotaProject
			if err := tx.SetIntegrationQuotaProject(r.Context(), old, v.QuotaProject, p.User.ID); err != nil {
				return err
			}
			a := integrationAudit(r, store.ActionIntegrationSet, v)
			a.Details["action"], a.Details["quotaProject"] = "quota-project", v.QuotaProject
			if err := tx.Audit(r.Context(), a); err != nil {
				return err
			}
		}
		if body.AutoSwitch == nil {
			return nil
		}
		v.AutoSwitch = *body.AutoSwitch
		if err := tx.SetIntegrationAutoSwitch(r.Context(), old, v.AutoSwitch, p.User.ID); err != nil {
			return err
		}
		a := integrationAudit(r, store.ActionIntegrationSet, v)
		a.Details["action"], a.Details["autoSwitch"] = "auto-switch", v.AutoSwitch
		return tx.Audit(r.Context(), a)
	}) {
		return
	}
	h.fleet.NotifyOrg(old.OrgID)
	w.WriteHeader(http.StatusNoContent)
}

func (h *api) deleteIntegration(w http.ResponseWriter, r *http.Request) {
	v, ok := h.integrationFromPath(w, r, "integrations:integration:delete")
	if !ok {
		return
	}
	if !h.commit(w, r, func(tx *store.Store) error {
		if err := tx.DeleteIntegration(r.Context(), v); err != nil {
			return err
		}
		return tx.Audit(r.Context(), integrationAudit(r, store.ActionIntegrationDelete, v))
	}) {
		return
	}
	h.fleet.NotifyOrg(v.OrgID)
	w.WriteHeader(http.StatusNoContent)
}

func (h *api) setIntegrationTags(w http.ResponseWriter, r *http.Request) {
	acc, ok := h.accountFromPath(w, r)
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
	id, ok := pathID(w, r, "id")
	if !ok {
		return
	}
	v, ok := h.loadIntegration(w, r, acc.ID, id)
	if !ok || !h.authorize(w, r, acc.ID, "integrations:integration:tag", integrationID(v), requestTagContext(resourceContext(v.Tags, v.CreatedBy), body.Tags)) {
		return
	}
	tags := maps.Clone(body.Tags)
	if tags == nil {
		tags = map[string]string{}
	}
	// Reserved tags, the owner above all, are the hub's; a client can neither set nor drop them.
	for k, val := range v.Tags {
		if strings.HasPrefix(k, "obs:") {
			tags[k] = val
		}
	}
	if !h.commit(w, r, func(tx *store.Store) error {
		var err error
		if v, err = tx.SetIntegrationTags(r.Context(), acc.ID, v.ID, tags); err != nil {
			return err
		}
		e := integrationAudit(r, "integration:tag", v)
		e.Details["tags"] = tags
		return tx.Audit(r.Context(), e)
	}) {
		return
	}
	h.fleet.NotifyOrg(acc.OrgID)
	writeJSON(w, http.StatusOK, map[string]any{"id": v.ID, "tags": v.Tags})
}

func (h *api) startClaudeSignIn(w http.ResponseWriter, r *http.Request) {
	acc, ok := h.accountFromPath(w, r)
	if !ok {
		return
	}
	var body struct {
		Mode             integrations.Mode
		Tags             map[string]string
		ReplaceID        *uuid.UUID
		AddToID          *uuid.UUID
		ReplaceAccountID *uuid.UUID
	}
	if !readJSON(w, r, &body) {
		return
	}
	if (body.ReplaceID != nil && body.AddToID != nil) || (body.ReplaceID != nil && body.ReplaceAccountID != nil) || (body.AddToID != nil && body.ReplaceAccountID != nil) {
		writeError(w, http.StatusBadRequest, "replaceId, addToId and replaceAccountId exclude each other")
		return
	}
	si := signIn{Mode: body.Mode}
	if si.Mode == "" {
		si.Mode = integrations.ModeProxy
	}
	p, _ := auth.PrincipalFrom(r.Context())
	var target store.Integration
	switch {
	case body.ReplaceID != nil:
		target, ok = h.loadIntegration(w, r, acc.ID, *body.ReplaceID)
		si.ReplaceID = &target.ID
	case body.ReplaceAccountID != nil:
		var a store.IntegrationAccount
		target, a, ok = h.accountByID(w, r, acc.ID, *body.ReplaceAccountID)
		si.ReplaceAccountID = &a.ID
	case body.AddToID != nil:
		target, ok = h.loadIntegration(w, r, acc.ID, *body.AddToID)
		si.AddToID = &target.ID
	default:
		if !validMode(si.Mode) {
			writeError(w, http.StatusBadRequest, "invalid mode")
			return
		}
		if err := validateTags(body.Tags); err != nil {
			writeError(w, http.StatusBadRequest, err.Error())
			return
		}
		si.Tags = body.Tags
		// Refuse before the user signs in rather than with a conflict at finish.
		ok = h.authorizeNewSignIn(w, r, acc.ID, si.Tags) && !h.integrationConflict(w, r, acc.ID, integrations.Claude, ownTags(integrations.Claude, si.Tags, p.User.ID))
	}
	if !ok || (target.ID != uuid.Nil && !h.authorizeIntegration(w, r, "integrations:integration:set", target)) {
		return
	}
	if si.ReplaceID != nil && target.Kind != integrations.Claude {
		writeError(w, http.StatusBadRequest, "not a claude integration")
		return
	}
	if si.AddToID != nil && !multiAccountAllowed(w, target) {
		return
	}
	state, challenge, err := h.signIns.Start(p.User.ID, acc.ID, si)
	if errors.Is(err, integrations.ErrTooManySignIns) {
		writeError(w, http.StatusTooManyRequests, "too many pending sign-ins")
		return
	} else if err != nil {
		serverError(w, "start sign-in", err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"url": h.ig.OAuth.AuthorizeURL(state, challenge), "state": state})
}

func (h *api) authorizeNewSignIn(w http.ResponseWriter, r *http.Request, account uuid.UUID, tags map[string]string) bool {
	return h.authorize(w, r, account, "integrations:integration:set", policy.NewID("integrations", account, "integration", "-"), requestTagContext(nil, tags))
}

func (h *api) finishClaudeSignIn(w http.ResponseWriter, r *http.Request) {
	acc, ok := h.accountFromPath(w, r)
	if !ok {
		return
	}
	var body struct{ State, Code string }
	if !readJSON(w, r, &body) {
		return
	}
	// The provider's callback page shows "code#state"; only the code goes to the token endpoint.
	code, codeState, hasState := strings.Cut(strings.TrimSpace(body.Code), "#")
	if body.State == "" || code == "" || len(body.Code) > 4096 {
		writeError(w, http.StatusBadRequest, "invalid code")
		return
	}
	if hasState && subtle.ConstantTimeCompare([]byte(codeState), []byte(body.State)) != 1 {
		writeError(w, http.StatusBadRequest, "code does not belong to this sign-in")
		return
	}
	p, _ := auth.PrincipalFrom(r.Context())
	verifier, si, ok := h.signIns.Take(body.State, p.User.ID, acc.ID)
	if !ok {
		writeError(w, http.StatusBadRequest, "sign-in expired, start again")
		return
	}
	var old store.Integration
	var replaceAccount store.IntegrationAccount
	switch {
	case si.ReplaceID != nil:
		old, ok = h.loadIntegration(w, r, acc.ID, *si.ReplaceID)
	case si.AddToID != nil:
		old, ok = h.loadIntegration(w, r, acc.ID, *si.AddToID)
	case si.ReplaceAccountID != nil:
		old, replaceAccount, ok = h.accountByID(w, r, acc.ID, *si.ReplaceAccountID)
	default:
		ok = h.authorizeNewSignIn(w, r, acc.ID, si.Tags)
	}
	// The caller's rights may have changed since the sign-in started.
	if !ok || (old.ID != uuid.Nil && !h.authorizeIntegration(w, r, "integrations:integration:set", old)) {
		return
	}
	t, err := h.ig.OAuth.Exchange(r.Context(), code, body.State, verifier)
	if err != nil {
		providerError(w, err, "sign-in failed: provider rejected the code")
		return
	}
	if t.Refresh == "" {
		writeError(w, http.StatusBadGateway, "provider returned no refresh token")
		return
	}
	access, err := integrations.NormalizeToken(t.Access)
	if err != nil {
		writeError(w, http.StatusBadGateway, "provider returned an invalid token")
		return
	}
	sec := store.IntegrationSecret{Token: access, Refresh: t.Refresh, AccessExpiresAt: &t.ExpiresAt}
	switch {
	case si.AddToID != nil:
		h.commitAddAccount(w, r, old, store.IntegrationAccount{Source: integrations.SourceOAuth, Account: t.Email, CreatedBy: p.User.ID}, sec)
		return
	case si.ReplaceAccountID != nil:
		h.commitReplaceAccount(w, r, old, replaceAccount, integrations.SourceOAuth, t.Email, sec)
		return
	}
	if si.ReplaceID != nil {
		v := old
		v.Source, v.Account, v.ScopesInfo, v.ProviderExpiresAt, v.UpdatedBy = integrations.SourceOAuth, t.Email, "", nil, p.User.ID
		if !h.commitReplace(w, r, old, v, sec) {
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"id": v.ID, "account": v.Account})
		return
	}
	v := store.Integration{OrgID: acc.OrgID, AccountID: acc.ID, Tags: ownTags(integrations.Claude, si.Tags, p.User.ID), Kind: integrations.Claude,
		Source: integrations.SourceOAuth, Mode: si.Mode, Account: t.Email, CreatedBy: p.User.ID}
	if !h.commit(w, r, func(tx *store.Store) error {
		var err error
		if v, err = tx.CreateIntegration(r.Context(), v, sec); err != nil {
			return err
		}
		return tx.Audit(r.Context(), createdAudit(r, v))
	}) {
		return
	}
	h.fleet.NotifyOrg(acc.OrgID)
	writeJSON(w, http.StatusCreated, map[string]any{"id": v.ID, "account": v.Account})
}

func (h *api) addIntegrationAccount(w http.ResponseWriter, r *http.Request) {
	v, ok := h.writableIntegrationFromPath(w, r)
	if !ok || !multiAccountAllowed(w, v) {
		return
	}
	var body struct {
		Source integrations.Source
		Token  string
	}
	if !readJSON(w, r, &body) {
		return
	}
	if !pastedSource(v.Kind, body.Source) {
		writeError(w, http.StatusBadRequest, "invalid source")
		return
	}
	token, acc, ok := h.verify(w, r, v.Kind, body.Source, body.Token)
	if !ok {
		return
	}
	p, _ := auth.PrincipalFrom(r.Context())
	h.commitAddAccount(w, r, v, store.IntegrationAccount{Source: body.Source, Account: acc.Name, CreatedBy: p.User.ID}, store.IntegrationSecret{Token: token})
}

func (h *api) commitAddAccount(w http.ResponseWriter, r *http.Request, v store.Integration, a store.IntegrationAccount, sec store.IntegrationSecret) {
	if !h.commit(w, r, func(tx *store.Store) error {
		var err error
		if a, err = tx.AddIntegrationAccount(r.Context(), v, a, sec); err != nil {
			return err
		}
		return tx.Audit(r.Context(), accountAudit(r, "account-add", v, a))
	}) {
		return
	}
	h.fleet.NotifyOrg(v.OrgID)
	writeJSON(w, http.StatusCreated, map[string]any{"id": a.ID, "integrationId": v.ID, "account": a.Account})
}

func (h *api) replaceAccountToken(w http.ResponseWriter, r *http.Request) {
	v, a, ok := h.integrationAccountFromPath(w, r)
	if !ok {
		return
	}
	var body struct {
		Source integrations.Source
		Token  string
	}
	if !readJSON(w, r, &body) {
		return
	}
	if !pastedSource(v.Kind, body.Source) {
		writeError(w, http.StatusBadRequest, "invalid source")
		return
	}
	token, acc, ok := h.verify(w, r, v.Kind, body.Source, body.Token)
	if !ok {
		return
	}
	h.commitReplaceAccount(w, r, v, a, body.Source, acc.Name, store.IntegrationSecret{Token: token})
}

func (h *api) commitReplaceAccount(w http.ResponseWriter, r *http.Request, v store.Integration, a store.IntegrationAccount, src integrations.Source, email string,
	sec store.IntegrationSecret) {
	p, _ := auth.PrincipalFrom(r.Context())
	if !h.commit(w, r, func(tx *store.Store) error {
		if err := tx.ReplaceAccountToken(r.Context(), a, src, email, sec, p.User.ID); err != nil {
			return err
		}
		a.Source, a.Account = src, email
		return tx.Audit(r.Context(), accountAudit(r, "account-replace", v, a))
	}) {
		return
	}
	h.fleet.NotifyOrg(v.OrgID)
	writeJSON(w, http.StatusOK, map[string]any{"id": a.ID, "integrationId": v.ID, "account": email})
}

func (h *api) activateIntegrationAccount(w http.ResponseWriter, r *http.Request) {
	v, a, ok := h.integrationAccountFromPath(w, r)
	if !ok {
		return
	}
	p, _ := auth.PrincipalFrom(r.Context())
	if !h.commit(w, r, func(tx *store.Store) error {
		if err := tx.ActivateAccount(r.Context(), a, true, p.User.ID); err != nil {
			return err
		}
		return tx.Audit(r.Context(), accountAudit(r, "account-activate", v, a))
	}) {
		return
	}
	h.fleet.NotifyOrg(v.OrgID)
	w.WriteHeader(http.StatusNoContent)
}

func (h *api) orderIntegrationAccounts(w http.ResponseWriter, r *http.Request) {
	v, ok := h.writableIntegrationFromPath(w, r)
	if !ok {
		return
	}
	var body struct{ IDs []uuid.UUID }
	if !readJSON(w, r, &body) {
		return
	}
	p, _ := auth.PrincipalFrom(r.Context())
	if !h.commit(w, r, func(tx *store.Store) error {
		if err := tx.ReorderAccounts(r.Context(), v, body.IDs, p.User.ID); err != nil {
			return err
		}
		e := integrationAudit(r, store.ActionIntegrationSet, v)
		e.Details["action"], e.Details["order"] = "account-order", body.IDs
		return tx.Audit(r.Context(), e)
	}) {
		return
	}
	h.fleet.NotifyOrg(v.OrgID)
	w.WriteHeader(http.StatusNoContent)
}

func (h *api) deleteIntegrationAccount(w http.ResponseWriter, r *http.Request) {
	v, a, ok := h.integrationAccountFromPath(w, r)
	if !ok {
		return
	}
	p, _ := auth.PrincipalFrom(r.Context())
	// Removing the last account deletes the integration, so it needs the delete right too.
	mayDelete := h.can(r, v.AccountID, "integrations:integration:delete", integrationID(v), resourceContext(v.Tags, v.CreatedBy))
	if !h.commit(w, r, func(tx *store.Store) error {
		a.UpdatedBy = p.User.ID
		last, err := tx.DeleteIntegrationAccount(r.Context(), a)
		if err != nil {
			return err
		}
		e := accountAudit(r, "account-remove", v, a)
		if last {
			if !mayDelete {
				return errForbidden
			}
			e.Action = store.ActionIntegrationDelete
		}
		return tx.Audit(r.Context(), e)
	}) {
		return
	}
	h.fleet.NotifyOrg(v.OrgID)
	w.WriteHeader(http.StatusNoContent)
}

func (h *api) vmIntegrations(w http.ResponseWriter, r *http.Request) {
	v, ok := h.vmFromPath(w, r, "compute:vm:read")
	if !ok {
		return
	}
	ctx := r.Context()
	res, err := h.store.ResolveVMIntegrations(ctx, v, fleet.MayUse(h.iam, v))
	if err != nil {
		serverError(w, "vm integrations", err)
		return
	}
	type lineJSON struct {
		Kind integrations.Kind `json:"kind"`
		ID   *uuid.UUID        `json:"id,omitempty"`
		Mode integrations.Mode `json:"mode,omitempty"`
	}
	out := []lineJSON{}
	for _, ri := range res {
		j := lineJSON{Kind: ri.Kind}
		if h.can(r, ri.AccountID, "integrations:integration:read", integrationID(ri.Integration), resourceContext(ri.Tags, ri.CreatedBy)) {
			j.ID, j.Mode = &ri.ID, ri.Mode
		}
		out = append(out, j)
	}
	writeJSON(w, http.StatusOK, map[string]any{"integrations": out})
}
