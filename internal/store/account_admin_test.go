package store_test

import (
	"context"
	"testing"

	"github.com/asterism-dev/observatory/internal/integrations"
	"github.com/asterism-dev/observatory/internal/store"
)

// Removing a member drops their bindings and their own subscriptions; everything else they made stays with its account.
func TestRemoveMemberDropsBindings(t *testing.T) {
	ctx := context.Background()
	s, pool, _, org, _ := newIntegrationStore(t)
	member := login(t, s, "integ-member").User.ID
	execSQL(t, pool, `INSERT INTO memberships (org_id, user_id, role) VALUES ($1, $2, 'member')`, org.ID, member)
	def := defaultAccount(t, s, org.ID)
	ml, err := s.CreateAccount(ctx, org.ID, "ml", nil)
	if err != nil {
		t.Fatal(err)
	}
	other := login(t, s, "elsewhere").User.ID
	otherOrg := mustCreateOrg(t, s, "E", other)
	execSQL(t, pool, `INSERT INTO memberships (org_id, user_id, role) VALUES ($1, $2, 'member')`, otherOrg.ID, member)
	execSQL(t, pool, `INSERT INTO account_bindings (account_id, user_id, builtin) VALUES ($1, $3, 'member'), ($2, $3, 'admin'), ($4, $3, 'viewer')`,
		def, ml.ID, member, defaultAccount(t, s, otherOrg.ID))

	env := mustCreateEnv(t, s, store.EnvVar{OrgID: org.ID, AccountID: def, Kind: store.EnvSecret, Name: "KEPT", CreatedBy: member}, "v")
	owned := mustCreateIntegration(t, s, ownedBy(integ(org, member, integrations.Claude, integrations.SourceSetupToken), member), store.IntegrationSecret{Token: dummyAccess})
	ownedML := ownedBy(integ(org, member, integrations.Claude, integrations.SourceSetupToken), member)
	ownedML.AccountID = ml.ID
	ownedML = mustCreateIntegration(t, s, ownedML, store.IntegrationSecret{Token: dummyAccess})
	shared := mustCreateIntegration(t, s, integ(org, member, integrations.GitHub, integrations.SourcePAT), store.IntegrationSecret{Token: dummyGH})
	foreign := mustCreateIntegration(t, s, ownedBy(integ(otherOrg, member, integrations.Claude, integrations.SourceSetupToken), member), store.IntegrationSecret{Token: dummyAccess})

	if err := s.RemoveMember(ctx, org.ID, member); err != nil {
		t.Fatal(err)
	}
	var n int
	if err := pool.QueryRow(ctx, `SELECT count(*) FROM account_bindings WHERE user_id = $1`, member).Scan(&n); err != nil || n != 1 {
		t.Fatalf("bindings left: %d %v", n, err)
	}
	if _, err := s.EnvVar(ctx, def, env.ID); err != nil {
		t.Fatalf("env: %v", err)
	}
	mustIntegration(t, s, org.ID, shared.ID)
	mustIntegration(t, s, otherOrg.ID, foreign.ID)
	for _, v := range []store.Integration{owned, ownedML} {
		if err := pool.QueryRow(ctx, `SELECT count(*) FROM integrations WHERE id = $1`, v.ID).Scan(&n); err != nil || n != 0 {
			t.Fatalf("owned integration kept: %v %v", v.ID, err)
		}
	}
}
