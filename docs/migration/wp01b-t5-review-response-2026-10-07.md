# WP-01B T5 review response, 2026-10-07

Base `c0e389b5a95562ea5f4af3781f19bc8319dadca8`; initial implementation
`1c8cb01700862f8f4340e9739e8002a0cf923e22`; deadline-test correction
`ba6299acaeb3361afef47f0369c85c2ff4bc3d39`. The PR identifies the immutable
commit containing this response. No history was rewritten.

Muse 1.3/CCH returned bounded APPROVE on supplied adapter, issuance, tail and
continuation excerpts, then bounded APPROVE on supplied Manager recovery and
delete callers. These are independent static excerpt reviews, not a complete
repository review or proof that tests ran. Some source in the first context was
truncated; whole-range T8 review remains required. Raw reports are retained in
the orchestrator's local task artifacts.

The second review identified a P2 recovery gap: Reconcile settled destroy to
DELETED and only afterwards cleared the workspace record. A failed second
transaction left no retryable pending state. A temporary test-only SQLite
trigger reproduced this: the test observed DELETED with no successful tail after
record-clear failure. Recovery now settles the exact successful receipt to an
UNKNOWN/delete tail and uses FinishBindingTail to atomically archive, clear the
workspace and finalize DELETED. Failure retains the tail; the test removes its
own temporary trigger and retries recovery with no additional mutation, exactly
one archive row, and an empty workspace record.

The first hosted run failed a separate 50ms operator test because its deadline
expired during SQLite reservation under Linux CI load. The deadline test now
injects context.DeadlineExceeded from the clone leaf, ensuring it exercises the
intended post-submission boundary. That test passed 20 consecutive local runs;
this changes only the test. Cancellation/receipt persistence also has dedicated
Manager regressions.

Fresh Windows build, vet, full tests, diff checks and public hygiene passed for
the recovery fix (runtime 32.443s, store 54.425s). Linux/race must pass for the
resulting PR head; earlier runs and partial reviews do not close that gate.
Literal schema17 SQL remains unchanged. E5 and trusted account identity wiring
remain outside this T5 slice. No merge, deployment or product account use occurred.
