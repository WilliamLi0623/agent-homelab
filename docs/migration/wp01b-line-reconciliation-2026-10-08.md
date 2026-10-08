# WP-01B working-line reconciliation

The owner instructed codex-b to resolve the divergent working lines on
2026-10-08. The canonical rollup checkpoint is
`a6076757d0eb202e2b2088c595577e129451d510` on
`agent/wp01b-t6-integration-20261007`, PR #16. Main remains
`d6f398b155295661993d97ac8b91d4410213433d`. No PR was merged.
The board carrier remains `claude/repo-status-audit-da0af8`; codex-b performs
this bounded reconciliation under the owner's instruction.

Rollup a607675 merges reviewed source checkpoint f2d37b9 and board7960946.
Only three documentation files differ from f2d37b9; source/tests/workflow are
identical. The GitHub test merge44b9312 has the same tree as a607675. Its exact
documentation supplement returned Standards and Spec/verification-integrity
APPROVE. Parent verified the reviewed tree stayed clean, all57 identities and
signatures passed, and full diff/public hygiene checks passed.

## Disposition of the parallel T5 implementation

The other implementation, `8739a30` followed by
`247af73aad9c5a6bcce79c2691caf44a95107811` on PR #9, is retained unchanged
as historical implementation/review evidence. It is superseded for integration
by PR #16. This is a task disposition, not a Git merge of those two commits.
Do not merge both implementations or restart overlapping T6 work.

Both lines descend from the shared store work through `e884926`. The two
parallel T5 commits address objectives already implemented on the selected
line, with materially different mechanisms:

| Parallel T5 objective | Selected implementation and evidence |
| --- | --- |
| Revision discipline and migration 17 registration | Explicit initial revisions, CAS writers and DefaultMigrations registration; full hosted Go tests at f2d37b9 |
| Issuance before clone/config/start/stop/destroy/move/attach; UPID before polling | Manager issueBinding/submitBinding and replacement issuance/handoff paths call the one-shot mutation adapter; create receipt-order regression and full lifecycle/replacement tests |
| Stop-of-stuck-start requires evidence and no active task | ValidateBindingTail checks the exact successful tail, generation, VMID and revision lineage before the active-task guard; bootstrap/stuck-start regressions |
| Recovery must not manufacture success from status | Reconcile requires an open exact UPID or a validated successful tail; status-only, missing receipt and ambiguous replacement controls refuse replay |
| Atomic deletion/archive/workspace clearance | Successful destroy remains a retryable tail until readback; FinishBindingTail atomically archives, clears workspace and finalizes DELETED; injected clearance failure regression verifies rollback and retry |
| Replacement phase advancement and completion | Atomic issuance/handoffs; completion consumes already-closed successful replacement evidence rather than synthesizing a destroy issuance/settlement |
| Mutation transport protection | Dedicated single-submission adapter, no redirects or transport replay; transport regression tests |
| Operator deadline regression | Deterministic clone-leaf deadline injection replaces a timing-dependent short reservation deadline |

The table is a source-and-existing-test mapping, not a new execution claim for
247af73. No unique required behavior from the two parallel commits was found
that needs copying into the selected implementation. The signed commits and
their review/test reports remain available for comparison.

Two original review blockers persist at 247af73: the public revocation proof
constructor accepts caller-supplied tuple fields as valid authority, and the
epoch observation input lacks completeness/error fields. Both files are
unchanged between e884926 and 247af73. The selected line fixes both, then adds
private Store-bound fresh-Stop authority. A focused T5 APPROVE does not close
these earlier blockers or constitute whole-WP-01B acceptance.

## Immutable evidence and CI scope

- f2d37b9: [run 37715937553](https://github.com/WilliamLi0623/codex-homelab/actions/runs/37715937553)
  completed SUCCESS, all six jobs. Linux build/vet/full tests, UI, hygiene,
  both race partitions and the original-name aggregate passed. Race packages:
  Store 1157.971s, runtime 380.560s, admission 3.026s, account 1.054s,
  thread 24.169s. All five packages remain covered exactly once.
- Independent Gemini 3.8 Flash High full-range Standards and Spec reviews:
  d6f398b...0c2a605 APPROVE. The hold-prefilter finding was reproduced with
  negative controls and fixed. Exact 0c2a605..813d108 and
  813d108..f2d37b9 supplements APPROVE. Reviewers did not execute tests.
  See PR #16 and its committed review/CI records.
- 247af73: [run 37716166010](https://github.com/WilliamLi0623/codex-homelab/actions/runs/37716166010)
  completed FAILURE. Store exceeded the 25-minute package test timeout;
  runtime race passed 1054.385s. This is not a demonstrated race report and
  not a passing race gate. Its other three jobs passed.
- Board-only 4a26b2e: [run 37717081383](https://github.com/WilliamLi0623/codex-homelab/actions/runs/37717081383)
  passed four jobs. That tree changes only two documentation files relative
  to main; its CI does not validate either WP-01B implementation.

PR #16 is the standalone main-based implementation rollup. PRs #12-15 remain
supporting slice evidence, and PR #9 remains the parallel historical line.
Do not treat those dependent PRs as a required second integration route.
The board update is documentation only. Rollup a607675 has its own exact-head
[CI37719047029](https://github.com/WilliamLi0623/codex-homelab/actions/runs/37719047029),
completed SUCCESS on all six jobs. Actual race results: Store1115.618s,
runtime392.631s, admission3.029s, account1.055s, thread25.953s. Board7960946
CI37719041779 passed four jobs. Neither result is a relabeling of predecessor CI.
This terminal evidence update stays on the separate documentation carrier;
it does not change the accepted rollup source or restart its implementation CI.

## Remaining work

T6 lock/admission/login-fence and private Stop provenance are implemented and
reviewed. T7 held-VMID allocation, exact reservations and inventory are
implemented and reviewed. Their Linux/race evidence is tied to f2d37b9.

T6 R5-A2-f is PARTIAL: trusted account fingerprint mapping is absent, so
production thread identity admission stays closed. Tests that inject trusted
identity are not real account-isolation acceptance. Do not use email or
unverified JWT claims to substitute for the missing trust boundary.

T8 non-author source review and CI checkpoint are recorded. Owner acceptance
of the stated scope/limitations remains open, as does the real identity
matrix. Original historical RED logs for some early slices remain unverified;
new negative-control evidence must not be represented as those missing logs.
WP-01C stays behind the work-order acceptance gate. No deployment, product
credential use, PR merge, force-push, branch deletion or worktree removal is
authorized or implied by this reconciliation.
