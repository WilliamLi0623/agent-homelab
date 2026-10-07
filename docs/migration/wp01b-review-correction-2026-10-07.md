# WP-01B review correction, 2026-10-07

TASK: repair observation admission and self-attested E5 revocation authority.
ROLE: bounded implementer/verifier.
BRANCH: `agent/wp01b-review-fix-20261007`.
BASE: `e884926c04839073985f7fe89118ae3f9124b8c2`.

## Current state and isolation

The review supplied by the owner covers `e7aed48..9a73fef`. The published
WP-01B branch has since reached `e884926` (E6/startup conversion). The writer
worktree also contains uncommitted T5 changes and an active Antigravity process.
This correction uses an isolated branch from the committed tip and does not alter
those changes. Public-root local main is recovery-only history; it is not a base.

The board carrier's task row still names `d3edc28`, while its work order records
later slices through `e884926`. Those records require reconciliation by the active
orchestrator. In particular, the work-order claim that a public tuple-based
constructor is unforgeable is incorrect and superseded by this correction.

## Disposition of reviewer comments

- **Confirmed blocker:** `NewSenderRevocationProof` accepted either provenance
  kind using only public IDs and a positive stopped revision. The caller never
  had to hold a slot or lock. Private fields did not make that factory trusted.
  The compatibility constructor now always returns an invalid token and
  `ErrRevocationInvalid`, including for well-shaped tuple values. E5 is disabled
  until T6 supplies genuine evidence from the shared admission/instance lock.
  The E5 store predicates remain in place for that later integration.
- **Confirmed blocker:** observation input did not represent failure or
  completeness. `Complete` now defaults to false; `ListError` must be empty.
  Rejected observations return before beginning a transaction, and write neither
  state nor events. Complete successful zero/one/multiple-thread controls remain.
  Completion metadata is a caller contract, not cryptographic proof: T6 must
  derive it from the actual list operation, including pagination, and bind the
  observation to the tuple captured before that operation starts.
- **Not scope creep:** `epoch.thread_start_unfenced` for a successful complete
  zero-thread observation is required by the accepted design's observation rule
  and matrix L4-a. It remains. Failure/incomplete input emits no such event.
- **Not a blocker:** repeated exact E4 is a no-op consistent with invariant I7.
- **Deferred P3:** deduplicating transaction/SQL scaffolding would broaden this
  safety fix. Existing raw-state conventions and whole-tuple CAS are retained.
- **Scope clarification:** this task explicitly includes the existing dependency
  leaf `internal/sessionadmission` and lifecycle store/tests. A package's mere
  presence is not revocation evidence; the runtime integration stays open.
- **Historical evidence gap:** slice-2/3/4 review files contain GREEN commands,
  and the board claims RED, but the locally inspected evidence directory does
  not contain their corresponding durable runtime RED record. Do not fabricate
  it. A separate slice-5 RED record and exact-SHA review exist for `e884926`;
  they do not expand the owner's supplied review range retroactively.

## Regression evidence

Before changing production code, ran:

```text
go test ./internal/store -run TestReview -count=1
```

Exit 1. `TestReviewObservationFailureWritesNothing` failed all nine combinations
of incomplete/error metadata with zero, one and two threads: zero/multiple lists
inserted observation events; one list activated the epoch and projected Session.
`TestReviewTupleCannotProveSenderRevocation` failed for both public kinds: tuple
values minted a valid token and cleared UNKNOWN intent to STARTING/READY.
The metadata regression uses JSON to run against the old API (which ignored the
new keys), so the failure was behavioral rather than an unknown-field compile error.

After the fix:

```text
go test ./internal/store ./internal/sessionadmission -run 'TestReview|TestLifecycleEpoch_|TestSenderRevocation' -count=1
go build ./...
go vet ./...
go test ./... -count=1
git diff --check
bash scripts/check-public-hygiene.sh
```

All exit 0 on Windows. Focused store tests 13.422s; full store tests 45.483s.
Schema-17 SQL and `sqlite.go` are unchanged against the base; migration 17 remains
unregistered on this correction branch. No runtime deployment or PR merge.

## Explicit remaining gates

The former positive E5 tests relied on the insecure public constructor. They are
replaced by actual negative controls: tuple data and a stop revision cannot clear
intent; complete unfenced observation remains UNKNOWN; concurrent unfenced
observation cannot defeat exact E4 activation. E5 positive transition, guard and
E4/E5 race coverage must return with a genuine T6 evidence source. This is an
intentional fail-closed interim restriction, not a completed E5 feature or T6.

Next integrate this correction with the T5 writer only after ownership is clear;
adapt future observation callers to complete successful list evidence; complete
T5 coherent cutover and T6 shared admission/instance-lock authority. Require an
exact-SHA non-author review and hosted Linux/race before integration approval.
Normal commits/pushes may proceed under standing authorization after guards;
merge, deployment and destructive actions remain owner-gated.
