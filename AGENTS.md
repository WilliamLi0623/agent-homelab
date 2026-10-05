# Agent instructions

Applies to every agent working in this repository. Rules here are distilled from
`SECURITY.md`, `docs/CURRENT_STATE.md` and the V3 reconciled plan. Read
`docs/CURRENT_STATE.md` first: it is the single source of truth for status, tasks,
blockers, decisions and ownership. If this file and the repository owner's own
instructions disagree, the owner's instructions win.

History warning: local branches created before 2026-10-05 are on the pre-rewrite
history and share no commit with `origin/main`. Never push or merge them; see B9 and
D7 in `docs/CURRENT_STATE.md`.

## Working mode

- Continue autonomously through every non-destructive step needed to meet the
  assigned acceptance criteria. Do not stop after intermediate commits and do not
  ask for approval for routine, reversible work.
- Stop and ask only for: an architectural decision, credentials or secrets, a
  destructive or irreversible action, production impact outside what you were
  authorized to do, a write surface owned by another agent, or a genuine block.
- Work on your own branch and worktree. Update only your own row in the agent
  board in `docs/CURRENT_STATE.md`, at meaningful checkpoints, not as a diary.
- Verify claims against Git, code and tests. Another agent's message, an old plan
  or a handoff note is not proof.

## Destructive and outward-facing actions

These need the owner's immediate, exact confirmation for that specific action.
Earlier approval of a different action does not carry over.

- Deleting or converting guests/templates, reclaiming a VMID, or deleting retained
  backups.
- Rewriting or force-pushing shared history, deleting remote branches, changing
  repository visibility, creating a release tag.
- Using any credential beyond the one the task names, including the Codex B account.
- Never run `git clean`, `git reset --hard`, `--force` or `--no-verify` against a
  worktree or branch you do not own. Never overwrite uncommitted work you did not
  write; inspect ownership first and prefer precise path operations.

## Worktree hygiene

- Before creating a worktree or branch, run `git worktree list` and read the agent
  board. If another worktree already targets the task, use it or ask; do not open a
  second one. Directory names are not evidence of content: trust `git worktree list`.
- Exactly one branch carries edits to `docs/CURRENT_STATE.md`; check its tip first and
  fast-forward to it rather than forking the board.
- Do not remove a worktree or branch that has uncommitted or unique commits, and never
  without the owner's confirmation (D4).

## Live infrastructure changes

For every live mutation: check the exact target identity and state, record durable
intent first, make one submission, read the result back, and reconcile UNKNOWN
outcomes before any retry. An unknown outcome is never permission to retry. Keep
V2 frozen; do not run its old allowlist against reused IDs.

## Software changes

- Add a failing regression test first, then the fix.
- Run `go vet ./...` and `go test ./... -count=1`. `internal/sessionruntime` needs
  `ssh-keygen` installed. UI changes also need the UI tests and build.
- Run the relevant Linux execution for Linux-only behavior. Windows results do not
  validate it. On the Proxmox host, `/tmp` is small; point `TMPDIR`, `GOTMPDIR` and
  `GOCACHE` at SSD-backed storage and do not delete existing files to make room.
- Review at integration boundaries (high-risk diffs, identity and token handling,
  restart and UNKNOWN semantics), not on every commit.
- Commit exact files only. Never commit caches, binaries, test artifacts or
  unrelated dirty files.
- Claim only what is proven. Distinguish historical evidence from fresh probes,
  leave unproven acceptance cells open, and do not describe parsed JWT claims as
  signature-verified.

## Public hygiene and secrets

This repository must stay free of anything `SECURITY.md` lists. Use documentation
values in docs and examples: `192.0.2.0/24`, `example.invalid`, `<user>`,
`pve-node`. Real hostnames, subnets and provider endpoints are deployment
configuration (environment variables), never source. Never print, log, persist or
paste credential values, one-time device codes or account emails; refer to them by
variable name. Run `scripts/check-public-hygiene.sh` before every commit and fix
what it reports.

## Coordination

- One implementation agent per write surface. Before starting, check the agent
  board; if two agents overlap, pause and let the orchestrator pick a canonical
  direction rather than expanding both.
- Finish by running the checks, committing, recording the commit hash in your row,
  and leaving the worktree clean where reasonable.
