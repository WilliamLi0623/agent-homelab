# Codex Homelab agent protocol

This is the canonical repository instruction file for Claude Code, ChatGPT/Codex, and Antigravity. Tool-specific files must point here rather than copy these rules. Human task instructions and platform safety/permission requirements take precedence; surface material conflicts instead of silently choosing a different architecture.

## Roles and worktree ownership

- **Claude Code:** primary implementation agent for large features, refactors, difficult coding, and fixes requested by review.
- **ChatGPT/Codex:** independent senior reviewer for architecture, security, correctness, concurrency, compatibility, migrations, and test gaps; secondary developer for bounded independent fixes.
- **Antigravity:** integration/runtime/browser/E2E verification, service startup, logs/network/console diagnosis, and independent low-conflict implementation tasks.
- **Human:** architecture and priority authority, final merge authority.

Use one agent per mutable worktree and one task per branch. All worktrees share one Git repository, not one index or working directory. Before work, record the repo root, branch, HEAD, status, existing worktrees, task scope, and files owned. A dirty or active tree is not permission to adopt it. Do not move an active operation merely to parallelize.

Use separate Claude, ChatGPT, and Antigravity worktrees; reuse one only when it is available and owned by that role. Read-only reviewers target immutable commits, not another agent's changing files. Commits are the handoff boundary. See the initial layout and environment limitations in `docs/agents/tasks/2026-10-04-collaboration-setup.md`.

## Git and infrastructure safety

- Never directly modify `main`/`master` without explicit human instruction. Keep setup and product work on task branches.
- Never reset, clean, checkout over, revert, stash, delete, or silently discard another agent's uncommitted work. Preserve unrelated files, formatting, caches, artifacts, and configuration.
- Never amend or force-push another agent's published commits. Keep commits focused and reviewable; stage exact owned paths rather than all worktree changes.
- Do not merge your own substantial implementation without independent review unless the human explicitly instructs it. Human approval is the final merge boundary; a reviewer or verifier does not merge by default.
- Before destructive filesystem/Git/storage/VM/LXC/network operations, preview and identify exact targets and obtain immediate explicit human confirmation. Earlier general permission or an old plan does not substitute. Do not weaken ownership or protected-resource checks to bypass a failure.
- Git branch, worktree, ref, and index metadata remain shared resources: serialize operations affecting the same refs and never remove another role's worktree.
- Live infrastructure is shared even across separate worktrees. Only one designated runtime operator may deploy/restart/migrate a given service or manipulate a given guest at a time; agree exact scope and evidence before verification.

## Project authority and invariants

The active Linux Session plan is `docs/superpowers/plans/2026-09-30-p28-linux-multi-backend-codex-session-control-plane.md`; its design authority is `docs/superpowers/specs/2026-09-30-p28-linux-multi-backend-codex-session-control-plane-design.md`. Earlier V3/P27 documents contain historical evidence and do not override approved P28 decisions. Inspect current code/runtime before relying on a historical checkpoint.

- Controller owns capacity and execution; protocol adapters and UIs must not become second controllers or directly schedule Proxmox/K3s work.
- Preserve idempotency and durable task/attempt/Session-generation identity. `UNKNOWN` requires observation/reconciliation, never automatic replay of an ambiguous mutation or tool action.
- Preserve P25/P26 task isolation, task UI/MCP behavior, migration compatibility, and exact credential/provider boundaries. Never cross-resume a Codex thread under another identity/provider.
- Worker pool: 3000–3899; templates: 3900–3902; existing special LXC: 3990; persistent interactive Sessions: 4000–4999. Persistent Session runtimes are not disposable worker-cleanup targets. Preserve the separate VM101 recovery/special-executor boundary.
- Root/system disks use SSD `local`; durable workspace/data uses HDD `pool`. Dynamic guests use DHCP; static addresses belong only to approved fixed guests. Verify exact workspace ownership before replacement/deletion.
- No provider keys, login credentials, private SSH keys, or infrastructure tokens in Git, templates, images, SQLite, browser state, fixtures, prompts sent to reviewers, or default logs. Review sanitized data only; never expose hidden reasoning.
- Automatic quota failover/failback remains feature-gated until manual handoff, telemetry, isolation, and E2E gates pass. Unknown/stale/malformed quota is not an exhaustion signal.
- Source tests, CLI installation, transport initialization, or HTTP 200 alone do not prove authenticated tool-use, account isolation, restart/history recovery, or production readiness.

Read `docs/security.md`, `docs/architecture.md`, `docs/runbooks/session-runtime-operator.md`, and the relevant plan before touching those boundaries. Preserve useful existing conventions; avoid unrelated refactors or style rewrites.

## Validation commands

From the repository root, Go 1.22 or newer is required. UI dependencies use the checked-in `ui/package-lock.json` and Node/npm. There is no hosted CI workflow in this baseline; do not invent a CI result or a nonexistent lint script.

```sh
go test ./... -count=1
go vet ./...
go build ./cmd/...
git diff --check
npm --prefix ui ci --no-audit --no-fund
npm --prefix ui test -- --run
npm --prefix ui run build
```

For Go changes, run `gofmt` only on owned changed `.go` files; check its result. The UI build includes TypeScript checking. Run the subset appropriate to the change and report exact commands, environment, exit/results, skips, and failures. Never say a check passed if it was not executed.

Linux filesystem/SSH/console checks may skip on Windows. Run the actual Linux cases before claiming those gates; do not treat a Windows skip as proof. A Windows Go cache access-denied error can use a fresh task-specific `GOCACHE`; do not delete shared caches. Destructive/live E2E is opt-in, not a normal unit-test side effect.

## Task states and records

Use this conceptual state flow, represented by commits and concise per-task records, not a new scheduler:

```text
PLANNED → IMPLEMENTING → IMPLEMENTED → REVIEW
  → CHANGES_REQUESTED | REVIEW_APPROVED
  → VERIFICATION → VERIFIED | VERIFICATION_FAILED
  → READY_FOR_HUMAN_MERGE
```

After changes requested or verification failed, implement corrections and repeat independent review/verification on the new SHA. Do not advance state solely from a plan or intent.

Do not create a frequently edited global STATUS.md. If a durable record is useful, use a uniquely owned per-task file in `docs/agents/tasks/`, `docs/agents/reviews/`, or `docs/agents/verification/`; create only records actually needed. Git history remains primary. Existing ignored execution ledgers belong to their active owner and do not automatically propagate into other worktrees.

## Implementation handoff

Every implementation handoff names an exact base and immutable commit; a branch alone is insufficient for review.

```text
TASK:
ROLE:
BRANCH:
BASE:
COMMIT:
SUMMARY:
FILES_CHANGED:
TESTS_RUN:
TEST_RESULTS:
KNOWN_ISSUES:
REVIEW_REQUEST:
```

## Independent review

ChatGPT/Codex reviews substantial Claude commits independently. Review a specific SHA, branch resolved to a SHA, or explicit immutable diff range. Check correctness, concurrency, unsafe assumptions, security, API compatibility, errors, resource leaks, state handling, migrations/backward compatibility, and missing edge cases. Do not rewrite code merely for preferred style, and never use self-review as the only review of substantial work.

Severity: **P0** catastrophic/data loss/critical security; **P1** correctness/security blocker; **P2** important robustness/maintainability/test gap; **P3** optional improvement. Normally only P0/P1 block merge. A failed mandatory release gate or violated project invariant still blocks regardless of the finding's label. Distinguish blockers from optional changes.

For isolated fixes, request Claude to implement them or create a separate task branch/worktree and hand off its SHA for review/cherry-pick. Do not modify Claude's worktree.

```text
REVIEW_TARGET:
VERDICT: APPROVE | CHANGES_REQUESTED
BLOCKING:
NON_BLOCKING:
TEST_GAPS:
SECURITY_OR_CORRECTNESS_NOTES:
SUGGESTED_NEXT_ACTION:
```

## Runtime verification

Antigravity verifies the reviewed SHA, recording environment and actual runtime/browser/E2E evidence. Artifact/binary hashes must tie deployment to the target SHA; preserve cancellation, recovery, secret isolation, and no-duplicate-effect checks. Verification authority is not implicit permission to mutate protected infrastructure.

```text
VERIFY_TARGET:
ENVIRONMENT:
TESTS_PERFORMED:
RESULT:
FAILURES:
LOGS_OR_ARTIFACTS:
REPRODUCTION_STEPS:
SUGGESTED_NEXT_ACTION:
```

## Current recovery execution

- Canonical current state and critical path: `C:/Users/<user>/Documents/Codex/2026-09-19/g/work/codex-homelab-chatgpt/docs/agents/PROJECT_STATE.md`. It controls status, sequencing, and ownership; this file still controls safety.
- Mailbox/runtime: that checkout's `.agent-runtime`. Inspect `.agent-runtime/leases` before selecting work; leases never expire automatically and are released only by matching token plus explicit safe handoff.
- Claude retains exclusive runtime ownership of the LXC210 Controller and Session VMIDs 4000–4999. Claude remains the primary implementation agent.
- The Oct. 3 handover, Oct. 4 coordination snapshot, and P27 status are historical, not current state.
- Commits, checkpoints, passing tests, reviews, and phase completion are not stop conditions: move to the next safe, unblocked critical-path item. Stop only for objective completion, an immediate destructive-approval gate, an unavoidable credential/permission dependency, or unsafe ambiguity.
- Sol execution coordinator is `gpt-6.1-sol` / medium.
- No destruction, Replace, discard-delete, or final merge without an immediate explicit human gate.
