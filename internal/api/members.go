package api

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"slices"
	"time"

	"github.com/google/uuid"

	"github.com/asterism-dev/observatory/internal/auth"
	"github.com/asterism-dev/observatory/internal/authz"
	"github.com/asterism-dev/observatory/internal/policy"
	"github.com/asterism-dev/observatory/internal/store"
)

const inviteTTL = 7 * 24 * time.Hour

func pathID(w http.ResponseWriter, r *http.Request, name string) (uuid.UUID, bool) {
	raw := r.PathValue(name)
	id, err := uuid.Parse(raw)
	if err != nil || id.String() != raw {
		writeError(w, http.StatusNotFound, "not found")
		return uuid.Nil, false
	}
	return id, true
}

func readRole(w http.ResponseWriter, r *http.Request) (store.Role, bool) {
	var body struct{ Role store.Role }
	if !readJSON(w, r, &body) {
		return "", false
	}
	switch body.Role {
	case store.RoleOwner, store.RoleAdmin, store.RoleMember:
		return body.Role, true
	}
	writeError(w, http.StatusBadRequest, "invalid role")
	return "", false
}

// privileged roles can only be granted or taken away by holders of member:set-role (owners).
func privileged(role store.Role) bool { return role == store.RoleOwner || role == store.RoleAdmin }

func (h *api) listMembers(w http.ResponseWriter, r *http.Request) {
	m, ok := h.orgFromPath(w, r)
	if !ok || !h.authorizeOrgRole(w, r, m, authz.ObjMembers, "member:read") {
		return
	}
	ms, err := h.store.Members(r.Context(), m.Org.ID)
	if err != nil {
		serverError(w, "members", err)
		return
	}
	type memberJSON struct {
		ID       uuid.UUID  `json:"id"`
		Email    string     `json:"email"`
		Name     string     `json:"name"`
		Role     store.Role `json:"role"`
		JoinedAt time.Time  `json:"joinedAt"`
	}
	out := make([]memberJSON, 0, len(ms))
	for _, mem := range ms {
		out = append(out, memberJSON{mem.User.ID, mem.User.Email, mem.User.Name, mem.Role, mem.JoinedAt})
	}
	writeJSON(w, http.StatusOK, out)
}

func (h *api) setMemberRole(w http.ResponseWriter, r *http.Request) {
	m, ok := h.orgFromPath(w, r)
	if !ok || !h.authorizeOrgRole(w, r, m, authz.ObjMembers, store.ActionMemberSetRole) {
		return
	}
	target, ok := pathID(w, r, "user")
	if !ok {
		return
	}
	role, ok := readRole(w, r)
	if !ok {
		return
	}
	if !h.commit(w, r, func(tx *store.Store) error {
		if err := tx.SetMemberRole(r.Context(), m.Org.ID, target, role); err != nil {
			return err
		}
		e := auditEntry(r, &m.Org.ID, store.ActionMemberSetRole, "org/members/"+target.String(), store.ResultAllowed)
		e.Details = map[string]any{"role": role}
		return tx.Audit(r.Context(), e)
	}) {
		return
	}
	h.fleet.NotifyOrg(m.Org.ID)
	w.WriteHeader(http.StatusNoContent)
}

// removeMember removes {user}; removing yourself is leaving and needs no permission.
func (h *api) removeMember(w http.ResponseWriter, r *http.Request) {
	m, ok := h.orgFromPath(w, r)
	if !ok {
		return
	}
	target, ok := pathID(w, r, "user")
	if !ok {
		return
	}
	p, _ := auth.PrincipalFrom(r.Context())
	leaving := target == p.User.ID
	action := store.ActionMemberLeave
	if !leaving {
		action = store.ActionMemberRemove
		if !h.authorizeOrgRole(w, r, m, authz.ObjMembers, store.ActionMemberRemove) {
			return
		}
	}
	var removeErr error
	if !h.commit(w, r, func(tx *store.Store) error {
		// The target's and the caller's roles are only stable under the lock, so the extra check for admins/owners happens here.
		current, err := tx.LockMember(r.Context(), m.Org.ID, target)
		if err != nil {
			return err
		}
		caller, err := tx.ShareLockMember(r.Context(), m.Org.ID, p.User.ID)
		if errors.Is(err, store.ErrNotMember) {
			return errForbidden
		} else if err != nil {
			return err
		}
		if !leaving && privileged(current) && caller != store.RoleOwner {
			removeErr = errForbidden
			return removeErr
		}
		if err := tx.RemoveMember(r.Context(), m.Org.ID, target); err != nil {
			return err
		}
		// Revoked here, not on next use, so an idle token cannot revive when its creator is re-added.
		toks, err := tx.RevokeTelemetryTokensBy(r.Context(), m.Org.ID, target)
		if err != nil {
			return err
		}
		for _, t := range toks {
			if err := tx.Audit(r.Context(), lostTokenAudit(t, "creator left the organization")); err != nil {
				return err
			}
		}
		return tx.Audit(r.Context(), auditEntry(r, &m.Org.ID, action, "org/members/"+target.String(), store.ResultAllowed))
	}) {
		if removeErr != nil {
			h.auditDenied(r, m.Org.ID, authz.ObjMembers, store.ActionMemberSetRole)
		}
		return
	}
	h.fleet.NotifyOrg(m.Org.ID)
	w.WriteHeader(http.StatusNoContent)
}

func (h *api) listInvites(w http.ResponseWriter, r *http.Request) {
	m, ok := h.orgFromPath(w, r)
	if !ok || !h.authorizeOrgRole(w, r, m, authz.ObjMembers, store.ActionMemberInvite) {
		return
	}
	invs, err := h.store.Invites(r.Context(), m.Org.ID)
	if err != nil {
		serverError(w, "invites", err)
		return
	}
	type inviteJSON struct {
		ID        uuid.UUID             `json:"id"`
		Role      store.Role            `json:"role"`
		Bindings  []store.InviteBinding `json:"bindings"`
		CreatedBy uuid.UUID             `json:"createdBy"`
		CreatedAt time.Time             `json:"createdAt"`
		ExpiresAt time.Time             `json:"expiresAt"`
	}
	out := make([]inviteJSON, 0, len(invs))
	for _, i := range invs {
		out = append(out, inviteJSON{i.ID, i.Role, i.Bindings, i.CreatedBy, i.CreatedAt, i.ExpiresAt})
	}
	writeJSON(w, http.StatusOK, out)
}

// readInvite reads {role, bindings}; each binding names an account and either a built-in role or a custom one.
func readInvite(w http.ResponseWriter, r *http.Request) (store.Role, []store.InviteBinding, bool) {
	var body struct {
		Role     store.Role
		Bindings []store.InviteBinding
	}
	if !readJSON(w, r, &body) {
		return "", nil, false
	}
	switch body.Role {
	case store.RoleOwner, store.RoleAdmin, store.RoleMember:
	default:
		writeError(w, http.StatusBadRequest, "invalid role")
		return "", nil, false
	}
	for i, b := range body.Bindings {
		if (b.RoleID == nil) == (b.Builtin == "") || b.Builtin != "" && policy.BuiltinRole(b.Builtin) == nil || slices.Contains(body.Bindings[:i], b) {
			writeError(w, http.StatusBadRequest, "invalid bindings")
			return "", nil, false
		}
	}
	return body.Role, body.Bindings, true
}

func (h *api) createInvite(w http.ResponseWriter, r *http.Request) {
	m, ok := h.orgFromPath(w, r)
	if !ok || !h.authorizeOrgRole(w, r, m, authz.ObjMembers, store.ActionMemberInvite) {
		return
	}
	role, bindings, ok := readInvite(w, r)
	if !ok {
		return
	}
	if privileged(role) && !h.authorizeOrgRole(w, r, m, authz.ObjMembers, store.ActionMemberSetRole) {
		return
	}
	p, _ := auth.PrincipalFrom(r.Context())
	var (
		token string
		inv   store.Invite
	)
	if !h.commit(w, r, func(tx *store.Store) error {
		if err := tx.LockOrg(r.Context(), m.Org.ID); err != nil {
			return err
		}
		if err := checkInviteBindings(r.Context(), tx, m.Org.ID, p.User.ID, bindings); err != nil {
			return err
		}
		var err error
		if token, inv, err = tx.CreateInvite(r.Context(), m.Org.ID, role, p.User.ID, inviteTTL, bindings...); err != nil {
			return err
		}
		e := auditEntry(r, &m.Org.ID, store.ActionMemberInvite, "org/invites/"+inv.ID.String(), store.ResultAllowed)
		e.Details = map[string]any{"role": role, "bindings": bindings}
		return tx.Audit(r.Context(), e)
	}) {
		return
	}
	writeJSON(w, http.StatusCreated, map[string]any{
		"id": inv.ID, "token": token, "url": h.publicURL.JoinPath("invite", token).String(), "expiresAt": inv.ExpiresAt,
	})
}

// checkInviteBindings fails unless every binding names an account of org that inviter may grant it in.
func checkInviteBindings(ctx context.Context, tx *store.Store, org, inviter uuid.UUID, bindings []store.InviteBinding) error {
	if len(bindings) == 0 {
		return nil
	}
	z, err := txIAM(ctx, tx)
	if err != nil {
		return err
	}
	for _, b := range bindings {
		acc, ok := z.Account(b.Account)
		if !ok || acc.Platform || acc.OrgID != org {
			return fmt.Errorf("%w: unknown account", store.ErrInvalid)
		}
		if err := checkGrant(z, inviter, acc, b.Builtin, b.RoleID); err != nil {
			return err
		}
	}
	return nil
}

func (h *api) revokeInvite(w http.ResponseWriter, r *http.Request) {
	m, ok := h.orgFromPath(w, r)
	if !ok || !h.authorizeOrgRole(w, r, m, authz.ObjMembers, store.ActionMemberInvite) {
		return
	}
	id, ok := pathID(w, r, "id")
	if !ok {
		return
	}
	if !h.commit(w, r, func(tx *store.Store) error {
		if err := tx.RevokeInvite(r.Context(), m.Org.ID, id); err != nil {
			return err
		}
		return tx.Audit(r.Context(), auditEntry(r, &m.Org.ID, store.ActionInviteRevoke, "org/invites/"+id.String(), store.ResultAllowed))
	}) {
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (h *api) acceptInvite(w http.ResponseWriter, r *http.Request) {
	var body struct{ Token string }
	if !readJSON(w, r, &body) {
		return
	}
	p, _ := auth.PrincipalFrom(r.Context())
	var (
		org       store.Org
		inv       store.Invite
		acceptErr error
	)
	if !h.commit(w, r, func(tx *store.Store) error {
		if org, inv, acceptErr = tx.AcceptInvite(r.Context(), body.Token, p.User.ID); acceptErr != nil {
			return acceptErr
		}
		if acceptErr = checkInviter(r.Context(), tx, inv); acceptErr != nil {
			return acceptErr
		}
		e := auditEntry(r, &org.ID, store.ActionInviteAccept, authz.ObjMembers, store.ResultAllowed)
		e.Details = map[string]any{"role": inv.Role}
		return tx.Audit(r.Context(), e)
	}) {
		// The rejected attempt is audited outside the rolled-back transaction; the token never goes into the log.
		if errors.Is(acceptErr, store.ErrInviteInvalid) || errors.Is(acceptErr, store.ErrAlreadyMember) {
			e := auditEntry(r, nil, store.ActionInviteAccept, authz.ObjMembers, store.ResultFailed)
			e.Details = map[string]any{"reason": acceptErr.Error()}
			if err := h.store.Audit(r.Context(), e); err != nil {
				slog.Error("audit failed invite accept", "user", p.User.ID, "err", err)
			}
		}
		return
	}
	h.fleet.NotifyOrg(org.ID)
	writeJSON(w, http.StatusOK, map[string]any{"orgId": org.ID, "role": inv.Role})
}

// checkInviter rejects an invite whose creator could no longer issue it, so lost rights can't be regained through a kept link.
func checkInviter(ctx context.Context, tx *store.Store, inv store.Invite) error {
	errInviter := fmt.Errorf("%w: inviter lacks permission", store.ErrInviteInvalid)
	// The share lock makes a concurrent removal or role change of the creator wait for this accept.
	role, err := tx.ShareLockMember(ctx, inv.OrgID, inv.CreatedBy)
	if errors.Is(err, store.ErrNotMember) {
		return errInviter
	} else if err != nil {
		return err
	}
	if !slices.Contains(orgActions(role), store.ActionMemberInvite) || privileged(inv.Role) && role != store.RoleOwner {
		return errInviter
	}
	if err := checkInviteBindings(ctx, tx, inv.OrgID, inv.CreatedBy, inv.Bindings); err != nil {
		if errors.Is(err, policy.ErrEscalation) || errors.Is(err, store.ErrInvalid) {
			return errInviter
		}
		return err
	}
	return nil
}
