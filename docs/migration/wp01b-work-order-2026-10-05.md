# WP-01B work order (store transitions), 2026-10-05

Owner: orchestrator. Writer: one worker per task, one task at a time, branch `agent/wp01b-store-20261005`
(worktree `.claude/worktrees/wp01b-store-20261005`). Workers per board D14 (GLM 5.3 if usable, otherwise Gemini through
Antigravity, edit-only); the orchestrator runs build, vet, gofmt, tests and commits and feeds failures back. Reviewers: Muse and
Antigravity until codex-b returns (Sol 6.1 at medium). Design authority: the accepted R5+A1+A2 design in
[the P28 spec](../superpowers/specs/2026-09-30-p28-linux-multi-backend-codex-session-control-plane-design.md). Accepted by
the owner under D29 on 2026-10-05 at `b248125`. Evidence so far is design level on a reduced fixture; this work order is where it
meets the real schema.

| Task | Objective | Write surface | Acceptance | State |
| --- | --- | --- | --- | --- |
| T1 | Schema 17 migration from the verbatim SQL, hash pinned, applied explicitly in tests; real-schema tests of the A2 hold, login fence, legacy backfill and preflight rollback | `internal/store/schema17/*.sql` (orchestrator-extracted), `migration17*.go` | `go test ./...` green with 17 not registered; Antigravity APPROVE | DONE `7fc7f21`, `4e61378` |
| T2 | (original) revision bumps plus registration in one step | - | - | DISCARDED, re-scoped (see finding below); patch kept in `_inputs/wp01b-t2/discarded-t2.patch` |
| T3a | Binding issuance API, additive and schema-17 only: tuple read, open issuance with CAS, record UPID, settle S0 or S1 in one transaction, atomic handoff, settled-tail marker | `internal/store/session_issuance*.go` (new files only) | the ten `TestIssuance_*` cases in the task file; whole repo stays green | DISPATCHED |
| T3b | The same for replacement rows (phase issuances, keyed by binding and target generation) | new files | cases R5-3 item 7 and A1-C1 on the store API | after T3a |
| T4 | Epoch transitions E1-E6, the Session projection as a pure function of the decision tuple, deterministic event ids, CAS on revision (additive, schema-17 only) | `internal/store/session_lifecycle*.go` (new) | L1-L6 at store level; a second pass writes nothing | after T3b |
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
