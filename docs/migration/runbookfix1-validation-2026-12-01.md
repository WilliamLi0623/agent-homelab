# RUNBOOKFIX1 validation follow-up

**B1 remains OPEN.** The required Python aggregate did not pass. This record
adds validation evidence; it does not grant merge, recovery, activation,
deployment or publication approval.

## Target and scope

The supplied review concerns original target
`0b0a38a80d58b703e2c5e0b318358ca170bd09ac`. The history-free local import is
`27241a4e2ba9ae96582f2691510629b177a30259`, tree
`576278fc450d1d30f34dd9409d6662212e841a1f`. The original commit object is absent.
All six reviewed file blobs match the postimage prefixes in the supplied diff.

The review found no documentation defect and explicitly requested validation
follow-up. Existing regression tests reproduced the validation failure on the
unmodified import. No new regression test or source fix is justified by B1;
the runbooks, pinning inventory, guards, timeouts and implementation remain
unchanged. This evidence record is the only repository change.

## Fresh evidence

Commands below ran on the unmodified imported tree, on Linux amd64 with Go
1.24.11 and Python 3.14.4, using the supplied offline module cache and temporary
directory settings. Full commands, environment, per-test limitations and logs
are retained in the delivery's `HANDOFF.md` and accompanying report files.

| Command | Exit | Result |
| --- | --- | --- |
| `python3 -B scripts/run-python-contracts.py` | 1 | 21 groups passed, hardening failed, admission timed out, provisioning interrupted. No final `results.json` was produced. |
| `python3 -B -m unittest discover -s tests/contracts -p 'test_*.py'` | 0 | All 27 recovery tests passed; the aggregate's recovery group also passed all 27. |
| `go build ./...` | 0 | Passed. |
| `go vet ./...` | 0 | Passed. |
| `go test ./... -count=1 -timeout 30m -json` | 1 | 23 packages passed, 15 failed, two had no tests. Environment limitations are described below. |
| `git diff --check` | 0 | Passed on the imported tree. |
| `bash scripts/check-public-hygiene.sh` | 0 | Passed on the imported tree. |

The hardening shard killed all 67 guard mutants, then reproduced the unchanged
600-second `ResetControlSuite` pool timeout at
`tests/ci/test_runner_hardening.py:2511`. Its reset results and subsequent tests
were not fully reported. The admission shard killed all 33 admission mutants.
The five admission cases named in the supplied review each passed before that
shard was interrupted.

One additional admission assertion failed:
`HostObservationLimits.test_validator_exec_delay_obeys_deadline`. The logged
elapsed time was 0.751 seconds against a 0.750-second limit. Its other observed
results were timeout status 124, successful lock reacquisition and no surviving
child. A single focused rerun with unchanged code and limits passed in 0.448
seconds (`python3 -B -m unittest discover -s tests/ci -p
'test_runner_admission.py' -k test_validator_exec_delay_obeys_deadline -v`, exit
0). This does not establish the aggregate's success or prove sandbox causation.

The aggregate then reached its unchanged 1,200-second admission task deadline.
Provisioning was still running and was interrupted by aggregate cleanup.
Neither incomplete group is counted as passed. No final descendant-status
report is available, so this record makes no aggregate no-leak claim.

## Same-class sweep and limits

The sweep checked the aggregate's six-slot scheduling, per-task deadline,
inventory and cleanup paths; both hardening pool timeout sites; and the
admission observation budgets, PID handshakes, delayed-exec measurements and
late-supervisor checks. Hardening uses two workers in the aggregate and four
in standalone discovery. Scheduling sensitivity is a hypothesis, not an
established environment-only explanation. No timeout, assertion, guard,
concurrency setting or retry behavior was changed.

The documentation sweep rechecked the recovery create row, architecture
summary, W12 F1 row, lifecycle README, W6 receipt correction, W12 operator
runbook, receipt templates and custody design. Original config receipt and
exact readback requirements remain consistent with `worker_lifecycle.go`.
The gateway flag/environment precedence and replacement README anchor also
remain correct. No additional plainly stale lost-config shortcut was found.
The existing recovery tests retain positive controls and rejection of safety
statement deletion, duplication, weakening and hidden text.

Fresh socket probes returned `EPERM` for both loopback and Unix sockets.
The configured temporary-directory ancestry also violates the existing trust
checks for ownership and non-sticky writable parents. Go failures observed on
the unmodified import match those socket and trust-path restrictions; the
shared executable fixture's downstream early-exit attribution is explicitly
an inference in the handoff. These are not counted as demonstrated product
regressions. The full Go run nevertheless is not a passing gate. Package
panics leave later tests unexecuted, and 41 test/subtest skips are inventoried
in the report.

## Required follow-up

Obtain a complete aggregate pass on the frozen source in the intended test
environment, or independently establish the cause of every validation failure.
If the timing failures persist there, assign a separate, bounded runner-fixture
investigation with the existing safety and mutation controls preserved. Changing
runner concurrency, timing policy or implementation is outside this
documentation-and-pinning task; a focused pass is not a substitute for B1.

Original-history identity checks, signature verification, authenticated
deployment-local review, GitHub state, other worktrees and live infrastructure
were not verified. The local unsigned delivery follows the explicit sandbox
override; it does not satisfy the project's ordinary signing or release gates.

The primary import has read-only Git metadata in this sandbox. The delivery
commit is created in an isolated local clone of the same imported baseline;
the primary checkout remains at that baseline.
