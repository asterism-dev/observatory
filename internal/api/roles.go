package api

import (
	"net/http"
	"strings"

	"github.com/google/uuid"

	"github.com/asterism-dev/observatory/internal/auth"
	"github.com/asterism-dev/observatory/internal/authz"
	"github.com/asterism-dev/observatory/internal/policy"
	"github.com/asterism-dev/observatory/internal/store"
)

const maxRoleRules = 200

type roleJSON struct {
	ID          uuid.UUID     `json:"id"`
	Name        string        `json:"name"`
	Description string        `json:"description"`
	Rules       []policy.Rule `json:"rules"`
	Parents     []string      `json:"parents"`
}

func toRoleJSON(r store.PolicyRole) roleJSON {
	if r.Parents == nil {
		r.Parents = []string{}
	}
	if r.Rules == nil {
		r.Rules = []policy.Rule{}
	}
	return roleJSON{r.ID, r.Name, r.Description, r.Rules, r.Parents}
}

func (h *api) listRoles(w http.ResponseWriter, r *http.Request) {
	m, ok := h.orgFromPath(w, r)
	if !ok || !h.authorizeOrgRole(w, r, m, authz.ObjRoles, "role:read") {
		return
	}
	roles, err := h.store.Roles(r.Context(), m.Org.ID)
	if err != nil {
		serverError(w, "roles", err)
		return
	}
	out := []any{}
	for _, key := range []string{"viewer", "member", "admin"} {
		out = append(out, map[string]any{"key": key, "name": strings.ToUpper(key[:1]) + key[1:], "builtin": true, "rules": policy.BuiltinRole(key)})
	}
	for _, cr := range roles {
		out = append(out, toRoleJSON(cr))
	}
	writeJSON(w, http.StatusOK, out)
}

func readRoleBody(w http.ResponseWriter, r *http.Request) (store.PolicyRole, bool) {
	var body struct {
		Name, Description string
		Rules             []policy.Rule
		Parents           []string
	}
	if !readJSON(w, r, &body) {
		return store.PolicyRole{}, false
	}
	name, ok := validName(body.Name)
	if !ok {
		writeError(w, http.StatusBadRequest, "invalid name")
		return store.PolicyRole{}, false
	}
	if store.SanitizeText(body.Description) != body.Description {
		writeError(w, http.StatusBadRequest, "invalid description")
		return store.PolicyRole{}, false
	}
	if len(body.Rules) > maxRoleRules {
		writeError(w, http.StatusBadRequest, "too many rules")
		return store.PolicyRole{}, false
	}
	for _, rule := range body.Rules {
		if err := rule.Validate(); err != nil {
			writeError(w, http.StatusBadRequest, err.Error())
			return store.PolicyRole{}, false
		}
	}
	return store.PolicyRole{Name: name, Description: body.Description, Rules: body.Rules, Parents: body.Parents}, true
}

func (h *api) createRole(w http.ResponseWriter, r *http.Request) {
	m, ok := h.orgFromPath(w, r)
	if !ok || !h.authorizeOrgRole(w, r, m, authz.ObjRoles, "role:write") {
		return
	}
	role, ok := readRoleBody(w, r)
	if !ok {
		return
	}
	role.OrgID = m.Org.ID
	// A new role is bound nowhere yet; binding it is where the escalation check happens.
	if !h.commit(w, r, func(tx *store.Store) error {
		var err error
		if role, err = tx.CreateRole(r.Context(), role); err != nil {
			return err
		}
		ae := auditEntry(r, &m.Org.ID, store.ActionRoleCreate, authz.RoleObject(role.ID), store.ResultAllowed)
		ae.Details = map[string]any{"name": role.Name}
		return tx.Audit(r.Context(), ae)
	}) {
		return
	}
	writeJSON(w, http.StatusCreated, toRoleJSON(role))
}

func (h *api) updateRole(w http.ResponseWriter, r *http.Request) {
	m, ok := h.orgFromPath(w, r)
	if !ok || !h.authorizeOrgRole(w, r, m, authz.ObjRoles, "role:write") {
		return
	}
	id, ok := pathID(w, r, "role")
	if !ok {
		return
	}
	role, ok := readRoleBody(w, r)
	if !ok {
		return
	}
	role.ID, role.OrgID = id, m.Org.ID
	p, _ := auth.PrincipalFrom(r.Context())
	obj := authz.RoleObject(id)
	var denied error
	if !h.commit(w, r, func(tx *store.Store) error {
		ctx := r.Context()
		if err := tx.LockOrg(ctx, m.Org.ID); err != nil {
			return err
		}
		before, err := txIAM(ctx, tx)
		if err != nil {
			return err
		}
		if err := tx.UpdateRole(ctx, role); err != nil {
			return err
		}
		after, err := txIAM(ctx, tx)
		if err != nil {
			return err
		}
		if liftsOwnDeny(before, m.Org.ID, p.User.ID, id, before.RoleRules(id), after.RoleRules(id)) {
			denied = policy.ErrEscalation
			return denied
		}
		// Wherever the role takes effect, the writer must already hold what it now grants.
		if !isOrgRole(before, m.Org.ID, p.User.ID, store.RoleOwner) {
			rights := before.Rights(p.User.ID)
			for _, acc := range after.RoleAccounts(id) {
				for _, rule := range after.RoleRules(id) {
					if policy.CanGrant(rights, acc, rule) != nil {
						denied = policy.ErrEscalation
						return denied
					}
				}
			}
		}
		ae := auditEntry(r, &m.Org.ID, store.ActionRoleUpdate, obj, store.ResultAllowed)
		ae.Details = map[string]any{"name": role.Name}
		return tx.Audit(ctx, ae)
	}) {
		if denied != nil {
			h.auditDenied(r, m.Org.ID, obj, store.ActionRoleUpdate)
		}
		return
	}
	h.fleet.NotifyOrg(m.Org.ID)
	w.WriteHeader(http.StatusNoContent)
}

func (h *api) deleteRole(w http.ResponseWriter, r *http.Request) {
	m, ok := h.orgFromPath(w, r)
	if !ok || !h.authorizeOrgRole(w, r, m, authz.ObjRoles, "role:write") {
		return
	}
	id, ok := pathID(w, r, "role")
	if !ok {
		return
	}
	p, _ := auth.PrincipalFrom(r.Context())
	var denied error
	if !h.commit(w, r, func(tx *store.Store) error {
		if err := tx.LockOrg(r.Context(), m.Org.ID); err != nil {
			return err
		}
		z, err := txIAM(r.Context(), tx)
		if err != nil {
			return err
		}
		if liftsOwnDeny(z, m.Org.ID, p.User.ID, id, z.RoleRules(id), nil) {
			denied = policy.ErrEscalation
			return denied
		}
		if err := tx.DeleteRole(r.Context(), m.Org.ID, id); err != nil {
			return err
		}
		return tx.Audit(r.Context(), auditEntry(r, &m.Org.ID, store.ActionRoleDelete, authz.RoleObject(id), store.ResultAllowed))
	}) {
		if denied != nil {
			h.auditDenied(r, m.Org.ID, authz.RoleObject(id), store.ActionRoleDelete)
		}
		return
	}
	h.fleet.NotifyOrg(m.Org.ID)
	w.WriteHeader(http.StatusNoContent)
}
