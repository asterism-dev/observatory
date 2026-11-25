# CLI

`observatory` does from a terminal what the web UI does: VMs and their power states, SSH and desktop, snapshots and
forks, disks, networks, devices, variables, secrets, integrations, images, nodes, accounts, members, roles and shares.
It is a thin client of the hub's REST API (`/api/...`) with your own session, so every command has the same permissions
and audit as the web UI. Resources live in accounts of an org; each command acts in one account, the
[current account](#hub-org-and-account-selection).

```
observatory login --hub https://hub.example
observatory vm create dev --wait
observatory ssh dev
```

## Install

Download `observatory_<version>_<os>_<arch>.tar.gz` from the
[latest release](https://github.com/asterism-dev/observatory/releases/latest), check it against `SHA256SUMS`, and put
`observatory` somewhere on your `PATH`. From a checkout, `make cli` builds `bin/observatory` instead.
`observatory version` prints the build version.

## Updates

Once a day the CLI asks GitHub for the latest release; when it is newer, commands print a one-line hint on stderr.
`observatory update` downloads the release for this OS and architecture, verifies it against `SHA256SUMS` and replaces
the binary in place (with `sudo` if it lives in a root-owned directory). `OBSERVATORY_NO_UPDATE_CHECK=1` turns the
daily check off; builds that are not a release tag never check and cannot update themselves.

## Login and sessions

`observatory login --hub URL` runs the browser device flow: it prints a URL and a code, you approve it in the browser,
and the CLI stores the hub, a CLI session token and its expiry. CLI sessions last 30 days and are not refreshed; fewer
than 3 days before the end every command warns on stderr, and after it (or after a revoke) commands fail with
"session expired or revoked, run observatory login" (exit 3).

- `observatory whoami`: user, orgs with your role, and where the session comes from; `observatory account list` shows
  your accounts.
- `observatory logout`: revokes this CLI session at the hub and removes the token (hub, default org and default account
  stay). With
  `OBSERVATORY_TOKEN` set it revokes that session and keeps the stored one.
- `observatory session list` / `session revoke <id>`: your sessions (web and CLI); `*` marks the current one.
- `OBSERVATORY_TOKEN`: a CLI session token for CI. It overrides the file and is never written to it; it never comes
  from a flag.
- The stored token is only sent to the hub it was issued for: with `--hub` or `OBSERVATORY_HUB` naming another hub,
  commands fail with exit 3 until you log in there.

## Hub, org and account selection

| Setting | Precedence |
|---|---|
| Hub | `--hub` > `OBSERVATORY_HUB` > the hub stored by `login` > `http://localhost:8090` |
| Org | `--org` > `OBSERVATORY_ORG` > the default stored by `org use` or `account use` > your personal org > your only org |
| Account | `--account` > `OBSERVATORY_ACCOUNT` > the default stored by `account use` > the org's `default` account (else its first) |

Resource commands (VMs, disks, networks, variables, integrations, images, nodes, bindings, shares) act in the current
account; administration commands (accounts, members, invites, roles, limits, audit, devices) act in the current org.
Orgs are matched by ID or exact name; accounts by ID, or by name within the current org. An account ID implies its org,
so `--account <id>` works without `--org`; an org chosen by a flag or variable with no account at that level means that
org's default account, so `--org acme` alone never acts in an account of another org. With several orgs, no personal
org and none chosen, a command fails with exit 2 and lists them.

`account use <account>` stores the account's ID and its org; `org use <org>` stores the org and forgets the stored
account, so the org's default account applies.

Flags go after the full command path: `observatory vm list --account infra`, not `observatory --account infra vm list`.

## Command reference

`observatory help` (or `observatory help <noun>`) prints the same list. Every `<vm>`, `<disk>`, `<net>`, `<node>`,
`<account>`, `<role>`, `<device>`, `<key>` is matched as an ID first, then as an exact name; members by ID, email or
name.

Global flags: `--hub URL`, `--org NAME|ID`, `--account NAME|ID`, `--json`, `--yes`/`-y`, `--timeout DURATION` (default
`5m`), `--help`.

**Tags:** create commands (`vm create`, `disk create`, `disk copy`, `network create`, `node add`, `var set` for a new
variable, `integration connect`, `integration sign-in`, `image create`) take `--tag key=value`, repeatable. Afterwards
`tag show <kind> <name>` lists a resource's tags and `tag set <kind> <name> [key=value]...` replaces them all (no pairs
clears them); `<kind>` is `vm`, `disk`, `network`, `node`, `image`, `var` or `integration`. Keys starting with `obs:`
are the hub's and cannot be set. Tags feed the conditions of [roles and shares](permissions.md).

### Session and connecting

| Command | Does |
|---|---|
| `login [--hub URL]` | log in with your browser (device flow) |
| `logout` | revoke this CLI session |
| `whoami` | show the user, orgs and session |
| `version` | print the CLI version |
| `help [noun]` | show the help |
| `ssh <vm> [--user dev] [-- args...]` | ssh into a VM |
| `desktop <vm> [--user dev]` | start the VM desktop and attach with xpra |
| `ssh-key list` / `ssh-key add [FILE] [--name N]` / `ssh-key delete <key>` | your SSH public keys (default `~/.ssh/id_ed25519.pub`, then `id_ecdsa.pub`, `id_rsa.pub`) |
| `device list` / `device create <name> [--out FILE\|-]` / `device delete <device>` | WireGuard devices |

### Orgs and accounts

| Command | Does |
|---|---|
| `org list` / `org use <org>` / `org show` | your orgs; set the default; the current org and your permissions |
| `org create <name>` / `org rename <name>` | create an org; rename the current one |
| `org audit [--limit N] [--action A] [--actor ID] [--since 24h]` | the audit log (`--json` includes `next` for paging) |
| `account list` / `account use <account>` / `account show` | your accounts in all orgs (`*` marks the current one); set the default; the current account with your role and permissions |
| `account create <name>` / `account rename <account> <name>` / `account delete <account>` | accounts of the current org (org owners and admins); the `default` account cannot be renamed or deleted, delete confirms and needs an empty account |

### VMs

| Command | Does |
|---|---|
| `vm list [--deleted]` / `vm show <vm>` | list with who created each VM (`--deleted`: [deleted VMs](vm-lifecycle.md#history)); show incl. tags, disks, networks, auto-suspend, delete-at, image |
| `vm create <name> [--node N] [--image REF] [--cpus 2] [--memory 4G] [--disk 20] [--delete-after 2d] [--tag k=v]... [--wait]` | create a VM in the current account (node defaults to the only node the account may use; image defaults to the account's [default image](images.md#default-image); `--delete-after` takes `30m`, `1h`, `2d` or an RFC 3339 time) |
| `vm start\|resume\|pause\|hibernate <vm> [--wait]` | power actions |
| `vm stop <vm> [--force] [--wait]` | graceful shutdown; `--force` powers off |
| `vm restart <vm> [--force] [--wait]` | stop, wait for `stopped`, start |
| `vm delete <vm> [--wait]` | delete (confirms) |
| `vm auto-suspend <vm> <minutes\|off>` | suspend after 5–1440 idle minutes |
| `vm delete-after <vm> <30m\|1h\|2d\|time\|off>` | [delete the VM automatically](vm-lifecycle.md#delete-after) at that time; `off` clears it |
| `vm metrics <vm>` / `vm egress <vm>` / `vm integrations <vm>` | latest CPU/RAM/disk usage; egress proxy hosts and CA; integrations the VM gets |
| `snapshot list <vm>` | snapshots of a VM |
| `snapshot create <vm> <name> [--memory] [--wait]` | snapshot (`--memory` includes RAM) |
| `snapshot restore <vm> <snap> [--memory] [--restart] [--wait]` | roll back (confirms; a running VM needs `--restart`) |
| `snapshot delete <vm> <snap>` | delete a snapshot (confirms) |
| `snapshot fork <vm> <snap> <new-vm> [--memory] [--wait]` | new VM from a snapshot |

### Disks and networks

| Command | Does |
|---|---|
| `disk list` / `disk show <disk>` | list with who created each disk; show incl. tags |
| `disk create <name> --size GB [--tag k=v]... [--wait]` / `disk copy <disk> <new> [--tag k=v]... [--wait]` | create; copy (into the current account) |
| `disk grow <disk> --size GB [--restart]` | grow |
| `disk release <disk>` / `disk delete <disk>` | force-release from its VM; delete (both confirm) |
| `disk attach <disk> <vm> [--mount PATH] [--restart]` / `disk detach <disk> <vm> [--restart]` | mount defaults to `/mnt/<disk>` |
| `network list` / `network create <name> [--subnet CIDR] [--tag k=v]...` / `network delete <net>` | delete confirms |
| `network attach <net> <vm> [--restart]` / `network detach <net> <vm> [--restart]` | |

### Variables, secrets and integrations

Variables and integrations belong to the current account; there is one of each name (variables) or kind (GitHub,
Linear) per account. Claude and gcloud are per member: each account holds one of each per member, and the commands below
act on yours.

| Command | Does |
|---|---|
| `var list` | the account's variables; secret values are never shown |
| `var set <name> [--secret] [--host H]... [--tag k=v]... [--value V \| --from-file F]` | create or update by name; tags only when creating (then `tag set var <name>`) |
| `var delete <name>` | delete (confirms) |
| `integration list` | the account's integrations you can see |
| `integration connect github\|linear\|claude [--mode proxy\|vm] [--tag k=v]... [--from-file F]` | connect with a pasted token |
| `integration connect gcloud [--quota-project P] [--from-file F]` | hand over the local `gcloud auth application-default login` (default `$CLOUDSDK_CONFIG/application_default_credentials.json`); replaces the token if your gcloud is already connected; proxy mode only |
| `integration sign-in claude [--mode proxy\|vm] [--tag k=v]... [--replace]` | prints a URL, reads the code from stdin |
| `integration replace <kind> [--from-file F]` | replace the token |
| `integration mode <kind> proxy\|vm` | change how the token reaches VMs |
| `integration disconnect <kind>` | disconnect (confirms) |

### Images

See [images.md](images.md). `<ref>` is `<image>` (in the current account) or `platform/<image>`,
each with an optional `:tag` or `@sha256:…`. `vm create --image` and `image default set` also take `<account>/<image>`
for an image another account shares with yours. For the other image commands, pass `--account` to reach another account's image.
Lists and `image show` print the qualified `<account>/<image>`.

| Command | Does |
|---|---|
| `image list` / `image show <ref>` | the account's images and the platform image, with who created them; one image with its version tags, tags and builds |
| `image create <name> [--description D] [--tag k=v]...` | create an image in the current account |
| `image update <ref> [--name N] [--description D]` | rename an image or change its description |
| `image delete <ref>` | delete an image and its versions (confirms) |
| `image recipe pull <ref> <dir>` | download the current revision; prints its `--ref` flags |
| `image recipe push <ref> <dir> [--ref secret:NAME]... [--ref integration:KIND]...` | upload a directory as the next revision; references name a secret or integration of the image's account |
| `image build <ref> [--follow]` | build the current recipe; `--follow` streams the log |
| `image auto <ref> [--schedule off\|daily\|weekly] [--on-base-change=true\|false] [--approve]` | automatic rebuilds on a schedule or when a base image changes; turning them on or `--approve` approves the current recipe revision; without flags shows the settings |
| `image source <ref> [github <owner/repo[@ref][:path]> \| --none]` | build the recipe from a GitHub repository (locks recipe push and edit); `--none` removes the source; without arguments shows it |
| `image builds <ref>` / `image log <build-id> [--follow]` | builds of an image (automatic ones marked); a build's log |
| `image cancel <build-id>` | cancel a queued or running build |
| `image login` | set docker's credential helper for the hub registry |
| `image push <ref>[:tag] <local-image>` | tag and push a local image with `docker` (tag defaults to `latest`) |
| `image tag <ref> <tag> <digest>` / `image tag delete <ref> <tag>` | point a version tag at a version; remove one (`latest` cannot be set or removed by hand); resource tags are `tag set image` |
| `image versions <ref>` / `image versions delete <ref> <digest>` | list versions; delete a version and its tags (confirms) |
| `image default set <ref>` / `image default show` / `image default clear` | the current account's default image; `show` also prints the effective one |
| `image builders` | running builder VMs of the account (admins) |

### Nodes, members, roles, bindings, shares and limits

Roles are defined per org; a binding gives a member a built-in role (`viewer`, `member`, `admin`) or a custom role in
one account; a share lets other accounts of the org use resources of the current account by one rule. See
[permissions.md](permissions.md).

| Command | Does |
|---|---|
| `node list` / `node show <node>` | the account's nodes incl. image state and tags |
| `node add <name> [--tag k=v]...` / `node token <node>` | register a node / issue a new install command; both print it. `token` revokes the current credential, so an enrolled node disconnects until reinstalled (confirms) |
| `node rename <node> <name>` / `node delete <node>` | delete confirms |
| `member list` / `member role <member> owner\|admin\|member` / `member remove <member>` | org members and org roles; remove confirms |
| `invite list` / `invite create [--role member] [--bind ACCOUNT=ROLE]...` / `invite revoke <id>` | `--bind` gives the invitee a built-in or custom role in an account on joining (repeatable); create prints the link once; revoke confirms |
| `invite accept [--from-file F\|-]` | join an org; the token or link comes from stdin or the file |
| `role list` / `role show <role>` / `role catalog` | built-in and custom roles, a role's rules, and the actions a rule can name |
| `role create --file F` / `role update <role> --file F` / `role delete <role>` | custom roles from JSON `{"name", "description", "parents", "rules"}`, rules as in the API: `{"effect", "actions", "resources", "conditions"}` |
| `binding list` / `binding add --user MEMBER --role viewer\|member\|admin\|<custom>` / `binding delete <id>` | who holds which role in the current account; delete confirms |
| `share list` / `share add --grantee ACCOUNT... --rule-file F` / `share delete <id>` | what the current account shares with other accounts of the org; the rule file holds one rule; delete confirms |
| `limit show` | resource limits of the org and its accounts (`images` is the image storage) |
| `limit set [--account A] [--vcpu N] [--ram MB] [--disk GB] [--vms N] [--snapshots N] [--images GB]` | `none` clears a value, others stay; with `--account` that account's limits (org owners and admins), without it the org's (platform admins) |
| `session list` / `session revoke <id>` | revoke confirms |

```
observatory account use infra --org acme
observatory binding add --user grace@example.com --role member
observatory share add --grantee ml --rule-file share-images.json
observatory vm create build-1 --tag team=web --wait
observatory tag set vm build-1 team=web env=ci
```

## Output and `--json`

Lists are tables, `show` prints `key: value` lines, actions print one sentence. With `--json` the CLI prints the API's
response body unchanged (indented), so scripts get the REST contract; composed commands print the final resource (the
VM after `vm restart --wait`), and actions without a body print nothing. List endpoints keep their wrapper
(`{"vms": [...]}`).

```
observatory vm list --json | jq -r '.vms[] | select(.state=="running") | .name'
observatory vm list --account infra --json | jq -r '.vms[] | [.name, .createdBy.name, (.tags | tostring)] | @tsv'
observatory vm show dev --json | jq -r .state
observatory org audit --since 24h --json | jq -r '.entries[] | [.action, .result] | @tsv'
```

stdout carries only the result; prompts, warnings, `--wait` progress (on a terminal) and errors
(`observatory: <message>`) go to stderr.

## Exit codes

| Code | When |
|---|---|
| 0 | success |
| 1 | any other failure: any other API error, a network error, a VM ended in `error` while waiting |
| 2 | usage: unknown command or flag, wrong arguments, no org chosen, an account ID outside the chosen org, confirmation needed but stdin is not a terminal |
| 3 | not logged in, or the session expired or was revoked (`401`) |
| 4 | forbidden (`403`) |
| 5 | not found: `404`, or a name that matches nothing (also a VM of another account, or an account of another org) |
| 6 | `--wait` timed out |

`ssh` and `desktop` exit with the code of `ssh` / `xpra`.

## Waiting

Commands return as soon as the hub accepted the request. `--wait` polls every 2 s until the target state, bounded by
`--timeout` (default `5m`); on a terminal it prints each state change on stderr.

| Command | Done when |
|---|---|
| `vm create`, `start`, `resume`, `restart`, `snapshot fork` | VM `running` |
| `vm stop` / `pause` / `hibernate` | `stopped` / `paused` / `hibernated` |
| `vm delete` | the VM is gone |
| `snapshot create` | snapshot `ready` |
| `snapshot restore` | the restore finished and the VM is back in its power state (`suspended` counts as `running`) |
| `disk create` / `copy` | disk `ready` |

A VM or snapshot in `error` ends the wait with exit 1. Hub errors (5xx) and network errors while polling are retried
until the timeout. `vm restart` always waits for `stopped` between stop and start.

## Confirmation

Destructive commands (`vm delete`, `snapshot restore`, `snapshot delete`, `disk delete`, `disk release`,
`network delete`, `image delete`, `image versions delete`, `device delete`, `ssh-key delete`, `var delete`,
`integration disconnect`, `node token` (enrolled node), `node delete`, `account delete`, `member remove`,
`invite revoke`, `role delete`, `binding delete`, `share delete`, `session revoke`) ask
`[y/N]` on a terminal. `--yes` skips the question; without a terminal and without `--yes` they make no request and exit
2 ("pass --yes to confirm"). `vm stop --force` and attach/detach with `--restart` do not ask.

## Connecting

1. **SSH key:** `observatory ssh-key add` registers `~/.ssh/id_ed25519.pub` (or `id_ecdsa.pub`, `id_rsa.pub`, or the
   file you name). The hub delivers keys at boot, so restart VMs that were running before you added the key.
2. **Device:** `observatory device create laptop` writes the WireGuard config to `./laptop.conf` (`--out FILE`, or
   `--out -` for stdout), mode 0600, and never overwrites a file. The private key exists only in that file. Bring it up
   with `sudo wg-quick up ./laptop.conf` or import it in the WireGuard app; the CLI does not manage the tunnel. See
   [network.md](network.md#devices).
3. **SSH:** `observatory ssh dev` runs `ssh dev@dev.internal` as your system `ssh`, so `~/.ssh/config`,
   `known_hosts` and agent forwarding work as usual. Arguments after `--` go to `ssh`, e.g.
   `observatory ssh dev -- uptime`. A stopped, paused or hibernated VM is refused with a hint to start it; a suspended
   VM wakes on the first packet. VMs are looked up in the current account (`--account` for another one). Devices belong
   to you in an org, not to an account; without a device in the org the CLI warns but still runs `ssh`. For files, use
   `sftp dev@dev.internal` or `scp` directly, or VS Code / Zed remote access to `dev@dev.internal`; SFTP works in
   every image ([guest.md](guest.md#own-images)).
4. **Desktop:** `observatory desktop dev` runs `vmm-desktop start` over SSH and then `xpra attach
   ssh://dev@dev.internal/100`. The xpra 6 client is looked up in `PATH`, then
   `/Applications/Xpra.app/Contents/MacOS/Xpra`; install it as in [guest.md](guest.md#installing-the-xpra-client).

The CLI never generates, stores or forwards a private key.

## Secrets input

Secret variable values (`var set --secret`), integration tokens (`integration connect`, `integration replace`), the
Claude sign-in code and invite tokens never come from an argument. They are read from `--from-file F` (`-` for stdin)
or, without the flag, from stdin: on a terminal with a prompt and echo off, otherwise all of stdin with one trailing
newline removed. At most 64 KiB; empty is an error.

```
printf %s "$TOKEN" | observatory integration connect github
observatory var set NPM_TOKEN --secret --host registry.npmjs.org --from-file ~/.npm-token
observatory var set NODE_ENV --value production
```

`--value` is only for plain variables, whose values readers see anyway; with `--secret` it is refused.

## Config file

`$XDG_CONFIG_HOME/observatory/config.json`, else `~/.config/observatory/config.json` on Linux and
`~/Library/Application Support/observatory/config.json` on macOS. It holds the hub, the session token and its expiry,
the default org and the default account (by ID). The directory is 0700 and the file 0600, written via a temp file and rename (a looser older file is
tightened). A `credentials.json` from the old CLI is read once and replaced.

## Known limits

- **No resize:** CPU and RAM of a VM cannot be changed (not in the API or the web UI).
- **Attach/detach is read-modify-write:** `disk attach|detach` and `network attach|detach` read the VM's list and `PUT`
  it back, so a concurrent change by someone else can be overwritten, as in the web UI's dialogs. With `--restart` they
  return before the VM is back; follow with `vm show` or retry `ssh`.
- **No shell completion.**
- **No Windows `ssh`/`desktop`:** they exec the system `ssh`; other commands build on Windows but are not tested there.
- **No platform-admin commands** (all orgs, all users) except `limit set` without `--account`: use the web UI.
- **No share update:** `share` has no update command; delete and add the share again (the API has `PUT`).
- **No dashboards, logs or telemetry tokens:** these account resources are only in the web UI and the API.
- **Tags are replaced, not merged:** `tag set` sends the full set; read it with `tag show` first.
