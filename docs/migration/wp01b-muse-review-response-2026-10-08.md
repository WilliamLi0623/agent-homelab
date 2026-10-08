# WP-01B response to Muse, 2026-10-08

Archive note: this response is copied from the verified f09b6d6 source commit.
Its final-check list describes the state when that commit was authored; subsequent
exact-SHA results are in [review and verification](wp01b-s1-review-and-verification-2026-10-08.md).

TASK: verify the supplied review and repair surviving findings.
ROLE: codex-b, owner-authorized continuation.
BRANCH: agent/wp01b-t6-integration-20261007, draft PR #16 against main.
BASE: a6076757d0eb202e2b2088c595577e129451d510.
REVIEW_INPUT: Muse reviewed e7aed48..247af73, the preserved parallel line.
COMMIT: the signed commit containing this report; subsequent exact-SHA review
and CI results belong on the board carrier.

## Findings against the selected implementation

Muse's CHANGES_REQUESTED is valid for the line inspected. Comparing current
source reproduced a surviving S1 identity-correlation defect. Prior a607675
APPROVE verdicts and green CI remain historical evidence: they missed this
condition. PR #9 and its commits remain unchanged, superseded for integration.

| Muse finding | Current disposition |
| --- | --- |
| config PUT before config issuance inside legacy Clone | Already fixed: Manager uses the dedicated one-shot SubmitMutation adapter; clone sends only POST. Config has a separate durable issuance before PUT. |
| S1 fabricated from guest status | Already fixed: recovery observes the exact persisted UPID and requires stopped status plus explicit exitstatus. Guest status alone cannot settle. |
| non-atomic config-to-start | Already fixed: completeCreateConfig uses handoffBinding and transactional HandoffBindingIssuance. |
| missing clone recovery | Already fixed: recovery settles the exact clone and leaves config unissued; explicit Create continuation opens config. Recovery sends no mutation. |
| task type/id/user not correlated | Reproduced at a607675 and repaired here, including live binding/replacement and repeated recovery controls. |
| repeated issuance envelopes and evidence snippets | issueBinding/submitBinding/handoffBinding and replacement helpers centralize issuance. This patch also centralizes all five task-observation sites. |
| copied state mapping and repeated settlement guards | The old mapping and repeated status-only settlement blocks are absent from the selected implementation. |
| repeated history inserts and settle/archive/workspace responsibilities | FinishBindingTail owns atomic archive, workspace clearance and deletion after validated destroy evidence. Required transaction ownership is retained. |
| swallowed archive Scan failure | Old block is absent; transactional INSERT SELECT propagates errors and preserves retryable tails. |
| removed move safety comment | Dedicated move adapter requires both config digests, exact source workspace ownership and target vacancy before its single request. These checks remain. |
| unexplained 50ms-to-500ms fixture change | Selected fixture deterministically injects clone-leaf deadline failure; it does not adopt the parallel timing workaround. |
| E5 revocation scope attribution | Historical attribution retained; selected private Stop authority is unchanged by this patch. |

## Repair and verification boundary

The adapter requires explicit UPID, node, type and id to agree with the receipt.
It reconstructs the API token principal from user/tokenid (or an exact combined
principal), matching both UPID and configured controller identity. Missing
metadata, another token under the same user, opaque credentials or inconsistent
fields cannot produce S1. Identity errors and event payloads contain no observed
principal or credential material.

Manager correlates task type and numeric VMID with the persisted open issuance.
Known workers are vzclone, vzstart, vzstop, vzdestroy and move_volume. Unknown
asynchronous config/attach workers remain UNKNOWN; synchronous S0 is unchanged.
Valid ended error tasks produce failed S1. Running/missing-exit tasks remain
UNKNOWN. No status-based success or successor request is permitted.

Mismatch retains the open issuance and UPID and records an invariant event with
reason task_identity_mismatch. Store checks the current epoch and exact open
operation transactionally. Stale observations cannot record events; retries
deduplicate by operation even across replacement recovery revision changes.
Event failures propagate without lifecycle mutation or settlement. Schema-17
SQL and migration registration are unchanged.

Before production edits, the two initial TestReviewMuse regressions failed on
a607675: nine newly checked metadata/principal cases and four wrongly accepted
binding/replacement cases. The parent retained the terminal RED log as
muse-s1-red-20261008.txt in its local review artifact directory. Later matrix
expansions are additional controls and do not inherit the initial RED claim.
Focused regressions and existing explicit-exit controls pass after the repair;
full runtime/API tests pass. Store tests inject event failure and check rollback,
stale rejection, unchanged lifecycle/ledger and event deduplication. Test-only
adapters now provide explicit type/id metadata and known worker names; production
does not synthesize missing task record fields from the UPID.

Required final checks: build/vet/full tests, diff checks, Git Bash hygiene,
signed noreply identity validation, independent exact-commit Standards/Spec
review, and fresh exact-head Linux/race CI. The board records actual results
after execution; Windows checks do not establish Linux race or real-PVE E2E.

## Open architecture and real-PVE compatibility gate

The accepted design requires task.id to equal issuance VMID. Official PVE
[container source](https://github.com/proxmox/pve-container/blob/master/src/PVE/API2/LXC.pm)
uses source template VMID for vzclone and a source/target volume composite id
for cross-container move_volume. Current clone issuance stores the destination
VMID; task id alone cannot prove the requested destination. This patch enforces
the accepted comparison and rejects these incompatible task shapes, covered by
negative controls. Positive fake tasks describe the contract, not real clone
or move compatibility. Production clone and cross-container move cannot complete
under this strict contract. This is an OPEN design/compatibility blocker.

Next architectural work must define durable operation-specific task identity,
including source template, destination generation/VMID and exact move endpoints,
reconcile it with the literal schema-17 restriction, and obtain owner acceptance
of the revised contract before implementation. Do not guess/substitute ids or
issue live mutations to discover an already-known mismatch. The separate trusted
account identity mapping / R5-A2-f gate remains closed.

The API's user/tokenid split is verified against official
[task API source](https://github.com/proxmox/pve-manager/blob/master/PVE/API2/Tasks.pm).
These are source observations, not installed-version or live E2E verification.
PR #16 remains draft and unmerged; whole-WP-01B acceptance is not claimed.
