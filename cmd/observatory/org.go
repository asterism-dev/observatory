package main

import (
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net/http"
	"os"
	"slices"
	"strconv"
	"strings"
	"time"
)

type memberJSON struct {
	ID       string    `json:"id"`
	Email    string    `json:"email"`
	Name     string    `json:"name"`
	Role     string    `json:"role"`
	JoinedAt time.Time `json:"joinedAt"`
}

type ruleJSON struct {
	Effect     string            `json:"effect"`
	Actions    []string          `json:"actions"`
	Resources  []string          `json:"resources"`
	Conditions []json.RawMessage `json:"conditions,omitempty"`
}

type roleJSON struct {
	ID          string     `json:"id"`
	Key         string     `json:"key"`
	Name        string     `json:"name"`
	Description string     `json:"description"`
	Builtin     bool       `json:"builtin"`
	Rules       []ruleJSON `json:"rules"`
	Parents     []string   `json:"parents"`
}

func (r roleJSON) ref() ref {
	if r.Builtin {
		return ref{r.Key, r.Name}
	}
	return ref{r.ID, r.Name}
}

type limitsJSON struct {
	VCPU           *int `json:"vcpu"`
	RAMMB          *int `json:"ramMb"`
	DiskGB         *int `json:"diskGb"`
	VMCount        *int `json:"vmCount"`
	SnapshotCount  *int `json:"snapshotCount"`
	ImageStorageGB *int `json:"imageStorageGb"`
}

func orgCommands() []command {
	return []command{
		{"member list", "", "list org members", cmdMemberList},
		{"member role", "<member> owner|admin|member", "change a member's org role", cmdMemberRole},
		{"member remove", "<member>", "remove a member from the org", cmdMemberRemove},
		{"invite list", "", "list open invites", cmdInviteList},
		{"invite create", "[--role member] [--bind ACCOUNT=ROLE]...", "create an invite link, optionally with account roles", cmdInviteCreate},
		{"invite revoke", "<id>", "revoke an invite", cmdInviteRevoke},
		{"invite accept", "[--from-file F|-]", "join an org with an invite (token or URL from stdin or --from-file)", cmdInviteAccept},
		{"role list", "", "list roles", cmdRoleList},
		{"role show", "<role>", "show a role's rules", cmdRoleShow},
		{"role catalog", "", "list the actions a rule can name", cmdRoleCatalog},
		{"role create", "--file F", "create a custom role from a JSON file", cmdRoleCreate},
		{"role update", "<role> --file F", "replace a custom role from a JSON file", cmdRoleUpdate},
		{"role delete", "<role>", "delete a custom role", cmdRoleDelete},
		{"binding list", "", "list who holds which role in the account", cmdBindingList},
		{"binding add", "--user MEMBER --role viewer|member|admin|<custom>", "give a member a role in the account", cmdBindingAdd},
		{"binding delete", "<id>", "delete a role binding", cmdBindingDelete},
		{"share list", "", "list what the account shares with other accounts", cmdShareList},
		{"share add", "--grantee ACCOUNT... --rule-file F", "share resources of the account by a rule from a JSON file", cmdShareAdd},
		{"share delete", "<id>", "delete a share", cmdShareDelete},
		{"limit show", "", "show the org's and its accounts' resource limits", cmdLimitShow},
		{"limit set", "[--account A] [flags]", "set the resource limits of an account (or of the org: platform admins)", cmdLimitSet},
		{"session list", "", "list your sessions", cmdSessionList},
		{"session revoke", "<id>", "revoke a session", cmdSessionRevoke},
	}
}

// getList GETs at(rest), where at is c.orgPath or c.accountPath, and decodes a JSON array.
func getList[T any](c *cli, at func(string) (string, error), rest string) ([]T, json.RawMessage, error) {
	path, err := at(rest)
	if err != nil {
		return nil, nil, err
	}
	var raw json.RawMessage
	if err := c.call(http.MethodGet, path, nil, &raw); err != nil {
		return nil, nil, err
	}
	var l []T
	if err := json.Unmarshal(raw, &l); err != nil {
		return nil, nil, err
	}
	return l, raw, nil
}

func findBy[T any](kind, key string, l []T, r func(T) ref) (T, error) {
	refs := make([]ref, len(l))
	for i, it := range l {
		refs[i] = r(it)
	}
	got, err := pick(kind, key, refs)
	if err != nil {
		var zero T
		return zero, err
	}
	return l[slices.IndexFunc(refs, func(x ref) bool { return x.ID == got.ID })], nil
}

func (c *cli) members() ([]memberJSON, error) {
	if c.memberCache == nil {
		l, _, err := getList[memberJSON](c, c.orgPath, "/members")
		if err != nil {
			return nil, err
		}
		c.memberCache = l
	}
	return c.memberCache, nil
}

func (c *cli) findMember(key string) (memberJSON, error) {
	l, err := c.members()
	if err != nil {
		return memberJSON{}, err
	}
	for _, m := range l {
		if m.ID == key {
			return m, nil
		}
	}
	for _, m := range l {
		if strings.EqualFold(m.Email, key) {
			return m, nil
		}
	}
	return findBy("member", key, l, func(m memberJSON) ref { return ref{m.ID, m.Name} })
}

// refName prefers the name the API sent over a lookup.
func (c *cli) refName(r ref) string {
	if r.Name != "" {
		return r.Name
	}
	return c.userName(r.ID)
}

// userName names a user by ID for output, falling back to the ID when they are no member of the org.
func (c *cli) userName(id string) string {
	if id == "" {
		return "–"
	}
	if me, err := c.cachedMe(); err == nil && me.User.ID == id {
		return me.User.Name
	}
	l, err := c.members()
	if err != nil {
		return id
	}
	if i := slices.IndexFunc(l, func(m memberJSON) bool { return m.ID == id }); i >= 0 {
		return l[i].Name
	}
	return id
}

func (c *cli) orgAccounts() ([]ref, json.RawMessage, error) {
	return getList[ref](c, c.orgPath, "/accounts")
}

func (c *cli) findOrgAccount(key string) (ref, error) {
	l, _, err := c.orgAccounts()
	if err != nil {
		return ref{}, err
	}
	return pick("account", key, l)
}

func (c *cli) roles() ([]roleJSON, error) {
	l, _, err := getList[roleJSON](c, c.orgPath, "/roles")
	return l, err
}

func (c *cli) findRole(key string) (roleJSON, error) {
	l, err := c.roles()
	if err != nil {
		return roleJSON{}, err
	}
	return findBy("role", key, l, roleJSON.ref)
}

func (c *cli) customRole(key string) (roleJSON, error) {
	r, err := c.findRole(key)
	if err == nil && r.Builtin {
		return r, usagef("role %s is built in", r.Name)
	}
	return r, err
}

var builtinRoles = []string{"viewer", "member", "admin"}

// accountRole is the JSON a binding takes for a built-in role name or a custom role.
type accountRole struct {
	Builtin string  `json:"builtin,omitempty"`
	RoleID  *string `json:"roleId,omitempty"`
}

func (c *cli) resolveAccountRole(key string) (accountRole, error) {
	if slices.Contains(builtinRoles, key) {
		return accountRole{Builtin: key}, nil
	}
	r, err := c.customRole(key)
	if err != nil {
		return accountRole{}, err
	}
	return accountRole{RoleID: &r.ID}, nil
}

func roleName(r accountRole, roles []roleJSON) string {
	if r.RoleID == nil {
		return r.Builtin
	}
	if i := slices.IndexFunc(roles, func(x roleJSON) bool { return x.ID == *r.RoleID }); i >= 0 {
		return roles[i].Name
	}
	return *r.RoleID
}

func day(t time.Time) string { return t.Format("2006-01-02") }

func (c *cli) simpleCall(method, rest string, body any) error {
	path, err := c.orgPath(rest)
	if err != nil {
		return err
	}
	return c.call(method, path, body, nil)
}

func (c *cli) accountCall(method, rest string, body any) error {
	path, err := c.accountPath(rest)
	if err != nil {
		return err
	}
	return c.call(method, path, body, nil)
}

func cmdMemberList(c *cli, args []string) error {
	if _, err := c.parse(c.flags("member list"), args, 0, 0); err != nil {
		return err
	}
	l, raw, err := getList[memberJSON](c, c.orgPath, "/members")
	if err != nil {
		return err
	}
	rows := make([][]string, len(l))
	for i, m := range l {
		rows[i] = []string{m.Name, m.Email, m.Role, day(m.JoinedAt)}
	}
	return c.emit(raw, []string{"name", "email", "role", "joined"}, rows)
}

func validOrgRole(role string) error {
	if !slices.Contains([]string{"owner", "admin", "member"}, role) {
		return usagef("unknown role %q: use owner, admin or member", role)
	}
	return nil
}

func cmdMemberRole(c *cli, args []string) error {
	pos, err := c.parse(c.flags("member role"), args, 2, 2)
	if err != nil {
		return err
	}
	if err := validOrgRole(pos[1]); err != nil {
		return err
	}
	m, err := c.findMember(pos[0])
	if err != nil {
		return err
	}
	if err := c.simpleCall(http.MethodPatch, "/members/"+m.ID, map[string]string{"role": pos[1]}); err != nil {
		return err
	}
	return c.done(nil, "%s is now %s.", m.Name, pos[1])
}

func cmdMemberRemove(c *cli, args []string) error {
	pos, err := c.parse(c.flags("member remove"), args, 1, 1)
	if err != nil {
		return err
	}
	m, err := c.findMember(pos[0])
	if err != nil {
		return err
	}
	if err := c.confirm(fmt.Sprintf("Remove %s from the org?", m.Name)); err != nil {
		return err
	}
	if err := c.simpleCall(http.MethodDelete, "/members/"+m.ID, nil); err != nil {
		return err
	}
	return c.done(nil, "%s removed from the org.", m.Name)
}

func cmdInviteList(c *cli, args []string) error {
	if _, err := c.parse(c.flags("invite list"), args, 0, 0); err != nil {
		return err
	}
	type invite struct {
		ID       string `json:"id"`
		Role     string `json:"role"`
		Bindings []struct {
			Account string `json:"account"`
			accountRole
		} `json:"bindings"`
		CreatedAt time.Time `json:"createdAt"`
		ExpiresAt time.Time `json:"expiresAt"`
	}
	l, raw, err := getList[invite](c, c.orgPath, "/invites")
	if err != nil {
		return err
	}
	var accounts []ref
	var roles []roleJSON
	if !c.g.json && slices.ContainsFunc(l, func(v invite) bool { return len(v.Bindings) > 0 }) {
		if accounts, _, err = c.orgAccounts(); err != nil {
			return err
		}
		if roles, err = c.roles(); err != nil {
			return err
		}
	}
	rows := make([][]string, len(l))
	for i, v := range l {
		binds := make([]string, len(v.Bindings))
		for j, b := range v.Bindings {
			binds[j] = refName(accounts, b.Account) + "=" + roleName(b.accountRole, roles)
		}
		rows[i] = []string{v.ID, v.Role, orDash(strings.Join(binds, ", ")), day(v.CreatedAt), day(v.ExpiresAt)}
	}
	return c.emit(raw, []string{"id", "role", "accounts", "created", "expires"}, rows)
}

func refName(l []ref, id string) string {
	if i := slices.IndexFunc(l, func(r ref) bool { return r.ID == id }); i >= 0 {
		return l[i].Name
	}
	return id
}

func cmdInviteCreate(c *cli, args []string) error {
	fs := c.flags("invite create")
	role := fs.String("role", "member", "org role: owner|admin|member")
	var binds stringList
	fs.Var(&binds, "bind", "give the invitee `ACCOUNT=ROLE` (viewer|member|admin|<custom>) on joining (repeatable)")
	if _, err := c.parse(fs, args, 0, 0); err != nil {
		return err
	}
	if err := validOrgRole(*role); err != nil {
		return err
	}
	type binding struct {
		Account string `json:"account"`
		accountRole
	}
	bindings := []binding{}
	for _, b := range binds {
		acc, r, ok := strings.Cut(b, "=")
		if !ok || acc == "" || r == "" {
			return usagef("--bind %q: use ACCOUNT=ROLE", b)
		}
		a, err := c.findOrgAccount(acc)
		if err != nil {
			return err
		}
		ar, err := c.resolveAccountRole(r)
		if err != nil {
			return err
		}
		bindings = append(bindings, binding{a.ID, ar})
	}
	path, err := c.orgPath("/invites")
	if err != nil {
		return err
	}
	var raw json.RawMessage
	if err := c.call(http.MethodPost, path, struct {
		Role     string    `json:"role"`
		Bindings []binding `json:"bindings"`
	}{*role, bindings}, &raw); err != nil {
		return err
	}
	var res struct{ URL string }
	if err := json.Unmarshal(raw, &res); err != nil {
		return err
	}
	return c.done(raw, "%s", res.URL)
}

func cmdInviteRevoke(c *cli, args []string) error {
	pos, err := c.parse(c.flags("invite revoke"), args, 1, 1)
	if err != nil {
		return err
	}
	if err := c.confirm(fmt.Sprintf("Revoke invite %s?", pos[0])); err != nil {
		return err
	}
	if err := c.simpleCall(http.MethodDelete, "/invites/"+pos[0], nil); err != nil {
		return err
	}
	return c.done(nil, "Invite %s revoked.", pos[0])
}

func cmdInviteAccept(c *cli, args []string) error {
	fs := c.flags("invite accept")
	file := fs.String("from-file", "", "read the token or URL from `F` (- for stdin)")
	pos, err := c.parse(fs, args, 0, -1)
	if err != nil {
		return err
	}
	if len(pos) > 0 {
		return usagef("the invite token is not taken as an argument: pipe it on stdin or use --from-file")
	}
	token, err := c.secret("Invite token or URL: ", *file)
	if err != nil {
		return err
	}
	token = strings.TrimRight(token, "/")
	token = token[strings.LastIndex(token, "/")+1:]
	var raw json.RawMessage
	if err := c.call(http.MethodPost, "/api/invites/accept", map[string]string{"token": token}, &raw); err != nil {
		return err
	}
	var res struct {
		OrgID string `json:"orgId"`
	}
	if err := json.Unmarshal(raw, &res); err != nil {
		return err
	}
	name := res.OrgID
	if me, err := c.me(nil); err == nil {
		if i := slices.IndexFunc(me.Orgs, func(o orgJSON) bool { return o.ID == res.OrgID }); i >= 0 {
			name = me.Orgs[i].Name
		}
	}
	return c.done(raw, "Joined %s.", name)
}

func cmdRoleList(c *cli, args []string) error {
	if _, err := c.parse(c.flags("role list"), args, 0, 0); err != nil {
		return err
	}
	l, raw, err := getList[roleJSON](c, c.orgPath, "/roles")
	if err != nil {
		return err
	}
	rows := make([][]string, len(l))
	for i, r := range l {
		kind := "custom"
		if r.Builtin {
			kind = "built-in"
		}
		rows[i] = []string{r.Name, r.ref().ID, kind, fmt.Sprint(len(r.Rules))}
	}
	return c.emit(raw, []string{"name", "id", "kind", "rules"}, rows)
}

func cmdRoleShow(c *cli, args []string) error {
	pos, err := c.parse(c.flags("role show"), args, 1, 1)
	if err != nil {
		return err
	}
	r, err := c.findRole(pos[0])
	if err != nil {
		return err
	}
	if c.g.json {
		b, err := json.Marshal(r)
		if err != nil {
			return err
		}
		return c.printJSON(b)
	}
	pairs := [][2]string{{"name", r.Name}, {"id", r.ref().ID}}
	if r.Description != "" {
		pairs = append(pairs, [2]string{"description", r.Description})
	}
	if len(r.Parents) > 0 {
		pairs = append(pairs, [2]string{"parents", strings.Join(r.Parents, ", ")})
	}
	if err := c.emitKV(nil, pairs); err != nil {
		return err
	}
	fmt.Fprintln(c.stdout)
	return c.emit(nil, []string{"effect", "actions", "resources", "conditions"}, ruleRows(r.Rules))
}

func ruleRows(rules []ruleJSON) [][]string {
	rows := make([][]string, len(rules))
	for i, x := range rules {
		rows[i] = []string{x.Effect, strings.Join(x.Actions, ", "), strings.Join(x.Resources, ", "), orDash(conditionCount(x))}
	}
	return rows
}

func conditionCount(r ruleJSON) string {
	if len(r.Conditions) == 0 {
		return ""
	}
	return strconv.Itoa(len(r.Conditions))
}

func cmdRoleCatalog(c *cli, args []string) error {
	if _, err := c.parse(c.flags("role catalog"), args, 0, 0); err != nil {
		return err
	}
	l, raw, err := getList[string](c, c.orgPath, "/actions")
	if err != nil {
		return err
	}
	rows := make([][]string, len(l))
	for i, a := range l {
		rows[i] = []string{a}
	}
	return c.emit(raw, []string{"action"}, rows)
}

func (c *cli) jsonFile(file string) (json.RawMessage, error) {
	var b []byte
	var err error
	if file == "-" {
		b, err = io.ReadAll(c.stdin)
	} else {
		b, err = os.ReadFile(file)
	}
	if err != nil {
		return nil, usagef("cannot read %s", file)
	}
	if !json.Valid(b) {
		return nil, usagef("%s is not valid JSON", file)
	}
	return b, nil
}

func cmdRoleCreate(c *cli, args []string) error {
	fs := c.flags("role create")
	file := fs.String("file", "", "role JSON `file` (- for stdin)")
	if _, err := c.parse(fs, args, 0, 0); err != nil {
		return err
	}
	if *file == "" {
		return usagef("--file is required")
	}
	body, err := c.jsonFile(*file)
	if err != nil {
		return err
	}
	path, err := c.orgPath("/roles")
	if err != nil {
		return err
	}
	var raw json.RawMessage
	if err := c.call(http.MethodPost, path, body, &raw); err != nil {
		return err
	}
	var r roleJSON
	if err := json.Unmarshal(raw, &r); err != nil {
		return err
	}
	return c.done(raw, "Role %s created.", r.Name)
}

func cmdRoleUpdate(c *cli, args []string) error {
	fs := c.flags("role update")
	file := fs.String("file", "", "role JSON `file` (- for stdin)")
	pos, err := c.parse(fs, args, 1, 1)
	if err != nil {
		return err
	}
	if *file == "" {
		return usagef("--file is required")
	}
	body, err := c.jsonFile(*file)
	if err != nil {
		return err
	}
	r, err := c.customRole(pos[0])
	if err != nil {
		return err
	}
	if err := c.simpleCall(http.MethodPut, "/roles/"+r.ID, body); err != nil {
		return err
	}
	return c.done(nil, "Role %s updated.", r.Name)
}

func cmdRoleDelete(c *cli, args []string) error {
	pos, err := c.parse(c.flags("role delete"), args, 1, 1)
	if err != nil {
		return err
	}
	r, err := c.customRole(pos[0])
	if err != nil {
		return err
	}
	if err := c.confirm(fmt.Sprintf("Delete role %s?", r.Name)); err != nil {
		return err
	}
	if err := c.simpleCall(http.MethodDelete, "/roles/"+r.ID, nil); err != nil {
		return err
	}
	return c.done(nil, "Role %s deleted.", r.Name)
}

func cmdBindingList(c *cli, args []string) error {
	if _, err := c.parse(c.flags("binding list"), args, 0, 0); err != nil {
		return err
	}
	type binding struct {
		ID     string `json:"id"`
		UserID string `json:"userId"`
		accountRole
		CreatedAt time.Time `json:"createdAt"`
	}
	l, raw, err := getList[binding](c, c.accountPath, "/bindings")
	if err != nil {
		return err
	}
	var roles []roleJSON
	if !c.g.json && slices.ContainsFunc(l, func(b binding) bool { return b.RoleID != nil }) {
		if roles, err = c.roles(); err != nil {
			return err
		}
	}
	rows := make([][]string, len(l))
	for i, b := range l {
		rows[i] = []string{b.ID, c.userName(b.UserID), roleName(b.accountRole, roles), day(b.CreatedAt)}
	}
	return c.emit(raw, []string{"id", "user", "role", "created"}, rows)
}

func cmdBindingAdd(c *cli, args []string) error {
	fs := c.flags("binding add")
	user := fs.String("user", "", "org member `NAME|EMAIL|ID`")
	role := fs.String("role", "", "built-in role viewer|member|admin or a custom `ROLE`")
	if _, err := c.parse(fs, args, 0, 0); err != nil {
		return err
	}
	if *user == "" || *role == "" {
		return usagef("--user and --role are required")
	}
	m, err := c.findMember(*user)
	if err != nil {
		return err
	}
	ar, err := c.resolveAccountRole(*role)
	if err != nil {
		return err
	}
	a, err := c.currentAccount()
	if err != nil {
		return err
	}
	path, err := c.accountPath("/bindings")
	if err != nil {
		return err
	}
	var raw json.RawMessage
	if err := c.call(http.MethodPost, path, struct {
		UserID string `json:"userId"`
		accountRole
	}{m.ID, ar}, &raw); err != nil {
		return err
	}
	return c.done(raw, "%s is now %s in account %s.", m.Name, *role, a.Name)
}

func cmdBindingDelete(c *cli, args []string) error {
	pos, err := c.parse(c.flags("binding delete"), args, 1, 1)
	if err != nil {
		return err
	}
	if err := c.confirm(fmt.Sprintf("Delete binding %s?", pos[0])); err != nil {
		return err
	}
	if err := c.accountCall(http.MethodDelete, "/bindings/"+pos[0], nil); err != nil {
		return err
	}
	return c.done(nil, "Binding %s deleted.", pos[0])
}

func cmdShareList(c *cli, args []string) error {
	if _, err := c.parse(c.flags("share list"), args, 0, 0); err != nil {
		return err
	}
	type share struct {
		ID        string    `json:"id"`
		Grantees  []string  `json:"grantees"`
		Rule      ruleJSON  `json:"rule"`
		CreatedAt time.Time `json:"createdAt"`
	}
	l, raw, err := getList[share](c, c.accountPath, "/shares")
	if err != nil {
		return err
	}
	var accounts []ref
	if !c.g.json && len(l) > 0 {
		if accounts, _, err = c.orgAccounts(); err != nil {
			return err
		}
	}
	rows := make([][]string, len(l))
	for i, s := range l {
		names := make([]string, len(s.Grantees))
		for j, g := range s.Grantees {
			names[j] = refName(accounts, g)
		}
		r := ruleRows([]ruleJSON{s.Rule})[0]
		rows[i] = append([]string{s.ID, strings.Join(names, ", ")}, r...)
	}
	return c.emit(raw, []string{"id", "grantees", "effect", "actions", "resources", "conditions"}, rows)
}

func cmdShareAdd(c *cli, args []string) error {
	fs := c.flags("share add")
	var grantees stringList
	fs.Var(&grantees, "grantee", "`ACCOUNT` of the org to share with (repeatable)")
	file := fs.String("rule-file", "", "rule JSON `file` (- for stdin)")
	if _, err := c.parse(fs, args, 0, 0); err != nil {
		return err
	}
	if len(grantees) == 0 {
		return usagef("pass at least one --grantee")
	}
	if *file == "" {
		return usagef("--rule-file is required")
	}
	rule, err := c.jsonFile(*file)
	if err != nil {
		return err
	}
	ids := make([]string, len(grantees))
	for i, g := range grantees {
		a, err := c.findOrgAccount(g)
		if err != nil {
			return err
		}
		ids[i] = a.ID
	}
	path, err := c.accountPath("/shares")
	if err != nil {
		return err
	}
	var raw json.RawMessage
	if err := c.call(http.MethodPost, path, struct {
		Grantees []string        `json:"grantees"`
		Rule     json.RawMessage `json:"rule"`
	}{ids, rule}, &raw); err != nil {
		return err
	}
	var res struct{ ID string }
	if err := json.Unmarshal(raw, &res); err != nil {
		return err
	}
	return c.done(raw, "Share %s created.", res.ID)
}

func cmdShareDelete(c *cli, args []string) error {
	pos, err := c.parse(c.flags("share delete"), args, 1, 1)
	if err != nil {
		return err
	}
	if err := c.confirm(fmt.Sprintf("Delete share %s?", pos[0])); err != nil {
		return err
	}
	if err := c.accountCall(http.MethodDelete, "/shares/"+pos[0], nil); err != nil {
		return err
	}
	return c.done(nil, "Share %s deleted.", pos[0])
}

func limitCell(v *int, f func(int) string) string {
	if v == nil {
		return "none"
	}
	return f(*v)
}

func limitRow(scope string, l limitsJSON) []string {
	num := func(n int) string { return strconv.Itoa(n) }
	return []string{scope, limitCell(l.VCPU, num), limitCell(l.RAMMB, gb), limitCell(l.DiskGB, func(n int) string { return gb(n * 1024) }),
		limitCell(l.VMCount, num), limitCell(l.SnapshotCount, num), limitCell(l.ImageStorageGB, func(n int) string { return gb(n * 1024) })}
}

type orgLimits struct {
	Org      limitsJSON            `json:"org"`
	Accounts map[string]limitsJSON `json:"accounts"`
}

func (c *cli) orgLimits() (orgLimits, json.RawMessage, error) {
	var ol orgLimits
	path, err := c.orgPath("/limits")
	if err != nil {
		return ol, nil, err
	}
	var raw json.RawMessage
	if err := c.call(http.MethodGet, path, nil, &raw); err != nil {
		return ol, nil, err
	}
	if err := json.Unmarshal(raw, &ol); err != nil {
		return ol, nil, err
	}
	return ol, raw, nil
}

func cmdLimitShow(c *cli, args []string) error {
	if _, err := c.parse(c.flags("limit show"), args, 0, 0); err != nil {
		return err
	}
	ol, raw, err := c.orgLimits()
	if err != nil {
		return err
	}
	rows := [][]string{limitRow("org", ol.Org)}
	if !c.g.json && len(ol.Accounts) > 0 {
		accounts, _, err := c.orgAccounts()
		if err != nil {
			return err
		}
		for _, a := range accounts {
			if l, ok := ol.Accounts[a.ID]; ok {
				rows = append(rows, limitRow("account "+a.Name, l))
			}
		}
	}
	return c.emit(raw, []string{"scope", "vcpu", "ram", "disk", "vms", "snapshots", "images"}, rows)
}

func parseLimit(name, v string) (*int, error) {
	if v == "none" {
		return nil, nil
	}
	n, err := strconv.Atoi(v)
	if err != nil || n < 0 {
		return nil, usagef("--%s must be a non-negative number or none", name)
	}
	return &n, nil
}

// cmdLimitSet sets the limits of --account (resolved like every --account), or the org's without it.
func cmdLimitSet(c *cli, args []string) error {
	fs := c.flags("limit set")
	vals := map[string]*string{}
	for _, f := range [][2]string{{"vcpu", "vCPUs"}, {"ram", "RAM in MB"}, {"disk", "disk in GB"}, {"vms", "VM count"}, {"snapshots", "snapshot count"}, {"images", "image storage in GB"}} {
		vals[f[0]] = fs.String(f[0], "", f[1]+" or none")
	}
	if _, err := c.parse(fs, args, 0, 0); err != nil {
		return err
	}
	parsed := map[string]*int{}
	var perr error
	fs.Visit(func(f *flag.Flag) {
		if _, ok := vals[f.Name]; ok && perr == nil {
			parsed[f.Name], perr = parseLimit(f.Name, f.Value.String())
		}
	})
	if perr != nil {
		return perr
	}
	if len(parsed) == 0 {
		return usagef("pass at least one of --vcpu, --ram, --disk, --vms, --snapshots, --images")
	}
	ol, _, err := c.orgLimits()
	if err != nil {
		return err
	}
	cur, label, path := ol.Org, "the org", ""
	if c.g.account != "" {
		a, err := c.currentAccount()
		if err != nil {
			return err
		}
		cur, label = ol.Accounts[a.ID], "account "+a.Name
		path, err = c.accountPath("/limits")
		if err != nil {
			return err
		}
	} else if path, err = c.orgPath("/limits"); err != nil {
		return err
	}
	for name, p := range map[string]**int{"vcpu": &cur.VCPU, "ram": &cur.RAMMB, "disk": &cur.DiskGB, "vms": &cur.VMCount, "snapshots": &cur.SnapshotCount, "images": &cur.ImageStorageGB} {
		if v, ok := parsed[name]; ok {
			*p = v
		}
	}
	if err := c.call(http.MethodPut, path, cur, nil); err != nil {
		return err
	}
	return c.done(nil, "Limits of %s set.", label)
}

type sessionJSON struct {
	ID         string    `json:"id"`
	Kind       string    `json:"kind"`
	UserAgent  string    `json:"userAgent"`
	IP         string    `json:"ip"`
	LastUsedAt time.Time `json:"lastUsedAt"`
	ExpiresAt  time.Time `json:"expiresAt"`
	Current    bool      `json:"current"`
}

func (c *cli) sessions() ([]sessionJSON, json.RawMessage, error) {
	var raw json.RawMessage
	if err := c.call(http.MethodGet, "/api/me/sessions", nil, &raw); err != nil {
		return nil, nil, err
	}
	var l []sessionJSON
	if err := json.Unmarshal(raw, &l); err != nil {
		return nil, nil, err
	}
	return l, raw, nil
}

func cmdSessionList(c *cli, args []string) error {
	if _, err := c.parse(c.flags("session list"), args, 0, 0); err != nil {
		return err
	}
	l, raw, err := c.sessions()
	if err != nil {
		return err
	}
	rows := make([][]string, len(l))
	for i, s := range l {
		mark := ""
		if s.Current {
			mark = "*"
		}
		rows[i] = []string{mark, s.ID, s.Kind, s.IP, s.UserAgent, ago(c.now(), s.LastUsedAt), s.ExpiresAt.In(c.now().Location()).Format("2006-01-02 15:04")}
	}
	return c.emit(raw, []string{"", "id", "kind", "ip", "user agent", "last used", "expires"}, rows)
}

func cmdSessionRevoke(c *cli, args []string) error {
	pos, err := c.parse(c.flags("session revoke"), args, 1, 1)
	if err != nil {
		return err
	}
	l, _, err := c.sessions()
	if err != nil {
		return err
	}
	i := slices.IndexFunc(l, func(s sessionJSON) bool { return s.ID == pos[0] })
	if i < 0 {
		return notFoundf("session %q not found", pos[0])
	}
	if err := c.confirm(fmt.Sprintf("Revoke session %s?", pos[0])); err != nil {
		return err
	}
	if err := c.call(http.MethodDelete, "/api/me/sessions/"+pos[0], nil, nil); err != nil {
		var ae *apiError
		if !(l[i].Current && errors.As(err, &ae) && ae.Status == http.StatusUnauthorized) {
			return err
		}
	}
	if l[i].Current {
		c.cfg.Token, c.cfg.ExpiresAt = "", time.Time{}
		if err := saveConfig(c.cfgDir, c.cfg); err != nil {
			return err
		}
	}
	return c.done(nil, "Session %s revoked.", pos[0])
}
