# WP-01B work order (store transitions), 2026-10-05

Current override (2026-10-08, Muse follow-up): **T5 PARTIAL, operational gate
CLOSED**. S1 task identity gap reproduced at a607675; repair f09b6d6 on draft
PR #16 passes local required checks, exact-head Gemini Standards/narrow Spec
APPROVE, and all six jobs of Linux/race CI37722850621. The accepted numeric task.id comparison rejects real
source-template clone ids and cross-container move composite ids; a reviewed
operation-specific durable identity/specification decision is required. T8 owner
acceptance, trusted identity / R5-A2-f and WP-01C remain gated. Prior APPROVE/CI
records below are historical and missed the reproduced condition. See the newest
checkpoint in [CURRENT_STATE](../CURRENT_STATE.md) and the response on PR #16.

Current reconciliation (2026-10-08): the owner instructed codex-b to resolve
the parallel lines. Canonical rollup is `a607675` (source checkpoint `f2d37b9`) on
`agent/wp01b-t6-integration-20261007`, standalone main-based PR #16. The older
`8739a30`/`247af73` T5 line is SUPERSEDED for integration and retained unchanged.
The board carrier remains `claude/repo-status-audit-da0af8`. See
[line reconciliation and exact evidence](wp01b-line-reconciliation-2026-10-08.md).
Historical narrative below is preserved; the current task states take precedence.

Terminal rollup evidence: exact a607675 CI37719047029 completed SUCCESS on all
six jobs; exact documentation supplement Standards/Spec APPROVE. Board7960946
CI37719041779 passed four jobs on its documentation-only tree. Supporting PRs
9 and 12-15 remain drafts, with their commits and historical reports preserved.

Historical owner: orchestrator. Writer: one worker per task, one task at a time, branch `agent/wp01b-store-20261005`
(worktree `.claude/worktrees/wp01b-store-20261005`). Current continuation: codex-b orchestrates and independently runs
build, vet, gofmt and tests, commits and feeds failures back. Gemini's writer stalled without edits;
a single native fallback completed the bounded round-5 fix. Gemini reviewed the exact SHA;
Muse was abandoned by its 900-second inactivity watchdog with no verdict. Non-author native review approved the exact fix and its test-only follow-up.
Design authority: the accepted R5+A1+A2 design in
[the P28 spec](../superpowers/specs/2026-09-30-p28-linux-multi-backend-codex-session-control-plane-design.md). Accepted by
the owner under D29 on 2026-10-05 at `b248125`. Evidence so far is design level on a reduced fixture; this work order is where it
meets the real schema.

| Task | Objective | Write surface | Acceptance | State |
| --- | --- | --- | --- | --- |
| T1 | Schema 17 migration from the verbatim SQL, hash pinned, applied explicitly in tests; real-schema tests of the A2 hold, login fence, legacy backfill and preflight rollback | `internal/store/schema17/*.sql` (orchestrator-extracted), `migration17*.go` | `go test ./...` green with 17 not registered; Antigravity APPROVE | DONE `7fc7f21`, `4e61378` |
| T2 | (original) revision bumps plus registration in one step | - | - | DISCARDED, re-scoped (see finding below); patch kept in `_inputs/wp01b-t2/discarded-t2.patch` |
| T3a | Binding issuance API, additive and schema-17 only: tuple read, open issuance with CAS, record UPID, settle S0 or S1 in one transaction, atomic handoff, settled-tail marker | `internal/store/session_issuance*.go` | the ten `TestIssuance_*` cases plus independent regression probes; whole repo stays green | REVIEW: round-5 fixes retained in f2d37b9, full-range/supplement review and six-job CI recorded; final T8 owner acceptance remains |
| T3b | The same for replacement rows (phase issuances, keyed by binding and target generation) | replacement issuance files | cases R5-3 item 7 and A1-C1 on the store API | IMPLEMENTED through final-settlement advance `b8b0b41`; prior review findings fixed, final T8 acceptance pending |
| T4a | Decision tuple, pure Session projection and deterministic event IDs (additive, schema-17 only) | `internal/store/session_lifecycle_{tuple,projection,events}*.go` | applicable L1/L2-c/L6 cases; no epoch/binding/replacement writes | REVIEW: `e7acbcd` fixes event recurrence, quarantine projection and binding ownership; matrix expansions verified and exact-SHA APPROVE; final T8 acceptance remains |
| T4b | Epoch transitions E1-E6 and E3s/E5r, revision CAS, projection/events in the same transaction | new `internal/store/session_lifecycle_epochs*.go`, `internal/sessionadmission`, necessary tuple/projection helpers | L1-L6 epoch cases; second pass writes nothing; guards match accepted spec | REVIEW: slices 1-5 plus original review corrections and genuine Stop authority at f2d37b9; full-range and exact supplements APPROVE; CI 37715937553 all six jobs green; final owner acceptance remains |
| T5 | CUTOVER in one change: existing store writers bump `revision`, the Manager sends each mutating PVE request once with its issuance written first and settles through S0 or S1, no time-based or status-only recovery, Stop and replacement paths require S; register migration 17; fix fixtures that violate schema-17 invariants | `internal/store`, `internal/sessionruntime` | every package green with 17 registered; negative controls for late delivery; replacement-row and create paths covered | REVIEW: selected 919052c cutover included in f2d37b9, review/CI recorded; 8739a30 + 247af73 parallel implementation SUPERSEDED for integration, not merged |
| T6 | Login fence write path, instance lock, admission registry shared by Manager, thread service and account service | `internal/sessionruntime`, `internal/sessionthread`, `internal/sessionaccount` | A2 C8 rows R5-A2-d..f; WP00B fixture shows `opens` stays 1 after a failed cleanup | PARTIAL: lock/admission/login-fence and private Stop authority at f2d37b9 reviewed, Linux/race green; R5-A2-f real trusted identity matrix remains open, production identity gate closed |
| T7 | Allocator skips held VMIDs; WP-01E inventory query of held VMIDs; Linux run on hosted CI | `internal/store`, `internal/sessionruntime` | A2 C6 list | REVIEW: implemented with exact held-VMID prefilters at 813d108, included in f2d37b9; negative controls, Linux tests and hosted race passed |
| T8 | Non-author review of the exact SHA of T3-T7 and owner acceptance, then WP-01C | - | verdict recorded | PARTIAL: full-range Standards/Spec and exact supplements APPROVE through a607675, exact rollup six-job CI green; real identity matrix and owner acceptance remain; WP-01C gated |

Finding that re-scoped T2 (2026-10-05, T2 attempt): registering migration 17 makes the existing store unusable in three ways that
cannot be separated. (1) The `revision` column exists only after the migration, so bumping it and registering are one step.
(2) A binding cannot leave `create` without a settled `config` ledger row, and a replacement phase cannot advance without a
settled request; the existing store API has no issuance or settlement. (3) Tests that build historical-schema databases call
current store APIs that now write `revision`. So the issuance and lifecycle APIs are built first as additive code on a
schema-17 database (T3a-T4), and one cutover (T5) switches the writers, the Manager and the registration together.

Rules for every task: failing test first where behaviour is added; no edits to the schema-17 SQL (a literal that fails on the
real schema is reported, not patched by the worker); fixture changes are justified in the task result; `scripts/check-public-hygiene.sh`
and `scripts/check-commit-identity.sh` before every commit and push; no credentials or private values anywhere.

Fresh evidence (2026-10-06): Windows Go 1.27.0 build/vet/full tests pass at
`c7f2c20df8d0368695964053160ed9ee9cc8c89c`; independent Review4 old-code
negative control confirms the earlier regression tests. [PR #9](https://github.com/WilliamLi0623/codex-homelab/pull/9)
triggered [CI run 37457965844](https://github.com/WilliamLi0623/codex-homelab/actions/runs/37457965844):
all jobs, including Linux race, passed on synthetic merge `fd323ec`. Round 5 still
requests changes on the exact branch head; CI passing does not close the negative
probe findings. PR merge and eventual T8 owner acceptance remain owner gates.

Round-5 correction `e7acbcd792d3a04f1d71164d5a76e48f52c2f11e` is signed and
normally pushed to PR #9. Independent Windows build/vet/full tests and focused
final regressions pass; eight defect-specific regression groups fail on old
production files through Go overlay, while legal lifecycle controls pass on both.
Schema SQL remains unchanged and 17 unregistered. Non-author review APPROVE;
test-only follow-up `bcb7538` adds both-table config replay coverage and static
Pascal APPROVE.

T4b slice 1 `79d1113` (E1/E2/E3/E3s) has Gemini exact-SHA APPROVE.
CI race timeout fix cherry-picked and main merged at `e7aed48`.
[CI run 37473684047](https://github.com/WilliamLi0623/codex-homelab/actions/runs/37473684047)
passed all 4 jobs.

T4b slice 2 `d3edc28` (E4 observation/reconciliation, observation events, stray handling)
implemented with meaningful runtime RED and GREEN evidence recorded. Exact-SHA APPROVE
at `d3edc28` with independent tests, diff, hygiene, and identity checks.
[CI run 37602553161](https://github.com/WilliamLi0623/codex-homelab/actions/runs/37602553161)
at HEAD `d3edc28` passed all 4 jobs (Go build/vet/test 1m43s, UI 13s, hygiene 1m4s, race detector 15m48s).

T4b slice 3 `12f97f8` (E5r definite JSON-RPC error outcome) implemented with runtime RED and
GREEN evidence recorded. Exact-SHA APPROVE at `12f97f8` with independent tests, diff, hygiene
and identity checks. PR #9 [CI run 37605767529](https://github.com/WilliamLi0623/codex-homelab/actions/runs/37605767529)
at HEAD `12f97f8` passed all 4 jobs (Go build/vet/test 1m38s, UI 13s, hygiene 1m0s, race detector 16m10s).
Board PR #10 [CI run 37604526980](https://github.com/WilliamLi0623/codex-homelab/actions/runs/37604526980)
passed all 4 jobs.

T4b slice 4 `9a73fef` (E5 fenced zero-thread observation reconciliation) implemented with
runtime RED and GREEN evidence recorded. Dependency-leaf package `internal/sessionadmission`
defines unforgeable `SenderRevocationProof` capability token. Exact-SHA APPROVE at `9a73fef`
with independent tests, diff, hygiene and identity checks. PR #9 [CI run 37608557486](https://github.com/WilliamLi0623/codex-homelab/actions/runs/37608557486)
at HEAD `9a73fef` passed all 4 jobs (Go build/vet/test 1m43s, UI 12s, hygiene 1m1s, race detector 16m54s).

T4b slice 5 `e884926` (E6 terminal binding failure reconciliation and startup conversion)
implemented with durable runtime RED and GREEN evidence recorded. E6 evaluates terminal binding
(`FAILED` or `DELETED`), sets `ended_at`, increments revision, preserves `provider_thread_id` and pin,
emits `epoch.state_changed`, and atomically projects Session to `ERROR` or `DELETED` with
`session.state_projected` in the same transaction. Compatible with `se_login_fence_pins` and sticky quarantine.
Startup conversion delegates to E3 on restart with idempotent scan across all tip epochs.
Exact-SHA APPROVE at `e884926` with independent tests, diff, hygiene and identity checks.
PR #9 [CI run 37611087226](https://github.com/WilliamLi0623/codex-homelab/actions/runs/37611087226)
passed all 4 jobs (Go build/vet/test 1m48s, UI 17s, hygiene 1m1s, race detector 17m39s).
All T4b slices are complete.

Historical parallel T5 checkpoint (superseded by the 2026-10-08 reconciliation):
Task T5 (Coherent Cutover) implemented at `8739a30` and remediated at `247af73`.
Registers migration 17, enforces revision discipline CAS across store writers,
wires mutation issuance boundaries for all Manager mutating calls (create, stop, resume,
replace, delete), records UPID via context callbacks before task polling, settles S0/S1
into `session_op_settlements`, enforces settlement evidence S on stop-of-stuck-start,
eliminates status-only reconcile fallthrough, rejects HTTP redirects on mutation transport,
and keeps schema 17 verbatim SQL 100% untouched. Initial review on `8739a30` requested
changes (P1 stop/resume/delete issuance, P2 stuck-start evidence S, P2 test gaps);
remediation `247af73` resolved all findings with full test suite (30 packages) passing.
Exact-SHA focused T5 APPROVE at `247af73`. Its later CI 37716166010 failed the
Store 25-minute race-test timeout. This is not whole-WP acceptance. The current
selected line already includes T6/T7 implementation; do not restart T6 here.

