package api

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"strings"
	"time"

	"github.com/google/uuid"

	"github.com/asterism-dev/observatory/internal/auth"
	"github.com/asterism-dev/observatory/internal/policy"
	"github.com/asterism-dev/observatory/internal/store"
)

const telemetryTokenRecheck = 60 * time.Second

type telemetryTokenJSON struct {
	ID         uuid.UUID  `json:"id"`
	Name       string     `json:"name"`
	CreatedBy  uuid.UUID  `json:"createdBy"`
	CreatedAt  time.Time  `json:"createdAt"`
	LastUsedAt *time.Time `json:"lastUsedAt"`
}

func toTelemetryTokenJSON(t store.TelemetryToken) telemetryTokenJSON {
	return telemetryTokenJSON{t.ID, t.Name, t.CreatedBy, t.CreatedAt, t.LastUsedAt}
}

func telemetryTokenID(t store.TelemetryToken) policy.ID {
	return policy.NewID("telemetry", t.AccountID, "token", t.ID.String())
}

func telemetryTokenAudit(r *http.Request, action string, t store.TelemetryToken) store.AuditEntry {
	e := auditEntry(r, &t.OrgID, action, telemetryTokenID(t).String(), store.ResultAllowed)
	e.Details = map[string]any{"name": t.Name}
	return e
}

func (h *api) listTelemetryTokens(w http.ResponseWriter, r *http.Request) {
	acc, ok := h.accountFromPath(w, r)
	if !ok || !h.authorize(w, r, acc.ID, "telemetry:token:list", policy.NewID("telemetry", acc.ID, "token", "-"), nil) {
		return
	}
	ts, err := h.store.TelemetryTokens(r.Context(), acc.ID)
	if err != nil {
		serverError(w, "telemetry tokens", err)
		return
	}
	out := make([]telemetryTokenJSON, 0, len(ts))
	for _, t := range ts {
		out = append(out, toTelemetryTokenJSON(t))
	}
	writeJSON(w, http.StatusOK, out)
}

func (h *api) createTelemetryToken(w http.ResponseWriter, r *http.Request) {
	acc, ok := h.accountFromPath(w, r)
	if !ok || !h.authorize(w, r, acc.ID, "telemetry:token:create", policy.NewID("telemetry", acc.ID, "token", "-"), nil) {
		return
	}
	name, ok := readName(w, r)
	if !ok {
		return
	}
	p, _ := auth.PrincipalFrom(r.Context())
	var tok store.TelemetryToken
	var secret string
	if !h.commit(w, r, func(tx *store.Store) error {
		var err error
		if tok, secret, err = tx.CreateTelemetryToken(r.Context(), acc.ID, p.User.ID, name); err != nil {
			return err
		}
		return tx.Audit(r.Context(), telemetryTokenAudit(r, store.ActionGrafanaTokenCreate, tok))
	}) {
		return
	}
	writeJSON(w, http.StatusCreated, struct {
		telemetryTokenJSON
		Token string `json:"token"`
	}{toTelemetryTokenJSON(tok), secret})
}

func (h *api) revokeTelemetryToken(w http.ResponseWriter, r *http.Request) {
	acc, ok := h.accountFromPath(w, r)
	if !ok {
		return
	}
	id, ok := pathID(w, r, "id")
	if !ok || !h.authorize(w, r, acc.ID, "telemetry:token:delete", policy.NewID("telemetry", acc.ID, "token", id.String()), nil) {
		return
	}
	if !h.commit(w, r, func(tx *store.Store) error {
		name, err := tx.RevokeTelemetryToken(r.Context(), acc.ID, id)
		if err != nil {
			return err
		}
		return tx.Audit(r.Context(), telemetryTokenAudit(r, store.ActionGrafanaTokenRevoke, store.TelemetryToken{ID: id, OrgID: acc.OrgID, AccountID: acc.ID, Name: name}))
	}) {
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// grafanaAuth returns the token's account; it accepts only an Authorization bearer token (never the session cookie) and revokes tokens whose creator lost access.
func (h *api) grafanaAuth(r *http.Request) (uuid.UUID, store.TelemetryToken, int) {
	scheme, secret, ok := strings.Cut(r.Header.Get("Authorization"), " ")
	secret = strings.TrimSpace(secret)
	if !ok || !strings.EqualFold(scheme, "Bearer") || secret == "" {
		return uuid.Nil, store.TelemetryToken{}, http.StatusUnauthorized
	}
	ctx := r.Context()
	tok, err := h.store.TelemetryTokenBySecret(ctx, secret)
	if errors.Is(err, store.ErrNotFound) {
		return uuid.Nil, store.TelemetryToken{}, http.StatusUnauthorized
	}
	if err != nil {
		slog.Error("telemetry token", "err", err)
		return uuid.Nil, store.TelemetryToken{}, http.StatusInternalServerError
	}
	now := h.now()
	if checked, ok := h.tokenChecks.Load(tok.ID); !ok || now.Sub(checked.(time.Time)) >= telemetryTokenRecheck {
		id := policy.NewID("telemetry", tok.AccountID, "token", "-")
		if !h.holdsAsideConditions(tok.CreatedBy, tok.AccountID, "telemetry:token:create", id) {
			h.tokenChecks.Delete(tok.ID)
			h.revokeLostToken(ctx, tok)
			return uuid.Nil, store.TelemetryToken{}, http.StatusUnauthorized
		}
		if !h.canAs(r, tok.CreatedBy, tok.AccountID, "telemetry:token:create", id, nil) {
			return uuid.Nil, store.TelemetryToken{}, http.StatusUnauthorized
		}
		h.tokenChecks.Store(tok.ID, now)
	}
	if err := h.store.TouchTelemetryToken(ctx, tok.ID); err != nil {
		slog.Warn("touch telemetry token", "token", tok.ID, "err", err)
	}
	return tok.AccountID, tok, http.StatusOK
}

// holdsAsideConditions reports whether some request could pass: conditional allows count, conditional denies do not.
// Conditions are evaluated against the Grafana request, so they decide that request but never revoke the token.
func (h *api) holdsAsideConditions(user, acting uuid.UUID, action string, id policy.ID) bool {
	rights := h.iam.Rights(user)
	var rules []policy.Rule
	for _, r := range rights.Accounts[acting] {
		if len(r.Conditions) == 0 || r.Effect == policy.Allow {
			r.Conditions = nil
			rules = append(rules, r)
		}
	}
	probe := policy.Rights{UserID: rights.UserID, UserEmail: rights.UserEmail, Shares: rights.Shares, Accounts: map[uuid.UUID][]policy.Rule{acting: rules}}
	return policy.Decide(probe, policy.Request{Acting: acting, Action: action, Resource: id}).Allowed
}

func (h *api) revokeLostToken(ctx context.Context, tok store.TelemetryToken) {
	err := h.store.InTx(ctx, func(tx *store.Store) error {
		if _, err := tx.RevokeTelemetryToken(ctx, tok.AccountID, tok.ID); err != nil {
			return err
		}
		return tx.Audit(ctx, lostTokenAudit(tok, "creator lost access"))
	})
	// A concurrent request may have revoked it first.
	if err != nil && !errors.Is(err, store.ErrNotFound) {
		slog.Error("revoke telemetry token", "token", tok.ID, "err", err)
	}
}

func lostTokenAudit(tok store.TelemetryToken, reason string) store.AuditEntry {
	return store.AuditEntry{ActorKind: store.ActorSystem, OrgID: &tok.OrgID, Action: store.ActionGrafanaTokenRevoke,
		Resource: telemetryTokenID(tok).String(), Result: store.ResultAllowed,
		Details: map[string]any{"name": tok.Name, "reason": reason}}
}
