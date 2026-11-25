package api

import (
	"errors"
	"log/slog"
	"net/http"
	"slices"
	"time"

	"github.com/google/uuid"

	"github.com/asterism-dev/observatory/internal/auth"
	"github.com/asterism-dev/observatory/internal/fleet"
	"github.com/asterism-dev/observatory/internal/policy"
	"github.com/asterism-dev/observatory/internal/store"
)

type updateRunJSON struct {
	ID        uuid.UUID        `json:"id"`
	State     string           `json:"state"`
	StartedBy uuid.UUID        `json:"startedBy"`
	StartedAt time.Time        `json:"startedAt"`
	EndedAt   *time.Time       `json:"endedAt"`
	Nodes     []updateNodeJSON `json:"nodes"`
}

type updateNodeJSON struct {
	ID     uuid.UUID `json:"id"`
	Name   string    `json:"name"`
	Status string    `json:"status"`
	Reason string    `json:"reason"`
}

// updateRunJSON lists only the run's nodes that are in acc and readable by the caller.
func (h *api) updateRunJSON(r *http.Request, acc store.Account, run fleet.UpdateRun) (updateRunJSON, error) {
	nodes, err := h.store.AccountNodes(r.Context(), acc.ID)
	if err != nil {
		return updateRunJSON{}, err
	}
	visible := map[uuid.UUID]string{}
	for _, n := range nodes {
		if h.can(r, acc.ID, "compute:node:read", nodeID(n), resourceContext(n.Tags, n.CreatedBy)) {
			visible[n.ID] = n.Name
		}
	}
	j := updateRunJSON{ID: run.ID, State: run.State, StartedBy: run.StartedBy, StartedAt: run.StartedAt, EndedAt: run.EndedAt, Nodes: []updateNodeJSON{}}
	for _, n := range run.Nodes {
		if name, ok := visible[n.ID]; ok {
			j.Nodes = append(j.Nodes, updateNodeJSON{ID: n.ID, Name: name, Status: n.Status, Reason: n.Reason})
		}
	}
	return j, nil
}

func (h *api) auditUpdate(r *http.Request, acc store.Account, details map[string]any) {
	e := auditEntry(r, &acc.OrgID, store.ActionNodeUpdate, policy.NewID("compute", acc.ID, "node", "-").String(), store.ResultAllowed)
	e.Details = details
	if err := h.store.Audit(r.Context(), e); err != nil {
		slog.Error("audit node update", "org", acc.OrgID, "err", err)
	}
}

func (h *api) startNodeUpdate(w http.ResponseWriter, r *http.Request) {
	acc, ok := h.accountFromPath(w, r)
	if !ok {
		return
	}
	var body struct{ Nodes []uuid.UUID }
	if !readJSON(w, r, &body) {
		return
	}
	if len(body.Nodes) == 0 {
		writeError(w, http.StatusBadRequest, "no nodes")
		return
	}
	var nodes []store.Node
	names := map[uuid.UUID]string{}
	var list []string
	for _, id := range body.Nodes {
		if _, dup := names[id]; dup {
			writeError(w, http.StatusBadRequest, "duplicate node")
			return
		}
		n, err := h.store.AccountNode(r.Context(), acc.ID, id)
		if errors.Is(err, store.ErrNotFound) {
			writeError(w, http.StatusNotFound, "not found")
			return
		}
		if err != nil {
			serverError(w, "node", err)
			return
		}
		if !h.authorize(w, r, acc.ID, "compute:node:update", nodeID(n), resourceContext(n.Tags, n.CreatedBy)) {
			return
		}
		nodes = append(nodes, n)
		names[id] = n.Name
		list = append(list, n.Name)
	}
	p, _ := auth.PrincipalFrom(r.Context())
	run, err := h.fleet.StartUpdate(r.Context(), acc.OrgID, p.User.ID, nodes)
	if errors.Is(err, fleet.ErrUpdateRunning) {
		writeError(w, http.StatusConflict, "an update is already running")
		return
	}
	if errors.Is(err, fleet.ErrNotUpdatable) {
		writeError(w, http.StatusConflict, notUpdatable(h.fleet, nodes))
		return
	}
	if err != nil {
		serverError(w, "start node update", err)
		return
	}
	h.auditUpdate(r, acc, map[string]any{"update": "started", "nodes": list})
	j, err := h.updateRunJSON(r, acc, run)
	if err != nil {
		serverError(w, "node update", err)
		return
	}
	writeJSON(w, http.StatusCreated, j)
}

func notUpdatable(f *fleet.Fleet, nodes []store.Node) string {
	i := slices.IndexFunc(nodes, func(n store.Node) bool { return !f.Updatable(n) })
	if i < 0 {
		return "these nodes cannot be updated"
	}
	return "node " + nodes[i].Name + " cannot be updated"
}

func (h *api) currentNodeUpdate(w http.ResponseWriter, r *http.Request) {
	acc, ok := h.accountFromPath(w, r)
	if !ok {
		return
	}
	run, found := h.fleet.CurrentUpdate(acc.OrgID)
	if !found {
		writeError(w, http.StatusNotFound, "not found")
		return
	}
	j, err := h.updateRunJSON(r, acc, run)
	if err != nil {
		serverError(w, "node update", err)
		return
	}
	if len(j.Nodes) == 0 {
		writeError(w, http.StatusNotFound, "not found")
		return
	}
	writeJSON(w, http.StatusOK, j)
}

func (h *api) cancelNodeUpdate(w http.ResponseWriter, r *http.Request) {
	acc, ok := h.accountFromPath(w, r)
	if !ok {
		return
	}
	run, found := h.fleet.CurrentUpdate(acc.OrgID)
	if !found || run.State != "running" {
		writeError(w, http.StatusNotFound, "not found")
		return
	}
	var nodes []store.Node
	for _, rn := range run.Nodes {
		n, err := h.store.AccountNode(r.Context(), acc.ID, rn.ID)
		if errors.Is(err, store.ErrNotFound) {
			continue
		}
		if err != nil {
			serverError(w, "node", err)
			return
		}
		nodes = append(nodes, n)
	}
	if len(nodes) == 0 {
		writeError(w, http.StatusNotFound, "not found")
		return
	}
	for _, n := range nodes {
		if !h.authorize(w, r, acc.ID, "compute:node:update", nodeID(n), resourceContext(n.Tags, n.CreatedBy)) {
			return
		}
	}
	if !h.fleet.CancelUpdate(acc.OrgID) {
		writeError(w, http.StatusNotFound, "not found")
		return
	}
	h.auditUpdate(r, acc, map[string]any{"update": "cancelled"})
	w.WriteHeader(http.StatusNoContent)
}
