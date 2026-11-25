package api

import (
	"context"
	"encoding/json"
	"errors"
	"maps"
	"net/http"
	"slices"
	"sync"
	"time"

	"github.com/google/uuid"

	"github.com/asterism-dev/observatory/internal/auth"
	"github.com/asterism-dev/observatory/internal/policy"
	"github.com/asterism-dev/observatory/internal/store"
	"github.com/asterism-dev/observatory/internal/telemetry"
)

const (
	logsTimeout  = 30 * time.Second
	logsMaxBody  = 64 << 10
	logsCacheTTL = 30 * time.Second
)

// logsHubWait is how long an explorer query waits for a hub-wide slot before a 429.
var logsHubWait = 5 * time.Second

var errLogsBusy = errors.New("too many concurrent log queries")

// logStreams are the known VM and node streams; image streams are build ids.
var logStreams = map[telemetry.GroupKind][]string{
	telemetry.KindVM:   {"service", "console", "app", "system", "egress"},
	telemetry.KindNode: {"observatory-node", "firecracker"},
}

type logGroupJSON struct {
	Kind    telemetry.GroupKind `json:"kind"`
	ID      uuid.UUID           `json:"id"`
	Name    string              `json:"name"`
	Deleted bool                `json:"deleted"`
	Streams int                 `json:"streams"`
	LastAt  time.Time           `json:"lastAt"`
}

type logStreamJSON struct {
	Name   string        `json:"name"`
	LastAt time.Time     `json:"lastAt"`
	Build  *logBuildJSON `json:"build,omitempty"`
}

type logBuildJSON struct {
	StartedAt *time.Time `json:"startedAt"`
	Status    string     `json:"status"`
}

type logGroupCache struct {
	mu   sync.Mutex
	orgs map[uuid.UUID]*logGroupEntry
}

type logGroupEntry struct {
	mu     sync.Mutex
	at     time.Time
	groups []telemetry.LogGroup
}

// get returns org's groups loaded less than logsCacheTTL ago, else loads them; callers of one org wait for a single load.
func (c *logGroupCache) get(org uuid.UUID, now time.Time, load func() ([]telemetry.LogGroup, error)) ([]telemetry.LogGroup, error) {
	c.mu.Lock()
	if c.orgs == nil {
		c.orgs = map[uuid.UUID]*logGroupEntry{}
	}
	e := c.orgs[org]
	if e == nil {
		e = &logGroupEntry{}
		c.orgs[org] = e
	}
	c.mu.Unlock()
	e.mu.Lock()
	defer e.mu.Unlock()
	if !e.at.IsZero() && now.Sub(e.at) < logsCacheTTL {
		return e.groups, nil
	}
	groups, err := load()
	if err != nil {
		return nil, err
	}
	e.groups, e.at = groups, now
	return groups, nil
}

// logsRequest checks telemetry, the account, logs:read and the caller's rate limit; it writes errors itself.
func (h *api) logsRequest(w http.ResponseWriter, r *http.Request) (acc store.Account, user uuid.UUID, ok bool) {
	if h.telemetry == nil {
		writeError(w, http.StatusNotFound, "not found")
		return acc, user, false
	}
	acc, ok = h.accountFromPath(w, r)
	if !ok || !h.authorize(w, r, acc.ID, "telemetry:logs:read", policy.NewID("telemetry", acc.ID, "logs", "-"), nil) {
		return acc, user, false
	}
	p, _ := auth.PrincipalFrom(r.Context())
	if !h.logsLimit.allow(p.User.ID, h.now()) {
		writeError(w, http.StatusTooManyRequests, "rate limit exceeded")
		return acc, user, false
	}
	return acc, p.User.ID, true
}

// logsSlot takes one of user's query slots and one of the hub's, waiting up to logsHubWait for the latter; the caller calls done.
func (h *api) logsSlot(ctx context.Context, user uuid.UUID) (done func(), err error) {
	release, ok := h.logsQueries.acquire(user)
	if !ok {
		return nil, errLogsBusy
	}
	t := time.NewTimer(logsHubWait)
	defer t.Stop()
	select {
	case h.logsHub <- struct{}{}:
		return func() { <-h.logsHub; release() }, nil
	case <-t.C:
	case <-ctx.Done():
	}
	release()
	return nil, errLogsBusy
}

func logsError(w http.ResponseWriter, err error) {
	if errors.Is(err, errLogsBusy) {
		writeError(w, http.StatusTooManyRequests, err.Error())
		return
	}
	dashboardQueryError(w, err)
}

// clampLogsRange bounds from by the store's retention; it writes a 400 for an empty range.
func (h *api) clampLogsRange(w http.ResponseWriter, from, to time.Time) (time.Time, time.Time, bool) {
	if oldest := h.now().Add(-h.logsRetention); from.Before(oldest) {
		from = oldest
	}
	if !from.Before(to) {
		writeError(w, http.StatusBadRequest, "invalid range")
		return from, to, false
	}
	return from, to, true
}

func groupFromPath(w http.ResponseWriter, r *http.Request) (telemetry.GroupRef, bool) {
	kind, ok := telemetry.ParseGroupKind(r.PathValue("kind"))
	raw := r.PathValue("id")
	id, err := uuid.Parse(raw)
	if !ok || err != nil || id.String() != raw {
		writeError(w, http.StatusBadRequest, "invalid log group")
		return telemetry.GroupRef{}, false
	}
	return telemetry.GroupRef{Kind: kind, ID: id}, true
}

// groupInAccount parses {kind}/{id} and resolves the account's groups the caller may read; another group is not found.
func (h *api) groupInAccount(w http.ResponseWriter, r *http.Request, acc store.Account) (telemetry.GroupRef, bool) {
	g, ok := groupFromPath(w, r)
	if !ok {
		return g, false
	}
	groups, err := h.accountLogGroups(r, acc)
	if err != nil {
		serverError(w, "log groups", err)
		return g, false
	}
	if _, ok := groups[g]; !ok {
		writeError(w, http.StatusNotFound, "not found")
		return g, false
	}
	return g, true
}

func (h *api) listLogGroups(w http.ResponseWriter, r *http.Request) {
	acc, user, ok := h.logsRequest(w, r)
	if !ok {
		return
	}
	var kind telemetry.GroupKind
	if v := r.URL.Query().Get("kind"); v != "" {
		if kind, ok = telemetry.ParseGroupKind(v); !ok {
			writeError(w, http.StatusBadRequest, "invalid kind")
			return
		}
	}
	groups, err := h.logGroups.get(acc.OrgID, h.now(), func() ([]telemetry.LogGroup, error) {
		done, err := h.logsSlot(r.Context(), user)
		if err != nil {
			return nil, err
		}
		defer done()
		ctx, cancel := context.WithTimeout(r.Context(), logsTimeout)
		defer cancel()
		return h.telemetry.LogGroups(ctx, acc.OrgID, h.now().Add(-h.logsRetention))
	})
	if err != nil {
		logsError(w, err)
		return
	}
	names, err := h.accountLogGroups(r, acc)
	if err != nil {
		serverError(w, "log groups", err)
		return
	}
	out := []logGroupJSON{}
	for _, g := range groups {
		n, ok := names[telemetry.GroupRef{Kind: g.Kind, ID: g.ID}]
		if !ok || (kind != "" && g.Kind != kind) {
			continue
		}
		out = append(out, logGroupJSON{Kind: g.Kind, ID: g.ID, Name: n.name, Deleted: !n.live, Streams: g.Streams, LastAt: g.LastAt})
	}
	writeJSON(w, http.StatusOK, map[string]any{"retentionSeconds": int64(h.logsRetention.Seconds()), "groups": out})
}

type logGroupName struct {
	name string
	live bool
}

// accountLogGroups names the account's VMs (builders and deleted ones included), nodes and images whose logs the caller may read.
func (h *api) accountLogGroups(r *http.Request, acc store.Account) (map[telemetry.GroupRef]logGroupName, error) {
	ctx := r.Context()
	out := map[telemetry.GroupRef]logGroupName{}
	add := func(kind telemetry.GroupKind, id uuid.UUID, name string, live bool, action string, pid policy.ID, rc policy.Context) {
		if h.can(r, acc.ID, action, pid, rc) {
			out[telemetry.GroupRef{Kind: kind, ID: id}] = logGroupName{name, live}
		}
	}
	history, err := h.store.VMHistory(ctx, acc.ID)
	if err != nil {
		return nil, err
	}
	for _, v := range history {
		add(telemetry.KindVM, v.ID, v.Name, false, "compute:vm:metrics", policy.NewID("compute", acc.ID, "vm", v.ID.String()), nil)
	}
	vms, err := h.store.AccountVMs(ctx, acc.ID)
	if err != nil {
		return nil, err
	}
	builders, err := h.store.BuilderVMs(ctx, acc.OrgID)
	if err != nil {
		return nil, err
	}
	for _, v := range append(vms, builders...) {
		if v.AccountID == acc.ID {
			add(telemetry.KindVM, v.ID, v.Name, true, "compute:vm:metrics", vmID(v), resourceContext(v.Tags, v.CreatedBy))
		}
	}
	nodes, err := h.store.AccountNodes(ctx, acc.ID)
	if err != nil {
		return nil, err
	}
	for _, n := range nodes {
		add(telemetry.KindNode, n.ID, n.Name, true, "compute:node:metrics", nodeID(n), resourceContext(n.Tags, n.CreatedBy))
	}
	images, err := h.store.AccountImages(ctx, acc.ID)
	if err != nil {
		return nil, err
	}
	for _, img := range images {
		add(telemetry.KindImage, img.ID, img.Name, true, "images:image:read", imageID(img), resourceContext(img.Tags, img.CreatedBy))
	}
	return out, nil
}

func (h *api) listLogStreams(w http.ResponseWriter, r *http.Request) {
	acc, user, ok := h.logsRequest(w, r)
	if !ok {
		return
	}
	g, ok := h.groupInAccount(w, r, acc)
	if !ok {
		return
	}
	done, err := h.logsSlot(r.Context(), user)
	if err != nil {
		logsError(w, err)
		return
	}
	defer done()
	ctx, cancel := context.WithTimeout(r.Context(), logsTimeout)
	defer cancel()
	streams, err := h.telemetry.LogGroupStreams(ctx, acc.OrgID, g, h.now().Add(-h.logsRetention))
	if err != nil {
		logsError(w, err)
		return
	}
	builds := map[string]store.ImageBuild{}
	if g.Kind == telemetry.KindImage {
		bs, err := h.store.ImageBuilds(r.Context(), g.ID)
		if err != nil {
			serverError(w, "image builds", err)
			return
		}
		for _, b := range bs {
			builds[b.ID.String()] = b
		}
	}
	out := make([]logStreamJSON, 0, len(streams))
	for _, s := range streams {
		j := logStreamJSON{Name: s.Name, LastAt: s.LastAt}
		if b, ok := builds[s.Name]; ok {
			j.Build = &logBuildJSON{StartedAt: b.StartedAt, Status: b.State}
		}
		out = append(out, j)
	}
	writeJSON(w, http.StatusOK, out)
}

// logEntriesQuery parses the detail-page log filters plus the group's stream; it writes errors itself.
func (h *api) logEntriesQuery(w http.ResponseWriter, r *http.Request) (q telemetry.LogQuery, user uuid.UUID, ok bool) {
	acc, user, ok := h.logsRequest(w, r)
	if !ok {
		return q, user, false
	}
	g, ok := groupFromPath(w, r)
	if !ok {
		return q, user, false
	}
	f, ok := logQuery(w, r)
	if !ok {
		return q, user, false
	}
	stream := r.URL.Query().Get("stream")
	// An image stream that is no build id would scope GroupLogQuery to all of the image's builds.
	valid := stream == "" || slices.Contains(logStreams[g.Kind], stream)
	if id, err := uuid.Parse(stream); g.Kind == telemetry.KindImage && err == nil && id.String() == stream {
		valid = true
	}
	if !valid {
		writeError(w, http.StatusBadRequest, "invalid stream")
		return q, user, false
	}
	if _, ok := h.groupInAccount(w, r, acc); !ok {
		return q, user, false
	}
	q = h.telemetry.GroupLogQuery(acc.OrgID, g, stream)
	q.Text, q.Level, q.Fields = f.Text, f.Level, f.Fields
	return q, user, true
}

func (h *api) listLogEntries(w http.ResponseWriter, r *http.Request) {
	q, user, ok := h.logEntriesQuery(w, r)
	if !ok {
		return
	}
	v := r.URL.Query()
	to := h.now()
	var err error
	if s := v.Get("to"); s != "" {
		if to, err = time.Parse(time.RFC3339, s); err != nil {
			writeError(w, http.StatusBadRequest, "invalid to")
			return
		}
	}
	from := to.Add(-time.Hour)
	if s := v.Get("from"); s != "" {
		if from, err = time.Parse(time.RFC3339, s); err != nil {
			writeError(w, http.StatusBadRequest, "invalid from")
			return
		}
	}
	if q.From, q.To, ok = h.clampLogsRange(w, from, to); !ok {
		return
	}
	done, err := h.logsSlot(r.Context(), user)
	if err != nil {
		logsError(w, err)
		return
	}
	defer done()
	ctx, cancel := context.WithTimeout(r.Context(), logsTimeout)
	defer cancel()
	h.writeLogLines(w, r.WithContext(ctx), q, streamFixer(q))
}

// streamFixer fills the stream the explorer shows: node lines carry it as source, image lines as the build id.
func streamFixer(q telemetry.LogQuery) func(*telemetry.LogLine) {
	switch {
	case q.Node != uuid.Nil:
		return func(l *telemetry.LogLine) { l.Stream = l.Source }
	case q.Image != uuid.Nil:
		return func(l *telemetry.LogLine) { l.Stream, _ = l.Fields["observatory.build"].(string) }
	}
	return nil
}

func (h *api) tailLogEntries(w http.ResponseWriter, r *http.Request) {
	q, user, ok := h.logEntriesQuery(w, r)
	if !ok {
		return
	}
	release, ok := h.logsTails.acquire(user)
	if !ok {
		writeError(w, http.StatusTooManyRequests, "too many live tails")
		return
	}
	defer release()
	h.tailLogs(w, r, q, "explorer", q.Org, streamFixer(q))
}

func (h *api) queryLogs(w http.ResponseWriter, r *http.Request) {
	acc, user, ok := h.logsRequest(w, r)
	if !ok {
		return
	}
	var body struct {
		Query  string
		Groups []struct {
			Kind string
			ID   uuid.UUID
		}
		From, To *time.Time
		Limit    int
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, logsMaxBody)).Decode(&body); err != nil {
		if mbe := (*http.MaxBytesError)(nil); errors.As(err, &mbe) {
			writeError(w, http.StatusRequestEntityTooLarge, "request body too large")
		} else {
			writeError(w, http.StatusBadRequest, "invalid body")
		}
		return
	}
	refs := make([]telemetry.GroupRef, 0, len(body.Groups))
	for _, g := range body.Groups {
		kind, ok := telemetry.ParseGroupKind(g.Kind)
		if !ok {
			writeError(w, http.StatusBadRequest, "invalid group kind")
			return
		}
		refs = append(refs, telemetry.GroupRef{Kind: kind, ID: g.ID})
	}
	allowed, err := h.accountLogGroups(r, acc)
	if err != nil {
		serverError(w, "log groups", err)
		return
	}
	for _, g := range refs {
		if _, ok := allowed[g]; !ok {
			writeError(w, http.StatusNotFound, "not found")
			return
		}
	}
	if len(refs) == 0 {
		refs = slices.Collect(maps.Keys(allowed))
	}
	to := h.now()
	if body.To != nil {
		to = *body.To
	}
	from := to.Add(-time.Hour)
	if body.From != nil {
		from = *body.From
	}
	if from, to, ok = h.clampLogsRange(w, from, to); !ok {
		return
	}
	if body.Query == "" {
		body.Query = "*"
	}
	done, err := h.logsSlot(r.Context(), user)
	if err != nil {
		logsError(w, err)
		return
	}
	defer done()
	ctx, cancel := context.WithTimeout(r.Context(), logsTimeout)
	defer cancel()
	res, err := h.telemetry.ExplorerQuery(ctx, acc.OrgID, refs, body.Query, from, to, body.Limit)
	if err != nil {
		logsError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"columns": res.Columns, "rows": res.Rows, "stats": res.Stats})
}
