package api

import (
	"fmt"
	"log/slog"
	"maps"
	"net/http"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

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

// can checks action on id for the caller acting in acting with the request keys set, without auditing.
func (h *api) can(r *http.Request, acting uuid.UUID, action string, id policy.ID, ctx policy.Context) bool {
	p, _ := auth.PrincipalFrom(r.Context())
	return h.canAs(r, p.User.ID, acting, action, id, ctx)
}

// canAs is can for user instead of the caller, such as a telemetry token's creator.
func (h *api) canAs(r *http.Request, user, acting uuid.UUID, action string, id policy.ID, ctx policy.Context) bool {
	ctx = maps.Clone(ctx)
	if ctx == nil {
		ctx = policy.Context{}
	}
	ip, _ := auth.RequestMeta(r)
	ctx["obs:SourceIp"] = []string{ip}
	// The hub trusts no forwarding headers (see auth.RequestMeta), so only a direct TLS connection counts.
	ctx["obs:SecureTransport"] = []string{strconv.FormatBool(r.TLS != nil)}
	ctx["obs:CurrentTime"] = []string{h.now().UTC().Format(time.RFC3339)}
	return h.iam.Can(user, acting, action, id, ctx).Allowed
}

// authorize is can that audits and 403s a denial.
func (h *api) authorize(w http.ResponseWriter, r *http.Request, acting uuid.UUID, action string, id policy.ID, ctx policy.Context) bool {
	if h.can(r, acting, action, id, ctx) {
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

const maxTags = 50

var tagKeyPattern = regexp.MustCompile(`^[a-zA-Z0-9_.:/=+@-]{1,128}$`)

func validateTags(tags map[string]string) error {
	if len(tags) > maxTags {
		return fmt.Errorf("at most %d tags", maxTags)
	}
	for k, v := range tags {
		if !tagKeyPattern.MatchString(k) || strings.HasPrefix(k, "obs:") {
			return fmt.Errorf("invalid tag key %q", k)
		}
		if utf8.RuneCountInString(v) > 256 {
			return fmt.Errorf("tag %q: value longer than 256 characters", k)
		}
	}
	return nil
}

func resourceContext(tags map[string]string, createdBy uuid.UUID) policy.Context {
	return policy.ResourceContext(tags, createdBy)
}

// requestTagContext holds the condition keys of the tags a request sets, added to ctx.
func requestTagContext(ctx policy.Context, tags map[string]string) policy.Context {
	ctx = maps.Clone(ctx)
	if ctx == nil {
		ctx = policy.Context{}
	}
	ctx["obs:TagKeys"] = slices.Sorted(maps.Keys(tags))
	for k, v := range tags {
		ctx["obs:RequestTag/"+k] = []string{v}
	}
	return ctx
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
		j.Permissions = append(j.Permissions, heldActions(h.iam.Rights(user), a.ID)...)
		out = append(out, j)
	}
	return out
}

// heldActions lists the actions rights allow in acc on its own resources without any condition or resource restriction.
func heldActions(rights policy.Rights, acc uuid.UUID) []string {
	// Conditional allows can match without context (negated operators, Null, time windows), so only unconditional ones count.
	probe := policy.Rights{UserID: rights.UserID, UserEmail: rights.UserEmail, Accounts: map[uuid.UUID][]policy.Rule{
		acc: slices.DeleteFunc(slices.Clone(rights.Accounts[acc]), func(r policy.Rule) bool { return r.Effect == policy.Allow && len(r.Conditions) > 0 }),
	}}
	var out []string
	for _, action := range policy.Actions {
		svc, rest, _ := strings.Cut(action, ":")
		typ, _, _ := strings.Cut(rest, ":")
		if policy.Decide(probe, policy.Request{Acting: acc, Action: action, Resource: policy.NewID(svc, acc, typ, uuid.Nil.String())}).Allowed {
			out = append(out, action)
		}
	}
	return out
}
