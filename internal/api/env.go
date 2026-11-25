package api

import (
	"errors"
	"net/http"
	"regexp"
	"slices"
	"time"

	"github.com/google/uuid"

	"github.com/asterism-dev/observatory/internal/auth"
	"github.com/asterism-dev/observatory/internal/authz"
	"github.com/asterism-dev/observatory/internal/egress"
	"github.com/asterism-dev/observatory/internal/fleet"
	"github.com/asterism-dev/observatory/internal/policy"
	"github.com/asterism-dev/observatory/internal/store"
)

var envNamePattern = regexp.MustCompile(`^[A-Z_][A-Z0-9_]*$`)

const maxEnvValue = 64 << 10

func validEnvName(s string) bool { return len(s) <= 128 && envNamePattern.MatchString(s) }

func validEnvKind(k store.EnvKind) bool { return k == store.EnvPlain || k == store.EnvSecret }

func envObject(scope store.EnvScope, owner *uuid.UUID) string {
	switch scope {
	case store.EnvScopeTeam:
		return authz.TeamEnvObject(*owner)
	case store.EnvScopeUser:
		return authz.UserEnvObject(*owner)
	}
	return authz.ObjEnv
}

func envID(v store.EnvVar) policy.ID {
	return policy.NewID("secrets", v.AccountID, "env", v.ID.String())
}

func envAudit(r *http.Request, action string, v store.EnvVar) store.AuditEntry {
	e := auditEntry(r, &v.OrgID, action, envID(v).String(), store.ResultAllowed)
	e.Details = map[string]any{"name": v.Name, "kind": v.Kind}
	if len(v.Hosts) > 0 {
		e.Details["hosts"] = v.Hosts
	}
	return e
}

type envJSON struct {
	ID        uuid.UUID         `json:"id"`
	Name      string            `json:"name"`
	Kind      store.EnvKind     `json:"kind"`
	AccountID uuid.UUID         `json:"accountId"`
	Tags      map[string]string `json:"tags"`
	Value     *string           `json:"value,omitempty"`
	Hosts     []string          `json:"hosts"`
	UpdatedAt time.Time         `json:"updatedAt"`
	UpdatedBy refJSON           `json:"updatedBy"`
	CanEdit   bool              `json:"canEdit"`
	CanDelete bool              `json:"canDelete"`
}

func (h *api) listEnv(w http.ResponseWriter, r *http.Request) {
	acc, ok := h.accountFromPath(w, r)
	if !ok {
		return
	}
	ctx := r.Context()
	vars, err := h.store.EnvVars(ctx, acc.ID)
	if err != nil {
		serverError(w, "env vars", err)
		return
	}
	members, err := h.store.Members(ctx, acc.OrgID)
	if err != nil {
		serverError(w, "members", err)
		return
	}
	userNames := make(map[uuid.UUID]string, len(members))
	for _, mb := range members {
		userNames[mb.User.ID] = mb.User.Name
	}
	out := []envJSON{}
	for _, v := range vars {
		id, rc := envID(v), resourceContext(v.Tags, v.CreatedBy)
		if !h.can(r, acc.ID, "secrets:env:read", id, rc) {
			continue
		}
		j := envJSON{ID: v.ID, Name: v.Name, Kind: v.Kind, AccountID: v.AccountID, Tags: v.Tags, Hosts: append([]string{}, v.Hosts...), UpdatedAt: v.UpdatedAt,
			UpdatedBy: refJSON{v.UpdatedBy, userNames[v.UpdatedBy]},
			CanEdit:   h.can(r, acc.ID, "secrets:env:set", id, rc),
			CanDelete: h.can(r, acc.ID, "secrets:env:delete", id, rc)}
		// ponytail: one decrypt query per plain var; batch in the store if lists get large.
		if v.Kind == store.EnvPlain {
			val, err := h.store.EnvValue(ctx, v)
			if err != nil {
				serverError(w, "env value", err)
				return
			}
			j.Value = &val
		}
		out = append(out, j)
	}
	writeJSON(w, http.StatusOK, map[string]any{"vars": out})
}

// envTarget resolves a requested scope to its owner; user scope is always the caller's own.
func (h *api) envTarget(w http.ResponseWriter, r *http.Request, org uuid.UUID, scope store.EnvScope, teamID *uuid.UUID) (*uuid.UUID, bool) {
	switch scope {
	case store.EnvScopeOrg:
		return nil, true
	case store.EnvScopeUser:
		p, _ := auth.PrincipalFrom(r.Context())
		return &p.User.ID, true
	case store.EnvScopeTeam:
		if teamID != nil {
			_, err := h.store.Team(r.Context(), org, *teamID)
			if err == nil {
				return teamID, true
			}
			if !errors.Is(err, store.ErrNotFound) {
				serverError(w, "team", err)
				return nil, false
			}
		}
		writeError(w, http.StatusBadRequest, "invalid team")
		return nil, false
	}
	writeError(w, http.StatusBadRequest, "invalid scope")
	return nil, false
}

// envFromPath loads {id} within {account} and authorizes action on it; a variable of another account is not found.
func (h *api) envFromPath(w http.ResponseWriter, r *http.Request, action string) (store.EnvVar, bool) {
	acc, ok := h.accountFromPath(w, r)
	if !ok {
		return store.EnvVar{}, false
	}
	id, ok := pathID(w, r, "id")
	if !ok {
		return store.EnvVar{}, false
	}
	v, err := h.store.EnvVar(r.Context(), acc.ID, id)
	if errors.Is(err, store.ErrNotFound) {
		writeError(w, http.StatusNotFound, "not found")
		return store.EnvVar{}, false
	} else if err != nil {
		serverError(w, "env var", err)
		return store.EnvVar{}, false
	}
	return v, h.authorize(w, r, acc.ID, action, envID(v), resourceContext(v.Tags, v.CreatedBy))
}

func (h *api) createEnv(w http.ResponseWriter, r *http.Request) {
	acc, ok := h.accountFromPath(w, r)
	if !ok {
		return
	}
	var body struct {
		Name, Value string
		Kind        store.EnvKind
		Hosts       []string
		Tags        map[string]string
	}
	if !readJSON(w, r, &body) {
		return
	}
	hosts, err := egress.NormalizeHosts(body.Hosts)
	if err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	if err := validateTags(body.Tags); err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	switch {
	case !validEnvName(body.Name):
		writeError(w, http.StatusBadRequest, "invalid name")
		return
	case len(body.Value) > maxEnvValue:
		writeError(w, http.StatusBadRequest, "value too long")
		return
	case !validEnvKind(body.Kind):
		writeError(w, http.StatusBadRequest, "invalid kind")
		return
	}
	if !h.authorize(w, r, acc.ID, "secrets:env:set", policy.NewID("secrets", acc.ID, "env", "-"), requestTagContext(nil, body.Tags)) {
		return
	}
	p, _ := auth.PrincipalFrom(r.Context())
	v := store.EnvVar{OrgID: acc.OrgID, AccountID: acc.ID, Tags: body.Tags, Kind: body.Kind, Name: body.Name, Hosts: hosts, CreatedBy: p.User.ID}
	if !h.commit(w, r, func(tx *store.Store) error {
		var err error
		if v, err = tx.CreateEnvVar(r.Context(), v, body.Value); err != nil {
			return err
		}
		e := envAudit(r, store.ActionEnvSet, v)
		e.Details["created"] = true
		if len(v.Tags) > 0 {
			e.Details["tags"] = v.Tags
		}
		return tx.Audit(r.Context(), e)
	}) {
		return
	}
	h.fleet.NotifyOrg(acc.OrgID)
	writeJSON(w, http.StatusCreated, map[string]any{"id": v.ID})
}

func (h *api) updateEnv(w http.ResponseWriter, r *http.Request) {
	old, ok := h.envFromPath(w, r, "secrets:env:set")
	if !ok {
		return
	}
	v := old
	var body struct {
		Name, Value *string
		Kind        *store.EnvKind
		Hosts       *[]string
	}
	if !readJSON(w, r, &body) {
		return
	}
	if body.Hosts != nil {
		hosts, err := egress.NormalizeHosts(*body.Hosts)
		if err != nil {
			writeError(w, http.StatusBadRequest, err.Error())
			return
		}
		v.Hosts = hosts
	}
	if body.Name != nil {
		if !validEnvName(*body.Name) {
			writeError(w, http.StatusBadRequest, "invalid name")
			return
		}
		v.Name = *body.Name
	}
	if body.Value != nil && len(*body.Value) > maxEnvValue {
		writeError(w, http.StatusBadRequest, "value too long")
		return
	}
	if body.Kind != nil {
		if !validEnvKind(*body.Kind) {
			writeError(w, http.StatusBadRequest, "invalid kind")
			return
		}
		// Turning a secret into a plain var would make its value readable.
		if v.Kind == store.EnvSecret && *body.Kind == store.EnvPlain {
			writeError(w, http.StatusBadRequest, "a secret cannot become a plain variable")
			return
		}
		v.Kind = *body.Kind
	}
	p, _ := auth.PrincipalFrom(r.Context())
	v.UpdatedBy = p.User.ID
	if !h.commit(w, r, func(tx *store.Store) error {
		if err := tx.UpdateEnvVar(r.Context(), old, v, body.Value); err != nil {
			return err
		}
		e := envAudit(r, store.ActionEnvSet, v)
		e.Details["created"] = false
		if body.Hosts != nil {
			e.Details["hosts"] = append([]string{}, v.Hosts...)
		}
		return tx.Audit(r.Context(), e)
	}) {
		return
	}
	h.fleet.NotifyOrg(old.OrgID)
	w.WriteHeader(http.StatusNoContent)
}

func (h *api) setEnvTags(w http.ResponseWriter, r *http.Request) {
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
	v, err := h.store.EnvVar(r.Context(), acc.ID, id)
	if errors.Is(err, store.ErrNotFound) {
		writeError(w, http.StatusNotFound, "not found")
		return
	} else if err != nil {
		serverError(w, "env var", err)
		return
	}
	if !h.authorize(w, r, acc.ID, "secrets:env:tag", envID(v), requestTagContext(resourceContext(v.Tags, v.CreatedBy), body.Tags)) {
		return
	}
	if body.Tags == nil {
		body.Tags = map[string]string{}
	}
	if !h.commit(w, r, func(tx *store.Store) error {
		var err error
		if v, err = tx.SetEnvTags(r.Context(), acc.ID, v.ID, body.Tags); err != nil {
			return err
		}
		e := envAudit(r, "env:tag", v)
		e.Details["tags"] = body.Tags
		return tx.Audit(r.Context(), e)
	}) {
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"id": v.ID, "tags": v.Tags})
}

func (h *api) deleteEnv(w http.ResponseWriter, r *http.Request) {
	v, ok := h.envFromPath(w, r, "secrets:env:delete")
	if !ok {
		return
	}
	if !h.commit(w, r, func(tx *store.Store) error {
		if err := tx.DeleteEnvVar(r.Context(), v); err != nil {
			return err
		}
		return tx.Audit(r.Context(), envAudit(r, store.ActionEnvDelete, v))
	}) {
		return
	}
	h.fleet.NotifyOrg(v.OrgID)
	w.WriteHeader(http.StatusNoContent)
}

func (h *api) vmEgress(w http.ResponseWriter, r *http.Request) {
	v, ok := h.vmFromPath(w, r, "compute:vm:read")
	if !ok {
		return
	}
	ctx := r.Context()
	_, bound, err := h.store.ResolveVMEnv(ctx, v)
	if err != nil {
		serverError(w, "vm egress env", err)
		return
	}
	res, err := h.store.ResolveVMIntegrations(ctx, v, fleet.MayUse(h.iam, v))
	if err != nil {
		serverError(w, "vm egress integrations", err)
		return
	}
	ib, _ := fleet.IntegrationEntries(res)
	bound = append(bound, ib...)
	cas, err := h.store.EgressCAInfos(ctx, v.ID, time.Now())
	if err != nil {
		serverError(w, "vm egress cas", err)
		return
	}
	hostSet := map[string]bool{}
	for _, b := range bound {
		for _, host := range b.Hosts {
			hostSet[host] = true
		}
	}
	hosts := make([]string, 0, len(hostSet))
	for host := range hostSet {
		hosts = append(hosts, host)
	}
	slices.Sort(hosts)
	// The oldest CA is the one a long-running guest process may still hold.
	var notAfter *time.Time
	trustChanged := false
	if len(cas) > 0 {
		notAfter = &cas[0].NotAfter
		trustChanged = slices.ContainsFunc(hosts, func(host string) bool { return !slices.Contains(cas[0].Hosts, host) })
	}
	writeJSON(w, http.StatusOK, map[string]any{"secrets": len(bound), "hosts": hosts, "caNotAfter": notAfter, "trustChanged": trustChanged})
}
