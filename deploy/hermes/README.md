# Hermes no-Controller templates (P6a)

Frozen D38 templates and documentation for guest `<hermes-guest>`.
[D40](../../docs/design/controller-kanban-boundary-owner-decision-20261110.md)
assigns execution to the Controller and keeps Kanban scheduling. The
[card-to-task mapping](../../docs/design/hermes-controller-card-task-mapping.md)
is a draft for an undeployed connection. These templates are preserved and
their live setup is on hold. Documentation values only: `192.0.2.0/24`,
`example.invalid`, `pve-node`, `<pve-ssh-alias>`, `<user>`.

WP-7 adds a read-only [offline prerequisite/artifact contract](../../docs/provisioning/prerequisites.md)
with a [schema](../../artifacts/manifest.schema.json) and deliberately
[unresolved manifest example](../../artifacts/manifest.example.json). C-07 remains
partial: the Hermes dependency environment/launcher, real verified artifacts and
clean disposable guest evidence must still be supplied by their assigned owners.
The root [versions.lock](../../versions.lock) is legacy V3/Controller inventory,
not an authoritative D38 lock. An offline preflight pass does not establish
installation or deployment readiness.

WP-10 specifies [coordinated no-Controller recovery](../../docs/runbooks/noncontroller-recovery.md)
and tests synthetic snapshot identity, lost-reply reconciliation and refusal of
incomplete evidence. C-10 remains partial: coordinated live snapshots, cross-system
journal binding, full runner reconciliation/artifact custody, exit-75 requeue
fencing and authorized disposable restore/upgrade/rollback/resume are OPEN. X5 adds guarded source start/cancel/custody wiring; an offline contract pass is
no activation or recovery-readiness claim.

Subject: Hermes Agent v0.21.6 (upstream `908e4a4b`, install stamp
`818c13be`). Provenance: `P1b hermes-noncontroller-capability-2026-10-13.md`
as CORRECTED on branch `agent/p1b-v2-20261013` @ `942b75c` (the original @
`233a67e` contains superseded uncertainty/retry claims — use the corrected
revision) + `WP1 hermes-kanban-capability-2026-10-12.md`
(`agent/wp1-hermes-kanban-20261012` @ `9f4620e`) + `P1c-v2
hermes-escalation-probe-2026-10-13.md` (APPROVED; @ `904da96` — Shape B
sections B1-B3; earlier draft @ `db41084` superseded). Config keys verified
read-only against that pinned checkout
(incl. a live resolver run: `platform_toolsets.cli: [kanban]` selects
precisely the Kanban built-ins; with the actual parsed configs the
resolver returns `{kanban, homelab-ops-mcp}` — the MCP server-name merge
is intentional, `tools_config.py:698-710`); anything those documents label NOT_PROBED/ABSENT is an
open item below, never a capability. Independently reviewed five times
(latest p6ar4 verdict APPROVE @ `cd74076`); this revision implements the
owner escalation decision (Shape B, 2026-10-13) on top of that approval.

## Files

| Template | Maps to P6 live setup as |
|---|---|
| `profiles/planner/config.example.yaml` | `planner` profile `config.yaml`: `provider: anthropic` (PROVEN), Sonnet 5.5 default / Opus 5.5 escalation (owner design). `ANTHROPIC_API_KEY` lives ONLY in the planner profile's private 0600 `.env`, referenced by NAME, never in config (source-proven profile secret lookup; deployment isolation NOT_PROBED — legacy default `.env` backfill noted, `profiles.py:1566-1591`). Built-ins disabled via `agent.disabled_toolsets` + explicit `platform_toolsets: {cli: [kanban]}`. Backend reads only, including run reconciliation and completion metadata; worker continuation belongs to runner. |
| `profiles/planner/SOUL.example.md` | Planner SOUL: Shape B review answers via `kanban_request_changes` only (never complete/unblock another card), idempotent for the shared-counter trade-off, GLM-never-plans rule, unconditional protected targets. |
| `profiles/scheduler/config.example.yaml` | `scheduler` profile `config.yaml`: `provider: zai` (PROVEN), GLM credential via `providers.<name>.key_cmd` STRING (shape in-file; validate live). Built-ins disabled + explicit platform allowlist. Read-only ops list. |
| `profiles/scheduler/SOUL.example.md` | Scheduler SOUL: routing table, Shape B escalation, unconditional protected targets. |
| `profiles/runner/config.example.yaml` | `runner` profile `config.yaml`: same model surface as scheduler, one process per card, exact P2 tool names (no `rollback_vm101`) + `idempotency_key` rule. Built-ins disabled + explicit platform allowlist. |
| `profiles/runner/SOUL.example.md` | Runner SOUL: work-the-card loop, Shape B escalation (`kanban_request_review`), unconditional protected targets. |
| `profiles/vm101-runner/config.example.yaml` | Dormant VM101 profile: `tools.include: []`, ops VM101 run limit zero, absent from dispatcher allowlist. The historical snapshot-first procedure is retained for a separately approved future lane. |
| `profiles/vm101-runner/SOUL.example.md` | vm101-runner SOUL: STANDALONE (Hermes loads one SOUL.md per profile — no import mechanism; shared sections kept in sync by hand). Snapshot-first, concurrency-1, Shape B escalation, unconditional protected targets. |
| `kanban.example.yaml` | `kanban:` mapping documents `auto_decompose: false`, `review_dispatch: true` (Shape B lane), `dispatch_in_gateway: true` (only on `<hermes-guest>`), `reconcile_orphans: true`, `dispatch_profiles: [planner, runner]` (VM101 disabled), `failure_limit: 1` with per-card `--max-retries 0` for mutating cards, `max_in_progress_per_profile: 1` (caveats in-file); plus the top-level `auxiliary.kanban_decomposer` planner-model route. Install BOTH mappings in every served/launch home. |
| `mcp.example.yaml` | Shared entry shape for the ONE local stdio server `homelab-ops-mcp`; per-profile allowlists live in the profile configs. Accepted timeout key `timeout`. Mid-call stdio loss = outcome_uncertain, do NOT retry, settle via reconcile_* only. Default `include: []` (registers nothing) until P6 wires the probed tool list. |

`reconcile_worker` may submit never-submitted config/boot writes after validating
the original create receipts and binding. It is excluded from planner and
scheduler; the authorized runner continues the original operation. A planner
returns instructions through the same-card `kanban_request_changes` handoff,
preserving card, attempt and step key. `reconcile_run` observes run records and
`collect_run` verifies existing independent custody without backend export. Only
the runner includes `retain_run`, the explicit journaled custody write under the
original `card:attempt:N:collect` key. Planner, scheduler and VM101 exclude it.
UNKNOWN permits only original-key reconciliation, never another transfer. MCP annotations
describe behavior; the profile include list controls tool reachability.

Each profile declares its OWN `homelab-ops-mcp` entry (`mcp_servers` is read
from the active profile's config — PROVEN), disables the forbidden
built-in toolsets in its own config via `agent.disabled_toolsets:
[terminal, browser, code_execution, delegation, cronjob, file,
computer_use, skills]` — subtracted LAST at tool granularity even when
the `hermes-cli` composite re-enables them (`model_tools.py:331-336`,
issue `17309`) — AND pins the explicit platform allowlist
`platform_toolsets: {cli: [kanban]}` (authoritative over the legacy
`toolsets` key, which alone falls back to the composite incl.
cronjob+file — `tools_config.py:637-640`; verified by resolver run).
Why both: `disabled_toolsets` alone leaves the composite's remaining
built-ins (cronjob_manage = a SEPARATE script executor running .sh via
bash else python through `subprocess.Popen` OUTSIDE MCP —
`cronjob_tools.py:1110-1121`, `cron/scheduler_script.py:400-430,486`;
plus file/computer_use/skills local paths), and `toolsets: [kanban]`
alone is only a legacy opt-in, not a restrictive allowlist. An MCP
`include` filter affects only that server and NEVER disables built-ins
(`tools_config.py:577-588`). Hermes reaches execution ONLY through
`homelab-ops-mcp`. DEPLOYMENT ACCEPTANCE (NOT_PROBED live): rerun
tool-name resolution + availability checks on the guest after wiring and
extend `disabled_toolsets` if the resolver exposes any further
execution-capable built-in (review P1-1). What `disabled_toolsets` does
NOT close (mandatory deployment ACCEPTANCE GATES, NOT_PROBED here — do
not claim the boundary closed):
- The gateway's OWN cron scheduler over profile homes
  (`gateway/run.py:5623-5670`; no_agent/script jobs run pre-agent via
  `cron/scheduler.py:1517-1544`, script launched at
  `cron/scheduler_script.py:486`) — independent of `disabled_toolsets`.
- Config-owned shell hooks (`hermes_cli/main.py:2998-3003` registers;
  `agent/shell_hooks.py:141-176` ignores `disabled_toolsets`, `:339`
  executes via `subprocess.Popen`; workers always pass `--accept-hooks` —
  `kanban_db_dispatch.py:2752-2754`). The templates define NO hooks
  (fresh defaults have `hooks: {}`), but resolver checks cannot prove
  absence on the live guest.
- Execution-capable plugin callbacks in any served/launch home.
Gate (run on the live guest BEFORE serving any profile; operator-owned,
names only — no values recorded):
`hermes cron list` shows NO script/no_agent jobs for these profiles (pass
= empty job stores), every served/launch profile home contains NO `hooks:`
block (pass = `hooks: {}` or absent everywhere), and the cron scheduler
is disabled or has empty job stores for these profiles (pass = no tick
fires a script). Exception: the approved GLM credential helper
(`providers.<name>.key_cmd` STRING printing ONLY the token) is credential
minting, not task execution — it stays. Re-run this inventory after every
config change.

## Single ops.env bundle (W12 PR-D2, source only)

The shared entry and all four profiles use `/usr/bin/sudo` with `-n` and the
fixed root-owned launcher from the [launcher README](../../cmd/homelab-ops-launch/README.md),
and `env: {}`. Profiles carry no ops secret or ops environment references.
Provider credentials retain their separate profile scope. The placeholder
[no-argument sudoers example](ops-launch.sudoers.example) is not installed.
Nothing in this source change establishes live installation or acceptance.

The launcher reads one root:root `0600` `/etc/homelab-ops/ops.env` bundle,
at most 64 KiB, with exactly the nineteen W8 inputs below plus
`HOMELAB_OPS_LAUNCH_USER`, `HOMELAB_OPS_LAUNCH_BINARY` and
`HOMELAB_OPS_LAUNCH_TMPDIR`. Those three are assertions of the compiled service
identity, executable and temporary directory, not runtime selectors; see the
launcher README for their fixed policy. They are not forwarded to ops.
`HOMELAB_OPS_MCP_VM101_MAX_RUNS=0` is supplied by the launcher and must not
appear in the file. No ambient ops environment fallback is used.

`PROXMOX_API_URL` and `PROXMOX_SSH_TARGET` are not consumed. Proxmox uses the
HTTPS API; SSH targets the worker run agent. Missing values are not defaults,
and provider credentials are not ops inputs.

| Input | Required meaning / documentation example |
| --- | --- |
| `HOMELAB_OPS_MCP_PVE_BASE_URL` | HTTPS **origin only**, e.g. `https://pve-node.example.invalid:8006`. No `/api2/json`, other path, userinfo, query or fragment. The HTTP adapter appends `/api2/json` exactly once. A trailing `/` is accepted. |
| `HOMELAB_OPS_MCP_PVE_NODE` | API node identifier, e.g. `pve-node`. |
| `HOMELAB_OPS_MCP_PVE_TOKEN` | Complete restricted-token Authorization header value supplied privately; never print it, put it in argv, source or rendered logs. This is not a Hermes provider token or a separate MCP bearer token. |
| `HOMELAB_OPS_MCP_SSH_HOSTS` | Comma-separated direct destinations with no whitespace, e.g. `worker.example.invalid,vm101.example.invalid`; bare DNS names or IP addresses only. `<user>@host` is rejected, as are SSH config aliases. Supply the login separately through SSH_LOGIN_FILE. |
| `HOMELAB_OPS_MCP_VM101_HOST` | Required loader identity included in SSH_HOSTS even while the VM101 lane is disabled. This requirement grants no access or enrollment authority. |
| `HOMELAB_OPS_MCP_SSH_BINARY` | Absolute trusted executable path, e.g. `/usr/bin/ssh`; no shell command or extra arguments. |
| `HOMELAB_OPS_MCP_WORKER_HOSTS_FILE` | Absolute path to a private JSON worker-slot binding file; format and key checks below. |
| `HOMELAB_OPS_MCP_SSH_KNOWN_HOSTS_FILE` | Absolute path to the sole pinned known_hosts file; exact bound worker hosts and keys only. |
| `HOMELAB_OPS_MCP_SSH_IDENTITY_FILE` | Absolute path to the dedicated SSH identity file; never the identity bytes or an agent reference. |
| `HOMELAB_OPS_MCP_SSH_LOGIN_FILE` | Absolute path to a file containing the SSH login name, optionally followed by one LF. |
| `HOMELAB_OPS_MCP_PVE_CA_FILE` | Absolute path to a PEM CA bundle; only these CA certificates are trusted, with no system-root or proxy fallback. |
| `HOMELAB_OPS_MCP_CUSTODY_ROOT` | Absolute path to an existing private 0700 directory disjoint from the journal and audit directories; configuration only, no transfer or settlement. |
| `HOMELAB_OPS_MCP_MAX_WORKERS` | Explicit nonnegative integer limit chosen by the operator; zero refuses new workers. |
| `HOMELAB_OPS_MCP_RUN_RUNTIME_SECONDS` | Required deployment-owned run wall budget, 1–86400 seconds; no default. |
| `HOMELAB_OPS_MCP_RUN_FILE_SIZE_BYTES` | Required inherited hard per-file write limit, 1048576–1073741824 bytes; no default. |
| `HOMELAB_OPS_MCP_MAX_LARGE` | Explicit nonnegative integer no greater than MAX_WORKERS. |
| `HOMELAB_OPS_MCP_STATE_PATH` | Canonical absolute path ending in `journal.json`, e.g. `/srv/private/ops/journal.json`. |
| `HOMELAB_OPS_MCP_CLIENT_GENERATION` | Canonical positive decimal uint64 from the client/Kanban witnessed generation; shared by every launch. Never auto-refresh it from a newer journal. |
| `HOMELAB_OPS_MCP_AUDIT_PATH` | Canonical absolute path ending in `audit.ndjson` in the **same directory**, e.g. `/srv/private/ops/audit.ndjson`. |

Each active profile may spawn a separate stdio process. They represent one
logical ops service and receive identical ops settings from the one file, including the token,
limits and **exact same journal and audit paths**. Keep `journal.json.lock`
and `journal.json.run-*` beside the journal; do not make per-profile copies or
fresh roots on reconnect/restart. The operator must verify the same underlying
files/lock inode and mount namespace under the same dedicated Unix account,
with private directory/file modes (0700/0600), safe ancestry and no symlinks.
The offline file validator cannot verify those filesystem facts. W7 startup
requires an explicitly initialized v3 journal and its stable lock witness. On a
fresh installation, the service account runs `homelab-ops-mcp initialize-journal`
with only `HOMELAB_OPS_MCP_STATE_PATH` set to `journal.json` in an empty service-owned
0700 directory. This strict local command prints a value-free receipt, creates
generation 1 with the active gate and zero operations, and refuses repeat calls,
existing members, symlinks and wrong owner/mode. It does not create directories,
repair state or perform recovery/resume. See the [command contract](../../cmd/homelab-ops-mcp/README.md#startup-and-maintenance-admission-w7-source-and-fakes).
A missing/restored/mismatched journal or stale client generation refuses before
backend access. Maintenance, recovery and captured states reject new stdio clients.
Installed multi-system capture, owner resume authorization and recovery acceptance
remain open; matching paths alone does not make recovery safe. No daemon is added.

Before any owner-authorized launch, check the single file from the repository
root (standard-library Python only; run as root to check root:root ownership):

```sh
python3 -B tests/profiles/validate_ops_env.py /etc/homelab-ops/ops.env
```

It opens the leaf with `O_NOFOLLOW`, checks the same descriptor for a regular
file, one link, exact `0600` mode and the size bound, and performs a bounded
read with metadata revalidation. The owner check is **skipped when non-root**;
record that skip in verification evidence. The library returns `checked` or
`skipped` for this check; the CLI keeps its fixed output contract. It prints
only `ops.env: ok` (exit 0) or `ops.env: refused <fixed category>` (exit 1),
never values, paths or raw parser errors. Categories are `arguments`, `file`,
`type`, `mode`, `nlink`, `owner`, `size`, `parser`, `values` and `launcher`.
It creates or modifies no files. It is an offline check, not automatic runtime
admission, trusted-ancestry validation, or proof of installed policy.

FH-4 permits UTF-8 containing only printable ASCII values, `NAME=VALUE` lines
and one optional final LF. Empty values, leading/trailing whitespace, blank
lines, CR/NUL/control bytes, quotes, escapes, dollar signs, backquotes,
`export` prefixes and comments refuse. Names must appear exactly once. Literal
`=` and internal spaces are allowed. The file is never sourced or evaluated.
The nineteen values reuse `ops_config.validate_values`; launcher USER uses
`[a-z_][a-z0-9_-]{0,31}`, and BINARY/TMPDIR must be canonical absolute paths,
not `/`. The launcher itself additionally requires equality with compiled policy.
A shared parser corpus is consumed by Python and Go tests. Native tests pass
validated synthetic bytes to the actual loader and fake HTTP/SSH; no values
are rendered to stdout by a test bridge.

**Stopped-issuer change contract (design 4.3):** `ops.env` changes only when
**zero ops processes exist**, shown by a process census and the sudo log, and
every issuer is stopped. Each change is accepted independently by the owner
plus the verifier, comparing the launcher's root-only `check` summary with the
approved change sheet. No integrity mechanism exists across launches; adding
one requires a separate reviewed proposal. A running ops process cannot notice
an `ops.env` replacement and keeps its old token, limits and paths until exit.
The next start accepts a valid replacement. FH-3 only refuses changes visible
during the launcher's own read; only X1 trust files are pinned while ops runs.
See the [change runbook](../../docs/runbooks/hermes-ops-env.md) for rotation.

**S0-R remains open.** Sudo `env_reset`/`!setenv` is the required startup
boundary: Go runtime variables act before `main`. Rehearsal must verify the
effective command policy, including `env_keep`, removes inherited `GO*`/`LD_*`
variables. The production rule allows no launcher arguments, so Hermes cannot
run `check`; the owner runs it directly as root. Source tests do not establish
sudo enforcement, privilege changes, secret isolation or deployment readiness.

## Direct SSH enrollment and prepared worker paths

X1 validates all six new paths during `LoadConfig`, before admission, audit IO
or stdio serving. On Linux, files must already exist, be regular files with one
hard link, have exact mode **0600**, and belong to root or the effective service
account. There is no 0640 exception. The custody directory has exact mode **0700**
and the same owner rule. The service must be able to read the files. Every path
component is opened without following symlinks; other platforms fail closed.
Every ancestor, including the filesystem root, must belong to root or the service
account. Group/other write permission is refused unless that trusted directory
has the sticky bit set. A sticky temporary ancestor is allowed only with trusted
ownership of each subsequent component; an untrusted-owned sticky directory is
never accepted.
Paths are canonical absolute literals: no traversal, whitespace, backslash,
quotes, dollar signs (including `${...}`), tilde or percent expansion. The SSH
executable path obeys the same literal syntax. The directory containing the journal and the
one containing the audit file must exist and must neither contain nor be inside
the custody root. Direct inode aliases are refused as well. These checks create
no directories, enroll no keys, transfer no bytes and repair no state.

During executor construction, the service creates a unique **0700** temporary
directory and **0600** copies of the validated known_hosts and identity bytes.
The temporary directory's entire ancestry must satisfy the same policy; configure
the service's temporary location accordingly. OpenSSH receives only these generated
literal paths. Before every native command, the service reopens all original
trust inputs without following symlinks and checks their inode identities, file
metadata and SHA256 digests; it also checks the custody directory identity and
permissions and the private copies. Any replacement or edit refuses. Copies
prevent a source-path replacement after the check from redirecting OpenSSH.
The executor serializes commands with `Close`, which removes only its own copies
and directory on normal shutdown. After a crash, leftover private copies require
operator-managed temporary-file retention/cleanup; they are never reused.

The worker file is a nonempty JSON array of objects with exactly `vmid`, `host`
and `public_key`. Shape only (placeholders must be replaced privately):

```json
[{"vmid": 3000, "host": "worker.example.invalid", "public_key": "ssh-ed25519 <base64-public-key>"}]
```

Each slot must be in 3000–3899 and have a unique VMID and destination. The bare
host must pass the same host grammar as `validWorkerHost`, occur exactly in
SSH_HOSTS and differ from the VM101 host; case and equivalent IP spellings cannot
hide duplicate/protected destinations. Never embed `<user>@host`. The separate
login file accepts a Unix login matching `[a-z_][a-z0-9_-]{0,31}`; this login is
passed with `-l`, leaving the bound host unchanged.

Public keys are plain Ed25519, RSA (at least 2048 bits), or ECDSA NIST
P-256/P-384/P-521, with a matching canonical SSH wire type and base64 payload.
The loader derives the OpenSSH SHA256 fingerprint from decoded key bytes.
Each known_hosts entry is exactly `host type base64`, with one entry per bound
worker and the same derived fingerprint. Blank lines and full-line comments
are allowed. Hashed names, host lists, wildcards, markers (`@cert-authority`,
`@revoked`), duplicate/extra/missing hosts, key comments and mismatches refuse.
VM101 is still a required SSH_HOSTS identity but is not a worker binding or an
extra known_hosts entry. This package grants no VM101 SSH authority.

The private SSH options use `-F /dev/null`, `BatchMode=yes`,
`StrictHostKeyChecking=yes`, the one `UserKnownHostsFile`,
`GlobalKnownHostsFile=/dev/null`, `IdentitiesOnly=yes`, `IdentityAgent=none`,
the explicit identity and login, and no forwarding, DNS key lookup, key updates,
certificate files, known-host commands, proxies or connection sharing. Only PATH
and LANG reach the subprocess. Ambient ssh_config, default identities and agents
are not used. Hosts must be directly reachable on the default SSH port.

The PVE CA bundle contains only PEM CA certificates with CA signing usage.
Every PEM block must parse; malformed leading blocks cannot be skipped in favor
of a later valid certificate. Production TLS uses a fresh root pool from those certificates, never system roots
or SSL_CERT_FILE/SSL_CERT_DIR. HTTP(S)_PROXY, ALL_PROXY and NO_PROXY do not select a
proxy; redirects remain refused. The production HTTP adapter retains in-memory
CA/binding snapshots and revalidates the original trust inputs before each request.
Custom HTTP clients remain a test/fake boundary.
Missing, malformed or inaccessible trust inputs return a typed `ConfigError`
containing only a fixed input category, never values or parser/filesystem errors.

Keep the private bundle and its trusted parent directories stable while the
service runs; replacement/rotation requires stopping clients, revalidation and
separate operator acceptance. File validation is not platform enrollment or
proof of sshd confinement, account isolation or mount/ACL policy. In particular,
X1 does not implement key generation/distribution, host-generation attestation,
authentication acceptance or private-identity decryption checks. X5 wires these
options into guarded native start/cancel/custody and uses the independent custody
root as a durable Linux storage adapter; live acceptance remains open.

A card's repository source (URL/bundle plus immutable revision) is preparation
input, not `start_run.repo`. The latter must identify an **already prepared
worker-side worktree**, e.g. `/work/example`, with its branch/base and objective
delivered and checked by the future preparation contract (W4). The MCP entry's
local `cwd: /home/<user>` is neither that worker path nor a clone instruction.
X1 carries the configured VMID/host/fingerprint binding; it implements no
checkout, authenticated enrollment or objective delivery. Production start requires X2 creation evidence; settlement requires verified
independent custody. Native leases remain held.
VM101 remains disabled: zero ops run limit, empty VM101 tool list and no
VM101 dispatcher entry. A valid configuration is not authorization to run it.

## Escalation — Shape B (owner decision 2026-10-13)

Escalation uses `kanban_request_review` / `kanban_request_changes`
same-card handoff. There is no escalation card, no `kanban_block`, no
unbound-orchestrator release step and no profile that unblocks — the
release-actor question from earlier drafts is closed by this decision.
Provenance: approved probe `hermes-escalation-probe-2026-10-13.md` @
`904da96`, sections B1-B3 (subject Hermes Agent v0.21.6).

1. Runner (or vm101-runner) stuck/uncovered/refused/outcome_uncertain/
   failed twice/needs splitting/ambiguous: `kanban_request_review` on its
   OWN card with reviewer="planner" (installed profile) and
   summary="<attempted> / <blocker> / <planner must decide> / round <n>".
   No artifacts required (B1 PROVEN: running -> review, reassigned to
   planner; run-id fence enforced). Per-round marker in the summary —
   idempotency keys do NOT apply (no new card). Then stop: no heartbeat,
   no completion.
2. The dispatcher spawns the review lane (kanban.review_dispatch, default
   true — set explicitly in kanban.example.yaml; reviewer claims via
   claim_review_task, review -> running with a NEW reviewer run — B2).
   Reservation note: ready_budget holdback can stall a ready card one slot
   under backlog — size max_spawn so it cannot starve the planner lane;
   the exact starvation boundary is NOT_PROBED.
3. Planner answers ONLY through `kanban_request_changes`
   (reason=<decision/instructions>): card returns to ready on the original
   implementer profile (B3 PROVEN — requires the planner's active review
   run). It never completes, unblocks or edits another card.
4. Accepted trade-off (B2): consecutive_failures PRESERVED across review
   moves and the card keeps max_retries=0, so a planner-side crash during
   review blocks the shared card on the first failure (PARTIAL,
   source-read). The planner SOUL is idempotent and avoids crash-counted
   exits; exit 75 always requeues.

## What is NOT done here

- No live config: nothing copied to any Hermes home, nothing pointed at a
  real server or model endpoint.
- No credentials: no keys, tokens, or values — names only, and the
  `key_cmd` sketches are commented out pending live shape confirmation.
- No real hosts: `pve-node.example.invalid`, `<pve-ssh-alias>`,
  `/home/<user>` are placeholders.
- No live probes: no gateway started, no model call, no Proxmox/SSH touch.
  The CLI `dispatch` verb is DEPRECATED (PROVEN) — P6 uses the
  gateway-embedded dispatcher.
- No `docs/CURRENT_STATE.md` edit (orchestrator's surface only).

## Open items (confirm live during P6; never assert as capability)

1. Exact model catalog strings (Sonnet 5.5 / Opus 5.5 / GLM 5.3 Flash).
   Live model calls were NOT_PROBED in P1b (no key by constraint).
2. RESOLVED from pinned source: `model.default` AND `model.model` BOTH
   accepted (`cli-config.yaml.example:75-77`). Templates use `default`.
3. PARTIALLY resolved: `key_cmd` is a STRING on custom-provider entries
   (`providers.<name>.key_cmd`, `cli-config.yaml.example:223-255`,
   `runtime_provider_custom.py:567-573`; contract: print ONLY the token).
   The live helper command + entry wiring remain OPEN.
4. Installed `homelab-ops-mcp` executable and the `idempotency_key` (+
   rollback-confirmation) parameter spellings on mutating tools (surface
   design; confirm against the probe server). Tool NAMES use the P2-assigned
   surface (`P2-TASK.md:8-10`). The server takes no arguments to serve MCP
   over stdio; the shared entry and all profile templates use `args: []`.
5. Actual run budgets remain a P6 decision. W3 requires the two deployment
   inputs above; the Kanban card runtime is the selected run wall budget plus
   300 seconds for readback. Renew the 900-second claim at most every 60 seconds.
   The template validator checks the documented timing contract, not installed
   heartbeat scheduling. Expiry never authorizes replay or releases custody.
6. Per-profile-only concurrency mapping (NOT_PROBED — the PROVEN key is one
   int for all profiles; this template sets `1` and documents the caveat).
7. Shape B failure coupling (accepted trade-off): failures preserved
   across review transitions, `max_retries=0` kept — planner-side crash
   during review blocks the shared card on first failure (PARTIAL,
   source-read; probe B2). The planner SOUL is idempotent for this
   reason.
8. CLI boot fault: the installed `hermes` launcher refused to boot in the
   P1b/WP1 environments (`no dependency environment is committed`);
   CLI-surface evidence is source + venv-import level except Q3 (live at the
   DB layer). Owner gate to repair before end-to-end CLI evidence.
9. Checked/sufficient pinned version v0.21.6 observed in the probes; true
   minimum NOT_PROBED/unknown; upgrading is an owner gate. Profile secret
   lookup (`.env` scoping) is source-proven only; deployment isolation
   (OS/account) is NOT_PROBED (review P2-2).
10. REMOVED (owner decision 2026-10-13): Shape B needs no release actor —
    no escalation card, no block, no unblock step. There is no open
    owner decision on actor placement.
11. Platform guard enforcement (VMID fencing, idempotency, uncertain
    settlement, limits, audit) is a MANDATORY P2/deployment acceptance
    dependency. **Historical, unverified lane-review checkpoint:** the
    homelab-ops-mcp lane was recorded as CHANGES_REQUESTED, with no approved
    implementation SHA. That checkpoint does not establish the current review
    verdict or deployed enforcement; see the
    [current source and integration limits](../../cmd/homelab-ops-mcp/README.md).
    In particular a destroy_worker ID guard alone does not prove
    every other tool can never touch LXC210 (review P2-3).

## Live probe plan (P6, in order — owner/operator runs these, not this task)

1. **Non-mutating stdio probe server.** Stand up a `homelab-ops-mcp` probe
   exposing ONLY read-only tools, wire one profile entry against it,
   confirm: stdio launch through sudo and the root launcher, `env: {}`, `include`
   allowlist behavior, `connect_timeout`/`timeout` handling, pre-dispatch
   respawn-and-retry-once vs mid-call outcome_uncertain-no-replay
   (`mcp_tool_handlers.py:43-50,272-304`), and `agent.disabled_toolsets`
   subtraction under the real resolver. No Proxmox-mutating tool is wired
   before this passes.
2. **`--max-retries 0` scratch card.** Create a scratch card with
   `--max-retries 0` + `--idempotency-key <card>:create` on a scratch board,
   drive worker exits 0/1/75/78, confirm the P1b Q3 fate table live
   (P2-2 corrected: `1`-block needs explicit unblock; sticky 78/0-blocks;
   75 requeue with untouched counter). Confirms the never-retry recipe
   before any mutating card.
3. **Shape B end-to-end.** Runner calls `kanban_request_review
   (reviewer=planner)` with run-id fence + round marker in the summary,
   then stops; dispatcher spawns the review lane; planner claims via
   `claim_review_task` and answers ONLY via `kanban_request_changes`;
   card returns ready on the implementer and resumes — with worker-log
   exit trailers confirming no requeue on either side. Observe the
   failure-counter coupling (B2 trade-off).
4. **Exit-75-during-review** (quota wall on the shared card),
   **exit-78 on the planner review run** (sticky block, operator unblock),
   **`dispatch_profiles` + `max_in_progress_per_profile=1`** under the real
   dispatcher layout incl. review-lane reservation sizing (starvation
   boundary NOT_PROBED), and **toolset wiring as deployed**.

## Validation of this template set

- All 6 YAML templates parse with `yaml.safe_load` (PyYAML) — see commit
  message. `timeout` (not `tool_timeout`) verified as the accepted
  per-server key against pinned source (`mcp_tool_common.py:44-57`).
- `bash scripts/check-public-hygiene.sh` clean (working tree and `--cached`).
- W12 source checks: `python3 tests/profiles/validate_templates.py`,
  `python3 -m unittest discover -s tests/profiles -p 'test_*.py'` and
  `go test ./internal/opsmcp -run '^TestHermes' -count=1`. Go template tests
  require Python 3 (standard library only); the full YAML gate uses pinned
  PyYAML. These are source/fake checks, not installed-resolver acceptance
  or a merge-gate waiver.
- Structural assert (run from the repo root after any edit to
  `kanban.example.yaml` — `safe_load` success alone does NOT prove nesting;
  `auxiliary:` is top-level per `cli-config.yaml.example:899` and must not
  interrupt the `kanban:` mapping):

```sh
python3 -c "
import yaml
cfg = yaml.safe_load(open('deploy/hermes/kanban.example.yaml'))
k = cfg['kanban']
assert (k['dispatch_in_gateway'], k['dispatch_profiles'], k['auto_decompose'],
        k['review_dispatch'], k['reconcile_orphans'],
        k['dispatch_stale_timeout_seconds'], k['failure_limit'],
        k['max_in_progress'], k['max_in_progress_per_profile']) == (
    True, ['planner', 'runner'], False, True, True, 14400,
    1, None, 1)
assert (cfg['auxiliary']['kanban_decomposer']['provider'],
        cfg['auxiliary']['kanban_decomposer']['model']) == (
    'anthropic', 'claude-sonnet-5-5')
print('kanban/auxiliary nesting OK')"
```

- Same indentation risk in every other `deploy/hermes` YAML: assert the
  key paths `model`, `agent`, `platform_toolsets`, `mcp_servers` (profile
  configs) and `mcp_servers` (mcp template) exist at top level, e.g.
  `python3 -c "import yaml; [print(f, sorted(yaml.safe_load(open(f)))) for
  f in [...]]"`.

## V1 attempt and worker lifecycle contract (W5)

Ops journal v3 uses exactly `<card_id>:attempt:<N>:<step>` with a canonical
positive N, starting at 1. These are ops keys, separate from Kanban board-tool
idempotency. Exit 75 and dispatcher requeue preserve the original complete request,
card, attempt and key. UNKNOWN is reconciled at that identity; a new card, host,
worker or step key cannot authorize another submission.

A subsequent attempt advances by one only after authoritative terminal confirmation
AND independent durable result custody. `AttemptSettler` is trusted adapter evidence,
not a tool argument. Production returns not-settled until `retain_run` has produced independently
verified custody. Cancelled or pre-launch-failed runs without results remain held;
see the [operator procedure](../../docs/migration/x5-production-custody-2026-10-26.md). New create/start admission is
conservatively serialized across unsettled runs in the shared journal, because a
replacement card has no independently proven lineage. W7 also fences missing/restored journals and stale client generations; independent
profile journal roots remain forbidden by the shared configuration contract.

V1 refuses `reuse_worker` and `switch_harness` requests explicitly, including those
options on start/create calls. Select a harness for a fresh settled attempt; never
continue an old thread or perform automatic switching. Create a fresh worker per
attempt, collect results into durable custody, then use separately authorized
cleanup. Idle workers are not reused. A host already pinned to an earlier run is
refused for another run; host-generation enrollment and VMID-to-host attestation
remain W4 work. VM101 stays disabled. These source/fake contracts do not authorize
live create/start/destroy operations or claim installed Hermes acceptance.
