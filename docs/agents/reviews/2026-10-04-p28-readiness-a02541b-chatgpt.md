# P28 readiness review — immutable target a02541b

This review targets the two readiness commits only. The separately committed DHCP fix `879e9acead140d52b12905abc46becbaefa69c09` does not change readiness and does not resolve this finding.

```text
REVIEW_TARGET: 0897e44f26c55c5f8a05307b132dce8d7046f4a7..a02541b9127848b8fc96c1c28c0aadf4757f5fe7
VERDICT: CHANGES_REQUESTED
BLOCKING: P1 — durable image-backup readback is unnecessarily skipped, so backup loss/corruption cannot prevent technical READY.
NON_BLOCKING: P2 — VerifyReady's comment and design line 172 do not match the new historical-vs-live observation policy.
TEST_GAPS: Missing readiness regression for an unavailable/changed completed image backup; insufficient separation of superseded network fence from still-observable durable prerequisites.
SECURITY_OR_CORRECTNESS_NOTES: No mutation/replay is needed to observe the backup. Do not restore link_down as a readiness workaround or reapply completed stages.
SUGGESTED_NEXT_ACTION: Claude restores the independent backup readback and its regression, and reconciles the post-release observation contract with the approved design. Antigravity verifies the corrected immutable SHA. Human retains architecture and merge authority.
```

## Standards axis

The independent standards reviewer found one P2: `internal/sessionruntime/bootstrap.go:216` promises a fresh observation for every completed checkpoint, while lines 253–260 skip all five stages before `network_enabled`. No actionable smell heuristic or demonstrated breach of `docs/security.md` was reported. Its checks were source/diff inspection only, not executed tests.

## Spec axis

The independent spec reviewer confirmed a P1 durability/readiness blocker after checking the concrete backup observer. Unlike the old link_down proof, the local backup's manifest/hash observation remains valid after network release; skipping it lets missing/corrupt backup data go undetected. This violates design line 172, which requires completed checkpoints to be verified again before technical readiness. The reviewer corrected its earlier, over-broad assumption that every early observer requires a fence. It confirmed source behavior but did not claim to run the overlay reproduction.

## Main reviewer executable finding

`bootstrapImageBackupStage.Observe` at `internal/sessionruntime/bootstrap_image_stages.go:46-51` only calls the Controller-local `backups.observePolicy`. It does not inspect link_down, use guest console, or mutate anything. It can and must be observed after network release. At the reviewed target, VerifyReady nevertheless skips this stage along with the genuinely fence-bound stages.

A temporary Go overlay injected `TestReadinessReviewRejectsUnavailableDurableBackup` without altering the checkout. It uses the real coordinator, SQLite fixture, and durable COMPLETE checkpoints. Its driver reports the completed image backup unavailable while other observations succeed. The test expects VerifyReady to reject this state; it fails with exit 1:

```text
technical READY accepted despite unavailable durable image backup; image_backup_created is never observed
```

This coordinator-boundary reproduction uses a test driver; it is not a claim that a production backup was deleted. The production observer's independent local readback supplies the concrete mapping from missing/corrupt backup to the unavailable outcome. Skipping that observer removes the existing detection path and violates the fresh recovery prerequisite.

The retained overlay and test are under `C:\Users\<user>\AppData\Local\Temp\p28-dhcp-context-1c542ef4cb1648e58ae1afd5a3bb9e47`. From the ChatGPT worktree, the executed reproduction command was:

```powershell
go test -overlay 'C:\Users\<user>\AppData\Local\Temp\p28-dhcp-context-1c542ef4cb1648e58ae1afd5a3bb9e47\readiness-overlay.json' ./internal/sessionruntime -run '^TestReadinessReviewRejectsUnavailableDurableBackup$' -count=1
```

The binary/source contained the separate DHCP fix, but the readiness coordinator and backup observer are byte-identical to the target SHA; no DHCP path runs in this reproduction. No SSH, deployment, backup deletion, guest change, or shared-worktree edit occurred.

Standards: 1 P2 (stale contract comment). Spec: 1 P1 (missing fresh durable-backup observation), also confirmed by main executed verification. This report does not approve Task 4 READY, Task 5 account readiness, or production rollout.
