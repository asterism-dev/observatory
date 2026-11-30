package policy

import (
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
	"time"

	"github.com/google/uuid"
)

type Effect string

const (
	Allow Effect = "allow"
	Deny  Effect = "deny"
)

type Rule struct {
	Effect     Effect      `json:"effect"`
	Actions    []string    `json:"actions"`
	Resources  []string    `json:"resources"`
	Conditions []Condition `json:"conditions,omitempty"`
}

// Share is a rule an owner account attaches to its resources for whole grantee accounts.
type Share struct {
	Owner    uuid.UUID   `json:"owner"`
	Grantees []uuid.UUID `json:"grantees"`
	Rule     Rule        `json:"rule"`
}

// Rights is the caller token's content: flattened binding rules per account plus the shares granting those accounts.
type Rights struct {
	UserID    string               `json:"uid"`
	UserEmail string               `json:"email"`
	Accounts  map[uuid.UUID][]Rule `json:"accounts"`
	Shares    []Share              `json:"shares,omitempty"`
}

type Request struct {
	Acting   uuid.UUID
	Action   string
	Resource ID
	Context  Context
}

// requestKeys describe the request, not the resource; the entry point puts them into every request.
var requestKeys = []string{"obs:CurrentTime", "obs:SourceIp", "obs:SecureTransport"}

type Decision struct {
	Allowed bool
	Reason  string
}

func (r Rule) Validate() error {
	if r.Effect != Allow && r.Effect != Deny {
		return fmt.Errorf("unknown effect %q", r.Effect)
	}
	if len(r.Actions) == 0 || len(r.Resources) == 0 {
		return errors.New("a rule needs actions and resources")
	}
	placeholders := strings.NewReplacer("${obs:UserId}", "v", "${obs:UserEmail}", "v", "${account}", "v")
	for _, p := range r.Resources {
		if parts := strings.Split(placeholders.Replace(p), ":"); len(parts) != 4 || parts[0] != "obs" {
			return fmt.Errorf("invalid resource pattern %q", p)
		}
	}
	for _, c := range r.Conditions {
		if err := c.Validate(); err != nil {
			return err
		}
	}
	return nil
}

// matches reports whether the rule applies; a condition that cannot be evaluated makes a deny apply and an allow not.
func (r Rule) matches(q Request, ctx Context, v Vars) bool {
	if !slices.ContainsFunc(r.Actions, func(p string) bool { return MatchAction(p, q.Action) }) {
		return false
	}
	id := q.Resource.String()
	if !slices.ContainsFunc(r.Resources, func(p string) bool { return MatchResource(SubstitutePattern(p, v), id) }) {
		return false
	}
	deny := r.Effect != Allow
	for _, c := range r.Conditions {
		// The entry point must supply request keys; a deny never lapses because one is missing.
		if deny && c.Op != "Null" && slices.Contains(requestKeys, c.Key) && len(ctx[c.Key]) == 0 {
			continue
		}
		ok, err := c.Eval(ctx, v)
		if err != nil {
			return deny
		}
		if !ok {
			return false
		}
	}
	return true
}

func Decide(r Rights, q Request) Decision {
	if id, err := ParseID(q.Resource.String()); err != nil || id != q.Resource {
		return Decision{Reason: "invalid-resource"}
	}
	// Changing a subscription could route its token elsewhere (vm mode, another account), so set is the owner's too.
	if owners, tagged := q.Context["obs:ResourceTag/obs:owner"]; tagged && (q.Action == "integrations:integration:use" || q.Action == "integrations:integration:set") &&
		strings.HasPrefix(q.Resource.Path, "integration/") && (r.UserID == "" || len(owners) != 1 || owners[0] != r.UserID) {
		return Decision{Reason: "owner-only"}
	}
	a, b := q.Acting, q.Resource.Account
	ctx := maps.Clone(q.Context)
	if ctx == nil {
		ctx = Context{}
	}
	// Identity keys always come from the rights, never from the caller-supplied context.
	ctx["obs:UserId"] = []string{r.UserID}
	ctx["obs:UserEmail"] = []string{r.UserEmail}
	ctx["obs:CallerAccount"] = []string{a.String()}
	ctx["obs:ResourceAccount"] = []string{b.String()}
	if len(ctx["obs:CurrentTime"]) == 0 {
		ctx["obs:CurrentTime"] = []string{time.Now().UTC().Format(time.RFC3339)}
	}

	idVars := Vars{UserID: r.UserID, UserEmail: r.UserEmail, Account: a}
	ownerVars := idVars
	ownerVars.Account = b
	var shares []Rule
	if a != b {
		for _, s := range r.Shares {
			if s.Owner == b && slices.Contains(s.Grantees, a) {
				shares = append(shares, s.Rule)
			}
		}
	}

	identity := r.Accounts[a]
	idAllow, shareAllow := false, false
	for _, rule := range identity {
		if rule.matches(q, ctx, idVars) {
			if rule.Effect != Allow {
				return Decision{Reason: "deny"}
			}
			idAllow = true
		}
	}
	for _, rule := range shares {
		if rule.matches(q, ctx, ownerVars) {
			if rule.Effect != Allow {
				return Decision{Reason: "deny"}
			}
			shareAllow = true
		}
	}
	switch {
	case !idAllow:
		return Decision{Reason: "no-allow"}
	case a == b:
		return Decision{Allowed: true, Reason: "allow"}
	case !shareAllow:
		return Decision{Reason: "no-share"}
	default:
		return Decision{Allowed: true, Reason: "cross-account-allow"}
	}
}

// ResourceContext holds the condition keys of an existing resource.
func ResourceContext(tags map[string]string, createdBy uuid.UUID) Context {
	ctx := Context{"obs:CreatedBy": {createdBy.String()}}
	for k, v := range tags {
		ctx["obs:ResourceTag/"+k] = []string{v}
	}
	return ctx
}
