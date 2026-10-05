# Current state (canonical)

Updated 2026-10-05 by codex-a, successor board carrier (branch
`claude/repo-status-audit-da0af8`, worktree `.claude/worktrees/worktree-status-review-57e543`).
Fresh local checks: worktree/ref inventory, clean board and GOV-CI trees, noreply
configuration, identity counts, replay parent/date/trailer/patch equivalence,
target-history objects against existing cleanup rules, and external backup hashes
and Git integrity. Review verdicts and prior owner actions below are attributed to
the owner-provided handover. Historical test results were not rerun for this docs
update. Remote-tracking refs are local observations, not a fresh GitHub query.
Git, code and live evidence win over this file. Earlier audit details remain in
[worktree audit](migration/worktree-audit-2026-10-05.md).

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
- **Where the work is.** D7 was approved in principle. Its uncleaned draft has 29
  `replay/*` branches and 122 commits on `b96f4e2` in an isolated clone, now also
  preserved outside the repository. Patch IDs, parent mapping, dates and trailers
  were verified here. Content cleanup and codex-b independent review remain gates
  before adoption. No product implementation lease is active (D11 reset).
- **Published tip is healthy.** At `a794de4` (same code as `2406b58`), Windows, Go
  1.27.0, 13:35: `go vet ./...` clean; `go test ./... -count=1` passed 23 packages and
  failed 4 only because `GOTMPDIR` pointed at a path with spaces; those 4
  (`agentd`, `codexrouting`, `muse`, `sessionruntime`) pass when rerun with the default
  temp directory, so 27/27 pass. At the carrier tip `970e667` (14:12) one full run with
  the default temp directory: `go build`, `go vet` clean, 27/27 packages pass. Earlier
  Linux container pass at `2406b58` (Go 1.24.7). UI 25 tests and build pass in codex-b's
  GOV-CI run. Not re-run here: Linux, race.
- **Handover result.** B15 configuration is fixed; existing commits still need
  remapping. B16 is closed. GOV-CI has codex-a APPROVE (owner handover, 15:00).
  B11 allow-rules are owner-only. D7's earlier claim that B1 values never return is
  withdrawn: the replay restores some of those values and must be cleaned.

## 2. Repository reality

### 2.1 Three lines

| Line | Where | Tip | Reality |
| --- | --- | --- | --- |
| Published | `origin/main` = `origin/codex-homelab-v3` (local tracking refs) | `2406b58` (269 commits) | First rewrite completed; B14 residuals remain. Repository private per handover. Merged PR #1 branch deleted per handover and absent from local tracking refs. |
| Board line | `claude/repo-status-audit-da0af8` (this carrier) | handover `ec59d6c` + this docs update | Unpushed. The 35 commits in `origin/main..ec59d6c` have non-noreply author/committer identities. Current repo configuration is noreply; B15 still gates publication. |
| Pre-rewrite | backup bundle, imported as `refs/old/heads/*` (41 refs, 13:30) | working line `58c9b93` and descendants | Shares no commit with the published line. 136+ commits of real work (R1-R5 design, A1, reviews, WP-01B draft, fixtures, preflight, `docs/execution/` board), SSH-signed, 134/136 with the personal email. Never push, merge or base work on it. |

The old published tip `a887103` and its rewritten twin `b96f4e2` (same message, same
date) are the anchor for the replay (D7). The R5 spec exists in two variants on the
pre-rewrite line (B12): 269 lines on the working line, 913 at `69f5982`, 1109 with A1 at
`3cb0343`; the published line has 267.

### 2.2 Worktrees (handover recheck: three)

| Worktree | Branch @ tip | Line | Status / action |
| --- | --- | --- | --- |
| root checkout | `main` @ `729afde` | pre-rewrite (V2-era) | Retained; not a write surface. Never use as a base or rewrite it as published main. Preserve quarantined/untracked material. |
| `.claude/worktrees/worktree-status-review-57e543` | `claude/repo-status-audit-da0af8` @ handover `ec59d6c` | board | Clean before this update; codex-a now owns board and integration. |
| `.worktrees/codex-b-gov-ci-20261005b` | `agent/codex-b-gov-ci-20261005b` @ `4937753` | board-derived | Clean; implementation done, review approved per handover; hosted CI pending. |

Retired worktrees `worktree-check-multi-agent-plan-fbe9bf`,
`codex-homelab-claude` and `muse-v3acc-20261005b` and their four retired local
branches are absent. Only the three branches above remain under `refs/heads/`.
The 29 replay refs are in the external isolated clone, not this shared repository.

### 2.3 Desktop sessions

The owner handover reports ten stale or duplicate sessions archived. This app's
available session list shows the successor chat and no competing homelab chat.
That is a visibility check, not an independent archive-history audit. B16 is closed;
no additional session or worktree deletion is authorized here.

### 2.4 Backup

`../codex-homelab-backup-20261005` relative to the repository root (sibling directory):
`all-refs.bundle` (41 branch tips, `git bundle verify` OK at 13:30), one `.patch`,
`.status.txt`, `.untracked.lst` and `.untracked.tar` per formerly dirty tree, the 1.4 GB
`v3-artifacts/`, and two old binaries. The WP-01B store draft exists only here
(`codex-homelab-sol-wp01b-20261005.patch` and `.untracked.tar` over `b505cba`). Restore a
branch with `git fetch <backup>/all-refs.bundle refs/heads/<name>:refs/heads/<name>`.
Never delete or move it without the owner's immediate confirmation. Preserve all
41 `refs/old/heads/*` refs; cleanup approval does not authorize deleting them.

Handover preservation: `replay-handover-20261005-codex-a/` inside that same backup
directory contains the replay clone, replay map/script, cleanup rules and supporting
map. All 538 copied files match source SHA-256 hashes; the copy passes
`git fsck --full --no-reflogs`. The original bundle also passes `git bundle verify`.
These contain sensitive history and remain outside the repository. They are local
recovery artifacts, not the fresh remote-tip bundle required before force-push.
Temporary originals were not changed or deleted.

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
| V3 | P29 release CI | OPEN (V3-ACC) | GOV-CI `4937753` approved by codex-a per handover; hosted PR and manual runs still required |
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
| Gov | GOV-CI | APPROVED; hosted validation pending | `4937753`; codex-a APPROVE at 15:00 per owner handover |
| Gov | GOV-SYNC (D7) | REPLAY DRAFT VERIFIED; CLEANUP AWAITS EXACT CONFIRMATION | 29 branches / 122 commits; content cleanup and independent review remain |

**We are here:** layer 3, WP-01A amendment (A2 must fix C6 and C8), blocked one step
earlier on GOV-SYNC: the amendment, the store draft and the reviews must first be
cleaned and independently verified before adoption (D7). GOV-CI review and V3-ACC
are complete; hosted CI and product work remain behind their stated gates.

### 3.3 What remains, in order

1. Record completed owner actions, freeze the cleanup ref/SHA manifest and obtain
   immediate confirmation for the exact local rewrite (section 8).
2. Clean published, board, GOV-CI and 29 replay histories in an isolated clone;
   verify every mapped commit/content/identity, then codex-b independently reviews.
   Publication needs separate confirmation and a fresh verified remote-tip bundle.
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
| GOV-SYNC | D7 replay and cleanup | CLEANUP AWAITS EXACT CONFIRMATION | B14, B15 | Draft: 29 branches, 122/122 patch IDs, parent/date/trailer mappings pass. Handover scope: 427 unique commits, 1,707 blobs; 137 match the existing nine cleanup rules. Clean restored B1 and residual B14 values plus personal emails; obtain codex-b independent review before adoption. |
| GOV-CI | Hosted CI | APPROVED: `4937753` (codex-a, 15:00, owner handover) | B14/B15 cleanup; exact outward-action confirmations | No blocking finding reported. Follow-ups: recovery when force-push makes `github.event.before` unavailable; Go 1.22 untested; prove secret and bad-identity negative controls are rejected. Existing Windows checks remain historical evidence. Before merge: successful hosted PR and manual runs, with actual scan ranges recorded. |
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
| **B9** | history divergence | unpublished product work | Original pre-rewrite and published lines share no commit. A 29-branch draft replay now exists externally, but content cleanup and independent review remain incomplete. | D7 cleanup and verification before adoption; push nothing uncleaned and never merge old history. | Owner / replay operator |
| **B15** | identity leak | every push | Fresh check: repo `user.email` is noreply. Before this docs update, `origin/main..ec59d6c` has 35 and `origin/main..4937753` has 23 non-noreply author/committer commits (overlapping ranges). Published history and 122 new replay commits have noreply metadata. | Configuration fixed; existing commits still need owner-confirmed remapping. Scan messages and metadata; run identity guard before each push. | Owner / replay operator |
| **B14** | security residual | published history, D7 | Tree fixes exist, but full target-history inspection finds 137 blobs matching the nine cleanup rules. Replay restores B1 private subnet, host name and personal path variants. The earlier narrow preview was incomplete. | Cleanup approved in principle; exact ref/SHA confirmation still required. Clean all reachable trees/messages and email identities, then independently verify. GitHub cache removal is a separate owner action. | Owner / replay operator |
| B12 | spec divergence | A2, WP-01B/C | R5 spec variants 269/913/1109 lines; two acceptance records (`b99a4df`, `f622f6e`). | Resolved by the D7 replay order (R5 + A1 on top of the working line), then rerun the R5 probes. | Replay operator |
| B13 | review conflict | WP-00A/B, B-03 | Claude APPROVE (`853c864`, `502cc06`) vs Codex `1d4cfb5` CHANGES_REQUESTED with failing probes (stale STOP while guest RUNNING; expired credential writer admitted). | B13-ADJ after D7. | Reviewers |
| B16 | duplicate work | coordination | CLOSED. Retired worktrees/branches are absent; owner handover reports ten sessions archived. No competing visible homelab chat in app listing. | No further cleanup. Only codex-a on this carrier writes the board. | Orchestrator |
| B4 | missing validation | release | No hosted CI. | GOV-CI. | codex-b |
| B5 | external dependency | P28-T6 | Codex B credential use inside the product needs owner authorization (separate from using the codex-b CLI as a development agent). | Owner approval before any use. | Owner |
| B8 | deployment gate | worker image, Controller redeploy | Provider host and Proxmox host are configuration, not source: set `CODEX_CCH_HOSTS`, `CODEX_CCH_ROUTE_BASE_URL`, and `PROXMOX_HOST` for `deploy/worker/Prepare-AgentRuntime.ps1`. | Set before deploying a build from the sanitized line. | Runtime operator |
| B1 | security | publication | First rewrite published 2026-10-05; old objects may remain through clones and PR refs. D7 restores some removed values. | Include restored values in second cleanup; owner requests GitHub cache removal after verified publication. Preserve backups and old refs. | Owner |
| B11 | agent availability | routing | Antigravity headless command execution and the attempted allow-rule change were blocked. Owner handover assigns settings changes to the owner. | Owner adds narrowly scoped allow-rules or uses desktop. No agent edits permissions here; runtime work awaits capability verification. | Owner |

Closed this round: B2, B3 (earlier), B6 (D11 removed the dirty trees, backup holds their
changes), B7 (pre-rewrite `AGENTS.md` and the ChatGPT tree's edits folded into
`AGENTS.md`), B10 (one board; `docs/execution/` is frozen in the bundle), B16 (duplicate cleanup).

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
| D7 | Owner approved replay plus identity remap (14:45 per handover). Draft: 29 branches / 122 commits onto `b96f4e2`, preserved dates and source trailers; patch/parent mappings verified. Correction: replay DOES restore B1 values; do not push it. Clean published, board, GOV-CI and replay histories together; preserve old root main, old refs and backups. | Approved in principle; exact local rewrite confirmation, sanitization and independent verification pending |
| D8 | One writer per write surface. | In force |
| D9, D10 | R5 cherry-pick on the old line; WP-01B lease handoff. | Superseded by D11/D7 |
| D11 | Old agent worktrees and branches removed after a verified backup; leases void; plan re-executed from this board. | Done |
| D12 | Board carrier remains `claude/repo-status-audit-da0af8`; codex-a succeeds Claude as orchestrator. | In force (owner handover, 2026-10-05) |
| D13 | Round-2 multi-agent plan (section 7): work that does not depend on D7 starts now; the critical path waits for D7. | In force (orchestrator, owner request 13:25) |

Full D7/D9-D11 text: [worktree audit record](migration/worktree-audit-2026-10-05.md).

## 7. Multi-agent plan (round 2, 2026-10-05)

### 7.1 Roster

| Agent | Launch | Best at | Lane |
| --- | --- | --- | --- |
| codex-a orchestrator (this chat) | ChatGPT desktop | board, integration, replay after exact approval | board; GOV-SYNC; later A2; cannot independently review its own changes |
| Read-only subagents | configured tools; prefer Luna | medium scans/checks, high judgment reviews (owner handover) | no writes or commits; bounded Web reasoning must be verified locally |
| codex-b | `$env:CODEX_HOME = "$HOME\.codex-b"` then `codex exec -C <worktree>` | code, CI, Go tests | GOV-CI now; later replay verification, WP-01B/C/D single writer |
| Non-author reviewer | assigned by orchestrator | exact-SHA review | GOV-CI review already completed by codex-a; A2 and WP-01R reviewers must be different from their authors |
| Antigravity | `agy -p` (or desktop) | runtime, Linux/PVE verification | desktop or owner-permitted headless only (B11); later B13-ADJ, WP-03V review, WP-01E dry-run, WP-01F deploy (owner-gated) |
| Muse | `ccr code -p` (Claude Code harness, Muse Spark model) | long-form evidence and docs | V3-ACC now; later P30 docs |

### 7.2 Write surfaces (no overlap)

| Surface | Owner |
| --- | --- |
| `docs/CURRENT_STATE.md`, `AGENTS.md`, `SECURITY.md`, `CLAUDE.md`, `GEMINI.md`, `.github/pull_request_template.md`, `scripts/check-*.sh`, `scripts/test-check-scripts.sh`, `.gitignore`, `.gitattributes`, `docs/migration/agent-dispatch-*.md`, `docs/migration/worktree-audit-*.md`, `docs/migration/history-cleanup-*.md` | codex-a orchestrator |
| `.github/workflows/**`, `.gitleaksignore` | codex-b (GOV-CI / post-rewrite fingerprints) |
| `docs/migration/v3-acceptance-2026-10-05.md` | Muse (V3-ACC) |
| review records returned as task output (not committed) | Antigravity, codex-a |
| replay branches `replay/*` | single replay operator, after D7 |
| P28 design spec | A2 author, after D7 |
| `internal/store/**` | WP-01B single writer, after A2 acceptance |

### 7.3 Sequence

- **Now:** V3-ACC and REV-R2 DONE; GOV-CI APPROVED per handover. codex-a
  updates the board, preserves inputs and prepares the exact rewrite request.
- **After exact confirmation:** isolated cleanup and verification (codex-a) ->
  independent history/replay review (codex-b) -> separately confirmed publication
  and hosted GOV-CI PR/manual runs.
- **Critical path:** verified replay -> A2 (C6, C8) || B13-ADJ -> third exact-SHA
  non-author review -> owner acceptance. codex-a cannot review an A2 it authors.
- **Then:** WP-01B -> WP-01C -> WP-01D (serialized with WP-04) -> WP-01R
  non-author review -> WP-01E dry-run -> WP-01F owner-approved deployment.
- **Then:** P28 T4/T5 onwards; remaining V3-ACC OPEN items and hosted CI before release.

Dispatch prompts: [agent-dispatch-2026-10-05.md](migration/agent-dispatch-2026-10-05.md).

### 7.4 Agent board

Only the orchestrator edits this table; agents report their result and the orchestrator verifies it before updating the row.

| Agent | Task | State | Worktree / branch | Last deliverable |
| --- | --- | --- | --- | --- |
| Claude orchestrator | handover | DONE; ownership transferred by owner | former board carrier | input `ec59d6c`; uncleaned replay preserved externally |
| codex-b | GOV-CI; next independent cleanup review | Implementation DONE; codex-a APPROVE per handover | `.worktrees/codex-b-gov-ci-20261005b` / `agent/codex-b-gov-ci-20261005b`, clean | `4937753`; hosted CI and fingerprint updates pending |
| codex-b (review runs) | REV-R2; V3-ACC | DONE: REV-R2 round 3 APPROVE 14:10; V3-ACC round 3 APPROVE 14:38 (handover) | read-only/scratch | task board verdicts |
| Muse | V3-ACC | DONE, approved and merged | worktree/branch retired, verified absent | `4768d1b`, merged `7423de4` |
| Antigravity | runtime / future B13-ADJ | BLOCKED B11; owner adds allow-rules or uses desktop | no runtime lease | no new verification; historical WP-03V `6680442` |
| codex-a | orchestration, GOV-SYNC; GOV-CI review completed | ACTIVE; rewrite awaits exact confirmation | `worktree-status-review-57e543` / `claude/repo-status-audit-da0af8` | GOV-CI APPROVE per handover; fresh 122/122 replay checks and external backup; this update |

Task files for the dispatched runs are in the ignored `.worktrees/_inputs/<task>/TASK.md`.

## 8. Owner actions and results (exact confirmation per gated action)

Completed per owner handover, with fresh local checks as identified above:

1. **D7:** approved in principle at 14:45. Draft replay completed; fresh patch,
   parent/date/trailer and metadata checks pass. Content remains uncleaned.
2. **B15:** repository noreply configuration fixed; old commits not remapped.
3. **B16:** ten sessions archived per handover; three worktrees and four local
   branches removed, verified absent. Merged PR #1 remote branch deleted per
   handover; remote was not queried again here.
4. **B14:** second cleanup and GitHub cache request approved in principle.
   The previous operator's classifier blocked rewriting; no rewrite performed.
5. **GOV-CI:** codex-a APPROVE at 15:00 per handover. Board PR/CI publication
   previously approved in principle; no current push/PR/dispatch occurred.
6. **B11:** previous allow-rule change blocked; owner will add it or use desktop.

Next, separate exact confirmation gates:

- **Local rewrite:** approve the frozen 32-ref/full-SHA manifest: published main
  represented by `pub/main` in an isolated clone, this board, GOV-CI and 29
  `replay/*`. Replace B14/restored B1 values and personal emails across reachable
  history; remove invalidated signatures. Old root main, old refs, backups and
  remote are outside this rewrite.
- **Local adoption:** after validation and codex-b review, confirm exact old/new
  shared refs and updates to affected clean worktrees.
- **Publication:** after separate confirmation, query remote tips, create/verify
  a fresh bundle covering them, then atomically push only main and v3 with explicit
  full-SHA leases. Current local expected remote tip:
  `2406b584aa8e5f4e8fa8fac43829967e6481f713`. Any drift stops execution.
- **Board PR / GOV-CI:** separately confirm board push/PR, GOV-CI publication/PR and
  manual workflow dispatch. Require green PR/manual runs and safe negative
  controls. codex-b updates `.gitleaksignore` with the reviewed rewrite map.
- **GitHub cache:** owner submits cleanup request including PR #1 references;
  force-push alone cannot prove old objects unreachable.
- Unchanged: B5 product credential use, release tag and runtime deployment gates.

See [cleanup preparation](migration/history-cleanup-preparation-2026-10-05.md).
