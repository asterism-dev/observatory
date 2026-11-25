package store_test

import (
	"bytes"
	"context"
	"errors"
	"slices"
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/asterism-dev/observatory/internal/db/dbtest"
	"github.com/asterism-dev/observatory/internal/egress"
	"github.com/asterism-dev/observatory/internal/seal"
	"github.com/asterism-dev/observatory/internal/store"
)

func testKey(b byte) seal.Key { return seal.Key(bytes.Repeat([]byte{b}, 32)) }

func newEnvStore(t *testing.T) (*store.Store, store.LoginResult, store.Org, store.Team) {
	t.Helper()
	ctx := context.Background()
	s := store.New(dbtest.New(t)).WithMasterKey(testKey(1))
	u := login(t, s, "env")
	org, err := s.CreateOrg(ctx, "E", u.User.ID)
	if err != nil {
		t.Fatal(err)
	}
	team, err := s.CreateTeam(ctx, org.ID, "core")
	if err != nil {
		t.Fatal(err)
	}
	return s, u, org, team
}

func mustCreateOrg(t *testing.T, s *store.Store, name string, owner uuid.UUID) store.Org {
	t.Helper()
	org, err := s.CreateOrg(context.Background(), name, owner)
	if err != nil {
		t.Fatal(err)
	}
	return org
}

func inDefault(t *testing.T, s *store.Store, v store.EnvVar) store.EnvVar {
	t.Helper()
	if v.AccountID == uuid.Nil {
		v.AccountID = defaultAccount(t, s, v.OrgID)
	}
	return v
}

// mustCreateEnv creates v, in its org's default account when it names none.
func mustCreateEnv(t *testing.T, s *store.Store, v store.EnvVar, value string) store.EnvVar {
	t.Helper()
	got, err := s.CreateEnvVar(context.Background(), inDefault(t, s, v), value)
	if err != nil {
		t.Fatal(err)
	}
	return got
}

func mustEnvVar(t *testing.T, s *store.Store, v store.EnvVar) store.EnvVar {
	t.Helper()
	got, err := s.EnvVar(context.Background(), v.AccountID, v.ID)
	if err != nil {
		t.Fatal(err)
	}
	return got
}

// envVar is a variable in acc, the org's default account when acc is uuid.Nil.
func envVar(org store.Org, user uuid.UUID, kind store.EnvKind, acc uuid.UUID, name string) store.EnvVar {
	return store.EnvVar{OrgID: org.ID, AccountID: acc, Kind: kind, Name: name, CreatedBy: user, UpdatedBy: user}
}

func accountsOf(t *testing.T, s *store.Store, org store.Org, team store.Team) (def, ofTeam uuid.UUID) {
	t.Helper()
	snap, err := s.AccountSnapshot(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	def, ok1 := snap.Default(org.ID)
	ofTeam, ok2 := snap.OfTeam(team.ID)
	if !ok1 || !ok2 {
		t.Fatal("accounts missing")
	}
	return def, ofTeam
}

func TestEnvVarRoundTrip(t *testing.T) {
	ctx := context.Background()
	s, u, org, team := newEnvStore(t)
	uid := u.User.ID
	def, teamAcc := accountsOf(t, s, org, team)
	cases := []store.EnvVar{
		envVar(org, uid, store.EnvPlain, uuid.Nil, "A"),
		envVar(org, uid, store.EnvSecret, def, "B"),
		envVar(org, uid, store.EnvPlain, teamAcc, "C"),
		envVar(org, uid, store.EnvSecret, teamAcc, "D"),
	}
	cases[1].Tags = map[string]string{"team": "infra"}
	for _, c := range cases {
		v, err := s.CreateEnvVar(ctx, inDefault(t, s, c), "val-"+c.Name)
		if err != nil {
			t.Fatal(err)
		}
		got, err := s.EnvValue(ctx, v)
		if err != nil || got != "val-"+c.Name {
			t.Fatalf("%s: %q %v", c.Name, got, err)
		}
		want := c.AccountID
		if want == uuid.Nil {
			want = def
		}
		meta := mustEnvVar(t, s, v)
		if meta.Name != c.Name || meta.Kind != c.Kind || meta.AccountID != want || meta.Scope != store.EnvScopeOrg || meta.OwnerID != nil || len(meta.Tags) != len(c.Tags) {
			t.Fatalf("%s: %+v", c.Name, meta)
		}
	}
	list, err := s.EnvVars(ctx, def)
	if err != nil || len(list) != 2 || list[0].Name != "A" || list[1].Name != "B" || list[1].Tags["team"] != "infra" {
		t.Fatalf("list: %+v %v", list, err)
	}
	if _, err := s.EnvVar(ctx, teamAcc, list[0].ID); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("other account: %v", err)
	}
	if _, err := s.EnvVar(ctx, def, uuid.New()); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("missing: %v", err)
	}
	tagged, err := s.SetEnvTags(ctx, def, list[0].ID, map[string]string{"a": "b"})
	if err != nil || tagged.Tags["a"] != "b" || len(tagged.Tags) != 1 {
		t.Fatalf("tags: %+v %v", tagged, err)
	}
	if _, err := s.SetEnvTags(ctx, teamAcc, list[0].ID, map[string]string{}); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("tags in other account: %v", err)
	}
}

func TestEnvVarDuplicate(t *testing.T) {
	ctx := context.Background()
	s, u, org, team := newEnvStore(t)
	uid := u.User.ID
	_, teamAcc := accountsOf(t, s, org, team)
	if _, err := s.CreateEnvVar(ctx, envVar(org, uid, store.EnvPlain, teamAcc, "X"), "1"); err != nil {
		t.Fatal(err)
	}
	if _, err := s.CreateEnvVar(ctx, envVar(org, uid, store.EnvSecret, teamAcc, "X"), "2"); !errors.Is(err, store.ErrConflict) {
		t.Fatalf("duplicate: %v", err)
	}
	if _, err := s.CreateEnvVar(ctx, inDefault(t, s, envVar(org, uid, store.EnvPlain, uuid.Nil, "X")), "3"); err != nil {
		t.Fatalf("other account: %v", err)
	}
}

func TestEnvVarRowSwap(t *testing.T) {
	ctx := context.Background()
	pool := dbtest.New(t)
	s := store.New(pool).WithMasterKey(testKey(1))
	u := login(t, s, "swap")
	org := mustCreateOrg(t, s, "S", u.User.ID)
	a := mustCreateEnv(t, s, envVar(org, u.User.ID, store.EnvSecret, uuid.Nil, "A"), "a")
	b := mustCreateEnv(t, s, envVar(org, u.User.ID, store.EnvSecret, uuid.Nil, "B"), "b")
	if got, err := s.EnvValue(ctx, b); err != nil || got != "b" {
		t.Fatalf("before swap: %q %v", got, err)
	}
	if _, err := pool.Exec(ctx, `UPDATE env_vars SET nonce = a.nonce, ciphertext = a.ciphertext FROM env_vars a WHERE a.id = $1 AND env_vars.id = $2`, a.ID, b.ID); err != nil {
		t.Fatal(err)
	}
	_, err := s.EnvValue(ctx, b)
	if err == nil || errors.Is(err, store.ErrNotFound) {
		t.Fatalf("want decryption error, got %v", err)
	}
}

func TestEnvVarWrongMasterKey(t *testing.T) {
	ctx := context.Background()
	s, u, org, _ := newEnvStore(t)
	v, err := s.CreateEnvVar(ctx, inDefault(t, s, envVar(org, u.User.ID, store.EnvSecret, uuid.Nil, "A")), "a")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.WithMasterKey(testKey(2)).EnvValue(ctx, v); !errors.Is(err, store.ErrMasterKeyMismatch) {
		t.Fatalf("wrong master key: %v", err)
	}
}

func TestCheckMasterKey(t *testing.T) {
	ctx := context.Background()
	s, u, org, _ := newEnvStore(t)
	if err := s.WithMasterKey(testKey(2)).CheckMasterKey(ctx); err != nil {
		t.Fatalf("no org keys yet: %v", err)
	}
	mustCreateEnv(t, s, envVar(org, u.User.ID, store.EnvSecret, uuid.Nil, "A"), "a")
	if err := s.CheckMasterKey(ctx); err != nil {
		t.Fatalf("same key: %v", err)
	}
	if err := s.WithMasterKey(testKey(2)).CheckMasterKey(ctx); !errors.Is(err, store.ErrMasterKeyMismatch) {
		t.Fatalf("other key: %v", err)
	}
}

func TestEnvVarKindBound(t *testing.T) {
	ctx := context.Background()
	pool := dbtest.New(t)
	s := store.New(pool).WithMasterKey(testKey(1))
	u := login(t, s, "kind")
	org := mustCreateOrg(t, s, "K", u.User.ID)
	v := mustCreateEnv(t, s, envVar(org, u.User.ID, store.EnvSecret, uuid.Nil, "A"), "hidden")
	execSQL(t, pool, "UPDATE env_vars SET kind = 'env' WHERE id = $1", v.ID)
	flipped := mustEnvVar(t, s, v)
	if got, err := s.EnvValue(ctx, flipped); err == nil || errors.Is(err, store.ErrNotFound) {
		t.Fatalf("flipped kind revealed %q, err %v", got, err)
	}
}

func TestEnvVarUpdateKeepsValue(t *testing.T) {
	ctx := context.Background()
	s, u, org, _ := newEnvStore(t)
	v := mustCreateEnv(t, s, envVar(org, u.User.ID, store.EnvPlain, uuid.Nil, "A"), "keep")
	old := v
	v.Name, v.Kind = "B", store.EnvSecret
	if err := s.UpdateEnvVar(ctx, old, v, nil); err != nil {
		t.Fatal(err)
	}
	got := mustEnvVar(t, s, v)
	if got.Name != "B" || got.Kind != store.EnvSecret {
		t.Fatalf("%+v", got)
	}
	if val, err := s.EnvValue(ctx, got); err != nil || val != "keep" {
		t.Fatalf("%q %v", val, err)
	}
	nv := "new"
	if err := s.UpdateEnvVar(ctx, got, got, &nv); err != nil {
		t.Fatal(err)
	}
	if val, err := s.EnvValue(ctx, got); err != nil || val != "new" {
		t.Fatalf("%q %v", val, err)
	}
	other := mustCreateEnv(t, s, envVar(org, u.User.ID, store.EnvPlain, uuid.Nil, "C"), "x")
	renamed := other
	renamed.Name = "B"
	if err := s.UpdateEnvVar(ctx, other, renamed, nil); !errors.Is(err, store.ErrConflict) {
		t.Fatalf("rename onto existing: %v", err)
	}
	missing := store.EnvVar{ID: uuid.New(), OrgID: org.ID, AccountID: got.AccountID, Name: "Z", Kind: store.EnvPlain, UpdatedBy: u.User.ID}
	if err := s.UpdateEnvVar(ctx, missing, missing, nil); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("missing: %v", err)
	}
}

func TestEnvVarStaleWrites(t *testing.T) {
	ctx := context.Background()
	s, u, org, team := newEnvStore(t)
	_, teamAcc := accountsOf(t, s, org, team)
	plain := mustCreateEnv(t, s, envVar(org, u.User.ID, store.EnvPlain, uuid.Nil, "A"), "a")

	// Request 1 turns the var into a secret; request 2 loaded it while still plain and renames it afterwards.
	secret := plain
	secret.Kind = store.EnvSecret
	nv := "sealed"
	if err := s.UpdateEnvVar(ctx, plain, secret, &nv); err != nil {
		t.Fatal(err)
	}
	renamed := plain
	renamed.Name = "B"
	if err := s.UpdateEnvVar(ctx, plain, renamed, nil); !errors.Is(err, store.ErrStale) {
		t.Fatalf("stale kind update: %v", err)
	}
	if got := mustEnvVar(t, s, plain); got.Kind != store.EnvSecret || got.Name != "A" {
		t.Fatalf("stale update changed the var: %+v", got)
	}

	// A request that loaded the variable in another account must not touch it.
	foreign := mustEnvVar(t, s, plain)
	foreign.AccountID = teamAcc
	if err := s.DeleteEnvVar(ctx, foreign); !errors.Is(err, store.ErrStale) {
		t.Fatalf("delete with another account: %v", err)
	}
	if err := s.DeleteEnvVar(ctx, mustEnvVar(t, s, plain)); err != nil {
		t.Fatalf("current delete: %v", err)
	}
}

func TestEnvVarNoKey(t *testing.T) {
	ctx := context.Background()
	s, u, org, _ := newEnvStore(t)
	v := mustCreateEnv(t, s, envVar(org, u.User.ID, store.EnvPlain, uuid.Nil, "A"), "a")
	bare := store.New(dbtest.New(t))
	if _, err := bare.CreateEnvVar(ctx, v, "x"); !errors.Is(err, store.ErrNoMasterKey) {
		t.Fatalf("create: %v", err)
	}
	if _, err := bare.EnvValue(ctx, v); !errors.Is(err, store.ErrNoMasterKey) {
		t.Fatalf("value: %v", err)
	}
}

func TestOrgKeyNotPlain(t *testing.T) {
	ctx := context.Background()
	pool := dbtest.New(t)
	s := store.New(pool).WithMasterKey(testKey(1))
	u := login(t, s, "key")
	org := mustCreateOrg(t, s, "K", u.User.ID)
	for _, n := range []string{"A", "B"} {
		if _, err := s.CreateEnvVar(ctx, inDefault(t, s, envVar(org, u.User.ID, store.EnvSecret, uuid.Nil, n)), "x"); err != nil {
			t.Fatal(err)
		}
	}
	var count int
	var wrapped, nonce []byte
	if err := pool.QueryRow(ctx, "SELECT count(*) FROM org_keys WHERE org_id = $1", org.ID).Scan(&count); err != nil {
		t.Fatal(err)
	}
	if err := pool.QueryRow(ctx, "SELECT wrapped, nonce FROM org_keys WHERE org_id = $1", org.ID).Scan(&wrapped, &nonce); err != nil {
		t.Fatal(err)
	}
	if count != 1 {
		t.Fatalf("rows: %d", count)
	}
	plain, err := seal.Open(testKey(1), nonce, wrapped, org.ID[:])
	if err != nil || len(plain) != 32 || bytes.Equal(plain, wrapped[:32]) {
		t.Fatalf("unwrap: %v", err)
	}
}

func TestResolveVMEnvByAccount(t *testing.T) {
	ctx := context.Background()
	pool := dbtest.New(t)
	s := store.New(pool).WithMasterKey(testKey(1))
	u := login(t, s, "env")
	org := mustCreateOrg(t, s, "E", u.User.ID)
	team, err := s.CreateTeam(ctx, org.ID, "core")
	if err != nil {
		t.Fatal(err)
	}
	def, teamAcc := accountsOf(t, s, org, team)
	uid := u.User.ID
	mustCreateEnv(t, s, envVar(org, uid, store.EnvPlain, def, "ORG"), "o")
	mustCreateEnv(t, s, envVar(org, uid, store.EnvSecret, def, "SHARED"), "default")
	mustCreateEnv(t, s, envVar(org, uid, store.EnvPlain, teamAcc, "TEAM"), "t")
	mustCreateEnv(t, s, envVar(org, uid, store.EnvSecret, teamAcc, "SHARED"), "team")
	other := mustCreateOrg(t, s, "Other", uid)
	mustCreateEnv(t, s, envVar(other, uid, store.EnvPlain, uuid.Nil, "FOREIGN"), "f")
	eq := func(got, want map[string]string) {
		t.Helper()
		if len(got) != len(want) {
			t.Fatalf("got %v want %v", got, want)
		}
		for k, v := range want {
			if got[k] != v {
				t.Fatalf("got %v want %v", got, want)
			}
		}
	}
	someoneElse := login(t, s, "someone").User.ID
	for _, c := range []struct {
		vm   store.VM
		want map[string]string
	}{
		{store.VM{OrgID: org.ID, AccountID: def, CreatedBy: uid}, map[string]string{"ORG": "o", "SHARED": "default"}},
		{store.VM{OrgID: org.ID, AccountID: def, CreatedBy: someoneElse}, map[string]string{"ORG": "o", "SHARED": "default"}},
		{store.VM{OrgID: org.ID, AccountID: teamAcc, CreatedBy: uid}, map[string]string{"TEAM": "t", "SHARED": "team"}},
		{store.VM{OrgID: other.ID, AccountID: def, CreatedBy: uid}, map[string]string{}},
	} {
		env, bound, err := s.ResolveVMEnv(ctx, c.vm)
		if err != nil || bound != nil {
			t.Fatalf("%+v: %v %v", c.vm, bound, err)
		}
		eq(env, c.want)
	}

	empty := mustCreateOrg(t, s, "Empty", uid)
	snap, err := s.AccountSnapshot(ctx)
	if err != nil {
		t.Fatal(err)
	}
	emptyAcc, _ := snap.Default(empty.ID)
	env, _, err := s.ResolveVMEnv(ctx, store.VM{OrgID: empty.ID, AccountID: emptyAcc, CreatedBy: uid})
	if err != nil || len(env) != 0 {
		t.Fatalf("empty: %v %v", env, err)
	}
	var keys int
	if err := pool.QueryRow(ctx, "SELECT count(*) FROM org_keys WHERE org_id = $1", empty.ID).Scan(&keys); err != nil || keys != 0 {
		t.Fatalf("org key created by read: %d %v", keys, err)
	}
}

func boundVar(org store.Org, user uuid.UUID, acc uuid.UUID, name string, hosts ...string) store.EnvVar {
	v := envVar(org, user, store.EnvSecret, acc, name)
	v.Hosts = hosts
	return v
}

func placeholderOf(t *testing.T, pool *pgxpool.Pool, id uuid.UUID) (p string) {
	t.Helper()
	if err := pool.QueryRow(context.Background(), "SELECT coalesce(placeholder, '') FROM env_vars WHERE id = $1", id).Scan(&p); err != nil {
		t.Fatal(err)
	}
	return p
}

func TestEnvHostsRoundTrip(t *testing.T) {
	ctx := context.Background()
	s, u, org, _ := newEnvStore(t)
	hosts := []string{"api.github.com", "github.com"}
	v := mustCreateEnv(t, s, boundVar(org, u.User.ID, uuid.Nil, "GH", hosts...), "0123456789abcdef")
	if got := mustEnvVar(t, s, v); !slices.Equal(got.Hosts, hosts) {
		t.Fatalf("hosts %v", got.Hosts)
	}
	list, err := s.EnvVars(ctx, v.AccountID)
	if err != nil || len(list) != 1 || !slices.Equal(list[0].Hosts, hosts) {
		t.Fatalf("list %v %v", list, err)
	}
}

func TestEnvHostsOnlySecret(t *testing.T) {
	ctx := context.Background()
	pool := dbtest.New(t)
	s := store.New(pool).WithMasterKey(testKey(1))
	u := login(t, s, "env")
	org := mustCreateOrg(t, s, "E", u.User.ID)
	bad := envVar(org, u.User.ID, store.EnvPlain, uuid.Nil, "P")
	bad.Hosts = []string{"a.test"}
	if _, err := s.CreateEnvVar(ctx, inDefault(t, s, bad), "0123456789abcdef"); !errors.Is(err, store.ErrHostsNeedSecret) {
		t.Fatalf("got %v", err)
	}
	mustCreateEnv(t, s, envVar(org, u.User.ID, store.EnvPlain, uuid.Nil, "Q"), "x")
	if _, err := pool.Exec(ctx, "UPDATE env_vars SET hosts = '{a.test}' WHERE kind = 'env'"); err == nil {
		t.Fatal("check did not reject hosts on an env variable")
	}
}

func TestEnvHostsValueTooShort(t *testing.T) {
	ctx := context.Background()
	s, u, org, _ := newEnvStore(t)
	uid := u.User.ID
	if _, err := s.CreateEnvVar(ctx, inDefault(t, s, boundVar(org, uid, uuid.Nil, "A", "a.test")), "12345678901"); !errors.Is(err, store.ErrValueTooShort) {
		t.Fatalf("got %v", err)
	}
	old := mustCreateEnv(t, s, envVar(org, uid, store.EnvSecret, uuid.Nil, "B"), "12345678")
	v := old
	v.Hosts = []string{"a.test"}
	if err := s.UpdateEnvVar(ctx, old, v, nil); !errors.Is(err, store.ErrValueTooShort) {
		t.Fatalf("got %v", err)
	}
	short := "short"
	if err := s.UpdateEnvVar(ctx, old, v, &short); !errors.Is(err, store.ErrValueTooShort) {
		t.Fatalf("got %v", err)
	}
	long := "0123456789abcdef"
	if err := s.UpdateEnvVar(ctx, old, v, &long); err != nil {
		t.Fatal(err)
	}
}

func TestPlaceholderStable(t *testing.T) {
	ctx := context.Background()
	pool := dbtest.New(t)
	s := store.New(pool).WithMasterKey(testKey(1))
	u := login(t, s, "env")
	org := mustCreateOrg(t, s, "E", u.User.ID)
	uid := u.User.ID
	const val = "0123456789abcdef"
	v := mustCreateEnv(t, s, boundVar(org, uid, uuid.Nil, "A", "a.test"), val)
	p1 := placeholderOf(t, pool, v.ID)
	if !strings.HasPrefix(p1, "obsph_") {
		t.Fatalf("placeholder %q", p1)
	}
	same := func(step string) {
		t.Helper()
		if got := placeholderOf(t, pool, v.ID); got != p1 {
			t.Fatalf("%s: placeholder %q, want %q", step, got, p1)
		}
	}
	update := func(mod func(*store.EnvVar), value *string) {
		t.Helper()
		old := mustEnvVar(t, s, v)
		n := old
		mod(&n)
		if err := s.UpdateEnvVar(ctx, old, n, value); err != nil {
			t.Fatal(err)
		}
	}
	nv := val + "2"
	update(func(*store.EnvVar) {}, &nv)
	same("value")
	update(func(n *store.EnvVar) { n.Name = "B" }, nil)
	same("rename")
	update(func(n *store.EnvVar) { n.Hosts = nil }, nil)
	same("unbind")
	if h := mustEnvVar(t, s, v).Hosts; h != nil {
		t.Fatalf("hosts %v", h)
	}
	update(func(n *store.EnvVar) { n.Hosts = []string{"b.test"} }, nil)
	same("rebind")
	w := mustCreateEnv(t, s, boundVar(org, uid, uuid.Nil, "C", "c.test"), val)
	if p2 := placeholderOf(t, pool, w.ID); p2 == p1 || p2 == "" {
		t.Fatalf("second placeholder %q", p2)
	}
}

func TestResolveVMEnvBound(t *testing.T) {
	ctx := context.Background()
	pool := dbtest.New(t)
	s := store.New(pool).WithMasterKey(testKey(1))
	u := login(t, s, "env")
	org := mustCreateOrg(t, s, "E", u.User.ID)
	uid := u.User.ID
	const val = "0123456789abcdef"
	hosts := []string{"api.github.com", "github.com"}
	gh := mustCreateEnv(t, s, boundVar(org, uid, uuid.Nil, "GH_TOKEN", hosts...), val)
	mustCreateEnv(t, s, boundVar(org, uid, uuid.Nil, "MINE", "m.test"), val+"m")
	mustCreateEnv(t, s, envVar(org, uid, store.EnvSecret, uuid.Nil, "PLAIN"), "p")
	p1 := placeholderOf(t, pool, gh.ID)

	env, bound, err := s.ResolveVMEnv(ctx, store.VM{OrgID: org.ID, AccountID: gh.AccountID, CreatedBy: uid})
	if err != nil {
		t.Fatal(err)
	}
	if len(env) != 3 || env["GH_TOKEN"] != p1 || env["PLAIN"] != "p" {
		t.Fatalf("env %v", env)
	}
	if len(bound) != 2 || bound[0].ID != gh.ID.String() || bound[0].Name != "GH_TOKEN" || bound[0].Placeholder != p1 ||
		bound[0].Value != val || !slices.Equal(bound[0].Hosts, hosts) || bound[0].Headers != nil || bound[1].Name != "MINE" {
		t.Fatalf("bound %+v", bound)
	}
	for k, v := range env {
		if strings.Contains(v, val) {
			t.Fatalf("env leaked the bound value in %s", k)
		}
	}
}

func TestEnvHostsNormalized(t *testing.T) {
	ctx := context.Background()
	s, u, org, _ := newEnvStore(t)
	v := mustCreateEnv(t, s, boundVar(org, u.User.ID, uuid.Nil, "A", " B.test", "a.test", "A.test"), "0123456789abcdef")
	if got := mustEnvVar(t, s, v); !slices.Equal(got.Hosts, []string{"a.test", "b.test"}) {
		t.Fatalf("hosts %v", got.Hosts)
	}
	if _, err := s.CreateEnvVar(ctx, inDefault(t, s, boundVar(org, u.User.ID, uuid.Nil, "B", "*.test")), "0123456789abcdef"); !errors.Is(err, egress.ErrInvalidHost) {
		t.Fatalf("got %v", err)
	}
}
