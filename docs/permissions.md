# Permissions

Orgs administer, accounts own. An org holds members, accounts, custom roles, invitations, limits and the audit log.
Every resource (VMs, disks, snapshots, nodes, networks, variables and secrets, integrations, images, dashboards,
telemetry tokens) belongs to exactly one account of an org. What a person may do with a resource comes from IAM-like
rules: the roles bound to them in an account, plus the shares other accounts grant to it. Platform-level
administration is covered at the end.

## Orgs and accounts

- Signing up creates your personal org, named after you, with one account `default`; you are its owner. A personal org
  is single-member and fixed: no invitations, role changes, removal, leaving or renaming. Its owner may still create
  more accounts in it.
- Anyone may create a further org to work with others. Its owners and admins invite people, create accounts and bind
  roles to members per account.
- Every org has the account `default`, which cannot be renamed or deleted (`409`). Account names follow the VM name
  rule (`^[a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?$`) and are unique in the org, since they qualify image references
  (`<account>/<image>`). `platform` and `observatory` are reserved (`400`), since image references read them as the
  platform account.
- Org owners and admins create, rename and delete accounts. An account can only be deleted when it owns nothing: no VMs,
  live disks, images, variables, integrations, dashboards, networks, nodes or active telemetry tokens (`409` "the
  account still owns resources"). Deleting an account removes it from every share that granted it something.
- A new account gets a share from `default`: `compute:node:use`, `compute:network:use`, `images:image:use`,
  `secrets:env:use` and `integrations:integration:use` on all of `default`'s resources. Change or delete it like any
  other share.
- Resource names (VMs, disks, networks, nodes, images, variables, dashboards) are unique per account, not per org.
- **Nothing is private inside an account.** Whatever an account's roles allow applies to every resource in it, whoever
  created it. Separation means a separate account.

## Identifiers

Every resource has an identifier `obs:<service>:<account>:<type>/<id>`, with the account's UUID:

| Service | Types |
|---|---|
| `compute` | `vm`, `disk`, `node`, `network` |
| `secrets` | `env` |
| `integrations` | `integration` |
| `images` | `image` |
| `telemetry` | `dashboard`, `logs`, `token` |
| `iam` | `binding`, `share` |

Snapshots are checked on their VM. Creating checks the placeholder id `-` (`obs:compute:<account>:vm/-`), so a pattern
such as `vm/*` covers creating too.

The API addresses resources under their account (`/api/accounts/{account}/vms/{id}`). A resource is always loaded by
account and ID, so naming the wrong account finds nothing (`404`). An account you hold no rules in is `404` as well.
The platform account is the exception: its routes (`/api/accounts/{platform}/…`) answer, but list nothing and allow
nothing. The platform image is reached only from your own account, as `platform/standard` (or `standard`), through the
platform's share with every account ([Shares](#shares)).

## Rules

A rule has an effect (`allow` or `deny`), actions, resource patterns and optional conditions:

```json
{"effect": "allow", "actions": ["compute:vm:*"], "resources": ["obs:compute:${account}:vm/*"],
 "conditions": [{"op": "IpAddress", "key": "obs:SourceIp", "values": ["10.0.0.0/8"]}]}
```

- Actions are `<service>:<resource>:<verb>`. In actions, `*` matches any run of characters, also across `:`, so
  `compute:vm:*` is every VM action and `*` alone is every action. A pattern is matched at check time, so it also covers
  actions added in later releases.
- Resource patterns have four `:`-separated parts. `*` matches any run of characters within one part and `?` one
  character, so `obs:compute:${account}:vm/*` also covers `vm/<id>/…`.
- `${account}` stands for the account the rule takes effect in: the account a role is bound in, or the owner of a share.
  A rule may also name a concrete account UUID.

### Evaluation

For a request acting through account A on a resource of account B:

1. Any matching deny, in the caller's rules for A or in B's shares to A, denies.
2. If A = B, an allow in the caller's rules for A is needed.
3. If A ≠ B, an allow in the caller's rules for A **and** an allow in a share of B to A are both needed.
4. Otherwise the request is denied.

The acting account is the one in the API path. Rule changes take effect with the next request.

### Conditions

All conditions of a rule must hold for it to match.

| Key | Value |
|---|---|
| `obs:CurrentTime` | the time the hub saw the request (RFC 3339) |
| `obs:SourceIp` | the address of the client connected to the hub |
| `obs:SecureTransport` | `true` when the request reached the hub over TLS |
| `obs:UserId`, `obs:UserEmail` | the caller |
| `obs:CallerAccount`, `obs:ResourceAccount` | account A and account B above |
| `obs:CreatedBy` | the user who created the resource (empty for resources without one) |
| `obs:ResourceTag/<key>` | a tag of the resource |
| `obs:RequestTag/<key>`, `obs:TagKeys` | the tags a create or tag request sets; `obs:TagKeys` lists their keys |

Operators: `StringEquals`, `StringNotEquals`, `StringLike`, `StringNotLike` (`*` and `?`), `DateLessThan`,
`DateGreaterThan` (RFC 3339), `IpAddress`, `NotIpAddress` (address or CIDR), `Bool` and `Null` (`true` means the key is
absent). `quantifier` `ForAnyValue` or `ForAllValues` decides how a key with several values (`obs:TagKeys`) is matched.
Values may contain `${obs:UserId}`, `${obs:UserEmail}` and `${account}`.

- A condition on a key the request lacks is false, except for the negated operators and `ForAllValues`, which hold.
  `obs:CreatedBy` and `obs:ResourceTag/*` exist only for existing resources, `obs:RequestTag/*` only when the
  request sets tags.
- A condition that cannot be evaluated (an unparsable value) makes an allow not apply and a deny apply.
- A deny does not lapse because a request key (`obs:CurrentTime`, `obs:SourceIp`, `obs:SecureTransport`) is missing.
- `obs:SourceIp` and `obs:SecureTransport` describe the hub's own listener; the hub trusts no forwarding headers. Behind
  Caddy or another reverse proxy that terminates TLS, `obs:SecureTransport` is always `false` and `obs:SourceIp` is
  the proxy's address. Do not base rules on them there.

Examples: allow `compute:vm:*` only from an office range (`IpAddress` on `obs:SourceIp`); deny `compute:vm:create`
when `obs:RequestTag/cost-center` is missing (`Null` with `true`); allow `compute:vm:delete` on VMs you created
(`StringEquals` on `obs:CreatedBy` with `${obs:UserId}`).

### Tags

Every account resource has tags: up to 50 key/value pairs, keys `^[a-zA-Z0-9_.:/=+@-]{1,128}$`, values up to 256
characters. Keys starting with `obs:` are reserved for the hub. Tags are set on create (`tags`) or replaced with
`PUT …/{id}/tags`, which needs the type's `tag` action.

## Actions

| Service | Actions |
|---|---|
| `compute` VM | `read`, `list`, `create`, `delete`, `power`, `connect`, `snapshot`, `restore`, `fork`, `disks`, `network`, `metrics`, `tag` |
| `compute` disk | `read`, `list`, `create`, `update`, `delete`, `use`, `tag` |
| `compute` node | `read`, `list`, `create`, `update`, `delete`, `use`, `metrics`, `tag` |
| `compute` network | `read`, `list`, `create`, `delete`, `use`, `tag` |
| `secrets` env | `read`, `list`, `set`, `delete`, `use`, `tag` |
| `integrations` integration | `read`, `list`, `set`, `delete`, `use`, `tag` |
| `images` image | `read`, `list`, `create`, `use`, `build`, `edit`, `delete`, `default`, `tag` |
| `telemetry` | `dashboard:` `read`, `list`, `create`, `edit`, `delete`, `tag`; `logs:read`; `token:` `create`, `list`, `delete` |
| `iam` | `binding:` `list`, `create`, `delete`; `share:` `list`, `create`, `update`, `delete` |

Full names are `<service>:<resource>:<verb>`, e.g. `compute:vm:power` or `iam:share:create`. `observatory role catalog`
and `GET /api/orgs/{org}/actions` list them.

- `compute:vm:power`: start, shut down, stop, pause, hibernate, resume, set auto-suspend. `compute:vm:delete` also sets
  or clears [delete-after](vm-lifecycle.md#delete-after). `compute:vm:snapshot` takes and deletes snapshots;
  `compute:vm:fork` creates a VM from a snapshot, which also needs `compute:vm:create` and `compute:node:use`.
- `compute:vm:connect`: devices reach the VM and the person's SSH keys boot with it ([Devices](#devices)).
- `compute:vm:disks` attaches and detaches; each disk also needs `compute:disk:use`. `compute:vm:network` sets the VM's
  networks; each network also needs `compute:network:use`. `compute:node:use` places a VM on a node.
- `compute:vm:metrics` and `compute:node:metrics`: usage, processes and logs on the VM and node pages, dashboards and
  Grafana tokens ([telemetry.md](telemetry.md)).
- `secrets:env:read` lists variables and secrets with their bound hosts and shows plain values; no action reads a secret
  value back. `secrets:env:set` creates, changes and binds hosts. `secrets:env:use` lets the VMs you create receive
  a variable shared from another account and lets you reference a secret in a recipe.
- `integrations:integration:set` connects, replaces, signs in again and changes the mode; `integrations:integration:use`
  decides whether a VM gets an integration shared from another account (checked for its creator) and whether a recipe
  may reference it.
- `images:image:use` uses an image for VMs, defaults, base images and pulls; `images:image:build` builds and pushes;
  `images:image:edit` changes name, description, recipe, version tags and versions (the source and automatic rebuilds
  also need `images:image:build`); `images:image:default` sets the account's default image.
- `telemetry:logs:read` opens the account's [Logs](logs.md) page; each group there also needs the read or metrics action
  of its VM, node or image. `telemetry:token:create` creates [Grafana](grafana.md) tokens.

## Built-in roles

Defined in code, the same in every account, immutable.

| Role | Rules |
|---|---|
| `viewer` | `*:*:read` and `*:*:list` on `obs:*:*:*` |
| `member` | `compute:vm:*`, `compute:disk:*`, `compute:network:*`, `compute:node:read`, `compute:node:list`, `compute:node:use`, `secrets:*`, `integrations:*`, `images:*`, `telemetry:dashboard:*` and `telemetry:logs:*` on `obs:*:*:*` |
| `admin` | everything a member has, plus `compute:node:*` and `telemetry:token:*` on `obs:*:*:*`, and `iam:*` on `obs:iam:${account}:*` |

- A viewer reads everything in the account, including bindings, shares and telemetry tokens, but never uses, changes
  or connects to anything.
- A member does everything with the account's VMs, disks, networks, images, variables, integrations and dashboards:
  create, use, power, connect, fork, snapshot, restore, delete, tag. Members read the account's logs and place VMs on
  its nodes.
- An admin also manages nodes (add, rename, delete, update, node metrics), telemetry tokens and the account's
  bindings and shares.
- The built-in roles name every account (`obs:*:*:*`). A resource of another account is still reachable only where that
  account shares it, but a share works without a custom role on the receiving side.
- Org owners and admins are implicitly `admin` in every account of their org, including accounts created later.

## Custom roles and bindings

- A custom role belongs to an org: a name, a description, up to 200 rules and parents. Parents are `viewer`, `member`,
  `admin` or other custom roles of the org. Chains are limited to depth 8; cycles are rejected (`409`).
- Write custom roles with `${account}` so one role can be bound in many accounts.
- Org owners and admins create, change and delete custom roles (`role:write`). Every member reads them.
- A **binding** gives a member a built-in or custom role in one account. Account admins manage the bindings of their
  account (`iam:binding:*`). Removing a member from the org removes all their bindings in it.
- The GUI shows bindings and shares under *Account settings*, *Access*; custom roles under *Organization settings*,
  *Roles*. The CLI has `binding`, `share` and `role` ([cli.md](cli.md)).

## Shares

A share belongs to the account whose resources it opens: one rule (with the same language, conditions included) and a
list of grantee accounts. The grantees are whole accounts of the same org, never the owner itself or the platform
account. A share grants a grantee account what its rule allows on the owner's resources; a person of a grantee account
still needs an allow of their own in that account (step 3 of [Evaluation](#evaluation)). A deny in a share denies for
everyone acting through the grantee accounts.

```json
{"grantees": ["<ml account id>"],
 "rule": {"effect": "allow", "actions": ["compute:node:use"], "resources": ["obs:compute:${account}:node/*"]}}
```

`${account}` in a share is the owning account. Account admins manage their account's shares (`iam:share:*`).
The platform account shares `images:image:read`, `images:image:list` and `images:image:use` on its images with every
account, so every account lists and uses `platform/standard`.

## Escalation and deny rules

- **Escalation rule:** nobody can grant, through a binding, a custom role or a share, what they do not hold themselves.
  For every action and resource of a granted allow, the granter needs an **unconditional** allow in the same account
  that covers it, and no deny of theirs may overlap it. Conditional allows never count. Coverage is decided on the
  patterns, conservatively: when the hub cannot prove it, it refuses. `${obs:UserId}` in a granted rule counts as any
  user. Refusals return `403` and are audited as `denied`.
- Changing a custom role is checked in every account where it takes effect, for its new rules. Creating one is not
  checked, since it is bound nowhere yet; binding it is.
- Invitations with bindings are checked against the inviter, when they invite and again when the invite is accepted.
- **Org owners are exempt** from the escalation rule.
- Only org owners and admins write deny rules into roles (`role:write`) and bind roles that carry denies. Removing a
  binding of such a role needs an org admin for someone else and an org owner for yourself. Changing or deleting a role
  so that a deny which applies to you is lifted needs an org owner.
- A share may carry a deny; a deny never widens access, so it needs no further check.

## Subscriptions

Claude and gcloud integrations are one person's subscription and are never shared. Connecting one tags it with the
reserved tag `obs:owner=<user id>`. A system rule, applied before any role or share, lets only that user
`integrations:integration:use` and `integrations:integration:set` an integration with an `obs:owner` tag, whatever
their roles. So only the owner's VMs receive it, and only the owner replaces it, signs it in again or changes its mode.
Others with `integrations:integration:delete` can still disconnect it. Removing a member from the org deletes their
owner-tagged integrations in it. Whoever controls a VM can use what the VM carries.

## What a VM receives

A VM is not a caller. It always receives what its own account holds, whoever created it. What it receives from other
accounts is decided with the rights of the user who created it (`created_by`), acting in the VM's account:

- **SSH keys** of every org member who holds `compute:vm:connect` on it.
- **Variables and secrets:** every variable of the VM's own account, plus those of other accounts that share
  `secrets:env:use` with it and that the creator may `secrets:env:use` ([egress.md](egress.md)). On a name clash the
  VM's own account wins, then other accounts by account name.
- **Integrations:** per kind, one integration from the VM's own account, or one shared with it that the creator may
  `integrations:integration:use`. An `obs:owner`-tagged subscription reaches only its owner's VMs, also in its own
  account ([Subscriptions](#subscriptions)). The VM's own account wins, then the creator's own subscription over one
  without an owner, then other accounts by account name, then the oldest.
- A VM without a known creator gets its own account's variables and integrations, except subscriptions, and nothing
  from other accounts.
- Rights are re-evaluated on every push to the node, so a removed share, or a creator's lost right, takes the shared
  items away. Removing a member, or their binding, removes what other accounts share from the VMs they created at the
  next push; their own account's items stay.
- Boot checks carry no `obs:SourceIp` or `obs:SecureTransport`: allows conditioned on them never apply at boot, denies
  on them always do. `obs:CurrentTime` is the time of the push.

## Devices

A device is a person's WireGuard peer in one org. Every member creates, lists and deletes their own devices; org owners
and admins list and delete every device of the org but never create devices for others. A device reaches a VM in any
account of its org whose `compute:vm:connect` its person holds in the VM's account. Networks are separate: VMs on a
network reach each other whoever may connect to them ([network.md](network.md)).

## Org roles

Org roles only cover administration of the org; they grant nothing on resources, except that owners and admins are
`admin` in every account.

| Action | member | admin | owner |
|---|---|---|---|
| `member:read`, `role:read`, `limit:read` | yes | yes | yes |
| `org:update`, `member:invite`, `member:remove` | | yes | yes |
| `account:write` (create, rename, delete accounts) | | yes | yes |
| `role:write`, `limit:set` (account limits), `audit:read` | | yes | yes |
| `member:set-role` | | | yes |

- An org may have several owners. Only owners change org roles, remove admins or owners, and invite as `admin` or
  `owner`. The last owner cannot be demoted, removed or leave.
- **Invitations** are a link with a single-use token, valid 7 days; the hub sends no mail. An invite names the org role
  and optionally bindings (`--bind ACCOUNT=ROLE`); without bindings the invitee gets `member` on `default`. At accept
  time the creator must still be a member who may invite, and still pass the escalation rule for the bindings;
  otherwise the invite is invalid. An account or role deleted meanwhile voids it.
- Removing a member leaves what they created in its accounts; nothing blocks the removal. Their bindings, devices and
  subscriptions in the org go, and their telemetry tokens are revoked. What other accounts share with the VMs they
  created goes at the next push ([What a VM receives](#what-a-vm-receives)).

## Limits

Fields: vCPU, RAM (MB), disk (GB), VM count, snapshots (`snapshotCount`) and image storage (GB); `null` is unlimited.
Platform admins set them per org, org owners and admins per account. They stack: an account limit cannot exceed the
org limit, and an org limit cannot be lowered below an account limit (both `400` "limit exceeds org limit"). Creating
something that would cross a limit returns `409` "limit exceeded".

## Platform admins

A platform admin administers the installation: lists all orgs and their members, sets org limits, manages the
platform-admin flag of users, runs registry garbage collection and reads the global audit log. It grants **no**
permission in any account: a platform admin sees an org's resources only as a member. The last platform admin cannot
be revoked (`409`).

## Audit

Every state change writes an audit row in the same transaction. Every denied authorization writes a row with result
`denied`, actor, org, action and identifier. Rows from before accounts keep their `org/...` objects and stay readable.

## Upgrading from teams

The release that brought accounts replaced teams, scopes and the old rule engine. The hub migrates an existing
database once, on its first start. The migration cannot be undone: back up the database first, since restoring that
backup with the previous release is the only rollback ([deploy.md](deploy.md#restoring-a-database-backup)).

- **Teams are gone.** Every team became an account named like the team. A team whose name was already taken in
  the org, such as a team called `default`, or reserved (`platform`, `observatory`), became `<name>-team`, or
  `<name>-<8 random characters>` if that was taken too; image references change with it (`default-team/<image>`), and
  the report lists it. Its VMs, disks, images, variables,
  integrations and dashboards moved there. Team members got `member` and team admins `admin` in it, and team limits
  became the account's limits. Member limits were dropped.
- Everything owned by users or by the org moved to the org's `default` account; every member who is not an owner or
  admin got `member` there. Each team account got shares from `default`, one per action, each listing the resources
  by id: `compute:node:use` on its nodes, `compute:network:use` on its networks, `images:image:use` on its formerly
  org-wide images and on the formerly private images any team VM ran on (one share for all team accounts, so every
  team account gets all of these images, not only those its own VMs ran on), and
  `secrets:env:use` and `integrations:integration:use` on the formerly org-wide variables and integrations only.
  So team VMs keep running where they ran, with the org-wide variables and integrations they had, and never receive
  a member's formerly private ones ([What a VM receives](#what-a-vm-receives)). Nodes, networks, images, variables
  and integrations added to `default` later are not in these shares.
- Custom roles were rewritten to identifier patterns; rules that have no counterpart were dropped and are listed in the
  report. A custom role bound to a user or a team became a binding of that user, or of each team member, in every
  account of the org.
- **The privacy rule is dropped.** Org admins and owners, and everyone with `member` in an account, now connect to,
  fork and read the disks of every VM in it, not only their own.
- **Formerly private items are visible in their account:** private variables and secrets, integrations, images and
  dashboards are ordinary resources of `default` now, seen and used by everyone whose role allows it. Formerly private
  Claude and gcloud integrations got the `obs:owner` tag, so they stay their owner's ([Subscriptions](#subscriptions)).
- **Nothing is private inside an account.** Every VM in an account receives every variable, secret and integration
  of that account (one integration per kind), whoever created the VM and whatever rights they hold, including the formerly private ones of other members: a VM in `default`
  gets every member's former private variables and secrets, and their secrets' hosts join its egress. Only
  `obs:owner`-tagged subscriptions stay with their owner's VMs.
- **Whoever can connect to a VM can use what it carries.** That includes a member's Claude subscription on their own
  VM: everyone with `compute:vm:connect` on it, which `member` holds, can use that subscription from inside the VM.
- **Names are unique per account.** Where two items now share a name, the migration renamed all but one: the
  org-wide item keeps the name, else the oldest; for variables, a member's own variable keeps the name over the org's
  when it is the only one shadowing it. Variables get `NAME_HANDLE` (the org-wide one `NAME_ORG`), images and
  dashboards `name-handle`, where the handle is the email's local part; a short id is added if that name is taken too.
  Of several image defaults per account the org's was kept.
- **A clash can change what a VM gets under a name.** When one member's private variable shadowed the org's, the
  private one keeps the name and the org's becomes `NAME_ORG`. Every other member's VM in `default` now receives the
  private value under `NAME`, and team VMs receive the org's value under `NAME_ORG` only. Check the report's list of
  changed VMs.
- The **report** lists renamed items (`renamed`), renamed team accounts (`renamed_accounts`), dropped rules, dropped
  limits and image defaults, and accounts left with several integrations of one kind. `changed_vms` lists every VM
  whose variables or integrations change: per VM the names `added`, `removed` and `changed` (now taken from another
  item), never values. The whole report is in the hub log (`accounts migration`); each org's part is in that org's
  audit log as `accounts:migrated`, so org owners see their own.
- **Behind a TLS-terminating proxy,** `obs:SourceIp` is the proxy's address and `obs:SecureTransport` is false
  ([Conditions](#conditions)).
- **The API moved** from `/api/orgs/{org}/<resource>` to `/api/accounts/{account}/<resource>`; org routes keep only
  administration (members, invites, accounts, roles, limits, audit, devices). The old routes are gone. The web app and
  the CLI ship with the hub; update the CLI with the hub.

**Pre-deploy check.** Run the new hub against a restored copy of the production database first. Migration 00039 makes
`account_id` mandatory; if a row was left without an account, it fails, the hub does not start and the copy stays at
version 38. Then this query names the tables with such rows (all counts must be 0):

```sql
SELECT 'vms' AS t, count(*) FROM vms WHERE account_id IS NULL
UNION ALL SELECT 'images', count(*) FROM images WHERE account_id IS NULL
UNION ALL SELECT 'env_vars', count(*) FROM env_vars WHERE account_id IS NULL
UNION ALL SELECT 'integrations', count(*) FROM integrations WHERE account_id IS NULL
UNION ALL SELECT 'dashboards', count(*) FROM dashboards WHERE account_id IS NULL
UNION ALL SELECT 'networks', count(*) FROM networks WHERE account_id IS NULL
UNION ALL SELECT 'nodes', count(*) FROM nodes WHERE account_id IS NULL
UNION ALL SELECT 'image_defaults', count(*) FROM image_defaults WHERE account_id IS NULL;
```

Also read the migration report on the copy and tell the people whose items were renamed.

## Not yet built

Shares across orgs, per-resource cost centers and org deletion.
