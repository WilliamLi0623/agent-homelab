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

Sources: the source tree at `28ceb73` (main plus the complete reviewed
Controller convergence stack plus the approved store audit fix); the three
approved sibling fixes that merge next to it (orchestrator `442e3dd`, k3s
`2d2236a`, gateway/API `d872681`); the follow-ups being implemented in
parallel (record-only `UNKNOWN` settlement tool, migration-23 guard migration,
intake pause switch); the settlement sheet for the 18 legacy `UNKNOWN` rows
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
| `<new-commit>`, `<new-tree>` | the deploy commit and its tree (section 3) |
| `<record-dir>` | a new root-only directory on the Controller guest for this redeploy's intents, receipts, snapshots, platform listings and the database backup, next to the database (`/var/lib/codex-controller/redeploy-<date>/`) |
| `<t8>` | the UTC start time of L8, as a Unix epoch |
| `<operator>` | the owner-named runtime operator for the Controller guest |

`DB` below means `/var/lib/codex-controller/controller.sqlite`, the
`--database` value of the Controller unit. `PAUSE` means
`CODEX_CONTROLLER_INTAKE_PAUSED=1`.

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
drop-ins name, adds one key (`PAUSE`) to `controller-live.env`, and, if the
owner chooses containment option (a) in G8, the Controller's
`<controller-listen>`. It changes no unit file, no principal and no credential.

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
  is `delete`; no `-wal`/`-shm` files. 48 tables, 98 triggers. File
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
- Intake pause switch (G7, implemented in parallel): with `PAUSE`, every route
  and loop that would create or dispatch work refuses (task submission,
  dispatch, retry, turn-starting messages, Session creation); read-only
  routes, the task-recovery and settlement operator routes and cancellation
  keep working.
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
| G1 Deploy commit | One signed `main` commit (`<new-commit>`) that contains `28ceb73`, the three sibling fixes `442e3dd`, `2d2236a`, `d872681`, the intake pause switch (G7) and, if chosen, the guard migration (G2-B), with both non-author reviews and green CI on that exact commit, on GitHub with the Verified label. If the record-only settlement tool is merged before G1 closes it is part of this commit; otherwise section 10 needs a second redeploy by this plan. | orchestrator |
| G2 Migration 23 divergence | **OWNER decision.** (A) Redeploy as is: the rowid clause and `execution_maintenance_binding` stay absent from the live schema. (B, recommended, being implemented as FU-guardmig; its notes will be `GUARDMIG-NOTES.md` in the orchestrator's inputs) An additive migration installs the hardened guards when they are absent; the expected migration set and read-backs in 4.2 then include that version. No row is rewritten either way. | owner |
| G3 Worker naming (F6) | P6 passes. A guest that a claim or release row names with a `status/current` name different from its expected hostname blocks the redeploy: every release of it would stop at `VERIFY_STOPPED`. | operator, read-only |
| G4 Worker image and template | **OWNER decision** on the order. The redeploy itself starts no worker. Before S9 (first execution): a worker image built from `<new-commit>` is activated by digest (`KUBERNETES_WORKER_IMAGE`) as its own live step, and the template `<template-id>` is read back (template flag, one root disk, the disk the image activation expects). The board's rule stands: the template is not rebuilt while it is unknown which template the Controller clones; this plan confirms it is `<template-id>` by configuration but does not rebuild it. | owner |
| G5 Runtime operator and window | The owner names `<operator>`, confirms nothing else touches the Controller guest, the gateway, the UI or K3s during the window (no K3s restart or upgrade in the window), and confirms the steps one by one. | owner |
| G6 Credentials for verification | **OWNER.** L9-L12 use the read-only principal, the `live-verifier` principal (probe submission only) and the gateway bearer credential, all already on the guest, without printing them; P8b uses the Controller's Kubernetes credential for read-only GETs. | owner |
| G7 Intake pause switch | `<new-commit>` contains the switch, and its tests show every creating or dispatching route and loop refusing with `PAUSE`, and read-only, recovery/settlement and cancellation routes working. The rehearsal (section 6) re-proves it on a copy of the live database. | orchestrator |
| G8 Hold containment and credential inventory | **OWNER.** (1) The owner reads the Cloudflare connector's remotely managed ingress (Cloudflare Zero Trust tunnel configuration) and confirms it maps only to the UI BFF's loopback port; the operator may cross-check privately with `journalctl -u cloudflared -o cat \| grep -m1 'Updated to new configuration'` and record only the list of local ports, never names. (2) The owner confirms the credential inventory in 7.2 and states whether any off-guest holder of a task-write or Session-operator credential exists. (3) The owner chooses one containment for the Controller listener while `PAUSE` is the main control: (a, recommended) bind `<controller-listen>` to loopback in the L7 drop-in (the gateway and UI BFF already use loopback URLs); (b) a temporary guest firewall rule; (c) a written statement that no off-guest holder exists. | owner |
| G9 Cluster DNS | **OWNER-informed.** Either the durable addon manifests of #196 are rolled out first as their own step (with that runbook's rehearsal), or P14 reads back the live toleration on all three addons immediately before L8 and again before S9. | owner |
| G10 Rehearsal | Section 6 passes: the new build, run for a fixed time on a copy of the backed-up database with no reachable platform, writes nothing except the migrations, attempts no platform connection, and refuses every intake probe. | operator |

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
- With G2-B, the guard migration's version also runs. Derive the expected set
  from the deploy commit, not from this document:
  `grep -o 'Version: [0-9]*' internal/store/sqlite.go`. Take the expected
  trigger names and count from `GUARDMIG-NOTES.md` and the migration source.

Read-back after the first start (L8):

```sh
sqlite3 -readonly DB "SELECT group_concat(version) FROM (SELECT version FROM schema_migrations ORDER BY version);"
# expect 1,...,20,22,23,24 (plus the G2-B version, if any)
sqlite3 -readonly DB "SELECT count(*) FROM sqlite_master WHERE type='trigger' AND sql LIKE '%schema24%';"
# expect 18
sqlite3 -readonly DB "SELECT count(*) FROM sqlite_master WHERE type='trigger';"
# expect 98 + 18 = 116, plus the triggers G2-B adds
# only with G2-B:
sqlite3 -readonly DB "SELECT instr(sql,'NEW.rowid IS NOT OLD.rowid')>0 FROM sqlite_master WHERE name='execution_maintenance_identity';"   # expect 1
sqlite3 -readonly DB "SELECT count(*) FROM sqlite_master WHERE type='trigger' AND name='execution_maintenance_binding';"                 # expect 1
```

(If G2-B installs the guards under other names, use the names in
`GUARDMIG-NOTES.md`; the assertion is that the rowid clause and the binding
guard are present.)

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
pvesh get /nodes/<pve-node>/tasks --since <t8> --limit 1000 --output-format json \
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
of `442e3dd` run only inside that pass or inside API handlers. Per-attempt
errors of a pass go into its report and are **not logged**; only a failure of
the whole pass is logged (and, with `442e3dd`, retried). The settlement tool
runs only when its operator route is called (S3). Session runtime code runs
only from operator routes.

| Work | Condition to act (write or platform call) | Current live input | Outcome on current rows |
| --- | --- | --- | --- |
| `PrepareSessionStartup` | a foreign-write mark; a STARTING tip epoch with a thread-start intent and no thread, stray thread or login fence; a binding with a pending operation | 0, 0, 0 (P13) | reads only |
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

After S3 (settlement) and S4 (cancellation), K1-K5 change: the settled
handles become RELEASED, the claims and LEGACY admissions disappear, the
release rows become DONE/COMPLETED, and the cancelled attempts become
terminal. Each S step re-runs P12 and the 5.1 predicates and records the new
categories before the next step.

## 6. Rehearsal on a copy (L6b, before L7)

Purpose: run the exact new binary against a copy of the backed-up database
for a fixed time with every platform endpoint unreachable, and prove that the
only writes are the migrations, that no platform connection is attempted, and
that `PAUSE` refuses every intake path. It runs on the Controller guest inside
a private network namespace, after L6 (binary staged) and before L7 (drop-ins
changed), while the old services are stopped. It uses no live credential.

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
     pointing at the rehearsal files, and `PAUSE`.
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
     python3 <record-dir>/rehearsal/run/recorder.py & sleep 1
     set -a; . <record-dir>/rehearsal/etc/controller.env; set +a
     timeout 180 <install-root>/<new-tree>/bin/codex-controller-v3 \
       --listen 127.0.0.1:18081 --database <record-dir>/rehearsal/db/controller.sqlite \
       > <record-dir>/rehearsal/run/controller.log 2>&1 &
     sleep 20; sh <record-dir>/rehearsal/run/probes.sh > <record-dir>/rehearsal/run/probes.log 2>&1
     wait'
   ```

5. `probes.sh` (inside the namespace, tokens from the run script): health and
   ready 200; `rehearsal-reader` `GET /v1/tasks` returns 33 tasks; with
   `rehearsal-writer`: `POST /v1/tasks` (complete valid body, new
   idempotency key), `POST /v1/tasks/<legacy PLANNED task>/dispatch`,
   `POST /v1/tasks/<same>/retry`, `POST /v1/tasks/<same>/messages`; with the
   rehearsal Session operator token: `POST /internal/v1/session-runtimes`
   (valid body). Expected: each creating or dispatching call is refused with
   the switch's typed refusal. The legacy task is chosen from the copy at run
   time and named only in the private log.
6. Evaluation after `timeout` ends the run (180 s, about 36 passes):
   `snap <record-dir>/rehearsal/db/controller.sqlite rehearsal` against
   `pre-stop`: only the migrations (4.3); 4.2 read-backs on the copy;
   `connections.log` empty; `controller.log` shows the listen line and no
   `open controller store` error; every probe as expected.

Pass: all of step 6. Fail: the window stops here (R0); the rehearsal
directory is kept for analysis. The copy is never used for anything else.

Limits: the rehearsal has no Session bootstrap configuration (bootstrap paths
need the live SSH material), so Session bootstrap code is not exercised; it
runs only from operator routes, which `PAUSE` refuses for creation. The
rehearsal's fresh master key differs from the live one; only the two
non-pending `execution_inputs` rows reference a key, and no pending path reads
them.

## 7. Preflight (read-only, immediately before the window)

### 7.1 Checks

Each check records its output in `<record-dir>` once that directory exists
(L0); before that, in the operator's private log. Any mismatch aborts the
window before L1.

| # | Check | Command (on the Proxmox host unless noted) | Expected |
| --- | --- | --- | --- |
| P1 | Running build is the recorded one | `pct exec <controller-ctid> -- systemctl show codex-controller-v3 codex-mcp-gateway codex-task-ui-bff -p MainPID -p NRestarts -p ActiveState`; `sha256sum /proc/<pid>/exe` per service | active; hashes `769ce79f…`, `9769188…`, `fd72c8c3…` |
| P2 | Drop-ins as in 1.1 | `systemctl cat` for the three units; `stat -c '%U:%G %a'` on each drop-in | `ExecStart` under `<install-root>/<old-tree>/bin/`; modes as in 1.1 |
| P3 | Environment keys unchanged | for each environment file in 1.1: `sed -n 's/^\([A-Za-z_][A-Za-z0-9_]*\)=.*/\1/p' <file> \| sort` (names only) | same key sets as on 2026-12-04; `PAUSE` not yet present |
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
| P13 | Startup and maintenance predicates | the 5.1 predicates as `count(*)` queries | 0, 0, 0; retention 0; no pending maintenance |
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
| L6b | Rehearsal (G10) | section 6 | section 6, step 6 | the window ends: R0 |
| L7 | Point the Controller and gateway drop-ins at the new build and set `PAUSE` | copy both `zz-controller-revival.conf` files and `controller-live.env` to `<record-dir>/before/`; write the drop-ins, which differ only in the tree component of `ExecStart` (and, with G8 option (a), `<controller-listen>` set to a loopback address); append `PAUSE` to `controller-live.env` preserving root:root 0600; `systemctl daemon-reload` | `systemctl cat` shows the new path; `diff` against the saved copies shows only those changes; key-name listing of `controller-live.env` = previous set plus `CODEX_CONTROLLER_INTAKE_PAUSED` | restore the three files, `daemon-reload`, read back; undo L4-L1 |
| L8 | Start the new Controller once (migrations run), paused | P14 again; `systemctl start codex-controller-v3`; record `<t8>` | active; `sha256sum /proc/<pid>/exe` = new hash; journal shows `controller listening`, no `open controller store` error; 4.2 read-backs; health/ready 200; after 60 s `snap DB post-start`: only the migrations; 4.4 (`post-start`): unchanged | stop the Controller; then R1 (section 9) if its conditions hold, else stop and assess (R2) |
| L9 | **OWNER (G6)**: authentication and intake read-back | from the guest, without echoing credentials: anonymous `GET /v1/tasks`; read-only principal `GET /v1/tasks` and `POST /v1/tasks` (empty body); `live-verifier` `POST /v1/tasks` with a complete valid body and a fresh idempotency key | 401; 200 with 33 tasks; 403; the switch's typed refusal, and afterwards `SELECT count(*) FROM tasks` = 33 and no row with that idempotency key in `tasks` or `task_intake`; `snap` unchanged | stop the Controller; R1 |
| L10 | Start the new gateway | `systemctl start codex-mcp-gateway` | active; new hash; listens only on `<gateway-listen>`; `/proc/<pid>/environ` key names contain no `PROXMOX_*`, `KUBERNETES_TOKEN`, `CODEX_MODEL_SECRET_KEY`; the database path is not readable by the service user | stop the gateway; R1 |
| L11 | **OWNER (G6)**: authenticated tool use through the gateway | from the guest, JSON-RPC `POST` to `<gateway-listen>` with the gateway bearer credential, in this order: `initialize` (`protocolVersion` `2025-06-18`, empty `capabilities`, a `clientInfo`), `notifications/initialized` (expect 202), `tools/list`, `tools/call` `list_tasks`, `tools/call` `get_task` on one legacy task; then one `initialize` without a credential. No session header is used by this transport | tool list includes the read-only tools; `list_tasks` returns 33 tasks; `get_task` returns the task with its state unchanged; the call without a credential is refused; Controller journal shows allowed reads by the gateway principal only; `snap` unchanged | stop the gateway; R1 |
| L12 | Restart recovery during in-flight read-only work | `snap DB pre-restart`; open `GET /v1/tasks/<legacy task>/events/stream` with the read-only principal and keep it open; wait until at least one observation pass has run (5 s); `systemctl restart codex-controller-v3` | new PID; same hash; ledger unchanged (no migration re-applied); the stream ends without a partial event and a reconnect from the last cursor returns the same events; `snap DB post-restart` = `pre-restart`; health/ready 200; L9's refused probe and L11's `list_tasks` repeated with the same results; 4.4 (`post-restart`) unchanged | stop the Controller and gateway; R1 if its conditions still hold, else R2 assessment |
| L13 | Hold | none: the UI BFF and the MCP tunnel stay stopped; `PAUSE` stays on | both inactive; `PAUSE` present by key name | — |

After L13 the redeploy is complete; the scheduler is not connected. A restart
of a run in progress is not proven by L12 (no work is running); it is a
mandatory part of S9.

## 9. Rollback and the point of no return

**Point of no return:** the first of (a) a row written by the new build other
than the migrations (a `snap` difference outside 4.3's allowance), (b) a
platform effect after `<t8>` shown by 4.4 (a Proxmox task on a worker or
Session VMID, or a change in the guest, Job, Pod or Node listings), (c) the
first settlement step (S3), (d) the first cancellation (S4), (e) the first
accepted task (S9). With G10 passed, none of (a)-(b) is expected before S3.
Restoring the backup after that point would erase evidence of real effects;
it is never done.

| Class | When | Action | Result |
| --- | --- | --- | --- |
| R0 | Before L8 started the new Controller, or L8 failed before the migration committed (ledger still ends at 23) | restore the saved drop-ins and `controller-live.env` (if L7 ran), `daemon-reload`, start Controller, gateway, UI BFF, tunnel in that order; read back P1 | old build on the untouched database |
| R1 | After L8, before the point of no return | stop gateway and Controller; **then** `snap DB pre-restore` and 4.4 (`pre-restore`). Only if `pre-restore` differs from `pre-stop` by the migrations alone and 4.4 shows no platform effect since `<t8>`: `cp --preserve` `<record-dir>/pre-redeploy.sqlite` over `DB` (no `-journal` present); `sha256sum DB` equals the backup hash; restore drop-ins and `controller-live.env`; `daemon-reload`; start Controller, verify P1 and P5 (ledger back to 23, 98 triggers); then gateway, UI BFF, tunnel. If either check fails, do not restore: R2 | old build on the pre-redeploy database; nothing lost because nothing else was written |
| R2 | After the point of no return, or when R1's checks fail | no database restore. Default: fix forward with a reviewed change. A binary-only return to the old build on the migrated database is an **OWNER** decision taken on a read-only assessment of the rows written since `<t8>`. By source reading, the old build ignores extra ledger versions and never deletes from or replaces rows in the tables migration 24 guards; with G2-B the assessment must also check the old build's `execution_maintenance` writes (it sets `binding_json` only while `stop_request_json` is empty, and `absence_binding_json` separately) against the guard migration's triggers. The old gateway goes back together with the old Controller | — |

## 10. Order after the redeploy

No new work is accepted until the 18 legacy `UNKNOWN` rows are settled and
the stale tasks are cancelled. `PAUSE` enforces this in the Controller; the
closed tunnel and UI, the G8 containment and the unconnected scheduler are
defence in depth. Each step keeps the per-step rule of section 8.

| Step | What | Gate |
| --- | --- | --- |
| S0 | Hold read-back at the start of every working session: `SELECT count(*), max(created_at) FROM tasks`, `SELECT count(*), max(updated_at) FROM sessions`, the same for `session_epochs` and `session_runtime_bindings`, all unchanged since L12; `PAUSE` present; tunnel and UI BFF inactive; 4.4 unchanged | — |
| S1 | If the settlement tool was not in `<new-commit>`: redeploy its merge commit with sections 3-9 (its own G1, rehearsal and `PAUSE`) | G1 for that commit |
| S2 | **OWNER**: provision `CODEX_TASK_RECOVERY_OPERATOR_TOKEN` in the Controller's live environment, then one Controller restart with the L12 read-back. Until then the recovery and settlement routes answer 503 | owner credential |
| S3 | Settle the 18 rows with the record-only tool, one owner-confirmed step per row, in the settlement sheet's order (three release rows, then the handles E10, E8, E9, E1-E5, E6/E7, then the capacity claims, C2 first), following the tool's runbook: fresh read-only evidence, intent, dry run, one submission with a single-use nonce, read-back by nonce; after each step P12, P13 and 4.4 | owner per row |
| S4 | After the last row: `PRAGMA integrity_check`, `PRAGMA foreign_key_check`; zero `UNKNOWN` handles with empty `op_kind`, zero `UNKNOWN` capacity rows, zero `UNKNOWN` release rows; all other tables unchanged except the settled rows and their audit appends. Then cancel the five stale September PLANNED tasks whose capacity claims S3 released, through the normal cancellation API (`POST /v1/tasks/{id}/cancellations` with a fresh idempotency key), **one at a time**: intent; one submission; read-back of the task, attempt, maintenance row and receipt (`idempotency_key` equal to the request); 4.4 unchanged (no Proxmox task; Kubernetes reads only); P13 retention predicate still 0. Board updated (D40 condition 3, `UNKNOWN` part) | owner per task |
| S5 | Check and narrow the Controller's Proxmox token scope (D40 condition 2), before any platform mutation by the new build | **OWNER** (token operations are owner-only) |
| S6 | Worker image and template (G4): activate the image built from `<new-commit>` by digest; read back the template | **OWNER** |
| S7 | Cluster DNS (G9): P14 again, or the durable addon rollout | **OWNER**-informed |
| S8 | Turn `PAUSE` off: remove the key from `controller-live.env`, one Controller restart; read back by key name and by an L12-style read-back; the next submission is S9's | **OWNER** |
| S9 | One execution acceptance: the owner submits one small task through the gateway from the guest (tunnel still closed); observe worker creation, a **mandatory Controller restart while the run is in progress** with read-back of the durable task, attempt and operation state, completion, F6 release (`VERIFY_STOPPED` passes with the expected name), release DONE; 4.4 shows exactly the expected Proxmox tasks and Kubernetes objects. An acceptance cell that is not observed stays open | **OWNER** |
| S10 | Re-run L9-L11 against the unpaused build | — |
| S11 | Reopen the UI BFF (after checking that the unchanged UI's request bodies pass the stricter API parsing, and after the UI BFF branch of section 3 if its hash differs) and the MCP tunnel | **OWNER** |
| S12 | Connect the scheduler (Hermes Kanban) to the gateway (D40) | **OWNER** |

## 11. Owner-gated steps (summary)

G2 (migration 23 option), G4 (image and template), G5 (operator and window),
G6 (on-guest credentials for verification, P8b), G8 (ingress, credential
inventory, containment), G9 (DNS route); every live step L0-L12 (per-step
confirmation); L1 and L2 (outward-facing); the off-guest backup copy (4.1);
R2; S2 (credential), S3 (each of the 18 rows), S4 (each cancellation), S5,
S6, S7, S8, S9, S11, S12.

## 12. Open questions

- Q1 (G2): option A or B (B being implemented).
- Q2 (G4): where and how the worker image is built and made available to the
  workers (the image reference is a local digest; this repository holds no
  image recipe). The lane's activation record shows one Controller restart
  with a zero-active-task read-back for an image change.
- Q3: whether the settlement tool is in `<new-commit>` (one redeploy) or
  follows it (S1).
- Q4: the observation pass keeps per-attempt errors silent (5.1) and a
  persistent pass failure is only logged (deferred NB4); the hold relies on
  S0's read-backs, not on the journal.
- Q5 (G8): which containment for the Controller listener; whether any
  off-guest holder of a task-write or Session-operator credential exists.
- Q6: the unchanged UI sends request bodies that the stricter API parsing now
  checks (no unknown fields in messages); confirm before S11.
- Q7: the rehearsal does not exercise Session bootstrap (section 6, limits).
