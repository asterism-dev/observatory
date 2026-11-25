package store_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/asterism-dev/observatory/internal/db/dbtest"
	"github.com/asterism-dev/observatory/internal/integrations"
	"github.com/asterism-dev/observatory/internal/store"
)

const (
	dummyGH      = "ghp_dummy0000000000000000"
	dummyLinear  = "lin_api_dummy000000000000"
	dummyAccess  = "sk-ant-oat01-dummyaccess0000"
	dummyRefresh = "sk-ant-ort01-dummyrefresh000"
)

func newIntegrationStore(t *testing.T) (*store.Store, *pgxpool.Pool, uuid.UUID, store.Org, store.Team) {
	t.Helper()
	pool := dbtest.New(t)
	s := store.New(pool).WithMasterKey(testKey(1))
	u := login(t, s, "integ")
	org := mustCreateOrg(t, s, "I", u.User.ID)
	team, err := s.CreateTeam(context.Background(), org.ID, "core")
	if err != nil {
		t.Fatal(err)
	}
	return s, pool, u.User.ID, org, team
}

// integ is an integration in org's default account.
func integ(org store.Org, by uuid.UUID, kind integrations.Kind, source integrations.Source) store.Integration {
	return store.Integration{OrgID: org.ID, Kind: kind, Source: source, CreatedBy: by, UpdatedBy: by}
}

func ownedBy(v store.Integration, user uuid.UUID) store.Integration {
	v.Tags = map[string]string{store.OwnerTag: user.String()}
	return v
}

// mustCreateIntegration creates v, in its org's default account when it names none.
func mustCreateIntegration(t *testing.T, s *store.Store, v store.Integration, sec store.IntegrationSecret) store.Integration {
	t.Helper()
	if v.AccountID == uuid.Nil {
		v.AccountID = defaultAccount(t, s, v.OrgID)
	}
	got, err := s.CreateIntegration(context.Background(), v, sec)
	if err != nil {
		t.Fatal(err)
	}
	return got
}

// mustIntegration finds id among org's integrations, whatever their account.
func mustIntegration(t *testing.T, s *store.Store, org, id uuid.UUID) store.Integration {
	t.Helper()
	snap, err := s.AccountSnapshot(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	for _, acc := range snap.InOrg(org) {
		if v, err := s.Integration(context.Background(), acc, id); err == nil {
			return v
		}
	}
	t.Fatalf("integration %s not found", id)
	return store.Integration{}
}

func allowAll(store.Integration) bool { return true }

// vmIn is a VM of org's default account created by user, as boot resolves for it.
func vmIn(t *testing.T, s *store.Store, org store.Org, user uuid.UUID) store.VM {
	t.Helper()
	snap, err := s.AccountSnapshot(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	acc, _ := snap.Default(org.ID)
	return store.VM{OrgID: org.ID, AccountID: acc, CreatedBy: user}
}

func defaultAccount(t *testing.T, s *store.Store, org uuid.UUID) uuid.UUID {
	t.Helper()
	snap, err := s.AccountSnapshot(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	acc, ok := snap.Default(org)
	if !ok {
		t.Fatalf("org %s has no default account", org)
	}
	return acc
}

func resolveIntegrations(t *testing.T, s *store.Store, vm store.VM, may func(store.Integration) bool) map[integrations.Kind]store.ResolvedIntegration {
	t.Helper()
	list, err := s.ResolveVMIntegrations(context.Background(), vm, may)
	if err != nil {
		t.Fatal(err)
	}
	out := map[integrations.Kind]store.ResolvedIntegration{}
	for _, r := range list {
		out[r.Kind] = r
	}
	return out
}

func placeholderOfIntegration(t *testing.T, pool *pgxpool.Pool, id uuid.UUID) (p string) {
	t.Helper()
	if err := pool.QueryRow(context.Background(), "SELECT placeholder FROM integrations WHERE id = $1", id).Scan(&p); err != nil {
		t.Fatal(err)
	}
	return p
}

func TestIntegrationRoundTrip(t *testing.T) {
	ctx := context.Background()
	s, _, uid, org, _ := newIntegrationStore(t)
	exp := time.Now().Add(30 * 24 * time.Hour).Truncate(time.Second)
	v := integ(org, uid, integrations.GitHub, integrations.SourcePAT)
	v.Account, v.ScopesInfo, v.ProviderExpiresAt, v.Tags = "octo", "repo", &exp, map[string]string{"k": "v"}
	created := mustCreateIntegration(t, s, v, store.IntegrationSecret{Token: dummyGH})
	got := mustIntegration(t, s, org.ID, created.ID)
	vm := vmIn(t, s, org, uid)
	if got.ID != created.ID || got.OrgID != org.ID || got.AccountID != vm.AccountID || created.AccountID != vm.AccountID || got.Kind != integrations.GitHub || got.Source != integrations.SourcePAT ||
		got.Scope != store.EnvScopeOrg || got.OwnerID != nil || got.Tags["k"] != "v" || got.Mode != integrations.ModeProxy ||
		got.Account != "octo" || got.ScopesInfo != "repo" || got.ProviderExpiresAt == nil || !got.ProviderExpiresAt.Equal(exp) ||
		got.AccessExpiresAt != nil || got.Status != store.IntegrationOK || got.LastError != "" || got.WasInVM ||
		got.CreatedBy != uid || got.UpdatedBy != uid || !got.CreatedAt.Equal(created.CreatedAt) || !got.UpdatedAt.Equal(created.UpdatedAt) ||
		created.Mode != got.Mode || created.Status != got.Status {
		t.Fatalf("created %+v got %+v", created, got)
	}
	list, err := s.Integrations(ctx, vm.AccountID)
	if err != nil || len(list) != 1 || list[0].ID != created.ID {
		t.Fatalf("list %+v %v", list, err)
	}
	if _, err := s.Integration(ctx, vm.AccountID, uuid.New()); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("missing: %v", err)
	}
	if _, err := s.Integration(ctx, org.ID, created.ID); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("by another id than the account: %v", err)
	}
	tagged, err := s.SetIntegrationTags(ctx, vm.AccountID, created.ID, map[string]string{"x": "y"})
	if err != nil || len(tagged.Tags) != 1 || tagged.Tags["x"] != "y" {
		t.Fatalf("tags %+v %v", tagged, err)
	}
	if _, err := s.SetIntegrationTags(ctx, uuid.New(), created.ID, nil); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("tags in another account: %v", err)
	}
	res := resolveIntegrations(t, s, vmIn(t, s, org, uid), allowAll)
	r, ok := res[integrations.GitHub]
	if !ok || len(res) != 1 || r.Token != dummyGH || !regexp.MustCompile(`^obsph_[a-z2-7]{32}$`).MatchString(r.Placeholder) || r.ID != created.ID {
		t.Fatalf("resolved %d %v", len(res), ok)
	}
	sec := store.IntegrationSecret{Token: dummyGH, Refresh: dummyRefresh}
	for _, out := range []string{fmt.Sprint(r), fmt.Sprintf("%+v", r), fmt.Sprintf("%#v", r), fmt.Sprint(sec), fmt.Sprintf("%#v", sec)} {
		if strings.Contains(out, dummyGH) || strings.Contains(out, dummyRefresh) || strings.Contains(out, r.Placeholder) {
			t.Fatalf("leaked in %q", out)
		}
	}
	for _, x := range []any{r, sec, []store.ResolvedIntegration{r}} {
		b, err := json.Marshal(x)
		if err != nil || bytes.Contains(b, []byte(dummyGH)) || bytes.Contains(b, []byte(dummyRefresh)) || bytes.Contains(b, []byte(r.Placeholder)) {
			t.Fatalf("json leaked: %s %v", b, err)
		}
	}
}

func TestIntegrationSeveralPerKind(t *testing.T) {
	s, _, uid, org, _ := newIntegrationStore(t)
	other := login(t, s, "integ-other").User.ID
	for _, v := range []store.Integration{
		integ(org, uid, integrations.GitHub, integrations.SourcePAT),
		integ(org, uid, integrations.GitHub, integrations.SourcePAT),
		ownedBy(integ(org, uid, integrations.Claude, integrations.SourceSetupToken), uid),
		ownedBy(integ(org, other, integrations.Claude, integrations.SourceSetupToken), other),
	} {
		mustCreateIntegration(t, s, v, store.IntegrationSecret{Token: dummyGH})
	}
}

func TestIntegrationSealed(t *testing.T) {
	ctx := context.Background()
	s, pool, uid, org, _ := newIntegrationStore(t)
	vm := vmIn(t, s, org, uid)
	gh := mustCreateIntegration(t, s, integ(org, uid, integrations.GitHub, integrations.SourcePAT), store.IntegrationSecret{Token: dummyGH})
	lin := mustCreateIntegration(t, s, integ(org, uid, integrations.Linear, integrations.SourceAPIKey), store.IntegrationSecret{Token: dummyLinear})
	accessExp := time.Now().Add(time.Hour).Truncate(time.Second)
	cl := mustCreateIntegration(t, s, integ(org, uid, integrations.Claude, integrations.SourceOAuth),
		store.IntegrationSecret{Token: dummyAccess, Refresh: dummyRefresh, AccessExpiresAt: &accessExp})
	if cl.AccessExpiresAt == nil || !mustIntegration(t, s, org.ID, cl.ID).AccessExpiresAt.Equal(accessExp) {
		t.Fatalf("access expiry %+v", cl)
	}
	rows, err := pool.Query(ctx, `SELECT coalesce(ciphertext, ''), coalesce(refresh_ciphertext, '') FROM integrations
		UNION ALL SELECT ciphertext, coalesce(refresh_ciphertext, '') FROM integration_accounts`)
	if err != nil {
		t.Fatal(err)
	}
	for rows.Next() {
		var ct, rct []byte
		if err := rows.Scan(&ct, &rct); err != nil {
			t.Fatal(err)
		}
		for _, tok := range []string{dummyGH, dummyLinear, dummyAccess, dummyRefresh} {
			if bytes.Contains(ct, []byte(tok)) || bytes.Contains(rct, []byte(tok)) {
				t.Fatalf("plain token %q in ciphertext", tok)
			}
		}
	}
	rows.Close()
	if res := resolveIntegrations(t, s, vm, allowAll); res[integrations.Claude].Token != dummyAccess || len(res) != 3 {
		t.Fatalf("claude resolves to %d integrations", len(res))
	}

	execSQL(t, pool, "UPDATE integration_accounts SET nonce = refresh_nonce, ciphertext = refresh_ciphertext WHERE id = $1", cl.ID)
	if _, err := s.ResolveVMIntegrations(ctx, vm, allowAll); err == nil {
		t.Fatal("refresh token opened with the access AAD")
	}
	execSQL(t, pool, "DELETE FROM integrations WHERE id = $1", cl.ID)

	tmp := uuid.New()
	execSQL(t, pool, "UPDATE integrations SET id = $1 WHERE id = $2", tmp, gh.ID)
	execSQL(t, pool, "UPDATE integrations SET id = $1 WHERE id = $2", gh.ID, lin.ID)
	execSQL(t, pool, "UPDATE integrations SET id = $1 WHERE id = $2", lin.ID, tmp)
	if _, err := s.ResolveVMIntegrations(ctx, vm, allowAll); err == nil {
		t.Fatal("swapped rows opened")
	} else if strings.Contains(err.Error(), dummyGH) || strings.Contains(err.Error(), dummyLinear) {
		t.Fatalf("token in error %v", err)
	}
}

func TestIntegrationPlaceholderStable(t *testing.T) {
	ctx := context.Background()
	s, pool, uid, org, _ := newIntegrationStore(t)
	v := mustCreateIntegration(t, s, integ(org, uid, integrations.GitHub, integrations.SourcePAT), store.IntegrationSecret{Token: dummyGH})
	p := placeholderOfIntegration(t, pool, v.ID)
	same := func(step string) {
		t.Helper()
		if got := placeholderOfIntegration(t, pool, v.ID); got != p {
			t.Fatalf("%s: placeholder changed", step)
		}
	}
	replace := func() store.Integration {
		t.Helper()
		old := mustIntegration(t, s, org.ID, v.ID)
		n := old
		n.Account = "new"
		if err := s.ReplaceIntegrationToken(ctx, old, n, store.IntegrationSecret{Token: dummyGH + "2"}); err != nil {
			t.Fatal(err)
		}
		return mustIntegration(t, s, org.ID, v.ID)
	}
	setMode := func(m integrations.Mode) store.Integration {
		t.Helper()
		if err := s.SetIntegrationMode(ctx, mustIntegration(t, s, org.ID, v.ID), m, uid); err != nil {
			t.Fatal(err)
		}
		return mustIntegration(t, s, org.ID, v.ID)
	}
	if got := replace(); got.Account != "new" || got.WasInVM {
		t.Fatalf("replace %+v", got)
	}
	same("replace")
	if got := setMode(integrations.ModeVM); got.Mode != integrations.ModeVM || !got.WasInVM {
		t.Fatalf("vm %+v", got)
	}
	same("vm")
	if got := setMode(integrations.ModeProxy); got.Mode != integrations.ModeProxy || !got.WasInVM {
		t.Fatalf("proxy %+v", got)
	}
	same("proxy")
	if got := replace(); got.WasInVM {
		t.Fatalf("replace in proxy mode keeps WasInVM: %+v", got)
	}
	same("replace again")
	res := resolveIntegrations(t, s, vmIn(t, s, org, uid), allowAll)
	if res[integrations.GitHub].Token != dummyGH+"2" || res[integrations.GitHub].Placeholder != p {
		t.Fatal("resolution after replace")
	}
}

func TestResolveIntegrationsOwnerFirst(t *testing.T) {
	ctx := context.Background()
	s, _, uid, org, team := newIntegrationStore(t)
	member := login(t, s, "integ-member").User.ID
	claude := func(owner *uuid.UUID, tok string) store.Integration {
		v := integ(org, uid, integrations.Claude, integrations.SourceSetupToken)
		if owner != nil {
			v = ownedBy(v, *owner)
		}
		return mustCreateIntegration(t, s, v, store.IntegrationSecret{Token: tok})
	}
	shared := claude(nil, "sk-ant-shared")
	claude(nil, "sk-ant-shared-newer")
	claude(&member, "sk-ant-member")
	claude(&uid, "sk-ant-mine")
	mustCreateIntegration(t, s, integ(org, uid, integrations.Linear, integrations.SourceAPIKey), store.IntegrationSecret{Token: dummyLinear})

	res := resolveIntegrations(t, s, vmIn(t, s, org, uid), allowAll)
	if res[integrations.Claude].Token != "sk-ant-mine" || res[integrations.Linear].Token != dummyLinear || len(res) != 2 {
		t.Fatalf("owner: %d %s", len(res), res[integrations.Claude].ID)
	}
	list, err := s.ResolveVMIntegrations(ctx, vmIn(t, s, org, uid), allowAll)
	if err != nil || list[0].Kind != integrations.Claude || list[1].Kind != integrations.Linear {
		t.Fatalf("order: %v", err)
	}
	if res := resolveIntegrations(t, s, vmIn(t, s, org, login(t, s, "integ-third").User.ID), allowAll); res[integrations.Claude].ID != shared.ID {
		t.Fatal("without an own subscription the oldest unowned one wins, never another member's")
	}
	if res := resolveIntegrations(t, s, vmIn(t, s, org, uuid.Nil), allowAll); res[integrations.Claude].ID != shared.ID {
		t.Fatal("a VM without a creator gets only unowned integrations")
	}
	// may decides even for the owner's own subscription.
	notMine := func(v store.Integration) bool { return v.Tags[store.OwnerTag] == "" }
	if res := resolveIntegrations(t, s, vmIn(t, s, org, uid), notMine); res[integrations.Claude].ID != shared.ID {
		t.Fatal("denied own subscription still resolved")
	}
	if res := resolveIntegrations(t, s, vmIn(t, s, org, uid), func(store.Integration) bool { return false }); len(res) != 0 {
		t.Fatalf("all denied: %d", len(res))
	}

	snap, err := s.AccountSnapshot(ctx)
	if err != nil {
		t.Fatal(err)
	}
	teamAcc, _ := snap.OfTeam(team.ID)
	if res := resolveIntegrations(t, s, store.VM{OrgID: org.ID, AccountID: teamAcc, CreatedBy: uid}, allowAll); len(res) != 0 {
		t.Fatalf("another account's VM resolved %d", len(res))
	}
}

// Former private items are account resources now; their former owner leaving must not delete them.
func TestRemoveMemberKeepsAccountResources(t *testing.T) {
	ctx := context.Background()
	s, pool, uid, org, _ := newIntegrationStore(t)
	member := login(t, s, "integ-member").User.ID
	execSQL(t, pool, `INSERT INTO memberships (org_id, user_id, role) VALUES ($1, $2, 'member')`, org.ID, member)
	acc := vmIn(t, s, org, uid).AccountID
	env := mustCreateEnv(t, s, store.EnvVar{OrgID: org.ID, AccountID: acc, Kind: store.EnvSecret, Name: "MIGRATED", CreatedBy: member}, "v")
	execSQL(t, pool, "UPDATE env_vars SET scope = 'user', user_id = $1 WHERE id = $2", member, env.ID)
	owned := mustCreateIntegration(t, s, ownedBy(integ(org, member, integrations.Claude, integrations.SourceSetupToken), member), store.IntegrationSecret{Token: dummyAccess})
	legacy := mustCreateIntegration(t, s, integ(org, member, integrations.GitHub, integrations.SourcePAT), store.IntegrationSecret{Token: dummyGH})
	execSQL(t, pool, "UPDATE integrations SET scope = 'user', user_id = $1 WHERE id = $2", member, legacy.ID)
	if err := s.RemoveMember(ctx, org.ID, member); err != nil {
		t.Fatal(err)
	}
	if _, err := s.EnvVar(ctx, acc, env.ID); err != nil {
		t.Fatalf("migrated env: %v", err)
	}
	for _, k := range []store.Integration{owned, legacy} {
		mustIntegration(t, s, org.ID, k.ID)
	}
}

func TestCreateNeedsAccount(t *testing.T) {
	ctx := context.Background()
	s, _, uid, org, _ := newIntegrationStore(t)
	if _, err := s.CreateEnvVar(ctx, store.EnvVar{OrgID: org.ID, Kind: store.EnvSecret, Name: "A", CreatedBy: uid}, "v"); err == nil {
		t.Fatal("env without account created")
	}
	if _, err := s.CreateIntegration(ctx, integ(org, uid, integrations.GitHub, integrations.SourcePAT), store.IntegrationSecret{Token: dummyGH}); err == nil {
		t.Fatal("integration without account created")
	}
}

func TestIntegrationStaleWrite(t *testing.T) {
	ctx := context.Background()
	s, pool, uid, org, team := newIntegrationStore(t)
	v := mustCreateIntegration(t, s, integ(org, uid, integrations.GitHub, integrations.SourcePAT), store.IntegrationSecret{Token: dummyGH})
	execSQL(t, pool, "UPDATE integrations SET account_id = (SELECT id FROM accounts WHERE team_id = $1) WHERE id = $2", team.ID, v.ID)
	if err := s.SetIntegrationMode(ctx, v, integrations.ModeVM, uid); !errors.Is(err, store.ErrStale) {
		t.Fatalf("stale mode: %v", err)
	}
	if err := s.ReplaceIntegrationToken(ctx, v, v, store.IntegrationSecret{Token: dummyGH}); !errors.Is(err, store.ErrStale) {
		t.Fatalf("stale replace: %v", err)
	}
	if err := s.DeleteIntegration(ctx, v); !errors.Is(err, store.ErrStale) {
		t.Fatalf("stale delete: %v", err)
	}
	if got := mustIntegration(t, s, org.ID, v.ID); got.Mode != integrations.ModeProxy {
		t.Fatalf("stale write changed it: %+v", got)
	}
	cur := mustIntegration(t, s, org.ID, v.ID)
	if err := s.DeleteIntegration(ctx, cur); err != nil {
		t.Fatal(err)
	}
	if err := s.SetIntegrationMode(ctx, cur, integrations.ModeVM, uid); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("deleted: %v", err)
	}
}

func TestIntegrationRefreshTokenOnlyForOAuth(t *testing.T) {
	ctx := context.Background()
	s, _, uid, org, _ := newIntegrationStore(t)
	if _, err := s.CreateIntegration(ctx, integ(org, uid, integrations.Claude, integrations.SourceOAuth),
		store.IntegrationSecret{Token: dummyAccess}); !errors.Is(err, store.ErrIntegrationRefresh) {
		t.Fatalf("oauth without refresh: %v", err)
	}
	if _, err := s.CreateIntegration(ctx, integ(org, uid, integrations.GitHub, integrations.SourcePAT),
		store.IntegrationSecret{Token: dummyGH, Refresh: dummyRefresh}); !errors.Is(err, store.ErrIntegrationRefresh) {
		t.Fatalf("pat with refresh: %v", err)
	}
	v := mustCreateIntegration(t, s, integ(org, uid, integrations.Claude, integrations.SourceSetupToken), store.IntegrationSecret{Token: dummyAccess})
	n := v
	n.Source = integrations.SourceOAuth
	if err := s.ReplaceIntegrationToken(ctx, v, n, store.IntegrationSecret{Token: dummyAccess}); !errors.Is(err, store.ErrIntegrationRefresh) || strings.Contains(err.Error(), "obsph_") {
		t.Fatalf("replace oauth without refresh: %v", err)
	}
}

func TestIntegrationRefreshNonceRequired(t *testing.T) {
	ctx := context.Background()
	s, pool, uid, org, _ := newIntegrationStore(t)
	exp := time.Now().Add(time.Hour)
	v := mustCreateIntegration(t, s, integ(org, uid, integrations.Claude, integrations.SourceOAuth),
		store.IntegrationSecret{Token: dummyAccess, Refresh: dummyRefresh, AccessExpiresAt: &exp})
	if _, err := pool.Exec(ctx, "UPDATE integration_accounts SET refresh_nonce = NULL WHERE id = $1", v.ID); err == nil {
		t.Fatal("oauth row without refresh nonce accepted")
	}
}

func TestIntegrationAccessExpiryOnlyForOAuth(t *testing.T) {
	ctx := context.Background()
	s, _, uid, org, _ := newIntegrationStore(t)
	exp := time.Now().Add(time.Hour)
	v := mustCreateIntegration(t, s, integ(org, uid, integrations.GitHub, integrations.SourcePAT), store.IntegrationSecret{Token: dummyGH, AccessExpiresAt: &exp})
	if v.AccessExpiresAt != nil || mustIntegration(t, s, org.ID, v.ID).AccessExpiresAt != nil {
		t.Fatal("pat create stored an access expiry")
	}
	if err := s.ReplaceIntegrationToken(ctx, v, v, store.IntegrationSecret{Token: dummyGH, AccessExpiresAt: &exp}); err != nil {
		t.Fatal(err)
	}
	if mustIntegration(t, s, org.ID, v.ID).AccessExpiresAt != nil {
		t.Fatal("pat replace stored an access expiry")
	}
}

type fakeRefresh struct {
	mu      sync.Mutex
	got     []string
	n       int
	err     error
	block   chan struct{}
	entered chan struct{}
	after   func()
}

func (f *fakeRefresh) refresh(_ context.Context, rt string) (integrations.OAuthTokens, error) {
	f.mu.Lock()
	f.got = append(f.got, rt)
	f.n++
	n, err, block, entered, after := f.n, f.err, f.block, f.entered, f.after
	f.mu.Unlock()
	if after != nil {
		defer after()
	}
	if entered != nil {
		entered <- struct{}{}
	}
	if block != nil {
		<-block
	}
	if err != nil {
		return integrations.OAuthTokens{}, err
	}
	return integrations.OAuthTokens{Access: fmt.Sprintf("at-new-%d", n), Refresh: fmt.Sprintf("rt-new-%d", n), ExpiresAt: time.Now().Add(30 * time.Minute)}, nil
}

func (f *fakeRefresh) calls() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return slices.Clone(f.got)
}

func dueClaude(t *testing.T, s *store.Store, org store.Org, uid uuid.UUID, in time.Duration) store.AccountRef {
	t.Helper()
	exp := time.Now().Add(in)
	v := mustCreateIntegration(t, s, integ(org, uid, integrations.Claude, integrations.SourceOAuth),
		store.IntegrationSecret{Token: dummyAccess, Refresh: dummyRefresh, AccessExpiresAt: &exp})
	return store.AccountRef{OrgID: org.ID, ID: v.ID}
}

func TestRefreshIntegrationRotates(t *testing.T) {
	ctx := context.Background()
	s, _, uid, org, _ := newIntegrationStore(t)
	ref := dueClaude(t, s, org, uid, 10*time.Minute)
	before := time.Now().Add(time.Hour)
	due, err := s.DueOAuthRefreshes(ctx, before)
	if err != nil || len(due) != 1 || due[0] != ref {
		t.Fatalf("due %v %v", due, err)
	}
	f := &fakeRefresh{}
	if ok, err := s.RefreshIntegration(ctx, ref, before, f.refresh); !ok || err != nil {
		t.Fatalf("refresh %v %v", ok, err)
	}
	if res := resolveIntegrations(t, s, vmIn(t, s, org, uid), allowAll); res[integrations.Claude].Token != "at-new-1" {
		t.Fatal("resolution after refresh")
	}
	if ok, err := s.RefreshIntegration(ctx, ref, before, f.refresh); !ok || err != nil {
		t.Fatalf("second refresh %v %v", ok, err)
	}
	if got := f.calls(); !slices.Equal(got, []string{dummyRefresh, "rt-new-1"}) {
		t.Fatalf("refresh tokens passed: %d calls, rotation stored: %v", len(got), len(got) == 2 && got[1] == "rt-new-1")
	}
	if got := mustIntegration(t, s, org.ID, ref.ID); got.Status != store.IntegrationOK || got.LastError != "" || got.AccessExpiresAt == nil || time.Until(*got.AccessExpiresAt) < 20*time.Minute {
		t.Fatalf("after refresh %+v", got)
	}
}

func TestRefreshIntegrationNoDoubleRun(t *testing.T) {
	ctx := context.Background()
	s, _, uid, org, _ := newIntegrationStore(t)
	ref := dueClaude(t, s, org, uid, 10*time.Minute)
	before := time.Now().Add(time.Hour)
	f := &fakeRefresh{block: make(chan struct{}), entered: make(chan struct{}, 2)}
	type result struct {
		ok  bool
		err error
	}
	first := make(chan result, 1)
	go func() {
		ok, err := s.RefreshIntegration(ctx, ref, before, f.refresh)
		first <- result{ok, err}
	}()
	<-f.entered
	ok, err := s.RefreshIntegration(ctx, ref, before, f.refresh)
	close(f.block)
	if ok || err != nil {
		t.Fatalf("second while locked: %v %v", ok, err)
	}
	if r := <-first; !r.ok || r.err != nil {
		t.Fatalf("first: %+v", r)
	}
	if n := len(f.calls()); n != 1 {
		t.Fatalf("refresh called %d times", n)
	}
}

func TestRefreshIntegrationInvalidGrant(t *testing.T) {
	ctx := context.Background()
	s, _, uid, org, _ := newIntegrationStore(t)
	ref := dueClaude(t, s, org, uid, 10*time.Minute)
	f := &fakeRefresh{err: integrations.ErrInvalidGrant}
	if ok, err := s.RefreshIntegration(ctx, ref, time.Now().Add(time.Hour), f.refresh); ok || !errors.Is(err, integrations.ErrInvalidGrant) {
		t.Fatalf("invalid grant: %v %v", ok, err)
	}
	if got := mustIntegration(t, s, org.ID, ref.ID); got.Status != store.IntegrationExpired || got.LastError != "sign in again" {
		t.Fatalf("after invalid grant %+v", got)
	}
	if res := resolveIntegrations(t, s, vmIn(t, s, org, uid), allowAll); res[integrations.Claude].Token != dummyAccess {
		t.Fatal("old access token no longer resolved")
	}
	if due, err := s.DueOAuthRefreshes(ctx, time.Now().Add(time.Hour)); err != nil || len(due) != 0 {
		t.Fatalf("expired still due: %v %v", due, err)
	}
}

func TestRefreshIntegrationFailureRecorded(t *testing.T) {
	ctx := context.Background()
	s, _, uid, org, _ := newIntegrationStore(t)
	ref := dueClaude(t, s, org, uid, 10*time.Minute)
	f := &fakeRefresh{err: integrations.ErrUnreachable}
	if ok, err := s.RefreshIntegration(ctx, ref, time.Now().Add(time.Hour), f.refresh); ok || !errors.Is(err, integrations.ErrUnreachable) {
		t.Fatalf("unreachable: %v %v", ok, err)
	}
	if got := mustIntegration(t, s, org.ID, ref.ID); got.Status != store.IntegrationOK || got.LastError != "refresh failed" {
		t.Fatalf("after failure %+v", got)
	}
}

func TestRefreshIntegrationExpiresAfterFailures(t *testing.T) {
	ctx := context.Background()
	s, _, uid, org, _ := newIntegrationStore(t)
	ref := dueClaude(t, s, org, uid, -time.Minute)
	f := &fakeRefresh{err: integrations.ErrUnreachable}
	if ok, err := s.RefreshIntegration(ctx, ref, time.Now().Add(time.Hour), f.refresh); ok || !errors.Is(err, integrations.ErrUnreachable) {
		t.Fatalf("unreachable: %v %v", ok, err)
	}
	if got := mustIntegration(t, s, org.ID, ref.ID); got.Status != store.IntegrationExpired || got.LastError != "sign in again" {
		t.Fatalf("after failure past expiry %+v", got)
	}
}

func TestRefreshIntegrationCancelNeverExpires(t *testing.T) {
	s, _, uid, org, _ := newIntegrationStore(t)
	ref := dueClaude(t, s, org, uid, -time.Minute)
	for _, f := range []*fakeRefresh{{err: context.Canceled}, {err: context.DeadlineExceeded}} {
		if ok, err := s.RefreshIntegration(context.Background(), ref, time.Now().Add(time.Hour), f.refresh); ok || !errors.Is(err, f.err) {
			t.Fatalf("%v: %v %v", f.err, ok, err)
		}
	}
	ctx, cancel := context.WithCancel(context.Background())
	f := &fakeRefresh{err: integrations.ErrUnreachable, after: cancel}
	if ok, err := s.RefreshIntegration(ctx, ref, time.Now().Add(time.Hour), f.refresh); ok || !errors.Is(err, integrations.ErrUnreachable) {
		t.Fatalf("cancelled ctx: %v %v", ok, err)
	}
	if got := mustIntegration(t, s, org.ID, ref.ID); got.Status != store.IntegrationOK || got.LastError != "refresh failed" {
		t.Fatalf("after cancel past expiry %+v", got)
	}
}

func TestRefreshIntegrationSurvivesCancel(t *testing.T) {
	s, _, uid, org, _ := newIntegrationStore(t)
	ref := dueClaude(t, s, org, uid, 10*time.Minute)
	ctx, cancel := context.WithCancel(context.Background())
	f := &fakeRefresh{after: cancel}
	if ok, err := s.RefreshIntegration(ctx, ref, time.Now().Add(time.Hour), f.refresh); !ok || err != nil {
		t.Fatalf("refresh %v %v", ok, err)
	}
	if res := resolveIntegrations(t, s, vmIn(t, s, org, uid), allowAll); res[integrations.Claude].Token != "at-new-1" {
		t.Fatal("rotation rolled back after cancel")
	}
}

func TestRefreshIntegrationNotDue(t *testing.T) {
	ctx := context.Background()
	s, _, uid, org, _ := newIntegrationStore(t)
	ref := dueClaude(t, s, org, uid, 2*time.Hour)
	before := time.Now().Add(60 * time.Minute)
	if due, err := s.DueOAuthRefreshes(ctx, before); err != nil || len(due) != 0 {
		t.Fatalf("due %v %v", due, err)
	}
	f := &fakeRefresh{}
	if ok, err := s.RefreshIntegration(ctx, ref, before, f.refresh); ok || err != nil {
		t.Fatalf("not due: %v %v", ok, err)
	}
	if len(f.calls()) != 0 {
		t.Fatal("refresh called for a row not due")
	}
}

const dummyADC = `{"type":"authorized_user","client_id":"cid","client_secret":"csecret","refresh_token":"1//dummyrefresh"}`

func dueGcloud(t *testing.T, s *store.Store, org store.Org, uid uuid.UUID, in time.Duration) store.AccountRef {
	t.Helper()
	exp := time.Now().Add(in)
	v := mustCreateIntegration(t, s, integ(org, uid, integrations.GCloud, integrations.SourceADC),
		store.IntegrationSecret{Token: "ya29.dummyaccess", Refresh: dummyADC, AccessExpiresAt: &exp})
	return store.AccountRef{OrgID: org.ID, ID: v.ID}
}

func TestCreateGcloudIntegration(t *testing.T) {
	ctx := context.Background()
	s, _, uid, org, _ := newIntegrationStore(t)
	exp := time.Now().Add(time.Hour)
	v := ownedBy(integ(org, uid, integrations.GCloud, integrations.SourceADC), uid)
	v.QuotaProject = "my-project-1"
	created := mustCreateIntegration(t, s, v, store.IntegrationSecret{Token: "ya29.dummyaccess", Refresh: dummyADC, AccessExpiresAt: &exp})
	got := mustIntegration(t, s, org.ID, created.ID)
	if got.QuotaProject != "my-project-1" || got.Source != integrations.SourceADC || got.AccessExpiresAt == nil {
		t.Fatalf("got %+v", got)
	}
	res := resolveIntegrations(t, s, vmIn(t, s, org, uid), allowAll)
	if r := res[integrations.GCloud]; r.Token != "ya29.dummyaccess" || !strings.HasPrefix(r.Placeholder, "obsph_") || r.QuotaProject != "my-project-1" {
		t.Fatalf("resolved %v", r)
	}
	if res := resolveIntegrations(t, s, vmIn(t, s, org, login(t, s, "integ-other").User.ID), allowAll); len(res) != 0 {
		t.Fatalf("another member's VM resolved %d", len(res))
	}
	if err := s.SetIntegrationQuotaProject(ctx, got, "other-project", uid); err != nil {
		t.Fatal(err)
	}
	if got := mustIntegration(t, s, org.ID, created.ID); got.QuotaProject != "other-project" {
		t.Fatalf("quota project %q", got.QuotaProject)
	}
	if err := s.SetIntegrationQuotaProject(ctx, got, "Bad Project!", uid); err == nil {
		t.Fatal("invalid quota project accepted")
	}
	v.QuotaProject = "Bad Project!"
	if _, err := s.CreateIntegration(ctx, v, store.IntegrationSecret{Token: "ya29.x", Refresh: dummyADC, AccessExpiresAt: &exp}); err == nil {
		t.Fatal("create with invalid quota project accepted")
	}
	v.QuotaProject = ""
	if _, err := s.CreateIntegration(ctx, v, store.IntegrationSecret{Token: "ya29.x"}); !errors.Is(err, store.ErrIntegrationRefresh) {
		t.Fatalf("adc without refresh: %v", err)
	}
}

func TestRefreshADCIntegration(t *testing.T) {
	ctx := context.Background()
	s, _, uid, org, _ := newIntegrationStore(t)
	ref := dueGcloud(t, s, org, uid, 10*time.Minute)
	dueClaude(t, s, org, uid, 10*time.Minute)
	before := time.Now().Add(time.Hour)
	due, err := s.DueADCRefreshes(ctx, before)
	if err != nil || len(due) != 1 || due[0] != ref {
		t.Fatalf("due %v %v", due, err)
	}
	var got []string
	refresh := func(_ context.Context, adc string) (integrations.OAuthTokens, error) {
		got = append(got, adc)
		return integrations.OAuthTokens{Access: "ya29.new", ExpiresAt: time.Now().Add(time.Hour)}, nil
	}
	if ok, err := s.RefreshADCIntegration(ctx, ref, before, refresh); !ok || err != nil {
		t.Fatalf("refresh %v %v", ok, err)
	}
	if res := resolveIntegrations(t, s, vmIn(t, s, org, uid), allowAll); res[integrations.GCloud].Token != "ya29.new" {
		t.Fatal("resolution after refresh")
	}
	v := mustIntegration(t, s, org.ID, ref.ID)
	if v.Status != store.IntegrationOK || v.LastError != "" || v.AccessExpiresAt == nil || time.Until(*v.AccessExpiresAt) < 50*time.Minute {
		t.Fatalf("after refresh %+v", v)
	}
	if ok, err := s.RefreshADCIntegration(ctx, ref, time.Now().Add(2*time.Hour), refresh); !ok || err != nil {
		t.Fatalf("second refresh %v %v", ok, err)
	}
	if !slices.Equal(got, []string{dummyADC, dummyADC}) {
		t.Fatalf("refresh blob not kept: %d calls", len(got))
	}
}

func TestRefreshADCIntegrationErrors(t *testing.T) {
	ctx := context.Background()
	s, _, uid, org, _ := newIntegrationStore(t)
	before := time.Now().Add(time.Hour)
	ref := dueGcloud(t, s, org, uid, 10*time.Minute)
	f := &fakeRefresh{err: integrations.ErrUnreachable}
	if ok, err := s.RefreshADCIntegration(ctx, ref, before, f.refresh); ok || !errors.Is(err, integrations.ErrUnreachable) {
		t.Fatalf("unreachable: %v %v", ok, err)
	}
	if got := mustIntegration(t, s, org.ID, ref.ID); got.Status != store.IntegrationOK || got.LastError != "refresh failed" {
		t.Fatalf("after failure %+v", got)
	}
	past := time.Now().Add(-time.Minute)
	stale := mustCreateIntegration(t, s, integ(org, uid, integrations.GCloud, integrations.SourceADC),
		store.IntegrationSecret{Token: "ya29.dummyaccess", Refresh: dummyADC, AccessExpiresAt: &past})
	cctx, cancel := context.WithCancel(ctx)
	f = &fakeRefresh{err: integrations.ErrUnreachable, after: cancel}
	if ok, err := s.RefreshADCIntegration(cctx, store.AccountRef{OrgID: org.ID, ID: stale.ID}, before, f.refresh); ok || !errors.Is(err, integrations.ErrUnreachable) {
		t.Fatalf("cancelled: %v %v", ok, err)
	}
	if got := mustIntegration(t, s, org.ID, stale.ID); got.Status != store.IntegrationOK {
		t.Fatalf("cancel expired the row %+v", got)
	}
	f = &fakeRefresh{err: integrations.ErrInvalidGrant}
	if ok, err := s.RefreshADCIntegration(ctx, ref, before, f.refresh); ok || !errors.Is(err, integrations.ErrInvalidGrant) {
		t.Fatalf("invalid grant: %v %v", ok, err)
	}
	if got := mustIntegration(t, s, org.ID, ref.ID); got.Status != store.IntegrationExpired || got.LastError != "sign in again" {
		t.Fatalf("after invalid grant %+v", got)
	}
	if due, err := s.DueADCRefreshes(ctx, before); err != nil || len(due) != 1 || due[0].ID != stale.ID {
		t.Fatalf("expired still due: %v %v", due, err)
	}
}
