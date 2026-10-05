# Agent dispatch prompts (round 2, 2026-10-05)

Round 1 (10:50-12:00) is superseded: its tasks either finished (`4f0a07f`, `2804283`,
`f0a34f5`, `6680442`) or were voided by D11. Its text is in Git history at `a794de4`.
This file holds the round-2 prompts for the plan in `docs/CURRENT_STATE.md` section 7.
Each prompt is self-contained, names one write surface, and is non-destructive.

## Dispatch log (round 2)

| Time (+08:00) | Agent / launch | Task | Result |
| --- | --- | --- | --- |
| 13:45-13:53 | codex-b, `codex exec -s workspace-write` with `--add-dir` for the main `.git`, Go cache and temp, network on | GOV-CI | `4937753`; awaiting codex-a review |
| 13:46-13:58, 13:59-14:02 | Muse, `claude -p` with the ccr router environment, `acceptEdits` and a Bash allow-list | V3-ACC | first run stopped mid-task without output; resumed with `--continue`; `1849196` |
| 13:46, 13:47 | Antigravity, `agy -p` (plan mode, then sandbox) | REV-R2 | stopped after one step both times: headless mode auto-denies shell commands (B11) |
| 13:49-13:53 | codex-b, `codex exec -s read-only` | REV-R2 round 1 | CHANGES_REQUESTED (three P1s), fixed in `4df1fb3` |
| 13:55-14:02 | codex-b, scratch workspace with temp writable | REV-R2 round 2 | CHANGES_REQUESTED (one new P1 and a test gate failure), fixed in `31ab5d2` |
| 14:08-14:10 | codex-b, two runs | REV-R2 round 3; V3-ACC review | APPROVE (two P2 follow-ups, fixed); CHANGES_REQUESTED on `1849196` |
| 14:09-14:24 | Muse, `claude -p --continue` (twice; the first ended on a text-only turn) | V3-ACC revision | `3345905`, all five blockers accepted |
| 14:26-14:28 | codex-b, `codex exec -s read-only` | V3-ACC re-review (`1849196..3345905`) | CHANGES_REQUESTED: P3, P5 evidence; new G5d ordering blocker |
| 14:29-14:35 | Muse, `claude -p --continue` (finished in one run) | V3-ACC revision round 3 | `4768d1b` |
| 14:36-14:38 | codex-b, `codex exec -s read-only` | V3-ACC review round 3 | APPROVE; merged into the carrier as `7423de4` |

Long prompts are passed as task files in the ignored `.worktrees/_inputs/<task>/TASK.md`,
because `ccr code` concatenates arguments through a shell.

Common preamble (prepend to every prompt):

> Read `AGENTS.md` and `docs/CURRENT_STATE.md` in your worktree first. Work only in your
> own worktree and branch. Do not push, merge, rebase, reset, clean, stash, remove
> worktrees or delete branches. Do not read from or write to other worktrees. Never
> print or persist credential values, private addresses or account emails. Run `bash
> scripts/check-public-hygiene.sh` before committing, commit exact files only, then
> report `TASK / BRANCH / BASE / COMMIT / FILES_CHANGED / TESTS_RUN / TEST_RESULTS /
> KNOWN_ISSUES` as your final message and stop.

## Now (no dependency on D7)

### codex-b: GOV-CI

Worktree `.worktrees/codex-b-gov-ci-20261005b`, branch `agent/codex-b-gov-ci-20261005b`,
base = the board carrier commit named in the dispatch. Write surface:
`.github/workflows/**` only.

1. Adopt `.github/workflows/ci.yml` and `.github/workflows/.gitleaksignore` from
   `refs/old/heads/agent/gov-ci-20261005` (`f0a34f5`, written by another agent). You are
   a non-author reviewer of that file: check it, then fix what is wrong.
2. Required: Go build, vet and `go test ./... -count=1` with `openssh-client`; UI
   `npm ci`, `npm test -- --run`, `npm run build`; gitleaks over the pushed range;
   `bash scripts/check-public-hygiene.sh`; on pull requests also `bash
   scripts/check-commit-identity.sh origin/${{ github.base_ref }}..HEAD` (fetch depth must
   allow it). Pin actions by SHA, `permissions: contents: read`, no secrets used. Choose
   the Go version deliberately (`go.mod` says 1.22; the last Linux pass used 1.24.7;
   local Windows uses 1.27.0) and say why. Trigger on `main` and pull requests only.
3. Run every workflow command you can locally and report results. If the network or a
   tool is unavailable, say exactly which step was not run.

### Muse: V3-ACC

Worktree `.worktrees/muse-v3acc-20261005b`, branch `agent/muse-v3acc-20261005b`, base =
board carrier commit. Write surface: `docs/migration/v3-acceptance-2026-10-05.md` only.

Map every acceptance item of the V3 plan (phases P0-P30 from
`deploy/bootstrap/v3/Invoke-V3Migration.ps1 -ShowPlan`, the gates in
`docs/deployment.md`, and the acceptance table in
`docs/superpowers/plans/2026-10-01-v3-reconciled-execution.md`) to evidence in this
tree. Mark each PROVEN (fresh, reproducible reference), HISTORICAL (recorded evidence,
not re-run) or OPEN, with a file and section or commit reference for every claim. Your
earlier draft is read-only input at `../_inputs/muse-v3acc/docs/migration/` (relative to
your worktree); verify every claim it makes before reusing it. Do not claim anything you
did not find.

### Antigravity: REV-R2 (read-only review), reassigned to codex-b

Reassigned to codex-b because headless Antigravity cannot run commands (see the log).
No worktree; read-only in the carrier worktree. Review the exact range
`a794de4..<carrier commit>` as a non-author. Focus: is `AGENTS.md` consistent with
`SECURITY.md`, `docs/CURRENT_STATE.md` and the code; do `scripts/check-public-hygiene.sh`
and `scripts/check-commit-identity.sh` work and can they be bypassed or misfire; does
`deploy/worker/Prepare-AgentRuntime.ps1` now fail closed; are any statements in
`docs/CURRENT_STATE.md` false against `git worktree list`, `git branch` and the files.
Do not edit anything. Final message: `REVIEW_TARGET / VERDICT / BLOCKING / NON_BLOCKING /
TEST_GAPS / SECURITY_OR_CORRECTNESS_NOTES / SUGGESTED_NEXT_ACTION`.

### codex-a (ChatGPT desktop, owner pastes): GOV-CI review

After codex-b reports a commit: review that exact commit of `.github/workflows/**`
read-only as a non-author, with the same checklist as GOV-CI above. Final message in the
review format from `AGENTS.md`.

## After the owner approves D7

### Claude: replay operator (GOV-SYNC)

New branches `replay/*` off the board carrier. Replay `a887103..<tip>` for the approved
tips in topological order, mapping author and committer to the approved noreply
identity, keeping dates and messages, adding `Replayed-from: <old-sha>`. Stop on any
conflict other than `AGENTS.md`. Gates: per-commit patch equivalence; hygiene of every
replayed tree and message; `scripts/check-commit-identity.sh` over each replay range.

### codex-b: replay verification

Read-only, non-author. For every replayed commit, compare its diff with the original
(`git patch-id` or `git range-diff`), list any difference, run the hygiene and identity
checks, and run `go vet`/`go test` at the replayed working-line tip.

### Claude: WP-01A-A2

On the replayed spec: close C6 (`ReconcileLost` must not free a VMID before the network
checkpoint is settled) and C8 (no device login admission for an ACTIVE epoch with a
bound thread), each with an executable negative control. Then request the third
exact-SHA review (codex-a).

### Antigravity: B13-ADJ

At the replayed deployed-source commit, rerun the deterministic WP-00A/B probes from the
recovery evidence on Windows and Linux, read-only on infrastructure. Verdict per finding
(stale STOP while guest RUNNING; expired credential writer admitted).
