# Worktree audit and cleanup record (2026-10-05)

> **Historical record.** Moved verbatim out of `docs/CURRENT_STATE.md` (board tip
> `a794de4`, 2026-10-05 13:22 +08:00) when the board was rewritten at 13:40. SHAs and
> findings are as recorded then. The branches named here were deleted afterwards and
> survive only in the backup bundle (see "Backup" in `docs/CURRENT_STATE.md`). The
> current worktree list, tasks, blockers and decisions are in `docs/CURRENT_STATE.md`.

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
by its own agents (Windows suites and a Linux gate on `<control-guest>`, per `docs/execution/`).
Not re-verified here: UI, Linux/PVE runs, live infrastructure.

### Worktree audit (2026-10-05)

> **Historical (12:00).** The audit below describes the worktrees as they were then. Under D11
> all but four were removed; the current list is in the inventory after this table. Branch
> names, SHAs and findings stay valid, but the branches themselves were deleted later (see
> the inventory) and exist only in the backup bundle.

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

### Worktree inventory (2026-10-05 ~14:20, 4 worktrees)

The owner declared the old agent worktrees discarded (D11) and they are removed, 23 in
all: 9 finished clean ones, then 13 with leases or uncommitted work. Before the second
group was deleted, a backup was written to `../codex-homelab-backup-20261005` (relative
to the repo root; `all-refs.bundle` verified, one `.patch` and `.untracked.tar` per dirty
tree, and the 1.4 GB `v3-artifacts/`). On the owner's instruction the 37 other local branches were then deleted too; 4 remain
(`main`, the two board carriers, `claude/wp01a-r5-c1-c8-review-20261005`). Every deleted
branch tip is in `all-refs.bundle` (verified before deletion); restore one with
`git fetch <backup>/all-refs.bundle refs/heads/<name>:refs/heads/<name>`. The published
line (`origin/*`) is untouched. Verified with `git worktree list`
and a check that the directories are gone.

| Worktree | Branch | Role |
| --- | --- | --- |
| root checkout | `main` (`729afde`, stale V2 pointer) | Cannot be removed; has quarantined untracked directories. |
| `worktree-status-review-57e543` | `claude/worktree-status-review-57e543` | Carries this board. |
| `worktree-check-multi-agent-plan-fbe9bf` | `claude/worktree-check-multi-agent-plan-fbe9bf` | Same commit as the carrier; has an owner session. |
| `.worktrees/codex-homelab-claude` | `claude/wp01a-r5-c1-c8-review-20261005` | C1-C8 review (`502cc06`), finished and clean. Still held by the idle session "WP-01B store 契约检查" (archiving it was blocked by the permission classifier); archive that session, then `git worktree remove` it. |

The A1 tree (`wp01b-security-sync-dispatch-e6c861`, branch `claude/wp01a-r5-a1-amendment-20261005`, `3cb0343`) was removed after its session was archived. The last row is clean and retirable. Leases lapse
with the worktrees (D11): the WP-01B store work exists only as the branch
`agent/sol-wp01b-store-20261005` (`b505cba`) plus the backed-up uncommitted files, so it
must be re-dispatched from this board, not resumed.

## Decisions recorded during the audit (D7, D9-D11, as of 13:22)

| ID | Decision | State |
| --- | --- | --- |
| D7 | **Proposed; owner asked for self-directed exploration (2026-10-05), explored, not executed.** The local line is re-imported by replaying unpublished commits onto branches off `origin/main`; old-history branches are never pushed; old worktrees retire after replay. **Findings (read-only, counts only, no refs written):** (1) The old published tip `a887103` is still in the object store and is an ancestor of every branch that carries unpublished work (only the 2026-09-19 `729afde` pointers and the older `p25`/`p14` branches are not descendants), so the replay range is `a887103..<tip>`. Its rewritten counterpart is `b96f4e2` (same commit message). (2) The sanitization delta between `a887103` and `b96f4e2` is 22 files and 48 distinct removed tokens. The unpublished range adds none of those tokens in any tree or commit message, and only 3 of its 116 touched files overlap the 22 files. Residual private-IP hits in old tips (8 files) are all inside those 22 files. So no new content needs value-level sanitization; the rewritten tree already carries the delta. (3) What remains is metadata: 134 of 136 commits carry the personal email as author and committer; replay must map it to the noreply address. (4) `git merge-tree --write-tree --merge-base=a887103 2406b58 <tip>` for 9 working-line and review tips (`58c9b93`, `3cb0343`, `4f0a07f`, `b505cba`, `9a76af9`, `1d4cfb5`, `6680442`, `502cc06`, `001eb15`) conflicts only in `AGENTS.md` (add/add, B7: both lines created it); local v3 `a02541b` merges clean. No conflict in `cmd/agentd/main.go` or `cmd/controller/config.go`. (5) A script-level replay needs no secret mapping file: use `git rebase --onto b96f4e2 a887103 <tip>`-style replay for code, then a mailmap pass. Plan and checklist drafts are being written by the Muse session in `muse-v3acc-20261005` (uncommitted). | Findings recorded; execution awaits the owner (replay creates new branches only, never pushes old history) |
| D8 | One writer per write surface. WP-01B has exactly one holder (stopped, lease retained); nobody else writes `internal/store`. | In force |
| D9 | **Owner-authorized 2026-10-05:** Astra may land the R5 specification on the local working line by cherry-picking `15e6f9d` and `69f5982` onto a new local branch off `58c9b93`, then rerunning the R5 probes. Verified present: `f622f6e` (acceptance) and `15e6f9d` exist; the working line `58c9b93` is not on any branch that contains `f622f6e`. Local line only, no push (B9); nothing else is authorized by this entry. | Authorized, not yet executed |
| D10 | **Owner-authorized 2026-10-05:** if the original WP-01B executor is confirmed unreachable, its lease on the 15 dirty `internal/store` files may be handed to one new executor. Conditions: the A1 amendment is accepted first, liveness is re-checked at handoff (old ACKs are not evidence), the 15 files and base `b505cba` are preserved as is, and exactly one writer holds the lease (D8). | Authorized, conditional; **void under D11** |
| D11 | **Owner decision 2026-10-05 ~13:00:** the old agent worktrees are artifacts of the earlier disorganized plan and may all be deleted; the multi-agent plan will be re-executed from this board. Consequences: the WP-01B lease (D8/D10) and the other worktree leases lapse with their worktrees; commits stayed on the branches at the time; the branches were deleted afterwards on the owner's further instruction and survive only in the backup bundle. Before any removal, a backup was written to the sibling directory `../codex-homelab-backup-20261005` (relative to the repo root): `all-refs.bundle` (every branch, verified), a `.patch` of every tracked/staged change, `.untracked.tar` of small untracked files, and `v3-artifacts/` (1.4 GB moved out of the v3 tree). The owner ran the forced removal of the dirty trees (the agent's was blocked by the permission classifier); a read-only Go module cache in the v3 tree needed its read-only attributes cleared first. | Done except one worktree: backup written, 23 worktrees and 37 branches removed, 4 and 4 remain (inventory in section 1) |
