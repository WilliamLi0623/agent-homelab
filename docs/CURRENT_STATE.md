# Current state (canonical)

Verified 2026-10-05 13:50 (+08:00) by the board carrier (branch
`claude/repo-status-audit-da0af8`, worktree `.claude/worktrees/worktree-status-review-57e543`)
from `git worktree list --porcelain`, `git status` of every worktree, the backup bundle
(`git bundle verify`), the desktop app's session list, a fresh `go vet`/`go test` of the
published tip, and a hygiene scan of the tracked tree. Git, code and live evidence win
over this file. The earlier audit (12:00) and cleanup record moved to
[docs/migration/worktree-audit-2026-10-05.md](migration/worktree-audit-2026-10-05.md).

State vocabulary: READY, ACTIVE, DISPATCHED, REVIEW, BLOCKED, DONE, SUPERSEDED,
ABANDONED. "ACTIVE" only when a live agent or worktree is verifiable.

## 1. Summary

- **Product.** The V3 task control plane (P0-P30) was built and exercised with
  historical evidence in `docs/migration/`. The V3-ACC record (`4768d1b`, approved after
  three non-author review rounds, merged as `7423de4`) rates 28 of 34 rows HISTORICAL and 6 OPEN
  (P4 `codexctl` gaps, P13c Controller-dispatched Muse, P15b clean failover, P18 failure
  injection, P29 hosted CI, P30 docs); none is freshly PROVEN. No release tag.
- **Current milestone.** P28 interactive Sessions: T1 and T3 DONE, T2 partial, T4
  (persistent Session-LXC bootstrap) stopped behind the lifecycle gate G-LIFECYCLE.
- **Critical path.** G-LIFECYCLE: the R5 design is accepted, amendment A1 has two open
  P1 findings (C6, C8), the WP-01B store implementation is a stopped draft, WP-01C/D
  have not started.
- **Where the work is.** Every G-LIFECYCLE artifact exists only in the pre-rewrite
  history (backup bundle, imported read-only as `refs/old/heads/*`). Nothing on the
  critical path can resume on the published line until the owner decides D7 (replay
  with identity remap). No agent holds a lease (D11 reset).
- **Published tip is healthy.** At `a794de4` (same code as `2406b58`), Windows, Go
  1.27.0, 13:35: `go vet ./...` clean; `go test ./... -count=1` passed 23 packages and
  failed 4 only because `GOTMPDIR` pointed at a path with spaces; those 4
  (`agentd`, `codexrouting`, `muse`, `sessionruntime`) pass when rerun with the default
  temp directory, so 27/27 pass. At the carrier tip `970e667` (14:12) one full run with
  the default temp directory: `go build`, `go vet` clean, 27/27 packages pass. Earlier
  Linux container pass at `2406b58` (Go 1.24.7). UI 25 tests and build pass in codex-b's
  GOV-CI run. Not re-run here: Linux, race.
- **New this round.** Residual private topology found in the tree and fixed here (B14);
  commit identity leak found in all local commits (B15); three sessions had been opened
  for this same audit task (B16).

## 2. Repository reality

### 2.1 Three lines

| Line | Where | Tip | Reality |
| --- | --- | --- | --- |
| Published | `origin/main` = `origin/codex-homelab-v3` = `origin/claude/wizardly-cray-leii5b` | `2406b58` (269 commits) | Sanitized history, repository private. V3 code plus the board as of 10:40. `claude/wizardly-cray-leii5b` is merged (PR #1). |
| Board line | `claude/repo-status-audit-da0af8` (this carrier) | `2406b58` + 19 board commits `084f45e..a794de4` + this round | Unpushed. Every commit so far carries the personal email as author and committer (B15), so it cannot be pushed as is. |
| Pre-rewrite | backup bundle, imported as `refs/old/heads/*` (41 refs, 13:30) | working line `58c9b93` and descendants | Shares no commit with the published line. 136+ commits of real work (R1-R5 design, A1, reviews, WP-01B draft, fixtures, preflight, `docs/execution/` board), SSH-signed, 134/136 with the personal email. Never push, merge or base work on it. |

The old published tip `a887103` and its rewritten twin `b96f4e2` (same message, same
date) are the anchor for the replay (D7). The R5 spec exists in two variants on the
pre-rewrite line (B12): 269 lines on the working line, 913 at `69f5982`, 1109 with A1 at
`3cb0343`; the published line has 267.

### 2.2 Worktrees (13:50, four)

| Worktree | Branch @ tip | Line | Status | Finding | Proposed action (owner) |
| --- | --- | --- | --- | --- | --- |
| root checkout | `main` @ `729afde` | pre-rewrite (V2-era) | 10 untracked `.gocache*` dirs and quarantined `internal/{capacity,git,workspace}` | STALE pointer, cannot be removed; quarantined dirs collide with tracked `internal/` on the published line | Never use as a base. Keep quarantine (local B-09) until provenance is decided, then repoint. |
| `.claude/worktrees/worktree-status-review-57e543` | `claude/repo-status-audit-da0af8` | board | clean between commits | ACTIVE: board carrier, session "仓库状态检查与规范补齐" | - |
| `.claude/worktrees/worktree-check-multi-agent-plan-fbe9bf` | `claude/worktree-check-multi-agent-plan-fbe9bf` @ `a794de4` | board | clean | DUPLICATE TASK, SUPERSEDED: same audit task, session "仓库 worktree 检查与多 agent 协作规划" idle since 11:58; tip fully contained in the carrier | Archive the session, remove the worktree, delete the branch. |
| `.worktrees/codex-homelab-claude` | `claude/wp01a-r5-c1-c8-review-20261005` @ `502cc06` | pre-rewrite | clean | DONE/STALE: C1-C8 review finished; tip is in the bundle | Remove the worktree, delete the branch. |

Branch without a worktree: `claude/worktree-status-review-57e543` @ `a794de4`, the
previous carrier, superseded and contained (delete). Agent worktrees dispatched this
round are listed in the agent board (section 7).

Conflicts: none. No two live worktrees write the same surface and nothing is merged
across lines. Duplicates: this audit task was opened three times (`e2375e`, worktree
already removed; `fbe9bf`; this one). Only this carrier advances the board.

### 2.3 Stale desktop sessions

Nine sessions are not archived although their working directories were removed under
D11: "仓库 worktree 冲突检查与多 agent 协作规划", "WP-01A R5 acceptance commit verification",
"Windows Node.js 和 Claude 安装", "WP-01A R4 design correction", "WP-01A R3 design
correction", "WP-00C deployed code review", "WP-01A lifecycle/invariant design", "WP-01A
design revision R1 P1 fixes", "Audit codex-homelab and replace agent plans". The
duplicate in 2.2 is a tenth (its worktree still exists). Archiving is reversible but is the owner's call (an agent's earlier
attempt was blocked by the permission classifier).

### 2.4 Backup

`../codex-homelab-backup-20261005` relative to the repository root (sibling directory):
`all-refs.bundle` (41 branch tips, `git bundle verify` OK at 13:30), one `.patch`,
`.status.txt`, `.untracked.lst` and `.untracked.tar` per formerly dirty tree, the 1.4 GB
`v3-artifacts/`, and two old binaries. The WP-01B store draft exists only here
(`codex-homelab-sol-wp01b-20261005.patch` and `.untracked.tar` over `b505cba`). Restore a
branch with `git fetch <backup>/all-refs.bundle refs/heads/<name>:refs/heads/<name>`.
Never delete or move it without the owner's confirmation. `refs/old/heads/*` can be
dropped after D7 with `git for-each-ref refs/old --format='delete %(refname)' | git
update-ref --stdin` (owner).

## 3. Overall plan and progress

### 3.1 How the plans fit together

After several rounds of correction the plan is four stacked layers; later layers do not
restart earlier ones.

1. **V3 base plan P0-P30** (`deploy/bootstrap/v3/Invoke-V3Migration.ps1 -ShowPlan`) with
   the 2026-10-01 reconciliation overlay
   ([v3-reconciled-execution](superpowers/plans/2026-10-01-v3-reconciled-execution.md)):
   GLM replaces MiMo, VMID ranges, privileged workers, no destroy of VM101/LXC210.
2. **P28 Session control plane T1-T14**
   ([plan](superpowers/plans/2026-09-30-p28-linux-multi-backend-codex-session-control-plane.md),
   [spec](superpowers/specs/2026-09-30-p28-linux-multi-backend-codex-session-control-plane-design.md)).
   "P28 security audit" in layer 1 and "P28 interactive Sessions" here are different
   milestones.
3. **G-LIFECYCLE gate WP-00..WP-05**, inserted on 2026-10-04 in front of T4 because
   production Session rows are inconsistent (a DELETED binding with epoch STARTING).
   Detailed queue: `docs/execution/` on the pre-rewrite line (`9a76af9`).
4. **Governance**: GOV-SEC (hygiene), GOV-CI (hosted CI), GOV-SYNC (D7 replay), and this
   board.

### 3.2 Progress

| Layer | Step | State | Evidence / gap |
| --- | --- | --- | --- |
| V3 | P0-P3, P5-P17 except P13c and P15b (freeze V2, inventory, agentd, CC Hub, K3s, capacity, E2E, publication, Kueue) | HISTORICAL (V3-ACC) | cell references in `docs/migration/v3-acceptance-2026-10-05.md` (`4768d1b`); full matrices not re-proven |
| V3 | P13c Controller-dispatched Muse task; P15b clean OpenAI -> Muse -> GLM failover attempts | OPEN (V3-ACC) | recorded runs cover the Controller path and GLM probes, not a Muse task or a clean failover |
| V3 | G5d2 security gate before destructive reconciliation (`docs/deployment.md`) | OPEN (V3-ACC) | the P28 audit (2026-09-23) ran after the P21 destructive reconciliation (2026-09-22) |
| V3 | P4 Controller API, MCP, SQLite, codexctl | OPEN (V3-ACC) | `codexctl nodes`, `capacity` and `providers` return "Controller endpoint is not implemented" (`cmd/codexctl/main.go:121`, verified by the orchestrator) |
| V3 | P18 failure injection | OPEN (V3-ACC) | provider outage, cancellation and duplicate-effect matrix never run |
| V3 | P19-P27 (Windows bootstrap, readiness, legacy reconcile, LXC210/VM101, runner, E2E, reboot, scale) | HISTORICAL (V3-ACC) | `docs/migration/p19..p27`; 0/1/3/5 scaling not all proven |
| V3 | P28 secret and isolation audit | HISTORICAL; residual B14 | 2026-09-23 audit; GOV-SEC 2026-10-05 |
| V3 | P29 release CI | OPEN (V3-ACC) | hosted CI never ran; GOV-CI `4937753` in review |
| V3 | P30 operations docs | OPEN (V3-ACC) | `docs/operations.md` exists; final pass after V3-ACC |
| P28 | T1 baseline/spec, T3 Session domain | DONE | plan ledger |
| P28 | T2 Linux feasibility probes | PARTIAL | residual probe gaps in the plan ledger |
| P28 | T4 persistent Session-LXC bootstrap | STOPPED at G-LIFECYCLE | source assembly present, production bootstrap disabled |
| P28 | T5-T14 | BLOCKED | T5, G-LIFECYCLE, B5 |
| G-LC | WP-00A/B/C reviews of deployed source | CONFLICT (B13) | Claude APPROVE vs Codex CHANGES_REQUESTED with failing probes |
| G-LC | WP-01A design R1-R5 | DONE | R5 `69f5982`, acceptance `b99a4df`; adjudication `f622f6e` on the other sub-line (B12) |
| G-LC | WP-01A amendment A1 | CHANGES_REQUESTED | `3cb0343`; review `4f0a07f`: C1, C3 closed; C6, C8 open P1 |
| G-LC | WP-01B store transitions | STOPPED draft | `b505cba` + backup patch, projection test RED |
| G-LC | WP-03 fake App Server, WP-03V | DONE | `babe273`; Linux revalidation `6680442` (non-author review pending) |
| G-LC | WP-04 fake PVE/clock fixtures | PARTIAL | `58c9b93` + 3 staged files in backup; `b4c99c1` SSH fixture |
| G-LC | WP-05 startup preflight, WP-05V | DONE | `4ec39ab`; verification `2804283` |
| G-LC | WP-01C reconciler, WP-01D L1-L6 tests, WP-01R review, WP-01E dry-run, WP-01F deploy | NOT STARTED | after WP-01B |
| Gov | GOV-SEC | DONE + B14 fixed in tree this round | history residual open |
| Gov | GOV-CI | REVIEW | `4937753` (codex-b, 13:53) adopts and corrects `f0a34f5`; hosted CI never ran |
| Gov | GOV-SYNC (D7) | BLOCKED on owner | proposal and findings in the audit record |

**We are here:** layer 3, WP-01A amendment (A2 must fix C6 and C8), blocked one step
earlier on GOV-SYNC: the amendment, the store draft and the reviews must first be
replayed onto the published line (D7). Work that does not depend on D7 (GOV-CI, V3-ACC,
reviews of this round) runs now.

### 3.3 What remains, in order

1. Owner gates (section 8): D7 with identity remap; cleanup of stale worktrees, branches
   and sessions; B14 history decision.
2. D7 replay by one operator, then an independent non-author verification (patch
   equivalence per commit, hygiene of trees and messages, identity check).
3. A2 (C6, C8) on the replayed spec, a third exact-SHA review, owner acceptance (D29 on
   the old board). B13 adjudication in parallel; WP-04 adoption.
4. WP-01B (single writer) -> WP-01C -> WP-01D -> WP-01R review -> WP-01E dry-run ->
   WP-01F owner-approved deploy. This closes G-LIFECYCLE.
5. P28 T4/T5 -> T6 (needs B5) -> T7 Session API/UI -> T8/T9 quota UI, manual handoff ->
   T10-T13 -> T14 rollout.
6. V3-ACC and green hosted CI -> P30 docs -> release tag (owner).

## 4. Task board

| ID | Objective | State | Depends on | Next deliverable / acceptance |
| --- | --- | --- | --- | --- |
| GOV-SYNC | D7: replay the pre-rewrite work onto the published line | BLOCKED on owner | D7, B15 | Replay branches off this carrier; per-commit patch equivalence; no removed value or personal email in trees, messages or metadata; independent verification |
| GOV-CI | Hosted CI | REVIEW: `4937753` on `agent/codex-b-gov-ci-20261005b` | codex-a review; B15 before push | Changes from `f0a34f5`: push trigger only on `main`; Go pinned to 1.24.11 (the 1.24 line of the last Linux pass, and gitleaks v8.30.1's minimum); gitleaks scans only the pushed or PR range; PR head checkout with full history; PR identity gate; LF scripts run directly. Local (Windows, codex-b sandbox): build, vet, UI 25 tests and build, gitleaks range scan, YAML/actionlint, hygiene all exit 0; Go tests failed only in `internal/codexsession` and `internal/muse`, which pass outside the sandbox (orchestrator rerun 13:52). Commit subject has a stray UTF-8 BOM (cosmetic; fix only with the owner's remap). Next: codex-a review (`.worktrees/_inputs/codex-a-govci-review/TASK.md`), then push and a green hosted run. |
| V3-ACC | Original V3 acceptance matrices | DONE: `4768d1b` approved (codex-b, 14:38), merged into the carrier as `7423de4` | - | 34 rows: 0 PROVEN, 28 HISTORICAL, 6 OPEN (P4, P13c, P15b, P18, P29, P30) plus the G5d2 ordering gate; release gates ordered before the P30 docs pass. Three review rounds: (1) P13 understated, P15 overstated, P3/P5/P11 unspecific, P25 matrix unsourced, vocabulary; (2) P3/P5 evidence, new G5d ordering finding; (3) APPROVE with two optional wording notes. P4 verified by the orchestrator (`cmd/codexctl/main.go:121`). |
| REV-R2 | Non-author review of this round's rules and hygiene commits | DONE: round 3 APPROVE (codex-b, `552e32c..3ed65fe`, 14:10) | - | Round 1 (`a794de4..0550cf1`, codex-b): three P1s (hygiene output printed matched values; a `git grep` error reported OK; one-character email local parts unmasked), fixed in `4df1fb3`. Round 2 (`0550cf1..552e32c`): those resolved; new P1 (identity check swallowed a failed message read) and a test that inherited global commit signing; also uppercase ULA and staged-snapshot scanning. All fixed with regression cases: `scripts/test-check-scripts.sh` 15/15, also under a broken global signing config. Round 3 approved with two P2 follow-ups (ULA addresses ending in `::`; an address-extractor error read as "none found"), both fixed test-first in the next commit (suite 16/16). |
| WP-01A-A2 | Fix C6 (`ReconcileLost` frees a VMID without the network checkpoint) and C8 (device login admitted for an ACTIVE epoch with a bound thread) | BLOCKED | GOV-SYNC | Revised spec + negative controls, then third exact-SHA review |
| B13-ADJ | Adjudicate WP-00A/B review conflict | BLOCKED | GOV-SYNC | Re-run the deterministic probes at the deployed source; verdict per finding |
| WP-01B | Store transitions | BLOCKED | A2 accepted | Single writer from `b505cba` + backup patch; Windows and Linux store tests; review |
| WP-01C/D, R, E, F | Reconciler, L1-L6 tests, review, dry-run, deploy | BLOCKED | WP-01B, WP-04 | as in `docs/execution/TASK_QUEUE.md` (pre-rewrite) |
| P28-T2 | Residual Linux probes | READY (partial) | - | Close probe gaps in the plan ledger |
| P28-T4..T14 | Sessions | BLOCKED | G-LIFECYCLE, B5 | `/v1/sessions` stays closed; automatic switching stays disabled |
| GOV-SEC | Publication hygiene | DONE (tree), residual B14 in history | D1 | Extended guard in `scripts/check-public-hygiene.sh` |

No release tag is permitted until the applicable acceptance matrix passes.

## 5. Blockers

| ID | Class | Affects | Evidence | Resolution | Owner |
| --- | --- | --- | --- | --- | --- |
| **B9** | history divergence | all unpublished work | Pre-rewrite and published lines share no commit; the critical path lives only in the bundle. | D7 replay. Until then: commit locally, push nothing, never merge across lines. | Owner |
| **B15** | identity leak | every push | Repo-local `user.email` is the personal address; all 19 board commits and every new local commit carry it (author and committer). All 122 commits in the replay range (`a887103..` over every old tip that descends from it) carry it too (fresh count 14:05). An agent attempt to re-author the 19 commits was blocked by the permission classifier as a history rewrite. | Owner sets a noreply `user.email` for this repository and remaps unpushed commits (with D7). Gate: `scripts/check-commit-identity.sh`. | Owner |
| **B14** | security residual | published history, D7 | 13:30 scan found in the tree and in published history: a tailnet (100.64/10) address of the Proxmox host (also a script default), a Cloudflare tunnel ID, host key-file paths, a real SSH alias (also in a Pester fixture). Fixed in the tree this round; the guard covers the address, key-path and tunnel-ID classes (an alias has no generic pattern). A replay preview (14:00) shows the pre-rewrite line still adds the alias in four files (`docs/agents/verification/2026-10-04-runtime-snapshot.md`, `docs/agents/reviews/2026-10-04-recovery-second-review.md`, `docs/execution/AUDIT_REPORT.md`, `tests/bootstrap/ReadinessGate.Tests.ps1`); no address, key path or user path. | Decide whether a second history rewrite or GitHub purge is warranted (repository is private); the D7 replay must rename the alias in those files. | Owner |
| B12 | spec divergence | A2, WP-01B/C | R5 spec variants 269/913/1109 lines; two acceptance records (`b99a4df`, `f622f6e`). | Resolved by the D7 replay order (R5 + A1 on top of the working line), then rerun the R5 probes. | Replay operator |
| B13 | review conflict | WP-00A/B, B-03 | Claude APPROVE (`853c864`, `502cc06`) vs Codex `1d4cfb5` CHANGES_REQUESTED with failing probes (stale STOP while guest RUNNING; expired credential writer admitted). | B13-ADJ after D7. | Reviewers |
| B16 | duplicate work | coordination | Three sessions on this audit task; ten stale sessions; one duplicate worktree and two superseded branches (2.2, 2.3). | Owner cleanup; only this carrier writes the board. | Owner |
| B4 | missing validation | release | No hosted CI. | GOV-CI. | codex-b |
| B5 | external dependency | P28-T6 | Codex B credential use inside the product needs owner authorization (separate from using the codex-b CLI as a development agent). | Owner approval before any use. | Owner |
| B8 | deployment gate | worker image, Controller redeploy | Provider host and Proxmox host are configuration, not source: set `CODEX_CCH_HOSTS`, `CODEX_CCH_ROUTE_BASE_URL`, and `PROXMOX_HOST` for `deploy/worker/Prepare-AgentRuntime.ps1`. | Set before deploying a build from the sanitized line. | Runtime operator |
| B1 | security | publication | History rewritten and force-pushed 2026-10-05; old objects may stay reachable by SHA until GitHub purges them; earlier clones keep them. | Optional GitHub Support purge (deferred). | Owner |
| B11 | agent availability | routing | CLIs verified 13:45: codex-b (`codex exec`, answers as GPT-6), Muse (`ccr code -p`, answers as Muse Spark), Antigravity (`agy -p`, default model Claude Opus 4.6). Antigravity headless auto-denies every shell command ("command" permission cannot be prompted), so two headless review runs ended after one step; it needs owner-added allow-rules (for example `command(git *)`) in its settings or an owner-launched desktop session. Muse's first headless run ended mid-task without output and without a recorded denial; resuming the same conversation with `--continue` finished it. ChatGPT desktop (codex-a) is owner-driven. | Owner adds Antigravity allow-rules or runs it from the desktop; capability on real tasks is judged per result. | Owner / orchestrator |

Closed this round: B2, B3 (earlier), B6 (D11 removed the dirty trees, backup holds their
changes), B7 (pre-rewrite `AGENTS.md` and the ChatGPT tree's edits folded into
`AGENTS.md`), B10 (one board; `docs/execution/` is frozen in the bundle).

Pre-rewrite blockers still open (from `docs/execution/BLOCKERS.md` at `9a76af9`): B-02
lifecycle recovery (= G-LIFECYCLE), B-03 WP-00A/B/C findings, B-05 template credential
evidence incomplete, B-06 15 stale PLANNED legacy tasks could dispatch, B-07 legacy
plane PAUSED, B-09 quarantined `internal/` and VM102.

V2 bootstrap defects on old `main` are SUPERSEDED; V2 is frozen (`Freeze-V2.ps1`).

## 6. Decisions

| ID | Decision | State |
| --- | --- | --- |
| D0 | The V3 line is canonical; old `main` was its ancestor. | In force |
| D1 | Publication hygiene: tree sanitized, history rewritten. | Done 2026-10-05 |
| D2 | `main` fast-forwarded to v3 (published line). | Done |
| D3 | This file replaces ad hoc status documents; no `STATUS`/`PLAN`/`TASKS` siblings. | In force |
| D4 | Destructive operations need immediate exact owner confirmation (see `AGENTS.md`). | In force |
| D5 | GLM replaces MiMo; Spark `xhigh`; VMID ranges 3000-3899 / 3900-3902 / 3990 / 4000-4999; no VM101/LXC210 destroy; automatic and cross-account switching disabled; Windows is client only. | In force |
| D6 | Infra-touching slices only in a local worktree with PVE access. | In force |
| D7 | Replay the pre-rewrite work onto the published line; never push old history. Findings: replay range `a887103..<tip>`; none of the 48 values removed by B1 is re-added; against the carrier tip `131bd4a` all 11 key tips conflict only in `AGENTS.md` and `CLAUDE.md` (both lines created them), the B14 tree fixes merge cleanly, and four files need the SSH alias renamed (B14); metadata needs the email remap (B15); SSH signatures are lost and must be re-signed or dropped. | **Proposed, awaiting owner** |
| D8 | One writer per write surface. | In force |
| D9, D10 | R5 cherry-pick on the old line; WP-01B lease handoff. | Superseded by D11/D7 |
| D11 | Old agent worktrees and branches removed after a verified backup; leases void; plan re-executed from this board. | Done |
| D12 | Board carrier is `claude/repo-status-audit-da0af8`; the other two carriers are superseded. | In force (orchestrator, 13:50) |
| D13 | Round-2 multi-agent plan (section 7): work that does not depend on D7 starts now; the critical path waits for D7. | In force (orchestrator, owner request 13:25) |

Full D7/D9-D11 text: [worktree audit record](migration/worktree-audit-2026-10-05.md).

## 7. Multi-agent plan (round 2, 2026-10-05)

### 7.1 Roster

| Agent | Launch | Best at | Lane |
| --- | --- | --- | --- |
| Claude orchestrator (this session) | desktop Code session | board, rules, integration, replay operator after D7 | board line; GOV-SYNC; later A2 |
| Claude subagents | `Agent` tool, model at most Sonnet, medium effort | read-only scans and checks | no write surface |
| codex-b | `$env:CODEX_HOME = "$HOME\.codex-b"` then `codex exec -C <worktree>` | code, CI, Go tests | GOV-CI now; later replay verification, WP-01B/C/D single writer |
| codex-a | ChatGPT desktop app, owner pastes the prompt | independent review | non-author reviews (GOV-CI, A2 third review, WP-01R) |
| Antigravity | `agy -p` (or desktop) | runtime, Linux/PVE verification | desktop or owner-permitted headless only (B11); later B13-ADJ, WP-03V review, WP-01E dry-run, WP-01F deploy (owner-gated) |
| Muse | `ccr code -p` (Claude Code harness, Muse Spark model) | long-form evidence and docs | V3-ACC now; later P30 docs |

### 7.2 Write surfaces (no overlap)

| Surface | Owner |
| --- | --- |
| `docs/CURRENT_STATE.md`, `AGENTS.md`, `SECURITY.md`, `CLAUDE.md`, `GEMINI.md`, `.github/pull_request_template.md`, `scripts/check-*.sh`, `scripts/test-check-scripts.sh`, `.gitignore`, `.gitattributes`, `docs/migration/agent-dispatch-*.md`, `docs/migration/worktree-audit-*.md` | Claude orchestrator |
| `.github/workflows/**` | codex-b (GOV-CI) |
| `docs/migration/v3-acceptance-2026-10-05.md` | Muse (V3-ACC) |
| review records returned as task output (not committed) | Antigravity, codex-a |
| replay branches `replay/*` | single replay operator, after D7 |
| P28 design spec | A2 author, after D7 |
| `internal/store/**` | WP-01B single writer, after A2 acceptance |

### 7.3 Sequence

- **Now (no D7 dependency), status 14:40:** V3-ACC DONE (merged `7423de4`); REV-R2 DONE
  (APPROVE after three rounds); GOV-CI `4937753` waits for the codex-a review (owner pastes
  `.worktrees/_inputs/codex-a-govci-review/TASK.md` into the ChatGPT desktop app). Every
  further lane is gated on section 8; agents stay idle rather than start product work that
  the D7 replay would conflict with.
- **After D7 approval:** replay (Claude) -> replay verification (codex-b) -> A2 (Claude)
  || B13-ADJ (Antigravity) -> A2 review (codex-a) -> owner acceptance.
- **Then:** WP-01B -> WP-01C -> WP-01D (codex-b, serialized with WP-04) -> WP-01R
  (Claude + codex-a) -> WP-01E dry-run -> WP-01F deploy (Antigravity, owner-approved).
- **Then:** P28 T4/T5 onwards; V3-ACC and hosted CI before any release.

Dispatch prompts: [agent-dispatch-2026-10-05.md](migration/agent-dispatch-2026-10-05.md).

### 7.4 Agent board

Only the orchestrator edits this table; agents report their result and the orchestrator verifies it before updating the row.

| Agent | Task | State | Worktree / branch | Last deliverable |
| --- | --- | --- | --- | --- |
| Claude orchestrator | board, rules, hygiene | ACTIVE | `worktree-status-review-57e543` / `claude/repo-status-audit-da0af8` | `807fd99`, `ad1239d`, `131bd4a` and this commit |
| codex-b | GOV-CI | DONE 13:53 (`codex exec`, workspace-write sandbox, network on), awaiting review | `.worktrees/codex-b-gov-ci-20261005b` / `agent/codex-b-gov-ci-20261005b` (base `131bd4a`), clean | `4937753` |
| codex-b (second run) | REV-R2 (moved from Antigravity); V3-ACC review | REV-R2 DONE 14:10 (rounds 1-2 CHANGES_REQUESTED, round 3 APPROVE); V3-ACC review DONE 14:08 (CHANGES_REQUESTED, back with Muse) | none (read-only or scratch workspace) | verdicts summarized in the task board |
| Muse | V3-ACC | DONE 14:35 (five `claude -p` runs through the ccr router, backend `meta/muse-spark-1.3-contributor`; two ended early on text-only turns and were resumed with `--continue`) | `.worktrees/muse-v3acc-20261005b` / `agent/muse-v3acc-20261005b`, clean, merged | `1849196`, `3345905`, `4768d1b` (approved) |
| Antigravity | REV-R2 | BLOCKED (headless cannot run commands, B11) | - | WP-03V `6680442` |
| codex-a | reviews | READY (owner-driven) | - | A1 review `4f0a07f` |

Task files for the dispatched runs are in the ignored `.worktrees/_inputs/<task>/TASK.md`.

## 8. Owner actions (each needs your exact confirmation)

1. **D7**: approve the replay onto the published line, including the identity remap to
   your GitHub noreply address and how to treat the lost SSH signatures (re-sign or
   unsigned). Without it the critical path cannot move.
2. **B15**: set this repository's `user.email` to your noreply address so new agent
   commits stop carrying the personal email:
   `git config user.email <your-noreply-address>`.
3. **Cleanup (B16)**: archive the stale sessions (2.3); remove worktree
   `worktree-check-multi-agent-plan-fbe9bf` and `.worktrees/codex-homelab-claude`;
   delete local branches `claude/worktree-check-multi-agent-plan-fbe9bf`,
   `claude/worktree-status-review-57e543`, `claude/wp01a-r5-c1-c8-review-20261005`;
   delete the merged remote branch `claude/wizardly-cray-leii5b`.
4. **B14**: decide whether the residual values in published history justify a second
   rewrite or a GitHub purge.
5. Paste the codex-a GOV-CI review prompt (see 7.3). After 1-2: push this carrier and
   open a PR; then push GOV-CI for a hosted run.
6. **B11**: give Antigravity headless command permission (allow-rules in its
   settings) or run its tasks from the Antigravity desktop app.
7. Unchanged: B5 (Codex B product credential), release tag.
