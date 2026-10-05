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
| T2 | Revision discipline: every UPDATE of the four tables bumps `revision`; register migration 17; fix fixtures that violate schema-17 invariants | `internal/store/*.go` non-test writers, `sqlite.go` (registration), store tests | all 29 packages green with 17 registered; no behaviour change besides `revision` | DISPATCHED |
| T3 | Issuance API: write the issuance record with the first state write, record the UPID, settle S0 or S1 in one transaction (ledger row, clear, resolved state), atomic handoff for `create` and replacement phases, settled-tail marker | `internal/store/session_issuance*.go` (new), store tests | probe cases R5-1..3, A1-C1/C3 reproduced on the store API; unique consumption of a UPID; crash-boundary tests with a fake clock | after T2 |
| T4 | Epoch transitions E1-E6, the Session projection as a pure function of the decision tuple, deterministic event ids, CAS on revision | `internal/store/session_lifecycle*.go` (new), store tests | L1-L6 at store level; second pass writes nothing | after T3 |
| T5 | Manager integration: send each mutating PVE request once with its issuance written first, S0/S1 settlement, no time-based or status-only recovery, Stop and replacement paths require S | `internal/sessionruntime` | existing Manager tests adapted; new negative controls for late delivery | after T3 |
| T6 | Login fence write path, instance lock, admission registry shared by Manager, thread service and account service | `internal/sessionruntime`, `internal/sessionthread`, `internal/sessionaccount` | A2 C8 contract R5-A2-d..f; WP00B fixture shows `opens` stays 1 after a failed cleanup | after T4 |
| T7 | Allocator skips held VMIDs; WP-01E inventory query of held VMIDs; Linux run on hosted CI | `internal/store`, `internal/sessionruntime` | A2 C6 list | after T3 |
| T8 | Non-author review of the exact SHA of T2-T7 and owner acceptance, then WP-01C | - | verdict recorded | after T7 |

Rules for every task: failing test first where behaviour is added; no edits to the schema-17 SQL (a literal that fails on the
real schema is reported, not patched by the worker); fixture changes are justified in the task result; `scripts/check-public-hygiene.sh`
and `scripts/check-commit-identity.sh` before every commit and push; no credentials or private values anywhere.
