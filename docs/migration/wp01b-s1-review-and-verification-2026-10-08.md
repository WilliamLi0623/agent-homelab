# WP-01B exact S1 safety-patch review and verification

TASK: address the surviving S1 task-correlation finding from Muse's parallel-line review.
BRANCH: agent/wp01b-t6-integration-20261007, draft PR #16, main base.
BASE: a6076757d0eb202e2b2088c595577e129451d510.
REVIEW_TARGET / VERIFY_TARGET: f09b6d6fadd36624c7cddc85489d62e0b9b88b54.

## Independent source review

Gemini 3.8 Flash High, readonly plan mode, exit 0:

- Standards: APPROVE.
- Spec, narrow fail-closed safety patch: APPROVE.
- Whole-WP / real clone-move compatibility: OPEN / BLOCKED.
- No code edits or test execution claimed; parent verified HEAD unchanged and
  tree clean after review. Transcript retained locally as muse-s1-f09b6d6-result.txt.

The reviewer inspected all five observation sites, explicit adapter fields and
principal checks, stale Store operation safeguards, event deduplication/error
propagation, fixture fidelity and preserved schema-17. It approved retaining the
safety patch behind the closed production gate; this is not deployment approval.

## Parent execution evidence

Initial two ReviewMuse regression functions failed before production edits at
a607675. Later matrix expansions are additional controls, not relabelled RED.
The retained initial log is muse-s1-red-20261008.txt.

Windows parent checks after repair, all exit 0:

- focused ReviewMuse plus existing explicit-exit controls;
- full runtime/API tests-count1;
- Store event fault injection/stale/dedup test;
- go build ./..., go vet ./..., go test ./... -count=1;
- diff checks, Git Bash hygiene and staged snapshot hygiene;
- commit identity d6f398b..f09b6d6: all 58 commits accepted, all signatures G.
- schema-17 SQL diff e884926..f09b6d6: zero lines changed.

Exact-head [CI37722850621](https://github.com/WilliamLi0623/codex-homelab/actions/runs/37722850621)
completed SUCCESS on the exact target, all six jobs: Linux build/vet/full tests,
UI, hygiene, both race partitions and strict original-name aggregate. Actual
race package results: Store 686.379s, runtime 571.017s, admission 3.034s,
account 1.062s, thread 32.366s. All five packages passed exactly once.
Earlier a607675 green CI missed the now-reproduced task correlation condition.

## Gates and concrete next work

T5 remains PARTIAL. The accepted numeric task.id contract conflicts with real
PVE source-template clone and composite-volume move IDs. The patch refuses them;
positive fake tasks do not validate real clone/move compatibility. The separate
trusted identity matrix / R5-A2-f and T8 owner acceptance remain open.

The [unaccepted durable-expectation proposal](wp01b-task-identity-contract-proposal-2026-10-08.md)
recommends an additive migration while
preserving literal schema-17, transactionally opening an immutable operation
expectation before sending, and separating only-read preflight from mutation leaf.
A bounded Gemini text critique accepted the general direction and identified
historical UNKNOWN disposition, quarantine and preflight boundary decisions.
Those were added to the draft; no schema/spec change was implemented or approved.

Owner architectural acceptance is required before changing this contract; keep
PR #16 draft, WP-01C gated, and no live PVE mutation or product credential use.
