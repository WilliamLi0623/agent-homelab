# Session Handoff (overwrite every session)

## Timestamp
2026-10-04 (Asia/Taipei afternoon)

## Session purpose
P28 Task 4 live acceptance → S1a lifecycle fencing → S3 groundwork (guest Codex login). Ended per SESSION_POLICY (context far beyond Red).

## State at end
- Branch `claude/p28-task4-live-acceptance`, HEAD `a04d2f6` + this governance commit. Canonical project state: `codex-homelab-chatgpt/docs/agents/PROJECT_STATE.md` (owned by Sol; not duplicated here).
- Runtime: LXC210 runs `59a236e` (SHA256 `ca4a32b7…fb19`). g9 = Session `p28-accept-1`, VMID 4002, READY. 4003 deleted (approved). Claude holds leases lxc210/session-pool.
- Task 4 live lifecycle accepted: fresh create, replace, stop/resume, reconcile, discard-delete.
- Review pending: mailbox msg `d6d5858f…` task `p28-s1a-lifecycle-fencing-v2-20261004` (base a02541b, commit 59a236e). Orchestrator daemon NOT running. Msg `c78c6449…` has a mistyped SHA and will be rejected at dispatch — leave it.
- Ledger (ignored, Claude-owned): `.superpowers/sdd/2026-09-30-p28-linux-multi-backend-codex-session-control-plane/progress.md`.

## Tests
PASS (Windows): store, codexsession, sessionruntime, api, cmd/controller. Linux gate PASS for 59a236e. NOT RUN on Linux: `a04d2f6` (resolver test skips on Windows).

## Uncommitted work in progress
`internal/sessionaccount/service_test.go` (untracked, does not compile yet): tests for a guest device-code login service.

## Exact next action (atomic task S3-A: guest login service)
1. Implement `internal/sessionaccount/service.go` to satisfy that test: `NewService(bindings, resolver, opener, timeout)`, `StartLogin` (binding READY via resolver; open the App Server under its **own** `context.WithTimeout(context.Background(), timeout)`, never the request ctx; one pending login per epoch → `ErrLoginInProgress`; return LoginID/VerificationURL/UserCode/ExpiresAt; background wait with `WaitDeviceCodeLogin`; on expiry `CancelDeviceCodeLogin`; always Close), `LoginStatus` (PENDING/SUCCEEDED/FAILED/EXPIRED, `ErrLoginNotFound`), `ReadAccount` (fresh process, type/plan only, never email). Real opener = `codexsession.StartSSHAppServerProcess` adapter.
2. Operator routes in `internal/api/session_runtime_operator.go`: POST `.../{session}/{epoch}/account/login`, GET `.../account/login/{login_id}`, GET `.../account`; wire in `cmd/controller`. Never log the user code.
3. Validate, commit, deploy via the Linux gate, then ask the human to complete the device login on g9 (S3). Publish REVIEW_REQUEST via `agent_bridge.py enqueue` using SHAs from `git rev-parse` only.

## Open questions for review (do not decide alone)
Epoch STARTING→ACTIVE has no transition; thread start options (cwd `/workspace`, sandbox/approval policy, model pin) for S4.

## Suggested first reads
1. `.claude/HANDOFF.md` (this) 2. `internal/sessionaccount/service_test.go` 3. `internal/codexsession/appserver.go` (login methods)

## Do not re-read
P27 history, Oct 3 handover, bootstrap stage internals, termproxy console code.
