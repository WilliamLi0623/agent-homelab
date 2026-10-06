# WP-01B work order (store transitions), 2026-10-05

Owner: orchestrator. Writer: one worker per task, one task at a time, branch `agent/wp01b-store-20261005`
(worktree `.claude/worktrees/wp01b-store-20261005`). Current continuation: codex-b orchestrates and independently runs
build, vet, gofmt and tests, commits and feeds failures back; one Gemini worker through Antigravity writes the bounded surface.
Muse and Gemini review in separate detached exact-SHA checkouts, with a 900-second Muse inactivity watchdog.
Design authority: the accepted R5+A1+A2 design in
[the P28 spec](../superpowers/specs/2026-09-30-p28-linux-multi-backend-codex-session-control-plane-design.md). Accepted by
the owner under D29 on 2026-10-05 at `b248125`. Evidence so far is design level on a reduced fixture; this work order is where it
meets the real schema.

| Task | Objective | Write surface | Acceptance | State |
| --- | --- | --- | --- | --- |
| T1 | Schema 17 migration from the verbatim SQL, hash pinned, applied explicitly in tests; real-schema tests of the A2 hold, login fence, legacy backfill and preflight rollback | `internal/store/schema17/*.sql` (orchestrator-extracted), `migration17*.go` | `go test ./...` green with 17 not registered; Antigravity APPROVE | DONE `7fc7f21`, `4e61378` |
| T2 | (original) revision bumps plus registration in one step | - | - | DISCARDED, re-scoped (see finding below); patch kept in `_inputs/wp01b-t2/discarded-t2.patch` |
| T3a | Binding issuance API, additive and schema-17 only: tuple read, open issuance with CAS, record UPID, settle S0 or S1 in one transaction, atomic handoff, settled-tail marker | `internal/store/session_issuance*.go` | the ten `TestIssuance_*` cases plus independent regression probes; whole repo stays green | REVIEW: round-4 fix `c7f2c20`; round 5 finds two P1 chain-admission gaps, bounded fix dispatched |
| T3b | The same for replacement rows (phase issuances, keyed by binding and target generation) | replacement issuance files | cases R5-3 item 7 and A1-C1 on the store API | IMPLEMENTED through final-settlement advance `b8b0b41`; prior review findings fixed, final T8 acceptance pending |
| T4a | Decision tuple, pure Session projection and deterministic event IDs (additive, schema-17 only) | `internal/store/session_lifecycle_{tuple,projection,events}*.go` | applicable L1/L2-c/L6 cases; no epoch/binding/replacement writes | REVIEW: `8c5d627`, reviewed at `c7f2c20`; invariant-event recurrence gap and matrix expansions included in fix task |
| T4b | Epoch transitions E1-E6 and E3s/E5r, revision CAS, projection/events in the same transaction | new `internal/store/session_lifecycle_epochs*.go` | L1-L6 epoch cases; second pass writes nothing; guards match accepted spec | BLOCKED on round-5 fix verification/re-review; next implementation task |
| T5 | CUTOVER in one change: existing store writers bump `revision`, the Manager sends each mutating PVE request once with its issuance written first and settles through S0 or S1, no time-based or status-only recovery, Stop and replacement paths require S; register migration 17; fix fixtures that violate schema-17 invariants | `internal/store`, `internal/sessionruntime` | every package green with 17 registered; negative controls for late delivery; replacement-row and create paths covered | after T4 |
| T6 | Login fence write path, instance lock, admission registry shared by Manager, thread service and account service | `internal/sessionruntime`, `internal/sessionthread`, `internal/sessionaccount` | A2 C8 rows R5-A2-d..f; WP00B fixture shows `opens` stays 1 after a failed cleanup | after T5 |
| T7 | Allocator skips held VMIDs; WP-01E inventory query of held VMIDs; Linux run on hosted CI | `internal/store`, `internal/sessionruntime` | A2 C6 list | after T5 |
| T8 | Non-author review of the exact SHA of T3-T7 and owner acceptance, then WP-01C | - | verdict recorded | after T7 |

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
