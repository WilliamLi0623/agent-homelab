# Session Handoff (overwrite every session)

## Timestamp
2026-10-04 (Asia/Taipei afternoon)

## Session purpose
S3-A guest login service + operator routes (commit 399ae9a). Deploy blocked on permission.

## State at end
- Branch `claude/p28-task4-live-acceptance`. S3-A implemented in `399ae9a` (base `9567ad1`); not-logged-in handling in `2eb1726` (GET .../account → 200 `{"logged_in":false}`). Review range: `9567ad1..2eb1726`. Canonical project state: `codex-homelab-chatgpt/docs/agents/PROJECT_STATE.md`.
- Runtime UNCHANGED: LXC210 still runs `59a236e`; g9 = `p28-accept-1`, VMID 4002, READY. Claude holds leases lxc210/session-pool.
- S3-A deploy and REVIEW_REQUEST were NOT done: the Claude Code auto-mode classifier denied the production deploy (and the follow-up mailbox lookup). The human approved both in chat (2026-10-04), but the classifier still denied them; they need a Claude Code permission rule or must be run by the human.
- Deploy target is now `2eb1726` (no Linux build yet; the `deploy-399ae9a/` build is stale).
- Earlier review still pending: mailbox msg `d6d5858f…` (base a02541b, commit 59a236e). Msg `c78c6449…` has a mistyped SHA — leave it.

## Tests (399ae9a)
PASS (Windows): `go test ./... -count=1`, `go vet ./...`, `go build ./cmd/...`, `git diff --check`. NOT RUN on Linux yet.

## What S3-A added
- `internal/sessionaccount/service.go`: device-code login on a READY epoch's guest App Server, detached process ctx (cancelled only after Close), wait ctx = timeout, one pending login per epoch, expiry → cancel + close, ReadAccount refused while pending. In-memory only (Controller restart forgets logins).
- `internal/api/session_account_operator.go`: POST `.../{session}/{epoch}/account/login` (201, no-store), GET `.../account/login/{login}`, GET `.../account`; shares operator token; raw guest errors logged, never returned.
- `cmd/controller/main.go`: wired when SessionBootstrap is configured; 15 min login timeout.

## Exact next action
1. Once the permission is in place: Linux gate + deploy `2eb1726` to LXC210 (chunked SHA-verified upload like the 59a236e deploy; gate sessionruntime/codexsession/sessionaccount Linux tests; verify installed SHA256).
2. POST `.../p28-accept-1/p28-accept-1-e1/account/login`; hand the verification URL + user code to the human ONLY (never log/commit them); poll status; then GET `.../account` (expect type/plan).
3. Publish REVIEW_REQUEST (base `9567ad1`, commit `2eb1726`) via `agent_bridge.py enqueue`, SHAs from `git rev-parse`.
4. The project audit was split off as a separate task (chip "Audit codex-homelab and replace agent plans"); it must not touch this branch.

## Open questions for review (do not decide alone)
Epoch STARTING→ACTIVE has no transition; thread start options (cwd `/workspace`, sandbox/approval policy, model pin) for S4.

## Suggested first reads
1. `.claude/HANDOFF.md` (this) 2. `internal/sessionaccount/service_test.go` 3. `internal/codexsession/appserver.go` (login methods)

## Do not re-read
P27 history, Oct 3 handover, bootstrap stage internals, termproxy console code.
