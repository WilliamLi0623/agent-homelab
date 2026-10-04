# Session Handoff (overwrite every session)

## Timestamp
2026-10-04 (Asia/Taipei afternoon)

## Session purpose
S3-A guest login service + operator routes (commit 399ae9a). Deploy blocked on permission.

## State at end
- Branch `claude/p28-task4-live-acceptance`. S3-A implemented in commit `399ae9a` (base `9567ad1`). Canonical project state: `codex-homelab-chatgpt/docs/agents/PROJECT_STATE.md`.
- Runtime UNCHANGED: LXC210 still runs `59a236e`; g9 = `p28-accept-1`, VMID 4002, READY. Claude holds leases lxc210/session-pool.
- S3-A deploy and REVIEW_REQUEST were NOT done: the Claude Code auto-mode classifier denied the production deploy (and the follow-up mailbox lookup). Needs explicit human permission.
- Linux build of `399ae9a` sits in this session's scratchpad `deploy-399ae9a/` (controller SHA256 `92c41514…a456`; test binaries for sessionruntime/codexsession/sessionaccount; bundle.tgz in 37 × 1 MiB chunks). Rebuild if the scratchpad is gone.
- Earlier review still pending: mailbox msg `d6d5858f…` (base a02541b, commit 59a236e). Msg `c78c6449…` has a mistyped SHA — leave it.

## Tests (399ae9a)
PASS (Windows): `go test ./... -count=1`, `go vet ./...`, `go build ./cmd/...`, `git diff --check`. NOT RUN on Linux yet.

## What S3-A added
- `internal/sessionaccount/service.go`: device-code login on a READY epoch's guest App Server, detached process ctx (cancelled only after Close), wait ctx = timeout, one pending login per epoch, expiry → cancel + close, ReadAccount refused while pending. In-memory only (Controller restart forgets logins).
- `internal/api/session_account_operator.go`: POST `.../{session}/{epoch}/account/login` (201, no-store), GET `.../account/login/{login}`, GET `.../account`; shares operator token; raw guest errors logged, never returned.
- `cmd/controller/main.go`: wired when SessionBootstrap is configured; 15 min login timeout.

## Exact next action
1. With human permission: Linux gate + deploy `399ae9a` to LXC210 (chunked SHA-verified upload like the 59a236e deploy; gate sessionruntime/codexsession/sessionaccount Linux tests; verify installed SHA256).
2. POST `.../p28-accept-1/p28-accept-1-e1/account/login`; hand the verification URL + user code to the human ONLY (never log/commit them); poll status; then GET `.../account` (expect type/plan).
3. Publish REVIEW_REQUEST (base `9567ad1`, commit `399ae9a`) via `agent_bridge.py enqueue`, SHAs from `git rev-parse`.
4. Known gap: GET `.../account` before any login likely returns 502 (`account/read` with null account fails as "incomplete metadata"); decide if "not logged in" should be a distinct result.

## Open questions for review (do not decide alone)
Epoch STARTING→ACTIVE has no transition; thread start options (cwd `/workspace`, sandbox/approval policy, model pin) for S4.

## Suggested first reads
1. `.claude/HANDOFF.md` (this) 2. `internal/sessionaccount/service_test.go` 3. `internal/codexsession/appserver.go` (login methods)

## Do not re-read
P27 history, Oct 3 handover, bootstrap stage internals, termproxy console code.
