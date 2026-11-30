package api

import (
	"context"
	"log/slog"
	"net/http"
	"reflect"
	"slices"
	"strings"
	"time"

	"github.com/google/uuid"

	"github.com/asterism-dev/observatory/internal/accounts"
	"github.com/asterism-dev/observatory/internal/auth"
	"github.com/asterism-dev/observatory/internal/iam"
	"github.com/asterism-dev/observatory/internal/images"
	"github.com/asterism-dev/observatory/internal/policy"
	"github.com/asterism-dev/observatory/internal/store"
)

const objAccounts = "org/accounts"

var (
	memberOrgActions = []string{"limit:read", "member:read", "role:read"}
	adminOrgActions  = append(slices.Clone(memberOrgActions), "account:write", "audit:read", "limit:set", "member:invite", "member:remove", "org:update", "role:write")
)

// orgActions are the org administration actions an org role allows; changing roles is the owners' alone.
func orgActions(role store.Role) []string {
	switch role {
	case store.RoleOwner:
		return append(slices.Clone(adminOrgActions), store.ActionMemberSetRole)
	case store.RoleAdmin:
		return adminOrgActions
	case store.RoleMember:
		return memberOrgActions
	}
	return nil
}

// authorizeOrgRole audits and 403s an org administration action the caller's org role doesn't allow.
func (h *api) authorizeOrgRole(w http.ResponseWriter, r *http.Request, m store.Membership, obj, action string) bool {
	if slices.Contains(orgActions(m.Role), action) {
		return true
	}
	h.auditDenied(r, m.Org.ID, obj, action)
	writeError(w, http.StatusForbidden, "forbidden")
	return false
}

// txIAM derives rights from tx's state, uncommitted rows included; take LockOrg first so they can't change before commit.
func txIAM(ctx context.Context, tx *store.Store) (*iam.Service, error) {
	return iam.New(ctx, func(ctx context.Context) (store.IAMSnapshot, error) { return tx.IAMSnapshot(ctx) })
}

func isOrgRole(z *iam.Service, org, user uuid.UUID, roles ...store.Role) bool {
	role, ok := z.Member(org, user)
	return ok && slices.Contains(roles, store.Role(role))
}

// checkGrant fails with policy.ErrEscalation unless user may hand out the built-in role or custom role in acc; org owners may hand out anything.
func checkGrant(z *iam.Service, user uuid.UUID, acc store.Account, builtin string, role *uuid.UUID) error {
	if isOrgRole(z, acc.OrgID, user, store.RoleOwner) {
		return nil
	}
	rights := z.Rights(user)
	if role == nil {
		for _, rule := range policy.BuiltinRole(builtin) {
			for _, c := range concreteRules(rule) {
				if policy.CanGrant(rights, acc.ID, c) != nil {
					return policy.ErrEscalation
				}
			}
		}
		return nil
	}
	rules := z.RoleRules(*role)
	// CanGrant lets denies through; who they restrict is for org admins to decide.
	if hasDeny(rules) && !isOrgRole(z, acc.OrgID, user, store.RoleAdmin) {
		return policy.ErrEscalation
	}
	for _, rule := range rules {
		if policy.CanGrant(rights, acc.ID, rule) != nil {
			return policy.ErrEscalation
		}
	}
	return nil
}

// concreteRules expands a built-in rule's action patterns to the listed actions they cover, since a held
// compute:vm:* can never cover a granted *:*:read pattern though it covers every action that pattern means.
func concreteRules(r policy.Rule) []policy.Rule {
	var actions, iamActions []string
	for _, a := range policy.Actions {
		if slices.ContainsFunc(r.Actions, func(p string) bool { return policy.CoversAction(p, a) }) {
			if strings.HasPrefix(a, "iam:") {
				iamActions = append(iamActions, a)
			} else {
				actions = append(actions, a)
			}
		}
	}
	var out []policy.Rule
	if len(actions) > 0 {
		out = append(out, policy.Rule{Effect: policy.Allow, Actions: actions, Resources: r.Resources})
	}
	// ponytail: viewer's *:*:list reaches iam objects of accounts that share them; checked at the admin's own-account scope until iam shares matter.
	if len(iamActions) > 0 {
		out = append(out, policy.Rule{Effect: policy.Allow, Actions: iamActions, Resources: []string{"obs:iam:${account}:*"}})
	}
	return out
}

// liftsOwnDeny reports whether a role change drops a deny of before while the role applies to user; only org owners may do that.
func liftsOwnDeny(z *iam.Service, org, user, role uuid.UUID, before, after []policy.Rule) bool {
	if isOrgRole(z, org, user, store.RoleOwner) || !z.RoleBoundTo(role, user) {
		return false
	}
	return slices.ContainsFunc(before, func(d policy.Rule) bool {
		return d.Effect == policy.Deny && !slices.ContainsFunc(after, func(r policy.Rule) bool { return reflect.DeepEqual(r, d) })
	})
}

// auditEscalation writes a denied audit row when err refused a grant; commit already answered the request.
func (h *api) auditEscalation(r *http.Request, acc store.Account, action string, id policy.ID, err error) {
	if err != nil {
		e := auditEntry(r, &acc.OrgID, action, id.String(), store.ResultDenied)
		e.Details = map[string]any{"error": err.Error()}
		if aerr := h.store.Audit(r.Context(), e); aerr != nil {
			slog.Error("audit denied grant", "account", acc.ID, "action", action, "err", aerr)
		}
	}
}

func hasDeny(rules []policy.Rule) bool {
	return slices.ContainsFunc(rules, func(r policy.Rule) bool { return r.Effect == policy.Deny })
}

// adminAccountFromPath is accountFromPath for administration, where the platform account is never addressable.
func (h *api) adminAccountFromPath(w http.ResponseWriter, r *http.Request) (store.Account, bool) {
	acc, ok := h.accountFromPath(w, r)
	if ok && acc.Platform {
		writeError(w, http.StatusNotFound, "not found")
		return store.Account{}, false
	}
	return acc, ok
}

type orgAccountJSON struct {
	ID   uuid.UUID `json:"id"`
	Name string    `json:"name"`
}

func readAccountName(w http.ResponseWriter, r *http.Request) (string, bool) {
	var body struct{ Name string }
	if !readJSON(w, r, &body) {
		return "", false
	}
	// The name qualifies the account's image references, so it follows the image name rule.
	if !vmNamePattern.MatchString(body.Name) {
		writeError(w, http.StatusBadRequest, "invalid name")
		return "", false
	}
	if body.Name == images.PlatformQualifier || body.Name == images.LegacyQualifier {
		writeError(w, http.StatusBadRequest, "the name is reserved")
		return "", false
	}
	return body.Name, true
}

func accountAuditEntry(r *http.Request, org uuid.UUID, action string, acc uuid.UUID, name string) store.AuditEntry {
	e := auditEntry(r, &org, action, "account/"+acc.String(), store.ResultAllowed)
	if name != "" {
		e.Details = map[string]any{"name": name}
	}
	return e
}

func (h *api) listAccounts(w http.ResponseWriter, r *http.Request) {
	m, ok := h.orgFromPath(w, r)
	if !ok {
		return
	}
	accs, err := h.store.OrgAccounts(r.Context(), m.Org.ID)
	if err != nil {
		serverError(w, "accounts", err)
		return
	}
	out := make([]orgAccountJSON, 0, len(accs))
	for _, a := range accs {
		out = append(out, orgAccountJSON{a.ID, a.Name})
	}
	writeJSON(w, http.StatusOK, out)
}

func (h *api) createAccount(w http.ResponseWriter, r *http.Request) {
	m, ok := h.orgFromPath(w, r)
	if !ok || !h.authorizeOrgRole(w, r, m, objAccounts, "account:write") {
		return
	}
	name, ok := readAccountName(w, r)
	if !ok {
		return
	}
	var acc store.Account
	if !h.commit(w, r, func(tx *store.Store) error {
		var err error
		if acc, err = tx.CreateAccount(r.Context(), m.Org.ID, name, accounts.SharedFromDefault); err != nil {
			return err
		}
		return tx.Audit(r.Context(), accountAuditEntry(r, m.Org.ID, store.ActionAccountCreate, acc.ID, name))
	}) {
		return
	}
	writeJSON(w, http.StatusCreated, orgAccountJSON{acc.ID, acc.Name})
}

func (h *api) renameAccount(w http.ResponseWriter, r *http.Request) {
	m, ok := h.orgFromPath(w, r)
	if !ok || !h.authorizeOrgRole(w, r, m, objAccounts, "account:write") {
		return
	}
	id, ok := pathID(w, r, "account")
	if !ok {
		return
	}
	name, ok := readAccountName(w, r)
	if !ok {
		return
	}
	if !h.commit(w, r, func(tx *store.Store) error {
		if err := tx.RenameAccount(r.Context(), m.Org.ID, id, name); err != nil {
			return err
		}
		return tx.Audit(r.Context(), accountAuditEntry(r, m.Org.ID, store.ActionAccountUpdate, id, name))
	}) {
		return
	}
	writeJSON(w, http.StatusOK, orgAccountJSON{id, name})
}

func (h *api) deleteAccount(w http.ResponseWriter, r *http.Request) {
	m, ok := h.orgFromPath(w, r)
	if !ok || !h.authorizeOrgRole(w, r, m, objAccounts, "account:write") {
		return
	}
	id, ok := pathID(w, r, "account")
	if !ok {
		return
	}
	if !h.commit(w, r, func(tx *store.Store) error {
		if err := tx.DeleteAccount(r.Context(), m.Org.ID, id); err != nil {
			return err
		}
		return tx.Audit(r.Context(), accountAuditEntry(r, m.Org.ID, store.ActionAccountDelete, id, ""))
	}) {
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (h *api) listActions(w http.ResponseWriter, r *http.Request) {
	if _, ok := h.orgFromPath(w, r); ok {
		writeJSON(w, http.StatusOK, policy.Actions)
	}
}

type bindingJSON struct {
	ID        uuid.UUID  `json:"id"`
	UserID    uuid.UUID  `json:"userId"`
	Builtin   string     `json:"builtin,omitempty"`
	RoleID    *uuid.UUID `json:"roleId"`
	CreatedAt time.Time  `json:"createdAt"`
}

func toBindingJSON(b store.AccountBinding) bindingJSON {
	return bindingJSON{b.ID, b.UserID, b.Builtin, b.RoleID, b.CreatedAt}
}

func bindingID(acc uuid.UUID, id string) policy.ID { return policy.NewID("iam", acc, "binding", id) }

func (h *api) listBindings(w http.ResponseWriter, r *http.Request) {
	acc, ok := h.adminAccountFromPath(w, r)
	if !ok || !h.authorize(w, r, acc.ID, "iam:binding:list", bindingID(acc.ID, "-"), nil) {
		return
	}
	bs, err := h.store.AccountBindings(r.Context(), acc.ID)
	if err != nil {
		serverError(w, "bindings", err)
		return
	}
	out := make([]bindingJSON, 0, len(bs))
	for _, b := range bs {
		out = append(out, toBindingJSON(b))
	}
	writeJSON(w, http.StatusOK, out)
}

func (h *api) createBinding(w http.ResponseWriter, r *http.Request) {
	acc, ok := h.adminAccountFromPath(w, r)
	if !ok || !h.authorize(w, r, acc.ID, "iam:binding:create", bindingID(acc.ID, "-"), nil) {
		return
	}
	var body struct {
		UserID  uuid.UUID  `json:"userId"`
		Builtin string     `json:"builtin"`
		RoleID  *uuid.UUID `json:"roleId"`
	}
	if !readJSON(w, r, &body) {
		return
	}
	if (body.RoleID == nil) == (body.Builtin == "") || body.Builtin != "" && policy.BuiltinRole(body.Builtin) == nil {
		writeError(w, http.StatusBadRequest, "a binding needs either a built-in role (viewer, member, admin) or a roleId")
		return
	}
	p, _ := auth.PrincipalFrom(r.Context())
	var (
		b      store.AccountBinding
		denied error
	)
	if !h.commit(w, r, func(tx *store.Store) error {
		if err := tx.LockOrg(r.Context(), acc.OrgID); err != nil {
			return err
		}
		z, err := txIAM(r.Context(), tx)
		if err != nil {
			return err
		}
		if denied = checkGrant(z, p.User.ID, acc, body.Builtin, body.RoleID); denied != nil {
			return denied
		}
		if b, err = tx.CreateAccountBinding(r.Context(), store.AccountBinding{AccountID: acc.ID, UserID: body.UserID, Builtin: body.Builtin, RoleID: body.RoleID}); err != nil {
			return err
		}
		e := auditEntry(r, &acc.OrgID, "iam:binding:create", bindingID(acc.ID, b.ID.String()).String(), store.ResultAllowed)
		e.Details = map[string]any{"user": b.UserID.String(), "builtin": b.Builtin, "role": b.RoleID}
		return tx.Audit(r.Context(), e)
	}) {
		h.auditEscalation(r, acc, "iam:binding:create", bindingID(acc.ID, "-"), denied)
		return
	}
	h.fleet.NotifyOrg(acc.OrgID)
	writeJSON(w, http.StatusCreated, toBindingJSON(b))
}

func (h *api) deleteBinding(w http.ResponseWriter, r *http.Request) {
	acc, ok := h.adminAccountFromPath(w, r)
	if !ok {
		return
	}
	id, ok := pathID(w, r, "id")
	if !ok || !h.authorize(w, r, acc.ID, "iam:binding:delete", bindingID(acc.ID, id.String()), nil) {
		return
	}
	p, _ := auth.PrincipalFrom(r.Context())
	var denied error
	if !h.commit(w, r, func(tx *store.Store) error {
		if err := tx.LockOrg(r.Context(), acc.OrgID); err != nil {
			return err
		}
		z, err := txIAM(r.Context(), tx)
		if err != nil {
			return err
		}
		b, err := tx.DeleteAccountBinding(r.Context(), acc.ID, id)
		if err != nil {
			return err
		}
		// Dropping a deny widens access: org admins may do it for others, only owners for themselves.
		if b.RoleID != nil && hasDeny(z.RoleRules(*b.RoleID)) && !isOrgRole(z, acc.OrgID, p.User.ID, store.RoleOwner) &&
			(b.UserID == p.User.ID || !isOrgRole(z, acc.OrgID, p.User.ID, store.RoleAdmin)) {
			denied = policy.ErrEscalation
			return denied
		}
		return tx.Audit(r.Context(), auditEntry(r, &acc.OrgID, "iam:binding:delete", bindingID(acc.ID, id.String()).String(), store.ResultAllowed))
	}) {
		h.auditEscalation(r, acc, "iam:binding:delete", bindingID(acc.ID, id.String()), denied)
		return
	}
	h.fleet.NotifyOrg(acc.OrgID)
	w.WriteHeader(http.StatusNoContent)
}

type shareJSON struct {
	ID        uuid.UUID   `json:"id"`
	Grantees  []uuid.UUID `json:"grantees"`
	Rule      policy.Rule `json:"rule"`
	CreatedAt time.Time   `json:"createdAt"`
}

func toShareJSON(s store.AccountShare) shareJSON {
	if s.Rule.Actions == nil {
		s.Rule.Actions = []string{}
	}
	return shareJSON{s.ID, s.Grantees, s.Rule, s.CreatedAt}
}

func shareID(acc uuid.UUID, id string) policy.ID { return policy.NewID("iam", acc, "share", id) }

func (h *api) listShares(w http.ResponseWriter, r *http.Request) {
	acc, ok := h.adminAccountFromPath(w, r)
	if !ok || !h.authorize(w, r, acc.ID, "iam:share:list", shareID(acc.ID, "-"), nil) {
		return
	}
	shares, err := h.store.AccountShares(r.Context(), acc.ID)
	if err != nil {
		serverError(w, "shares", err)
		return
	}
	out := make([]shareJSON, 0, len(shares))
	for _, s := range shares {
		out = append(out, toShareJSON(s))
	}
	writeJSON(w, http.StatusOK, out)
}

func (h *api) createShare(w http.ResponseWriter, r *http.Request) {
	acc, ok := h.adminAccountFromPath(w, r)
	if ok && h.authorize(w, r, acc.ID, "iam:share:create", shareID(acc.ID, "-"), nil) {
		h.writeShare(w, r, acc, uuid.Nil)
	}
}

func (h *api) updateShare(w http.ResponseWriter, r *http.Request) {
	acc, ok := h.adminAccountFromPath(w, r)
	if !ok {
		return
	}
	id, ok := pathID(w, r, "id")
	if ok && h.authorize(w, r, acc.ID, "iam:share:update", shareID(acc.ID, id.String()), nil) {
		h.writeShare(w, r, acc, id)
	}
}

// writeShare creates a share of acc, or replaces share id; the writer must hold what the rule shares unless they own the org.
func (h *api) writeShare(w http.ResponseWriter, r *http.Request, acc store.Account, id uuid.UUID) {
	var body struct {
		Grantees []uuid.UUID `json:"grantees"`
		Rule     policy.Rule `json:"rule"`
	}
	if !readJSON(w, r, &body) {
		return
	}
	if err := body.Rule.Validate(); err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	p, _ := auth.PrincipalFrom(r.Context())
	action, status := "iam:share:create", http.StatusCreated
	if id != uuid.Nil {
		action, status = "iam:share:update", http.StatusOK
	}
	var (
		sh     store.AccountShare
		denied error
	)
	if !h.commit(w, r, func(tx *store.Store) error {
		if err := tx.LockOrg(r.Context(), acc.OrgID); err != nil {
			return err
		}
		z, err := txIAM(r.Context(), tx)
		if err != nil {
			return err
		}
		if !isOrgRole(z, acc.OrgID, p.User.ID, store.RoleOwner) && policy.CanShare(z.Rights(p.User.ID), acc.ID, body.Rule) != nil {
			denied = policy.ErrEscalation
			return denied
		}
		in := store.AccountShare{ID: id, Owner: acc.ID, Grantees: body.Grantees, Rule: body.Rule, CreatedBy: &p.User.ID}
		if id == uuid.Nil {
			sh, err = tx.CreateAccountShare(r.Context(), in)
		} else {
			sh, err = tx.UpdateAccountShare(r.Context(), in)
		}
		if err != nil {
			return err
		}
		e := auditEntry(r, &acc.OrgID, action, shareID(acc.ID, sh.ID.String()).String(), store.ResultAllowed)
		e.Details = map[string]any{"grantees": sh.Grantees, "actions": sh.Rule.Actions, "effect": sh.Rule.Effect}
		return tx.Audit(r.Context(), e)
	}) {
		h.auditEscalation(r, acc, action, shareID(acc.ID, "-"), denied)
		return
	}
	h.fleet.NotifyOrg(acc.OrgID)
	writeJSON(w, status, toShareJSON(sh))
}

func (h *api) deleteShare(w http.ResponseWriter, r *http.Request) {
	acc, ok := h.adminAccountFromPath(w, r)
	if !ok {
		return
	}
	id, ok := pathID(w, r, "id")
	if !ok || !h.authorize(w, r, acc.ID, "iam:share:delete", shareID(acc.ID, id.String()), nil) {
		return
	}
	if !h.commit(w, r, func(tx *store.Store) error {
		if err := tx.DeleteAccountShare(r.Context(), acc.ID, id); err != nil {
			return err
		}
		return tx.Audit(r.Context(), auditEntry(r, &acc.OrgID, "iam:share:delete", shareID(acc.ID, id.String()).String(), store.ResultAllowed))
	}) {
		return
	}
	h.fleet.NotifyOrg(acc.OrgID)
	w.WriteHeader(http.StatusNoContent)
}

// setAccountLimits sets an account's limits within the org's; org owners and admins decide them, not account admins.
func (h *api) setAccountLimits(w http.ResponseWriter, r *http.Request) {
	acc, ok := h.adminAccountFromPath(w, r)
	if !ok {
		return
	}
	p, _ := auth.PrincipalFrom(r.Context())
	m, err := h.store.Membership(r.Context(), acc.OrgID, p.User.ID)
	if err != nil {
		h.adminReadError(w, "membership", err)
		return
	}
	if !h.authorizeOrgRole(w, r, m, "org/limits", store.ActionLimitSet) {
		return
	}
	l, ok := readLimits(w, r)
	if ok {
		h.commitLimits(w, r, acc.OrgID, store.AccountScope(acc.ID), l)
	}
}
