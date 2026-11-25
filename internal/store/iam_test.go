package store_test

import (
	"context"
	"testing"

	"github.com/google/uuid"

	"github.com/asterism-dev/observatory/internal/db/dbtest"
	"github.com/asterism-dev/observatory/internal/store"
)

func TestIAMSnapshot(t *testing.T) {
	ctx := context.Background()
	pool := dbtest.New(t)
	s := store.New(pool)
	a, b := login(t, s, "a"), login(t, s, "b")
	org, _ := s.CreateOrg(ctx, "A", a.User.ID)
	acc := accountID(t, pool, org.ID, "default")
	var role uuid.UUID
	must := func(_ any, err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	if err := pool.QueryRow(ctx, `INSERT INTO roles (org_id, name, description) VALUES ($1, 'ops', '') RETURNING id`, org.ID).Scan(&role); err != nil {
		t.Fatal(err)
	}
	must(pool.Exec(ctx, `INSERT INTO policy_rules (role_id, position, effect, actions, resources, conditions) VALUES ($1, 0, 'deny', '{compute:vm:delete}', '{"obs:compute:${account}:vm/*"}', '[{"op":"StringEquals","key":"k","values":["v"]}]')`, role))
	must(pool.Exec(ctx, `INSERT INTO role_parents (role_id, parent_builtin) VALUES ($1, 'viewer')`, role))
	must(pool.Exec(ctx, `INSERT INTO account_bindings (account_id, user_id, builtin) VALUES ($1, $2, 'member')`, acc, b.User.ID))
	must(pool.Exec(ctx, `INSERT INTO account_bindings (account_id, user_id, role_id) VALUES ($1, $2, $3)`, acc, a.User.ID, role))
	must(pool.Exec(ctx, `INSERT INTO account_shares (owner_account_id, grantees, effect, actions, resources) VALUES ($1, $2, 'allow', '{compute:vm:read}', '{obs:compute:*:*}')`, acc, []uuid.UUID{acc}))

	snap, err := s.IAMSnapshot(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(snap.Accounts) < 2 || len(snap.Members) < 1 || len(snap.Bindings) != 2 || len(snap.Roles) != 1 || len(snap.Shares) != 1 {
		t.Fatalf("snapshot = %+v", snap)
	}
	r := snap.Roles[0]
	if r.ID != role || r.OrgID != org.ID || r.Name != "ops" || len(r.Parents) != 1 || r.Parents[0] != "viewer" ||
		len(r.Rules) != 1 || r.Rules[0].Conditions[0].Key != "k" {
		t.Fatalf("role = %+v", r)
	}
	if sh := snap.Shares[0]; sh.Owner != acc || sh.Grantees[0] != acc || sh.Rule.Actions[0] != "compute:vm:read" {
		t.Fatalf("share = %+v", sh)
	}
	if snap.Emails[a.User.ID] != "a@x.io" || snap.Emails[b.User.ID] != "b@x.io" {
		t.Fatalf("emails = %v", snap.Emails)
	}
}
