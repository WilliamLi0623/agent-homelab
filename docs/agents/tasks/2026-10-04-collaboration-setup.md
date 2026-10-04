# Three-agent collaboration setup

This task reference records the isolated setup branch and proposed role layout. It does not authorize moving an active implementation, integrating the setup commit, or restarting infrastructure.

## Repository and worktrees

The common Git repository is `C:\Users\<user>\Documents\Codex\2026-09-19\g\work\codex-homelab`. The initial setup base is `0897e44f26c55c5f8a05307b132dce8d7046f4a7` on the existing P28 implementation branch.

| Tree | Branch/status at inspection | Ownership |
| --- | --- | --- |
| `codex-homelab` | `main` at `729afde92fdf267885c140fa18aa0afaafc9fe6a`, tracked files clean | Canonical repository; human integration only |
| `codex-homelab/.worktrees/codex-homelab-v3` | Active `codex-homelab-v3`, dirty | Existing implementation owner; not adopted or relocated |
| `codex-homelab/.worktrees/responses-bridge-task2` | `p25-task2-responses-bridge` | Existing tree preserved; not repurposed |
| `codex-homelab/.worktrees/responses-bridge-task2-v3` | `p25-task2-responses-bridge-v3` | Existing tree preserved; not repurposed |
| `codex-homelab-chatgpt` | `agent/chatgpt-protocol-20261004`, based on the SHA above | ChatGPT-owned setup tree; newly created |
| `codex-homelab/.worktrees/codex-homelab-claude` | `claude/p28-task4-live-acceptance`, created from `a02541b` after g9 reached READY | Claude; per-task branch for the P28 continuation |
| `codex-homelab/.worktrees/codex-homelab-antigravity` | `antigravity-verification` at the setup base; discovered during setup | Existing Antigravity tree, preserved; do not create a duplicate |

Paths are relative to `C:\Users\<user>\Documents\Codex\2026-09-19\g\work` in this table. The current active P28 branch is ahead of the older main baseline; setup does not merge or copy product code into main. No role may mistake main's old HEAD for current production/P28 evidence.

The App-native worktree tool returned `Not a git repository` for the calling task's outer directory. Git created only the ChatGPT tree with a fresh task branch; no existing dirty file was copied, stashed, reset, cleaned, or committed.

## Instruction wiring

Root [AGENTS.md](../../../AGENTS.md) is the shared execution contract; [CLAUDE.md](../../../CLAUDE.md) contains only its import. Codex reads AGENTS.md directly and needs no duplicated repository-specific default/model configuration. Antigravity must read AGENTS.md explicitly at task start if its installed version does not auto-load it; automatic loading is not assumed verified.

No repository-local instruction, CONTRIBUTING file, or agent-specific configuration was found in the inspected committed base. Existing home-level Codex rules were inspected and left unchanged. The canonical rules preserve Controller ownership, UNKNOWN safety, P28 identity boundaries and gates, current storage/VMID decisions, and immediate destructive-action confirmation.

Antigravity's tree appeared while this task was running. Its untracked AGENTS.md contains the user-level Codex rules, and it also has untracked `.agents/` and `.gocache-antigravity/`. All were preserved. Before integrating the setup commit there, its owner must back up/reconcile the local AGENTS.md rather than overwrite it or let cherry-pick clobber it. Existing useful safety rules agree with the shared protocol; per-user model/routing defaults need not be copied into the cross-tool canonical contract. At the time this collaboration setup was created, the active P28 branch had already advanced independently beyond the setup base (observed at `94e7223`); this setup remains based on the fixed earlier SHA and is not a review of those later changes.

## Setup validation evidence

Source checks validate the isolated base, not a new live deployment; no runtime/browser/E2E behavior changes in this setup. Claude import loading and Antigravity instruction loading require checks in their actual tools and are not implied by a file existing.

- Windows `go test ./... -count=1`: PASS, all packages exited 0. Linux-specific cases may skip; no Linux/E2E claim is made.
- Windows `go vet ./...` and `go build ./cmd/...`: both exited 0. Build emitted a nonfatal module stat-cache access-denied warning; it is not concealed or classified as a test failure.
- `npm --prefix ui ci --no-audit --no-fund --ignore-scripts`: FAILED with `ENOTCACHED` under restricted cache-only networking, plus EPERM cleanup/log warnings. UI tests/build were not run. Script names and TypeScript build wiring were verified in `ui/package.json`; this is not runtime validation. Partial generated dependencies remain only in the new ChatGPT tree, untracked/ignored; no cleanup occurred.
- The protocol's core commands, relative links, required handoff fields, import target, and whitespace are checked before commit. No root instruction override or conflicting repository-local instruction exists in the base. User-level Codex rules remain unchanged.

The new AGENTS.md passes the quick setup checklist: command/tooling sources, lockfile setup, project-specific corrective guidance, identity/UNKNOWN conventions, root-vs-per-task scope, and pointer wiring are present. This does not establish actual tool loading for Claude or Antigravity; those checks remain explicitly manual.

## Human integration boundary

The human selects the integration target and reviews the setup commit before cherry-picking or merging. Other agents do not create their trees by reusing the active dirty P28 tree.

Agent trees live under the repository's `.worktrees/` directory, one per-task branch each (not a generic long-lived agent branch). Claude's P28 tree was created this way only after the active operation reached a safe checkpoint:

```powershell
git -C 'C:\Users\<user>\Documents\Codex\2026-09-19\g\work\codex-homelab' worktree add -b claude/p28-task4-live-acceptance 'C:\Users\<user>\Documents\Codex\2026-09-19\g\work\codex-homelab\.worktrees\codex-homelab-claude' APPROVED_BASE_SHA
```

`APPROVED_BASE_SHA` is the human-selected immutable base, not a literal argument; the protocol commit is then integrated with normal Git. Never relocate an agent while an operation is active. No Antigravity creation command is needed: its separate tree already exists.

Claude can check `/context` in its own tree to verify CLAUDE.md and AGENTS.md loaded. Antigravity can quote the unique repository rule that UNKNOWN requires reconciliation, together with its loaded source path; when automatic loading is unavailable, explicitly read the canonical file before operating.
