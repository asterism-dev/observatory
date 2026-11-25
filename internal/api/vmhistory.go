package api

import (
	"net/http"
	"time"

	"github.com/google/uuid"

	"github.com/asterism-dev/observatory/internal/policy"
	"github.com/asterism-dev/observatory/internal/store"
)

type vmHistoryJSON struct {
	ID        uuid.UUID `json:"id"`
	Name      string    `json:"name"`
	CPUs      int       `json:"cpus"`
	MemoryMB  int       `json:"memoryMB"`
	DiskGB    int       `json:"diskGB"`
	Image     string    `json:"image"`
	CreatedAt time.Time `json:"createdAt"`
	CreatedBy *refJSON  `json:"createdBy"`
	DeletedAt time.Time `json:"deletedAt"`
	DeletedBy *refJSON  `json:"deletedBy"`
	Reason    string    `json:"reason"`
}

// setDeleteAfter needs vm:delete even to extend or clear: an expiry is a delayed delete.
func (h *api) setDeleteAfter(w http.ResponseWriter, r *http.Request) {
	v, ok := h.vmFromPath(w, r, "compute:vm:delete")
	if !ok {
		return
	}
	var body struct {
		DeleteAfter *string `json:"deleteAfter"`
	}
	if !readJSON(w, r, &body) {
		return
	}
	var at *time.Time
	if body.DeleteAfter != nil {
		t, err := parseDeleteAfter(*body.DeleteAfter, time.Now())
		if err != nil {
			writeError(w, http.StatusBadRequest, err.Error())
			return
		}
		at = &t
	}
	if !h.commit(w, r, func(tx *store.Store) error {
		var err error
		if v, err = tx.SetDeleteAt(r.Context(), v.OrgID, v.ID, at); err != nil {
			return err
		}
		e := vmAudit(r, store.ActionVMDeleteAfter, v)
		e.Details["deleteAt"] = at
		return tx.Audit(r.Context(), e)
	}) {
		return
	}
	h.writeVM(w, r, http.StatusOK, v)
}

// vmHistory checks compute:vm:read on the deleted VM's identifier; its tags went with it.
func (h *api) vmHistory(w http.ResponseWriter, r *http.Request) {
	acc, ok := h.accountFromPath(w, r)
	if !ok {
		return
	}
	rows, err := h.store.VMHistory(r.Context(), acc.ID)
	if err != nil {
		serverError(w, "vm history", err)
		return
	}
	users := map[uuid.UUID]string{}
	members, err := h.store.Members(r.Context(), acc.OrgID)
	if err != nil {
		serverError(w, "members", err)
		return
	}
	for _, mb := range members {
		users[mb.User.ID] = mb.User.Name
	}
	user := func(id *uuid.UUID) *refJSON {
		if id == nil {
			return nil
		}
		return &refJSON{*id, users[*id]}
	}
	out := []vmHistoryJSON{}
	for _, row := range rows {
		ctx := policy.Context{}
		if row.CreatedBy != nil {
			ctx["obs:CreatedBy"] = []string{row.CreatedBy.String()}
		}
		if !h.can(r, acc.ID, "compute:vm:read", policy.NewID("compute", acc.ID, "vm", row.ID.String()), ctx) {
			continue
		}
		out = append(out, vmHistoryJSON{ID: row.ID, Name: row.Name, CPUs: row.CPUs, MemoryMB: row.MemoryMB, DiskGB: row.DiskGB, Image: row.ImageRef,
			CreatedAt: row.CreatedAt, CreatedBy: user(row.CreatedBy), DeletedAt: row.DeletedAt, DeletedBy: user(row.DeletedBy), Reason: row.Reason})
	}
	writeJSON(w, http.StatusOK, map[string]any{"vms": out})
}
