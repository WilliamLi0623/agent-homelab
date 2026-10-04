# Session Handoff (overwrite every session)

## Timestamp
2026-10-04 (Asia/Taipei afternoon)

## Session purpose
S3-A guest login: implemented, deployed (2eb1726), live device login on g9 passed, review requested.

## State at end
- Branch `claude/p28-task4-live-acceptance`. S3 code: `a04d2f6` (groundwork), `399ae9a` (S3-A service + routes), `2eb1726` (not-logged-in → 200 `{"logged_in":false}`).
- Runtime: LXC210 runs `2eb1726` (SHA256 `3e7ce51e…7dca`; previous binary kept as `codex-controller-v3.pre-2eb1726`). Linux gate PASS (sessionruntime 4 skips, codexsession 1 skip, sessionaccount).
- **S3 live gate PASSED:** g9 (`p28-accept-1`, VMID 4002, READY) guest Codex is logged in by device code (login `a660cd9d…` SUCCEEDED); GET account → chatgpt/plus. Credentials live only in the guest CODEX_HOME.
- REVIEW_REQUEST sent: mailbox msg `d2344f85…`, task `p28-s3-guest-login-20261004`, base `59a236e`, commit `2eb1726`. Earlier pending review `d6d5858f…` (59a236e). Msg `c78c6449…` has a mistyped SHA — leave it.
- Project audit/replan runs as a separate session (task_93ebad29) on its own branch; do not duplicate it.

## Exact next action
S4 (guest thread start/resume on g9) — first settle the open questions below with the reviewer; then act on review findings for `2eb1726`.

## Open questions for review (do not decide alone)
Epoch STARTING→ACTIVE has no transition; thread start options (cwd `/workspace`, sandbox/approval policy, model pin) for S4.

## Suggested first reads
1. `.claude/HANDOFF.md` (this) 2. `internal/sessionaccount/service_test.go` 3. `internal/codexsession/appserver.go` (login methods)

## Do not re-read
P27 history, Oct 3 handover, bootstrap stage internals, termproxy console code.
