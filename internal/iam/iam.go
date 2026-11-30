// Package iam holds every user's account-model rights in memory.
package iam

import (
	"context"
	"slices"
	"sync"
	"sync/atomic"

	"github.com/google/uuid"

	"github.com/asterism-dev/observatory/internal/policy"
	"github.com/asterism-dev/observatory/internal/store"
)

type state struct {
	snap     store.IAMSnapshot
	accounts map[uuid.UUID]store.Account
	roles    map[uuid.UUID]store.PolicyRole
	rights   map[uuid.UUID]policy.Rights
}

// Service swaps an immutable snapshot atomically on Reload.
type Service struct {
	load  func(context.Context) (store.IAMSnapshot, error)
	mu    sync.Mutex
	cur   atomic.Pointer[state]
	hooks []func(context.Context)
}

func New(ctx context.Context, load func(context.Context) (store.IAMSnapshot, error)) (*Service, error) {
	s := &Service{load: load}
	if err := s.Reload(ctx); err != nil {
		return nil, err
	}
	return s, nil
}

// Reload rebuilds from a fresh load; on error the old state stays.
func (s *Service) Reload(ctx context.Context) error {
	// The lock spans load and swap so swaps happen in load order.
	s.mu.Lock()
	defer s.mu.Unlock()
	snap, err := s.load(ctx)
	if err != nil {
		return err
	}
	s.cur.Store(build(snap))
	for _, fn := range s.hooks {
		fn(ctx)
	}
	return nil
}

// OnReload adds fn to run after every successful reload, under the reload lock.
func (s *Service) OnReload(fn func(context.Context)) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.hooks = append(s.hooks, fn)
}

func build(snap store.IAMSnapshot) *state {
	st := &state{
		snap:     snap,
		accounts: make(map[uuid.UUID]store.Account, len(snap.Accounts)),
		roles:    make(map[uuid.UUID]store.PolicyRole, len(snap.Roles)),
		rights:   map[uuid.UUID]policy.Rights{},
	}
	for _, a := range snap.Accounts {
		st.accounts[a.ID] = a
	}
	for _, r := range snap.Roles {
		st.roles[r.ID] = r
	}
	rights := func(user uuid.UUID) *policy.Rights {
		r, ok := st.rights[user]
		if !ok {
			r = policy.Rights{UserID: user.String(), UserEmail: snap.Emails[user], Accounts: map[uuid.UUID][]policy.Rule{}}
		}
		st.rights[user] = r
		return &r
	}
	add := func(user, account uuid.UUID, rules []policy.Rule) {
		r := rights(user)
		r.Accounts[account] = append(r.Accounts[account], rules...)
	}
	for _, m := range snap.Members {
		if m.Role != "owner" && m.Role != "admin" {
			continue
		}
		for _, a := range snap.Accounts {
			if a.OrgID == m.OrgID && !a.Platform {
				add(m.UserID, a.ID, policy.BuiltinRole("admin"))
			}
		}
	}
	for _, b := range snap.Bindings {
		if b.RoleID != nil {
			add(b.UserID, b.AccountID, st.flatten(*b.RoleID, map[uuid.UUID]bool{}))
		} else {
			add(b.UserID, b.AccountID, policy.BuiltinRole(b.Builtin))
		}
	}
	shares := append(slices.Clone(snap.Shares), platformImages(snap.Accounts)...)
	for user, r := range st.rights {
		for _, sh := range shares {
			if slices.ContainsFunc(sh.Grantees, func(g uuid.UUID) bool { _, ok := r.Accounts[g]; return ok }) {
				r.Shares = append(r.Shares, sh)
			}
		}
		st.rights[user] = r
	}
	return st
}

// platformImages is the built-in share that lets every account use the platform's images.
func platformImages(accounts []store.Account) []policy.Share {
	sh := policy.Share{Rule: policy.Rule{Effect: policy.Allow, Actions: []string{"images:image:use", "images:image:read", "images:image:list"},
		Resources: []string{"obs:images:${account}:image/*"}}}
	for _, a := range accounts {
		if a.Platform {
			sh.Owner = a.ID
		} else {
			sh.Grantees = append(sh.Grantees, a.ID)
		}
	}
	if sh.Owner == uuid.Nil {
		return nil
	}
	return []policy.Share{sh}
}

func (st *state) flatten(id uuid.UUID, seen map[uuid.UUID]bool) []policy.Rule {
	role, ok := st.roles[id]
	if !ok || seen[id] {
		return nil
	}
	seen[id] = true
	rules := slices.Clone(role.Rules)
	for _, p := range role.Parents {
		if pid, err := uuid.Parse(p); err == nil {
			rules = append(rules, st.flatten(pid, seen)...)
		} else {
			rules = append(rules, policy.BuiltinRole(p)...)
		}
	}
	return rules
}

// Rights returns the user's rights, the empty value for an unknown user; the maps are shared, so callers must not mutate them.
func (s *Service) Rights(user uuid.UUID) policy.Rights {
	st := s.cur.Load()
	if r, ok := st.rights[user]; ok {
		return r
	}
	return policy.Rights{UserID: user.String(), UserEmail: st.snap.Emails[user], Accounts: map[uuid.UUID][]policy.Rule{}}
}

func (s *Service) Member(org, user uuid.UUID) (string, bool) {
	for _, m := range s.cur.Load().snap.Members {
		if m.OrgID == org && m.UserID == user {
			return m.Role, true
		}
	}
	return "", false
}

// Members lists the org's members.
func (s *Service) Members(org uuid.UUID) []uuid.UUID {
	var out []uuid.UUID
	for _, m := range s.cur.Load().snap.Members {
		if m.OrgID == org {
			out = append(out, m.UserID)
		}
	}
	return out
}

func (s *Service) AccountsOf(user uuid.UUID) []store.Account {
	st := s.cur.Load()
	var out []store.Account
	for _, a := range st.snap.Accounts {
		if len(st.rights[user].Accounts[a.ID]) > 0 {
			out = append(out, a)
		}
	}
	return out
}

// AccountByName finds the account of org with that name.
func (s *Service) AccountByName(org uuid.UUID, name string) (store.Account, bool) {
	for _, a := range s.cur.Load().snap.Accounts {
		if !a.Platform && a.OrgID == org && a.Name == name {
			return a, true
		}
	}
	return store.Account{}, false
}

func (s *Service) Account(id uuid.UUID) (store.Account, bool) {
	a, ok := s.cur.Load().accounts[id]
	return a, ok
}

// Role names the user's role in the account: admin wins, then any custom role, then the strongest built-in binding.
func (s *Service) Role(user, account uuid.UUID) string {
	st := s.cur.Load()
	if a := st.accounts[account]; !a.Platform && slices.ContainsFunc(st.snap.Members, func(m store.MemberRole) bool {
		return m.OrgID == a.OrgID && m.UserID == user && (m.Role == "owner" || m.Role == "admin")
	}) {
		return "admin"
	}
	ranks := []string{"", "viewer", "member", "admin"}
	best, custom := "", false
	for _, b := range st.snap.Bindings {
		if b.UserID != user || b.AccountID != account {
			continue
		}
		custom = custom || b.RoleID != nil
		if slices.Index(ranks, b.Builtin) > slices.Index(ranks, best) {
			best = b.Builtin
		}
	}
	if custom && best != "admin" {
		return "custom"
	}
	return best
}

// OrgOf returns the zero uuid for the platform account or an unknown one.
func (s *Service) OrgOf(account uuid.UUID) uuid.UUID { return s.cur.Load().accounts[account].OrgID }

func (s *Service) Can(user, acting uuid.UUID, action string, id policy.ID, ctx policy.Context) policy.Decision {
	return policy.Decide(s.Rights(user), policy.Request{Acting: acting, Action: action, Resource: id, Context: ctx})
}

// CanConnect decides device access to v and whether user's SSH keys boot with v.
func (s *Service) CanConnect(user uuid.UUID, v store.VM) bool {
	// Acting in the VM's own account, Decide allows only on the user's rules there; skipping the rest saves its allocations.
	if len(s.Rights(user).Accounts[v.AccountID]) == 0 {
		return false
	}
	id := policy.NewID("compute", v.AccountID, "vm", v.ID.String())
	return s.Can(user, v.AccountID, "compute:vm:connect", id, policy.ResourceContext(v.Tags, v.CreatedBy)).Allowed
}

// RoleRules returns a custom role's rules including its parents'.
func (s *Service) RoleRules(role uuid.UUID) []policy.Rule {
	return s.cur.Load().flatten(role, map[uuid.UUID]bool{})
}

// RoleAccounts returns the accounts where role takes effect: bound itself or as an ancestor of a bound role.
func (s *Service) RoleAccounts(role uuid.UUID) []uuid.UUID {
	st := s.cur.Load()
	var out []uuid.UUID
	for _, b := range st.snap.Bindings {
		if b.RoleID != nil && !slices.Contains(out, b.AccountID) && st.reaches(*b.RoleID, role, map[uuid.UUID]bool{}) {
			out = append(out, b.AccountID)
		}
	}
	return out
}

// RoleBoundTo reports whether role takes effect for user in any account.
func (s *Service) RoleBoundTo(role, user uuid.UUID) bool {
	st := s.cur.Load()
	return slices.ContainsFunc(st.snap.Bindings, func(b store.AccountBinding) bool {
		return b.UserID == user && b.RoleID != nil && st.reaches(*b.RoleID, role, map[uuid.UUID]bool{})
	})
}

func (st *state) reaches(from, to uuid.UUID, seen map[uuid.UUID]bool) bool {
	if from == to {
		return true
	}
	if seen[from] {
		return false
	}
	seen[from] = true
	for _, p := range st.roles[from].Parents {
		if id, err := uuid.Parse(p); err == nil && st.reaches(id, to, seen) {
			return true
		}
	}
	return false
}
