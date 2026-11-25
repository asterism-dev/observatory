package api

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/google/uuid"

	"github.com/asterism-dev/observatory/internal/auth"
	"github.com/asterism-dev/observatory/internal/policy"
	"github.com/asterism-dev/observatory/internal/store"
)

const (
	maxPanels     = 20
	maxPanelQuery = 4 << 10
)

var (
	panelTypes  = []string{"timeseries", "stat"}
	panelUnits  = []string{"none", "percent", "bytes", "bytes_per_second", "seconds", "requests_per_second"}
	panelWidths = []string{"half", "full"}
)

type panel struct {
	Title string `json:"title"`
	Type  string `json:"type"`
	Query string `json:"query"`
	Unit  string `json:"unit"`
	Width string `json:"width"`
}

type dashboardJSON struct {
	ID        uuid.UUID         `json:"id"`
	Name      string            `json:"name"`
	AccountID uuid.UUID         `json:"accountId"`
	Tags      map[string]string `json:"tags"`
	Panels    json.RawMessage   `json:"panels"`
	CreatedBy uuid.UUID         `json:"createdBy"`
	CreatedAt time.Time         `json:"createdAt"`
	UpdatedAt time.Time         `json:"updatedAt"`
	CanEdit   bool              `json:"canEdit"`
	CanDelete bool              `json:"canDelete"`
}

type dashboardBody struct {
	Name      string
	Panels    []panel
	Tags      map[string]string
	UpdatedAt *time.Time
}

func writeFieldError(w http.ResponseWriter, field, msg string) {
	writeJSON(w, http.StatusBadRequest, map[string]string{"error": field + ": " + msg, "field": field})
}

// validDashboard writes a 400 naming the first bad field and returns the panels re-encoded without unknown keys.
func validDashboard(w http.ResponseWriter, b *dashboardBody) (json.RawMessage, bool) {
	b.Name = strings.TrimSpace(b.Name)
	if n := utf8.RuneCountInString(b.Name); n < 1 || n > 100 || store.SanitizeText(b.Name) != b.Name {
		writeFieldError(w, "name", "must be 1–100 characters without control characters")
		return nil, false
	}
	if len(b.Panels) > maxPanels {
		writeFieldError(w, "panels", fmt.Sprintf("at most %d panels", maxPanels))
		return nil, false
	}
	for i, p := range b.Panels {
		field := fmt.Sprintf("panels[%d].", i)
		switch {
		case utf8.RuneCountInString(p.Title) > 100 || store.SanitizeText(p.Title) != p.Title:
			writeFieldError(w, field+"title", "must be at most 100 characters without control characters")
		case !slices.Contains(panelTypes, p.Type):
			writeFieldError(w, field+"type", "must be one of "+strings.Join(panelTypes, ", "))
		case strings.TrimSpace(p.Query) == "" || len(p.Query) > maxPanelQuery:
			writeFieldError(w, field+"query", "must be non-empty and at most 4 KiB")
		case !slices.Contains(panelUnits, p.Unit):
			writeFieldError(w, field+"unit", "must be one of "+strings.Join(panelUnits, ", "))
		case !slices.Contains(panelWidths, p.Width):
			writeFieldError(w, field+"width", "must be one of "+strings.Join(panelWidths, ", "))
		default:
			continue
		}
		return nil, false
	}
	if b.Panels == nil {
		b.Panels = []panel{}
	}
	raw, err := json.Marshal(b.Panels)
	if err != nil {
		serverError(w, "encode panels", err)
		return nil, false
	}
	return raw, true
}

func dashboardID(d store.Dashboard) policy.ID {
	return policy.NewID("telemetry", d.AccountID, "dashboard", d.ID.String())
}

func dashboardAudit(r *http.Request, action string, d store.Dashboard) store.AuditEntry {
	e := auditEntry(r, &d.OrgID, action, dashboardID(d).String(), store.ResultAllowed)
	e.Details = map[string]any{"dashboardId": d.ID, "name": d.Name}
	return e
}

func (h *api) dashboardJSON(r *http.Request, d store.Dashboard) dashboardJSON {
	id, ctx := dashboardID(d), resourceContext(d.Tags, d.CreatedBy)
	return dashboardJSON{d.ID, d.Name, d.AccountID, d.Tags, d.Panels, d.CreatedBy, d.CreatedAt, d.UpdatedAt,
		h.can(r, d.AccountID, "telemetry:dashboard:edit", id, ctx), h.can(r, d.AccountID, "telemetry:dashboard:delete", id, ctx)}
}

func (h *api) listDashboards(w http.ResponseWriter, r *http.Request) {
	acc, ok := h.accountFromPath(w, r)
	if !ok {
		return
	}
	ds, err := h.store.AccountDashboards(r.Context(), acc.ID)
	if err != nil {
		serverError(w, "dashboards", err)
		return
	}
	out := []dashboardJSON{}
	for _, d := range ds {
		if h.can(r, acc.ID, "telemetry:dashboard:read", dashboardID(d), resourceContext(d.Tags, d.CreatedBy)) {
			out = append(out, h.dashboardJSON(r, d))
		}
	}
	writeJSON(w, http.StatusOK, out)
}

// loadDashboard loads {id} within {account}; a dashboard of another account is not found.
func (h *api) loadDashboard(w http.ResponseWriter, r *http.Request) (store.Dashboard, bool) {
	acc, ok := h.accountFromPath(w, r)
	if !ok {
		return store.Dashboard{}, false
	}
	id, ok := pathID(w, r, "id")
	if !ok {
		return store.Dashboard{}, false
	}
	d, err := h.store.AccountDashboard(r.Context(), acc.ID, id)
	if errors.Is(err, store.ErrNotFound) {
		writeError(w, http.StatusNotFound, "not found")
		return store.Dashboard{}, false
	} else if err != nil {
		serverError(w, "dashboard", err)
		return store.Dashboard{}, false
	}
	return d, true
}

func (h *api) dashboardFromPath(w http.ResponseWriter, r *http.Request, action string) (store.Dashboard, bool) {
	d, ok := h.loadDashboard(w, r)
	return d, ok && h.authorize(w, r, d.AccountID, action, dashboardID(d), resourceContext(d.Tags, d.CreatedBy))
}

func (h *api) getDashboard(w http.ResponseWriter, r *http.Request) {
	if d, ok := h.dashboardFromPath(w, r, "telemetry:dashboard:read"); ok {
		writeJSON(w, http.StatusOK, h.dashboardJSON(r, d))
	}
}

func (h *api) createDashboard(w http.ResponseWriter, r *http.Request) {
	acc, ok := h.accountFromPath(w, r)
	if !ok {
		return
	}
	var body dashboardBody
	if !readJSON(w, r, &body) {
		return
	}
	panels, ok := validDashboard(w, &body)
	if !ok {
		return
	}
	if err := validateTags(body.Tags); err != nil {
		writeFieldError(w, "tags", err.Error())
		return
	}
	if !h.authorize(w, r, acc.ID, "telemetry:dashboard:create", policy.NewID("telemetry", acc.ID, "dashboard", "-"), requestTagContext(nil, body.Tags)) {
		return
	}
	p, _ := auth.PrincipalFrom(r.Context())
	d := store.Dashboard{OrgID: acc.OrgID, AccountID: acc.ID, Tags: body.Tags, Name: body.Name, Panels: panels, CreatedBy: p.User.ID}
	if !h.commit(w, r, func(tx *store.Store) error {
		var err error
		if d, err = tx.CreateDashboard(r.Context(), d); err != nil {
			return err
		}
		e := dashboardAudit(r, store.ActionDashboardCreate, d)
		if len(d.Tags) > 0 {
			e.Details["tags"] = d.Tags
		}
		return tx.Audit(r.Context(), e)
	}) {
		return
	}
	writeJSON(w, http.StatusCreated, h.dashboardJSON(r, d))
}

func (h *api) updateDashboard(w http.ResponseWriter, r *http.Request) {
	old, ok := h.dashboardFromPath(w, r, "telemetry:dashboard:edit")
	if !ok {
		return
	}
	var body dashboardBody
	if !readJSON(w, r, &body) {
		return
	}
	if body.UpdatedAt == nil {
		writeFieldError(w, "updatedAt", "required")
		return
	}
	// The store compares against the row as it is now; checking it here too means the rights above were checked on that row.
	if !body.UpdatedAt.Equal(old.UpdatedAt) {
		writeError(w, http.StatusConflict, store.ErrConflict.Error())
		return
	}
	panels, ok := validDashboard(w, &body)
	if !ok {
		return
	}
	d := old
	d.Name, d.Panels = body.Name, panels
	if !h.commit(w, r, func(tx *store.Store) error {
		var err error
		if d, err = tx.UpdateDashboard(r.Context(), d, *body.UpdatedAt); err != nil {
			return err
		}
		return tx.Audit(r.Context(), dashboardAudit(r, store.ActionDashboardUpdate, d))
	}) {
		return
	}
	writeJSON(w, http.StatusOK, h.dashboardJSON(r, d))
}

func (h *api) setDashboardTags(w http.ResponseWriter, r *http.Request) {
	d, ok := h.loadDashboard(w, r)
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
	if !h.authorize(w, r, d.AccountID, "telemetry:dashboard:tag", dashboardID(d), requestTagContext(resourceContext(d.Tags, d.CreatedBy), body.Tags)) {
		return
	}
	if body.Tags == nil {
		body.Tags = map[string]string{}
	}
	if !h.commit(w, r, func(tx *store.Store) error {
		var err error
		if d, err = tx.SetDashboardTags(r.Context(), d.AccountID, d.ID, body.Tags); err != nil {
			return err
		}
		e := dashboardAudit(r, "dashboard:tag", d)
		e.Details["tags"] = body.Tags
		return tx.Audit(r.Context(), e)
	}) {
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"id": d.ID, "tags": d.Tags})
}

func (h *api) deleteDashboard(w http.ResponseWriter, r *http.Request) {
	d, ok := h.dashboardFromPath(w, r, "telemetry:dashboard:delete")
	if !ok {
		return
	}
	if !h.commit(w, r, func(tx *store.Store) error {
		if err := tx.DeleteDashboard(r.Context(), d.AccountID, d.ID); err != nil {
			return err
		}
		return tx.Audit(r.Context(), dashboardAudit(r, store.ActionDashboardDelete, d))
	}) {
		return
	}
	w.WriteHeader(http.StatusNoContent)
}
