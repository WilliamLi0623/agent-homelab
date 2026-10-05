# Agent dispatch prompts (2026-10-05)

Ready-to-paste task prompts for the plan in `docs/CURRENT_STATE.md` section 5. Dispatch
status (2026-10-05): Antigravity WP-03V SENT through its desktop window; result not yet
observed. Second Codex NOT SENT: the open Codex thread was mid-run and could not be
identified, so nothing was typed into it. Muse Spark NOT SENT: no executor window found
(B11). Claude A1 is already owned by its own session. Each prompt is non-destructive and names one write surface.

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
