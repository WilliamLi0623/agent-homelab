# PVE token ACL candidate contract (W12 PR-E)

Source, docs and synthetic tests only. Nothing is installed, minted or run on
PVE. The checker is offline and never contacts anything. Every privilege name
in [the versioned sheet](../../artifacts/pve-token-acl.sheet.json) is a
**CANDIDATE**, proven only by owner-run I3/I4 on the pinned PVE version.
[Design 4.4, 4.8, S0-L L1 and section 9](../design/w12-custody-enrollment.md)
remain the authority; [D2](../design/w12-owner-decisions-20261101.md) approved
the design, not token creation, use or deployment.

| Candidate path | Propagate | Candidate privileges |
| --- | --- | --- |
| `/vms` | 1 | `VM.Audit` |
| `/pool/<worker-pool>` | 1 | `VM.Allocate`, `VM.Config.Options`, `VM.PowerMgmt`, `VM.Audit` |
| `/vms/<standard-template>` | 1 | `VM.Clone`, `VM.Audit` |
| `/storage/<worker-storage>` | 1 | `Datastore.AllocateSpace` |
| `<bridge>` (exact bridge/SDN ACL path to verify) | 1, to verify | `SDN.Use`, optional and disabled in v1 |

The explicit propagation flags are candidate choices: design 4.4 does not
give numeric flags. Prove them at I3; do not interpret them as live evidence.
`Permissions.Modify`, `VM.Config.Disk`, `VM.Config.Network`, `VM.Config.CPU`,
`VM.Config.Memory`, `VM.Config.HWType`, `VM.Console`, `VM.Monitor`, every
`VM.Snapshot*`, and `Datastore.Allocate` are never granted. `Pool.Allocate`
needs I3 proof and owner sign-off. `Sys.*` needs owner sign-off and only the
minimum I3 proves necessary for reading this token's own tasks. V1 refuses
both conditional families; there is no approval switch. `MAX_LARGE=0`,
`privsep=1`, a token expiry within 90 days and no password login are required.
The sheet records the deployment limit; this offline tool cannot observe it.

The source calls are census `GET /cluster/resources?type=vm`; LXC clone with
`pool`; config of tags/description; start; destroy; config/status and pool
readback; and original task status. See
[the HTTP adapter](../../internal/opsmcp/proxmox_http.go),
[lifecycle](../../internal/opsmcp/worker_lifecycle.go) and
[server](../../internal/opsmcp/server.go). This sheet grants no protected-lane
snapshot/rollback rights and does not change any source fence or scheduler.

## Private inputs and exact accepted schemas

All inputs are explicit file paths. Keep raw exports and bindings outside Git
in owner-controlled private custody. The binding contains no token secret:

```json
{
  "schema_version": 1,
  "user_id": "synthetic-user@pve",
  "token_id": "synthetic-token",
  "placeholders": {
    "<worker-pool>": "synthetic-pool",
    "<standard-template>": "3900",
    "<worker-storage>": "synthetic-storage",
    "<bridge>": null
  }
}
```

All four placeholder keys are mandatory. Pool/storage are single identifiers
matching `[A-Za-z0-9][A-Za-z0-9_-]{0,95}`; they are never ACL path strings.
The standard template is currently pinned to `"3900"` (source standard
template), preventing a binding from granting clone on a protected guest.
`<bridge>` must be null until a new reviewed contract pins its exact scope.
The user must be a dedicated `@pve` identity; user/token identifiers accept
ASCII letters, digits, underscore, dot and hyphen, with an alphanumeric start.

The remaining inputs are raw JSON exports, with no wrapper or transformation:

| Flag | Owner's read-only command | Accepted v1 JSON shape |
| --- | --- | --- |
| `--permissions` | `pveum user token permissions <user> <token> --output-format json` | Object mapping each ACL path to an object mapping privilege name to integer `0` or `1` |
| `--tokens` | `pveum user token list <user> --output-format json` | Array of `{tokenid: string, privsep: integer 0 or 1, expire: nonnegative integer}`; optional `comment: string`; exactly one token, matching the binding |
| `--users` | `pveum user list --output-format json` | Array of `{userid: string, enable: integer 0 or 1, expire: nonnegative integer}`; optional `groups: string`, `comment: string`, `email: string`, `realm-type: string` |
| `--acls` | `pveum acl list --output-format json` | Array of `{path: string, propagate: integer 0 or 1, roleid: string, type: "user" or "token" or "group", ugid: string}` |
| `--roles` | `pveum role list --output-format json` | Array of `{roleid: string, privs: "comma,separated"}`; optional `special: integer 0 or 1`; empty `privs` string means no privileges |

These are deliberately narrow, closed schemas. The supplied value-free PVE 9.2
user-list observation reports `comment`, `email`, `enable`, `expire`,
`realm-type` and `userid`; no `groups` field appeared. The export is validated,
not stripped. `comment` and `email` are checked only for string type, without
content parsing; none of these metadata values is printed or hashed.
If present, the bound user's `realm-type` must be exactly `pve` or the checker
refuses with `user_realm`. Unrelated users may have other string realm types,
including `pam` and `openid`. Optional `groups` remains supported as before.
The supplied value-free PVE 9.2 role-list observation reports exactly `privs`
(string), `roleid` (string) and `special` (integer `0` or `1`). Optional
`special` is validated on every role row, including built-in and bound-identity
roles, not stripped. It does not affect privilege expansion or grant comparison
and is never included in receipts; no role-row values are printed or hashed.
**The exact token-permissions and token-list shapes and field semantics are OPEN assumptions**,
not observations from the pinned PVE. The effective-permissions map is the
upstream-documented shape supplied by the task contract; it was not fetched
or live-verified here. The ACL shape is supplied contract knowledge,
also awaiting pinned-version readback; the role-list observation above is
supplied evidence, not a fresh live probe by this source change. Additional
fields, omitted required fields, boolean/string flags, wrappers, duplicate
keys/records and non-finite JSON numbers refuse. Do not strip fields or reformat
an incompatible export to force acceptance: retain it privately and request a
reviewed schema change.

The raw cluster-wide user list may contain unrelated well-formed users,
including users in other realms or with different enabled/expiry/group values.
Every row must satisfy the same closed schema and every user ID must be
unique; the bound user must occur exactly once. Malformed additional rows and
duplicates refuse; no rows are silently filtered before validation. Unrelated
users never contribute grants to the bound identity. Their grants are outside
this check's scope and must be reviewed separately by the owner for the I3
receipt. That receipt may record only the **count** of unrelated users, never
their IDs.

The effective map's integer is treated as a **propagation flag**: a privilege
with value `0` is still granted, not denied. This interpretation is also OPEN
at I3. Required paths, privilege sets and flags must exactly equal the sheet.
The sole extra-path exception is `/vms/<id>` containing exactly `VM.Audit: 1`,
representing audit visibility inherited from `/vms`; every other extra path,
including empty paths/maps, refuses. All non-standard guests, including
workers, other templates and Sessions, are audit-only at their direct path.
Mutation rights belong at the worker pool. If PVE expands pool rights onto
guest paths in its output, v1 refuses; resolve that with reviewed I3 evidence.

Both selected identities' direct ACL assignments must match exactly as
`(path, propagate, roleid)` sets. Expand their roles and compare their grants
to the sheet too, so an overbroad token ACL cannot hide behind the user's
effective-permission intersection. Reject `/`, `/nodes`, `/sdn`, `/access`,
their descendants and every unlisted scope. Other users' ACLs are parsed but
do not become this identity's grants. The selected user must have no groups;
group-derived authority is not inferred; an omitted `groups` field proves only
that no group hint was supplied. Confirm actual membership privately. This proves equality only for the
complete, truthful supplied direct ACL export, not server configuration or
export freshness. The owner must verify completeness and pool membership.

Token expiry must satisfy `now < expire <= now + 90*86400`. The selected user
must be enabled and either have no expiry (`0`) or expire no earlier than the
token. `--now` is mandatory Unix seconds, supplied from the owner's trusted
clock; the tool never reads the system clock. Unknown password/login fields
refuse. Absence of a password hint does **not** prove password login is
disabled; separate owner evidence is required at L1. Likewise, matching
caller-supplied JSON does not authenticate the exports.

## Invocation and receipts

Use the [owner collection runbook](../runbooks/pve-token-acl-readonly.md).
The Linux-only stdlib checker reads at most 1 MiB per input. It walks every
path component with `O_NOFOLLOW`, opens regular singly linked leaves, checks
and reads the same descriptor, and compares device/inode/size/mode/owner/link
and nanosecond timestamps after reading. Ancestor symlinks, special files,
oversize or changed reads refuse. It does not enforce owner/modes: keep the
files in trusted private custody. Metadata checks cannot detect every same-tick
rewrite or prove a consistent snapshot across seven independently read files.
No writes, subprocesses, network, hashes, implicit files or retries occur.

Stdout is one JSON receipt with exactly `alias`, `ok`, `checks`, `counts` and
`categories`: alias `PVE-TOKEN-A`, a boolean `ok`, fixed check booleans,
fixed counts and fixed refusal categories. `counts` has exactly
`effective_paths` (the number of entries in the supplied effective-permissions
map) and `unrelated_users` (the number of validated user rows other than the
bound identity). Both counts remain zero on every refusal, usage error or
unexpected exception; zero then does not assert that unrelated users are absent.
On success, unrelated users affect only `unrelated_users`; check booleans and
the effective-path count are unchanged. Stderr is empty for
handled failures, including usage; no input values or exception details are
printed. Exit `0` means this candidate comparison passed, `1` means refusal,
and `2` means usage error. All eight flags are mandatory and unique. Refusal
booleans are conservative: apart from completed file reads, they stay false
until all policy checks pass. Per-path booleans use fixed names (`census`,
`worker_pool`, `standard_template`, `worker_storage`, `other_guests`) and never
print paths. `bridge_disabled`, `no_password_hint` and `no_group_hint` are
narrowly named facts.

Fixed categories: `usage`, `unsupported_platform`, `input_file`, `input_size`,
`input_changed`, `json`, `duplicate_key`, `shape`, `sheet`, `binding`,
`bridge_unverified`, `user_realm`, `token_identity`, `privsep`, `token_expiry`,
`user_identity`, `user_disabled`, `user_expiry`, `user_groups`, `never_granted`,
`owner_review_required`, `effective_path`, `effective_mismatch`,
`protected_scope`, `acl_path`, `acl_equality`, `acl_mismatch`,
`duplicate_record`, `role_reference`, `internal`.

Still OPEN: clone-with-pool rights, `SDN.Use` and its path, tag policy, task
visibility across old/new tokens, the remaining JSON/propagation assumptions, installed
limits, no-password evidence and actual I3/I4/L1 acceptance. A passing receipt
cannot guarantee that a future mutation avoids UNKNOWN. Never broaden a role
to make a probe pass. Conditional rights need a new owner-approved, reviewed
sheet/checker version. Token minting and delivery stay owner-run under 4.4:
root-only transient file, protected transfer into `ops.env`, removal and
absence readback; this tool implements none of those effects.
