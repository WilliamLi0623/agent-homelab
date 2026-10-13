# Hermes escalation shapes A/B — scratch library-level probe (P1c-v2) — 2026-10-13

Subject: **Hermes Agent v0.21.6** (installed checkout, read-only; same pin as the
P1b document). Companion base: `docs/migration/hermes-noncontroller-capability-2026-10-13.md`
(Q3/Q4/Q6) and its independent review, whose corrections are respected here:
claim locks are written `<host>:<pid>` (never printed); claim CAS is concurrent-claim
exclusion only, not an at-most-once dispatch guarantee (an exit-75 card was observed
spawned twice across two ticks); with `max_retries=0` the per-task override beats
`failure_limit`; the spawn cap is a dispatcher-path bound, not a board-wide fence;
a worker CAN change its own card's assignee through
`kanban_request_review(reviewer=...)`. No text is copied from the P1b document.

Probe environment (scratch only, per task scope):

- `HERMES_HOME=/home/dev/scratch/p1c-v2-20261013` (mode `0700`, freshly populated
  with `planner` and `runner` profile dirs), DB override
  `HERMES_KANBAN_DB=<scratch>/kanban.db` (WAL). The real Hermes home was never
  opened for write; no guest, Proxmox, model, provider key, network, CLI boot, or
  install mutation was involved.
- The `hermes` launcher does not boot here (same fault as P1b: no committed
  dependency environment), so all evidence is library-level via the installed
  dependency interpreter
  (`.../installs/fbd349722a12ab71/environments/796bec1979364ccfad50cbba3f449547/venv/bin/python`,
  `PYTHONPATH=<installed-hermes-agent>`, `PYTHONDONTWRITEBYTECODE=1`): `kb.init_db`,
  `kb.create_task/claim_task/claim_review_task/block_task/link_tasks/unblock_task/
  complete_task/recompute_ready/release_stale_claims`, `kbd.dispatch_once` (real and
  `dry_run`, plus a stub `spawn_fn` returning dead PID `999999`),
  `kbd.detect_crashed_workers`, and the real worker tool handlers in
  `tools/kanban_tools.py` (`_handle_create/block/link/list/show/unblock/
  request_review/request_changes`) driven with a fake worker identity
  (`HERMES_KANBAN_TASK` + `HERMES_KANBAN_RUN_ID`).
- Verdict labels: PROVEN (observed on the scratch DB), PARTIAL (observed with a
  bounded gap), NOT_PROBED (needs a live host/model/CLI, with reason), ABSENT
  (looked for, not found). Probe scripts and JSON outputs remain under the scratch
  directory (`probe_a.py`, `probe_b.py`, `probe_c.py`, `probe_d.py`,
  `out_a/b/c.json`); redacted outputs below show scratch-local synthetic task ids.

## Shape A — worker creates a NEW planner card, blocks its own card

### A1 — Idempotent `kanban_create(assignee=planner, idempotency_key=<card>:escalate)` — PROVEN

From a worker context bound to a running card (claim + env run id), two identical
`_handle_create` calls (`title`, `assignee=planner`, `body=reason v1`,
`idempotency_key=<orig>:escalate`, `workspace_kind=scratch`) returned the same id
(`t_...` twice identical) with exactly one DB row on that key. A third call with
the same key but a DIFFERENT title/body returned the **same old card** with row
count still 1; the stored title/body were unchanged (`reason v1` kept).

- Mechanism (source): `kanban_db.py` checks `SELECT id ... WHERE idempotency_key=?
  AND status != 'archived' ORDER BY created_at DESC LIMIT 1` **before** the write
  txn and returns the existing id — the lookup is **key-only**, no body/title
  comparison (`kanban_db.py:1250-1259`). So: same key + different body = silently
  returns the old card, **not** a conflict error.
- Practical consequence: first write wins. If the escalation reason can evolve,
  encode a reason hash in the key (e.g. `<card>:escalate:<short-hash>`) or accept
  that a re-run keeps the first reason. The escalation card lands `ready`
  (unlinked control card observed `ready`).
- Residual risk: the pre-txn check notes a concurrent-create race may insert twice
  with the next lookup stabilising on the newest — irrelevant for the single-worker
  escalation sequence, but two racing workers with the same key could briefly make
  two cards.

### A2 — `kanban_link` direction/semantics, effect on the original — PROVEN, with one deadlock warning

Observed via the worker handler: `kanban_link(parent_id=<orig-running>,
child_id=<esc-ready>)` returned `{ok: true, gated: true, gated_by: <orig>}`; the
escalation card was demoted `ready → todo` with a `dependency_wait
(parent_not_done)` event, and the original stayed `running` (linking does not touch
the parent's state). Parents/children read back correctly
(`parent_ids(esc)=[orig]`, `child_ids(orig)=[esc]`).

- Semantics (source): `link_tasks` records the edge, then demotes a `ready` child
  to `todo` when the parent is not terminal (`done`/`archived`), returning
  `gated=True` (`kanban_db.py:1559-1607`). A `running` child can only be linked
  retroactively by its owning worker with run-id proof, else `ValueError`.
- **Warning (observed): linking `orig → esc` parks the escalation card in `todo`,
  which is NOT dispatchable — while the original sits `blocked` waiting for the
  planner. That direction deadlocks escalation** until the original completes
  (after the original was completed, the esc card flipped `todo → ready` with no
  further promotion needed from `recompute_ready`). The reverse edge
  `esc(parent) → orig(blocked child)` was allowed at the DB layer with
  `gated=false` and changed neither card's status (only `ready` children are
  demoted). Recommended order is therefore create → block → link `esc → orig`
  (traceability without gating), or no link at all with the origin id in the body.
  The `esc → orig` direction via the **worker handler** (as opposed to the DB
  function) is NOT_PROBED — source predicts success since the child is not running,
  but it was not executed through `_handle_link`.
- Reverse-link-while-running (`esc → orig` with orig still `running`) is refused:
  `ValueError: child is already running`.

### A3 — Order, crash safety, stale reclaim, re-run convergence — PROVEN

Crash simulated after create (+link) but before block: the original's claim TTL was
expired and `release_stale_claims` ran — observed `reclaimed=1`, original
`blocked` with `consecutive_failures=1` (card had `max_retries=0`), escalation card
untouched (`todo` in that run; `ready` when unlinked). The mid-crash state is
therefore: one escalation card exists, original is `blocked` (NOT re-dispatched —
`blocked` is not a claimable phase, and `blocked`+`gave_up` with the counter held
keeps `recompute_ready` at `promoted: 0`).

Re-run of the same sequence after `unblock` + re-claim (same idempotency key)
converged: create returned the identical escalation id, `block` succeeded, final
state = one escalation card + one `blocked` original (`esc_count=1`).

- Caveat (inherited from the review): stale-reclaim/retry convergence is bounded
  automatic retry with explicit exceptions (not at-most-once dispatch) — exit-75
  requeues bypass the breaker, so the same workout that converges here could still
  double-spawn an exit-75 card across ticks. For escalation this is contained by
  the idempotency key (second spawn's create returns the same card).

### A4 — Planner side: list blocked, read escalation, unblock — PROVEN

From an orchestrator context (no `HERMES_KANBAN_*` env, scratch `planner` profile
present): `kanban_list(status=blocked)` saw the original (`count=1`);
`kanban_show(esc)` returned the escalation card (`assignee=planner`,
parents, runs); `kanban_unblock(orig)` returned `{ok: true, status: ready}` and the
card moved `blocked → ready` with `consecutive_failures` reset to 0 (deliberate
unblock resets the spawn/crash counter; `block_kind` history survives).

- `unblock` requires what the worker lacks: `kanban_unblock` (like `kanban_list`)
  is in `_ORCHESTRATOR_TOOLS`, hidden from dispatcher-spawned workers by the
  `check_fn` gate **and** refused at the handler by `_require_orchestrator_tool`.
  A worker-context `kanban_unblock` call was observed refused with the
  orchestrator-only error. So the planner (or any orchestrator/toolset context)
  can release the card, and the worker cannot self-release — the intended
  asymmetric handoff.

### A5 — Dispatch eligibility of a `planner`-assigned ready card — PROVEN

- `profile_exists`: `planner=True`, `runner=True`, `ghost-profile-xyz=False`
  (scratch `profiles/` dirs; `default` is always true).
- `dispatch_once(dry_run, ...)` listed the ready planner escalation card in the
  spawn set with no `skipped_nonspawnable`, `skipped_per_profile_capped`, or
  `skipped_unassigned` entries; a real tick with a stub `spawn_fn` (dead PID, no
  worker launched) actually selected planner cards (`(esc, planner)` and the
  unlinked planner control both spawned). `max_in_progress_per_profile=1` was
  passed and produced no caps (single in-flight per profile).
- Allowlist: the scratch home has no `kanban.dispatch_profiles` key, i.e. upstream
  default — any existing profile is claimable. Review-lane reservation logic
  (`ready_budget` holdback when spawnable review rows exist) was visible in code;
  with small budgets a ready planner card can defer one slot behind review work —
  size `max_spawn` accordingly.

## Shape B — `kanban_request_review(reviewer=planner)` same-card handoff

### B1 — Review move + reassignment, no artifacts, uncertain outcome — PROVEN

On a running card with the correct `HERMES_KANBAN_RUN_ID`, `_handle_request_review
({summary, reviewer: planner})` with **no** `artifacts`/`metadata` returned
`{ok: true, status: review}`; the card moved `running → review` and was reassigned
`runner → planner` (reviewer must be an installed profile — `planner` was
accepted). No completion summary/result was required: the escalation case (stuck,
no deliverables) is acceptable input. A stale run id was observed failing closed
(`not in running/ready (or expected_run_id did not match)`), so a superseded
worker cannot move the card.

### B2 — Review-lane dispatch default, failure/retry accounting — PROVEN (dispatch), PARTIAL (accounting nuance)

- `review_dispatch_enabled()` default observed `True`; config key
  `kanban.review_dispatch` (`config_defaults.py:1899`). A dry tick enumerated the
  `review` card in the spawnable set alongside ready rows, and a stub-spawn tick
  claimed review-lane work (reviewer claim uses the separate
  `claim_review_task`: `review → running` with `source_status=review`; plain
  `claim_task` on a `review` card correctly returns `None`).
- Accounting: `consecutive_failures` is deliberately **preserved** across review
  transitions (source comment: a review move is not evidence the pathology
  cleared; only `complete_task` resets it), and the card kept its
  `max_retries=0` override — under which the per-task override beats the
  dispatcher `failure_limit`, so a reviewer-side crash blocks the shared card on
  the first failure. Observed failures stayed 0 on the untouched card; the
  block-on-first-reviewer-crash path itself was not exercised live (PARTIAL),
  only read from `_record_task_failure` (`kanban_db_dispatch.py:1391-1400`).

### B3 — `kanban_request_changes` returns the card to the implementer — PROVEN (reviewer path)

`request_changes` requires an **active review run**: calling it on a `review` card
with no claimed run was observed refused (`not in an active review run`, card
unchanged). After `claim_review_task` as the reviewer, `_handle_request_changes
({reason})` from the reviewer context returned `{ok: true, status: ready,
implementer: runner}` — the card landed `ready` reassigned to the original
implementer profile (parent gating reapplied). The full B round-trip
(runner → review/planner → ready/runner) is therefore proven at the tool-handler
layer.

## Cross-checks

### C1 — Safe runner exit codes after escalating — PROVEN (P1b Q3 reused + local confirm)

P1b Q3 evidence (reused, not re-run): exit `1` → `blocked` (counter-held,
non-sticky); exit `75` → back to `ready`, counter untouched (requeues past
`--max-retries 0` — the one never-retry hole); exit `78` → `blocked` **sticky**;
exit `0` with no terminal board call → `blocked` **sticky** (`protocol_violation`).

Locally confirmed for the escalation posture: a worker-`block`ed card is sticky
(`_has_sticky_block=True`) and `detect_crashed_workers` does **not** return it
(no run to reap — nothing to requeue regardless of the process's exit code); an
exit-0-without-terminal-call on an active review-claimed run landed `blocked` /
failures 1 / sticky. Net: **once the worker has blocked (Shape A) or
requested-review (Shape B closes the implementer run), its own exit code cannot
trigger a requeue** — exit `0` is the clean choice; `78` is equally safe on a
blocked card. The residual exit-75 risk attaches to the *planner/escalation*
card's future runs, not to the parked original.

### C2 — Card for an arbitrary profile outside `dispatch_profiles` — PROVEN

`create_task(assignee=ghost-profile-xyz)` succeeded (no assignee validation at
create). A dry dispatch put it in `skipped_nonspawnable`, never in `spawned`; it
sits `ready` unspawned. So a worker typo (or a planner profile missing on the
dispatching home) fails safe: the card waits instead of executing somewhere
unexpected. (`dispatch_profiles` absent here = allowlist open; a present-but-empty
key would additionally fail closed to claiming nothing.)

### C3 — Which toolset names expose `kanban_unblock`/`kanban_list` to the planner — PROVEN

All kanban tools register under `toolset="kanban"` (`tools/kanban_tools.py:1295-
1313`); `kanban_list` + `kanban_unblock` are the only two in
`_ORCHESTRATOR_TOOLS`, gated by `_check_kanban_orchestrator_mode` (hidden from
`HERMES_KANBAN_TASK` workers) with a handler-level `_require_orchestrator_tool`
second fence. Lifecycle tools (`complete/block/schedule/request_review/
request_changes`) plus `create/link/heartbeat/comment/attach*` and `show` use
`_check_kanban_mode` (dispatcher workers + profiles with the `kanban` toolset).
Config surface: the profile's `toolsets` includes `kanban`, or
`platform_toolsets.<platform>` resolves it (`_profile_has_kanban_toolset`,
`tools/kanban_toolset_context.py`). The planner profile therefore needs the
`kanban` toolset (or an orchestrator/toolset context) to see
`kanban_list`/`kanban_unblock`; the runner needs only the worker subset.

## Recommendation: Shape A (create-new-card + self-block)

Reasons from the evidence:

1. **Failure isolation.** The escalation card starts fresh (`failures=0`, no
   inherited override unless set); the original parks `blocked` with its history
   intact. Shape B carries the implementer's failure counter and `max_retries=0`
   override into the review lane, so a reviewer-side crash blocks the single
   shared card — coupled fate where A has separated fate.
2. **Crash-safe convergence.** Same-key re-runs converge to one escalation card +
   one blocked original (observed); the mid-crash state (card exists, original
   `blocked` via stale reclaim) is itself the desired end state.
3. **Asymmetric release.** Only an orchestrator/planner context can `unblock`;
   the worker cannot self-release (observed refusal) — the planner truly gates
   resumption. Shape B's return path also works but needs an active reviewer
   claim first (observed two-step), i.e. more choreography for the same outcome.
4. **Dispatch fit.** Ready planner cards are selected by the normal ready lane
   (observed with stub spawn); review-lane work shares the spawn budget with the
   ready reservation, adding scheduling coupling B does not need.
5. **First-write-wins is manageable** (key-only idempotency, observed): hash the
   reason into the key if reasons evolve.

Residual risks of A (must be carried into the runbook):

- **Link direction**: `orig → esc` deadlocks dispatch (`todo` esc waits on the
  `blocked` orig). Link `esc → orig` (traceability, no gating) or don't link.
- **Key-only idempotency**: same key + new reason silently keeps the old card —
  no conflict signal. Never reuse a bare `<card>:escalate` key across distinct
  escalation rounds without a reason hash.
- **Exit 75 still requeues** the escalation card past `max_retries=0`; planner-side
  mutations must be idempotent regardless.
- **No self-rescue**: a `blocked` original needs a planner/orchestrator `unblock`;
  if no planner dispatcher watches the `planner` lane, both cards stall (esc
  `ready` unspawned, orig `blocked`). Monitor for `blocked` age.
- Claim CAS is concurrent-claim exclusion only; every Proxmox/SSH mutation still
  needs an external idempotency fence (P1b Q6 finding, unchanged).

## Recommended runner SOUL escalation sequence (Shape A)

```text
1. kanban_create(title="ESCALATE <orig-id>: <one-line symptom>",
                assignee="planner",
                body="<what was attempted> / <exact blocker> / <what the planner must decide> / origin: <orig-id>",
                idempotency_key="<orig-id>:escalate:<short-hash-of-reason>",
                workspace_kind="scratch")
   -> expect the returned task id; an identical id on retry means "already escalated, proceed".
2. kanban_block(task_id=<orig-id>,
                reason="Escalated to planner in <esc-id>: <what is needed>. No further worker action until unblocked.",
                kind="needs_input")
   -> expect {ok: true, status: blocked}. (kind "needs_input"; "capability"/"transient"
      are the other honest options; never use block to dodge completion duties.)
3. (Optional traceability, no gating) kanban_link(parent_id=<esc-id>, child_id=<orig-id>).
   NEVER link parent_id=<orig-id> child_id=<esc-id>: it demotes the escalation card to
   todo behind the blocked original and stalls dispatch.
4. Exit 0 immediately with the escalation id in the final message. Do NOT heartbeat,
   complete, or retry after step 2 — the card is parked and any exit is requeue-free
   (no open run remains).
Planner side: kanban_list(status=blocked) -> kanban_show(<esc-id>) ->
   act (fix/answer, optionally kanban_comment on the original) ->
   kanban_unblock(<orig-id>) to resume, or kanban_complete(<orig-id>) to close.
```

## What remains for a LIVE probe on guest 231 (list only — not done here)

1. Bootable CLI on the live home (`hermes kanban ...` equivalents of the above)
   and the exact worker-visible tool surface under a real dispatcher spawn.
2. End-to-end Shape A run: real runner worker escalates, real planner worker is
   dispatched, unblocks the original, original resumes — with worker-log exit
   trailers confirming no requeue on either side.
3. Exit-75-during-escalation behaviour live (quota wall between create and block)
   and exit-78 on the planner card (sticky block, operator unblock).
4. `dispatch_profiles` allowlist + `max_in_progress_per_profile=1` under the real
   two-profile dispatcher layout (one dispatcher per profile per DB), including
   the review-lane reservation under backlog.
5. `kanban.dispatch_profiles` / `review_dispatch` / toolset wiring as deployed on
   the guest (planner sees list/unblock; runner does not).
6. Real stdio MCP + model turns for both profiles (credential isolation,
   per-profile provider routing) — explicitly out of scope here.
7. Stale-reclaim TTL path with a real dead worker PID (kill -9 mid-card) rather
   than the synthetic TTL expiry used here.

## Method note (reproducibility)

Read-only source inspection of the installed checkout plus four scratch scripts
run with the dependency-venv interpreter against a throwaway `HERMES_HOME`
(`init_db`; `planner`/`runner` profile dirs; `HERMES_KANBAN_DB` override; fake
`HERMES_KANBAN_TASK`/`HERMES_KANBAN_RUN_ID` worker binding; stub `spawn_fn`
returning dead PID `999999`; `HERMES_KANBAN_CRASH_GRACE_SECONDS=0` where noted).
No CLI invocation, gateway, model call, provider key, network use, or write to
the real Hermes home. Claim locks are rendered `<host>:<pid>` throughout; no
hostnames, addresses, tokens, or emails appear. All verdicts above rest on the
scratch DB rows/events observed, with source file/line anchors where the code
explains the mechanism.
