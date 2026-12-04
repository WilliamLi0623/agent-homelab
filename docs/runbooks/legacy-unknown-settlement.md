# Legacy UNKNOWN settlement

Status: procedure for the reviewed, record-only settlement tool. Running it
against the live Controller needs a reviewed and deployed build and the
owner's confirmation of every single step (decision 4A: settle on
present-state evidence, one row at a time, never by replaying a mutation).

The tool settles rows that older Controller builds left UNKNOWN with no
recorded operation identity, which no automatic path can settle:

| Kind | Row | Recorded change | Accepted outcomes |
| --- | --- | --- | --- |
| `LEGACY_EXECUTION` | `execution_handles` row with `state=UNKNOWN`, `op_id=''`, `op_kind=''` | handle becomes terminal `RELEASED` (nothing may be created, submitted or observed for the attempt again) | `execution_failed_observed`, `execution_absent_observed`, `cancel_effect_observed` |
| `LEGACY_CAPACITY` | `capacity_nodes` row with `state=UNKNOWN` | claim and its migration-23 `LEGACY` admission are deleted (the VMID becomes allocatable) | `capacity_absent_observed` |
| `ORPHANED_RELEASE` | `release_progress` row with `state=UNKNOWN` whose claim is gone | row becomes `DONE/COMPLETED`; the attempt's handle is fenced `RELEASED` (a `release:<attempt>` placeholder when it has none). No step is reopened or submitted | `release_complete_observed` |

Every submission is one database transaction that re-reads the exact row and
refuses, writing nothing, unless the row's full identity and every current
value (including the task and attempt states) equal the `expected` row the
operator observed. It consumes a single-use nonce in the immutable
confirmation ledger (`release_recovery_confirmations`, `step` = the kind,
`resolution` = the outcome) and appends a `*.legacy_settled` task event that
carries the operator, the confirmation, the `evidence_ref`, a snapshot of the
row as it was and its SHA-256. It makes no Proxmox, Kubernetes or worker call,
and it changes no task or attempt state.

Refusals (HTTP 409 unless noted, `refusal` field in the body):
`wrong_identity`, `row_changed`, `not_legacy_unknown` (not UNKNOWN, or it
carries an operation identity), `kind_mismatch`, `nonce_used`, `blocked`
(another record still owns the outcome: an unfinished release or remaining
claim of the attempt, a claim next to the release row or on its VMID, a
maintenance record, a live admission phase, more than one handle),
`not_found` (404); a malformed request is 400.

## Interface

The routes share the task-recovery operator gate: bearer token from
`CODEX_TASK_RECOVERY_OPERATOR_TOKEN`; unconfigured is 503, any other
credential is 401. `<controller-url>` is deployment configuration.

```sh
auth="Authorization: Bearer ${CODEX_TASK_RECOVERY_OPERATOR_TOKEN}"
# 1. list (read-only): every addressable row with the exact values to echo
curl -fsS -H "$auth" "<controller-url>/v1/recovery/legacy-unknown"
# 2. dry-run and 3. submit: same body, dry_run true or false (required)
curl -sS -H "$auth" -X POST --data @step.json "<controller-url>/v1/recovery/legacy-unknown/settlements"
# 4. read back by nonce: 200 receipt, 404 not consumed
curl -sS -H "$auth" "<controller-url>/v1/recovery/legacy-unknown/settlements/<nonce>"
```

`step.json`:

```json
{
  "kind": "ORPHANED_RELEASE",
  "expected": { "...": "the row object exactly as listed" },
  "outcome": "release_complete_observed",
  "nonce": "<16-128 chars of [A-Za-z0-9._:-], new per step>",
  "confirmation": "<owner confirmation reference for this step>",
  "evidence_ref": "sha256:<digest of the sanitized evidence file>",
  "dry_run": true
}
```

The body must be exactly one JSON object of at most 1 MiB (larger: 413) with
exactly these field names, each once, spelled exactly (no case variants), no
other field (also inside `expected`), and no `null` value (400). Echo the
listed row unchanged. These routes stay available while
`CODEX_CONTROLLER_INTAKE_PAUSED=1`: they settle existing rows and create no work.

## Before the first step

1. The owner names the runtime operator; nobody else touches the Controller
   during the sequence.
2. Take a fresh online backup of the Controller database and record its
   SHA-256.
3. The Controller is idle (no active task); record its PID and binary hash.
4. The owner configures the task-recovery credential.
5. List the rows and check they are exactly the rows of the settlement sheet
   (inputs directory, not in the repository); any extra or missing row stops
   the sequence.

## Per-row procedure (one step = one row)

1. **Fresh read-only evidence.** Read the row again (listing). For an
   execution handle: the Job by name, its Pods by the `job-name` label and its
   Kueue Workload (read-only `get`). For a claim or release row: cluster
   resources, every storage's volume list, the dataset list and the guest
   configuration directories for `<vmid>`, and the K3s node object. Save a
   sanitized evidence file (no hostnames, addresses or credentials) and
   record its SHA-256 as `evidence_ref`.
2. **Record intent.** Append one line to the operator-side intent log and
   fsync it before submitting: step, kind, row id, the expected row's
   SHA-256, outcome, nonce, evidence hash.
3. **Dry-run.** Submit with `"dry_run": true`. Check the `changes` list and
   that `before` equals what the evidence describes. A refusal stops the step.
4. **Owner confirmation** of exactly that step: row id, expected state,
   outcome, the dry-run's `before_sha256`.
5. **Submit once** with the same body and `"dry_run": false`.
6. **Read back** by nonce: receipt (`event_id`, `before_sha256`,
   `evidence_ref`), the row's new state in the listing (it is no longer
   listed), and for `ORPHANED_RELEASE` the attempt's handle (`RELEASED`, or the
   listed legacy handle that the next step settles). Record a receipt line.
7. **Lost or unclear reply: never resubmit blindly.** Read back by nonce.
   - Nonce consumed (200): the step is settled.
   - Nonce not consumed (404) and the row is listed unchanged: the
     transaction did not commit; the owner may confirm one new submission
     with the **same** nonce.
   - Anything else: stop and reconcile.

## Order

One mutation per step, in the sheet's order:

| Step | Rows | Kind | Outcome | Depends on |
| --- | --- | --- | --- | --- |
| S01-S03 | R1, R2, R3 | `ORPHANED_RELEASE` | `release_complete_observed` | none |
| S04 | E10 | `LEGACY_EXECUTION` | `cancel_effect_observed` | its release is already DONE |
| S05, S06 | E8, E9 | `LEGACY_EXECUTION` | `cancel_effect_observed` | S02, S03 (refused as `blocked` before) |
| S07-S11 | E1-E5 | `LEGACY_EXECUTION` | `execution_failed_observed` | none |
| S12, S13 | E6, E7 | `LEGACY_EXECUTION` | `execution_absent_observed` | owner accepts the ambiguous-history flag |
| S14 | C2 | `LEGACY_CAPACITY` | `capacity_absent_observed` | none |
| S15-S18 | C1, C3, C4, C5 | `LEGACY_CAPACITY` | `capacity_absent_observed` | owner accepts the history flag |

R2 and R3 share their attempts with E8 and E9: their release settlement
leaves the bare UNKNOWN handle unchanged (it is never cleared by inference)
and S05/S06 then fence it.

## After the last step

- Read-only `PRAGMA integrity_check` and `PRAGMA foreign_key_check`.
- The listing is empty: 0 bare UNKNOWN handles, 0 UNKNOWN claims, 0 UNKNOWN
  release rows.
- 18 new ledger rows and 18 `*.legacy_settled` events; every other table
  unchanged except the settled rows.
- The settled attempts' tasks are unchanged by S01-S18 (the legacy PLANNED
  tasks stay PLANNED). A `LEGACY_CAPACITY` step leaves its attempt without a
  claim or admission; close the tasks right after S18 (next section), while
  the dispatch-capable surfaces are still closed.

## Per-task closure after S18 (T01-T13)

S01-S18 fence the attempts but leave 13 legacy tasks PLANNED: E1-E7 and R1
(their attempt's handle is `RELEASED`, so the normal cancellation route
refuses them with 409) and C1-C5. One record-only operation closes all 13 the
same way:

| Kind | Precondition | Recorded change | Outcome |
| --- | --- | --- | --- |
| `LEGACY_TASK_CLOSE` | task `PLANNED`; every attempt `CREATED` or already terminal and fenced by at least one completed legacy settlement (ledger row of kind `LEGACY_EXECUTION`, `LEGACY_CAPACITY` or `ORPHANED_RELEASE` whose `*.legacy_settled` event validates); no claim, admission, non-`RELEASED` handle, unfinished release, maintenance record, execution pin or turn for the attempt | task `PLANNED -> CANCELLED`; each `CREATED` attempt `-> CANCELLED`; ledger row (`step` = `LEGACY_TASK_CLOSE`, `resolution` = `closed_by_legacy_settlement`); `task.legacy_closed` event naming the settlement nonces (`settled_by`), the reason "closed by legacy settlement", the operator's `evidence_ref` and a snapshot of the task as it was | `closed_by_legacy_settlement` |

`CANCELLED` is the existing terminal state for never-executed work; the
reason lives in the ledger and the event. A task closed this way is final:
`POST /v1/tasks/{id}/retry` is refused (409) by its ledger row, and dispatch,
capacity, execution and cancellation admission refuse a terminal task. No
platform call is made and no work is created.

Additional refusals: `not_planned` (the task is not `PLANNED`; also the
answer to a resubmission after a committed closure), `not_fenced` (an
attempt has no completed settlement, or something could still act for it),
`fence_mismatch` (the settlements fencing an attempt are not the ones in
`expected`: another nonce or another set); plus `wrong_identity`,
`row_changed`, `nonce_used`, `not_found` and 400 as above.

```sh
# 1. list (read-only): PLANNED tasks with a legacy settlement, the exact
#    values to echo, and "closable"/"refusal"
curl -fsS -H "$auth" "<controller-url>/v1/recovery/legacy-unknown/tasks"
# 2. dry-run and 3. submit: same body, dry_run true or false (required)
curl -sS -H "$auth" -X POST --data @close.json "<controller-url>/v1/recovery/legacy-unknown/closures"
# 4. read back by nonce through the settlements route (shared ledger)
curl -sS -H "$auth" "<controller-url>/v1/recovery/legacy-unknown/settlements/<nonce>"
```

`close.json`:

```json
{
  "expected": { "...": "the task object exactly as listed, attempts and fences included" },
  "nonce": "<16-128 chars of [A-Za-z0-9._:-], new per task>",
  "confirmation": "<owner confirmation reference for this task>",
  "evidence_ref": "<reference naming the step's settlement nonce(s) and the post-S18 checks>",
  "dry_run": true
}
```

The same body rules apply as for `step.json`; the closure routes also stay
available while intake is paused.

Per task, the same discipline as a settlement step:

1. List the tasks; the 13 sheet tasks are listed, each `closable: true`, and
   nothing else is listed. Check each attempt's `fences` names the nonce of
   its own sheet step (E1 -> S07, ..., R1 -> S01, C2 -> S14, C1 -> S15, ...).
   Any extra, missing or non-closable task stops the sequence.
2. Record intent (task id, the expected task's SHA-256, nonce, fence nonces).
3. Dry-run; check `changes` (attempt `CREATED -> CANCELLED`, task
   `PLANNED -> CANCELLED`, ledger, event).
4. Owner confirmation of exactly that task and the dry-run's `before_sha256`.
5. Submit once with `"dry_run": false`.
6. Read back by nonce (`kind` `LEGACY_TASK_CLOSE`, `outcome`
   `closed_by_legacy_settlement`, `task` snapshot), and the task's state
   `CANCELLED` through `GET /v1/tasks/{id}`. It is no longer listed.
7. Lost or unclear reply: read back by nonce; never resubmit blindly (a
   resubmission after a commit is refused `not_planned` and writes nothing).
   Nonce not consumed and the task still listed unchanged: the owner may
   confirm one new submission with the same nonce.

Order: any, one task per step; doing it in the sheet's order (R1, E1-E7,
C2, C1, C3-C5) keeps the receipts next to their settlements.

After T13: the task listing is empty; 13 more ledger rows and 13
`task.legacy_closed` events; the 13 tasks and their attempts are
`CANCELLED`; E8, E9 and E10 (already `SUCCEEDED`) are unchanged; no claim,
admission or non-`RELEASED` handle exists for any of them.
