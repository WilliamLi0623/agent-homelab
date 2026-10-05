# Current state (canonical)

Verified 2026-10-05 12:00 (+08:00) from Git metadata of every local worktree (`git
worktree list --porcelain`, `git status`, ancestry and patch-equivalence checks, file
mtimes of dirty trees). Published history was rewritten the same
day (B1), so **published SHAs and local SHAs describe two unrelated histories** (B9).
This is the single status/task/blocker/decision board for the published line. The
local working line keeps a detailed execution board in `docs/execution/` (exists only
in the local history, see section 1); both must agree with Git, code and live
evidence, which win over any note.

State vocabulary: READY, ACTIVE, REVIEW, BLOCKED, DONE, SUPERSEDED, ABANDONED.
"ACTIVE" is used only when a live agent/worktree is verifiable.

## 1. Repository reality: two disjoint lines

| Line | Tip | Reality |
| --- | --- | --- |
| Published: `origin/main` = `origin/codex-homelab-v3` | `2406b58` (rewritten history, 269 commits) | Sanitized, repository is private. Has V3 code plus this board. Carries **none** of the work below. |
| Local working line: `claude/p28-task4-live-acceptance` -> `agent/*` branches | `58c9b93` and descendants (70 unpublished commits over the old published tip `a887103`; 136 across all old-history branches; local `codex-homelab-v3` `a02541b` is 30 of them) | Pre-rewrite history. Real, current work: WP-01A design R1-R5, WP-00A/B/C reviews, WP-01B store implementation (uncommitted), fixtures, preflight, the `docs/execution/` board. |

`git merge-base` between the two lines is empty (no common commit). A merge or push of
any local branch would republish the pre-rewrite history that contains the values
removed under B1, or bring in an unrelated root. Local `main` (`729afde`) is a
2026-09-19 V2-era pointer, 269 commits behind and unrelated to `origin/main`; it is
stale and must not be used as a base.

Fresh verification of the published tip (cloud container, Go 1.24.7, `ssh-keygen`):
`go build ./...`, `go vet ./...`, `go test ./... -count=1` pass for all 27 packages.
The local line is newer (S3/S4 session code, migration 16) and was verified separately
by its own agents (Windows suites and a Linux gate on LXC210, per `docs/execution/`).
Not re-verified here: UI, Linux/PVE runs, live infrastructure.

### Worktree audit (2026-10-05)

At audit time: 46 local branches, 36 worktrees (root plus 35), none locked or prunable (27 worktrees and 41 branches after the cleanup below). No merge
conflicts exist because nothing is merged; the conflicts are ownership and duplication,
listed below. Only six branches sit on the published history (`worktree-check-*`,
`worktree-conflict-*`, `worktree-status-review-*`, `gov-ci`, `wp05-preflight-*`,
`muse-v3acc`); every other branch and worktree is on the old history.

Of the 46 branches, 22 are tips (not an ancestor of another branch). The rest are
superseded pointers. Branches with no worktree: `fix/p28-dhcp-settle-context-20261004`
(its three commits are patch-equivalent to commits already on the working line, so it is
SUPERSEDED), `claude/wp-00c-deployed-review-d9d361` (fully patch-equivalent, SUPERSEDED),
`claude/project-audit-replan` (one patch not on the working line, an older "canonical
plan" that `docs/execution/` replaced; ABANDONED candidate), `claude/pensive-vaughan-cc9291`
and `integration/governance-20261004` (strict ancestors of the working line, SUPERSEDED),
`agent/chatgpt-protocol-20261004`, `codex/p14-publication-20260921`,
`review/p28-readiness-a02541b` (alias of `codex-homelab-v3`), `claude/p28-task4-live-acceptance`
(alias of `58c9b93`). None is deleted by this audit (D4).

| Group | Worktrees / branches | Finding | Action |
| --- | --- | --- | --- |
| Same stale pointer `729afde` (2026-09-19) | root `main`, `windows-nodejs-claude-setup-8e0cce`, `responses-bridge-task2`, branch `claude/wp01b-security-sync-dispatch-e6c861` | STALE. Two idle worktrees, the root pointer and one orphan branch on an obsolete commit with no unique work. | Owner confirmed removal 2026-10-05. `responses-bridge-task2` is removed; `windows-nodejs-claude-setup-8e0cce`, `worktree-conflict-multi-agent-e2375e` and `wp-01a-r4-design-correction-152572` were first blocked ("Device or resource busy": idle sessions had their cwd there) and were removed on retry once the sessions released them; their commits are on the branches. After cleanup there are 27 worktrees (root plus 26). Branches deleted on 2026-10-05 after confirming each tip is contained in another branch: `p25-task2-responses-bridge`, `wp-01a-lifecycle-invariant-489014`, `wp-01a-r2-quiescence-fence`, `wp-01a-r3-design-correction-0600d0`, `integration/governance-20261004`. The root checkout cannot be removed. |
| Stale pointer with unique uncommitted work | `verify-wp01a-r5-commit-e2556a` (`729afde`) | NOT removable yet. Holds one untracked file, `docs/agents/reviews/2026-10-05-wp00a-claude.md` (written 10:34 today), which exists on no branch. | Commit or record the review on its owner's branch first, then retire. |
| Board-edit carriers (same task) | `worktree-conflict-multi-agent-e2375e` (`7efa6c2`), `muse-v3acc-20261005` (`6b03f46`), `worktree-check-multi-agent-plan-fbe9bf` (`46848d4`), `worktree-status-review-57e543` | DUPLICATE TASK. All four edited `docs/CURRENT_STATE.md`. `worktree-conflict-*` was a strict ancestor of `46848d4`; `muse-v3acc` has no commit of its own but, at 12:16, three uncommitted docs under `docs/migration/` (V3-ACC, D7 plan, retirement checklist) written at 12:15-12:16, so a writer is live there. Only one carrier may advance this board. | `worktree-status-review-57e543` carries the board; `worktree-check-multi-agent-plan-fbe9bf` was fast-forwarded to it (`1968b5f`) on the owner's instruction. `worktree-conflict-*` retirement was confirmed but removal failed with "Permission denied" (directory held by a process). **Do not remove `muse-v3acc`** while it is live: it is a docs-only writer (`docs/migration/**`), not a board carrier. |
| WP-01A design chain | `wp-01a-lifecycle-invariant-489014` -> `r1-p1-fixes` -> `r2-quiescence-fence` -> `r3-design-correction` -> `r4-design-correction` -> `wp01a-r5-cli` -> `astra-r5-acceptance` | SUPERSEDED. Strict ancestor chain; only the R5 tip is authoritative. Directory `wp-01a-r1-p1-fixes-72fed1` actually holds branch `r2-quiescence-fence`, and branch `wp-01a-r1-p1-fixes-72fed1` (`047b3f8`) has no worktree. | Keep R5 tip; retire R1-R4 worktrees after owner confirms. Treat directory names as untrustworthy. |
| WP-01A amendment A1 / A2 | dir `wp01b-security-sync-dispatch-e6c861` holds `claude/wp01a-r5-a1-amendment-20261005` (`3cb0343`); new worktree `.worktrees/claude-a2-c6-c8-20261005` holds `claude/wp01a-r5-a2-c6-c8-20261005` (`4f0a07f`, clean, no commit of its own) | Directory name says WP01B but the content is the A1 design amendment. The A2 worktree was created after the CHANGES_REQUESTED review (`4f0a07f` is that review commit) to fix C6 and C8. Both worktrees target the same design file, so they overlap if both are written. | A1 worktree is frozen at `3cb0343`; the A2 worktree is the only place C6/C8 fixes are written (one Claude writer, D8). Rename the A1 directory on next checkout. |
| WP-01A C1-C8 review | `claude/wp01a-r5-c1-c8-review-20261005` (`502cc06`) and `agent/sol-r5-c1-c8-review-20261005` (`001eb15`) | DUPLICATE TASK by design (two independent reviewers); both clean. Not a conflict. Outcome: C1/C3/C6/C8 CHANGES_REQUESTED, which A1 answers. | Keep until A1 review closes. |
| WP-01B store | `sol-wp01b-20261005` / `agent/sol-wp01b-store-20261005` (`b505cba`) | ACTIVE-but-stopped. 7 modified + 8 untracked store files, lease retained, projection test RED. The only unpublished product code. A second writer would conflict. | Do not touch; resume only by the lease holder after A1 acceptance. |
| WP-04 fixtures | `sol-wp04` (`58c9b93`), `sol-ssh-fixture` (`b4c99c1`), `sol-wp01b` | Overlapping `internal/sessionruntime` test surface (WP-04 and WP-01C share it). WP-04 has 3 staged-uncommitted files. | Orchestrator serializes WP-04 before WP-01C. |
| Control-plane docs | `orchestrator-reconcile-20261005` (10 modified uncommitted `docs/execution/*`), `sol-recovery-control-refresh`, `integration/governance-20261004`, `claude/project-audit-replan`, `chatgpt-automation` (`AGENTS.md`, `PROJECT_STATE.md` dirty), `chatgpt-protocol` | DUPLICATE TASK. Four overlapping state boards plus this one. Each claims to be canonical. | One board per line (this file = published, `docs/execution/` = local); fold the rest into evidence. |
| Evidence | `recovery-evidence` (7 staged), `antigravity` (WP-03V), `fake-appserver`, `startup-preflight` | Each has a distinct write surface. `recovery-evidence` is uncommitted staged work that is lost if the directory is removed. | Commit or record, then keep. |
| R5 spec placement (re-verified 12:00) | The local line has two sub-lines that fork at `84fee00` (2026-10-04): an **X line** (8 commits: design R1-R5 `15e6f9d`/`69f5982`, acceptance review `b99a4df`, A1 `3cb0343`, A2 review `4f0a07f`; spec 913, then 1109 lines; `docs/execution/` present at its `84fee00` state) and a **Y line** (15 commits to `58c9b93`, then `f622f6e` adjudication, WP-01B `ec64351`/`b505cba`; spec **269 lines, pre-R5**, except WP-01B at 913). `f622f6e` is held only by `claude/wp01a-r5-c1-c8-review-20261005` and `gov/solhigh-reconciliation-20261005` (both Y-side); `b99a4df` only by the X line. | DIVERGENT. Two acceptance records (`b99a4df` on X, `f622f6e` on Y) exist for the same R5 design, and no branch holds the R5 spec, both acceptances and the Y-line execution board together. | D9 (cherry-pick `15e6f9d` + `69f5982` onto a new branch off `58c9b93`) remains the authorized fix. Verified not executed: no such branch exists. |
| Second governor draft | `agent/orchestrator-reconcile-20261005` (`3f08caf`) vs `f622f6e`: both record WP-01A as ACCEPTED, but `f622f6e` says WP-01B dispatch awaits B-03, while the reconcile draft says the store may dispatch. `3f08caf` is a strict ancestor of `agent/sol-recovery-control-refresh-20261004` (`9a76af9`), whose commit `b1cbced` records WP-01B as STOPPED_AT_USER_REQUEST and keeps B-03 OPEN | CONTRADICTION narrowed. The dispatch-ready claim is overridden by `9a76af9`; the reconcile worktree still has 10 uncommitted `docs/execution/*` edits (last written 09:52) that nobody has integrated | Treat `9a76af9` (control refresh) plus `f622f6e` as authoritative. The 10 uncommitted edits are historical; owner or the Sol control owner commits or discards them (D4). |
| Governance board | `gov/solhigh-reconciliation-20261005` (`4d4b0ae`): root `AGENT_COORDINATION.md` ownership board and an audit report, no product code | ADDITIONAL board; ownership rows agree with this audit | Local line only. Ownership board = `AGENT_COORDINATION.md`; plan/queue/gates stay in `docs/execution/`. |
| Local V3 base | `codex-homelab-v3` (`a02541b`): 3 tracked modifications (`cmd/codex-session-ui`, runbook, progress note), ~160 untracked cache directories, `artifacts/`, `mcp-gateway`, a built `.exe` | Dirty. UI changes are unique and unreviewed. Caches are noise and must never be committed. | Commit exact UI files only; leave caches ignored. |
| Root checkout | untracked `internal/{capacity,git,workspace}` plus ~11 cache dirs | QUARANTINED (D26 in the local board, provenance unknown). | Leave untouched. |
| Responses bridge | `p25-task2-responses-bridge-v3` (`2a82dbf`, 1 commit over v3) | Unmerged feature branch, 3 untracked cache dirs. | Decide merge or abandon later; not on the critical path. |

### Worktree inventory after consolidation (2026-10-05, 18 worktrees)

Removed on the owner's instruction (clean, finished, no unique uncommitted content; all
branches kept, so each can be re-created with `git worktree add <path> <branch>`):
`a1-review`, `astra-r5-acceptance`, `claude-r5-cli`, `r5-c1-c8-independent`,
`sol-fakeappserver`, `sol-preflight`, `sol-ssh-fixture`, `wp05-verification`, `gov-ci`.
Their evidence lives on the branches (`agent/codex-wp01a-a1-review-20261005`,
`agent/astra-r5-acceptance-20261005`, `claude/wp01a-r5-cli-20261004`,
`agent/sol-r5-c1-c8-review-20261005`, `agent/sol-fake-appserver-20261004`,
`agent/sol-startup-preflight-20261004`, `agent/sol-ssh-fixture-20261005`,
`agent/wp05-preflight-verification-20261005`, `agent/gov-ci-20261005`).

| Role | Worktrees kept | Why kept |
| --- | --- | --- |
| Board carriers | `worktree-status-review-57e543`, `worktree-check-multi-agent-plan-fbe9bf` | Same commit; one carries the board, the other has an owner session. |
| Next writer | `claude-a2-c6-c8-20261005` (A2 fix) | Sole writer for C6/C8. |
| Lease / uncommitted work | `sol-wp01b-20261005` (15 files), `recovery-evidence` (7 staged), `sol-wp04` (3 staged), `orchestrator-reconcile-20261005` (10 modified), `codex-homelab-v3` (3 modified + caches), `chatgpt` (2 modified + 2 untracked), `verify-wp01a-r5-commit-e2556a` (1 untracked review) | Unique uncommitted work; never removed by another agent. |
| Live or holder-owned | `muse-v3acc-20261005` (writing drafts), `sol-control-refresh` (local control-board tip), `antigravity` (runtime lease holder, `.gocache` only), `codex-b-review-20261005` (about 380 MB of untracked test binaries) | Active writer, board tip, or scratch the holder should clear. |
| Held by idle sessions | `wp01b-security-sync-dispatch-e6c861` (A1, frozen at `3cb0343`), `codex-homelab-claude` (C1-C8 review, `502cc06`) | Clean and retirable, but an idle session has its cwd there; removing would half-delete. Archive the session, then remove. |
| Not critical path | `responses-bridge-task2-v3` | Unmerged feature branch; decide merge or abandon. |
| Root | root checkout (`main`, `729afde`) | Cannot be removed; quarantined untracked directories. |

## 2. Task board

Detail for the Session control plane: `docs/superpowers/plans/2026-09-30-p28-linux-multi-backend-codex-session-control-plane.md` and `docs/migration/p28-*`. The old "WP1 = P28-T4 slice" routing is superseded by the lifecycle gate below.

| ID | Objective | State | Depends on | Next deliverable / acceptance |
| --- | --- | --- | --- | --- |
| P28-T1, T3 | Baseline and Session spec; logical Session domain | DONE | - | - |
| P28-T2 | Linux feasibility probes | READY (partial) | - | Close residual probe gaps in the plan ledger. |
| **G-LIFECYCLE** | Session/epoch lifecycle and recovery invariants (L1-L6) | **BLOCKED, critical path** | WP-01A-A1 -> WP-01B -> C -> D -> review -> dry-run | Production rows are inconsistent (one Session has a DELETED binding yet epoch STARTING). Nothing above T4 may proceed. |
| WP-01A-A1 | Narrow R5 amendment for review findings C1, C3, C6, C8 | **REVIEW: CHANGES_REQUESTED** | independent review at `001eb15` | First reviewer (`4f0a07f`, 11:22, branch `agent/codex-wp01a-a1-review-20261005`): C1 and C3 closed; two open P1s with counterexamples: (C6) `ReconcileLost` marks a binding FAILED and frees the VMID without checking the network checkpoint, so a buffered `/lxc/{vmid}/config` PUT can hit a reused VMID; (C8) device login stays admitted for an ACTIVE epoch with a bound thread, so the account can change under a pinned thread. A second reviewer (`a7975ab`, 11:35) said APPROVE but did not exercise `ReconcileLost` or account identity; the stricter finding stands until the author revises C6 and C8 and a third exact-SHA review passes. Revision goes into the A2 worktree (`claude/wp01a-r5-a2-c6-c8-20261005`, no commit yet at 12:00). Owner acceptance (D29) not yet requested. |
| WP-01B | Store transitions for lifecycle | BLOCKED | A1 accepted; owner-safe resume | Windows and Linux store tests, signed handoff, independent review. Single writer. |
| WP-01C/D | Reconciler; L1-L6 tests | BLOCKED | WP-01B, WP-03, WP-04 | After WP-01B. |
| WP-03V | Linux revalidation of the fake App Server | DONE (Antigravity, `6680442`, 2026-10-05 11:11) | - | PASS: 30 standard and 30 race tests, 0 races, at exact `babe273` on the PVE host (report `docs/agents/verification/2026-10-05-wp03-linux-revalidation.md` on `agent/antigravity`). Non-author review still pending. |
| WP-05V | Startup preflight verification (`4ec39ab`) | DONE (two independent runs) | - | Linux amd64, Go 1.25.5, exact archive, SSD scratch: `cmd/controller` + `internal/sessionruntime` 292 PASS, 4 skip, 0 fail, `go vet` clean (`2804283`, branch `agent/wp05-preflight-verification-20261005`); clean merge-tree with WP-04 `58c9b93`. Second run (`a7975ab`, Windows + WSL) agrees on those packages. Not claimed: full-suite pass (Windows 5 failures, WSL without `go`), UI, race, live bootstrap. |
| P28-T4/T5 | Persistent Session-LXC bootstrap; Codex A in a Session | BLOCKED | G-LIFECYCLE | Per-runtime App Server lifetime, device-auth flow (one login already proven on a guest), identity check. |
| P28-T6..T14 | Isolate Codex B, Session API/UI, quota UI, handoff, rollout | BLOCKED | T5, G-LIFECYCLE, B5 | `/v1/sessions` stays closed; automatic switching stays disabled. |
| V3-ACC | Original V3 acceptance matrices | READY | - | Evidence-only reconciliation in `docs/migration/`. |
| GOV-SEC | Publication hygiene | DONE (residual in B1) | D1 | Tree and history cleaned, guard script in place. |
| GOV-CI | Hosted CI | REVIEW (committed, never run) | - | `f0a34f5` on `agent/gov-ci-20261005`: `.github/workflows/ci.yml` and `.gitleaksignore`, written by the other Codex. Needs a PR and a green hosted run; the `go-version: 1.24.x` pin and gitleaks ignore list need a non-author look. |
| GOV-SYNC | Re-import the local line onto the sanitized history (B9) | BLOCKED on owner | D7 | Replay unpublished commits with the same sanitization mapping onto new branches off `origin/main`; never push old-history branches. |

No release tag is permitted until the applicable acceptance matrix passes.

## 3. Blockers

| ID | Class | Affects | Evidence | Resolution | Owner |
| --- | --- | --- | --- | --- | --- |
| B1 | security | publication | Repo exposed private LAN, node/host identifiers and personal email; history rewritten and force-pushed 2026-10-05; repo now private. Residual: old objects remain reachable by SHA until GitHub purges them; earlier clones keep them. | Optional: request GitHub Support purge (deferred by owner). | Repository owner |
| B2 | stale documentation | all agents | Superseded by sections 1-2. | Done. | Orchestrator (done) |
| B3 | architecture decision | default branch | `main` was a V2 ancestor. Fast-forwarded to v3 (D2). | Done. | Orchestrator (done) |
| B4 | missing validation | release | No `.github/`; checks run by hand. | GOV-CI. | Second Codex |
| B5 | external dependency | P28-T6 | Codex B credential use needs owner authorization. | Owner approval before any use. | Repository owner |
| B6 | visibility | worktree audit | Closed by this audit (section 1). Residual: uncommitted work exists in eight trees: WP-01B store (15 files, last written 09:27), recovery-evidence (7 staged), WP-04 (3 staged), orchestrator-reconcile (10 `docs/execution/*`), local v3 UI (3 files), `chatgpt-automation` (2 modified, 2 untracked), `verify-wp01a` (1 untracked review) and `codex-b-review` (`.review-scratch-codex-b/`, scratch). | Holders commit or record their own changes; none is to be cleaned or removed by another agent. | Holders |
| B7 | governance | AGENTS.md | `AGENTS.md` exists in the published line. The local ChatGPT worktree has its own dirty `AGENTS.md` edits (9 lines); reconcile by hand. | Owner reviews both. | Owner |
| B8 | deployment gate | worker image, Controller redeploy | Provider host is no longer in source: set `CODEX_CCH_HOSTS` and `CODEX_CCH_ROUTE_BASE_URL` before deploying any build from the sanitized history. | Set both variables first. | Local agents |
| **B9** | **history divergence** | **all unpublished work** | Local and published histories share no commit; every local branch (incl. `main`) predates the rewrite and contains the removed values. 136 commits of real work (R1-R5 design, reviews, fixtures, WP-01B, preflight) exist only locally (70 over `a887103` on the working line). Their author and committer metadata still carries the personal email in 134 of the 136. | Owner decides the replay (D7). Until then agents commit locally, push nothing, and do not merge across lines. | Repository owner |
| **B10** | duplicate control planes | agent coordination | Five overlapping state boards (plus four branches all carrying edits to this file); stale worktrees in section 1 invite a second writer on WP-01B, and the new A2 worktree overlaps the A1 worktree. | One board per line, one carrier per board; retire duplicates after owner confirmation. | Orchestrator |
| **B12** | spec divergence | WP-01B/C, A1 review | See the R5 spec row in section 1 (X line vs Y line). Reviewers and implementers on the Y line read a 269-line pre-R5 spec; two acceptance records exist. Not yet resolved at 12:00. | D9 cherry-pick, then rerun R5 probes. | Astra |
| **B13** | review conflict | WP-00A/B, B-03 (local board) | Claude APPROVE (`853c864`, `502cc06`) vs Codex second review `1d4cfb5` CHANGES_REQUESTED with failing probes at original `59a236e`/`2eb1726` (stale STOP while guest RUNNING; expired credential writer still admitted). The Codex review is staged-uncommitted work in `recovery-evidence`. Per `9a76af9`, B-03 stays OPEN; a review existing does not settle its findings. | Evidence and scope adjudication between Claude and Codex; commit the staged review files first. | Claude and Codex reviewers |
| **B11** | agent availability | WP routing | Muse Spark executor/interface unverified; the second Codex has no assigned lease; WP-01B holder is stopped. | Section 5 routing; verify each executor before dispatch. | Orchestrator |

Local-line blockers B-02..B-16 (lifecycle recovery, WP-00A/B/C review findings, 5 UNKNOWN capacity claims, 15 stale PLANNED legacy tasks, K3s credential inheritance on the template) are tracked in the local `docs/execution/BLOCKERS.md`. They are unresolved and not repeated here.

False/obsolete blockers: V2 bootstrap defects on old `main` (for example `Write-Utf8`
referenced in stage 75 but never defined) are SUPERSEDED. V2 is frozen
(`deploy/bootstrap/Freeze-V2.ps1`); do not fix it.

## 4. Decisions

| ID | Decision | State |
| --- | --- | --- |
| D0 | The V3 line is canonical; old `main` was its ancestor. | In force |
| D1 | Publication hygiene: tree sanitized, then history rewritten on the owner's confirmation. | Done 2026-10-05 |
| D2 | `main` fast-forwarded to v3. | Done |
| D3 | This file replaces ad hoc status documents; no `STATUS`/`PLAN`/`TASKS` siblings in the published line. | In force |
| D4 | Destructive operations (guest deletion, template conversion, history rewrite, credential use, worktree/branch removal) need immediate exact owner confirmation. | In force |
| D5 | GLM replaces MiMo; Spark `xhigh`; VMID ranges 3000-3899 / 3900-3902 / 3990 / 4000-4999; no VM101/LXC210 destroy; automatic and cross-account switching disabled; Windows is client only. | In force |
| D6 | Infra-touching slices are implemented only in a local worktree with PVE access, never blind from the cloud. | In force |
| D7 | **Proposed; owner asked for self-directed exploration (2026-10-05), explored, not executed.** The local line is re-imported by replaying unpublished commits onto branches off `origin/main`; old-history branches are never pushed; old worktrees retire after replay. **Findings (read-only, counts only, no refs written):** (1) The old published tip `a887103` is still in the object store and is an ancestor of every branch that carries unpublished work (only the 2026-09-19 `729afde` pointers and the older `p25`/`p14` branches are not descendants), so the replay range is `a887103..<tip>`. Its rewritten counterpart is `b96f4e2` (same commit message). (2) The sanitization delta between `a887103` and `b96f4e2` is 22 files and 48 distinct removed tokens. The unpublished range adds none of those tokens in any tree or commit message, and only 3 of its 116 touched files overlap the 22 files. Residual private-IP hits in old tips (8 files) are all inside those 22 files. So no new content needs value-level sanitization; the rewritten tree already carries the delta. (3) What remains is metadata: 134 of 136 commits carry the personal email as author and committer; replay must map it to the noreply address. (4) `git merge-tree --write-tree --merge-base=a887103 2406b58 <tip>` for 9 working-line and review tips (`58c9b93`, `3cb0343`, `4f0a07f`, `b505cba`, `9a76af9`, `1d4cfb5`, `6680442`, `502cc06`, `001eb15`) conflicts only in `AGENTS.md` (add/add, B7: both lines created it); local v3 `a02541b` merges clean. No conflict in `cmd/agentd/main.go` or `cmd/controller/config.go`. (5) A script-level replay needs no secret mapping file: use `git rebase --onto b96f4e2 a887103 <tip>`-style replay for code, then a mailmap pass. Plan and checklist drafts are being written by the Muse session in `muse-v3acc-20261005` (uncommitted). | Findings recorded; execution awaits the owner (replay creates new branches only, never pushes old history) |
| D8 | One writer per write surface. WP-01B has exactly one holder (stopped, lease retained); nobody else writes `internal/store`. | In force |
| D9 | **Owner-authorized 2026-10-05:** Astra may land the R5 specification on the local working line by cherry-picking `15e6f9d` and `69f5982` onto a new local branch off `58c9b93`, then rerunning the R5 probes. Verified present: `f622f6e` (acceptance) and `15e6f9d` exist; the working line `58c9b93` is not on any branch that contains `f622f6e`. Local line only, no push (B9); nothing else is authorized by this entry. | Authorized, not yet executed |
| D10 | **Owner-authorized 2026-10-05:** if the original WP-01B executor is confirmed unreachable, its lease on the 15 dirty `internal/store` files may be handed to one new executor. Conditions: the A1 amendment is accepted first, liveness is re-checked at handoff (old ACKs are not evidence), the 15 files and base `b505cba` are preserved as is, and exactly one writer holds the lease (D8). | Authorized, conditional; **void under D11** |
| D11 | **Owner decision 2026-10-05 ~13:00:** the old agent worktrees are artifacts of the earlier disorganized plan and may all be deleted; the multi-agent plan will be re-executed from this board. Consequences: the WP-01B lease (D8/D10) and the other worktree leases lapse with their worktrees; commits stay on the branches (branches are not deleted by this decision). Before any removal, a backup was written to the sibling directory `../codex-homelab-backup-20261005` (relative to the repo root): `all-refs.bundle` (every branch, verified), a `.patch` of every tracked/staged change, `.untracked.tar` of small untracked files, and `v3-artifacts/` (1.4 GB moved out of the v3 tree). Removal of the dirty trees needs the owner to run it (the agent's `--force` removal was blocked by the permission classifier). | Backup done; removal pending |

## 5. Multi-agent plan (2026-10-05)

Agents available: Claude (this session, orchestrator for the published line),
another Codex (original Sol is the WP-01B holder), Muse Spark (unlimited, executor not
yet verified), Antigravity (runtime lease holder). Every task has one owner and one
write surface; reviews are non-author and exact-SHA.

| Agent | Task | Worktree / branch | Writes | Gate |
| --- | --- | --- | --- | --- |
| Claude | WP-01A-A1, then review of WP-01B; keep this board accurate | `wp01b-security-sync-dispatch-e6c861` / `claude/wp01a-r5-a1-amendment-20261005`; board edits on `claude/worktree-conflict-multi-agent-e2375e` | P28 design doc; `docs/CURRENT_STATE.md` | Codex exact-SHA review of A1 |
| Codex (holder) | WP-01B store, after A1 acceptance; resume only on its own lease | `sol-wp01b-20261005` | the 15 existing `internal/store` files | A1 accepted; signed handoff |
| Codex (second, Codex B account, owner-launched) | Non-author review of A1; WP-05V preflight verification. GOV-CI only by adopting the existing `gov-ci` tree if its writer is confirmed gone | read-only on review targets; `.github/**` on a new branch | review record; `.github/**` | no `internal/**` writes |
| Antigravity | WP-03V done (`6680442`); next: keep `lxc210` / `session-pool` read-only leases; WP-01R/WP-01E supervision when asked | `codex-homelab-antigravity` | one verification doc | no runtime mutation without D29 |
| Muse Spark | V3-ACC reconciliation; draft the D7 replay script as a proposal; worktree-retirement checklist | new docs-only branch off `origin/main` | `docs/migration/**` | executor verified first (B11); nothing run against old history |

Sequence: A1 (Claude) and WP-03V/WP-05V/GOV-CI/V3-ACC in parallel -> A1 review ->
owner accepts -> WP-01B resumes -> WP-01C -> WP-01D -> review -> dry-run -> owner-gated
deploy. In parallel the owner decides D7 and worktree retirement.

Operating rules: continue autonomously through non-destructive work; stop only for an
architectural decision, credentials, a destructive or irreversible action (D4),
production impact beyond authorization, another agent's write surface, or a genuine
block. Never run `git clean`, `reset --hard` or force-push in a tree you do not own.
Drive another agent's GUI only through its own task channel; no agent writes to another
agent's row.

### Agent board

| Agent | State | Last checkpoint | Note |
| --- | --- | --- | --- |
| Claude (orchestrator, published line) | ACTIVE | this commit | 12:00 re-audit: board is carried by `worktree-status-review-57e543`; other board-edit branches are duplicates (section 1). |
| Claude (A1/A2 amendment) | READY (A2 worktree created 11:22, clean, no commit) | A1 `3cb0343`; A2 base `4f0a07f` | Next: fix C6 and C8 in `.worktrees/claude-a2-c6-c8-20261005` only, then request a third exact-SHA review. No writer activity is verifiable since 11:22. |
| Codex WP-01B holder | BLOCKED (stopped checkpoint, lease retained) | `b505cba` plus dirty files | Do not start a second writer; handoff allowed only under D10. |
| Antigravity | IDLE after WP-03V | `6680442` | Verified in Git 11:11; window title still shows an older task. |
| Second Codex (account A) | IDLE | `4f0a07f`, `2804283`, `f0a34f5` | Delivered A1 review, WP-05V and GOV-CI before the Codex B dispatch; those three tasks were then duplicated by Codex B (`a7975ab`). Do not re-dispatch them. |
| Codex B account | DONE | `a7975ab` | Duplicate A1/WP-05V run; APPROVE is superseded by `4f0a07f` (see A1 row). |
| Muse Spark / local-line governor | ACTIVE (owner-run, `/goal resume`, cwd = user home, session `81ef30f2`) | - | The owner's long-running "principal technical lead" session, apparently routed through `ccr` (6 ECONNREFUSED while the router was down; started again 2026-10-05 ~11:30). It is already doing V3-ACC and the local-line board. The Muse session launched from this orchestrator (`agent/muse-v3acc-20261005`, never produced a commit) was a duplicate and was closed; do not dispatch Muse on V3-ACC from here. Update 12:16: that worktree now holds three uncommitted `docs/migration/` drafts written 12:15-12:16 (V3-ACC, D7 replay plan, retirement checklist), so some Muse session is writing there; whether it is the governor or the "closed" one is unverified. Treat the drafts as proposals and review before merging. Its model identity is inferred, not verified (B11). |

## 6. Critical path

1. Owner: D7 (history replay) and approval to retire stale worktrees.
2. D9 (R5 spec onto the Y line, B12) and B13 adjudication, in parallel with the A2
   fix of C6/C8 -> third exact-SHA review -> owner acceptance (clears B-14).
3. WP-01B -> WP-01C -> WP-01D -> review -> dry-run -> deploy: closes G-LIFECYCLE.
4. Only then P28-T4/T5, T7 (Session API/UI), T9 (manual handoff), T14 rollout.
5. Release tag only after V3-ACC and hosted CI are green.
