package api

import (
	"log/slog"
	"maps"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/google/uuid"

	"github.com/asterism-dev/observatory/internal/auth"
	"github.com/asterism-dev/observatory/internal/policy"
	"github.com/asterism-dev/observatory/internal/store"
)

// accountFromPath returns {account} if the caller holds rules there (platform: everyone); anything else is 404.
func (h *api) accountFromPath(w http.ResponseWriter, r *http.Request) (store.Account, bool) {
	p, _ := auth.PrincipalFrom(r.Context())
	raw := r.PathValue("account")
	if id, err := uuid.Parse(raw); err == nil && id.String() == raw {
		if acc, ok := h.iam.Account(id); ok && (acc.Platform || len(h.iam.Rights(p.User.ID).Accounts[id]) > 0) {
			return acc, true
		}
	}
	writeError(w, http.StatusNotFound, "not found")
	return store.Account{}, false
}

// authorize checks action on id for the caller acting in acting; it sets the request keys and audits and 403s a denial.
func (h *api) authorize(w http.ResponseWriter, r *http.Request, acting uuid.UUID, action string, id policy.ID, ctx policy.Context) bool {
	p, _ := auth.PrincipalFrom(r.Context())
	ctx = maps.Clone(ctx)
	if ctx == nil {
		ctx = policy.Context{}
	}
	ip, _ := auth.RequestMeta(r)
	ctx["obs:SourceIp"] = []string{ip}
	// The hub trusts no forwarding headers (see auth.RequestMeta), so only a direct TLS connection counts.
	ctx["obs:SecureTransport"] = []string{strconv.FormatBool(r.TLS != nil)}
	ctx["obs:CurrentTime"] = []string{h.now().UTC().Format(time.RFC3339)}
	if h.iam.Can(p.User.ID, acting, action, id, ctx).Allowed {
		return true
	}
	var org *uuid.UUID
	if o := h.iam.OrgOf(acting); o != uuid.Nil {
		org = &o
	}
	if err := h.store.Audit(r.Context(), auditEntry(r, org, action, id.String(), store.ResultDenied)); err != nil {
		slog.Error("audit denied access", "account", acting, "action", action, "err", err)
	}
	writeError(w, http.StatusForbidden, "forbidden")
	return false
}

type meAccountJSON struct {
	ID          uuid.UUID  `json:"id"`
	OrgID       *uuid.UUID `json:"orgId"`
	Name        string     `json:"name"`
	Platform    bool       `json:"platform"`
	Role        string     `json:"role"`
	Permissions []string   `json:"permissions"`
}

// meAccounts lists the caller's accounts with the actions held there without any condition or resource restriction.
func (h *api) meAccounts(user uuid.UUID) []meAccountJSON {
	out := []meAccountJSON{}
	for _, a := range h.iam.AccountsOf(user) {
		j := meAccountJSON{ID: a.ID, Name: a.Name, Platform: a.Platform, Role: h.iam.Role(user, a.ID), Permissions: []string{}}
		if !a.Platform {
			j.OrgID = &a.OrgID
		}
		// Conditional allows can match without context (negated operators, Null, time windows), so only unconditional ones count.
		rights := h.iam.Rights(user)
		probe := policy.Rights{UserID: rights.UserID, UserEmail: rights.UserEmail, Accounts: map[uuid.UUID][]policy.Rule{
			a.ID: slices.DeleteFunc(slices.Clone(rights.Accounts[a.ID]), func(r policy.Rule) bool { return r.Effect == policy.Allow && len(r.Conditions) > 0 }),
		}}
		for _, action := range policy.Actions {
			svc, rest, _ := strings.Cut(action, ":")
			typ, _, _ := strings.Cut(rest, ":")
			if policy.Decide(probe, policy.Request{Acting: a.ID, Action: action, Resource: policy.NewID(svc, a.ID, typ, uuid.Nil.String())}).Allowed {
				j.Permissions = append(j.Permissions, action)
			}
		}
		out = append(out, j)
	}
	return out
}
