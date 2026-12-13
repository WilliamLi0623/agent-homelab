# Controller redeploy from `main`: ordered plan (2026-12-04)

Status: **plan only. Nothing in this document has been executed.** It replaces
the Controller build that runs on the Controller guest (the revival lane's
unpublished build of tree `b5fe833`, database at schema 23) with a build of the
reviewed convergence tree. Every live step needs the owner's confirmation of
that exact step (AGENTS.md, "Destructive and outward-facing actions" and
"Live infrastructure changes"). The steps marked **OWNER** below also need an
owner decision or owner-held credential beyond that confirmation.

Revision 2 answers the non-author review of `6f96628` (CHANGES_REQUESTED): it
adds the analysis of what the new build's background work does to the current
rows (section 5) and a rehearsal on a copy of the database (section 6), deploys
with the Controller's intake pause switch on, replaces journal-based evidence
by read-back of the platform's own records (section 4.4), and adds the
cluster-DNS, template, token-scope and credential-inventory gates.
Revision 3 replaces the placeholders for the three follow-ups with their
implemented behaviour: migration 25 (exact read-backs), the intake pause
switch (`"intake":"paused"`, typed refusal), and the record-only closure of
the 13 legacy PLANNED tasks (T01-T13) in place of their cancellation; it also
fixes the merge order before the redeploy.

**Toolchain change 2026-12-13.** From the commit that updated
`golang.org/x/net` to v0.55.0 on, `go.mod` requires Go 1.25.0 and trees must
be built with **Go 1.27.5** (`tools/provisioning/build_binaries.py` and the
Ansible build role refuse every other version, including 1.24.11, 1.25.14
and 1.27.4). The build host needs Go 1.27.5 installed before the next build
(official `go1.27.5.linux-amd64.tar.gz`, sha256
`174b28eaedab04ef98bf14ee72d24122d14f66fcde618c76028b61d9f88fff91` as published
on the Go download page, checked before unpacking). In section 3, also export
`GOTOOLCHAIN=local` before `go version` (otherwise an older `go` silently
downloads a newer toolchain), and `go version` must then report
`go version go1.27.5 linux/amd64` (the reference to go1.24.11 there describes
the running build). The Controller, gateway, UI BFF and `codex-agentd`
binaries already deployed were built with go1.24.11 and stay valid until the
next rebuild; the facts below are unchanged.

Sources: the source tree at `28ceb73` (main plus the complete reviewed
Controller convergence stack plus the approved store audit fix); the three
approved sibling fixes that merge next to it (orchestrator `442e3dd`, k3s
`2d2236a`, gateway/API `d872681`); the follow-ups that were implemented in
parallel (record-only `UNKNOWN` settlement tool with its
legacy task closure, migration 25, intake pause switch, whose implementation
notes are `GUARDMIG-NOTES.md`, `INTAKEPAUSE-NOTES.md` and
`LEGACYCLOSE-NOTES.md` in the orchestrator's inputs, and the runbook
`docs/runbooks/legacy-unknown-settlement.md` of the settlement tool); the
settlement sheet for the 18 legacy `UNKNOWN` rows
(owner decision 4A, 2026-11-30); and read-only observations of the live
Controller guest, Proxmox host and K3s guest on 2026-12-04 (section 1.2).
Values that are deployment configuration are written as placeholders:

| Placeholder | Meaning (where the value lives) |
| --- | --- |
| `<controller-ctid>` | Controller guest container ID (deployment inventory) |
| `<k3s-ctid>` | K3s control guest container ID (deployment inventory) |
| `<pve-node>` | Proxmox node name (`PROXMOX_NODE`) |
| `<controller-listen>` | Controller `--listen` value, set in the Controller unit drop-in |
| `<gateway-listen>` | `MCP_GATEWAY_LISTEN` |
| `<worker-namespace>` | `KUBERNETES_NAMESPACE` |
| `<template-id>` | `PROXMOX_TEMPLATE_VMID` |
| `<config-dir>` | the private directory that holds the Controller's live environment, execution config, principals file and per-principal credential files (named by `CODEX_CONTROLLER_EXECUTION_CONFIG` and `CODEX_CONTROLLER_PRINCIPALS_FILE`) |
| `<install-root>` | the versioned executable root; one directory per source tree, each with `bin/`, `ui/` and `manifest.json` |
| `<old-tree>` | the running tree, `b5fe833…` (full 40-hex tree ID, read from the drop-ins) |
| `<new-commit>`, `<new-tree>` | the reviewed `main` commit recorded at deploy time, and its tree (G1, section 3) |
| `<record-dir>` | a new root-only directory on the Controller guest for this redeploy's intents, receipts, snapshots, platform listings and the database backup, next to the database (`/var/lib/codex-controller/redeploy-<date>/`) |
| `<t8>` | the UTC start time of L8, as a Unix epoch |
| `<operator>` | the owner-named runtime operator for the Controller guest |

`DB` below means `/var/lib/codex-controller/controller.sqlite`, the
`--database` value of the Controller unit. `PAUSE` means the line
`Environment=CODEX_CONTROLLER_INTAKE_PAUSED=1` in the Controller's
`zz-controller-revival.conf` drop-in (a drop-in line, not an environment-file
key, so `systemctl show -p Environment` displays it; the value is not a
secret). The switch accepts exactly `1`/`true` (paused) and
unset/empty/`0`/`false` (open); any other value makes the Controller refuse to
start before its lock and SQLite.

## 1. Starting point

### 1.1 What runs (unit layout)

All four services on the Controller guest are enabled systemd units. The
revival lane did not replace the units; it overrode them with drop-ins:

| Unit | Drop-in that selects the build (owner:group mode) | Runs as | Environment files (in load order) |
| --- | --- | --- | --- |
| `codex-controller-v3.service` | `zz-controller-revival.conf` (root:root 0644): `ExecStart=<install-root>/<old-tree>/bin/codex-controller-v3 --listen <controller-listen> --database DB`; also `p28-session.conf` (root:root 0600) | root | `static.env` (0644), `proxmox.env` (0600), `k3s.env` (0600), `session.env` (0600), `<config-dir>/controller-live.env` (0600), all root:root |
| `codex-mcp-gateway.service` | `zz-controller-revival.conf` (root:root 0644): new `ExecStart` under `<install-root>/<old-tree>/bin/`, `InaccessiblePaths=/var/lib/codex-controller`, extra `UnsetEnvironment` of platform and model credentials | `codex-mcp` | `/etc/codex/mcp-gateway.env` (root:codex-mcp 0640), `<config-dir>/gateway-live.env` (root:root 0600) |
| `codex-task-ui-bff.service` | `zz-controller-revival.conf` (root:root 0644): new `ExecStart` under `<install-root>/<old-tree>/bin/` | `codex-ui` | `/etc/codex/task-ui-bff.env` (root:codex-ui 0640), `<config-dir>/ui-live.env` (root:root 0600) |
| `codex-mcp-tunnel.service` | none (not part of the build) | root | its own tunnel-client environment |
| `cloudflared.service` | none (not part of the build); remotely managed ingress | per its unit | its connector credential only |

This plan changes the build directory that the Controller and gateway
drop-ins name, adds the `PAUSE` line to the Controller drop-in, and, if the
owner chooses containment option (a) in G8, the Controller's
`<controller-listen>`. It changes no unit file, no environment file, no
principal and no credential.

### 1.2 Facts read live on 2026-12-04 (read-only)

- All four codex units active since the host reboot of 2026-11-19,
  `NRestarts=0`. Controller journal since then: only the start, the listen
  line and one authenticated read by the gateway principal. Latest task row
  and latest task event: 2026-11-10.
- Running binaries (sha256): Controller `769ce79f…`, gateway `9769188…`, UI BFF
  `fd72c8c3…`; they match the lane's receipts and the board's statement that
  they rebuild from tree `b5fe833`. The lane's build manifest records
  `go1.24.11`, `CGO_ENABLED=0`, flags `-mod=readonly -trimpath -buildvcs=false`,
  and the worker binary `codex-agentd` built from the same tree.
- Database: `PRAGMA user_version` is 0; the schema version is the
  `schema_migrations` ledger, which holds 1-20, 22, 23 (no 21). `journal_mode`
  is `delete`; no `-wal`/`-shm` files. 48 tables in `sqlite_master` (47 application
  tables plus SQLite's `sqlite_sequence`), 98 triggers. File
  root:codex-controller 0660.
- Rows: tasks CANCELLED 4, FAILED 1, PLANNED 15, SUCCEEDED 13; attempts
  CANCELLED 2, COMPLETED 13, CREATED 15, EXECUTION_FAILED 1; execution handles
  CANCELLED 1, RELEASED 2, SUCCEEDED 10, **UNKNOWN 10**; capacity claims
  **UNKNOWN 5**; release progress DONE/COMPLETED 13, **VERIFY_STOPPED/UNKNOWN 3**;
  execution maintenance 4 (all SETTLED/DONE); capacity admissions LEGACY 5,
  READY 2 (their attempts are CANCELLED and EXECUTION_FAILED);
  `execution_inputs` 2 (neither belongs to a pending attempt);
  `release_recovery_confirmations` 0. This is the settlement sheet's 18
  `UNKNOWN` rows, unchanged.
- The 17 pending execution specs (`ListPendingAttemptExecutionSpecs`) fall in
  five categories, listed in section 5.2 (P12). None has an `execution_inputs`
  row, a maintenance row or a validation result except as listed there.
- Sessions: 2 PROVISIONING sessions, 2 STARTING epochs, runtime bindings 1
  READY and 1 DELETED; 0 epochs match the startup conversion predicate, 0
  foreign-write marks, 0 bindings with a pending operation, 0 Session events.
- Migration 23 on the live database is the **older text**: the
  `execution_maintenance_identity` trigger has no `NEW.rowid IS NOT OLD.rowid`
  clause and the `execution_maintenance_binding` trigger does not exist (G2).
- All eight tables that migration 24 guards exist in the live database.
- Environment variable **names** read by this tree's Controller, gateway and
  UI BFF are identical to those of the running tree. `CODEX_TASK_RECOVERY_OPERATOR_TOKEN`
  is not configured, so the task-recovery routes answer 503 today.
  `CODEX_SESSION_OPERATOR_TOKEN` and the Session runtime and bootstrap
  configuration are set, so the Session operator routes
  (`/internal/v1/session-runtimes…`, which can provision Sessions through
  Proxmox) are enabled on the Controller listener.
- The gateway's effective `MCP_GATEWAY_DATABASE` is empty (the live drop-in
  file overrides the older file), so the gateway has no persistent database.
  Its listen address and the Controller URLs of the gateway and UI BFF are
  canonical loopback IP addresses. The Controller listens on **all
  interfaces** of its guest.
- Controller principals (names and scopes only): `gateway-service`,
  `ui-service` and `live-verifier` hold the task-write scopes; `live-readonly`
  holds `read` only.
- `cloudflared.service` on the guest is remotely managed: the ingress (which
  public names map to which local ports) is not visible in a local file.
- Worker naming: all 16 `release_progress.kube_node` values equal
  `capacity.DynamicHostname(vmid, generation)`; for every container in the
  worker range on Proxmox, `status/current` `name` equals the config
  `hostname`.
- Worker template: `<template-id>` is in the template range, is a template,
  and has one root disk (the lane-derived disk; the original was removed on
  2026-11-11).
- K3s: a GET of an absent Job with the K3s guest's admin client returns the
  typed `NotFound` status (group `batch`, kind `jobs`); `KUBERNETES_BASE_URL`
  is an `https` URL on the API server port with an empty path. Nodes: 1
  Ready, 4 NotReady (legacy). CoreDNS, local-path-provisioner and
  metrics-server carry the live `codex-control` toleration re-applied on
  2026-11-30 and their Pods are Running; the durable addon manifests of #196
  (`docs/runbooks/k3s-control-addons.md` on `main`) are **not** installed.
- Disk: the Controller guest root has about 25 GiB free.

### 1.3 What changes between the running tree and the deploy tree

- Store: migration 24 is new (18 `BEFORE` triggers, no table or row change).
  Migration 23's text was hardened in place on 2026-12-01 (`52a2847`); a
  database that already recorded 23 does not receive that hardening (G2).
  SQLite connections now use `_txlock=immediate`.
- Controller: the database path must be a plain filesystem path (no `?`,
  `file:` or `..`); the live value is. With `d872681`, the production Proxmox
  HTTP client has a 60 s per-exchange deadline (constant). With `2d2236a`,
  every Kubernetes request has a 30 s deadline (constant), Kubernetes
  `NotFound` counts as absence only with a typed, attributed `Status` body
  (an untyped 404 or a 403 is `UNKNOWN`), and cordon/delete receipts must
  carry the expected `apiVersion`. With `442e3dd`, `VerifyStopped` requires the
  Proxmox guest name to equal the expected worker hostname (F6), a refused
  dispatch is settled as EXECUTION_FAILED after its release, and a failed
  observation pass is retried instead of ending the loop.
- API and gateway (`d872681`): cancellation receipts carry `idempotency_key`
  and the new gateway refuses a keyed cancellation receipt without it or with
  another key; message receipts must carry the caller's `task_id` and a
  `created_at`; request bodies are parsed strictly; the gateway refuses every
  unspecified or ambiguous numeric listen address. **The gateway and the
  Controller are replaced together and rolled back together.**
- Intake pause switch (G7): with `PAUSE`, these routes answer
  `503 {"error":"intake_paused"}` (with `Cache-Control: no-store`) after
  authentication and before the body is read, so nothing is recorded and no
  idempotency key is consumed: `POST /v1/tasks`, `/v1/tasks/{id}/messages`,
  `/turns`, `/attempts`, `/dispatch`, `/retry`, and the Session operator
  routes create, `resume`, `replace`, `account/login` and `thread`. In the
  observation pass, the worker coordinator refuses to start an attempt at
  revision 0 (no target pin, health request, initial turn or `/start`); such
  attempts are counted as paused, not as errors. Still open: all reads
  (health, ready, status, task reads and the events stream), cancellation,
  attempt completion, the recovery, settlement and closure routes, routing
  state, Session stop/delete/reconcile and reads, and the observation pass's
  maintenance, collection and release of already started work. `GET
  /v1/health` reports `"intake":"paused"` or `"open"`; `GET /v1/status`
  (`read`) reports `"intake_paused"`; the start writes exactly one
  `controller intake PAUSED (...)` journal line. The gateway maps exactly that
  refusal to the tool error `intake_paused: Controller intake is paused;
  nothing was recorded` and never retries the POST.
- Worker side (`cmd/agentd`, `internal/agentd`, `internal/workerprotocol`,
  `internal/workerartifact`, `internal/repositorysource`,
  `internal/controllercustody`) changed since `b5fe833`. The worker image named
  by `KUBERNETES_WORKER_IMAGE` still carries the old `codex-agentd` (G4).
- UI BFF (`cmd/task-ui-bff`, `internal/safehttp`) and `ui/` are unchanged
  since `b5fe833`.

## 2. Gates before any live step

None of these is a live mutation, except where a gate itself names a live
step. The redeploy does not start until each is closed and recorded on the
board.

| Gate | Condition | Who |
| --- | --- | --- |
| G1 Deploy commit | The changes merge to `main` in this order, each reviewed and with green CI: the audit fixes #206 (store, `28ceb73`) through #211, which include the orchestrator, k3s and gateway/API fixes, the capacity fix (#210) and the custody fix (#211); then the integrated release PR (intake pause switch, settlement tool with its legacy task closure, migration 25); then this plan. `<new-commit>` is the reviewed `main` commit recorded at deploy time: signed, green CI on that exact commit, on GitHub with the Verified label, and containing every item of that list. If an item is missing, the redeploy waits; S1 exists only for the case the owner explicitly decides to deploy without the settlement tool. | orchestrator |
| G2 Migration 23 divergence | **OWNER decision**, recommended (B): migration 25 (implemented, in review; `GUARDMIG-NOTES.md`) drops and recreates `execution_maintenance_identity` with the rowid clause and creates `execution_maintenance_binding`, with the exact text of the current migration 23, reading and writing no row. 4.2 lists its read-backs. (A) deploying without it leaves both guards absent from the live schema. | owner |
| G3 Worker naming (F6) | P6 passes. A guest that a claim or release row names with a `status/current` name different from its expected hostname blocks the redeploy: every release of it would stop at `VERIFY_STOPPED`. | operator, read-only |
| G4 Worker image and template | **OWNER decision** on the order. The redeploy itself starts no worker. Before S9 (first execution): a worker image built from `<new-commit>` is activated by digest (`KUBERNETES_WORKER_IMAGE`) as its own live step, and the template `<template-id>` is read back (template flag, one root disk, the disk the image activation expects). The board's rule stands: the template is not rebuilt while it is unknown which template the Controller clones; this plan confirms it is `<template-id>` by configuration but does not rebuild it. | owner |
| G5 Runtime operator and window | The owner names `<operator>`, confirms nothing else touches the Controller guest, the gateway, the UI or K3s during the window (no K3s restart or upgrade in the window), and confirms the steps one by one. | owner |
| G6 Credentials for verification | **OWNER.** L9-L12 use the read-only principal, the `live-verifier` principal (probe submission only) and the gateway bearer credential, all already on the guest, without printing them; P8b uses the Controller's Kubernetes credential and P16 the Controller's Proxmox token, both for read-only GETs on the Controller guest. | owner |
| G7 Intake pause switch | `<new-commit>` contains the approved switch (`INTAKEPAUSE-NOTES.md`): its route classification test fails on any unclassified mutating route, and its tests show each gated route refusing with no state change and the open routes working while paused. The rehearsal (section 6) re-proves it on a copy of the live database. | orchestrator |
| G8 Hold containment and credential inventory | **OWNER.** (1) The owner reads the Cloudflare connector's remotely managed ingress (Cloudflare Zero Trust tunnel configuration) and confirms it maps only to the UI BFF's loopback port; the operator may cross-check privately with `journalctl -u cloudflared -o cat \| grep -m1 'Updated to new configuration'` and record only the list of local ports, never names. (2) The owner confirms the credential inventory in 7.2 and states whether any off-guest holder of a task-write or Session-operator credential exists. (3) The owner chooses one containment for the Controller listener while `PAUSE` is the main control: (a, recommended) bind `<controller-listen>` to loopback in the L7 drop-in (the gateway and UI BFF already use loopback URLs); (b) a temporary guest firewall rule; (c) a written statement that no off-guest holder exists. | owner |
| G9 Cluster DNS | **OWNER-informed.** Either the durable addon manifests of #196 are rolled out first as their own step (with that runbook's rehearsal), or P14 reads back the live toleration on all three addons immediately before L8 and again before S9. | owner |
| G10 Rehearsal | Section 6a passes before the window (or, if 6a was not run or its conditions in 6a.5 no longer hold, section 6 passes in the window): the new build, run for a fixed time on a copy of the backed-up database with no reachable platform, writes nothing except the migrations, attempts no platform connection, and refuses every intake probe. | operator |

## 3. Build and artifacts

On the build host (no platform credentials), in a fresh exact checkout of
`<new-commit>`:

```sh
git verify-commit <new-commit>
git status --porcelain            # must be empty
git rev-parse <new-commit>^{tree} # record as <new-tree>
go version                        # record; the running build used go1.24.11
export CGO_ENABLED=0 GOOS=linux GOARCH=amd64
for c in controller:codex-controller-v3 mcp-gateway:codex-mcp-gateway \
         task-ui-bff:codex-task-ui-bff agentd:codex-agentd; do
  go build -mod=readonly -trimpath -buildvcs=false -o "out/bin/${c#*:}" "./cmd/${c%%:*}"
done
sha256sum out/bin/*
git archive --format=tar <new-commit> | sha256sum   # source archive digest
```

Build a second time in another empty directory and require byte-identical
binaries. Write `out/manifest.json` with the same keys the running build's
manifest uses (`tree`, `go_version`, `CGO_ENABLED`, `flags`, `files` with
sha256, `ui_files`, `ui_source_tree`). Record `<new-commit>`, `<new-tree>`, the
go version, the four binary hashes, the archive digest and the manifest
digest.

UI: `ui/` is unchanged since `b5fe833`; the UI files are copied from
`<install-root>/<old-tree>/ui/` into the new directory and compared with
`ui_files`. If `<new-commit>` changes `ui/`, build with
`npm --prefix ui ci --no-audit --no-fund` and `npm --prefix ui run build` and
record the hashes.

UI BFF: if the rebuilt `codex-task-ui-bff` equals the running `fd72c8c3…`, it
is not replaced (its drop-in keeps naming the old tree, including
`TASK_UI_STATIC_DIR`). If it differs, the redeploy still leaves the UI BFF on
the old build (it stays stopped until S11 anyway), and replacing it becomes its
own drop-in step before S11 with the same intent/read-back/abort rules; the
difference is recorded and explained first.

`codex-agentd` is not installed on the Controller guest; it is the input to
the worker image (G4).

Transfer: one archive of `out/` with its sha256 recorded before transfer and
read back after transfer on the guest.

## 4. Database and platform evidence

### 4.1 Backup

The backup is taken with the Controller stopped (L5). With
`journal_mode=delete` and the Controller stopped, the database file is
complete on its own once no hot journal exists:

```sh
test ! -e DB-journal && test ! -e DB-wal          # abort if either exists
cp --preserve=mode,ownership,timestamps DB <record-dir>/pre-redeploy.sqlite
sha256sum DB <record-dir>/pre-redeploy.sqlite       # must be equal
sqlite3 -readonly <record-dir>/pre-redeploy.sqlite 'PRAGMA integrity_check; PRAGMA foreign_key_check;'
```

Expected: equal hashes, `ok`, no foreign-key rows. This file is the restore
point for R1 (section 9) and the source of the `pre-stop` snapshot. It is
retained (never deleted without the owner). **OWNER option:** keep a second
copy off the guest, `pct pull <controller-ctid> <record-dir>/pre-redeploy.sqlite
<host-private-dir>/pre-redeploy.sqlite` into a root-only directory on the
Proxmox host, with the sha256 read back on both sides (the file holds private
task data; the guest's storage does not support container snapshots).

### 4.2 Migrations that will run

The store migrates on open, inside one SQLite transaction, applying every
version in `schemaMigrations` whose number is not in `schema_migrations`.
Unknown extra versions in the ledger are ignored. A migration failure rolls
back the whole transaction; the Controller then refuses to start (`open
controller store: apply migration …`) and the database stays at its previous
version.

- On the live database (1-20, 22, 23 recorded) the base tree applies **only
  version 24**: 18 `BEFORE` triggers on `session_runtime_bindings` (3),
  `session_runtime_replacements` (2), `session_epochs` (3), `sessions` (2),
  `session_bootstrap_checkpoints` (3), `session_op_settlements` (1),
  `session_runtime_binding_history` (1) and `task_events` (3). No table,
  column or row changes. Version 21 does not exist; version 23 is not re-run.
- With G2-B, **version 25** runs next in the same transaction: `DROP TRIGGER
  IF EXISTS` and `CREATE TRIGGER` for `execution_maintenance_identity` (now
  with the rowid clause) and `execution_maintenance_binding` (new). Net effect
  on the live database: one more trigger, one trigger text replaced, no row
  read or written.
- Confirm the set from `<new-commit>` before the window: version 24 is
  registered as a literal and version 25 through a named constant, so check
  both: `grep -o 'Version: 24' internal/store/sqlite.go` prints one line,
  `grep -n 'Version: migration25Version' internal/store/sqlite.go` prints one
  line, and `grep -n 'migration25Version = 25' internal/store/migration25.go`
  prints one line. If the constant's value was changed at integration, use
  that number below.

Read-back before the stop (P5) and after the first start (L8, and on the
rehearsal copy); the values before deployment are the live values of
2026-12-04, the digests are from `GUARDMIG-NOTES.md` (sqlite3 3.46.1, which
the guest runs; each digest covers the stored text plus the newline sqlite3
prints):

```sh
sqlite3 -readonly DB "SELECT group_concat(version) FROM (SELECT version FROM schema_migrations ORDER BY version);"
# before: 1,...,20,22,23            after: 1,...,20,22,23,24,25
sqlite3 -readonly DB "SELECT count(*) FROM sqlite_master WHERE type='trigger' AND name IN ('srb_no_replace_insert','srb_no_replace_update','srb_fenced_no_delete','srr_no_replace_insert','srr_no_replace_update','se_no_replace_insert','se_no_replace_update','se_fenced_no_delete','sessions_no_replace_insert','sessions_no_replace_update','sbc_no_replace_insert','sbc_no_replace_update','sbc_unknown_no_delete','sos_no_replace_rowid','srbh_no_replace_insert','te_append_only_delete','te_append_order_update','te_append_order_insert');"
# before: 0                         after: 18 (the 18 migration-24 triggers, by name)
sqlite3 -readonly DB "SELECT count(*) FROM sqlite_master WHERE type='trigger' AND sql LIKE '%schema24%';"
# before: 0                         after: 17 (sos_no_replace_rowid raises a 'schema17: ...'
#                                   message, so only 17 of the 18 carry 'schema24')
sqlite3 -readonly DB "SELECT name FROM sqlite_master WHERE type='trigger' AND tbl_name='execution_maintenance' ORDER BY name;"
# before: identity, no_delete, no_replace (3 lines)
# after:  execution_maintenance_binding, execution_maintenance_identity,
#         execution_maintenance_no_delete, execution_maintenance_no_replace (4 lines)
sqlite3 -readonly DB "SELECT instr(sql,'NEW.rowid IS NOT OLD.rowid')>0 FROM sqlite_master WHERE type='trigger' AND name='execution_maintenance_identity';"
# before: 0                         after: 1
sqlite3 -readonly DB "SELECT sql FROM sqlite_master WHERE type='trigger' AND name='execution_maintenance_identity';" | sha256sum
# before: 55d6d78d5891ae09be586972022b93f01091e1e8bf0b126206e4f59e9569becd
# after:  527fae04a08aa73299c59e60668b5172d3ad7904771edd667dbcf995ed431eb4
sqlite3 -readonly DB "SELECT sql FROM sqlite_master WHERE type='trigger' AND name='execution_maintenance_binding';" | sha256sum
# before: e3b0c44298fc1c149afbf4c8996fb92427ae41e4649b934ca495991b7852b855 (absent)
# after:  49ebca50f7ae2f966d12f375c4ccd8e8cab2a23582e24c45b7d50c36b1258b50
sqlite3 -readonly DB "SELECT count(*) FROM sqlite_master WHERE type='trigger';"
# before: 98                        after: 98 + 18 (v24) + 1 (v25 binding) = 117
sqlite3 -readonly DB "SELECT state, cleanup_state, count(*) FROM execution_maintenance GROUP BY 1,2;"
# before and after: SETTLED|DONE|4
sqlite3 -readonly DB "PRAGMA integrity_check;"
# ok
```

Without G2-B (option A) the expected values are: ledger ending `23,24`, 3
maintenance triggers, `instr` 0, the "before" digests, 18 migration-24
triggers by name (17 with a `schema24` message) and 116 triggers.

Every "before" and "after" value above was re-derived on 2026-12-05 on
scratch databases on the build host (not live), with sqlite3 3.46.1: an
empty database created by the running tree's store (`b5fe833`, old
migration 23), copied, then opened once by the store of `main`, and a
fresh database created by `main` alone. Before: ledger to 23, 48 tables,
98 triggers, 0 migration-24 names, 0 `schema24` messages, 3 maintenance
triggers, `instr` 0, identity digest `55d6d78d…becd`, binding absent. After
(both databases): ledger to 25, 48 tables, 117 triggers, 18 migration-24
names, **17** `schema24` messages, 4 maintenance triggers, `instr` 1,
identity `527fae04…1eb4`, binding `49ebca50…8b50`; the data dump differs only
by `INSERT INTO schema_migrations VALUES(24);` and `(25);`. All held except
the earlier `schema24` count of 18, corrected above. (The live database's
"before" values were also read live on 2026-12-04: 98 triggers, 48 tables,
the same identity digest.)

### 4.3 Table snapshot

Each table's row count and the sha256 of its rows, read in one read
transaction per table, waiting for a concurrent writer instead of failing:

```sh
snap() {  # $1 = database file, $2 = label
  for t in $(sqlite3 -readonly -cmd '.timeout 5000' "$1" "SELECT name FROM sqlite_master WHERE type='table' AND name NOT LIKE 'sqlite_%' ORDER BY name"); do
    if sqlite3 -readonly -cmd '.timeout 5000' "$1" "SELECT 1 FROM sqlite_master WHERE name='$t' AND sql LIKE '%WITHOUT ROWID%'" | grep -q 1; then
      o=$(sqlite3 -readonly -cmd '.timeout 5000' "$1" "SELECT group_concat(cid+1) FROM pragma_table_info('$t')")
    else o=rowid; fi
    out=$(sqlite3 -readonly -csv -cmd '.timeout 5000' "$1" "BEGIN; SELECT count(*) FROM \"$t\"; SELECT * FROM \"$t\" ORDER BY $o; COMMIT;")
    printf '%s %s %s\n' "$t" "$(printf '%s\n' "$out" | head -1)" "$(printf '%s\n' "$out" | sha256sum | cut -d' ' -f1)"
  done > <record-dir>/snapshot-$2.txt
}
```

`pre-stop` is taken from `<record-dir>/pre-redeploy.sqlite` (the database as
the old Controller left it), so no write can fall between the snapshot and the
stop. "Only the migrations" means: the snapshot differs from `pre-stop` in
`schema_migrations` alone (one row more per new version), and the trigger
count changed as in 4.2.

### 4.4 Platform record read-back

The Controller journal does not log Proxmox or Kubernetes calls, so platform
effects are read from the platform's own records. Run before L4 (labelled
`pre-stop`) and after L8, L12 and before any R1 restore (labelled by step):

```sh
# Proxmox host: node task log since <t8>; any task on a worker or Session VMID
pvesh get /nodes/<pve-node>/tasks --source all --since <t8> --limit 1000 --output-format json \
 | python3 -c 'import json,sys
r=[t for t in json.load(sys.stdin) if str(t.get("id","")).isdigit() and (3000<=int(t["id"])<=3899 or 4000<=int(t["id"])<=4999)]
print("tasks_in_worker_or_session_range", len(r)); [print(t["type"], t["status"] if "status" in t else "running") for t in r]'
# Proxmox host: guests present in the worker and Session ranges
pvesh get /cluster/resources --type vm --output-format json \
 | python3 -c 'import json,sys; print(sorted(r["vmid"] for r in json.load(sys.stdin) if 3000<=r["vmid"]<=3899 or 4000<=r["vmid"]<=4999))' \
 > <host-private-dir>/guests-<label>.txt
# K3s guest: Jobs, Pods and Nodes
pct exec <k3s-ctid> -- /usr/local/bin/k3s kubectl -n <worker-namespace> get jobs,pods -o name | sort > <host-private-dir>/k8s-objects-<label>.txt
pct exec <k3s-ctid> -- /usr/local/bin/k3s kubectl get nodes -o name | sort > <host-private-dir>/k8s-nodes-<label>.txt
```

`--source all` includes running tasks (the default `archive` lists only
finished ones). A stop or start of a guest that already exists changes no
guest listing; it shows only in this task list.

Expected at every point before S3: `tasks_in_worker_or_session_range 0`, and
the guest, object and node listings equal to `pre-stop`. These listings hold
VMIDs and object names: they stay in the operator's private directory and
only their equality and counts are recorded in receipts.

## 5. What the new build's background work does to the current rows

### 5.1 Background work in `<new-commit>`

At start the Controller runs, in this order, before it serves requests:
`store.Open` (migrations), `PrepareSessionStartup` (store only), then assembly,
then one goroutine: `ObservationLoop.Run` every 5 s, whose pass is
`ExecutionMaintenance.RunOnce` (with `RetainLegacyTerminalMaintenance`, then
every pending maintenance row) followed by `ObserveAndCompleteStored` for each
pending execution spec. There is no separate release or capacity loop:
release steps, `settleExecutionBeforeRelease` and the released-unstarted path
of `442e3dd` run only inside that pass or inside API handlers. With `PAUSE`,
the pass's only path that starts worker work (the coordinator's initial turn
for an attempt at revision 0) is refused and counted as paused; none of the
17 current specs reaches it (no `execution_inputs` row). Per-attempt
errors of a pass go into its report and are **not logged**; only a failure of
the whole pass is logged (and, with `442e3dd`, retried). The settlement and
closure operations run only when their operator routes are called (S3, S4). Session runtime code runs
only from operator routes.

| Work | Condition to act (write or platform call) | Current live input | Outcome on current rows |
| --- | --- | --- | --- |
| `PrepareSessionStartup` | a foreign-write mark; a STARTING tip epoch with a thread-start intent and no thread, stray thread or login fence; a binding with a pending operation; a Session bootstrap checkpoint in status INTENT (startup turns it into UNKNOWN) | 0, 0, 0, 0 (P13; checkpoints are COMPLETE 48, UNKNOWN 7) | reads only |
| `RetainLegacyTerminalMaintenance` | an attempt CANCELLED, PROVIDER_FAILED, EXECUTION_FAILED or VALIDATION_FAILED with no maintenance row and either a claim or an unfinished release row | 0 | inserts nothing |
| Pending maintenance | a maintenance row not SETTLED, or SETTLED without terminal record or with a claim | 4 rows, all SETTLED/DONE | none pending |
| Pending specs, see 5.2 | per category | 17 specs | per category |

### 5.2 The 17 pending execution specs (P12)

`ListPendingAttemptExecutionSpecs` returns attempts not in a terminal failure
state that are either not COMPLETED, or COMPLETED with a claim, an open
RELEASE operation or no DONE release. Live categories:

| # | Attempt | Claim | Handle | Release | `execution_inputs` | Validation result | Admission | Count | Path in the pass and why it stops |
| --- | --- | --- | --- | --- | --- | --- | --- | --- | --- |
| K1 | COMPLETED | none | UNKNOWN, empty op | VERIFY_STOPPED/UNKNOWN | 0 | 1 | none | 2 | completion exists: `FinalizeAttemptSuccess` returns early (attempt COMPLETED, task SUCCEEDED, no write); `releaseCompletedAttempt` requires result custody (`GetGitRef`, `VerifyResultCustody`, local reads); if that passes, `settleExecutionBeforeRelease` calls `Reconcile`, which for an `UNKNOWN` handle with no operation kind returns `ErrUnknownUnresolved` before any platform call. No release step is reached. |
| K2 | CREATED | UNKNOWN | none | none | 0 | 0 | LEGACY | 5 | no completion: `ObserveAndComplete` -> controlled `Observe` -> `GetExecutionHandle` not found -> error. No platform call. |
| K3 | CREATED | none | UNKNOWN, empty op | none | 0 | 0 | none | 7 | `Observe`: handle not released -> coordinator `Observe` -> `ensureStarted` -> `GetExecutionInput` not found -> `ErrWorkerControl`. No Job GET, no write. |
| K4 | CREATED | none | none | VERIFY_STOPPED/UNKNOWN | 0 | 0 | none | 1 | as K2 (no handle). The released-unstarted path of `442e3dd` needs an `execution_inputs` row with no Job, Pod or seal and no maintenance row besides a release row past NONE: no input row, so it does not act. |
| K5 | CREATED | none | none | none | 0 | 0 | none | 2 | as K2. |

So, by source reading of `<new-commit>` (to be repeated by the reviewer of
that exact commit), the pass makes no write, no Kubernetes request and no
Proxmox request on today's rows, and its per-attempt errors are silent. The
old build has run the same pass for 15 days without a row change. The
`2d2236a` change to untyped 404s is not reached because no Job GET happens.
This argument holds only for these categories: P12 must show exactly them,
and the rehearsal (section 6) is the evidence that decides.

After S3 (settlement) and S4 (closure), K1-K5 change: the settled
handles become RELEASED, the claims and LEGACY admissions disappear, the
release rows become DONE/COMPLETED, and the 13 closed tasks' attempts become
CANCELLED (no longer pending). K5's two bare PLANNED tasks have no legacy row
and are not closable by the tool; S4b cancels them through the normal
cancellation route, after which P12 returns no rows. Each S step re-runs P12 and the 5.1 predicates and records the new
categories before the next step.

## 6. Rehearsal on a copy (L6b, before L7)

Purpose: run the exact new binary against a copy of the backed-up database
for a fixed time with every platform endpoint unreachable, and prove that the
only writes are the migrations, that no platform connection is attempted, and
that `PAUSE` refuses every intake path. It runs on the Controller guest inside
a private network namespace, after L6 (binary staged) and before L7 (drop-ins
changed), while the old services are stopped. It uses no live credential.
When the online rehearsal (6a) passed on the same `<new-commit>` and the P5
row counts are unchanged at window time (6a.5), this in-window rehearsal is
optional and only confirmatory; otherwise it is mandatory.

1. Layout (root 0700): `<record-dir>/rehearsal/{db,etc,custody,source,run}`.
   `cp <record-dir>/pre-redeploy.sqlite <record-dir>/rehearsal/db/controller.sqlite`;
   its sha256 equals the backup's.
2. Rehearsal configuration in `<record-dir>/rehearsal/etc/` (root:root 0600,
   one link), built by key name, never by printing values:
   - `controller.env`: every key of the live Controller environment files
     (P3) except credentials, copied with a filter that drops
     `PROXMOX_TOKEN`, `SESSION_PROXMOX_TOKEN`, `KUBERNETES_TOKEN`,
     `CODEX_SESSION_OPERATOR_TOKEN`, `CODEX_TASK_RECOVERY_OPERATOR_TOKEN`,
     `CODEX_ROUTING_STATE_TOKEN` and the `SESSION_BOOTSTRAP_*`/`SESSION_SSH_*`
     keys; then these overrides:
     `PROXMOX_BASE_URL=https://127.0.0.1:18006`,
     `KUBERNETES_BASE_URL=https://127.0.0.1:16443`, distinct fixed dummy
     values for `PROXMOX_TOKEN`, `SESSION_PROXMOX_TOKEN`, `KUBERNETES_TOKEN`,
     `SESSION_BOOTSTRAP_ENABLED=false`, a fresh random
     `CODEX_SESSION_OPERATOR_TOKEN` (held only in the run script),
     `CODEX_CONTROLLER_EXECUTION_CONFIG` and `CODEX_CONTROLLER_PRINCIPALS_FILE`
     pointing at the rehearsal files, and
     `CODEX_CONTROLLER_INTAKE_PAUSED=1`.
   - `execution.json`: the live execution config's shape with every path
     moved into the rehearsal directory, a fresh 32-byte master key file
     (`head -c 32 /dev/urandom`), the live `key_id`, and a source policy that
     names one placeholder repository (`https://example.invalid/r.git`).
   - `principals.json`: `rehearsal-writer` (all task-write scopes) and
     `rehearsal-reader` (`read`), each with the SHA-256 of a fresh random
     token held only in the run script.
3. Recorder: a short Python script, started inside the namespace, that
   listens on 127.0.0.1:18006 and 127.0.0.1:16443, appends one line (UTC time,
   port) per accepted connection to `run/connections.log` and closes the
   connection. Any line is an attempted platform call.
4. Run (one submission):

   ```sh
   unshare --net sh -c '
     ip link set lo up
     python3 <record-dir>/rehearsal/run/recorder.py & r=$!; sleep 1
     set -a; . <record-dir>/rehearsal/etc/controller.env; set +a
     timeout 180 <install-root>/<new-tree>/bin/codex-controller-v3 \
       --listen 127.0.0.1:18081 --database <record-dir>/rehearsal/db/controller.sqlite \
       > <record-dir>/rehearsal/run/controller.log 2>&1 & c=$!
     sleep 20; sh <record-dir>/rehearsal/run/probes.sh > <record-dir>/rehearsal/run/probes.log 2>&1
     wait "$c"; kill "$r"; wait "$r"'
   ```

5. `probes.sh` (inside the namespace, tokens from the run script):
   `GET /v1/health` 200 with `"intake":"paused"`; ready 200;
   `rehearsal-reader` `GET /v1/status` has `"intake_paused":true` and
   `GET /v1/tasks` returns 33 tasks; with `rehearsal-writer`, each with a
   complete valid body: `POST /v1/tasks` (new idempotency key),
   `POST /v1/tasks/<legacy PLANNED task>/dispatch`, `/retry`, `/attempts`,
   `/messages`, `/turns`; with the rehearsal Session operator token:
   `POST /internal/v1/session-runtimes`. Expected: each answers
   `503 {"error":"intake_paused"}`; the reader's `POST /v1/tasks` answers 403
   (authentication before the pause). The legacy task is chosen from the copy
   at run time and named only in the private log.
6. Evaluation, started only after the Controller (`timeout`, 180 s, about 36
   passes) and then the recorder have exited, so `connections.log` is
   complete:
   `snap <record-dir>/rehearsal/db/controller.sqlite rehearsal` against
   `pre-stop`: only the migrations (4.3); 4.2 read-backs on the copy;
   `connections.log` empty; `controller.log` shows the listen line, exactly
   one `controller intake PAUSED (...)` line and no `open controller store`
   error; every probe as expected; the new idempotency key appears in no
   table of the copy. The build reports neither the worker VMID range nor
   the custody settings in its log or health; their check in the rehearsal
   is that the start succeeds: an out-of-range configuration would end the
   start with `invalid Proxmox configuration: proxmox dynamic VMID range must
   be exactly the worker range 3000-3899`, and an invalid custody
   configuration with `invalid private Controller execution configuration`.

Pass: all of step 6. Fail: the window stops here (R0); the rehearsal
directory is kept for analysis. The copy is never used for anything else.

Limits: the rehearsal has no Session bootstrap configuration (bootstrap paths
need the live SSH material), so Session bootstrap code is not exercised; it
runs only from operator routes, which `PAUSE` refuses for creation. The
rehearsal's fresh master key differs from the live one; only the two
non-pending `execution_inputs` rows reference a key, and no pending path reads
them.

## 6a. Online rehearsal before the window (no live change)

Purpose: the same proof as section 6 (the exact new Controller binary, run
for a fixed time on a copy of the live database with every platform endpoint
unreachable, writes nothing but the migrations, attempts no platform
connection and refuses every intake probe), obtained **before** any window
while the live Controller, gateway and UI keep running untouched. Nothing is
written under a live path; no live unit, drop-in, environment file,
principal or credential changes; no live credential is used for any request,
and the rehearsal process cannot read one (the sandbox hides them).

Placeholders used only here:

| Placeholder | Meaning |
| --- | --- |
| `<rh>` | the rehearsal directory on the Controller guest, `/root/controller-rehearsal-<date>` (root 0700), outside `<install-root>` and outside the live database directory |
| `<host-stage>` | a root 0700 staging directory on the Proxmox host, `/root/controller-rehearsal-<date>-stage` |
| `<unit>` | the transient unit name, `controller-rehearsal-<date>` (distinct from every live unit) |
| `<execution-config>` | the value of `CODEX_CONTROLLER_EXECUTION_CONFIG` (a path, read by key in P4) |
| `pve.sh` | the operator's host-shell wrapper: one fresh root shell on the Proxmox host per call, stdin passed through, about 115 s per call; anything longer runs detached and is polled |

Every step: intent line appended to `<rh>/evidence/intent.log` (from R1 on;
R0's intent goes to the operator's private log), one submission, read-back,
receipt line; an unclear outcome is read back, never resubmitted. Each step
needs the owner's confirmation like any live step, although none changes the
live side. Every script the operator runs is written out in 6a.2 and 6a.3
and is checked with `bash -n` / `python3 -m py_compile` on the build host
before R1; the scripts are pushed with `pct push … --perms 0700 --user 0
--group 0` and their sha256 is compared with the build host's.

### 6a.1 Steps

| Step | Intent | Single submission | Read-back | Abort |
| --- | --- | --- | --- | --- |
| R0 | Create the rehearsal directory | `pve.sh 'pct exec <controller-ctid> -- install -d -m 0700 -o root -g root <rh> <rh>/db <rh>/etc <rh>/bin <rh>/run <rh>/custody <rh>/source <rh>/evidence'` | `stat -c '%U:%G %a %n'` on each: root:root 0700; all empty | none needed; stop |
| R1 | Install the scripts and record the live side (read-only) | push `live-proof.sh`, `assemble.py`, `recorder.py`, `probes.py`, `run.sh`, `evaluate.py` into `<rh>/run`; then `pve.sh 'pct exec <controller-ctid> -- sh -c "sha256sum <rh>/run/*; sh <rh>/run/live-proof.sh > <rh>/evidence/live-before.txt"'` | script hashes equal the build host's; `live-before.txt` holds, for the three services, `MainPID`, `NRestarts`, the process start ticks (field 22 of `/proc/<pid>/stat`) and `sha256sum /proc/<pid>/exe`; for `DB`: size, mtime and sha256, and no `-journal`/`-wal`/`-shm`; the entry count and the sha256 of the sorted name list of the live database directory | stop |
| R2 | Copy the live database by the SQLite online backup, read-only on the live side | `pve.sh 'pct exec <controller-ctid> -- sh -c "test ! -e DB-journal && test ! -e DB-wal && umask 077 && sqlite3 -init /dev/null -readonly DB \".backup <rh>/db/before.sqlite\" && cp --preserve=mode <rh>/db/before.sqlite <rh>/db/controller.sqlite && sha256sum <rh>/db/before.sqlite <rh>/db/controller.sqlite"'` | equal hashes; on `before.sqlite` (`sqlite3 -init /dev/null -readonly`): `PRAGMA integrity_check` = `ok`, `PRAGMA foreign_key_check` empty, ledger 1-20,22,23, 98 triggers, 48 `sqlite_master` tables (47 plus `sqlite_sequence`), and the P5 row counts of section 1.2; then `live-proof.sh` again into `live-after-copy.txt`, identical to `live-before.txt` | delete nothing on the live side (nothing was written there); keep the copy for analysis; stop |
| R3 | Bring the exact binary to the rehearsal directory, never to `<install-root>` | on the build host (section 3 build of `<new-commit>`, hash `H` recorded): `cat out/bin/codex-controller-v3 \| pve.sh 'install -d -m 0700 <host-stage> && cat > <host-stage>/codex-controller-v3 && sha256sum <host-stage>/codex-controller-v3'`; then `pve.sh 'pct push <controller-ctid> <host-stage>/codex-controller-v3 <rh>/bin/codex-controller-v3 --perms 0700 --user 0 --group 0 && pct exec <controller-ctid> -- sha256sum <rh>/bin/codex-controller-v3'` | `H` on the build host, on the host stage and in `<rh>/bin`, all equal | stop; the files stay inert |
| R4 | Assemble the throwaway configuration inside the guest | `pve.sh 'pct exec <controller-ctid> -- python3 <rh>/run/assemble.py <rh> <execution-config> <install-root>'` | exit 0; it prints only key **names** (copied, generated, live keys ignored, drop-in keys) and the hidden-path list; `stat` shows every file in `<rh>/etc` root:root 0600 with one link; `custody` and `source` root 0700 and empty | stop; R7 deletes `<rh>/etc` |
| R5 | Run the rehearsal Controller isolated, paused, for a fixed time (detached) | `pve.sh 'pct exec <controller-ctid> -- sh -c "test \$(systemctl --version \| sed -n \"1s/^systemd \([0-9]*\).*/\1/p\") -ge 257 && test -s <rh>/etc/hidden-paths.txt && systemd-run --unit=<unit> --collect --property=PrivatePIDs=yes --property=RemainAfterExit=yes --property=EnvironmentFile=<rh>/etc/controller.env --property=PrivateNetwork=yes --property=RestrictAddressFamilies=\"AF_INET AF_INET6 AF_NETLINK\" --property=PrivateTmp=yes --property=ProtectSystem=strict --property=ReadWritePaths=<rh> --property=TemporaryFileSystem=/root:ro --property=BindPaths=<rh> --property=NoNewPrivileges=yes --property=CapabilityBoundingSet= --property=UMask=0077 \$(sed \"s|^|--property=InaccessiblePaths=-|\" <rh>/etc/hidden-paths.txt) --property=WorkingDirectory=<rh>/run /bin/sh <rh>/run/run.sh"'` | poll every 30 s with `pve.sh 'pct exec <controller-ctid> -- sh -c "systemctl show <unit> -p ActiveState -p SubState -p ExecMainStatus; cat <rh>/run/status.txt 2>/dev/null"'` until `status.txt` ends with `done` (about 210 s). If `done` is missing after 300 s, or the unit is gone or `failed` without `done` (with `--collect` a failed unit disappears), the run has failed: stop polling and go to R6 (which then reports the failures) and R7 | if the pre-checks fail (systemd older than 257, which lacks `PrivatePIDs`, or an empty hidden-path list), `systemd-run` is not called and nothing starts; otherwise `pve.sh 'pct exec <controller-ctid> -- sh -c "systemctl stop <unit>; systemctl reset-failed <unit>"'`; read back `LoadState=not-found`; evaluate what exists; stop |
| R6 | Evaluate (read-only on the copies) | `pve.sh 'pct exec <controller-ctid> -- python3 <rh>/run/evaluate.py <rh> <unit>'` (6a.3) | every check of 6a.3; the last line is `REHEARSAL PASS` | the rehearsal fails: no window is scheduled until the cause is found |
| R7 | Clean up and prove the live side unchanged | `pve.sh 'pct exec <controller-ctid> -- sh -c "systemctl stop <unit> 2>/dev/null; systemctl reset-failed <unit> 2>/dev/null; rm -f <rh>/etc/controller.env <rh>/etc/probe-auth.env <rh>/etc/master.bin <rh>/etc/principals.json; sh <rh>/run/live-proof.sh > <rh>/evidence/live-after.txt; ls -la <rh> <rh>/etc <rh>/db <rh>/evidence"'` | `systemctl show <unit> -p LoadState` = `not-found`; the four files absent; `live-after.txt` identical to `live-before.txt`; what remains is listed in 6a.4 | report; nothing on the live side to undo |

Why R2 changes nothing on the live side: `sqlite3 -readonly` opens `DB`
read-only, and `.backup` copies it through the SQLite online-backup
interface into the destination file only. With `journal_mode=delete` and no
WAL, a read-only reader takes only a shared lock on the database file for
the duration of its read transaction (here the copy of about 0.7 MB, a few
milliseconds); it never creates a rollback journal, `-wal` or `-shm` file, so
nothing appears in the live directory. The only effect on the live
Controller is that a write starting during those milliseconds would wait
(its `busy_timeout` is 5 s); the live Controller has written nothing since
2026-11-10. The precondition (no `-journal`/`-wal`) matters: a hot journal
would need a writer to roll back, which a read-only connection refuses, and
the step then stops. `-init /dev/null` keeps any `~/.sqliterc` out. The live
Controller's own instance lock (`flock` on `controller.lock` and on the
database inode) is a different lock type and is neither taken nor needed by
`sqlite3`.

Isolation of R5, and what it rests on:

- Network: `PrivateNetwork=yes` gives the unit a new network namespace with
  only `lo`; `RestrictAddressFamilies` allows only IPv4, IPv6 and netlink
  sockets (no Unix sockets, so no D-Bus or other local service). The live
  Controller's listener, the Proxmox and Kubernetes APIs and every other host
  are unreachable. `run.sh` first requires the link list to be exactly `lo`
  (an empty or unreadable list also fails) and exits 90 otherwise, before
  anything else starts. The guest is a privileged container with
  `nesting=1`; that `PrivateNetwork` works there is proven by that check.
- Files: `ProtectSystem=strict` makes the file system read-only except
  `ReadWritePaths=<rh>`; `TemporaryFileSystem=/root:ro` replaces the root
  user's home with an empty read-only directory, into which only `<rh>` is
  bound back (`BindPaths=<rh>`), so nothing else under `/root` is visible;
  `InaccessiblePaths` hides every path in `<rh>/etc/hidden-paths.txt`: the
  live database directory (database, lock, backups, custody, source), the
  live install root, `/etc/codex-controller` (which contains `<config-dir>`),
  `/etc/codex`, `/etc/cloudflared`, `/etc/ssh`, and, added by `assemble.py`
  from the live configuration, the directories of the live execution config,
  principals file, master key file and source policy, and the Session SSH
  material, artifact and backup roots. `assemble.py` adds every such
  directory that the fixed list does not already cover, and stops if one of
  them is too broad to hide (`/`, `/etc`, `/root`, `/usr`, `/var`,
  `/var/lib`, `/home`). The rehearsal process therefore cannot open the live
  database or lock, read a live credential file or execute a live binary.
- Processes: `PrivatePIDs=yes` (systemd 257 or newer; the guest runs 259)
  puts the unit in its own PID namespace, so it cannot see or signal the
  live Controller or any other guest process. systemd ignores the setting
  if the kernel lacks PID namespaces, so `run.sh` checks it before anything
  starts: it must be PID 1 and see at most a handful of processes in `/proc`,
  else it exits 92 (`PID_ISOLATION_FAIL`). R5 does not call `systemd-run` at
  all on an older systemd. Because the script is PID 1, `systemctl stop`
  ends it only with the stop timeout's SIGKILL; R5 normally ends by itself.
- Privileges: `NoNewPrivileges=yes` and an empty `CapabilityBoundingSet`
  (it still runs as root, which owns every file it needs). A start that fails
  because of these restrictions is a rehearsal failure, not a safety problem.
- Its own lock and working directory: the instance lock is
  `controller.lock` next to the database it opens, `<rh>/db/controller.lock`;
  the working directory is `<rh>/run`; it listens on `127.0.0.1:18081` inside
  its own namespace.
- Platform endpoints: the only endpoints the Controller itself dials are
  `PROXMOX_BASE_URL` (capacity and Session runtime) and
  `KUBERNETES_BASE_URL`; both point at the recording stubs
  `https://127.0.0.1:18006` and `https://127.0.0.1:16443` in the same
  namespace. The model and route base URLs are only written into worker Job
  specifications, never dialed by the Controller; they are copied (validation
  requires them) and are unreachable anyway. Repository fetches use the
  rehearsal source policy, whose only repository is
  `https://example.invalid/r.git`. Session bootstrap (the only SSH user) is
  disabled.

Configuration: an allow-list, throwaway credentials only.

- `assemble.py` reads the five live Controller environment files of section
  1.1 and the live execution config **only** to copy the values of the
  allow-listed, non-secret keys below; it holds nothing else and prints key
  names only. It never opens the live master key file, the live principals
  file, the live source policy or any per-principal credential file. It
  reads the key **names** set by the unit's drop-ins
  (`systemctl show codex-controller-v3 -p Environment`) and stops if one is
  neither allow-listed nor generated (today the drop-ins set no
  `Environment=` key; after the redeploy the pause line would be one, and the
  rehearsal sets it itself).
- Copied (allow-list; a missing one is simply absent): `CODEX_MODEL`,
  `CODEX_MODEL_PROFILE`, `CODEX_MODEL_REASONING_EFFORT`, `CODEX_WIRE_API`,
  `CODEX_OPENAI_BASE_URL`, `CODEX_MODEL_SECRET_NAME`,
  `CODEX_MODEL_SECRET_KEY`, `CODEX_CCH_ROUTE_BASE_URL`,
  `CODEX_CCH_ROUTE_SECRET_NAME`, `CODEX_CCH_ROUTE_SECRET_KEY`,
  `CODEX_OPENAI_ROUTE_BASE_URL`, `CODEX_OPENAI_ROUTE_SECRET_NAME`,
  `CODEX_OPENAI_ROUTE_SECRET_KEY`, `CODEX_CONTROLLER_WORKER_MODEL`,
  `CODEX_SESSION_THREAD_MODEL`, `CODEX_SESSION_THREAD_MODEL_PROVIDER`,
  `CODEX_SESSION_THREAD_EFFORT`, `KUBERNETES_NAMESPACE`,
  `KUBERNETES_SERVICE_ACCOUNT`, `KUBERNETES_WORKER_IMAGE`,
  `KUBERNETES_CPU_REQUEST`, `KUBERNETES_CPU_LIMIT`,
  `KUBERNETES_MEMORY_REQUEST`, `KUBERNETES_MEMORY_LIMIT`, `KUEUE_QUEUE_NAME`,
  `PROXMOX_NODE`, `PROXMOX_POOL`, `PROXMOX_TEMPLATE_VMID`,
  `SESSION_RUNTIME_TEMPLATE_VMID`, `SESSION_WORKSPACE_SIZE_GIB`. The
  `*_SECRET_NAME`/`*_SECRET_KEY` keys name a Kubernetes Secret and the key
  inside it; they are not secret values. From the live execution config:
  `key_id`, `custody_git_binary`, `custody_limits`, `worker` (paths inside
  workers, the result author identity).
- Generated: `PROXMOX_BASE_URL` and `KUBERNETES_BASE_URL` (stubs);
  `PROXMOX_TOKEN`, `SESSION_PROXMOX_TOKEN`, `KUBERNETES_TOKEN` (three distinct
  fixed dummy strings: validation requires non-empty, distinct values);
  `CODEX_SESSION_OPERATOR_TOKEN` (fresh random); `CODEX_CONTROLLER_AUTH_MODE=enforce`;
  `HOMELAB_LEGACY_EXECUTABLE_UNFREEZE` (the fixed phrase the binary checks,
  from its source, not copied); `SESSION_BOOTSTRAP_ENABLED=false`;
  `CODEX_CONTROLLER_INTAKE_PAUSED=1`; `CODEX_CONTROLLER_EXECUTION_CONFIG` and
  `CODEX_CONTROLLER_PRINCIPALS_FILE` (the rehearsal's own files).
- Omitted (everything else), in particular every live token, the task
  recovery and routing-state tokens, every `SESSION_BOOTSTRAP_*` path and
  `SESSION_SSH_*` key, and the authentication exemption keys.
- Throwaway files in `<rh>/etc` (root 0600): `controller.env` (systemd
  `EnvironmentFile` syntax, every value double-quoted and escaped; no value
  may contain a newline); `execution.json` (live shape, every path inside
  `<rh>`); `master.bin` (32 fresh random bytes); `source-policy.json`;
  `principals.json` (two throwaway principals, `rehearsal-writer` with the
  live task-write scopes and `rehearsal-reader` with `read`); `probe-auth.env`
  (their random tokens and the Session operator token, read only by
  `probes.py`); `hidden-paths.txt`. Since every credential in them is
  generated in R4, a real credential cannot be written by construction: the
  copied keys are a fixed list of non-secret names.

What a throwaway master key cannot rehearse, and why it does not matter
here: the master key is an HMAC signing key, not an encryption key. The
Controller uses it to derive a per-attempt verifier at dispatch
(`PrepareJob`), to compare that verifier with `execution_inputs.verifier_sha256`
before any request to a worker (`verifyKey`), and to sign worker requests
(`AuthorizeRequest`); at startup it only derives a verifier for a synthetic
preflight identity. No row is decrypted. The live database has 2
`execution_inputs` rows, and both belong to terminal attempts
(EXECUTION_FAILED, CANCELLED) with settled maintenance (SETTLED/DONE), so
neither the observation pass (it lists only non-terminal specs, 5.2) nor
the maintenance pass (it lists only maintenance not DONE) reaches them, and
dispatch is refused by the pause. Talking to an existing worker cannot be
rehearsed with a throwaway key (the verifier would not match and the
coordinator would refuse with `ErrWorkerControl`, writing nothing); no such
path runs in the rehearsal.

### 6a.2 Scripts (in `<rh>/run`, root 0700)

`live-proof.sh` (read-only):

```sh
for u in codex-controller-v3 codex-mcp-gateway codex-task-ui-bff; do
  p=$(systemctl show -p MainPID --value "$u")
  echo "$u pid=$p restarts=$(systemctl show -p NRestarts --value "$u") start_ticks=$(cut -d' ' -f22 "/proc/$p/stat") exe=$(sha256sum "/proc/$p/exe" | cut -d' ' -f1)"
done
D=/var/lib/codex-controller/controller.sqlite
echo "db $(stat -c '%s %Y' "$D") $(sha256sum "$D" | cut -d' ' -f1)"
for x in -journal -wal -shm; do test -e "$D$x" && echo "db$x PRESENT"; done
echo "dir entries=$(ls -A /var/lib/codex-controller | wc -l) names=$(ls -A /var/lib/codex-controller | sha256sum | cut -d' ' -f1)"
```

`assemble.py <rh> <execution-config> <install-root>`:

```python
import hashlib, json, os, secrets, subprocess, sys
rh, live_exec_path, install_root = sys.argv[1], sys.argv[2], sys.argv[3]
etc = os.path.join(rh, "etc"); os.umask(0o077)
LIVE_ENV = ["/etc/codex-controller/static.env", "/etc/codex-controller/proxmox.env",
            "/etc/codex-controller/k3s.env", "/etc/codex-controller/session.env",
            os.path.join(os.path.dirname(live_exec_path), "controller-live.env")]   # unit load order
COPY = ["CODEX_MODEL", "CODEX_MODEL_PROFILE", "CODEX_MODEL_REASONING_EFFORT", "CODEX_WIRE_API",
        "CODEX_OPENAI_BASE_URL", "CODEX_MODEL_SECRET_NAME", "CODEX_MODEL_SECRET_KEY",
        "CODEX_CCH_ROUTE_BASE_URL", "CODEX_CCH_ROUTE_SECRET_NAME", "CODEX_CCH_ROUTE_SECRET_KEY",
        "CODEX_OPENAI_ROUTE_BASE_URL", "CODEX_OPENAI_ROUTE_SECRET_NAME", "CODEX_OPENAI_ROUTE_SECRET_KEY",
        "CODEX_CONTROLLER_WORKER_MODEL", "CODEX_SESSION_THREAD_MODEL", "CODEX_SESSION_THREAD_MODEL_PROVIDER",
        "CODEX_SESSION_THREAD_EFFORT", "KUBERNETES_NAMESPACE", "KUBERNETES_SERVICE_ACCOUNT",
        "KUBERNETES_WORKER_IMAGE", "KUBERNETES_CPU_REQUEST", "KUBERNETES_CPU_LIMIT",
        "KUBERNETES_MEMORY_REQUEST", "KUBERNETES_MEMORY_LIMIT", "KUEUE_QUEUE_NAME",
        "PROXMOX_NODE", "PROXMOX_POOL", "PROXMOX_TEMPLATE_VMID",
        "SESSION_RUNTIME_TEMPLATE_VMID", "SESSION_WORKSPACE_SIZE_GIB"]
PATH_KEYS = ["SESSION_SSH_MATERIAL_ROOT", "SESSION_BOOTSTRAP_ARTIFACT_ROOT", "SESSION_BOOTSTRAP_BACKUP_ROOT",
             "CODEX_CONTROLLER_PRINCIPALS_FILE", "CODEX_CONTROLLER_EXECUTION_CONFIG"]
tok = {n: secrets.token_hex(32) for n in ("writer", "reader", "session")}
GEN = {"PROXMOX_BASE_URL": "https://127.0.0.1:18006", "KUBERNETES_BASE_URL": "https://127.0.0.1:16443",
       "PROXMOX_TOKEN": "rehearsal-dummy-proxmox", "SESSION_PROXMOX_TOKEN": "rehearsal-dummy-session-proxmox",
       "KUBERNETES_TOKEN": "rehearsal-dummy-kubernetes", "CODEX_SESSION_OPERATOR_TOKEN": tok["session"],
       "CODEX_CONTROLLER_AUTH_MODE": "enforce",
       "HOMELAB_LEGACY_EXECUTABLE_UNFREEZE": "owner-break-glass-retained-line",
       "SESSION_BOOTSTRAP_ENABLED": "false", "CODEX_CONTROLLER_INTAKE_PAUSED": "1",
       "CODEX_CONTROLLER_EXECUTION_CONFIG": etc + "/execution.json",
       "CODEX_CONTROLLER_PRINCIPALS_FILE": etc + "/principals.json"}
assert not set(COPY) & set(GEN)
copied, ignored, paths = {}, set(), {}
for path in LIVE_ENV:
    for line in open(path):
        k, sep, v = line.strip().partition("=")
        if not sep or k.startswith("#"):
            continue
        v = v.strip().strip('"').strip("'")
        if k in COPY:
            copied[k] = v
        elif k in PATH_KEYS:
            paths[k] = v          # a path, used only to hide it from the unit; never written to the env
        else:
            ignored.add(k)
dropin = subprocess.run(["systemctl", "show", "codex-controller-v3", "-p", "Environment", "--value"],
                        capture_output=True, text=True, check=True).stdout.split()
dropin_keys = {item.split("=", 1)[0] for item in dropin}
unknown = dropin_keys - set(COPY) - set(GEN)
print("drop-in keys:", " ".join(sorted(dropin_keys)) or "(none)")
if unknown:
    sys.exit("stop: drop-in sets keys that are neither copied nor generated: " + " ".join(sorted(unknown)))
for v in copied.values():
    if "\n" in v:
        sys.exit("stop: a copied value contains a newline")
live_exec = json.load(open(live_exec_path))          # paths, key id, limits; the key file itself is never opened
hidden = ["/var/lib/codex-controller", "/etc/codex-controller", "/etc/codex", "/etc/cloudflared", "/etc/ssh",
          install_root]
live_dirs = {os.path.dirname(live_exec_path), os.path.dirname(live_exec["master_key_file"]),
             os.path.dirname(live_exec["source_policy_file"]), os.path.dirname(live_exec["custody_root"])}
live_dirs |= {os.path.dirname(v) if k.endswith(("_FILE", "_CONFIG")) else v for k, v in paths.items() if v}
for d in sorted(live_dirs):
    if d.rstrip("/") in ("", "/etc", "/root", "/usr", "/var", "/var/lib", "/home"):
        sys.exit("stop: a live credential directory is too broad to hide: " + d)
    if not any(d == h or d.startswith(h + "/") for h in hidden):
        hidden.append(d)
for name, data in [("master.bin", os.urandom(32))]:
    with open(os.path.join(etc, name), "wb") as f:
        f.write(data)
def write(name, text):
    with open(os.path.join(etc, name), "w") as f:
        f.write(text)
write("source-policy.json", json.dumps({"GitBinary": "/usr/bin/git", "ResourceLimiterBinary": "/usr/bin/prlimit",
      "ScratchRoot": rh + "/source", "Timeout": 30000000000,
      "Repositories": {"rehearsal/placeholder": {"Transport": "https", "Location": "https://example.invalid/r.git"}}}))
write("execution.json", json.dumps({"version": 1, "master_key_file": etc + "/master.bin", "key_id": live_exec["key_id"],
      "source_policy_file": etc + "/source-policy.json", "custody_root": rh + "/custody",
      "custody_git_binary": live_exec["custody_git_binary"], "custody_limits": live_exec["custody_limits"],
      "worker": live_exec["worker"]}))
scopes = ["read", "task-write", "task-cancel", "attempt-write", "turn", "dispatch", "complete"]
write("principals.json", json.dumps([
      {"name": "rehearsal-writer", "token_sha256": hashlib.sha256(tok["writer"].encode()).hexdigest(), "scopes": scopes},
      {"name": "rehearsal-reader", "token_sha256": hashlib.sha256(tok["reader"].encode()).hexdigest(), "scopes": ["read"]}]))
write("probe-auth.env", json.dumps(tok))
def q(v):
    return '"' + v.replace("\\", "\\\\").replace('"', '\\"') + '"'
write("controller.env", "".join("%s=%s\n" % (k, q(v)) for k, v in sorted({**copied, **GEN}.items())))
write("hidden-paths.txt", "".join(h + "\n" for h in hidden))
print("copied:", " ".join(sorted(copied)))
print("generated:", " ".join(sorted(GEN)))
print("live keys ignored:", " ".join(sorted(ignored | set(paths))))
print("hidden paths:", len(hidden))
```

`recorder.py` (the platform stubs; any accepted connection is evidence of an
attempted platform call):

```python
import os, socket, threading, time
log = os.path.join(os.path.dirname(os.path.abspath(__file__)), "connections.log")
lock = threading.Lock()
def serve(port):
    s = socket.socket(socket.AF_INET, socket.SOCK_STREAM)
    s.setsockopt(socket.SOL_SOCKET, socket.SO_REUSEADDR, 1)
    s.bind(("127.0.0.1", port)); s.listen(16)
    while True:
        conn, _ = s.accept()
        with lock, open(log, "a") as f:
            f.write("%s %d\n" % (time.strftime("%Y-%m-%dT%H:%M:%SZ", time.gmtime()), port))
        conn.close()
threads = [threading.Thread(target=serve, args=(p,), daemon=True) for p in (18006, 16443)]
for t in threads:
    t.start()
while True:
    time.sleep(3600)
```

`probes.py` (throwaway principals only; tokens are read inside the process,
never on a command line; writes `probes.json`):

```python
import json, os, sqlite3, urllib.error, urllib.request
here = os.path.dirname(os.path.abspath(__file__)); rh = os.path.dirname(here)
tok = json.load(open(os.path.join(rh, "etc", "probe-auth.env")))
db = sqlite3.connect("file:%s/db/before.sqlite?mode=ro" % rh, uri=True)
task, attempt = db.execute("SELECT t.id, a.id FROM tasks t JOIN task_attempts a ON a.task_id = t.id "
                           "WHERE t.state = 'PLANNED' ORDER BY t.created_at, a.attempt_number DESC LIMIT 1").fetchone()
key = "rehearsal-6a-probe"
task_body = {"repository": "rehearsal/placeholder", "base_ref": "main", "objective": "rehearsal probe",
             "profile": "worker", "idempotency_key": key}
probes = [
    ("health", "GET", "/v1/health", None, None),
    ("ready", "GET", "/v1/ready", None, None),
    ("status", "GET", "/v1/status", "reader", None),
    ("tasks", "GET", "/v1/tasks", "reader", None),
    ("reader_create", "POST", "/v1/tasks", "reader", task_body),
    ("create", "POST", "/v1/tasks", "writer", task_body),
    ("dispatch", "POST", "/v1/tasks/%s/dispatch" % task, "writer", {"attempt_id": attempt, "prompt": "rehearsal probe"}),
    ("retry", "POST", "/v1/tasks/%s/retry" % task, "writer", {"profile": "worker"}),
    ("attempts", "POST", "/v1/tasks/%s/attempts" % task, "writer", {"profile": "worker"}),
    ("messages", "POST", "/v1/tasks/%s/messages" % task, "writer", {"body": "rehearsal probe"}),
    ("turns", "POST", "/v1/tasks/%s/turns" % task, "writer", {"attempt_id": attempt, "body": "rehearsal probe", "idempotency_key": key}),
    ("session_create", "POST", "/internal/v1/session-runtimes", "session",
     {"session_id": "rehearsal-session", "epoch_id": "rehearsal-epoch", "binding_id": "rehearsal-binding",
      "generation": "rehearsal-generation", "title": "rehearsal probe", "backend": "codex", "identity_id": "rehearsal-identity"}),
]
results = []
for name, method, path, who, body in probes:
    data = json.dumps(body).encode() if body is not None else None
    headers = {"Content-Type": "application/json"} if data else {}
    if who:
        headers["Authorization"] = "Bearer " + tok[who]
    req = urllib.request.Request("http://127.0.0.1:18081" + path, data=data, method=method, headers=headers)
    try:
        with urllib.request.urlopen(req, timeout=10) as r:
            results.append({"name": name, "status": r.status, "body": r.read().decode(errors="replace")})
    except urllib.error.HTTPError as e:
        results.append({"name": name, "status": e.code, "body": e.read().decode(errors="replace")})
    except (urllib.error.URLError, OSError) as e:
        results.append({"name": name, "status": "TRANSPORT_FAILURE", "body": type(e).__name__})
json.dump(results, open(os.path.join(here, "probes.json"), "w"), indent=1)
```

`run.sh` (the unit's only command; its environment comes from the unit's
`EnvironmentFile`, nothing is sourced):

```sh
set -u
RH=$(dirname "$(dirname "$(readlink -f "$0")")"); cd "$RH/run" || exit 91
: > status.txt; : > connections.log
links=$(ip -o link 2>/dev/null | awk -F': ' '{print $2}')
printf '%s\n' "$links" > netns-links.txt
if [ "$links" != "lo" ]; then echo "ISOLATION_FAIL" >> status.txt; echo done >> status.txt; exit 90; fi
# PrivatePIDs: this script is PID 1 of a new PID namespace, and /proc shows only that namespace
if [ "$$" != 1 ] || [ "$(ls /proc | grep -c '^[0-9][0-9]*$')" -gt 5 ]; then
  echo "PID_ISOLATION_FAIL" >> status.txt; echo done >> status.txt; exit 92; fi
python3 recorder.py & r=$!; sleep 1
timeout 180 "$RH/bin/codex-controller-v3" --listen 127.0.0.1:18081 \
  --database "$RH/db/controller.sqlite" > controller.log 2>&1 & c=$!
sleep 20; python3 probes.py > probes.err 2>&1; echo "probes_exit=$?" >> status.txt
wait "$c"; echo "controller_exit=$?" >> status.txt
kill "$r"; wait "$r"; echo "recorder_exit=$?" >> status.txt
echo done >> status.txt
```

`controller_exit=124` (stopped by `timeout` after 180 s) and
`recorder_exit=143` (stopped by `kill`, SIGTERM) are the expected,
successful endings; an earlier Controller exit is a failure to investigate.

### 6a.3 Evaluation (`evaluate.py <rh> <unit>`, read-only on the copies)

It runs every check below, prints `FAIL <check>` for each one that does not
hold, writes the dumps, diffs and listings to `<rh>/evidence`, and ends with
`REHEARSAL PASS` only if none failed:

```python
import hashlib, json, os, subprocess, sys
rh, unit = sys.argv[1], sys.argv[2]
run, ev = os.path.join(rh, "run"), os.path.join(rh, "evidence")
A, B = os.path.join(rh, "db", "before.sqlite"), os.path.join(rh, "db", "controller.sqlite")
fails = []
def fail(name): fails.append(name); print("FAIL", name)
def read(p):
    try:
        return open(os.path.join(run, p)).read()
    except OSError:
        fail("missing:" + p); return ""
def q(db, sql):          # a failing query returns a marker that matches no expected value
    r = subprocess.run(["sqlite3", "-init", "/dev/null", "-readonly", "-cmd", ".timeout 5000", db, sql],
                       capture_output=True, text=True)
    return r.stdout if r.returncode == 0 else "<sqlite-error>\n"
status = read("status.txt").split()
if "ISOLATION_FAIL" in status: fail("isolation")
if "PID_ISOLATION_FAIL" in status: fail("pid_isolation")
if read("netns-links.txt").strip() != "lo": fail("netns_links")
for want in ("probes_exit=0", "controller_exit=124", "recorder_exit=143", "done"):
    if want not in status: fail("status:" + want)
if read("connections.log").strip(): fail("stub_connections")
log = read("controller.log")
if "controller listening on 127.0.0.1:18081" not in log: fail("listen")
if log.count("controller intake PAUSED (") != 1: fail("intake_line")
for bad in ("open controller store", "invalid Proxmox configuration", "invalid private Controller execution configuration",
            "observation pass failed", "controller observation loop stopped"):
    if bad in log: fail("startup_error:" + bad)
try:
    p = {r["name"]: r for r in json.loads(read("probes.json") or "[]")}
except ValueError:
    fail("probes_json"); p = {}
def body(n):
    try: return json.loads(p[n]["body"])
    except (KeyError, ValueError): return None
if any(r["status"] == "TRANSPORT_FAILURE" for r in p.values()): fail("probe_transport")
if p.get("health", {}).get("status") != 200 or (body("health") or {}).get("intake") != "paused": fail("health_paused")
if p.get("ready", {}).get("status") != 200: fail("ready_200")
if p.get("status", {}).get("status") != 200 or (body("status") or {}).get("intake_paused") is not True: fail("status_paused")
count = q(A, "SELECT count(*) FROM tasks").strip()
expected_tasks = int(count) if count.isdigit() else -1
if p.get("tasks", {}).get("status") != 200 or len((body("tasks") or {}).get("tasks", [])) != expected_tasks: fail("task_count")
if expected_tasks != 33: fail("task_count_vs_P5")
if p.get("reader_create", {}).get("status") != 403: fail("reader_post_403")
for n in ("create", "dispatch", "retry", "attempts", "messages", "turns", "session_create"):
    if p.get(n, {}).get("status") != 503 or body(n) != {"error": "intake_paused"}: fail("refused:" + n)
ledger = q(B, "SELECT group_concat(version) FROM (SELECT version FROM schema_migrations ORDER BY version)").strip()
if ledger != "1,2,3,4,5,6,7,8,9,10,11,12,13,14,15,16,17,18,19,20,22,23,24,25": fail("ledger")
if q(B, "SELECT count(*) FROM sqlite_master WHERE type='trigger'").strip() != "117": fail("trigger_count")
M24 = ["srb_no_replace_insert", "srb_no_replace_update", "srb_fenced_no_delete", "srr_no_replace_insert",
       "srr_no_replace_update", "se_no_replace_insert", "se_no_replace_update", "se_fenced_no_delete",
       "sessions_no_replace_insert", "sessions_no_replace_update", "sbc_no_replace_insert", "sbc_no_replace_update",
       "sbc_unknown_no_delete", "sos_no_replace_rowid", "srbh_no_replace_insert", "te_append_only_delete",
       "te_append_order_update", "te_append_order_insert"]
present = q(B, "SELECT name FROM sqlite_master WHERE type='trigger' AND name IN (%s)" % ",".join("'%s'" % n for n in M24)).split()
if sorted(present) != sorted(M24): fail("migration24_triggers_by_name")
if q(B, "SELECT count(*) FROM sqlite_master WHERE type='trigger' AND sql LIKE '%schema24%'").strip() != "17": fail("schema24_message_count")
if q(B, "SELECT name FROM sqlite_master WHERE type='trigger' AND tbl_name='execution_maintenance' ORDER BY name").split() != [
        "execution_maintenance_binding", "execution_maintenance_identity",
        "execution_maintenance_no_delete", "execution_maintenance_no_replace"]: fail("maintenance_triggers")
def digest(name): return hashlib.sha256(q(B, "SELECT sql FROM sqlite_master WHERE type='trigger' AND name='%s'" % name).encode()).hexdigest()
if digest("execution_maintenance_identity") != "527fae04a08aa73299c59e60668b5172d3ad7904771edd667dbcf995ed431eb4": fail("identity_digest")
if digest("execution_maintenance_binding") != "49ebca50f7ae2f966d12f375c4ccd8e8cab2a23582e24c45b7d50c36b1258b50": fail("binding_digest")
if q(B, "SELECT state, cleanup_state, count(*) FROM execution_maintenance GROUP BY 1,2").strip() != "SETTLED|DONE|4": fail("maintenance_rows")
if q(B, "PRAGMA integrity_check").strip() != "ok": fail("integrity")
if q(B, "PRAGMA foreign_key_check").strip(): fail("foreign_keys")
before, after = q(A, ".dump --data-only"), q(B, ".dump --data-only")
open(os.path.join(ev, "before.data"), "w").write(before); open(os.path.join(ev, "after.data"), "w").write(after)
from collections import Counter
cb, ca = Counter(before.splitlines()), Counter(after.splitlines())
added, removed = sorted((ca - cb).elements()), sorted((cb - ca).elements())
open(os.path.join(ev, "data.diff"), "w").write("".join("+%s\n" % l for l in added) + "".join("-%s\n" % l for l in removed))
if removed or added != ["INSERT INTO schema_migrations VALUES(24);", "INSERT INTO schema_migrations VALUES(25);"]: fail("data_diff")
if "rehearsal-6a-probe" in after: fail("probe_recorded")
def schema(db):
    r = subprocess.run(["sqlite3", "-init", "/dev/null", "-readonly", "-json", db,
                        "SELECT type, name, sql FROM sqlite_master"], capture_output=True, text=True)
    if r.returncode != 0:
        fail("schema_read:" + os.path.basename(db)); return {}
    return {(x["type"], x["name"]): x["sql"] for x in json.loads(r.stdout or "[]")}
sa, sb = schema(A), schema(B)
json.dump({"added": sorted(map(list, sb.keys() - sa.keys())), "removed": sorted(map(list, sa.keys() - sb.keys())),
           "changed": sorted(list(k) for k in sa.keys() & sb.keys() if sa[k] != sb[k])},
          open(os.path.join(ev, "schema.diff.json"), "w"), indent=1)
allowed = {"srb_no_replace_insert", "srb_no_replace_update", "srb_fenced_no_delete", "srr_no_replace_insert",
           "srr_no_replace_update", "se_no_replace_insert", "se_no_replace_update", "se_fenced_no_delete",
           "sessions_no_replace_insert", "sessions_no_replace_update", "sbc_no_replace_insert", "sbc_no_replace_update",
           "sbc_unknown_no_delete", "sos_no_replace_rowid", "srbh_no_replace_insert", "te_append_only_delete",
           "te_append_order_update", "te_append_order_insert", "execution_maintenance_binding"}
added_s = {k for k in sb.keys() - sa.keys()}
changed_s = {k for k in sa.keys() & sb.keys() if sa[k] != sb[k]}
if sa.keys() - sb.keys() or added_s != {("trigger", n) for n in allowed} or changed_s != {("trigger", "execution_maintenance_identity")}:
    fail("schema_diff")
open(os.path.join(ev, "journal.txt"), "w").write(
    subprocess.run(["journalctl", "-u", unit, "-o", "cat"], capture_output=True, text=True).stdout)
print("REHEARSAL PASS" if not fails else "REHEARSAL FAIL")
sys.exit(0 if not fails else 1)
```

### 6a.4 What remains after R7

In `<rh>` (root 0700): `bin/codex-controller-v3` (0700, hash `H`); `db/`
with `before.sqlite`, `controller.sqlite` (the copies, 0600: they hold the
same private task data as the live database and stay root-only on the same
guest; deleting them is an owner decision) and the rehearsal's
`controller.lock`; `custody/` and `source/` (empty unless the run wrote
there, which the evaluation would show); `run/` (scripts 0700; logs,
`status.txt`, `connections.log`, `netns-links.txt`, `probes.json` 0600);
`evidence/` (intents, `live-before.txt`, `live-after-copy.txt`,
`live-after.txt`, data dumps and diff, schema diff, journal excerpt, all
0600). `<rh>/etc` keeps only `execution.json`, `source-policy.json` and
`hidden-paths.txt` (no credential, 0600). On the host, `<host-stage>` keeps
the binary (root 0700). No transient unit remains (`--collect`, and R7's
`reset-failed` for a failed run).

### 6a.5 Relation to the window

If 6a passed on the same `<new-commit>` (binary hash `H` equal to the one
staged in L6) and the P5 row counts at window time equal those of
`before.sqlite`, section 6 (L6b) is optional and only confirmatory; the
owner decides whether to run it. If either differs, section 6 is mandatory.

## 7. Preflight (read-only, immediately before the window)

### 7.1 Checks

Each check records its output in `<record-dir>` once that directory exists
(L0); before that, in the operator's private log. Any mismatch aborts the
window before L1.

| # | Check | Command (on the Proxmox host unless noted) | Expected |
| --- | --- | --- | --- |
| P1 | Running build is the recorded one | `pct exec <controller-ctid> -- systemctl show codex-controller-v3 codex-mcp-gateway codex-task-ui-bff -p MainPID -p NRestarts -p ActiveState`; `sha256sum /proc/<pid>/exe` per service | active; hashes `769ce79f…`, `9769188…`, `fd72c8c3…` |
| P2 | Drop-ins as in 1.1 | `systemctl cat` for the three units; `stat -c '%U:%G %a'` on each drop-in | `ExecStart` under `<install-root>/<old-tree>/bin/`; modes as in 1.1 |
| P3 | Environment keys unchanged | for each environment file in 1.1: `sed -n 's/^\([A-Za-z_][A-Za-z0-9_]*\)=.*/\1/p' <file> \| sort` (names only) | same key sets as on 2026-12-04; `CODEX_CONTROLLER_INTAKE_PAUSED` in none of them |
| P4 | Execution config files | `stat -c '%U:%G %a %h'` on the files named by `CODEX_CONTROLLER_EXECUTION_CONFIG` and `CODEX_CONTROLLER_PRINCIPALS_FILE` and on the files the execution config names | root:root 0600, one link |
| P5 | Database state | `sqlite3 -readonly DB` with the ledger and count queries of 1.2, plus `SELECT instr(sql,'NEW.rowid IS NOT OLD.rowid') FROM sqlite_master WHERE name='execution_maintenance_identity'` and `SELECT count(*) FROM sqlite_master WHERE name='execution_maintenance_binding'` | ledger 1-20,22,23; counts as in 1.2; `0` and `0` |
| P6 | F6 worker naming | below | all `yes`; every stored name matches |
| P7 | No work in flight | `SELECT count(*) FROM tasks WHERE state NOT IN ('PLANNED','SUCCEEDED','FAILED','CANCELLED')`; `SELECT count(*) FROM execution_handles WHERE op_id != ''`; `SELECT count(*) FROM execution_maintenance WHERE state != 'SETTLED'` | `0`, `0`, `0` |
| P8 | Kubernetes absence evidence (admin) | `pct exec <k3s-ctid> -- /usr/local/bin/k3s kubectl get --raw /apis/batch/v1/namespaces/<worker-namespace>/jobs/<absent-probe-name>` | `Error from server (NotFound): jobs.batch "<absent-probe-name>" not found` |
| P8b | **OWNER (G6)** Kubernetes evidence with the Controller's own credential | on the Controller guest, in a root shell that sources `k3s.env` without echoing: `curl -sS -o body -w '%{http_code}' -H "Authorization: Bearer $KUBERNETES_TOKEN" "$KUBERNETES_BASE_URL/apis/batch/v1/namespaces/$KUBERNETES_NAMESPACE/jobs/<absent-probe-name>"`, the same for `/api/v1/nodes/<absent-probe-name>`, and a list `GET …/jobs?limit=1` | `404` with a `Status` body (`reason` `NotFound`, `details.name` the probe name, `details.group` `batch` / empty, `details.kind` `jobs` / `nodes`); list `200`. A 401/403 blocks: under `2d2236a` it is `UNKNOWN` |
| P9 | Disk | `pct exec <controller-ctid> -- df -h /var/lib/codex-controller /usr/local` | room for two database copies and one build directory (about 50 MiB) |
| P10 | Gateway listen rule | classify `MCP_GATEWAY_LISTEN`'s host with a parser without printing it | canonical IP, not unspecified |
| P11 | Build artifacts | `sha256sum` of the transferred archive on the guest | equals the recorded digest |
| P12 | Pending spec categories | the query below | exactly K1 2, K2 5, K3 7, K4 1, K5 2 (5.2) |
| P13 | Startup and maintenance predicates | the 5.1 predicates as `count(*)` queries, including `SELECT count(*) FROM session_bootstrap_checkpoints WHERE status='INTENT'` | 0, 0, 0, 0; retention 0; no pending maintenance |
| P14 | Cluster DNS (G9) | `pct exec <k3s-ctid> -- /usr/local/bin/k3s kubectl -n kube-system get deploy coredns local-path-provisioner metrics-server -o jsonpath='{range .items[*]}{.metadata.name} {.spec.template.spec.tolerations[*].key}{"\n"}{end}'`; `… get pods --no-headers` | each lists `codex-control`; all `kube-system` Pods Running. Repeat immediately before L8 and before S9 |

P6, F6 worker naming (deferred note NB6). The orchestrator fix compares the
Proxmox guest's `status/current` `name` with the expected worker hostname
`codex-lxc-<vmid>-<normalized generation>` (`capacity.DynamicHostname`,
truncated to 63 characters):

```sh
N=<pve-node>
for id in $(pvesh get /cluster/resources --type vm --output-format json \
            | python3 -c 'import json,sys; [print(r["vmid"]) for r in json.load(sys.stdin) if r["type"]=="lxc" and 3000<=r["vmid"]<=3899]'); do
  name=$(pvesh get /nodes/$N/lxc/$id/status/current --output-format json | python3 -c 'import json,sys; print(json.load(sys.stdin).get("name",""))')
  host=$(pvesh get /nodes/$N/lxc/$id/config --output-format json | python3 -c 'import json,sys; print(json.load(sys.stdin).get("hostname",""))')
  echo "$id name_equals_config_hostname=$([ "$name" = "$host" ] && echo yes || echo no)"
done
```

and compare every stored expected name with the function, using a build of
`<new-commit>` on the build host fed with the `(vmid, generation, kube_node)`
rows of `release_progress` and `capacity_nodes` (printing only match counts).
A guest the Controller creates later gets `hostname=DynamicHostname(...)` in
the clone request, so its `status/current` name matches by construction.

P12 query (read-only):

```sql
WITH pending AS (
 SELECT s.task_id, s.attempt_id, a.state AS astate FROM attempt_execution_specs s
 JOIN task_attempts a ON a.task_id = s.task_id AND a.id = s.attempt_id
 WHERE a.state NOT IN ('CANCELLED','PROVIDER_FAILED','EXECUTION_FAILED','VALIDATION_FAILED','UNKNOWN')
 AND (a.state <> 'COMPLETED'
   OR EXISTS (SELECT 1 FROM capacity_nodes c WHERE c.task_id = s.task_id AND c.attempt_id = s.attempt_id)
   OR EXISTS (SELECT 1 FROM execution_handles h WHERE h.attempt_id = s.attempt_id AND h.op_kind = 'RELEASE' AND h.op_id <> '')
   OR NOT EXISTS (SELECT 1 FROM release_progress rp WHERE rp.task_id = s.task_id AND rp.attempt_id = s.attempt_id AND rp.step='DONE' AND rp.state='COMPLETED')))
SELECT p.astate,
 (SELECT group_concat(state) FROM capacity_nodes c WHERE c.attempt_id=p.attempt_id),
 (SELECT group_concat(state||'/'||op_kind) FROM execution_handles h WHERE h.attempt_id=p.attempt_id),
 (SELECT group_concat(step||'/'||state) FROM release_progress r WHERE r.attempt_id=p.attempt_id),
 (SELECT count(*) FROM execution_inputs i WHERE i.attempt_id=p.attempt_id),
 (SELECT count(*) FROM validation_results v WHERE v.attempt_id=p.attempt_id),
 (SELECT count(*) FROM execution_maintenance m WHERE m.attempt_id=p.attempt_id),
 (SELECT group_concat(phase) FROM execution_capacity_admissions x WHERE x.attempt_id=p.attempt_id),
 count(*) FROM pending p GROUP BY 1,2,3,4,5,6,7,8 ORDER BY 1,2,3,4;
```

### 7.2 Credential inventory (key names and locations only; G8)

| Credential | Clear value held in (on the guest) | Controller-side check | Disable or rotate (**OWNER**, values never printed) |
| --- | --- | --- | --- |
| `gateway-service` (task-write) | `MCP_GATEWAY_CONTROLLER_TOKEN` in `gateway-live.env`; a per-principal file in `<config-dir>` | its SHA-256 entry in the principals file | remove or replace its entry in the principals file, restart the Controller (L12 read-back); update the gateway's key |
| `ui-service` (task-write) | `TASK_UI_CONTROLLER_TOKEN` in `ui-live.env`; a per-principal file in `<config-dir>` | principals file entry | same, then update the UI BFF's key |
| `live-verifier` (task-write) | a per-principal file in `<config-dir>`; off-guest holders: owner to state | principals file entry | remove or replace its entry; restart |
| `live-readonly` (read) | a per-principal file in `<config-dir>` | principals file entry | same |
| Session operator | `CODEX_SESSION_OPERATOR_TOKEN` in `session.env`; off-guest holders: owner to state | enables `/internal/v1/session-runtimes…` | remove the key (routes absent) or replace it; restart |
| Task recovery operator | not configured (S2 provisions it) | enables recovery and settlement routes | owner-only |
| Gateway inbound bearer | `MCP_GATEWAY_TOKEN` in `gateway-live.env` and `/etc/codex/mcp-gateway.env`; the tunnel client's configuration | gateway authenticator | replace in both files and the tunnel client; restart the gateway |
| UI inbound | `TASK_UI_AUTH_TOKEN` in `ui-live.env` and `/etc/codex/task-ui-bff.env` | UI BFF | replace; restart the UI BFF |

No rotation is part of this plan (owner decision of 2026-11-30: credential
rotation deferred to this redeploy); the table is what the owner needs if G8
finds an off-guest holder.

### 7.3 Capacity and custody preconditions (#210, #211)

Facts from the code of the capacity fix (`f0d8910`) and the custody fix
(`a974275`), and read-only reads of 2026-12-04.

**P15, worker VMID range.** The range is not deployment configuration: the
Controller passes the constants `controllerVMIDMin = 3000` and
`controllerVMIDMax = 3899` (`cmd/controller/config.go`), `ValidateConfig`
refuses any other range at startup (`invalid Proxmox configuration: proxmox
dynamic VMID range must be exactly the worker range 3000-3899`), and the
Proxmox runtime refuses every VMID outside 3000-3899 before any request. No
environment key sets a range (P3's key sets hold `PROXMOX_TEMPLATE_VMID`,
`PROXMOX_POOL` and `SESSION_RUNTIME_TEMPLATE_VMID`, none of them a range;
two of them have `VMID` in their name).
Check before the window, on `<new-commit>`:
`grep -n -E 'controllerVMID(Min|Max) += (3000|3899)' cmd/controller/config.go`
prints two lines and
`grep -n 'WorkerVMIDMin   = 3000\|WorkerVMIDMax   = 3899' internal/capacity/proxmox.go`
prints two lines; and on the guest, the P3 key-name listings contain no key
other than these two with `VMID` in its name. Anything else stops the
window before L1: the new build would refuse to start.

**P16, operator read-only Proxmox checks (OWNER, G6: uses the Controller's
restricted token).** These commands are written for the owner, or for the
operator on the owner's explicit go; nobody runs them while preparing the
plan. All requests are GETs.

- Where: the token requests run **on the Controller guest**, where
  `proxmox.env` already is; only the root `pvesh` inventory runs on the
  Proxmox host. The token is read inside the Python process from the
  environment file and sent verbatim as the `Authorization` header, as the
  runtime does; it never appears on a command line, in `ps` or in output.
- Certificate verification stays on, with the trust the Controller itself
  uses: the guest's system CA store, which holds the Proxmox cluster root CA
  (`/etc/pve/pve-root-ca.pem` on the host, installed on the guest under
  `/usr/local/share/ca-certificates/`). Step 0 proves that before any token
  request. Never `-k` or an unverified context. The host itself does not
  trust its own API certificate without `--cacert`, which is one reason the
  token requests do not run there.
- Every transport failure (DNS, connection, TLS handshake, timeout) is
  printed as `TRANSPORT_FAILURE` and makes the script exit 2; only a real
  HTTP reply is recorded as a status code.

```sh
# 0. CA: the guest trusts the cluster root CA (fingerprints must match one line)
openssl x509 -noout -fingerprint -sha256 -in /etc/pve/pve-root-ca.pem            # on the host
pct exec <controller-ctid> -- sh -c 'for f in /usr/local/share/ca-certificates/*.crt; do openssl x509 -noout -fingerprint -sha256 -in "$f"; done'
# 1-4 on the guest: install the script below as root 0700 in <guest-private-dir>, then
pct exec <controller-ctid> -- python3 <guest-private-dir>/p16.py /etc/codex-controller/proxmox.env \
  <free-vmid> <foreign-vmid> <worker-vmid> > <host-private-dir>/p16.txt; echo "exit=$?"
pct pull <controller-ctid> <guest-private-dir>/token-vmids.txt <host-private-dir>/token-vmids.txt
# 1 (host side): root inventory, then the worker-range VMIDs the token cannot see
pvesh get /cluster/resources --type vm --output-format json \
  | python3 -c 'import json,sys; [print(r["vmid"]) for r in json.load(sys.stdin)]' | sort -n > <host-private-dir>/root-vmids.txt
comm -13 <host-private-dir>/token-vmids.txt <host-private-dir>/root-vmids.txt | awk '$1>=3000 && $1<=3899'
```

`p16.py` (standard library only; `<worker-vmid>` may be `-` when no pool
worker exists, then step 4 is skipped and P6 stands for it):

```python
import json, os, ssl, sys, urllib.error, urllib.request
env = {}
for line in open(sys.argv[1]):
    k, sep, v = line.strip().partition("=")
    if sep and k.startswith("PROXMOX_"):
        env[k] = v.strip().strip('"').strip("'")
base, node, pool = env["PROXMOX_BASE_URL"].rstrip("/"), env["PROXMOX_NODE"], env["PROXMOX_POOL"]
ctx = ssl.create_default_context()          # system CA store, verification on
free, foreign, worker = sys.argv[2:5]
def get(path):
    req = urllib.request.Request(base + "/api2/json" + path, headers={"Authorization": env["PROXMOX_TOKEN"]})
    try:
        with urllib.request.urlopen(req, context=ctx, timeout=30) as r:
            return r.status, json.load(r)
    except urllib.error.HTTPError as e:
        return e.code, None
    except (urllib.error.URLError, ssl.SSLError, OSError) as e:
        print("TRANSPORT_FAILURE", path.split("?")[0], type(e).__name__); sys.exit(2)
st, body = get("/cluster/resources?type=vm")                          # step 1
print("step1 status", st)
if st != 200: sys.exit(3)
os.umask(0o077)
with open(os.path.join(os.path.dirname(sys.argv[0]), "token-vmids.txt"), "w") as f:
    f.write("".join("%d\n" % v for v in sorted(r["vmid"] for r in body["data"])))
for v in (free, foreign, worker):                                     # step 2
    if v != "-":
        for kind in ("status/current", "config"):
            print("step2", v, kind, get("/nodes/%s/lxc/%s/%s" % (node, v, kind))[0])
for path in ("/vms/" + foreign, "/pool/" + pool):                     # step 3
    st, body = get("/access/permissions?path=" + path)
    print("step3", path, st, json.dumps(body["data"] if body else None, sort_keys=True))
if worker != "-":                                                     # step 4
    s1, cur = get("/nodes/%s/lxc/%s/status/current" % (node, worker))
    s2, cfg = get("/nodes/%s/lxc/%s/config" % (node, worker))
    print("step4", s1, s2, "name_equals_hostname",
          bool(cur and cfg) and cur["data"].get("name") == cfg["data"].get("hostname"))
```

Expected: the script exits 0 with `step1 status 200` (exit 2 is a transport
failure, exit 3 an unexpected step-1 status: both stop and are reported,
never recorded as results); the `comm` line prints nothing (a worker-range
VMID the token cannot see would look free to the preflight: stop); step 2's
codes are recorded (a 403 for the foreign VMID means "refused and not
excluded", a 500 means "UNKNOWN, cancel-only"); step 3's permission maps are
recorded and handed to S5 (token scope); step 4 prints
`name_equals_hostname True`. The reply of a clone onto an existing VMID can
only be seen with a POST and is not part of this check. The VMID lists and
the output stay in the private directories; the script never prints the
token.

**P17, custody store.** The custody root is the execution config's
`custody_root` key (read the key, not the master key file). Read-only:
number of entries under the root, total bytes, free bytes of its
filesystem, and the `custody_limits` keys `QuotaBytes`, `RetainedQuotaBytes`,
`MaxExpandedBytes`, `MaxObjects`, `Timeout`. On 2026-12-04: root 0700,
**0 entries, 0 bytes**; about 25 GiB free; `QuotaBytes` 2 GiB,
`MaxExpandedBytes` 256 MiB, `MaxObjects` 65536, `Timeout` 60 s,
`RetainedQuotaBytes` absent (0: settled bytes share `QuotaBytes`).

- Rollback: from the custody fix on, each key records `limits.json`, and an
  invalid result gets `invalid.json`; per the custody reviews, the older
  binary refuses an unsettled key that holds `limits.json` and counts an
  `invalid.json` key as live instead of refusing it; both fail closed. If
  `RetainedQuotaBytes` was set in the execution config, the older binary
  refuses the whole execution config (its limits have no such field and the
  decoder rejects unknown fields), so any return to it must first revert
  that key. If the store is still
  empty when a rollback happens (it stays empty until S9 produces the first
  result), rollback is unaffected; P17 is repeated before any R1/R2. If it is
  not empty, a rollback must first record the list of keys and their files,
  then keep the store untouched and not start the older binary on it: that
  is already past point (f) of section 9, so it is an R2 assessment, and the
  options are a forward fix or an owner-approved move of the store aside,
  never deletion.
- Quota: settled results are charged their actual bytes against
  `QuotaBytes` plus `RetainedQuotaBytes`, so the store fills over its
  lifetime; nothing is deleted automatically, and when the total is used up
  new results are refused (fail closed). Archiving or extending is an owner
  step under a separately approved procedure; the operator records the
  store's usage at S0 so the owner can act before the limit.
- Window rule: **do not lower the custody inspection limits
  (`MaxExpandedBytes`, `MaxObjects`) while results are in flight during the
  upgrade.** Unfinished keys from older versions have no `limits.json` and
  are judged under the limits configured at their next recovery. Today no
  key exists; the rule holds from S9 on for any later configuration change.

## 8. Live sequence

Every step: write the intent line to `<record-dir>/intent.jsonl` (time,
operator, step, target identity, expected state) and `sync` it before the
submission; submit **once**; read back; write the receipt line. An unclear
outcome is settled by reading back, never by repeating the submission. The
owner confirms each step before it is submitted.

| Step | Intent | Single submission | Read-back | Abort action |
| --- | --- | --- | --- | --- |
| L0 | Create the record directory | `install -d -m 0700 -o root -g root <record-dir>` | root:root 0700, empty | stop |
| L1 | **OWNER**: close outside entry (MCP tunnel), defence in depth | `systemctl stop codex-mcp-tunnel` | inactive; its listener absent in `ss -ltn` | start it; stop |
| L2 | **OWNER**: close outside entry (UI), defence in depth | `systemctl stop codex-task-ui-bff` | inactive; its listener absent | start it; undo L1; stop |
| L3 | Stop the old gateway | `systemctl stop codex-mcp-gateway` | inactive; listener absent | start it; undo L2, L1; stop |
| L4 | Stop the old Controller after a zero-work read-back | repeat P5, P7, P12, P13 and 4.4 (`pre-stop`); then `systemctl stop codex-controller-v3` | inactive; old PID gone; no Controller listener; `controller.lock` not held (`fuser` empty) | start it, verify P1 hash; undo L3-L1; stop |
| L5 | Back up the database | 4.1; then `snap <record-dir>/pre-redeploy.sqlite pre-stop` | equal sha256, `ok`, no FK rows | restart old services (undo L4-L1); stop |
| L6 | Stage the new build (no activation) | unpack into `<install-root>/<new-tree>/` (root:root, dirs 0755, binaries 0755, `manifest.json` 0644) | each file's sha256 equals the build record | leave the directory inert; undo L4-L1 |
| L6b | Rehearsal (G10); optional and confirmatory if 6a passed and 6a.5 holds | section 6 | section 6, step 6 | the window ends: R0 |
| L7 | Point the Controller and gateway drop-ins at the new build and set `PAUSE` | copy both `zz-controller-revival.conf` files to `<record-dir>/before/`; write the drop-ins, which differ only in the tree component of `ExecStart` plus, in the Controller drop-in, the `PAUSE` line (and, with G8 option (a), `<controller-listen>` set to a loopback address); `systemctl daemon-reload` | `systemctl cat` shows the new path; `diff` against the saved copies shows only those changes; `systemctl show codex-controller-v3 -p Environment` contains `CODEX_CONTROLLER_INTAKE_PAUSED=1`; drop-in modes root:root 0644 | restore both files, `daemon-reload`, read back; undo L4-L1 |
| L8 | Start the new Controller once (migrations run), paused | P14 again; `systemctl start codex-controller-v3`; record `<t8>` | active; `sha256sum /proc/<pid>/exe` = new hash; `journalctl -u codex-controller-v3 -b \| grep 'controller intake'` shows exactly one `controller intake PAUSED (...)` line; `controller listening`, no `open controller store`, `invalid Proxmox configuration` or `invalid private Controller execution configuration` error (the only startup evidence the build gives for the VMID range and custody settings, 7.3); 4.2 read-backs; `GET /v1/health` 200 with `"intake":"paused"`; ready 200; after 60 s `snap DB post-start`: only the migrations; 4.4 (`post-start`): unchanged | stop the Controller; then R1 (section 9) if its conditions hold, else stop and assess (R2) |
| L9 | **OWNER (G6)**: authentication and intake read-back | from the guest, without echoing credentials, in this order: anonymous `GET /v1/tasks`; read-only principal `GET /v1/status`, `GET /v1/tasks` and `POST /v1/tasks` (empty body); only if L8 confirmed the new hash and `"intake":"paused"` (on a build without the switch this request would create a task): `live-verifier` `POST /v1/tasks` with a complete valid body and a fresh idempotency key | 401; `"intake_paused":true`; 200 with 33 tasks; 403; `503 {"error":"intake_paused"}`, and afterwards `GET /v1/tasks` and `SELECT count(*) FROM tasks` = 33 and the idempotency key in no table; `snap` unchanged | stop the Controller; R1 |
| L10 | Start the new gateway | `systemctl start codex-mcp-gateway` | active; new hash; listens only on `<gateway-listen>`; `/proc/<pid>/environ` key names contain no `PROXMOX_*`, `KUBERNETES_TOKEN`, `CODEX_MODEL_SECRET_KEY`; the database path is not readable by the service user | stop the gateway; R1 |
| L11 | **OWNER (G6)**: authenticated tool use through the gateway | from the guest, JSON-RPC `POST` to `<gateway-listen>` with the gateway bearer credential, in this order: `initialize` (`protocolVersion` `2025-06-18`, empty `capabilities`, a `clientInfo`), `notifications/initialized` (expect 202), `tools/list`, `tools/call` `list_tasks`, `tools/call` `get_task` on one legacy task, `tools/call` `submit_task` with a fresh idempotency key; then one `initialize` without a credential. No session header is used by this transport | tool list includes the read-only tools; `list_tasks` returns 33 tasks; `get_task` returns the task with its state unchanged; `submit_task` returns the tool error `intake_paused: Controller intake is paused; nothing was recorded` and the task count stays 33; the call without a credential is refused; Controller journal shows allowed reads by the gateway principal only; `snap` unchanged | stop the gateway; R1 |
| L12 | Restart recovery during in-flight read-only work | `snap DB pre-restart`; open `GET /v1/tasks/<legacy task>/events/stream` with the read-only principal and keep it open; wait until at least one observation pass has run (5 s); `systemctl restart codex-controller-v3` | new PID; same hash; ledger unchanged (no migration re-applied); the stream ends without a partial event and a reconnect from the last cursor returns the same events; `snap DB post-restart` = `pre-restart`; health/ready 200; L9's refused probe and L11's `list_tasks` repeated with the same results; 4.4 (`post-restart`) unchanged | stop the Controller and gateway; R1 if its conditions still hold, else R2 assessment |
| L13 | Hold | none: the UI BFF and the MCP tunnel stay stopped; `PAUSE` stays on | both inactive; `"intake":"paused"` | — |

After L13 the redeploy is complete; the scheduler is not connected. A restart
of a run in progress is not proven by L12 (no work is running); it is a
mandatory part of S9.

## 9. Rollback and the point of no return

**Point of no return:** the first of (a) a row written by the new build other
than the migrations (a `snap` difference outside 4.3's allowance), (b) a
platform effect after `<t8>` shown by 4.4 (a Proxmox task on a worker or
Session VMID, or a change in the guest, Job, Pod or Node listings), (c) the
first settlement step (S3), (d) the first legacy task closure (S4), (e) the
first S4b cancellation, (f) the first accepted task (S9). With G10 passed, none of (a)-(b) is expected before S3.
Restoring the backup after that point would erase evidence of real effects;
it is never done.

| Class | When | Action | Result |
| --- | --- | --- | --- |
| R0 | Before L8 started the new Controller, or L8 failed before the migration committed (ledger still ends at 23) | restore the saved drop-ins (if L7 ran), `daemon-reload`, start Controller, gateway, UI BFF, tunnel in that order; read back P1 | old build on the untouched database |
| R1 | After L8, before the point of no return | stop gateway and Controller; **then** `snap DB pre-restore` and 4.4 (`pre-restore`). Only if `pre-restore` differs from `pre-stop` by the migrations alone and 4.4 shows no platform effect since `<t8>`: `cp --preserve` `<record-dir>/pre-redeploy.sqlite` over `DB` (no `-journal` present); `sha256sum DB` equals the backup hash; restore the saved drop-ins; `daemon-reload`; start Controller, verify P1 and P5 (ledger back to 23, 98 triggers); then gateway, UI BFF, tunnel. If either check fails, do not restore: R2 | old build on the pre-redeploy database; nothing lost because nothing else was written |
| R2 | After the point of no return, or when R1's checks fail | no database restore. Default: fix forward with a reviewed change. A binary-only return to the old build on the migrated database is an **OWNER** decision taken on a read-only assessment of the rows written since `<t8>`. By source reading, the old build ignores extra ledger versions and never deletes from or replaces rows in the tables migration 24 guards; with G2-B the assessment must also check the old build's `execution_maintenance` writes (it sets `binding_json` only while `stop_request_json` is empty, and `absence_binding_json` separately) against the guard migration's triggers. The old gateway goes back together with the old Controller | — |

## 10. Order after the redeploy

No new work is accepted until the 18 legacy `UNKNOWN` rows are settled and
the 13 legacy PLANNED tasks are closed. `PAUSE` enforces this in the Controller; the
closed tunnel and UI, the G8 containment and the unconnected scheduler are
defence in depth. Each step keeps the per-step rule of section 8.

| Step | What | Gate |
| --- | --- | --- |
| S0 | Hold read-back at the start of every working session: `SELECT count(*), max(created_at) FROM tasks`, `SELECT count(*), max(updated_at) FROM sessions`, the same for `session_epochs` and `session_runtime_bindings`, all unchanged since L12 (except the rows S2-S4 change, each recorded); `GET /v1/health` reports `"intake":"paused"`; tunnel and UI BFF inactive; 4.4 unchanged; custody store entry count and bytes (P17) recorded | — |
| S1 | Only if the owner decided to deploy without the settlement tool: redeploy the `main` commit that contains it with sections 3-9 (its own G1, rehearsal and `PAUSE`) | **OWNER** |
| S2 | **OWNER**: provision `CODEX_TASK_RECOVERY_OPERATOR_TOKEN` in the Controller's live environment, then one Controller restart with the L12 read-back (`"intake":"paused"` again). Until then the recovery, settlement and closure routes answer 503 | owner credential |
| S3 | Settle the 18 rows with the record-only tool, one owner-confirmed step per row, in the settlement sheet's order (three release rows, then the handles E10, E8, E9, E1-E5, E6/E7, then the capacity claims, C2 first), following the tool's runbook (`docs/runbooks/legacy-unknown-settlement.md`, S01-S18): fresh read-only evidence, intent, dry run, one submission with a single-use nonce, read-back by nonce; after each step P12, P13 and 4.4. Intake stays paused | owner per row |
| S4 | After S18: `PRAGMA integrity_check`, `PRAGMA foreign_key_check`; zero `UNKNOWN` handles with empty `op_kind`, zero `UNKNOWN` capacity rows, zero `UNKNOWN` release rows; all other tables unchanged except the settled rows and their audit appends. Then the record-only legacy task closure (runbook section "Per-task closure after S18 (T01-T13)"), intake still paused: list the tasks through the read-only `GET /v1/recovery/legacy-unknown/tasks`; **all 13 legacy PLANNED tasks (E1-E7, R1, C1-C5) must be listed, each `closable: true`, with each attempt's fences naming its own sheet step's nonce, and nothing else listed**; any missing, extra or non-closable task stops the sequence for an owner decision. Then T01-T13 **one at a time** (sheet order R1, E1-E7, C2, C1, C3-C5): intent (task id, expected task SHA-256, nonce, fence nonces); dry-run (`POST /v1/recovery/legacy-unknown/closures` with `"dry_run": true`; changes: attempt and task to CANCELLED, ledger, event); owner confirmation of that task and the dry-run's `before_sha256`; one submission; read-back by nonce (`GET /v1/recovery/legacy-unknown/settlements/<nonce>`: kind `LEGACY_TASK_CLOSE`, outcome `closed_by_legacy_settlement`) and `GET /v1/tasks/{id}` = CANCELLED; 4.4 unchanged. A lost reply is settled by read-back by nonce, never by resubmission. After T13: the listing is empty, 13 more ledger rows and `task.legacy_closed` events, E8-E10 unchanged, no claim, admission or non-RELEASED handle for any of them. Board updated (D40 condition 3, `UNKNOWN` part) | owner per task |
| S4b | After T13, before S5 and S8, one task at a time, for the two task-only legacy PLANNED tasks (K5: no handle, claim or release row). Intent: task id, attempt id, and the pre-check that the shape query shows 0 handle, claim, admission, release, `execution_inputs` and maintenance rows and attempt number 1. One `POST /v1/tasks/{id}/cancellations` with `expected_attempt_id` and a fresh `idempotency_key`, from a `task-cancel` principal named under G6 (the route stays open while paused). Read-back: HTTP 200; `cancellation.state` SETTLED, `terminal_recorded` true, `cleanup_state` DONE, `outcome` CANCELLED, `idempotency_key` equal to the one sent; `GET /v1/tasks/{id}` CANCELLED with its attempt CANCELLED and the `task.cancellation_requested` and `task.cancelled` events; 4.4 unchanged (no platform call). A lost reply is settled by `GET /v1/tasks/{id}` and its events, never by resubmitting. After both: P12 returns **no rows** and `SELECT count(*) FROM tasks WHERE state='PLANNED'` is 0; this is the hold's final read-back before S8. Unlike T01-T13, these two tasks stay retryable after S8 (no ledger retry guard). **This route is never used on any of the 13 legacy tasks:** it would create a maintenance row, after which the closure refuses `not_fenced`, and on the E- and C-shaped tasks before S3 it would also start maintenance work | **OWNER** per task |
| S5 | Check and narrow the Controller's Proxmox token scope (D40 condition 2), before any platform mutation by the new build | **OWNER** (token operations are owner-only) |
| S6 | Worker image and template (G4): activate the image built from `<new-commit>` by digest; read back the template | **OWNER** |
| S7 | Cluster DNS (G9): P14 again, or the durable addon rollout | **OWNER**-informed |
| S8 | Only after all 13 tasks are closed, S4b is done and S5-S7 are done: turn the pause off. Remove the `PAUSE` line from the Controller drop-in (saved copy first), `daemon-reload`, one Controller restart; read back `systemctl show -p Environment` without the key, exactly one `controller intake` journal line for this start, not saying `PAUSED`, `GET /v1/health` `"intake":"open"`, `GET /v1/status` `"intake_paused":false`, and an L12-style snapshot (no row change from the restart). The next submission is S9's | **OWNER** |
| S9 | One execution acceptance: the owner submits one small task through the gateway from the guest (tunnel still closed); observe worker creation, a **mandatory Controller restart while the run is in progress** with read-back of the durable task, attempt and operation state, completion, F6 release (`VERIFY_STOPPED` passes with the expected name), release DONE; 4.4 shows exactly the expected Proxmox tasks and Kubernetes objects. An acceptance cell that is not observed stays open | **OWNER** |
| S10 | Re-run L9-L11 against the unpaused build | — |
| S11 | Reopen the UI BFF (after checking that the unchanged UI's request bodies pass the stricter API parsing, and after the UI BFF branch of section 3 if its hash differs) and the MCP tunnel | **OWNER** |
| S12 | Connect the scheduler (Hermes Kanban) to the gateway (D40) | **OWNER** |

## 11. Owner-gated steps (summary)

G2 (migration 23 option), G4 (image and template), G5 (operator and window),
G6 (on-guest credentials for verification, P8b, P16), G8 (ingress, credential
inventory, containment), G9 (DNS route); every live step L0-L12 (per-step
confirmation); L1 and L2 (outward-facing); the off-guest backup copy (4.1);
R2; S2 (credential), S3 (each of the 18 rows), S4 (each of the 13 closures and any non-closable task), S4b (each of the two cancellations), S5,
S6, S7, S8, S9, S11, S12.

## 12. Open questions

- Q1 (G2): option A or B (B is implemented as migration 25 and in review).
- Q2 (G4): where and how the worker image is built and made available to the
  workers (the image reference is a local digest; this repository holds no
  image recipe). The lane's activation record shows one Controller restart
  with a zero-active-task read-back for an image change.
- Q3: closed by the merge order in G1: the settlement tool and its closure
  are in `<new-commit>`; S1 applies only if the owner decides otherwise.
- Q4: the observation pass keeps per-attempt errors silent (5.1) and a
  persistent pass failure is only logged (deferred NB4); the hold relies on
  S0's read-backs, not on the journal.
- Q5 (G8): which containment for the Controller listener; whether any
  off-guest holder of a task-write or Session-operator credential exists.
- Q6: the unchanged UI sends request bodies that the stricter API parsing now
  checks (no unknown fields in messages); confirm before S11.
- Q7: the rehearsal does not exercise Session bootstrap (section 6, limits).
- Q8: closed by the orchestrator's decision: the two task-only legacy
  PLANNED tasks are cancelled in S4b.
