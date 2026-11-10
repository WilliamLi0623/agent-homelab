# Owner decisions of 2026-11-10 (CI rerun, window residue, backend, verifier, template inputs, W11 residual, A31, retirement)

Status: DECISION RECORD, documentation only. It records the owner's replies of
2026-11-10 and the orchestrator's choices where the owner delegated one. It
closes no gate and no acceptance cell, and A01/C-01 stays **OPEN**. Each row
covers only what it states; "Not covered" is as binding as "Covered".

On 2026-11-10 the orchestrator put eight numbered items to the owner in the
order of the owner queue of the
[2026-11-10 checkpoint](../CURRENT_STATE.md). The owner answered each item by
number in one message. The replies are quoted in the original and paraphrased.

## The eight replies

| # | Item as put to the owner | Reply | Covered | Not covered |
| --- | --- | --- | --- | --- |
| 1 | Restore GitHub Actions | "重跑" (rerun) | Running CI again: `main` first, because seven merges had no CI result, then the open pull requests one at a time. | Any merge without a successful run on the exact head commit. Branch protection, which the API still reports as unavailable for the account. |
| 2 | Confirm removal of the `net0` that the UNKNOWN firewall window left on the rehearsal guest | "确认" (confirmed) | One removal of that one device from `<rehearsal-guest>`: durable intent first, a guard that the configuration is exactly the recorded residue, one submission, a read-back, and no retry on an unexpected result. The owner runs a command block the orchestrator prepared. | Any other change to the guest, the bridge or the firewall; deleting the window's marker or evidence directory; a new window. |
| 3 | Keep the nf_tables `iptables` alternative on the host, or return to the legacy backend after the window | "nftables" | The host stays on the nf_tables alternative that the owner selected (and logged) before the third window attempt. The window tool and the documents keep assuming it; a legacy backend remains a refusal before any change. | Any firewall setting. |
| 4 | Name the verifier for the S0-L and S3 stages | "自行确认" (decide it yourself) | Delegation of the choice to the orchestrator. The choice is in "Verifier for S0-L and S3" below. | Verifier acceptance of anything. The S0-R result, which stays not accepted by its verifier. |
| 5 | Template rebuild inputs: harness versions, the source of tmux and Git, egress for the build container | "用最新的，可以出网" (use the latest; egress is allowed) | See "Template rebuild inputs" below. | Building, backing up, replacing or converting the template: each step keeps its own exact confirmation ([plan](../provisioning/template-3900-rebuild-plan.md)). |
| 6 | Choose a W11 admission option, or explicitly accept the residual; the item blocks L0 | "明确接受" (explicitly accepted) | See "W11 residual" below. | Closing W11, A01 or C-01; selecting or deploying an admission design; the other evidence the L0 gate needs. |
| 7 | The identity for the A31 `pvesh` observation, and the helper installation for the formal A05 receipt | "自行确认" (decide it yourself) | Delegation of the identity choice; see "A31 identity" below. | The helper installation is a live change on the host. The orchestrator does not read this reply as authority to perform it: it stays an owner-run step on the next reviewed command sheet unless the owner says otherwise. |
| 8 | Approve one retirement batch of finished worktrees and branches, from a list the orchestrator prepares | "批准" (approved) | See "Retirement batch" below. | Anything outside the stated criteria; remote branches; recovery refs and backups; sessions. |

## Verifier for S0-L and S3 (item 4, orchestrator's choice under delegation)

The decision of 2026-11-01 named the Antigravity verifier role for D8 and said
that a stage waits if that role is unavailable, with no substitute
([record](w12-owner-decisions-20261101.md)). The gate table has kept its
availability and access grant open since then, and the role has not been
exercised for W12. For S0-R the owner designated a reviewer session on
2026-11-03, and that session gave three REJECT verdicts.

Under the delegation above the orchestrator names, for the S0-L and S3 stages:

- **Verifier:** a non-author reviewer session on the review guest, the same
  arrangement the owner designated for S0-R. It is a fresh session per
  acceptance request, with the reviewer model and effort of `AGENTS.md`. It has
  authored neither the candidate nor the receipt under verification. The
  Antigravity role stays an accepted verifier wherever it is available and has
  been granted access.
- **One verifier per stage, named before the stage starts** and written into
  that stage's receipt. A verdict is never sought from a second verifier to
  replace a REJECT.
- **Scope:** read-only and offline, on sanitized receipts and on the private
  evidence extracts the owner grants for that stage. The verifier has no host
  access and performs no read-back of its own, so its acceptance covers the
  records, not the host; each receipt says so.
- **Still waiting, not substituted:** if the named verifier is unavailable, the
  stage waits. The second code reviewer profile is not a verifier. An owner
  risk acceptance remains a different thing from verifier acceptance and is
  recorded separately, as it was for S0-R.

This changes D8 only for who may be named for S0-L and S3. It is the
orchestrator's reading of a two-word reply; the owner can correct it, and until
a stage starts nothing depends on it.

## Template rebuild inputs (item 5)

- **Harness versions:** the latest stable release of each harness at the time
  the build command file is prepared. "Latest" selects the version; it is not a
  floating installation. The command file pins the exact version and the
  published integrity digest of each package, the build verifies them, and the
  receipt records them. Read from the public registry on 2026-11-10 (to be
  resolved again when the command file is frozen): Codex 0.167.0, Claude Code
  2.1.322, OpenCode 1.19.5.
- **tmux and Git:** unchanged, Ubuntu 24.04 release-pocket packages from a
  signature-verified index.
- **Egress:** allowed for the scratch build container while it installs
  (plan steps 1 and 2). The isolated live check and the first-boot test (steps
  5 and 7b) stay without network.
- **Still missing:** the reproducible-build records of the two Go binaries
  (W10, D15). The reply does not supply them.

## W11 residual (item 6)

The gate table's row for the exact source, W10 and W11 asks for "W11 receipt or
specifically accepted residual, never inferred closure". The owner has now
explicitly accepted the W11 residual for that gate.

- **What is accepted:** W12 work proceeds past the W11 item of L0 with the
  runner's current admission controls and the gaps the
  [options paper](runner-admission-while-dirty.md) records for retaining them
  (its route E): a job can be admitted on a guest already marked dirty after a
  short stall, back-to-back jobs can share a generation, the busy deferral
  stays open, and a pending reset can coexist with an active runner.
- **Scope:** the W12 L0 gate, which is what the question asked. A wider scope
  needs another owner statement.
- **Not accepted or closed:** W11 itself, A01 and C-01 stay OPEN. No admission
  design is selected; the reserved decisions of the options paper stay with the
  owner. The W11 B+C source is still not deployed and has no live acceptance.
  The other evidence in the same gate row (immutable candidate review and CI
  with a pin sheet, actual W10 artifact and installation evidence) is still
  required.

## A31 identity (item 7, orchestrator's choice under delegation)

A31 asks for the real `pvesh` task behaviour and the typed read-back shapes of
the enrollment effect E1. The enrollment helper runs on the host and calls the
host's own `pvesh`. The orchestrator therefore chooses **the host's local
`pvesh` under the identity the installed helper runs as**, on the rehearsal
guest only. The restricted API token is not used for A31, and its ACLs are not
widened for it. The observation is an owner-run step.

## Retirement batch (item 8)

One batch, executed by the orchestrator, limited to entries that meet every
criterion:

1. a registered worktree of this repository whose branch has a merged pull
   request and whose tip is an ancestor of `origin/main`;
2. the worktree is clean (no modified and no untracked file) and is removed
   without force;
3. no open pull request uses the branch, and no running lane or review uses
   the worktree;
4. a manifest of every removed path with its branch and tip commit is written
   before the first removal and kept outside the repository.

For each entry the worktree is removed and then its local branch is deleted
with the merged-only form of the command. Everything else is left untouched and
listed: dirty or unmerged worktrees, branches kept as evidence, remote
branches, `refs/old/*`, the retained backups and bundles, and sessions.

## Facts recorded with these replies

- **Actions accepts runs again.** A manual dispatch of the CI workflow on
  `main` at 2026-11-10T05:31:53Z was accepted as a run of the registered
  workflow with real jobs. Reads of branch protection still return the
  plan-upgrade message. Nothing was changed in the repository to obtain this.
- **First run after recovery:** the hosted jobs succeeded. The self-hosted Go
  test job was cancelled at 05:35:56Z because the runner's job witness exited
  on an error in its scan of exiting processes, which stops the runner
  service by design. This is an availability defect of the witness scan, not
  a test failure, and it is tracked on the board. The host's resetter
  restored the runner without intervention, the remaining jobs succeeded,
  and a rerun of only the failed job succeeded at 06:38Z: the run is
  successful on its second attempt.
- **Retirement batch executed (item 8).** 101 worktrees and their local
  branches were removed under the criteria above, each recorded in the
  manifest first; no removal reported an error. 34 further entries met the
  criteria and were left because a process or another session was inside
  them.
- **Residue removed (item 2).** The owner ran the prepared block on
  2026-11-10 at 05:51Z. Its guard passed, it made one submission, and its
  read-back reported no network device, no pending change, an empty bridge
  and no leftover host interface (`RESULT: CLEAN`). The orchestrator's
  read-only read-back afterwards agreed. The run's marker and evidence
  directory are retained.
