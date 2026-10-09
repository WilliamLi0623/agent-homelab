# WP-ARCH-SIMPLIFY-01 S0 audit — codexctl capability, callers, recovery contract

Date: 2026-10-09. Writer surface:
`/srv/codex-homelab/.worktrees/muse-codexctl-prep-20261009`,
branch `agent/codexctl-recovery-prep-20261009`, frozen base `9f97439`
(`fix(sessionruntime): persist attach receipt before continuation readbacks`).
This record is execution evidence for S0–S2, not a status board; the
orchestrator-owned board remains the single source of truth. S3 deletion is
separately gated and NOT authorized by this record.

## 1. CLI capability matrix (exact source: `cmd/codexctl/main.go`)

The CLI is a pure HTTP client (default endpoint `http://127.0.0.1:8080`, no
auth headers). No other package imports it.

| CLI command | HTTP call | Replacement path (kept) |
| --- | --- | --- |
| `doctor` | `GET /v1/health` | REST `GET /v1/health`; monitoring |
| `status` | `GET /v1/status` | REST `GET /v1/status`, `GET /v1/ready`; monitoring/UI |
| `run --repository --objective --idempotency-key [--base-ref --profile]` | `POST /v1/tasks` | MCP `submit_task` (+`start_attempt`+`dispatch_task`), REST, UI |
| `list` | `GET /v1/tasks` | MCP `list_tasks`, REST, UI |
| `show TASK` | `GET /v1/tasks/{id}` | MCP `get_task`, REST, UI |
| `send TASK --body` (append message) | `POST /v1/tasks/{id}/messages` | MCP `send_message`, REST; continuation stays `continue_task`/`/turns` |
| `cancel TASK` | `POST /v1/tasks/{id}/cancel` | MCP `cancel_task`, REST, UI |
| `retry TASK` | `POST /v1/tasks/{id}/retry` | MCP `retry_task`, REST, UI (UNKNOWN still blocks retry) |
| `reconcile TASK ATTEMPT --outcome` | `POST /v1/tasks/{id}/attempts/{attemptID}/reconcile {"outcome"}` | Protected REST (S1) + operator curl manual |
| `reconcile-release TASK ATTEMPT --vmid --generation --kube-node --proof` | `POST .../release/reconcile` (vmid 3000–3899 enforced client-side) | Protected REST (S1) + operator curl manual |
| `logs TASK` | `GET /v1/tasks/{id}/events` | MCP `get_task_events`, REST events/SSE, UI timeline |
| `nodes/capacity/providers` | none (client-side stub error) | Scope decision only; stubs prove no Controller capability |

## 2. Source caller inventory (exact)

- `git ls-files cmd/codexctl` → exactly `main.go`, `main_test.go`. Deletion
  set unchanged; S3 still gated.
- Repo-wide `codexctl` references in source/config: only
  `deploy/bootstrap/v3/Invoke-V3Migration.ps1:13` (P4 scope label text —
  revise the label at retirement, not past execution receipts).
- No Go imports, no scripts/CI/deploy packaging references, no UI callers.
- NOT inventoried (explicitly unverified): live Controller listeners,
  production firewall/proxy/service units, distributed binaries, external
  consumer repos, cron/systemd callers outside this source tree. Source
  absence is not proof of deployment absence.

## 3. Active vs historical document references

- Active (migrate in S2): `docs/architecture.md:16` (REST/MCP/codexctl/UI
  chain), `docs/operations.md` (CLI command examples incl. reconcile
  guidance).
- Historical (preserve verbatim, never rewrite): `docs/CURRENT_STATE.md`,
  `docs/superpowers/plans/2026-09-22-self-hosted-web-ui.md`,
  `docs/migration/p13-readiness-2026-09-20.md`,
  `docs/migration/p29-release-ci-2026-09-23.md`,
  `docs/migration/v3-acceptance-2026-10-05.md`,
  `docs/migration/p17-kueue-2026-09-21.md` (past evidence stays factual).

## 4. Recovery surface as found (S1 baseline)

- Routes registered directly, no auth wrapper (`internal/api/server.go:243–244`):
  `POST /v1/tasks/{id}/attempts/{attemptID}/reconcile` → `reconcileAttempt`
  (`server.go:411`, outcome must be terminal per `:943–949`, store
  `ReconcileUnknownAttempt` requires UNKNOWN, CAS via `attempt.ReconcileTo`
  `internal/domain/attempt.go:51`, writes `attempt.reconciled` event in-tx);
  `POST .../release/reconcile` → `reconcileRelease` (`server.go`): releaser-nil
  → 503, VMID/generation/kube-node/proof validated, durable claim + UNKNOWN
  progress checked before the reconciler call. The reconciler records a
  step-bound observation with audit: `effect_observed` on an effect step
  completes it without replay; verification steps (`VERIFY_*`) reopen for a
  trusted re-check and are never completed by assertion; `effect_absent`
  on a `VERIFY_*` step reopens it as PENDING, while `effect_absent` on a
  mutation step (CORDON, DRAIN, REMOVE_NODE, STOP, DESTROY) and anything
  ambiguous keep UNKNOWN; NONE and DONE are never settleable. Every observation binds the exact
  step, the progress `updated_at` occurrence marker, and a single-use
  `nonce` consumed transactionally from `release_recovery_confirmations`
  (migration 19); stale steps/markers and reused nonces are refused.
- The protected `GET .../recovery` observation route serves attempt state
  with its exact settlement audit plus the live progress row (with its own
  VMID/generation/node tuple) and the durable `release.reconciled` receipt,
  so receipts survive progression, claim removal, and restart. Only precise
  not-found sentinels read as absence; malformed rows and read failures
  return sanitized errors without writes or detail leaks.
- Reusable auth primitive: `operatorOnly` + `authorizedRoutingStateRequest`
  bearer check (`session_runtime_operator.go:103`, `server.go:329`), 32-char
  minimum (`session_runtime_operator.go:26`). The Session operator token
  itself is NOT reused for task recovery; S1 introduces a distinct
  task-recovery operator token/scope with the same mechanism.
- Normal MCP (10 tools, `internal/mcp/server.go:154–175`) and BFF allowlist
  (`cmd/task-ui-bff/main.go:134`) expose NO recovery tools/paths and stay
  unchanged. No second controller, no admin MCP, no replacement CLI.
- Audit gap: `attempt.reconciled` payload carries only outcome
  (`internal/store/attempts.go:40`); S1 records operator, confirmation and
  evidence reference in the same store transaction.

## 5. Minimal protected recovery contract (S1 implements this)

1. Recovery routes require a dedicated task-recovery operator bearer token,
   distinct from Session-operator and routing-state tokens. Unconfigured →
   fail closed (503); absent/invalid/wrong-scope → 401. Normal MCP/BFF
   service identities gain nothing.
2. Task, attempt, release-claim and P28 Session/epoch targets stay distinct;
   same-named reconciles never mix. Normal REST semantics unchanged.
3. Caller first reads durable identity/state through the protected
   `GET .../recovery` observation route, then sends explicit
   `confirmation` plus `evidence_ref` with the exact expected target; blank
   or mismatched confirmation/evidence is 400. Attempt requests echo the
   observed task/attempt/outcome triple; release requests bind the observed
   step, the effect resolution, and a fresh nonce. Arbitrary caller strings
   are not authentication and not PVE proof.
4. Settlement + attributable audit (operator, target, expected
   state/identity, outcome, confirmation, evidence_ref, time; secrets
   redacted) persist in the store's existing atomic transaction: attempt
   settlement writes the `attempt.reconciled` event in-tx; release
   settlement writes progress and the `release.reconciled` event in-tx.
   Existing UNKNOWN/terminal CAS rules unchanged: conflicts, repeats, stale
   identity, consumed nonces, stale occurrence markers, timeouts and
   restarts never replay external mutations or unlock UNKNOWN. Recovery
   confirms observed facts; a genuinely stuck UNKNOWN whose effect cannot
   be verified present stays UNKNOWN for owner escalation.

## 7. Additive persistence justification (migration 19) and rollback boundary

The consumed-confirmation ledger (`release_recovery_confirmations`) is the
minimum additive persistence for single-use confirmations, adopted under the
assignment's persistence clause. Alternatives weighed: reusing `updated_at`
alone (collapses under same-instant writes and cannot distinguish a replayed
request from a fresh one), and no ledger (identical replays accepted). The
table is write-once (nonce PRIMARY KEY, no UPDATE/DELETE path) and touches
no existing table, column, trigger, or migration statement — including
pinned schema-17 and frozen migration-18 bytes.

Rollback boundary: downgrading the binary leaves the table inert; all
pre-19 paths keep working, including the legacy proof-only
`ReconcileReleaseProgress` (covered by a compatibility test on a v19
database). The table never gates normal task/attempt/release reads. A
failed v19 application rolls back with the migration transaction and keeps
schema version 18 with prior objects intact (covered by a conflicting-table
test). No data migration, backfill, or deletion is involved.
5. Tokens live in private config only; curl samples use placeholders and
   private header-file references, never real values.

## 6. Executable negative-test matrix (S1 must cover)

Unconfigured/absent/invalid/wrong-scope credentials fail closed with DB,
events and releaser unchanged; malformed/missing confirmation or evidence
ref rejected; echo/target/resolution/nonce mismatches rejected; wrong/stale
target identity rejected; consumed nonces rejected across restart;
duplicate/conflicting settlement has no second effect; UNKNOWN still blocks
ordinary retry; release wrong VMID/generation/kube-node, missing proof,
non-UNKNOWN progress, or ambiguous effect refused; authorized confirmed
settlement persists with HTTP audit readback; timeout/restart never reports
false success and never replays.
All with isolated fake/fixture HTTP/DB; no production services.
