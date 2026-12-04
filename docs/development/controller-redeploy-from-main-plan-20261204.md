# Controller redeploy from `main`: ordered plan (2026-12-04)

Status: **plan only. Nothing in this document has been executed.** It replaces
the Controller build that runs on the Controller guest (the revival lane's
unpublished build of tree `b5fe833`, database at schema 23) with a build of the
reviewed convergence tree. Every live step needs the owner's confirmation of
that exact step (AGENTS.md, "Destructive and outward-facing actions" and
"Live infrastructure changes"). The steps marked **OWNER** below also need an
owner decision or owner-held credential beyond that confirmation.

Sources: the source tree at `28ceb73` (main plus the complete reviewed
Controller convergence stack plus the approved store audit fix); the three
approved sibling fixes that will merge next to it (orchestrator `442e3dd`,
k3s `2d2236a`, gateway/API `d872681`); the settlement sheet for the 18 legacy
`UNKNOWN` rows (owner decision 4A, 2026-11-30); and read-only observations of
the live Controller guest, Proxmox host and K3s guest on 2026-12-04 (section
1.2). Values that are deployment configuration are written as placeholders:

| Placeholder | Meaning (where the value lives) |
| --- | --- |
| `<controller-ctid>` | Controller guest container ID (deployment inventory) |
| `<k3s-ctid>` | K3s control guest container ID (deployment inventory) |
| `<pve-node>` | Proxmox node name (`PROXMOX_NODE`) |
| `<controller-listen>` | Controller `--listen` value, set in the Controller unit drop-in |
| `<gateway-listen>` | `MCP_GATEWAY_LISTEN` |
| `<worker-namespace>` | `KUBERNETES_NAMESPACE` |
| `<config-dir>` | the private directory that holds the Controller's live environment, execution config and principals (named by `CODEX_CONTROLLER_EXECUTION_CONFIG` and `CODEX_CONTROLLER_PRINCIPALS_FILE`) |
| `<install-root>` | the versioned executable root; one directory per source tree, each with `bin/`, `ui/` and `manifest.json` |
| `<old-tree>` | the running tree, `b5fe833…` (full 40-hex tree ID, read from the drop-ins) |
| `<new-commit>`, `<new-tree>` | the deploy commit and its tree (section 3) |
| `<record-dir>` | a new root-only directory on the Controller guest for this redeploy's intents, receipts, snapshots and the database backup, next to the database (`/var/lib/codex-controller/redeploy-<date>/`) |
| `<operator>` | the owner-named runtime operator for the Controller guest |

`DB` below means `/var/lib/codex-controller/controller.sqlite`, the
`--database` value of the Controller unit.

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

This plan changes only the build directory that the drop-ins name. It changes
no unit file, no environment file, no principal and no credential.

### 1.2 Facts read live on 2026-12-04 (read-only)

- All four units active since the host reboot of 2026-11-19, `NRestarts=0`.
  Controller journal since then: only the start, the listen line and one
  authenticated read by the gateway principal. Latest task row 2026-11-10,
  latest task event 2026-11-10.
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
  `release_recovery_confirmations` 0; sessions PROVISIONING 2. This is the
  settlement sheet's 18 `UNKNOWN` rows, unchanged.
- No attempt is CREATED or STARTING with a DONE release or a RELEASED handle,
  so the new released-unstarted settlement path (orchestrator fix `442e3dd`)
  has no input at first start.
- Migration 23 on the live database is the **older text**: the
  `execution_maintenance_identity` trigger has no `NEW.rowid IS NOT OLD.rowid`
  clause and the `execution_maintenance_binding` trigger does not exist
  (section 2, gate G2).
- All eight tables that migration 24 guards exist in the live database.
- Environment variable **names** read by this tree's Controller, gateway and
  UI BFF are identical to those of the running tree; no new variable is
  required. `CODEX_TASK_RECOVERY_OPERATOR_TOKEN` is not configured on the
  Controller, so the task-recovery routes answer 503 today.
- The gateway's effective `MCP_GATEWAY_DATABASE` is empty (the live drop-in
  file overrides the older file), so the gateway has no persistent database:
  no gateway migration or backup is needed. Its listen address and the
  Controller URLs of the gateway and UI BFF are canonical loopback IP
  addresses; the Controller listens on all interfaces (see open question Q5).
- Controller principals: gateway, UI and live-verifier principals hold the
  task-write scopes; a read-only principal holds `read` only. The UI BFF is
  reachable from outside through the guest's Cloudflare connector, and the
  gateway through `codex-mcp-tunnel`.
- Worker naming (section 2, G3): all 16 `release_progress.kube_node` values
  equal `capacity.DynamicHostname(vmid, generation)`; for every container in
  the worker range on Proxmox, `status/current` `name` equals the config
  `hostname`.
- K3s: a GET of an absent Job returns the typed Kubernetes `NotFound` status
  (group `batch`, kind `jobs`); `KUBERNETES_BASE_URL` is an `https` URL on the
  API server port with an empty path (no proxy path prefix). Nodes: 1 Ready,
  4 NotReady (legacy); `kube-system` Pods all Running.
- Disk: the Controller guest root has about 25 GiB free.

### 1.3 What changes between the running tree and the deploy tree

- Store: migration 24 is new (18 `BEFORE` triggers, no table or row change).
  Migration 23's text was hardened in place on 2026-12-01 (`52a2847`); a
  database that already recorded 23 does not receive that hardening (G2).
  SQLite connections now use `_txlock=immediate`.
- Controller: the database path must be a plain filesystem path (no `?`,
  `file:` or `..`); the live value is. With `d872681`, the production Proxmox
  HTTP client has a 60 s per-exchange deadline (constant, not configuration).
  With `2d2236a`, every Kubernetes request has a 30 s deadline (constant),
  Kubernetes `NotFound` counts as absence only with a typed, attributed
  `Status` body, and cordon/delete receipts must carry the expected
  `apiVersion`. With `442e3dd`, `VerifyStopped` requires the Proxmox guest
  name to equal the expected worker hostname (F6), a refused dispatch is
  settled as EXECUTION_FAILED after its release, and a failed observation
  pass is retried instead of ending the loop.
- API and gateway (`d872681`): cancellation receipts carry `idempotency_key`
  and the new gateway refuses a keyed cancellation receipt without it or with
  another key; message receipts must carry the caller's `task_id` and a
  `created_at`; request bodies are parsed strictly (one object, no duplicate
  or unknown fields, 413 over the limit); the gateway refuses every
  unspecified or ambiguous numeric listen address. **The gateway and the
  Controller must therefore be replaced together and rolled back together;**
  the new gateway against the old Controller fails every keyed cancellation.
- Worker side (`cmd/agentd`, `internal/agentd`, `internal/workerprotocol`,
  `internal/workerartifact`, `internal/repositorysource`,
  `internal/controllercustody`) changed since `b5fe833`. The worker image named
  by `KUBERNETES_WORKER_IMAGE` still carries the old `codex-agentd` (G4).
- UI BFF (`cmd/task-ui-bff`, `internal/safehttp`) and `ui/` are unchanged
  since `b5fe833`.

## 2. Gates before any live step

None of these is a live mutation. The redeploy does not start until each is
closed and recorded on the board.

| Gate | Condition | Who |
| --- | --- | --- |
| G1 Deploy commit | One signed `main` commit (`<new-commit>`) that contains `28ceb73` and the three sibling fixes `442e3dd`, `2d2236a`, `d872681`, with both non-author reviews and green CI on that exact commit, and that is on GitHub with the Verified label. If the record-only `UNKNOWN` reconciliation tool (FU-unknowntool) is merged before G1 closes, it is part of this commit; otherwise section 8 needs a second redeploy by this same plan. | orchestrator |
| G2 Migration 23 divergence | **OWNER decision.** The live database recorded the older migration 23, so the rowid clause on `execution_maintenance_identity` and the `execution_maintenance_binding` trigger will not exist after this redeploy. (A) Redeploy as is; the source-level guards of the convergence stack are then absent from the live schema until a later migration adds them. (B, recommended) First review and merge an additive migration that installs the missing guards when they are absent, then deploy that commit; the expected migration set in section 4.2 grows by that version. Either way, no row is rewritten. | owner |
| G3 Worker naming (F6) | Read-only checks in section 5, P6, all pass. If any worker-range guest that the Controller owns has a `status/current` name different from its expected hostname, every release of that worker stops at `VERIFY_STOPPED`; stop and decide before redeploying. | operator, read-only |
| G4 Worker image | **OWNER decision** on the order. The redeploy itself starts no worker. Before the first new execution (section 8, step S6) a worker image built from `<new-commit>` must be activated by its digest (`KUBERNETES_WORKER_IMAGE`), as its own live step with its own intent and read-back. Building and importing that image is outside this repository (open question Q2). | owner |
| G5 Runtime operator and window | The owner names `<operator>`, confirms that nothing else touches the Controller guest, the gateway or the UI during the window, and confirms the steps in section 6 one by one. | owner |
| G6 Credentials for verification | **OWNER.** Verification in section 6 uses the read-only Controller principal and the gateway bearer credential, both already on the guest, without printing them. Using them needs the owner's confirmation (AGENTS.md: credentials beyond those a task names). | owner |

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
sha256, `ui_files`, `ui_source_tree`). Record in the redeploy receipt:
`<new-commit>`, `<new-tree>`, the go version, the four binary hashes, the
archive digest and the manifest digest.

UI: `ui/` is unchanged since `b5fe833`, so the UI files are copied from
`<install-root>/<old-tree>/ui/` into the new directory and their hashes
compared with `ui_files`; no `npm` build is required unless `ui/` changed by
`<new-commit>` (then build with `npm --prefix ui ci --no-audit --no-fund` and
`npm --prefix ui run build`, and record the hashes). If the rebuilt
`codex-task-ui-bff` equals the running `fd72c8c3…`, the UI BFF is not
replaced (its drop-in keeps naming the old tree, including
`TASK_UI_STATIC_DIR`, which points into `<install-root>/<old-tree>/ui`).

`codex-agentd` is not installed on the Controller guest; it is the input to
the worker image (G4).

Transfer: one archive of `out/` with its sha256 recorded before transfer and
read back after transfer on the guest.

## 4. Database: backup, migrations, restore point

### 4.1 Backup

The backup is taken with the Controller stopped (section 6, L5). With
`journal_mode=delete` and the Controller stopped, the database file is
complete on its own once no hot journal exists:

```sh
test ! -e DB-journal && test ! -e DB-wal          # abort if either exists
install -d -m 0700 -o root -g root <record-dir>
cp --preserve=mode,ownership,timestamps DB <record-dir>/pre-redeploy.sqlite
sha256sum DB <record-dir>/pre-redeploy.sqlite       # must be equal
sqlite3 -readonly <record-dir>/pre-redeploy.sqlite 'PRAGMA integrity_check; PRAGMA foreign_key_check;'
```

Expected: equal hashes, `ok`, no foreign-key rows. The backup is the restore
point for rollback class R1 (section 7). It is retained (never deleted without
the owner, as for every retained backup).

### 4.2 Migrations that will run

The store migrates on open, inside one SQLite transaction, applying every
version in `schemaMigrations` whose number is not in `schema_migrations`.
Unknown extra versions in the ledger are ignored.

- On the live database (1-20, 22, 23 recorded) this tree applies **only
  version 24**: 18 `BEFORE` triggers on `session_runtime_bindings` (3),
  `session_runtime_replacements` (2), `session_epochs` (3), `sessions` (2),
  `session_bootstrap_checkpoints` (3), `session_op_settlements` (1),
  `session_runtime_binding_history` (1) and `task_events` (3). No table, column
  or row changes. Version 21 does not exist in this tree and is not applied.
  Version 23 is not re-run (G2).
- If G2 option B or the reconciliation tool adds a version, it is listed in
  `<new-commit>`'s `internal/store/sqlite.go`. Derive the expected set from
  the deploy commit, not from this document:
  `grep -o 'Version: [0-9]*' internal/store/sqlite.go`.
- A migration failure rolls back the whole transaction; the Controller then
  refuses to start (`open controller store: apply migration …`) and the
  database stays at its previous version.

Read-back after the first start (L8):

```sh
sqlite3 -readonly DB "SELECT group_concat(version) FROM (SELECT version FROM schema_migrations ORDER BY version);"
# expect 1,...,20,22,23,24 (plus any version from G2-B / the tool)
sqlite3 -readonly DB "SELECT count(*) FROM sqlite_master WHERE type='trigger';"
# expect 98 + 18 = 116 (plus any trigger from an added version)
sqlite3 -readonly DB "SELECT count(*) FROM sqlite_master WHERE type='trigger' AND sql LIKE '%schema24%';"
# expect 18
```

### 4.3 Table snapshot

Used before the stop (L4), after the first start (L8) and around the restart
(L11). It records each table's row count and the sha256 of its rows; it reads
only.

```sh
snap() {  # $1 = label
  for t in $(sqlite3 -readonly DB "SELECT name FROM sqlite_master WHERE type='table' AND name NOT LIKE 'sqlite_%' ORDER BY name"); do
    if sqlite3 -readonly DB "SELECT 1 FROM sqlite_master WHERE name='$t' AND sql LIKE '%WITHOUT ROWID%'" | grep -q 1; then
      o=$(sqlite3 -readonly DB "SELECT group_concat(cid+1) FROM pragma_table_info('$t')")
    else o=rowid; fi
    printf '%s %s %s\n' "$t" "$(sqlite3 -readonly DB "SELECT count(*) FROM \"$t\"")" \
      "$(sqlite3 -readonly -csv DB "SELECT * FROM \"$t\" ORDER BY $o" | sha256sum | cut -d' ' -f1)"
  done > <record-dir>/snapshot-$1.txt
}
```

## 5. Preflight (read-only, immediately before the window)

Each check records its output in `<record-dir>` once that directory exists
(L0); before that, in the operator's private log. Any mismatch aborts the
window before L1.

| # | Check | Command (on the Proxmox host unless noted) | Expected |
| --- | --- | --- | --- |
| P1 | Running build is the recorded one | `pct exec <controller-ctid> -- systemctl show codex-controller-v3 codex-mcp-gateway codex-task-ui-bff -p MainPID -p NRestarts -p ActiveState`; `sha256sum /proc/<pid>/exe` per service | active; hashes `769ce79f…`, `9769188…`, `fd72c8c3…` |
| P2 | Drop-ins as in 1.1 | `systemctl cat` for the three units; `stat -c '%U:%G %a'` on each drop-in | `ExecStart` under `<install-root>/<old-tree>/bin/`; modes as in 1.1 |
| P3 | Environment keys unchanged | for each environment file in 1.1: `sed -n 's/^\([A-Za-z_][A-Za-z0-9_]*\)=.*/\1/p' <file> \| sort` (names only, never values) | same key sets as on 2026-12-04; `HOMELAB_LEGACY_EXECUTABLE_UNFREEZE`, `CODEX_CONTROLLER_AUTH_MODE`, `CODEX_CONTROLLER_EXECUTION_CONFIG`, `CODEX_CONTROLLER_PRINCIPALS_FILE` present |
| P4 | Execution config files | `stat -c '%U:%G %a %h'` on the files named by `CODEX_CONTROLLER_EXECUTION_CONFIG` and `CODEX_CONTROLLER_PRINCIPALS_FILE` and on the files the execution config names | root:root 0600, one link (the Controller refuses otherwise) |
| P5 | Database state | `sqlite3 -readonly DB` with the ledger and count queries of 1.2, plus `SELECT instr(sql,'NEW.rowid IS NOT OLD.rowid') FROM sqlite_master WHERE name='execution_maintenance_identity'` and `SELECT count(*) FROM sqlite_master WHERE name='execution_maintenance_binding'` | ledger 1-20,22,23; counts exactly as in 1.2; `0` and `0` (G2 state) |
| P6 | F6 worker naming | see below | all `yes`; no unexpected guest |
| P7 | No work in flight | P5 counts plus `SELECT count(*) FROM tasks WHERE state NOT IN ('PLANNED','SUCCEEDED','FAILED','CANCELLED')`; `SELECT count(*) FROM execution_handles WHERE op_id != ''`; `SELECT count(*) FROM execution_maintenance WHERE state != 'SETTLED'` | `0`, `0`, `0`; the 15 PLANNED tasks are the legacy ones |
| P8 | Kubernetes absence evidence | `pct exec <k3s-ctid> -- /usr/local/bin/k3s kubectl get --raw /apis/batch/v1/namespaces/<worker-namespace>/jobs/<absent-probe-name>` | `Error from server (NotFound): jobs.batch "<absent-probe-name>" not found` (typed Status; the new Controller treats an untyped 404 as UNKNOWN) |
| P9 | Disk | `pct exec <controller-ctid> -- df -h /var/lib/codex-controller /usr/local` | room for one database copy and one build directory (about 50 MiB) |
| P10 | Gateway listen rule | names only: classify `MCP_GATEWAY_LISTEN`'s host with a parser without printing it | canonical IP, not unspecified (the new gateway refuses `0.0.0.0`, `::`, `*`, `[::0]`, `0`, `0x0` and similar) |
| P11 | Build artifacts | `sha256sum` of the transferred archive on the guest | equals the recorded digest |

P6, F6 worker naming (deferred note NB6). The orchestrator fix compares the
Proxmox guest's `status/current` `name` with the expected worker hostname
`codex-lxc-<vmid>-<normalized generation>` (`capacity.DynamicHostname`,
truncated to 63 characters). Run on the Proxmox host:

```sh
N=<pve-node>
for id in $(pvesh get /cluster/resources --type vm --output-format json \
            | python3 -c 'import json,sys; [print(r["vmid"]) for r in json.load(sys.stdin) if r["type"]=="lxc" and 3000<=r["vmid"]<=3899]'); do
  name=$(pvesh get /nodes/$N/lxc/$id/status/current --output-format json | python3 -c 'import json,sys; print(json.load(sys.stdin).get("name",""))')
  host=$(pvesh get /nodes/$N/lxc/$id/config --output-format json | python3 -c 'import json,sys; print(json.load(sys.stdin).get("hostname",""))')
  echo "$id name_equals_config_hostname=$([ "$name" = "$host" ] && echo yes || echo no)"
done
```

and on the Controller guest compare every stored expected name with the
function, using a build of `<new-commit>` on the build host fed with the
`(vmid, generation, kube_node)` rows of `release_progress` and
`capacity_nodes` (printing only match counts). On 2026-12-04: every
worker-range container satisfies `name == hostname`, all 16 stored names
match the function, and no capacity claim owns a present guest (the five
claims are `UNKNOWN` for absent VMIDs). A guest the Controller will own later
is created with `hostname=DynamicHostname(...)` by the clone request, so its
`status/current` name matches by construction. A mismatch on a guest that a
claim or release row names blocks the redeploy (G3).

## 6. Live sequence

Every step: write the intent line to `<record-dir>/intent.jsonl` (time,
operator, step, target identity, expected state) and `sync` it before the
submission; submit **once**; read back; write the receipt line. An unclear
outcome is settled by reading back, never by repeating the submission. The
owner confirms each step before it is submitted.

| Step | Intent | Single submission | Read-back | Abort action |
| --- | --- | --- | --- | --- |
| L0 | Create the record directory | `install -d -m 0700 -o root -g root <record-dir>` | `stat` shows root:root 0700, empty | none needed; stop |
| L1 | **OWNER**: close outside entry for new work (MCP tunnel) | `systemctl stop codex-mcp-tunnel` | `systemctl show -p ActiveState` = inactive; its listener absent in `ss -ltn` | `systemctl start codex-mcp-tunnel`; stop |
| L2 | **OWNER**: close outside entry for new work (UI) | `systemctl stop codex-task-ui-bff` | inactive; its listener absent | start it again; undo L1; stop |
| L3 | Stop the old gateway | `systemctl stop codex-mcp-gateway` | inactive; listener absent | start it; undo L2, L1; stop |
| L4 | Stop the old Controller after a zero-work read-back | repeat P5/P7 and `snap pre-stop`, then `systemctl stop codex-controller-v3` | inactive; old PID gone; `ss -ltn` has no Controller listener; `controller.lock` no longer held (`fuser` empty) | `systemctl start codex-controller-v3`, verify P1 hash; undo L3-L1; stop |
| L5 | Back up the database | section 4.1 | equal sha256, `ok`, no FK rows; record both | no change made to `DB`; restart old services (undo L4-L1); stop |
| L6 | Stage the new build (no activation) | unpack the archive into `<install-root>/<new-tree>/` (root:root, dirs 0755, binaries 0755, `manifest.json` 0644) | `sha256sum` of each file equals the build record | remove only the new directory's files you just wrote if the owner confirms; otherwise leave it inert; undo L4-L1 |
| L7 | Point the Controller and gateway drop-ins at the new build | copy both current `zz-controller-revival.conf` files to `<record-dir>/dropins-old/`; write the new files, which differ only in the tree component of `ExecStart`; `systemctl daemon-reload` | `systemctl cat` shows the new path; `diff` against the saved copies shows only that component; modes root:root 0644 | copy the saved drop-ins back, `daemon-reload`, read back; undo L4-L1 |
| L8 | Start the new Controller once (migration 24 runs) | `systemctl start codex-controller-v3` | active; `sha256sum /proc/<pid>/exe` = new hash; journal shows `controller listening` and no `open controller store` error; section 4.2 read-back; `snap post-start` and `diff` with `pre-stop`: only `schema_migrations` differs (one more row per new version); `GET /v1/health` and `GET /v1/ready` 200 | if it does not start: nothing past the migration transaction ran; R0. If the snapshot shows any other change: stop the Controller (`systemctl stop`), read back, do not restore, report (R2 assessment) |
| L9 | **OWNER (G6)**: Controller authentication read-back | from the guest, without echoing tokens: anonymous `GET /v1/tasks`; read-only principal `GET /v1/tasks`; read-only principal `POST /v1/tasks` with an empty body | 401; 200 with 33 tasks; 403 (scope refusal before body parsing, no task created) | stop the Controller; R1 |
| L10 | Start the new gateway | `systemctl start codex-mcp-gateway` | active; new hash; listens only on `<gateway-listen>`; `/proc/<pid>/environ` key names contain no `PROXMOX_*`, `KUBERNETES_TOKEN`, `CODEX_MODEL_SECRET_KEY`; the database path is not readable by the service user | stop the gateway; R1 |
| L11 | **OWNER (G6)**: authenticated tool use through the gateway | from the guest, MCP JSON-RPC `POST` to `<gateway-listen>`: `tools/list`, then `tools/call list_tasks` with the gateway bearer credential; once without a credential | tool list includes the read-only tools; `list_tasks` returns the same task count as the database; unauthenticated call refused; Controller journal shows one allowed read by the gateway principal; no write route in the journal | stop the gateway; R1 |
| L12 | Restart recovery | `snap pre-restart`; `systemctl restart codex-controller-v3` | new PID; same hash; ledger unchanged (no migration re-applied); `snap post-restart` equals `pre-restart`; health/ready 200; L11's `list_tasks` repeated returns the same result | stop the Controller and gateway; R1 if snapshots still equal `post-start`, else R2 assessment |
| L13 | Hold | none: `codex-task-ui-bff` and `codex-mcp-tunnel` stay stopped | `systemctl is-active` = inactive for both | — |

After L13 the redeploy is complete. The UI BFF and the MCP tunnel remain
stopped until section 8 allows them; the scheduler is not connected.

## 7. Rollback

| Class | When | Action | Result |
| --- | --- | --- | --- |
| R0 | Before L8 started the new Controller, or L8 failed before the migration committed (ledger still ends at 23) | restore the saved drop-ins (if L7 ran), `daemon-reload`, start Controller, gateway, UI BFF, tunnel in that order; read back P1 | old build on the untouched database |
| R1 | After L8, while every `snap` since L8 differs from `pre-stop` only in `schema_migrations` (the new build has written nothing but the migration) | stop gateway and Controller; `cp --preserve` `<record-dir>/pre-redeploy.sqlite` over `DB` (no `-journal` present); `sha256sum DB` equals the backup hash; restore drop-ins; `daemon-reload`; start Controller, verify P1 and P5 (ledger back to 23, 98 triggers); then gateway, UI BFF, tunnel | old build on the pre-redeploy database; nothing lost because nothing else was written |
| R2 | After the point of no return | no database restore. Default: fix forward with a reviewed change. A binary-only return to the old build on the migrated database is possible in principle (the old build ignores the extra ledger version and, by source reading, never deletes from or replaces rows in the tables migration 24 guards), but it is an **OWNER** decision taken on a read-only assessment of the rows written since L8 | — |

**Point of no return:** the first of (a) any row written by the new build
other than the migration (any `snap` difference outside `schema_migrations`),
(b) any platform submission by the new build (a Proxmox or Kubernetes
mutation, visible in the journal or as a new operation, release or capacity
row), (c) the first settlement step of section 8, (d) the first accepted task.
Restoring the backup after that point would delete evidence of real effects;
it is never done.

## 8. Order after the redeploy

No new work is accepted until the 18 legacy `UNKNOWN` rows are settled. The
Controller has no intake switch, so the hold is enforced by keeping its
external entries closed (L1, L2), by not connecting the scheduler, and by the
operator not using a task-write principal. Each of the following steps keeps
the per-step rule of section 6.

| Step | What | Gate |
| --- | --- | --- |
| S0 | Hold read-back at the start of every working session: `SELECT count(*), max(created_at) FROM tasks` unchanged since L12; tunnel and UI BFF inactive | — |
| S1 | If the reconciliation tool was not in `<new-commit>`: redeploy its merge commit with sections 3-7 of this plan (its own G1) | G1 for that commit |
| S2 | **OWNER**: provision the task-recovery operator credential (`CODEX_TASK_RECOVERY_OPERATOR_TOKEN`) in the Controller's live environment, then one Controller restart with the L12 read-back. Until then the recovery and reconciliation routes answer 503 | owner credential |
| S3 | Settle the 18 rows with the record-only tool, one owner-confirmed step per row, in the settlement sheet's order (three release rows, then the handles E10, E8, E9, E1-E5, E6/E7, then the capacity claims, C2 first). Each step: fresh read-only evidence, intent, one submission with a single-use nonce, read-back by nonce. The tool makes no platform call and creates no work | owner per row |
| S4 | After the last row: `PRAGMA integrity_check`, `PRAGMA foreign_key_check`; zero `UNKNOWN` handles with empty `op_kind`, zero `UNKNOWN` capacity rows, zero `UNKNOWN` release rows; all other tables unchanged except the settled rows and their audit appends; board updated (D40 condition 3, `UNKNOWN` part) | — |
| S5 | Activate the worker image built from `<new-commit>` (G4) by digest, as its own live step | **OWNER** |
| S6 | One execution acceptance: the owner submits one small task through the gateway (tunnel still closed, from the guest), observes worker creation, F6 release (`VERIFY_STOPPED` passes with the expected name), release DONE, and a restart recovery in the middle of a later run if the owner wants it | **OWNER** |
| S7 | Reopen the UI BFF (after checking that the unchanged UI's request bodies pass the stricter API parsing) and the MCP tunnel | **OWNER** |
| S8 | Check and narrow the Controller's Proxmox token scope (D40 condition 2) | **OWNER** (token operations are owner-only) |
| S9 | Connect the scheduler (Hermes Kanban) to the gateway (D40) | **OWNER** |

## 9. Owner-gated steps (summary)

G2 (migration 23 option), G4 (worker image order), G5 (operator and window),
G6 (use of on-guest credentials for verification); every live step L0-L12
(per-step confirmation); L1 and L2 (outward-facing: closing the tunnel and the
UI); R2 (any return to the old build after the point of no return); S2
(credential), S3 (each of the 18 rows), S5, S6, S7, S8, S9.

## 10. Open questions

- Q1 (G2): option A or B for the migration 23 hardening that does not reach
  the live database.
- Q2 (G4): where and how the worker image is built and made available to the
  workers (the image reference is a local digest; this repository holds no
  image recipe). The lane's activation record shows one Controller restart
  with a zero-active-task read-back for an image change.
- Q3: whether the reconciliation tool will be in `<new-commit>` (one redeploy)
  or follow it (S1).
- Q4: whether the observation loop's retry-on-failure (`442e3dd`) logs enough
  for the operator to notice a persistent failure (deferred note NB4); the
  hold period relies on the journal.
- Q5: the Controller listens on all interfaces of its guest. This plan keeps
  `<controller-listen>` unchanged; narrowing it is a separate owner decision.
- Q6: the unchanged UI sends request bodies that the stricter API parsing now
  checks (no unknown fields in messages); confirm before S7.
