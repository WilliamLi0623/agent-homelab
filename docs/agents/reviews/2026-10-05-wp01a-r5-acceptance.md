# WP-01A R5 — immutable review and D29 acceptance

Design target: `69f5982601ec96c24740a1ede6e84e4062f9be50`.
Design base: `8a36c70f7cc694d9813e3d33733d12fd11721f14`.
Signed design checkpoints: `15e6f9d5186336afd8bf8d4a3b4c06cb3c3f6851`, then the 17-line guard amendment `69f5982601ec96c24740a1ede6e84e4062f9be50`.

## Independent review

Hooke (Codex agent 01a105f4-25b4-7353-8c56-e98b5ba44d30) approves the exact range; no P0/P1 found. The reviewer inspected immutable blobs, source transport ordering and prior independent evidence. Original spec reproduces frozen hash 01e564d197707f2c8daed9cb4f7df1dc4790e008a99ab679890d08fa2410aa93 after LF/CRLF normalization; original submission matches b00d06d15c54a7d431d7acb552036fd41bc520d63401cdec40eb960f208858eb. Target changes only the two reviewed documents. Guard SQL matches the independently tested amendment. Diff check passes and target tree is clean.

Reviewer reused the recorded real-schema 119 PASS/0 FAIL and guard proofs; it did not rerun probes or cryptographic verification. Main separately observed Git signature status G for both normal signed design commits. The historical author-session COMMIT NONE/not-run statements do not describe the later supervisor checkpoints.

## Supervisor coverage confirmation

Bernoulli (independent agent 01a105f6-2b76-7f51-8949-e9be38f7ee65) checked the exact target. Main confirms the following design coverage in the lifecycle spec:

| Case | Coverage | Target spec lines |
| --- | --- | --- |
| L1 stale PROVISIONING | State projection and known waiting reasons | 299–310, 746–749 |
| L2 stale STARTING | Derived substates; no automatic thread start | 243–266, 750–752 |
| L3 deleted/missing machine | Guarded loss observation and terminal projections | 266, 309–312, 437–444, 753–758 |
| L4 Controller restart | Lifetime lock, intact issuance, UNKNOWN and no recovery replay | 435, 759–774 |
| L5 UNKNOWN outcome | Sender-revocation/stop fence, late completion, ambiguity retained | 264–291, 383–389, 775–781 |
| L6 idempotent/concurrent reconciliation | Full tuple/revision CAS, atomic events, repeat/concurrent cases | 320–340, 433, 782–791, 825 |

Production expectations at lines 831–846 cover both recorded rows:

- `p28-accept-1`: binding`<session-acceptance-guest-a>` READY, Session PROVISIONING, epoch STARTING, no intent/thread, workspace pool:subvol-`<session-acceptance-guest-a>`-disk-0. Session becomes READY with one projection event. Epoch remains STARTING/awaiting_thread_start; no login/thread/PVE operation.
- `p28-accept-2`: absent`<session-acceptance-guest-b>`, bindingDELETED, Session PROVISIONING, epochSTARTING, no intent/thread/workspace. Epoch becomes FAILED/runtime_deleted; Session becomes DELETED. Two events; binding/history unchanged; no PVE operation.
- Exactly three state changes and three deterministic events on the production-copy first pass; zero writes/events on the second. Unexpected task/pending/intent/workspace/runtime facts abort apply.

This is confirmation of design coverage against recorded observations, not a fresh runtime query or executed recovery/dry-run.

## D29 adjudication

**WP-01A R5 design ACCEPTED** under the previously recorded D29 authority: the design exists, independent exact-SHA Codex review has no P0/P1, and supervisor coverage confirms L1–L6 plus both current production rows. No new human approval is required for design acceptance.

Acceptance is bounded to this immutable design, not G-LIFECYCLE or runtime readiness. S2/S3/S4 remain disabled; ambiguous mutations remain UNKNOWN without replay. CODEX_HOME stays on guest rootfs; Replace with intent/thread is refused. The instance lock alone does not prove SSH-child termination: retain sender/transport ordering and revocation requirements.

## Integration boundary and next dispatch

This record owns one new review file on its own branch. The seven staged canonical/instruction files in the control-refresh tree remain owned by SUP-CONTROL-RECOVERY-20261005 and were not changed or adopted. Acceptance must be reconciled into CURRENT_STATE/GATES/TASK_QUEUE/ORCHESTRATOR_STATE at that owner's safe handoff before WP-01B is dispatched; their existing R4/unaccepted statements must not be treated as permission to start work.

Next ordered implementation after canonical reconciliation: WP-01B store, WP-01C reconciler, WP-01D deterministic cases, required non-author/Claude review, production DB-copy dry-run, then approved deployment gate. Enumerate all multi-request replacement chains; enforce final-step settlement, handshake-before-intent, no reconnect/retry, ordinary INSERT atomic ledger writes, local-filesystem lifetime locking and experimentally justified S0 response semantics. Preserve the reproduced stale-Stop and unresolved-login findings as blocking implementation requirements.

No lifecycle implementation, runtime mutation, lease transfer, legacy K3s restoration, production apply or final merge was performed. K3s credential inheritance remains OPEN. Dry-run remains NOT RUN.
