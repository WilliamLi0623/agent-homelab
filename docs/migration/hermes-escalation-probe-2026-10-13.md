# Hermes escalation shapes A/B — scratch library-level probe (P1c-v2) — 2026-10-13
# (corrected 2026-10-13 after independent review: planner/worker authority,
# evidence provenance, retry prerequisites — see Correction record at the end)

Subject: **Hermes Agent v0.21.6** (installed checkout, read-only; same pin as the
P1b document). Companion base (external to this tree): the P1b checkout's
`docs/migration/hermes-noncontroller-capability-2026-10-13.md`
(Q3/Q4/Q6) and its independent review, whose corrections are respected here:
claim locks are written `<host>:<pid>` (never printed); claim CAS is concurrent-claim
exclusion only, not an at-most-once dispatch guarantee (an exit-75 card was observed
spawned twice across two ticks); with `max_retries=0` the per-task override beats
`failure_limit`; the spawn cap is a dispatcher-path bound, not a board-wide fence;
a worker CAN change its own card's assignee through
`kanban_request_review(reviewer=...)`. No text is copied from the P1b document.
(The P1b document is not in this tree; readers should resolve it through its
owning lane, not this path.)

Probe environment (scratch only, per task scope):

- Fix-round homes (correction): `HERMES_HOME=/home/<user>/scratch/p1c-v2-fix-20261013`,
  `/home/<user>/scratch/p1c-v2-cap-20261013`, `/home/<user>/scratch/p1c-v2-gate-20261013`,
  `/home/<user>/scratch/p1c-v2-rev-20261013`, `/home/<user>/scratch/p1c-v2-arel-20261013`
  (each mode `0700`, `planner` + `runner` profile dirs), each with its own
  `HERMES_KANBAN_DB=<home>/kanban.db` (WAL). Original round:
  `HERMES_HOME=/home/<user>/scratch/p1c-v2-20261013`. The real Hermes home was never
  opened for write; no guest, Proxmox, model, provider key, network, CLI boot, or
  install mutation was involved.
- The `hermes` launcher does not boot here (same fault as P1b: no committed
  dependency environment), so all evidence is library-level via the installed
  dependency interpreter
  (`.../installs/fbd349722a12ab71/environments/796bec1979364ccfad50cbba3f449547/venv/bin/python`,
  `PYTHONPATH=<installed-hermes-agent>`, `PYTHONDONTWRITEBYTECODE=1`): `kb.init_db`,
  `kb.create_task/claim_task/claim_review_task/block_task/link_tasks/unblock_task/
  complete_task/recompute_ready/release_stale_claims`, `kbd.dispatch_once` (real and
  `dry_run`, plus a stub `spawn_fn` returning dead PID `999999` — a stub tick
  CLAIMS the card exactly like a real dispatch, only the worker subprocess is
  fake; everything after a stub tick runs against a genuinely claimed card),
  `kbd.detect_crashed_workers`, and the real worker tool handlers in
  `tools/kanban_tools.py` (`_handle_create/block/link/list/show/unblock/
  request_review/request_changes/comment/complete`) driven with a fake worker identity
  (`HERMES_KANBAN_TASK` + `HERMES_KANBAN_RUN_ID` + `HERMES_KANBAN_CLAIM_LOCK`, the
  three bindings `_default_spawn` sets).
- Verdict labels: PROVEN (observed on the scratch DB by the exact command quoted),
  PARTIAL (observed with a bounded gap), NOT_PROBED (needs a live host/model/CLI,
  with reason), ABSENT (looked for, not found). Probe scripts and JSON outputs
  remain under the scratch directories (`probe_a/b/c/d.py`, `fix_p1.py`,
  `fix_e.py`, `fix_cap.py`, `fix_gate.py`, plus ad-hoc one-liners); redacted
  outputs below show scratch-local synthetic task ids.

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
  encode a per-round generation id in the key (e.g.
  `<card>:escalate:round-<n>`); a reason hash alone is NOT enough — reusing the
  same key after the planner card reaches `done` returns that old DONE card
  (observed: same key returned the done card; only a fresh round key produced a
  new `ready` card), so a repeated identical blocker with the same key would
  produce no new planner work. The escalation card lands `ready`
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
  demoted). **But it is not merely traceability**: `unblock_task` re-gates on
  parents (`kanban_db.py:3579-3600`) — observed (fix-gate probe): `unblock(orig)`
  with the esc parent still open returned `ok: true` but landed the original in
  `todo`, NOT `ready`; after the esc card was completed, the original promoted to
  `ready` (promotion via the completion path; follow-up `recompute_ready`
  reported `promoted: 0`). So this edge gates resumption: the release sequence
  MUST complete the escalation card before unblocking the original, or use a
  comment/body reference with no edge. Recommended order is therefore create →
  block → link `esc → orig` (traceability WITH gating — esc must reach `done`
  before release), or no link at all with the origin id in the body.
  The `esc → orig` direction via the **worker handler** (as opposed to the DB
  function) is NOT_PROBED — source predicts success since the child is not running,
  but it was not executed through `_handle_link`.
- Reverse-link-while-running (`esc → orig` with orig still `running`) via a bare
  DB call without run-id proof is refused:
  `ValueError: child is already running`. Qualifier: the owning worker MAY link
  its own running card by supplying its trusted `expected_child_run_id`
  (observed: owner run-id link of `esc → running orig` succeeded, `gated=False`;
  `link_tasks` docstring + `kanban_db.py:1570-1573`). The refusal covers only the
  unowned/unbound call.

### A3 — Order, crash safety, stale reclaim, re-run convergence — PROVEN (conditional on the retry prerequisite)

Prerequisite (observed, fix-E5 probe): the no-redispatch mid-crash state holds
for an original card created with `max_retries=0` (stale reclaim with
`failure_limit=1` → `blocked` / failures 1). With DEFAULT retries
(`max_retries=None`), the same synthetic TTL expiry + default stale reclaim
returned the card to `ready` (failures 1) — i.e. it WILL be re-dispatched. The
recommended sequence must therefore set `max_retries=0` (or `1`) on the original
card at creation; without it, crash-between-create-and-block requeues the worker
and the escalation `kanban_create` re-run is what keeps it to one card
(same-key convergence) rather than the block.

Crash simulated after create (+link) but before block, with `max_retries=0`: the original's claim TTL was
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

### A4 — Planner side: release authority — CORRECTED (was: overstated)

**Correction to the original A4 verdict: the original experiment cleared
`HERMES_KANBAN_TASK`/`RUN_ID`, so it proved only that an UNBOUND orchestrator
can unblock — not that a dispatched planner worker can.** The fix probe bound a
claimed planner escalation card exactly the way `_default_spawn` binds it
(`HERMES_KANBAN_TASK` + `HERMES_KANBAN_RUN_ID` + `HERMES_KANBAN_CLAIM_LOCK`;
`kanban_db_dispatch.py:2888`), with the `kanban` toolset visible, and called the
release sequence through the real handlers. Observed:

- `_check_kanban_mode()` → true (worker tools visible),
  `_check_kanban_orchestrator_mode()` → false (list/unblock hidden) — visibility
  rule `tools/kanban_tools.py:83-102`.
- `kanban_list(status=blocked)` → orchestrator-only error.
- `kanban_unblock(orig)` → orchestrator-only error (second fence
  `_require_orchestrator_tool`, `kanban_tools.py:301`).
- `kanban_complete(orig)` → cross-task ownership refusal (`_enforce_worker_task_
  ownership`, `kanban_tools.py:250-300`): a dispatched worker may only mutate its
  own card.
- `kanban_comment(orig)` → `{ok: true}` — cross-task commenting is the open
  handoff channel (by design, `#19713`).
- `kanban_show` (either card) → works (read-only).
- Completing its OWN esc card → works (`{ok: true}`; run closed, card `done`).

**Therefore: a dispatched planner worker CANNOT release the blocked original —
not via unblock, not via completing it.** No profile naming or toolset
configuration changes this; it is a deterministic source refusal, not a live
unknown. The actors that CAN release the original are: (a) an unbound
orchestrator/operator context (no `HERMES_KANBAN_TASK`), observed
`kanban_unblock(orig)` → `{ok: true, status: ready}` with the failure counter
reset; or (b) a shape that never parks the original in `blocked` (Shape B).
The unbound-orchestrator results from the original round (list sees blocked,
show reads esc, unblock → ready) stand, re-labelled: they prove the
orchestrator release step, not planner-worker authority.

### A5 — Dispatch eligibility of a `planner`-assigned ready card — separated experiments

**Correction: the original A5 merged incompatible observations** (a runner-only
capped tick, an uncapped multi-card tick, and a capped claim about planner cards
— the retained `out_b.json` shows `esc_spawned=false`). The fix round re-ran
each claim as exactly one command; only what one replay proves is PROVEN:

- E-cap (PROVEN, isolated home, exactly two ready planner cards, nothing else
  spawnable): `dispatch_once(dry_run, max_spawn=8, max_in_progress=8,
  max_in_progress_per_profile=1)` → `spawned=[planner-A]`,
  `skipped_per_profile_capped=[(planner-B, planner, 1)]`; the stub-`spawn_fn`
  tick with the same cap selected the same single card with the same cap entry.
  A ready card assigned to an installed profile IS dispatcher-eligible, and the
  per-profile cap defers (not drops) the excess.
- E-allowlist (PROVEN): with `kanban.dispatch_profiles: ["runner"]`, the
  installed `planner` card was NOT selected (`planner_selected=false`, allowlist
  resolved to `[runner]`); with a present-but-empty list, NO cards were selected
  (fail-closed, allowlist `[]`). `profile_exists`: `planner=True`, `runner=True`,
  `ghost-profile-xyz=False`.
- E-budget (PROVEN, `fix2_budget.py` on an isolated home, tuple-aware reads of
  the raw dispatcher fields). Correction: the earlier `fix_e.py` mixed-tick
  "observed symptom" is WITHDRAWN — it tested a task-id string for membership
  in `skipped_per_profile_capped`, which holds `(task_id, profile, count)`
  tuples, so its false/empty cap output proved nothing. Correct re-run (one
  ready runner + two ready planners, NO review rows, cap=1): `spawned=[runner,
  planner-one]`, `skipped_per_profile_capped=[(planner-two, planner, 1)]` — the
  second planner WAS capped; the reservation cannot explain anything with no
  review rows present. Reservation isolation (one fresh ready planner + one
  `review` row, `max_spawn=1`, no per-profile cap): `spawned=[review-card]`,
  the ready planner deferred — the `ready_budget` holdback
  (`kanban_db_dispatch.py:2380-2394`) observably reserves the single slot for
  the review lane. Practical rule: size `max_spawn` so the reservation cannot
  stall the planner lane under backlog; the exact multi-tick starvation
  boundary is NOT_PROBED (needs a live backlog, listed below).

## Shape B — `kanban_request_review(reviewer=planner)` same-card handoff

### B1 — Review move + reassignment, no artifacts, uncertain outcome — PROVEN

On a running card with the correct `HERMES_KANBAN_RUN_ID`, `_handle_request_review
({summary, reviewer: planner})` with **no** `artifacts`/`metadata` returned
`{ok: true, status: review}`; the card moved `running → review` and was reassigned
`runner → planner` (reviewer must be an installed profile — `planner` was
accepted). No completion summary/result was required: the escalation case (stuck,
no deliverables) is acceptable input. The run-ID fence is PROVEN on a
still-`running` card (fix probe: wrong run id on a running card refused with
`expected_run_id did not match`, card stayed `running`) — the original round's
stale attempt had already moved the card to `review`, so that observation alone
did not isolate the CAS; the fix probe does.

### B2 — Review-lane dispatch default, failure/retry accounting — PROVEN (dispatch), PARTIAL (accounting nuance)

- `review_dispatch_enabled()` default observed `True`; config key
  `kanban.review_dispatch` (`config_defaults.py:1899`). E-review (PROVEN, fix
  round, isolated home): a `review` card with NO open run appeared in the dry
  tick's spawn set, and a stub-`spawn_fn` tick actually claimed it
  (`spawned=[review-card]`, card `review → running` with a NEW reviewer run,
  `claimed` + `spawned` events appended). Reviewer claim uses the separate
  `claim_review_task`: `review → running` with `source_status=review`; plain
  `claim_task` on a `review` card correctly returns `None`. (The original
  round's "review-row spawn" observation is withdrawn: that tick ran after
  `request_changes` had already returned the card to `ready/runner`.)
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
(no run to reap — nothing to requeue regardless of the process's exit code).
Correction on provenance: the original round's exit-0 observation ran against
the implementer run left over after `request_changes`, NOT an active
review-claimed run — withdrawn as review evidence; the sticky-block +
no-reap mechanics above (implementer posture) stand. Net: **once the worker has
blocked (Shape A) or requested-review (Shape B closes the implementer run), its
own exit code cannot trigger a requeue** — exit `0` is the clean choice; `78`
is equally safe on a blocked card. The residual exit-75 risk attaches to the
*planner/escalation* card's future runs, not to the parked original.

### C2 — Card for an arbitrary profile outside `dispatch_profiles` — PROVEN (extended)

`create_task(assignee=ghost-profile-xyz)` succeeded (no assignee validation at
create). A dry dispatch put it in `skipped_nonspawnable`, never in `spawned`; it
sits `ready` unspawned. Extended (fix round): an INSTALLED profile excluded by
`dispatch_profiles: ["runner"]` was likewise not selected, and a present-but-empty
allowlist selected nothing (fail-closed). So a worker typo (or a planner profile
missing on the dispatching home) fails safe: the card waits instead of executing
somewhere unexpected.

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
`tools/kanban_toolset_context.py`). Correction: the `kanban` toolset (or an
orchestrator/toolset context) is what exposes `kanban_list`/`kanban_unblock` —
but ONLY to callers WITHOUT `HERMES_KANBAN_TASK` set. A dispatched planner
worker (env task bound) is refused list/unblock even with the toolset
(FIX probe: visibility false, both handlers orchestrator-only errors). So "the
planner needs the kanban toolset" is true for an orchestrator-side planner
turn and FALSE as a grant of release authority to a dispatched planner worker;
the runner needs only the worker subset.

## Recommendation (corrected): Shape A CANNOT work as written — use A-relay or B

**Plain statement: Shape A as originally written (runner blocks its card, a
dispatched planner worker unblocks it) does not work.** The dispatched planner
worker is deterministically refused `kanban_list`, `kanban_unblock`, and
cross-task `kanban_complete` (FIX probe, bound exactly as `_default_spawn`
binds). The original recommendation's "asymmetric release" reason (item 3) is
withdrawn — the asymmetry is stronger than claimed: no dispatched worker of ANY
profile can release the card. What still works end-to-end, smallest change
first:

1. **A-relay (recommended, fully observed end-to-end on the scratch DB):**
   runner creates esc + blocks orig exactly as before; the dispatcher spawns the
   planner card; the planner worker writes its decision with `kanban_comment`
   on the ORIGINAL (cross-task commenting is open and observed `{ok: true}`)
   and `kanban_complete`s its OWN esc card; a separately identified UNBOUND
   orchestrator/operator step (no `HERMES_KANBAN_TASK`) first confirms the esc
   card is `done` (via `kanban_list`/`kanban_show`, which only the unbound
   context can call) and then runs `kanban_unblock(orig)` — observed
   `blocked → ready`, failures reset, card re-selected by the next dispatch
   tick. If the `esc → orig` parent edge is used, completing esc before
   unblocking is REQUIRED (else unblock lands orig in `todo`, observed);
   with esc `done`, unblock → `ready` → re-dispatched (observed). The release
   step belongs to the unbound orchestrator/operator — it cannot be the
   dispatched planner worker, which never gains list/unblock authority.
2. **B (demonstrated worker-to-worker return, no orchestrator needed):**
   `request_review(reviewer=planner)` → dispatcher spawns the review lane
   (observed claim `review → running` with a reviewer run) → reviewer
   `request_changes` → card `ready` back on the implementer profile (observed
   `ready/runner`). Coupled-failure-counter caveat stands, but it is the only
   shape whose return path stays inside dispatched-worker authority.

Why A-relay over B: failure isolation (fresh esc card vs shared counter),
crash-safe same-key convergence, and the esc card's `done` state as a durable
decision record. Cost of A-relay vs A-as-written: one orchestrator release step
that must exist somewhere in the deployment (operator, cron-orchestrator, or a
gateway turn — NOT a dispatched worker).

Original reasons 1, 2, 4, 5 stand (failure isolation, convergence, dispatch
fit, key-only idempotency with the round-key correction above). Original
reason 3 is replaced by the P1 finding.

Residual risks (must be carried into the runbook):

- **Release actor**: the unbound orchestrator/operator step must exist and watch
  for `blocked` originals with `done` esc cards; without it both cards stall.
  Monitor for `blocked` age.
- **Link gating**: `esc → orig` edge requires esc `done` before release (else
  `todo`, observed); `orig → esc` deadlocks dispatch (`todo` esc waits on the
  `blocked` orig). Complete esc first, then unblock — or no edge at all.
- **Key reuse across rounds**: same key after esc `done` returns the done card —
  use a per-round generation id (`<card>:escalate:round-<n>`), never a bare
  `<card>:escalate` or a reason-hash alone.
- **Retry prerequisite**: the original card MUST be created with `max_retries=0`
  (or `1`); with defaults a crash requeues instead of parking.
- **Exit 75 still requeues** the escalation card past `max_retries=0`; planner-side
  mutations must be idempotent regardless.
- Claim CAS is concurrent-claim exclusion only; every Proxmox/SSH mutation still
  needs an external idempotency fence (P1b Q6 finding, unchanged).

## Recommended runner SOUL escalation sequence (A-relay)

```text
Runner (dispatched, own card <orig-id>, card created with max_retries=0):
1. kanban_create(title="ESCALATE <orig-id>: <one-line symptom>",
                assignee="planner",
                body="<what was attempted> / <exact blocker> / <what the planner must decide> / origin: <orig-id> / round: <n>",
                idempotency_key="<orig-id>:escalate:round-<n>",
                workspace_kind="scratch")
   -> expect the returned task id; an identical id on retry means "already escalated, proceed".
      Key MUST be unique per escalation round: reusing a key whose card is done
      returns the done card and creates no new planner work.
2. kanban_block(task_id=<orig-id>,
                reason="Escalated to planner in <esc-id> round <n>: <what is needed>. No further worker action until unblocked.",
                kind="needs_input")
   -> expect {ok: true, status: blocked}. (kind "needs_input"; "capability"/"transient"
      are the other honest options; never use block to dodge completion duties.)
3. (Optional traceability WITH gating) kanban_link(parent_id=<esc-id>, child_id=<orig-id>).
   NEVER link parent_id=<orig-id> child_id=<esc-id>: it demotes the escalation card to
   todo behind the blocked original and stalls dispatch.
4. Exit 0 immediately with the escalation id in the final message. Do NOT heartbeat,
   complete, or retry after step 2 — the card is parked and any exit is requeue-free
   (no open run remains).
Planner (dispatched on <esc-id>; CANNOT unblock <orig-id> — deterministic refusal):
5. kanban_comment(task_id=<orig-id>, body="Planner decision round <n>: <do X>").
   Cross-task comments are the planner worker's ONLY write path to the original.
6. kanban_complete(task_id=<esc-id>, summary="<decision>", result="<do X>").
   The esc card MUST reach done before release if the esc->orig edge exists.
Orchestrator/operator (UNBOUND context — no HERMES_KANBAN_TASK; a dispatched
worker of any profile will be refused):
7. kanban_list(status=blocked) -> kanban_show(<esc-id>) to confirm done ->
   kanban_unblock(<orig-id>) -> expect {ok: true, status: ready}.
   The original resumes on the next dispatch tick (observed re-selected).
   Alternative Shape B return (no orchestrator): request_review/reviewer-claim/
   request_changes round-trip as proven in B1-B3.
```

## What remains for a LIVE probe on guest `<hermes-guest>` (list only — not done here)

1. Bootable CLI on the live home (`hermes kanban ...` equivalents of the above)
   and the exact worker-visible tool surface under a real dispatcher spawn.
2. End-to-end A-relay run with real processes: runner escalates, planner worker
   comments + completes esc, UNBOUND orchestrator/operator step unblocks the
   original, original resumes — with worker-log exit trailers confirming no
   requeue on either side. (A-as-written two-worker release is already refuted
   at library level and must NOT be attempted live as designed.)
3. Exit-75-during-escalation behaviour live (quota wall between create and block)
   and exit-78 on the planner card (sticky block, operator unblock).
4. `dispatch_profiles` allowlist + `max_in_progress_per_profile=1` under the real
   two-profile dispatcher layout (one dispatcher per profile per DB), including
   the review-lane reservation under backlog.
5. `kanban.dispatch_profiles` / `review_dispatch` / toolset wiring as deployed on
   the guest (unbound orchestrator sees list/unblock; dispatched workers of any
   profile do not).
6. Real stdio MCP + model turns for both profiles (credential isolation,
   per-profile provider routing) — explicitly out of scope here.
7. Stale-reclaim TTL path with a real dead worker PID (kill -9 mid-card) rather
   than the synthetic TTL expiry used here.

## Method note (reproducibility)

Hermes source provenance (immutable, read-only): Hermes Agent v0.21.6,
install-stamp commit `818c13be1dc4fd28987e1e881a9408224afd4535`
(upstream `908e4a4b`); `hermes --version` reports
`Hermes Agent v0.21.6 (2026.9.24)`. Probes import `hermes_cli` + `tools` from
that installed checkout via the dependency-venv interpreter:

```sh
VPY=.../installs/fbd349722a12ab71/environments/796bec1979364ccfad50cbba3f449547/venv/bin/python
HERMES_HOME=/home/<user>/scratch/<probe-home-0700> \
PYTHONPATH=<installed-hermes-agent> \
PYTHONDONTWRITEBYTECODE=1 \
HERMES_KANBAN_DB=/home/<user>/scratch/<probe-home-0700>/kanban.db \
"$VPY" <probe-script>.py
```

Each probe home holds `profiles/planner/config.yaml` + `profiles/runner/
config.yaml` (each `{}`), created by the script before `kb.init_db()`.
Worker binding mirrors `_default_spawn` (`kanban_db_dispatch.py:2888`):
`HERMES_KANBAN_TASK=<id>`, `HERMES_KANBAN_RUN_ID=<run>`,
`HERMES_KANBAN_CLAIM_LOCK=<lock>`. A stub `spawn_fn` returns dead PID `999999`
after appending the `[kanban-worker-exit] rc=N` trailer — the tick still CLAIMS
the card through the real dispatch path; only the worker subprocess is fake.
`HERMES_KANBAN_CRASH_GRACE_SECONDS=0` where noted.

Exact reproduction snippets (sanitized; scratch task ids differ per run):

Review-lane dispatch (E-review, isolated home — unclaimed `review` card IS
dispatched and claimed with a reviewer run):

```python
v = kb.create_task(conn, title='rev review card', assignee='runner',
                   max_retries=0, workspace_kind='scratch')
assert kb.claim_task(conn, v) is not None
os.environ['HERMES_KANBAN_TASK'] = v
os.environ['HERMES_KANBAN_RUN_ID'] = str(kb.get_task(conn, v).current_run_id)
kt._handle_request_review({'task_id': v, 'summary': 'need review',
                           'reviewer': 'planner'})
del os.environ['HERMES_KANBAN_TASK']; del os.environ['HERMES_KANBAN_RUN_ID']
got = []
kbd.dispatch_once(conn, spawn_fn=lambda task, *a, **k: (got.append(task.id), 999999)[1],
                  reconcile_orphans=False, max_spawn=8, max_in_progress=8)
t = kb.get_task(conn, v)  # running, new reviewer run, 'claimed'+'spawned' events
```

```json
// observed output (ids synthetic):
// request_review: {"ok": true, "status": "review"}
// pre-tick: review planner
// stub_spawned: ["t_..."]  post-tick: running planner, new run id
// events: created, claimed, review_requested, claimed, tip_scratch_workspace, spawned
```

A-relay end-to-end (several commands — the first combined attempt failed, and
the failure is part of the evidence):

1. Combined create+block+link+dispatch+claim in one command FAILED at the
   post-dispatch manual `claim_task(esc)`: the stub tick had ALREADY claimed
   the card (`status: running`), so the redundant claim returned `None`
   (`AssertionError`). Lesson: after a stub/real dispatch tick, bind to the
   tick-opened run instead of claiming again.
2. Binding to the tick-opened run, `kanban_comment(orig)` → `{ok: true}` and
   `kanban_complete(esc)` closed the run (`completed` event, esc `done`) — but
   the ad-hoc output parser raised `KeyError: 'status'` because the complete
   reply carries no `status` field (`{ok, task_id, run_id, attachments}`).
   Re-reading the reply keys and the DB gave: `comment_ok: true`,
   `final: {orig: blocked, esc: done, orig_failures: 0}`.
3. Orchestrator release (env cleared): `kb.unblock_task(conn, orig)` →
   `{ok: true, orig: ready, failures: 0}`; next stub tick re-selected the
   original (`orig_redispatch_selected: true`). Exact commands:

```python
# runner turn (bound to claimed orig):
esc = json.loads(kt._handle_create(
    {'title': 'arel esc', 'assignee': 'planner', 'body': 'decide X; origin ' + orig,
     'idempotency_key': orig + ':escalate:round1',
     'workspace_kind': 'scratch'}))['task_id']
kt._handle_block({'task_id': orig, 'reason': 'waiting on ' + esc, 'kind': 'needs_input'})
kb.link_tasks(conn, esc, orig)  # gated=false; statuses unchanged
kbd.dispatch_once(conn, spawn_fn=stub999999, reconcile_orphans=False,
                  max_spawn=8, max_in_progress=8)  # selects esc, opens run 2
# planner turn (bound to the TICK-OPENED run — do NOT claim_task again):
os.environ['HERMES_KANBAN_TASK'] = esc
os.environ['HERMES_KANBAN_RUN_ID'] = str(kb.get_task(conn, esc).current_run_id)
kt._handle_comment({'task_id': orig, 'body': 'planner decision: do X'})  # ok:true
kt._handle_complete({'task_id': esc, 'summary': 'decided X', 'result': 'do X'})
# orchestrator release (no HERMES_KANBAN_* env):
kb.unblock_task(conn, orig)  # ok:true, blocked -> ready, failures 0
```

```json
// observed final state: {"comment_ok": true, "final": {"orig": "blocked", "esc": "done",
//   "orig_failures": 0}, "orig_redispatch_selected": false}
// then after unblock: {"unblock_after_esc_done": {"ok": true, "orig": "ready",
//   "failures": 0}, "redispatch": {"selected_orig": true}}
```

Scripts: original round `probe_a/b/c/d.py`; fix round `fix_p1.py`, `fix_e.py`,
`fix_cap.py`, `fix_gate.py`, `fix2_budget.py` (all under scratch; all exited 0
on replay). No CLI invocation, gateway, model call, provider key, network use,
or write to the real Hermes home. Claim locks are rendered `<host>:<pid>`
throughout; no hostnames, addresses, tokens, or emails appear. All verdicts
above rest on the scratch DB rows/events observed, with source file/line
anchors where the code explains the mechanism.

## Correction record (2026-10-13, after independent review of 20738cb)

Independent review (`p1cv2-REVIEW.md`, codex-b, verdict CHANGES_REQUESTED,
findings P1-evidence/P2-1..P2-6) is addressed in this revision by new scratch
evidence, not by rewording:

- P1 (blocking): bound-planner release refusal proven (`fix_p1.py`); A4
  re-labelled to orchestrator release; recommendation replaced (A-as-written
  refuted → A-relay or B); SOUL sequence rewritten with the orchestrator step.
- Evidence invariant (blocking): A5 split into single-command experiments
  (E-cap/E-allowlist/E-budget, `fix_cap.py` + `fix_e.py`); review-lane dispatch
  re-proven on an unclaimed review card (isolated home); withdrawn observations
  named (capped planner claim, review-row spawn, review-run exit-0).
- P2-1: `esc → orig` gating on unblock proven (`fix_gate.py`); sequence requires
  esc `done` before release.
- P2-2: `max_retries=0` prerequisite added to A3 + SOUL step 0 (default-retry
  `ready` outcome observed, `fix_e.py` E5).
- P2-3: link refusal qualified to unowned/unbound calls (owner run-id link
  observed succeeding).
- P2-4: run-ID fence isolated on a running card; allowlist extended to
  installed-but-excluded + empty (`fix_e.py` E4); C3 corrected to env-bound
  visibility.
- P2-5: round-generation keys replace reason hashes (done-card reuse observed,
  `fix_e.py` E6).
- P2-6: companion marked external (not in this tree).
- Review item 3 (Go test failures in `cmd/controller`, `internal/codexsession`,
  `internal/sessionruntime`): per FIX task, ignored — they reproduce on the
  base and no product file is touched by this docs-only change.

## Correction record 2 (2026-10-13, after re-review of db41084)

Re-review (`p1cvr-REVIEW.md`, codex-b, CHANGES_REQUESTED, 1 P1 + 3 P2) closed
the release-authority, E-cap, E-allowlist, re-gating, retry-prerequisite,
run-fence, round-key and companion items; this revision closes the remainder:

- P1 (blocking): `fix_e.py` E-budget withdrawn (tuple-membership reporting bug —
  task-id string tested against `(task_id, profile, count)` tuples). Correct
  re-run `fix2_budget.py`: no-review-rows tick capped the second planner
  `(id, planner, 1)`; reservation isolation (1 ready planner + 1 review row,
  `max_spawn=1`) selected the review card and deferred the ready planner —
  E-budget now PROVEN with exact raw outputs.
- P2 release wording: orchestrator confirms esc `done` then lists/unblocks;
  "MUST complete esc first" / "either order works" / "planner sees list/unblock"
  removed.
- P2 reproducibility: interpreter invocation, per-home setup, worker bindings,
  E-review + A-relay snippets with observed outputs and the two instructive
  failures (redundant claim `AssertionError`; complete-reply `KeyError`) now in
  the Method note, with Hermes `v0.21.6` / `818c13be` provenance.
- P3: `result="<do X>"` quote closed.
