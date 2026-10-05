# Agent dispatch prompts (2026-10-05)

> **Status at 12:00:** the second-Codex tasks (A1 review, WP-05V, GOV-CI) and
> Antigravity WP-03V are DONE (`4f0a07f`, `2804283`, `f0a34f5`, `6680442`); do not
> re-dispatch them. The Muse prompt below is retired: the owner-run governor session
> already covers V3-ACC (see `docs/CURRENT_STATE.md`, agent board). The Claude A1 prompt
> now continues as A2 (C6/C8 fixes) in `.worktrees/claude-a2-c6-c8-20261005`. D9 and D10
> are still unexecuted. This file is a historical record, not a task list.

Ready-to-paste task prompts for the plan in `docs/CURRENT_STATE.md` section 5. Dispatch
status (2026-10-05 11:40): Antigravity WP-03V DONE (`6680442`). Second Codex (Codex B account via
`CODEX_HOME` set to the `.codex-b` directory) STARTED headless with `codex exec` in worktree
`codex-b-review-20261005` for A1 review only; GOV-CI is NOT assigned to it because a live
writer already has uncommitted `.github/` in `codex-homelab-gov-ci-20261005`. Muse Spark STARTED headless with
`ccr code -p` in `muse-v3acc-20261005`; its executor claim is unverified until it reports (B11). Both were
launched headless because the Terminal app cannot be typed into by computer use and the app
terminal's shell integration is broken. Results are unobserved until a commit appears. Claude A1 is owned by its own session. Each prompt is non-destructive and names one write surface.

Common preamble for every agent: read `AGENTS.md` and `docs/CURRENT_STATE.md` first
(local-line agents also read `docs/execution/`). Work only in your own worktree and
branch. Do not push, merge across histories (B9), run `git clean`/`reset --hard`, use
credentials, or touch another agent's write surface. Commit exact files only and record
the hash in your row of the agent board.

## Antigravity - WP-03V

Worktree `codex-homelab-antigravity`, branch `agent/antigravity`. Write only
`docs/agents/verification/2026-10-05-wp03-linux-revalidation.md`. Run the fake App
Server package tests and the race detector on Linux at exact commit `babe273`; report
the commands, commit, and PASS/FAIL counts, or the exact channel failure. No runtime
mutation, no lease changes. Hand off for non-author review.

## Second Codex - A1 review, WP-05V, GOV-CI

1. Review the WP-01A-A1 amendment at the exact SHA of
   `claude/wp01a-r5-a1-amendment-20261005` against findings C1, C3, C6, C8 in
   `agent/sol-r5-c1-c8-review-20261005`. Read-only; write a review record with
   APPROVE or CHANGES_REQUESTED and counterexamples. You are not the author.
2. Verify startup preflight at `4ec39ab`: tests and `go vet` on the exact source plus
   integration-conflict evidence. Read-only on that tree.
3. GOV-CI: on a new branch off `origin/main`, add `.github/workflows/` only: Go build,
   vet, test (install `openssh-client`), UI test and build, secret scan. No source or
   docs changes.
Do not touch `internal/store` (WP-01B has one holder).

## Muse Spark - V3-ACC and housekeeping proposals

New docs-only branch off `origin/main`; write only `docs/migration/**`.
1. V3-ACC: map each original V3 acceptance cell to recorded evidence and mark PROVEN,
   HISTORICAL or OPEN, with a commit/test/doc reference for every claim.
2. Draft, as a proposal only and never run against old history, the D7 replay plan and a
   worktree-retirement checklist matching section 1 of `docs/CURRENT_STATE.md`.
Before starting, state which executor and interface you run in (B11).

## Claude - WP-01A-A1

Continue in `.claude/worktrees/wp01b-security-sync-dispatch-e6c861`
(`claude/wp01a-r5-a1-amendment-20261005`). Deliver clauses and executable negative
controls for C1, C3, C6, C8, then request the exact-SHA review above.

## Astra - D9 (R5 spec cherry-pick), owner-authorized

On a NEW local branch off working line `58c9b93`, cherry-pick `15e6f9d` then `69f5982`
(`docs/superpowers/specs/2026-09-30-p28-linux-multi-backend-codex-session-control-plane-design.md`
must be 913 lines afterwards, matching `69f5982`), then rerun the recorded R5 probes.
Local line only: no push, no merge into another agent's branch, no history rewrite. Stop
and report on any conflict or probe failure instead of resolving it by editing the spec.

## WP-01B executor - D10 (conditional lease handoff), owner-authorized

Applies only if the original executor (`/root/wp01b_store`, tree
`codex-homelab-sol-wp01b-20261005`) is confirmed unreachable. Preconditions, all
required: A1 amendment accepted; liveness re-checked now (an old ACK is not evidence);
exactly one new writer. The new executor adopts the existing tree in place via lease
handoff and keeps base `b505cba` plus the 15 dirty `internal/store` files untouched until
its first checkpoint. Never copy, reset, clean or stash the tree.
