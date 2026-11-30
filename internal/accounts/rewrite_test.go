package accounts

import (
	"reflect"
	"testing"

	"github.com/google/uuid"

	"github.com/asterism-dev/observatory/internal/policy"
)

func TestRewriteRule(t *testing.T) {
	org, team, def, ml := uuid.New(), uuid.New(), uuid.New(), uuid.New()
	m := oldModel{accounts: []oldAccount{{ID: def, Org: org, Name: "default"}, {ID: ml, Org: org, Team: &team, Name: "ml"}}}
	for _, c := range []struct {
		in   oldRule
		want policy.Rule
		ok   bool
	}{
		{oldRule{"deny", "org/vms/*", "vm:delete"}, policy.Rule{Effect: policy.Deny, Actions: []string{"compute:vm:delete"}, Resources: []string{"obs:compute:${account}:vm/*"}}, true},
		{oldRule{"deny", "org/team-vms/*", "vm:create"}, policy.Rule{Effect: policy.Deny, Actions: []string{"compute:vm:create"}, Resources: []string{"obs:compute:" + ml.String() + ":vm/*"}}, true},
		{oldRule{"allow", "org/team-env/*", "env:use"}, policy.Rule{Effect: policy.Allow, Actions: []string{"secrets:env:use"}, Resources: []string{"obs:secrets:" + ml.String() + ":env/*"}}, true},
		{oldRule{"allow", "org/team-vms/" + team.String(), "vm:create"}, policy.Rule{Effect: policy.Allow, Actions: []string{"compute:vm:create"}, Resources: []string{"obs:compute:" + ml.String() + ":vm/*"}}, true},
		// Old list was the only right to see items; new list routes filter by read.
		{oldRule{"allow", "org/team-env/" + team.String(), "env:list"}, policy.Rule{Effect: policy.Allow, Actions: []string{"secrets:env:read", "secrets:env:list"}, Resources: []string{"obs:secrets:" + ml.String() + ":env/*"}}, true},
		{oldRule{"allow", "org/integrations", "integration:list"}, policy.Rule{Effect: policy.Allow, Actions: []string{"integrations:integration:read", "integrations:integration:list"}, Resources: []string{"obs:integrations:" + def.String() + ":integration/*"}}, true},
		{oldRule{"allow", "org/images", "image:list"}, policy.Rule{Effect: policy.Allow, Actions: []string{"images:image:read", "images:image:list"}, Resources: []string{"obs:images:" + def.String() + ":image/*"}}, true},
		{oldRule{"allow", "org/settings", "telemetry:token"}, policy.Rule{Effect: policy.Allow, Actions: []string{"telemetry:token:create"}, Resources: []string{"obs:telemetry:" + def.String() + ":token/*"}}, true},
		{oldRule{"allow", "org/members", "member:invite"}, policy.Rule{}, false},
		{oldRule{"allow", "org/user-devices/*", "device:create"}, policy.Rule{}, false},
	} {
		got, ok := rewriteRule(c.in, org, m)
		if ok != c.ok || ok && !reflect.DeepEqual(got, c.want) {
			t.Errorf("rewriteRule(%+v) = %+v, %v", c.in, got, ok)
		}
	}
}
