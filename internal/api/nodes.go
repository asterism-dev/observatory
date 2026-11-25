package api

import (
	"errors"
	"net/http"
	"strings"
	"time"

	"github.com/google/uuid"

	"github.com/asterism-dev/observatory/internal/auth"
	"github.com/asterism-dev/observatory/internal/fleet"
	"github.com/asterism-dev/observatory/internal/policy"
	"github.com/asterism-dev/observatory/internal/proto"
	"github.com/asterism-dev/observatory/internal/store"
	"github.com/asterism-dev/observatory/internal/version"
)

type nodeJSON struct {
	ID               uuid.UUID          `json:"id"`
	Name             string             `json:"name"`
	AccountID        uuid.UUID          `json:"accountId"`
	Tags             map[string]string  `json:"tags"`
	State            string             `json:"state"`
	Version          string             `json:"version"`
	Outdated         bool               `json:"outdated"`
	CPUs             int                `json:"cpus"`
	MemoryMB         int                `json:"memoryMB"`
	Machine          any                `json:"machine"`
	LastSeen         *time.Time         `json:"lastSeen"`
	VMCount          int                `json:"vmCount"`
	UsedCPUs         int                `json:"usedCPUs"`
	UsedMemoryMB     int                `json:"usedMemoryMB"`
	CanUpdate        bool               `json:"canUpdate"`
	CanDelete        bool               `json:"canDelete"`
	CanTelemetry     bool               `json:"canTelemetry"`
	Underlay         *underlayJSON      `json:"underlay"`
	Quarantined      bool               `json:"quarantined"`
	Image            *proto.ImageStatus `json:"image"`
	Hypervisor       *proto.Hypervisor  `json:"hypervisor"`
	Updatable        bool               `json:"updatable"`
	Updating         bool               `json:"updating"`
	UpdatePausesOnly bool               `json:"updatePausesOnly"`
}

type underlayJSON struct {
	IP            string     `json:"ip"`
	Registered    bool       `json:"registered"`
	LastHandshake *time.Time `json:"lastHandshake"`
}

func (h *api) installCommand(token string) string {
	base := strings.TrimRight(h.publicURL.String(), "/")
	return "curl -fsSL " + base + "/node/install.sh | sudo sh -s -- --hub " + base + " --token " + token
}

func (h *api) nodeJSON(r *http.Request, n store.Node) (nodeJSON, error) {
	vms, err := h.store.VMsOnNode(r.Context(), n.ID)
	if err != nil {
		return nodeJSON{}, err
	}
	j := nodeJSON{ID: n.ID, Name: n.Name, AccountID: n.AccountID, Tags: n.Tags, State: "pending", Version: n.Version, Outdated: version.Older(n.Version, version.Version), CPUs: n.CPUs, MemoryMB: n.MemoryMB,
		LastSeen: n.LastSeen, VMCount: len(vms), Quarantined: n.Quarantined, Image: n.Image, Hypervisor: n.Hypervisor,
		Updatable: h.fleet.Updatable(n), Updating: h.fleet.Updating(n.ID), UpdatePausesOnly: n.Hypervisor != nil && n.Hypervisor.Version == h.firecracker}
	if len(n.Machine) > 0 {
		j.Machine = n.Machine
	}
	if n.Enrolled {
		j.State = "offline"
		if h.fleet.Online(n.ID) {
			j.State = "online"
		}
	}
	if cs, ok := h.network.ChassisStatus(n.ID); ok {
		j.Underlay = &underlayJSON{IP: cs.IP, Registered: cs.Registered, LastHandshake: cs.LastHandshake}
	}
	for _, v := range vms {
		j.UsedCPUs += v.CPUs
		j.UsedMemoryMB += v.MemoryMB
	}
	id, ctx := nodeID(n), resourceContext(n.Tags, n.CreatedBy)
	j.CanUpdate = h.can(r, n.AccountID, "compute:node:update", id, ctx)
	j.CanDelete = h.can(r, n.AccountID, "compute:node:delete", id, ctx)
	j.CanTelemetry = h.telemetry != nil && h.can(r, n.AccountID, "compute:node:metrics", id, ctx)
	return j, nil
}

func nodeID(n store.Node) policy.ID {
	return policy.NewID("compute", n.AccountID, "node", n.ID.String())
}

func nodeAudit(r *http.Request, action string, n store.Node) store.AuditEntry {
	e := auditEntry(r, &n.OrgID, action, nodeID(n).String(), store.ResultAllowed)
	e.Details = map[string]any{"name": n.Name}
	return e
}

// nodeFromPath loads {id} within {account} and authorizes action on it; a node of another account is not found.
func (h *api) nodeFromPath(w http.ResponseWriter, r *http.Request, action string) (store.Node, bool) {
	acc, ok := h.accountFromPath(w, r)
	if !ok {
		return store.Node{}, false
	}
	id, ok := pathID(w, r, "id")
	if !ok {
		return store.Node{}, false
	}
	n, err := h.store.AccountNode(r.Context(), acc.ID, id)
	if errors.Is(err, store.ErrNotFound) {
		writeError(w, http.StatusNotFound, "not found")
		return store.Node{}, false
	}
	if err != nil {
		serverError(w, "node", err)
		return store.Node{}, false
	}
	return n, h.authorize(w, r, acc.ID, action, nodeID(n), resourceContext(n.Tags, n.CreatedBy))
}

func (h *api) listNodes(w http.ResponseWriter, r *http.Request) {
	acc, ok := h.accountFromPath(w, r)
	if !ok {
		return
	}
	nodes, err := h.store.AccountNodes(r.Context(), acc.ID)
	if err != nil {
		serverError(w, "nodes", err)
		return
	}
	out := []nodeJSON{}
	for _, n := range nodes {
		if !h.can(r, acc.ID, "compute:node:read", nodeID(n), resourceContext(n.Tags, n.CreatedBy)) {
			continue
		}
		// ponytail: one VM query per node; aggregate in the store if orgs run many nodes.
		j, err := h.nodeJSON(r, n)
		if err != nil {
			serverError(w, "node vms", err)
			return
		}
		out = append(out, j)
	}
	writeJSON(w, http.StatusOK, out)
}

func (h *api) createNode(w http.ResponseWriter, r *http.Request) {
	acc, ok := h.accountFromPath(w, r)
	if !ok {
		return
	}
	var body struct {
		Name string
		Tags map[string]string
	}
	if !readJSON(w, r, &body) {
		return
	}
	name, ok := validName(body.Name)
	if !ok {
		writeError(w, http.StatusBadRequest, "invalid name")
		return
	}
	if err := validateTags(body.Tags); err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	if !h.authorize(w, r, acc.ID, "compute:node:create", policy.NewID("compute", acc.ID, "node", "-"), requestTagContext(nil, body.Tags)) {
		return
	}
	p, _ := auth.PrincipalFrom(r.Context())
	var n store.Node
	var token string
	if !h.commit(w, r, func(tx *store.Store) error {
		var err error
		if n, token, err = tx.CreateNode(r.Context(), store.Node{OrgID: acc.OrgID, AccountID: acc.ID, Tags: body.Tags, Name: name, CreatedBy: p.User.ID}); err != nil {
			return err
		}
		return tx.Audit(r.Context(), nodeAudit(r, store.ActionNodeCreate, n))
	}) {
		return
	}
	j, err := h.nodeJSON(r, n)
	if err != nil {
		serverError(w, "node vms", err)
		return
	}
	writeJSON(w, http.StatusCreated, map[string]any{"node": j, "installCommand": h.installCommand(token)})
}

func (h *api) getNode(w http.ResponseWriter, r *http.Request) {
	n, ok := h.nodeFromPath(w, r, "compute:node:read")
	if !ok {
		return
	}
	j, err := h.nodeJSON(r, n)
	if err != nil {
		serverError(w, "node vms", err)
		return
	}
	writeJSON(w, http.StatusOK, j)
}

func (h *api) renameNode(w http.ResponseWriter, r *http.Request) {
	n, ok := h.nodeFromPath(w, r, "compute:node:update")
	if !ok {
		return
	}
	name, ok := readName(w, r)
	if !ok {
		return
	}
	old := n.Name
	n.Name = name
	if !h.commit(w, r, func(tx *store.Store) error {
		if err := tx.RenameNode(r.Context(), n.AccountID, n.ID, name); err != nil {
			return err
		}
		e := nodeAudit(r, store.ActionNodeUpdate, n)
		e.Details["from"] = old
		return tx.Audit(r.Context(), e)
	}) {
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (h *api) regenerateNodeCredential(w http.ResponseWriter, r *http.Request) {
	n, ok := h.nodeFromPath(w, r, "compute:node:update")
	if !ok {
		return
	}
	var token string
	if !h.commit(w, r, func(tx *store.Store) error {
		var err error
		if token, err = tx.RegenerateNodeCredential(r.Context(), n.AccountID, n.ID); err != nil {
			return err
		}
		if n.Enrolled {
			return tx.Audit(r.Context(), nodeAudit(r, store.ActionNodeRevoke, n))
		}
		e := nodeAudit(r, store.ActionNodeUpdate, n)
		e.Details["regenerated"] = true
		return tx.Audit(r.Context(), e)
	}) {
		return
	}
	h.fleet.Disconnect(n.ID)
	writeJSON(w, http.StatusOK, map[string]string{"installCommand": h.installCommand(token)})
}

func (h *api) setNodeTags(w http.ResponseWriter, r *http.Request) {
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
	n, err := h.store.AccountNode(r.Context(), acc.ID, id)
	if errors.Is(err, store.ErrNotFound) {
		writeError(w, http.StatusNotFound, "not found")
		return
	} else if err != nil {
		serverError(w, "node", err)
		return
	}
	if !h.authorize(w, r, acc.ID, "compute:node:tag", nodeID(n), requestTagContext(resourceContext(n.Tags, n.CreatedBy), body.Tags)) {
		return
	}
	if body.Tags == nil {
		body.Tags = map[string]string{}
	}
	if !h.commit(w, r, func(tx *store.Store) error {
		var err error
		if n, err = tx.SetNodeTags(r.Context(), acc.ID, n.ID, body.Tags); err != nil {
			return err
		}
		e := nodeAudit(r, "node:tag", n)
		e.Details["tags"] = body.Tags
		return tx.Audit(r.Context(), e)
	}) {
		return
	}
	j, err := h.nodeJSON(r, n)
	if err != nil {
		serverError(w, "node vms", err)
		return
	}
	writeJSON(w, http.StatusOK, j)
}

func (h *api) deleteNode(w http.ResponseWriter, r *http.Request) {
	n, ok := h.nodeFromPath(w, r, "compute:node:delete")
	if !ok {
		return
	}
	if !h.commit(w, r, func(tx *store.Store) error {
		if err := tx.DeleteNode(r.Context(), n.AccountID, n.ID); err != nil {
			return err
		}
		return tx.Audit(r.Context(), nodeAudit(r, store.ActionNodeDelete, n))
	}) {
		return
	}
	h.fleet.Disconnect(n.ID)
	w.WriteHeader(http.StatusNoContent)
}

// NodeEndpoints registers the routes nodes call themselves; they authenticate with enroll tokens or credentials, not sessions.
func NodeEndpoints(mux *http.ServeMux, s *store.Store, f *fleet.Fleet) {
	mux.HandleFunc("GET /api/nodes/connect", f.ServeConnect)
	mux.HandleFunc("POST /api/nodes/enroll", func(w http.ResponseWriter, r *http.Request) {
		var body struct{ Token string }
		if !readJSON(w, r, &body) {
			return
		}
		var n store.Node
		var credential string
		err := s.InTx(r.Context(), func(tx *store.Store) error {
			var err error
			if n, credential, err = tx.EnrollNode(r.Context(), body.Token); err != nil {
				return err
			}
			ip, ua := auth.RequestMeta(r)
			return tx.Audit(r.Context(), store.AuditEntry{ActorKind: store.ActorNode, ActorID: n.ID.String(), OrgID: &n.OrgID,
				Action: store.ActionNodeEnroll, Resource: nodeID(n).String(), Result: store.ResultAllowed, IP: ip, UserAgent: ua,
				Details: map[string]any{"name": n.Name}})
		})
		if errors.Is(err, store.ErrEnrollInvalid) {
			writeError(w, http.StatusBadRequest, "invalid enrollment token")
			return
		}
		if err != nil {
			serverError(w, "enroll node", err)
			return
		}
		writeJSON(w, http.StatusOK, map[string]string{"nodeId": n.ID.String(), "credential": credential})
	})
}
