# Coordinated recovery for the no-Controller path

WP-10 / C-10, source contract dated 2026-10-15. **Activation remains blocked.**
This is an offline recovery specification, not an installer or executable backup,
restore, upgrade or resume tool. The tests use synthetic files and fake adapters;
no real backup, service or guest is inspected. The old
[Controller recovery guide](../recovery.md) is frozen and does not implement this
procedure. [Prerequisites](../provisioning/prerequisites.md) and the
[Hermes templates](../../deploy/hermes/README.md) retain their independent gates.

## Authority and consistency boundary

Hermes Kanban owns scheduling; ops MCP and the forced-command runner own the
restricted action path. Preserve the following as **one consistency boundary**.
A Kanban-only restore is incomplete, even if its database opens successfully.
Capture all cards/runs, not just the single-run shape used by the offline fixture.
Record explicit absence for conditional files in the private operator inventory;
never omit something merely because its read failed.

| Component | Current source format and required custody |
| --- | --- |
| Kanban state | Exact pinned Hermes database, journals/WAL/sidecars and card/run/review/failure/requeue identity. Determine its native consistent snapshot method against the pinned Hermes source; this package supplies no DB serializer. Stop every writer first. |
| Ops journal | `HOMELAB_OPS_MCP_STATE_PATH`: JSON `Version: 2`, `Operations` keyed by exact idempotency key. Each operation includes `Kind`, `Card`, `Attempt`, `Key`, `Params`, `Unknown`, `VMID`, `Profile`, `RunID`, `Start`, `Receipt`, `Released`, `Wire`. Optional `Terminal`, `Custody` and `Worker` preserve authoritative terminal state, an identity-bound independent custody receipt and the completed create reply. Optional `Completed` stores an immutable historical completion receipt with `RequestDigest` and `Result`. `RequestDigest` binds the result to the exact `Kind`, `Card`, `Key` and `Params`; it is a SHA-256 digest, not a signature. Preserve intent and receipts, not just terminal summaries. |
| Ops lock, audit, intent remnants | State path plus `.lock`, configured audit file, any `.ops-intent-*` files and their original bytes/metadata. The journal embeds per-wire HTTP intent (`Method`, `Path`), receipts and reservations. An intent remnant is evidence, never a replacement journal. Copying a lock file does not copy an OS lock. Do not unlink/replace the lock inode while clients exist. |
| Pinned requests | State path plus `.run-<run_id>`: canonical JSON `StartRunRequest` (`Host`, `Harness`, `Repo`, `BaseRef`, `ObjectiveFile`, `CardID`, `IdempotencyKey`). `RunIdentity` hashes that exact request; preserve all fields. A deterministic ID proves local identity only. |
| Worker records and locks | Runner state root: `transactions.lock`, `lease-<digest>`, each run's `run.json`, `events.ndjson`, `quiescence-*` evidence, and required worktree/base/branch objects. Preserve source state before any reconciliation. Private `run.json` has native capitalized fields, `result_commit`, optional `exit_code`/`process_group`; `Version` is a write counter, **not a schema version**. Never print its process capability or environment. |
| Immutable collected artifacts | Retain actual bundle bytes, required base objects, result commit, byte length, digest and separate custody receipt bound to card/run/source SHA. Preserve original worker bundles and any already collected copies. A worker-local `result.bundle` path/hash/size is not transfer or independent retention proof. |
| Artifact and format inventory | Retain the resolved WP-7 prerequisite manifest and its digests, exact ops/runner/Hermes source and binary identities, dependency/build recipe identities and every captured format. The public P3 schema is currently unversioned. Pin the exact compatible implementation SHA; do not invent a version handshake. |

W5 ops keys are exactly `card:attempt:N:step`, with a canonical positive N starting
at 1 and incrementing by one only after the previous attempt is SETTLED.
SETTLED requires authoritative terminal confirmation AND independent durable result
custody; terminal metadata and `Released` alone are insufficient.
The server persists terminal confirmation and the trusted adapter's custody receipt
(`RunID`, opaque `Reference`) under the journal lock before permitting destruction
of a worker with a recorded run. Later admissions use that saved settlement without
contacting the destroyed worker. Missing evidence stays unsettled; a receipt cannot
be synthesized from a worker-local path or from `Released`. Version 2 records
without `Terminal` and `Custody` grant no settlement and are not silently upgraded
to settled records.

Completion receipts cover all five worker/run operation kinds: `create_worker`,
`start_run`, `cancel_run`, `collect_run` and `destroy_worker`. Same-key repeats
with the original request and keyed `reconcile_worker`/`reconcile_run` readbacks
return the saved `Completed.Result` without consulting current worker or run
state, including after worker destruction or VMID reassignment. Use `get_worker`
and `get_run` for current observations, subject to their existing production
fences. A historical completion reply is not current status or proof of
terminal/custody settlement; it cannot by itself authorize another attempt,
destroy or capacity release.

Legacy completed v2 creates may still return their saved `Worker`, and legacy
starts with persisted terminal confirmation AND custody may return their saved
`Terminal`. Legacy completed `cancel_run`, `collect_run` and `destroy_worker`
records without completion receipts intentionally refuse readback with
`ErrOutcomeUncertain`, without reopening `Unknown` or resubmitting the operation.
Current observations cannot reconstruct missing historical receipts; readback
audit failures also leave completed history unchanged. UNKNOWN operations still
require authoritative platform reconciliation and keep the global admission
fence; never replay a submitted mutation.

Production custody is unavailable, so production reports not-settled and admits no
second attempt; the existing start and native settlement fences remain intact.
Journal v2 refuses legacy keys and older/newer journal versions without migration.
New create/start calls are blocked journal-wide by any UNKNOWN operation or
unsettled run, including replacement cards, keys, hosts and workers.
V1 refuses idle worker reuse and in-run switching explicitly; create per attempt,
collect into durable custody, then use separately authorized worker cleanup.
A host already pinned to an earlier run cannot be reused; host-generation and
VMID-to-host attestation remain separate W4 acceptance work.

Profile configuration, provider sessions and credentials have **separate private
custody** under their designated owner, outside this manifest and repository. Keep
only custody references and public artifact identities in sanitized receipts; never
print or copy credential values into a manifest, log, prompt, bundle or handoff.
Inspect all served/launch homes privately for issuer configuration, cron jobs,
hooks and plugins; recording the six issuer classes below is not proof that the
live inventory is complete. No automatic account/provider substitution is allowed.

## Stop, preserve, verify

1. Obtain exact owner authorization for the target and operation. Record a sanitized
   intent receipt with source SHA, target identity alias, requested operation and
   operator role before any live mutation. This document grants no live authority.
2. Quiesce **every issuer**: gateway, embedded dispatcher including review/orphan
   reconciliation, planner/scheduler/runner processes, all interactive clients and
   local stdio MCP clients, other service managers, cron/hooks/plugins capable of
   issuing work. Block new connections and automatic restarts. Inventory and prove
   zero in-flight calls. One stdio server or an idle gateway is insufficient.
   An independent client holding the same file lock remains an issuer. Stopping
   dispatchers does not stop existing worker runs: obtain a separately authorized
   worker quiescence/native snapshot method. If a run cannot be frozen consistently,
   keep the recovery candidate UNKNOWN; do not cancel or reclaim it as a shortcut.
3. Preserve original files, permissions, owners and native recovery sidecars before
   reading through tools that update records. No deletion, overwrite, reset, clean,
   stash, lease reclamation or repair of originals. Lock ownership is process state,
   not portable snapshot evidence. Capture the coordinated boundary into private
   custody only after every writer is stopped; a sequence of live file copies is
   not a consistent backup. Quiescence proof for real storage remains OPEN.
4. Bind a private inventory to one snapshot ID and an independently retained receipt
   containing its full manifest digest and source identities. For each item record
   its role, private relative path, size, SHA-256, snapshot and task/run bindings.
   Reject duplicate members/paths, extra fields, symlinks, special files, path
   traversal, writable/readable public parents, unexpected owner or wrong modes.
   Verify every parent from the authorized root without following links. Use private
   service-owned directories `0700` and regular files `0600`. The fixture's
   `/srv/private/recovery` is a documentation path, not a discovered deployment path.
5. Validate bytes against the independent original receipt, not just a newly
   regenerated manifest. Missing/older/newer journal, newer Kanban, corrupt file,
   wrong host/card/key/run/base/objective, absent worker receipt, changed binary or
   artifact version/digest all mean **UNKNOWN and block resume**. A same-format newer
   journal is still a disagreement. No accepted schema/hash proves native integrity,
   database consistency, authenticated reads, secret isolation or restart readiness.

## Restore and read back before any scheduling

Restore is a **separately authorized operation**, only into an owner-designated
disposable environment with isolated identities, network and disabled issuers. Do
not point a cloned journal/Kanban at production, run bootstrap automatically or
attach original live workers. Preserve the original snapshot unchanged. Any path
relocation needs separate exact owner authorization and an explicit private mapping
bound to the original manifest digest and both source and destination roots;
never rewrite a pinned request or private worker record to make its identity fit
the destination. Absolute
worktree/lease/process identities are not portable process state. A disposable
environment that cannot reproduce the binding remains blocked.

Before enabling any issuer, the assigned operator must read the platform's own
records for every uncertain operation and compare them to the frozen inventory:

| Lost reply | Required read-back; no repeated mutation |
| --- | --- |
| Create | Validate the original journal-resident per-step intent/receipt and immutable card/attempt/create-key, reserved VMID/template/profile, LXC node/host/SSH-fingerprint binding against platform readback, including pool, metadata, tags and RUNNING status before usability. Clone/boot require the original exact successful UPID; a missing UPID stays UNKNOWN even if a matching guest exists. A lost config acknowledgement can settle by exact configuration readback. Missing/ambiguous/denied evidence or a legacy record without lifecycle receipts stays UNKNOWN; inventory/card lookup cannot reconstruct issuance. `reconcile_worker` is a runner-authorized continuation: after confirmed predecessor readback it may submit never-submitted config/boot successor writes under the original operation. It is not observational and never repeats a submitted step; keep it out of planner/scheduler allowlists. Continuation during recovery needs explicit authorization for those writes. |
| Start | Exact pinned host and deterministic run ID; authoritative card, request base/objective/worktree/harness binding and native run record. Observe status/events without inventing identity fields or resubmitting start. Native P3 evidence is insufficient today; keep UNKNOWN. |
| Cancel | Exact run ID, card and original pinned request; authoritative cancelled terminal state, process quiescence and retained artifacts. Do not reissue cancel or equate failed/finished with cancelled. Native P3 cannot supply the complete reconciliation contract today. |
| Destroy | Exact original guest identity and destroy intent/UPID outcome, verified platform absence and retained artifacts. A denied/missing response is not absence. Ops currently settles on typed `ErrNotFound`; this alone is insufficient to attest the original task/UPID or retained artifact custody. Never submit another DELETE or generic destroy. |

Reads named `status`/`reconcile` on the runner may update private counters/process
observations; record this in the operator receipt and retain pre-read bytes. Run
records cannot safely be recreated from terminal output. Do not release capacity
or reclaim a VMID on observation-only evidence. Templates, VM101, LXC210 and
persistent Sessions 4000-4999 are not disposable recovery targets.

Hermes **exit 75** requeues even with **max-retries=0**, leaving the failure counter
unchanged. A requeued card is not a new operation or permission to retry. Keep
issuers stopped, retain the original numbered step key and settle UNKNOWN first. Do not
change keys, create replacement cards, unblock/reassign the card or substitute an
account to get past uncertainty. The offline tests simulate a requeue call with
the original key; no Hermes dispatcher is executed. New-key requeue fencing and
complete live issuer isolation remain OPEN deployment acceptance cells.

Resume needs a separate exact-target owner authorization and sanitized read-back
receipt after **all** disagreements are resolved and platform blockers below are
closed. A valid manifest never authorizes resume. No automatic bootstrap rerun,
uncertain replay, worker reclaim, generic destroy or account substitution occurs.

## Manifest schema (offline contract revision 1)

This schema is embedded to keep WP-10's four-file surface bounded. It is a proposed
private inventory format, **not** a change to production journals or runner records.
`tests/contracts/test_recovery_manifest.py` checks its closed shapes plus semantic
rules using only in-memory blobs and modeled metadata; it opens no manifest path.
For the single-run fixture each listed role is required at least once. Real
conditional/absent files, multi-run/guest mappings and platform read-back receipts
need an owner-reviewed expansion before operational use. An absent conditional
file needs a privately verified absence receipt, never a fabricated empty file.
The full proposed inventory, including `private_root`, must match independently
retained original receipt evidence even if a replacement set is internally
self-consistent. The offline fixture compares every field with the retained
original manifest. Its optional, separate `authorized_relocation` input models an
operator-verified owner receipt containing `manifest_sha256`, `source_root`,
`target_root` and a nonempty `authorization_reference`. The digest binds the whole
original inventory (fixture encoding: Python sorted-key compact JSON, UTF-8);
both roots must match exactly. Only that root may differ, and destination custody
checks still apply. Missing/mismatched authorization is refused; a manifest cannot
supply its own approval. Neither receipt nor original snapshot is rewritten.
This input only models already verified evidence: a reference string alone proves
no live authorization, portability or restore capability. The schema has no resume
field or credential values.

```json recovery-manifest-schema
{
  "type": "object",
  "properties": {
    "manifest_revision": {
      "type": "integer",
      "const": 1
    },
    "snapshot_id": {
      "type": "string",
      "pattern": "^(?:[a-zA-Z0-9][a-zA-Z0-9:_-]{0,127})$"
    },
    "source_sha": {
      "type": "string",
      "pattern": "^(?:[a-f0-9]{40}|[a-f0-9]{64})$"
    },
    "private_root": {
      "type": "string",
      "minLength": 1,
      "maxLength": 4096
    },
    "directory_mode": {
      "const": "0700"
    },
    "file_mode": {
      "const": "0600"
    },
    "versions": {
      "type": "object",
      "properties": {
        "journal": {
          "type": "integer",
          "const": 2
        },
        "hermes_sha": {
          "type": "string",
          "pattern": "^(?:[a-f0-9]{40}|[a-f0-9]{64})$"
        },
        "ops_sha": {
          "type": "string",
          "pattern": "^(?:[a-f0-9]{40}|[a-f0-9]{64})$"
        },
        "runner_sha": {
          "type": "string",
          "pattern": "^(?:[a-f0-9]{40}|[a-f0-9]{64})$"
        },
        "runner_public": {
          "const": "unversioned"
        },
        "worker_record": {
          "const": "private-write-counter"
        }
      },
      "required": [
        "journal",
        "hermes_sha",
        "ops_sha",
        "runner_sha",
        "runner_public",
        "worker_record"
      ],
      "additionalProperties": false
    },
    "identity": {
      "type": "object",
      "properties": {
        "card_id": {
          "type": "string",
          "pattern": "^(?:[a-zA-Z0-9][a-zA-Z0-9:_-]{0,127})$"
        },
        "idempotency_key": {
          "type": "string",
          "pattern": "^[A-Za-z0-9][A-Za-z0-9_-]{0,95}:attempt:[1-9][0-9]{0,9}:(create|start|cancel|collect|destroy|snapshot|rollback)$"
        },
        "run_id": {
          "type": "string",
          "pattern": "^(?:r-[a-f0-9]{48})$"
        },
        "vmid": {
          "type": "integer",
          "minimum": 3000,
          "maximum": 3899
        },
        "host": {
          "type": "string",
          "minLength": 1,
          "maxLength": 4096
        },
        "harness": {
          "enum": [
            "codex",
            "claude-code",
            "opencode"
          ]
        },
        "repo": {
          "type": "string",
          "minLength": 1,
          "maxLength": 4096
        },
        "base_ref": {
          "type": "string",
          "pattern": "^(?:[a-f0-9]{40}|[a-f0-9]{64})$"
        },
        "objective_file": {
          "type": "string",
          "minLength": 1,
          "maxLength": 4096
        }
      },
      "required": [
        "card_id",
        "idempotency_key",
        "run_id",
        "vmid",
        "host",
        "harness",
        "repo",
        "base_ref",
        "objective_file"
      ],
      "additionalProperties": false
    },
    "issuers": {
      "type": "array",
      "minItems": 6,
      "maxItems": 6,
      "items": {
        "type": "object",
        "properties": {
          "name": {
            "enum": [
              "gateway",
              "dispatcher",
              "planner",
              "scheduler",
              "runner",
              "stdio-client"
            ]
          },
          "stopped": {
            "type": "boolean",
            "const": true
          }
        },
        "required": [
          "name",
          "stopped"
        ],
        "additionalProperties": false
      }
    },
    "files": {
      "type": "array",
      "minItems": 12,
      "maxItems": 256,
      "items": {
        "type": "object",
        "properties": {
          "role": {
            "enum": [
              "kanban",
              "ops-journal",
              "ops-lock",
              "ops-audit",
              "pinned-run",
              "worker-record",
              "worker-lock",
              "worker-lease",
              "worker-events",
              "worker-proof",
              "artifact",
              "prerequisite-manifest"
            ]
          },
          "path": {
            "type": "string",
            "minLength": 1,
            "maxLength": 4096
          },
          "sha256": {
            "type": "string",
            "pattern": "^(?:[a-f0-9]{64})$"
          },
          "size": {
            "type": "integer",
            "minimum": 0
          },
          "snapshot_id": {
            "type": "string",
            "pattern": "^(?:[a-zA-Z0-9][a-zA-Z0-9:_-]{0,127})$"
          },
          "run_id": {
            "type": "string",
            "pattern": "^(?:r-[a-f0-9]{48})$"
          }
        },
        "required": [
          "role",
          "path",
          "sha256",
          "size",
          "snapshot_id",
          "run_id"
        ],
        "additionalProperties": false
      }
    }
  },
  "required": [
    "manifest_revision",
    "snapshot_id",
    "source_sha",
    "private_root",
    "directory_mode",
    "file_mode",
    "versions",
    "identity",
    "issuers",
    "files"
  ],
  "additionalProperties": false
}
```

## Upgrade, rollback and restore receipts

Upgrade, rollback, restore and subsequent resume are distinct, separately
owner-authorized operations. Freeze all issuers and preserve the full pre-upgrade
boundary first. Record current and candidate exact source SHAs, binary/artifact
SHA-256 values, dependency identities, native formats, inventory digest, private
custody references and compatibility verdict. A changed artifact version blocks
this revision of the offline contract until a separate reviewed compatibility
exercise exists. Do not infer compatibility from the runner's write counter or an
HTTP success. Test the candidate only in the authorized disposable environment.

On incompatibility or uncertain outcome, stop and preserve both generations.
Rollback is not merely replacing a binary or restoring an old Kanban database
against newer worker/journal state. Require its own exact-target authorization,
compatible full-boundary restore and fresh platform read-back. Never automatically
migrate, downgrade, reclaim workers or replay operations. A sanitized receipt names:

```text
OPERATION / AUTHORIZATION_REFERENCE / DISPOSABLE_TARGET_ALIAS / RESULT
BASE_SHA / CANDIDATE_SHA / SOURCE_ARTIFACT_DIGESTS / SNAPSHOT_MANIFEST_DIGEST
NATIVE_FORMATS / PRIVATE_CUSTODY_REFERENCE / PLATFORM_READBACK_REFERENCE
UNKNOWN_ITEMS / OPEN_LIVE_CELLS / RESUME_AUTHORIZATION_REFERENCE
```

Use only documentation aliases such as `example.invalid` and `<user>` in public
records. Keep actual topology, private storage mappings and credentials in their
separate private custody. A receipt reference is not proof until the assigned
operator verifies its content against the exact target and SHA.

## Open live cells and assigned owners

All cells below are **OPEN**. Offline passes do not close them.

| Cell | Status | Owner / acceptance still required |
| --- | --- | --- |
| RC-1 coordinated snapshot and issuer exclusion | OPEN | P6 runtime/Hermes owner: enumerate every writer/client, drain in-flight submissions, prove gateway/review/orphan/cron/hooks/plugins and independent stdio clients stay stopped; obtain native Kanban/worker consistency and recover private credentials separately. |
| RC-2 missing/newer journal binding | OPEN | P2 ops owner with Hermes owner: production `load` accepts a missing journal as empty, and has no cross-system snapshot generation binding. It cannot distinguish a restored Kanban from a missing/newer same-format journal. The proposed external manifest gate is not installed or enforced. Keep service startup/resume blocked; no storage redesign is included here. |
| RC-3 full runner reconciliation | OPEN | P3 runner and P2 integration owners (WP-6): native unversioned P3 cannot attest the full card/base/objective/worktree binding required by `RunRecord`; production start/cancel/collect remain fenced. Fake full-contract reconciliation is not live support. Missing/corrupt/cross-run worker evidence must stay UNKNOWN. |
| RC-4 artifact custody and destroy evidence | OPEN | P3/P2 owners: independent immutable artifact transfer/base retention and keyed custody receipt are absent; native collect metadata alone is insufficient. P2 destroy reconciliation accepts typed absence but does not verify a durable original destroy UPID completion/custody receipt. Keep destroy/reclaim and capacity release gated pending owner-approved proof. |
| RC-5 version compatibility and upgrade/rollback | OPEN | Artifact/provisioning and P2/P3/Hermes owners: exact binary/dependency pins, native-format validation, compatibility across upgrades and a fully authorized disposable restore/rollback. WP-7 preflight and these schema tests establish no native restore capability. |
| RC-6 requeue, restart and resume | OPEN | Hermes/P6 operator: exit-75 requeue preserving durable step identity, single issuer enforcement including a new stdio client, no fresh-key/replacement-card bypass, exact-target authenticated read-back, explicit owner resume gate and restart isolation. File flock only serializes shared-journal operations; it is not a maintenance fence. |
| RC-7 independent operational acceptance | OPEN | Dispatcher / owner/runtime verifier: dispatcher assigns an independent exact-SHA reviewer; owner/runtime verifier exercises only the separately authorized disposable target with sanitized SHA/digest receipts. No backup/restore, guest access, live stop, deployment or second-site acceptance has occurred in WP-10. |

## Offline verification and evidence limits

The Python wording guard inventories all prose, including table cells, so additions
and edits require an explicit inventory review. Ordinary ASCII prose reflow and
LF/CRLF/CR line endings are allowed after block classification. Required statements
must remain operative prose in their inventoried section; indented code (including
list-relative code), extra fences, comments, quotations and raw HTML cannot satisfy
them. Only the inventoried schema, receipt template and command example may be
fenced code. Nested lists, broken tables and unsupported Markdown need review;
non-ASCII lookalikes and hidden control characters are rejected, not normalized.
Negative mutations cover removal, weakening, inversion, structural hiding and
encoding substitutions. This bounded Markdown/source-text guard is not a general
renderer or proof of live authorization or safety.

Run from the repository root on Linux (Go tests need `go`, `git` and local process
execution; they replace SSH/tmux and never contact a guest):

```sh
python3 -m unittest discover -s tests/contracts
go test ./internal/opsmcp -run RecoveryContract -count=1
go test -race ./internal/opsmcp -run RecoveryContract -count=1
go build ./...
go vet ./...
go test ./... -count=1
git diff --check
bash scripts/check-public-hygiene.sh
bash scripts/test-check-scripts.sh
```

The Go suite persists actual `journal`/`operation` values and restarts servers over
snapshot bytes. Full-contract fake adapters drop create/start/cancel/destroy replies
after exactly one effect, then reconcile through reads at the reserved identity;
requeued/concurrent same-key callers never resubmit a mutation. Native runner
fixtures build the current binary, replace transport and tmux locally, generate its
real `run.json` and P3 observations, and prove the production fence and UNKNOWN
reservation survive missing/corrupt/mismatched evidence. The missing/newer journal
probe characterizes RC-2 rather than claiming it repaired. Python tests check
synthetic manifest custody, not a real Kanban DB or real filesystem permissions.
A green suite proves this source contract only. Every live cell remains OPEN.
