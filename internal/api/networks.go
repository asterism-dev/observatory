package api

import (
	"errors"
	"net/http"
	"regexp"

	"github.com/google/uuid"

	"github.com/asterism-dev/observatory/internal/auth"
	"github.com/asterism-dev/observatory/internal/netaddr"
	"github.com/asterism-dev/observatory/internal/policy"
	"github.com/asterism-dev/observatory/internal/store"
)

// Network names become DNS labels.
var networkNamePattern = regexp.MustCompile(`^[a-z][a-z0-9-]{0,30}$`)

type networkJSON struct {
	ID        uuid.UUID         `json:"id"`
	Name      string            `json:"name"`
	AccountID uuid.UUID         `json:"accountId"`
	Tags      map[string]string `json:"tags"`
	Subnet    string            `json:"subnet"`
	VMCount   int               `json:"vmCount"`
	CanUse    bool              `json:"canUse"`
	CanDelete bool              `json:"canDelete"`
}

func networkID(n store.Network) policy.ID {
	return policy.NewID("compute", n.AccountID, "network", n.ID.String())
}

func (h *api) networkJSON(r *http.Request, n store.Network) networkJSON {
	id, ctx := networkID(n), resourceContext(n.Tags, n.CreatedBy)
	return networkJSON{n.ID, n.Name, n.AccountID, n.Tags, n.Subnet.String(), n.VMCount,
		h.can(r, n.AccountID, "compute:network:use", id, ctx), h.can(r, n.AccountID, "compute:network:delete", id, ctx)}
}

func networkAudit(r *http.Request, action string, n store.Network) store.AuditEntry {
	e := auditEntry(r, &n.OrgID, action, networkID(n).String(), store.ResultAllowed)
	e.Details = map[string]any{"name": n.Name}
	return e
}

func (h *api) listNetworks(w http.ResponseWriter, r *http.Request) {
	acc, ok := h.accountFromPath(w, r)
	if !ok {
		return
	}
	ns, err := h.store.AccountNetworks(r.Context(), acc.ID)
	if err != nil {
		serverError(w, "networks", err)
		return
	}
	out := []networkJSON{}
	for _, n := range ns {
		if h.can(r, acc.ID, "compute:network:read", networkID(n), resourceContext(n.Tags, n.CreatedBy)) {
			out = append(out, h.networkJSON(r, n))
		}
	}
	writeJSON(w, http.StatusOK, out)
}

func (h *api) createNetwork(w http.ResponseWriter, r *http.Request) {
	acc, ok := h.accountFromPath(w, r)
	if !ok {
		return
	}
	var body struct {
		Name, Subnet string
		Tags         map[string]string
	}
	if !readJSON(w, r, &body) {
		return
	}
	if !networkNamePattern.MatchString(body.Name) {
		writeError(w, http.StatusBadRequest, "invalid name")
		return
	}
	if err := validateTags(body.Tags); err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	if !h.authorize(w, r, acc.ID, "compute:network:create", policy.NewID("compute", acc.ID, "network", "-"), requestTagContext(nil, body.Tags)) {
		return
	}
	p, _ := auth.PrincipalFrom(r.Context())
	n := store.Network{OrgID: acc.OrgID, AccountID: acc.ID, Tags: body.Tags, Name: body.Name, CreatedBy: p.User.ID}
	if body.Subnet != "" {
		sn, err := netaddr.ValidateSubnet(body.Subnet)
		if err != nil {
			writeError(w, http.StatusBadRequest, err.Error())
			return
		}
		n.Subnet = sn
	}
	if !h.commit(w, r, func(tx *store.Store) error {
		var err error
		if n, err = tx.CreateNetwork(r.Context(), n); err != nil {
			return err
		}
		e := networkAudit(r, store.ActionNetworkCreate, n)
		e.Details["subnet"] = n.Subnet.String()
		return tx.Audit(r.Context(), e)
	}) {
		return
	}
	writeJSON(w, http.StatusCreated, h.networkJSON(r, n))
}

func (h *api) setNetworkTags(w http.ResponseWriter, r *http.Request) {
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
	n, ok := h.networkFromPath(w, r, acc, "compute:network:tag", func(n store.Network) policy.Context {
		return requestTagContext(resourceContext(n.Tags, n.CreatedBy), body.Tags)
	})
	if !ok {
		return
	}
	if body.Tags == nil {
		body.Tags = map[string]string{}
	}
	if !h.commit(w, r, func(tx *store.Store) error {
		var err error
		if n, err = tx.SetNetworkTags(r.Context(), acc.ID, n.ID, body.Tags); err != nil {
			return err
		}
		e := networkAudit(r, "network:tag", n)
		e.Details["tags"] = body.Tags
		return tx.Audit(r.Context(), e)
	}) {
		return
	}
	writeJSON(w, http.StatusOK, h.networkJSON(r, n))
}

// networkFromPath loads {id} within acc and authorizes action on it; a network of another account is not found.
func (h *api) networkFromPath(w http.ResponseWriter, r *http.Request, acc store.Account, action string, ctx func(store.Network) policy.Context) (store.Network, bool) {
	id, ok := pathID(w, r, "id")
	if !ok {
		return store.Network{}, false
	}
	n, err := h.store.AccountNetwork(r.Context(), acc.ID, id)
	if errors.Is(err, store.ErrNotFound) {
		writeError(w, http.StatusNotFound, "not found")
		return store.Network{}, false
	}
	if err != nil {
		serverError(w, "network", err)
		return store.Network{}, false
	}
	return n, h.authorize(w, r, acc.ID, action, networkID(n), ctx(n))
}

func (h *api) deleteNetwork(w http.ResponseWriter, r *http.Request) {
	acc, ok := h.accountFromPath(w, r)
	if !ok {
		return
	}
	n, ok := h.networkFromPath(w, r, acc, "compute:network:delete", func(n store.Network) policy.Context {
		return resourceContext(n.Tags, n.CreatedBy)
	})
	if !ok {
		return
	}
	if !h.commit(w, r, func(tx *store.Store) error {
		if err := tx.DeleteNetwork(r.Context(), acc.ID, n.ID); err != nil {
			return err
		}
		return tx.Audit(r.Context(), networkAudit(r, store.ActionNetworkDelete, n))
	}) {
		return
	}
	w.WriteHeader(http.StatusNoContent)
}
