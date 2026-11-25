package policy

// Services are the services whose resources an account member works with; iam is administration.
var Services = []string{"compute", "secrets", "integrations", "images", "telemetry"}

// Actions lists the concrete account-level actions; Task 6–12 add verbs as their routes appear.
var Actions = []string{
	"compute:vm:read", "compute:vm:list", "compute:vm:create", "compute:vm:delete", "compute:vm:power", "compute:vm:connect",
	"compute:vm:snapshot", "compute:vm:restore", "compute:vm:fork", "compute:vm:disks", "compute:vm:network", "compute:vm:metrics", "compute:vm:tag",
	"compute:disk:read", "compute:disk:list", "compute:disk:create", "compute:disk:update", "compute:disk:delete", "compute:disk:use", "compute:disk:tag",
	"compute:node:read", "compute:node:list", "compute:node:create", "compute:node:update", "compute:node:delete", "compute:node:use", "compute:node:metrics", "compute:node:tag",
	"compute:network:read", "compute:network:list", "compute:network:create", "compute:network:delete", "compute:network:use", "compute:network:tag",
	"secrets:env:read", "secrets:env:list", "secrets:env:set", "secrets:env:delete", "secrets:env:use", "secrets:env:tag",
	"integrations:integration:read", "integrations:integration:list", "integrations:integration:set", "integrations:integration:delete", "integrations:integration:use", "integrations:integration:tag",
	"images:image:read", "images:image:list", "images:image:create", "images:image:use", "images:image:build", "images:image:edit", "images:image:delete", "images:image:default", "images:image:tag",
	"telemetry:dashboard:read", "telemetry:dashboard:list", "telemetry:dashboard:create", "telemetry:dashboard:edit", "telemetry:dashboard:delete", "telemetry:dashboard:tag",
	"telemetry:logs:read", "telemetry:token:create", "telemetry:token:list", "telemetry:token:delete",
	"iam:binding:list", "iam:binding:create", "iam:binding:delete", "iam:share:list", "iam:share:create", "iam:share:update", "iam:share:delete",
}

// Resources in other accounts are reachable only where their owner shares them, so the identity side may name any account.
func anyResource() []string { return []string{"obs:*:*:*"} }

// BuiltinRole returns a fresh copy of a built-in account role's rules, or nil for an unknown key.
func BuiltinRole(key string) []Rule {
	switch key {
	case "viewer":
		return []Rule{{Effect: Allow, Actions: []string{"*:*:read", "*:*:list"}, Resources: anyResource()}}
	case "member":
		// Node management and telemetry tokens stay with admins (user decision); members place VMs on nodes.
		return []Rule{{Effect: Allow, Actions: []string{
			"compute:vm:*", "compute:disk:*", "compute:network:*", "compute:node:read", "compute:node:list", "compute:node:use",
			"secrets:*", "integrations:*", "images:*", "telemetry:dashboard:*", "telemetry:logs:*",
		}, Resources: anyResource()}}
	case "admin":
		return append(BuiltinRole("member"),
			Rule{Effect: Allow, Actions: []string{"compute:node:*", "telemetry:token:*"}, Resources: anyResource()},
			Rule{Effect: Allow, Actions: []string{"iam:*"}, Resources: []string{"obs:iam:${account}:*"}})
	}
	return nil
}
