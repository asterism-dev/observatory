package api

import (
	"errors"
	"net/http"
	"time"

	"github.com/google/uuid"

	"github.com/asterism-dev/observatory/internal/auth"
	"github.com/asterism-dev/observatory/internal/policy"
	"github.com/asterism-dev/observatory/internal/store"
)

const maxDiskGB = 4096

type diskJSON struct {
	ID             uuid.UUID         `json:"id"`
	Name           string            `json:"name"`
	AccountID      uuid.UUID         `json:"accountId"`
	Tags           map[string]string `json:"tags"`
	SizeGB         int               `json:"sizeGB"`
	AllocatedBytes int64             `json:"allocatedBytes"`
	State          string            `json:"state"`
	ExportError    string            `json:"exportError,omitempty"`
	Attachment     *diskAttachJSON   `json:"attachment,omitempty"`
	CreatedBy      uuid.UUID         `json:"createdBy"`
	CreatedAt      time.Time         `json:"createdAt"`
	CanUpdate      bool              `json:"canUpdate"`
	CanDelete      bool              `json:"canDelete"`
	CanUse         bool              `json:"canUse"`
}

type diskAttachJSON struct {
	VM        refJSON `json:"vm"`
	MountPath string  `json:"mountPath"`
}

func diskID(d store.Disk) policy.ID {
	return policy.NewID("compute", d.AccountID, "disk", d.ID.String())
}

func (h *api) diskJSON(r *http.Request, d store.Disk) diskJSON {
	id, ctx := diskID(d), resourceContext(d.Tags, d.CreatedBy)
	info := h.disks.Info(d)
	j := diskJSON{ID: d.ID, Name: d.Name, AccountID: d.AccountID, Tags: d.Tags, SizeGB: d.SizeGB, AllocatedBytes: info.AllocatedBytes, State: info.State,
		ExportError: info.ExportError, CreatedBy: d.CreatedBy, CreatedAt: d.CreatedAt,
		CanUpdate: h.can(r, d.AccountID, "compute:disk:update", id, ctx), CanDelete: h.can(r, d.AccountID, "compute:disk:delete", id, ctx),
		CanUse: h.can(r, d.AccountID, "compute:disk:use", id, ctx)}
	if d.Attachment != nil {
		j.Attachment = &diskAttachJSON{refJSON{d.Attachment.VMID, d.Attachment.VMName}, d.Attachment.MountPath}
	}
	return j
}

func (h *api) writeDisk(w http.ResponseWriter, r *http.Request, status int, d store.Disk, warning string) {
	j := h.diskJSON(r, d)
	if warning == "" {
		writeJSON(w, status, j)
		return
	}
	writeJSON(w, status, struct {
		diskJSON
		Warning string `json:"warning"`
	}{j, warning})
}

func diskAudit(r *http.Request, action string, d store.Disk) store.AuditEntry {
	e := auditEntry(r, &d.OrgID, action, diskID(d).String(), store.ResultAllowed)
	e.Details = map[string]any{"name": d.Name, "sizeGB": d.SizeGB}
	return e
}

func validDisk(w http.ResponseWriter, name string, sizeGB int) bool {
	if !vmNamePattern.MatchString(name) {
		writeError(w, http.StatusBadRequest, "invalid name")
		return false
	}
	return validDiskSize(w, sizeGB)
}

func validDiskSize(w http.ResponseWriter, sizeGB int) bool {
	if sizeGB < 1 || sizeGB > maxDiskGB {
		writeError(w, http.StatusBadRequest, "invalid size")
		return false
	}
	return true
}

// diskFromPath loads {id} within {account} and authorizes action on it; a disk of another account is not found.
func (h *api) diskFromPath(w http.ResponseWriter, r *http.Request, action string) (store.Disk, bool) {
	acc, ok := h.accountFromPath(w, r)
	if !ok {
		return store.Disk{}, false
	}
	id, ok := pathID(w, r, "id")
	if !ok {
		return store.Disk{}, false
	}
	d, err := h.store.Disk(r.Context(), acc.ID, id)
	if errors.Is(err, store.ErrNotFound) {
		writeError(w, http.StatusNotFound, "not found")
		return store.Disk{}, false
	}
	if err != nil {
		serverError(w, "disk", err)
		return store.Disk{}, false
	}
	return d, h.authorize(w, r, acc.ID, action, diskID(d), resourceContext(d.Tags, d.CreatedBy))
}

func (h *api) listDisks(w http.ResponseWriter, r *http.Request) {
	acc, ok := h.accountFromPath(w, r)
	if !ok {
		return
	}
	ds, err := h.store.Disks(r.Context(), acc.ID)
	if err != nil {
		serverError(w, "disks", err)
		return
	}
	out := []diskJSON{}
	for _, d := range ds {
		if h.can(r, acc.ID, "compute:disk:read", diskID(d), resourceContext(d.Tags, d.CreatedBy)) {
			out = append(out, h.diskJSON(r, d))
		}
	}
	writeJSON(w, http.StatusOK, map[string]any{"disks": out, "storageOnline": h.disks.Online()})
}

func (h *api) getDisk(w http.ResponseWriter, r *http.Request) {
	d, ok := h.diskFromPath(w, r, "compute:disk:read")
	if !ok {
		return
	}
	h.writeDisk(w, r, http.StatusOK, d, "")
}

func (h *api) createDisk(w http.ResponseWriter, r *http.Request) {
	acc, ok := h.accountFromPath(w, r)
	if !ok {
		return
	}
	var body struct {
		Name   string
		SizeGB int
		Tags   map[string]string
	}
	if !readJSON(w, r, &body) || !validDisk(w, body.Name, body.SizeGB) {
		return
	}
	if err := validateTags(body.Tags); err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	if !h.authorize(w, r, acc.ID, "compute:disk:create", policy.NewID("compute", acc.ID, "disk", "-"), requestTagContext(nil, body.Tags)) {
		return
	}
	p, _ := auth.PrincipalFrom(r.Context())
	d := store.Disk{OrgID: acc.OrgID, AccountID: acc.ID, Tags: body.Tags, Name: body.Name, SizeGB: body.SizeGB, CreatedBy: p.User.ID}
	if !h.commit(w, r, func(tx *store.Store) error {
		var err error
		if d, err = tx.CreateDisk(r.Context(), d); err != nil {
			return err
		}
		e := diskAudit(r, store.ActionDiskCreate, d)
		if len(d.Tags) > 0 {
			e.Details["tags"] = d.Tags
		}
		return tx.Audit(r.Context(), e)
	}) {
		return
	}
	h.writeDisk(w, r, http.StatusCreated, d, "")
}

func (h *api) setDiskTags(w http.ResponseWriter, r *http.Request) {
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
	d, err := h.store.Disk(r.Context(), acc.ID, id)
	if errors.Is(err, store.ErrNotFound) {
		writeError(w, http.StatusNotFound, "not found")
		return
	} else if err != nil {
		serverError(w, "disk", err)
		return
	}
	if !h.authorize(w, r, acc.ID, "compute:disk:tag", diskID(d), requestTagContext(resourceContext(d.Tags, d.CreatedBy), body.Tags)) {
		return
	}
	if body.Tags == nil {
		body.Tags = map[string]string{}
	}
	if !h.commit(w, r, func(tx *store.Store) error {
		var err error
		if d, err = tx.SetDiskTags(r.Context(), acc.ID, d.ID, body.Tags); err != nil {
			return err
		}
		e := diskAudit(r, "disk:tag", d)
		e.Details["tags"] = body.Tags
		return tx.Audit(r.Context(), e)
	}) {
		return
	}
	h.writeDisk(w, r, http.StatusOK, d, "")
}

func (h *api) copyDisk(w http.ResponseWriter, r *http.Request) {
	src, ok := h.diskFromPath(w, r, "compute:disk:use")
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
	if !vmNamePattern.MatchString(body.Name) {
		writeError(w, http.StatusBadRequest, "invalid name")
		return
	}
	if err := validateTags(body.Tags); err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	if !h.authorize(w, r, src.AccountID, "compute:disk:create", policy.NewID("compute", src.AccountID, "disk", "-"), requestTagContext(nil, body.Tags)) {
		return
	}
	p, _ := auth.PrincipalFrom(r.Context())
	d := store.Disk{OrgID: src.OrgID, AccountID: src.AccountID, Tags: body.Tags, Name: body.Name, CopyFrom: &src.ID, CreatedBy: p.User.ID}
	if h.disks.Info(src).State == "missing" {
		writeError(w, http.StatusConflict, "source disk is missing from storage")
		return
	}
	if !h.commit(w, r, func(tx *store.Store) error {
		var err error
		if d, err = tx.CreateDisk(r.Context(), d); err != nil {
			return err
		}
		e := diskAudit(r, store.ActionDiskCopy, d)
		e.Details["source"] = src.ID
		return tx.Audit(r.Context(), e)
	}) {
		return
	}
	var warning string
	if st := h.disks.Info(src).State; src.Attachment != nil || st == "releasing" || st == "creating" || st == "growing" {
		warning = "source disk is in use or not settled; the copy may not be consistent"
	}
	h.writeDisk(w, r, http.StatusCreated, d, warning)
}

func (h *api) growDisk(w http.ResponseWriter, r *http.Request) {
	d, ok := h.diskFromPath(w, r, "compute:disk:update")
	if !ok {
		return
	}
	var body struct {
		SizeGB         int
		RestartAllowed bool
	}
	if !readJSON(w, r, &body) || !validDiskSize(w, body.SizeGB) {
		return
	}
	if !h.commit(w, r, func(tx *store.Store) error {
		var err error
		if d, err = tx.GrowDisk(r.Context(), d.AccountID, d.ID, body.SizeGB, body.RestartAllowed); err != nil {
			return err
		}
		return tx.Audit(r.Context(), diskAudit(r, store.ActionDiskGrow, d))
	}) {
		return
	}
	h.fleet.NotifyOrg(d.OrgID)
	h.writeDisk(w, r, http.StatusOK, d, "")
}

func (h *api) releaseDisk(w http.ResponseWriter, r *http.Request) {
	d, ok := h.diskFromPath(w, r, "compute:disk:update")
	if !ok {
		return
	}
	if !h.commit(w, r, func(tx *store.Store) error {
		if err := tx.ForceRelease(r.Context(), d.AccountID, d.ID); err != nil {
			return err
		}
		return tx.Audit(r.Context(), diskAudit(r, store.ActionDiskRelease, d))
	}) {
		return
	}
	h.fleet.NotifyOrg(d.OrgID)
	w.WriteHeader(http.StatusNoContent)
}

func (h *api) deleteDisk(w http.ResponseWriter, r *http.Request) {
	d, ok := h.diskFromPath(w, r, "compute:disk:delete")
	if !ok {
		return
	}
	if !h.commit(w, r, func(tx *store.Store) error {
		if err := tx.DeleteDisk(r.Context(), d.AccountID, d.ID); err != nil {
			return err
		}
		return tx.Audit(r.Context(), diskAudit(r, store.ActionDiskDelete, d))
	}) {
		return
	}
	// Deleting a disk can finish a pending restore, which bumps the VM's generation.
	h.fleet.NotifyOrg(d.OrgID)
	w.WriteHeader(http.StatusNoContent)
}
