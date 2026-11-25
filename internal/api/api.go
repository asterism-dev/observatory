package api

import (
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/google/uuid"

	"github.com/asterism-dev/observatory/internal/accounts"
	"github.com/asterism-dev/observatory/internal/auth"
	"github.com/asterism-dev/observatory/internal/authz"
	"github.com/asterism-dev/observatory/internal/builds"
	"github.com/asterism-dev/observatory/internal/disks"
	"github.com/asterism-dev/observatory/internal/fleet"
	"github.com/asterism-dev/observatory/internal/iam"
	"github.com/asterism-dev/observatory/internal/integrations"
	"github.com/asterism-dev/observatory/internal/network"
	"github.com/asterism-dev/observatory/internal/proto"
	"github.com/asterism-dev/observatory/internal/registry"
	"github.com/asterism-dev/observatory/internal/store"
	"github.com/asterism-dev/observatory/internal/telemetry"
	"github.com/asterism-dev/observatory/internal/version"
)

type api struct {
	store *store.Store
	z     *authz.Service
	iam   *iam.Service
	// shadow, when set, compares every authorize decision with the account model; it never changes one.
	shadow      *accounts.Shadow
	publicURL   *url.URL
	docsURL     string
	fleet       *fleet.Fleet
	network     *network.Hub
	disks       *disks.Hub
	ig          Integrations
	signIns     *integrations.SignIns[signIn]
	newer       func() string
	firecracker string
	manifests   ManifestDeleter
	tags        *TagSync
	builds      *builds.Scheduler
	github      gitHubSource
	registryGC  *registry.GC
	telemetry   *telemetry.Client
	now         func() time.Time
	// tokenChecks maps a telemetry token ID to when its creator's access was last confirmed.
	tokenChecks  sync.Map
	grafanaLimit *rateLimiter
	// dashboardLimit is keyed by user ID.
	dashboardLimit *rateLimiter
	// grafanaInflight caps a token's concurrent proxy requests, tails included; grafanaTails caps its tails.
	grafanaInflight, grafanaTails *tokenSlots
	// grafanaTailMax caps a Grafana logs tail; grafanaTailRecheck is how often the tail re-checks its token.
	grafanaTailMax, grafanaTailRecheck time.Duration
	// logsLimit, logsQueries and logsTails are keyed by user ID; logsHub caps explorer queries hub-wide.
	logsLimit              *rateLimiter
	logsQueries, logsTails *tokenSlots
	logsHub                chan struct{}
	logGroups              logGroupCache
	logsRetention          time.Duration

	diskErrors func(vm uuid.UUID) map[string]string
}

// New takes a nil builds when the hub has no registry; builds are refused then.
func New(s *store.Store, a *auth.Handler, z *authz.Service, f *fleet.Fleet, n *network.Hub, d *disks.Hub, ig Integrations, manifests ManifestDeleter, tags *TagSync, b *builds.Scheduler, gc *registry.GC, docsURL string, newer func() string, firecracker string, tc *telemetry.Client, logsRetention time.Duration, shadow *accounts.Shadow, iam *iam.Service) http.Handler {
	_, handler := newAPI(s, a, z, f, n, d, ig, manifests, tags, b, gc, docsURL, newer, firecracker, tc, logsRetention, shadow, iam)
	return handler
}

func newAPI(s *store.Store, a *auth.Handler, z *authz.Service, f *fleet.Fleet, n *network.Hub, d *disks.Hub, ig Integrations, manifests ManifestDeleter, tags *TagSync, b *builds.Scheduler, gc *registry.GC, docsURL string, newer func() string, firecracker string, tc *telemetry.Client, logsRetention time.Duration, shadow *accounts.Shadow, iam *iam.Service) (*api, http.Handler) {
	h := &api{store: s, z: z, publicURL: a.PublicURL, docsURL: docsURL, fleet: f, network: n, disks: d, diskErrors: f.DiskErrors,
		ig: ig, signIns: integrations.NewSignIns[signIn](signInTTL, time.Now), newer: newer, firecracker: firecracker, manifests: manifests, tags: tags, builds: b, registryGC: gc, telemetry: tc, now: time.Now, grafanaLimit: newRateLimiter(20, 100), dashboardLimit: newRateLimiter(10, 40),
		grafanaInflight: newTokenSlots(20), grafanaTails: newTokenSlots(5),
		grafanaTailMax: 15 * time.Minute, grafanaTailRecheck: 10 * time.Second,
		logsLimit: newRateLimiter(10, 40), logsQueries: newTokenSlots(3), logsTails: newTokenSlots(5), logsHub: make(chan struct{}, 4), logsRetention: logsRetention, shadow: shadow, iam: iam}
	mux := http.NewServeMux()
	mux.HandleFunc("GET /api/me", h.me)
	mux.HandleFunc("GET /api/me/sessions", h.sessions)
	mux.HandleFunc("DELETE /api/me/sessions/{id}", h.revokeSession)
	mux.HandleFunc("GET /api/me/ssh-keys", h.listSSHKeys)
	mux.HandleFunc("POST /api/me/ssh-keys", h.addSSHKey)
	mux.HandleFunc("DELETE /api/me/ssh-keys/{id}", h.deleteSSHKey)
	mux.HandleFunc("POST /api/registry/credentials", h.createRegistryCredential)
	mux.HandleFunc("GET /api/admin/audit", h.adminAudit)
	mux.HandleFunc("GET /api/admin/orgs", h.adminListOrgs)
	mux.HandleFunc("GET /api/admin/orgs/{org}", h.adminGetOrg)
	mux.HandleFunc("PUT /api/admin/orgs/{org}/limits", h.adminSetOrgLimits)
	mux.HandleFunc("GET /api/admin/users", h.adminListUsers)
	mux.HandleFunc("PUT /api/admin/users/{user}/platform-admin", h.adminSetPlatformAdmin)
	mux.HandleFunc("GET /api/admin/registry-gc", h.adminRegistryGC)
	mux.HandleFunc("POST /api/admin/registry-gc", h.adminRunRegistryGC)
	mux.HandleFunc("POST /api/orgs", h.createOrg)
	mux.HandleFunc("GET /api/orgs/{org}", h.getOrg)
	mux.HandleFunc("PATCH /api/orgs/{org}", h.renameOrg)
	mux.HandleFunc("GET /api/orgs/{org}/audit", h.orgAudit)
	mux.HandleFunc("GET /api/orgs/{org}/members", h.listMembers)
	mux.HandleFunc("PATCH /api/orgs/{org}/members/{user}", h.setMemberRole)
	mux.HandleFunc("DELETE /api/orgs/{org}/members/{user}", h.removeMember)
	mux.HandleFunc("GET /api/orgs/{org}/invites", h.listInvites)
	mux.HandleFunc("POST /api/orgs/{org}/invites", h.createInvite)
	mux.HandleFunc("DELETE /api/orgs/{org}/invites/{id}", h.revokeInvite)
	mux.HandleFunc("POST /api/invites/accept", h.acceptInvite)
	mux.HandleFunc("GET /api/orgs/{org}/accounts", h.listAccounts)
	mux.HandleFunc("POST /api/orgs/{org}/accounts", h.createAccount)
	mux.HandleFunc("PATCH /api/orgs/{org}/accounts/{account}", h.renameAccount)
	mux.HandleFunc("DELETE /api/orgs/{org}/accounts/{account}", h.deleteAccount)
	mux.HandleFunc("GET /api/orgs/{org}/actions", h.listActions)
	mux.HandleFunc("GET /api/orgs/{org}/roles", h.listRoles)
	mux.HandleFunc("POST /api/orgs/{org}/roles", h.createRole)
	mux.HandleFunc("PUT /api/orgs/{org}/roles/{role}", h.updateRole)
	mux.HandleFunc("DELETE /api/orgs/{org}/roles/{role}", h.deleteRole)
	mux.HandleFunc("GET /api/orgs/{org}/limits", h.getLimits)
	mux.HandleFunc("PUT /api/orgs/{org}/limits", h.adminSetOrgLimits)
	mux.HandleFunc("PUT /api/accounts/{account}/limits", h.setAccountLimits)
	mux.HandleFunc("GET /api/accounts/{account}/bindings", h.listBindings)
	mux.HandleFunc("POST /api/accounts/{account}/bindings", h.createBinding)
	mux.HandleFunc("DELETE /api/accounts/{account}/bindings/{id}", h.deleteBinding)
	mux.HandleFunc("GET /api/accounts/{account}/shares", h.listShares)
	mux.HandleFunc("POST /api/accounts/{account}/shares", h.createShare)
	mux.HandleFunc("PUT /api/accounts/{account}/shares/{id}", h.updateShare)
	mux.HandleFunc("DELETE /api/accounts/{account}/shares/{id}", h.deleteShare)
	mux.HandleFunc("GET /api/accounts/{account}/telemetry-tokens", h.listTelemetryTokens)
	mux.HandleFunc("POST /api/accounts/{account}/telemetry-tokens", h.createTelemetryToken)
	mux.HandleFunc("DELETE /api/accounts/{account}/telemetry-tokens/{id}", h.revokeTelemetryToken)
	mux.HandleFunc("GET /api/accounts/{account}/env", h.listEnv)
	mux.HandleFunc("POST /api/accounts/{account}/env", h.createEnv)
	mux.HandleFunc("PATCH /api/accounts/{account}/env/{id}", h.updateEnv)
	mux.HandleFunc("PUT /api/accounts/{account}/env/{id}/tags", h.setEnvTags)
	mux.HandleFunc("DELETE /api/accounts/{account}/env/{id}", h.deleteEnv)
	mux.HandleFunc("GET /api/accounts/{account}/integrations", h.listIntegrations)
	mux.HandleFunc("POST /api/accounts/{account}/integrations", h.connectIntegration)
	mux.HandleFunc("PUT /api/accounts/{account}/integrations/{id}/token", h.replaceIntegrationToken)
	mux.HandleFunc("PATCH /api/accounts/{account}/integrations/{id}", h.setIntegrationMode)
	mux.HandleFunc("DELETE /api/accounts/{account}/integrations/{id}", h.deleteIntegration)
	mux.HandleFunc("PUT /api/accounts/{account}/integrations/{id}/tags", h.setIntegrationTags)
	mux.HandleFunc("POST /api/accounts/{account}/integrations/{id}/accounts", h.addIntegrationAccount)
	mux.HandleFunc("PUT /api/accounts/{account}/integrations/{id}/accounts/order", h.orderIntegrationAccounts)
	mux.HandleFunc("PUT /api/accounts/{account}/integrations/{id}/accounts/{accountId}/token", h.replaceAccountToken)
	mux.HandleFunc("POST /api/accounts/{account}/integrations/{id}/accounts/{accountId}/activate", h.activateIntegrationAccount)
	mux.HandleFunc("DELETE /api/accounts/{account}/integrations/{id}/accounts/{accountId}", h.deleteIntegrationAccount)
	mux.HandleFunc("POST /api/accounts/{account}/integrations/claude/sign-in", h.startClaudeSignIn)
	mux.HandleFunc("POST /api/accounts/{account}/integrations/claude/sign-in/finish", h.finishClaudeSignIn)
	mux.HandleFunc("GET /api/accounts/{account}/images", h.listImages)
	mux.HandleFunc("POST /api/accounts/{account}/images", h.createImage)
	mux.HandleFunc("GET /api/accounts/{account}/images/{id}", h.getImage)
	mux.HandleFunc("PATCH /api/accounts/{account}/images/{id}", h.updateImage)
	mux.HandleFunc("DELETE /api/accounts/{account}/images/{id}", h.deleteImage)
	mux.HandleFunc("PUT /api/accounts/{account}/images/{id}/tags", h.setImageTags)
	mux.HandleFunc("GET /api/accounts/{account}/images/{id}/recipe", h.getRecipe)
	mux.HandleFunc("GET /api/accounts/{account}/images/{id}/recipe/files/{path...}", h.getRecipeFile)
	mux.HandleFunc("PUT /api/accounts/{account}/images/{id}/recipe", h.putRecipe)
	mux.HandleFunc("POST /api/accounts/{account}/images/{id}/recipe/edits", h.editRecipe)
	mux.HandleFunc("PUT /api/accounts/{account}/images/{id}/source", h.putImageSource)
	mux.HandleFunc("DELETE /api/accounts/{account}/images/{id}/source", h.deleteImageSource)
	mux.HandleFunc("GET /api/accounts/{account}/images/{id}/versions", h.listImageVersions)
	mux.HandleFunc("DELETE /api/accounts/{account}/images/{id}/versions/{digest}", h.deleteImageVersion)
	mux.HandleFunc("PUT /api/accounts/{account}/images/{id}/tags/{tag}", h.setImageTag)
	mux.HandleFunc("DELETE /api/accounts/{account}/images/{id}/tags/{tag}", h.deleteImageTag)
	mux.HandleFunc("POST /api/accounts/{account}/images/{id}/builds", h.startBuild)
	mux.HandleFunc("GET /api/accounts/{account}/images/{id}/builds", h.listBuilds)
	mux.HandleFunc("GET /api/accounts/{account}/images/{id}/builds/{bid}", h.getBuild)
	mux.HandleFunc("GET /api/accounts/{account}/images/{id}/builds/{bid}/log", h.buildLog)
	mux.HandleFunc("POST /api/accounts/{account}/images/{id}/builds/{bid}/cancel", h.cancelBuild)
	mux.HandleFunc("GET /api/accounts/{account}/image-default", h.getImageDefault)
	mux.HandleFunc("PUT /api/accounts/{account}/image-default", h.setImageDefault)
	mux.HandleFunc("DELETE /api/accounts/{account}/image-default", h.clearImageDefault)
	mux.HandleFunc("GET /api/accounts/{account}/dashboards", h.listDashboards)
	mux.HandleFunc("POST /api/accounts/{account}/dashboards", h.createDashboard)
	mux.HandleFunc("GET /api/accounts/{account}/dashboards/{id}", h.getDashboard)
	mux.HandleFunc("PUT /api/accounts/{account}/dashboards/{id}", h.updateDashboard)
	mux.HandleFunc("DELETE /api/accounts/{account}/dashboards/{id}", h.deleteDashboard)
	mux.HandleFunc("PUT /api/accounts/{account}/dashboards/{id}/tags", h.setDashboardTags)
	mux.HandleFunc("POST /api/accounts/{account}/dashboards/query", h.dashboardQuery)
	mux.HandleFunc("GET /api/accounts/{account}/dashboards/metric-names", h.dashboardMetricNames)
	mux.HandleFunc("GET /api/accounts/{account}/logs/groups", h.listLogGroups)
	mux.HandleFunc("GET /api/accounts/{account}/logs/groups/{kind}/{id}/streams", h.listLogStreams)
	mux.HandleFunc("GET /api/accounts/{account}/logs/groups/{kind}/{id}/entries", h.listLogEntries)
	mux.HandleFunc("GET /api/accounts/{account}/logs/groups/{kind}/{id}/entries/tail", h.tailLogEntries)
	mux.HandleFunc("POST /api/accounts/{account}/logs/query", h.queryLogs)
	mux.HandleFunc("GET /api/accounts/{account}/nodes", h.listNodes)
	mux.HandleFunc("POST /api/accounts/{account}/nodes", h.createNode)
	mux.HandleFunc("GET /api/accounts/{account}/nodes/{id}", h.getNode)
	mux.HandleFunc("PATCH /api/accounts/{account}/nodes/{id}", h.renameNode)
	mux.HandleFunc("POST /api/accounts/{account}/nodes/{id}/credential", h.regenerateNodeCredential)
	mux.HandleFunc("DELETE /api/accounts/{account}/nodes/{id}", h.deleteNode)
	mux.HandleFunc("PUT /api/accounts/{account}/nodes/{id}/tags", h.setNodeTags)
	mux.HandleFunc("GET /api/accounts/{account}/nodes/{id}/usage", h.usageNode)
	mux.HandleFunc("GET /api/accounts/{account}/nodes/{id}/logs", h.nodeLogs)
	mux.HandleFunc("GET /api/accounts/{account}/nodes/{id}/logs/tail", h.tailNodeLogs)
	mux.HandleFunc("POST /api/accounts/{account}/node-updates", h.startNodeUpdate)
	mux.HandleFunc("GET /api/accounts/{account}/node-updates/current", h.currentNodeUpdate)
	mux.HandleFunc("POST /api/accounts/{account}/node-updates/current/cancel", h.cancelNodeUpdate)
	mux.HandleFunc("GET /api/orgs/{org}/devices", h.listDevices)
	mux.HandleFunc("POST /api/orgs/{org}/devices", h.createDevice)
	mux.HandleFunc("DELETE /api/orgs/{org}/devices/{id}", h.deleteDevice)
	mux.HandleFunc("GET /api/accounts/{account}/vms", h.listVMs)
	mux.HandleFunc("POST /api/accounts/{account}/vms", h.createVM)
	mux.HandleFunc("GET /api/accounts/{account}/vms/history", h.vmHistory)
	mux.HandleFunc("GET /api/accounts/{account}/vms/{id}", h.getVM)
	mux.HandleFunc("GET /api/accounts/{account}/builder-vms", h.listBuilderVMs)
	mux.HandleFunc("POST /api/accounts/{account}/vms/{id}/start", h.powerVM("start", proto.PowerRunning, ""))
	mux.HandleFunc("POST /api/accounts/{account}/vms/{id}/shutdown", h.powerVM("shutdown", proto.PowerStopped, proto.StopGraceful))
	mux.HandleFunc("POST /api/accounts/{account}/vms/{id}/stop", h.powerVM("stop", proto.PowerStopped, proto.StopHard))
	mux.HandleFunc("POST /api/accounts/{account}/vms/{id}/pause", h.powerVM("pause", proto.PowerPaused, ""))
	mux.HandleFunc("POST /api/accounts/{account}/vms/{id}/hibernate", h.powerVM("hibernate", proto.PowerHibernated, ""))
	mux.HandleFunc("POST /api/accounts/{account}/vms/{id}/resume", h.powerVM("resume", proto.PowerRunning, ""))
	mux.HandleFunc("DELETE /api/accounts/{account}/vms/{id}", h.deleteVM)
	mux.HandleFunc("PUT /api/accounts/{account}/vms/{id}/tags", h.setVMTags)
	mux.HandleFunc("PUT /api/accounts/{account}/vms/{id}/auto-suspend", h.setAutoSuspend)
	mux.HandleFunc("PUT /api/accounts/{account}/vms/{id}/delete-after", h.setDeleteAfter)
	mux.HandleFunc("PUT /api/accounts/{account}/vms/{id}/networks", h.setVMNetworks)
	mux.HandleFunc("PUT /api/accounts/{account}/vms/{id}/disks", h.setVMDisks)
	mux.HandleFunc("GET /api/accounts/{account}/vms/{id}/usage", h.usageVM)
	mux.HandleFunc("GET /api/accounts/{account}/vms/{id}/logs", h.vmLogs)
	mux.HandleFunc("GET /api/accounts/{account}/vms/{id}/logs/tail", h.tailVMLogs)
	mux.HandleFunc("GET /api/accounts/{account}/vms/{id}/processes", h.vmProcesses)
	mux.HandleFunc("GET /api/accounts/{account}/vms/{id}/egress", h.vmEgress)
	mux.HandleFunc("GET /api/accounts/{account}/vms/{id}/integrations", h.vmIntegrations)
	mux.HandleFunc("GET /api/accounts/{account}/vms/{id}/snapshots", h.listSnapshots)
	mux.HandleFunc("POST /api/accounts/{account}/vms/{id}/snapshots", h.createSnapshot)
	mux.HandleFunc("DELETE /api/accounts/{account}/vms/{id}/snapshots/{sid}", h.deleteSnapshot)
	mux.HandleFunc("POST /api/accounts/{account}/vms/{id}/snapshots/{sid}/restore", h.restoreSnapshot)
	mux.HandleFunc("POST /api/accounts/{account}/vms/{id}/snapshots/{sid}/fork", h.forkSnapshot)
	mux.HandleFunc("GET /api/accounts/{account}/networks", h.listNetworks)
	mux.HandleFunc("POST /api/accounts/{account}/networks", h.createNetwork)
	mux.HandleFunc("DELETE /api/accounts/{account}/networks/{id}", h.deleteNetwork)
	mux.HandleFunc("PUT /api/accounts/{account}/networks/{id}/tags", h.setNetworkTags)
	mux.HandleFunc("GET /api/accounts/{account}/disks", h.listDisks)
	mux.HandleFunc("POST /api/accounts/{account}/disks", h.createDisk)
	mux.HandleFunc("GET /api/accounts/{account}/disks/{id}", h.getDisk)
	mux.HandleFunc("DELETE /api/accounts/{account}/disks/{id}", h.deleteDisk)
	mux.HandleFunc("PUT /api/accounts/{account}/disks/{id}/tags", h.setDiskTags)
	mux.HandleFunc("POST /api/accounts/{account}/disks/{id}/copy", h.copyDisk)
	mux.HandleFunc("POST /api/accounts/{account}/disks/{id}/grow", h.growDisk)
	mux.HandleFunc("POST /api/accounts/{account}/disks/{id}/release", h.releaseDisk)
	users := a.Require(mux)
	return h, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasPrefix(r.URL.Path, "/grafana/logs/") {
			h.logsProxy(w, r)
			return
		}
		if strings.HasPrefix(r.URL.Path, "/grafana/") {
			h.promProxy(w, r)
			return
		}
		users.ServeHTTP(w, r)
	})
}

func (h *api) me(w http.ResponseWriter, r *http.Request) {
	p, _ := auth.PrincipalFrom(r.Context())
	ms, err := h.store.Memberships(r.Context(), p.User.ID)
	if err != nil {
		serverError(w, "memberships", err)
		return
	}
	orgs := make([]orgJSON, 0, len(ms))
	for _, m := range ms {
		orgs = append(orgs, toOrgJSON(m))
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"user":          map[string]any{"id": p.User.ID, "email": p.User.Email, "name": p.User.Name, "platformAdmin": p.User.PlatformAdmin},
		"orgs":          orgs,
		"accounts":      h.meAccounts(p.User.ID),
		"docsURL":       h.docsURL,
		"version":       version.Version,
		"latestVersion": h.newer(),
	})
}

func (h *api) sessions(w http.ResponseWriter, r *http.Request) {
	p, _ := auth.PrincipalFrom(r.Context())
	ss, err := h.store.Sessions(r.Context(), p.User.ID)
	if err != nil {
		serverError(w, "sessions", err)
		return
	}
	type sessionJSON struct {
		ID         uuid.UUID         `json:"id"`
		Kind       store.SessionKind `json:"kind"`
		UserAgent  string            `json:"userAgent"`
		IP         string            `json:"ip"`
		CreatedAt  time.Time         `json:"createdAt"`
		LastUsedAt time.Time         `json:"lastUsedAt"`
		ExpiresAt  time.Time         `json:"expiresAt"`
		Current    bool              `json:"current"`
	}
	out := make([]sessionJSON, 0, len(ss))
	for _, s := range ss {
		out = append(out, sessionJSON{s.ID, s.Kind, s.UserAgent, s.IP, s.CreatedAt, s.LastUsedAt, s.ExpiresAt, s.ID == p.Session.ID})
	}
	writeJSON(w, http.StatusOK, out)
}

func (h *api) revokeSession(w http.ResponseWriter, r *http.Request) {
	p, _ := auth.PrincipalFrom(r.Context())
	id, err := uuid.Parse(r.PathValue("id"))
	if err != nil {
		writeError(w, http.StatusNotFound, "not found")
		return
	}
	ip, ua := auth.RequestMeta(r)
	err = h.store.InTx(r.Context(), func(tx *store.Store) error {
		if err := tx.RevokeSession(r.Context(), p.User.ID, id); err != nil {
			return err
		}
		return tx.Audit(r.Context(), store.AuditEntry{
			ActorKind: store.ActorUser, ActorID: p.User.ID.String(), Action: store.ActionSessionRevoke,
			Resource: "session/" + id.String(), Result: store.ResultAllowed, IP: ip, UserAgent: ua,
		})
	})
	if errors.Is(err, store.ErrNotFound) {
		writeError(w, http.StatusNotFound, "not found")
		return
	}
	if err != nil {
		serverError(w, "revoke session", err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (h *api) adminAudit(w http.ResponseWriter, r *http.Request) {
	p, _ := auth.PrincipalFrom(r.Context())
	if !p.User.PlatformAdmin {
		ip, ua := auth.RequestMeta(r)
		if err := h.store.Audit(r.Context(), store.AuditEntry{
			ActorKind: store.ActorUser, ActorID: p.User.ID.String(), Action: store.ActionAuditRead,
			Resource: "audit", Result: store.ResultDenied, IP: ip, UserAgent: ua,
		}); err != nil {
			slog.Error("audit denied audit read", "user", p.User.ID, "err", err)
		}
		writeError(w, http.StatusForbidden, "forbidden")
		return
	}
	f, err := auditFilter(r)
	if err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	h.writeAuditPage(w, r, f)
}

func (h *api) writeAuditPage(w http.ResponseWriter, r *http.Request, f store.AuditFilter) {
	entries, err := h.store.AuditEntries(r.Context(), f)
	if err != nil {
		serverError(w, "audit entries", err)
		return
	}
	type entryJSON struct {
		ID        int64           `json:"id"`
		At        time.Time       `json:"at"`
		ActorKind store.ActorKind `json:"actorKind"`
		ActorID   string          `json:"actorId"`
		OrgID     *uuid.UUID      `json:"orgId"`
		Action    string          `json:"action"`
		Resource  string          `json:"resource"`
		Result    store.Result    `json:"result"`
		IP        string          `json:"ip"`
		UserAgent string          `json:"userAgent"`
		Details   map[string]any  `json:"details"`
	}
	out := make([]entryJSON, 0, len(entries))
	for _, e := range entries {
		out = append(out, entryJSON{e.ID, e.At, e.ActorKind, e.ActorID, e.OrgID, e.Action, e.Resource, e.Result, e.IP, e.UserAgent, e.Details})
	}
	var next *int64
	if len(entries) == f.Limit {
		next = &entries[len(entries)-1].ID
	}
	writeJSON(w, http.StatusOK, map[string]any{"entries": out, "next": next})
}

func auditFilter(r *http.Request) (store.AuditFilter, error) {
	q := r.URL.Query()
	f := store.AuditFilter{ActorID: q.Get("actor"), Action: q.Get("action"), Limit: 50}
	var err error
	if v := q.Get("org"); v != "" {
		id, err := uuid.Parse(v)
		if err != nil {
			return f, errors.New("invalid org")
		}
		f.OrgID = &id
	}
	for key, dst := range map[string]*time.Time{"from": &f.From, "to": &f.To} {
		if v := q.Get(key); v != "" {
			if *dst, err = time.Parse(time.RFC3339, v); err != nil {
				return f, errors.New("invalid " + key)
			}
		}
	}
	if v := q.Get("before"); v != "" {
		if f.Before, err = strconv.ParseInt(v, 10, 64); err != nil || f.Before < 1 {
			return f, errors.New("invalid before")
		}
	}
	if v := q.Get("limit"); v != "" {
		if f.Limit, err = strconv.Atoi(v); err != nil || f.Limit < 1 {
			return f, errors.New("invalid limit")
		}
		f.Limit = min(f.Limit, 200)
	}
	return f, nil
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

func writeError(w http.ResponseWriter, status int, msg string) {
	writeJSON(w, status, map[string]string{"error": msg})
}

func serverError(w http.ResponseWriter, what string, err error) {
	slog.Error(what, "err", err)
	writeError(w, http.StatusInternalServerError, "internal error")
}
