# CI reliability: source diagnosis and proposed correction, 2026-12-01

This is an offline analysis of project baseline `5ad422e39e61e1fd82dc9542131758f43e9466b2`,
imported locally as `8c9219d658dc7942aad8a8919b4fa0eef2924f16`. It does not
establish the installed versions or close A01/C-01. Evidence is the supplied
`CIFIX-EVIDENCE.md` and task narrative; no GitHub, host or guest was contacted.
The [deployment plan](ci-reliability-deploy-plan-20261201.md) is a separate,
owner-executed gate. Controller, Hermes and provisioning implementation are untouched.

## Evidence quality and cancellation attribution

The bundle contains 40 run summaries: 32 success, seven failure and one unfinished.
Five runs contain eight cancelled job records. Summaries span different workflow
versions and can include reruns; they are not 40 homogeneous first attempts.
No annotations, job-attempt identifiers, step logs, queue-ready timestamps or
assignment receipts are supplied. The journal heading says 26 hours, but the
retained decision lines span 2026-11-30T16:28:03Z through
2026-12-01T11:36:44Z (19h08m41s), with duplicate records. The aggregate of 400
clean idle ticks has no individual timestamps.

The task's Python cancellation example for run `46617397545` is **not proven**
by its bundle: light finishes at 11:03:30Z, Go runs 11:07:32–11:15:39Z,
race runs 11:19:36–11:28:53Z, but Python is listed with a blank conclusion,
start 11:33:32Z and zero end time. At 11:30:09Z the host records admission
CLOSED, not a GitHub cancellation. A job attempt/annotation export is needed
to resolve the narrative against this later/incomplete summary.

Other cancellations are recorded. Run `46604164406` has light cancelled at
08:37:24Z and Python at 09:23:21Z on December 1; the contemporaneous PR run
`46604322074` executes Python 08:17:16–08:32:00Z and Go 08:39:27–08:47:02Z.
In `46464663137`, required-result is displayed from 16:51:05Z until cancellation
at 17:35:29Z on November 30: 44m24s despite a two-minute execution timeout.
These timestamps must not simply be interpreted as execution duration.

At baseline, `.github/workflows/ci.yml` creates six jobs on the same slot.
Its concurrency key includes `github.ref` and cancels an older run on the same
ref; a PR merge ref and main are different keys, so that setting cannot cancel
one another, but lets their individual jobs interleave. The execution timeouts
are 45/30/35/35/25/2 minutes. They bound executing jobs, not a demonstrated
queue TTL. The repository contains no command cancelling a remote waiting job.
The runbook reports GitHub's “not acquired by Runner ... even after multiple
attempts” annotation historically, but this bundle does not supply it per job.
A platform acquisition failure is plausible, not a proven explanation for every
cancelled record. No precise platform queue threshold can be inferred offline.

`deploy/runner/30-admission.conf` runs `Runner.Listener run --once`; this is a
once-only Listener, not evidence of an ephemeral registration. The guest monitor
also consumes one witnessed job per generation and closes admission when it ends.
`runner-reset.sh` then requires repeated absence, shutdown, rollback, boot,
witness readiness, release and runner start. It never calls the GitHub cancel API.
The documented upstream once-only race can admit a second assignment; the monitor
then vetoes it. This remains a possible active-job cancellation source.

## Capacity and probability model

Let n be jobs per run, D_i their executing durations, C_i each reset/acquisition
interval, W0 the initial wait, I competing work and R outages/reruns:

`T(n) = W0 + sum(D_i) + sum(C_i, i=1..n-1) + I + R`.

This is elapsed time to result; sustainable slot occupancy additionally includes
the reset after the last job. The timer is `OnUnitInactiveSec=1min`, not a
fixed minute schedule independent of reset duration. The idle setting counts
samples and sleeps, not a wall-clock window: 31 probes plus 30 sleeps for
IDLE_SECONDS=30. For example CLOSED at 19:58:53Z precedes idle=yes at 20:00:27Z,
94 seconds later. Deduplicating the journal and pairing completed stop-to-active
sequences gives 59 pairs: minimum 156 s, median 160 s, maximum 192 s. This
excludes job-end detection delay and does not establish GitHub-online timing.

| Run | Elapsed from creation to update | Sum of six successful job intervals | Residual |
| --- | ---: | ---: | ---: |
| `46483131557` (Nov 30 18:20:05–19:13:34Z) | 53m29s | 32m56s | 20m33s |
| `46604322074` (Dec 1 08:08:58–09:23:45Z) | 74m47s | 32m54s | 41m53s |

The residual combines queueing, reset/detection, competing runs and reporting;
it cannot all be labelled reset overhead. A single job removes five internal
boundaries: approximately 12.5–20 minutes using the task's 2.5–4 minute range,
or 13m20s using the measured median stop-to-active component alone. About
33 minutes of measured work remains before shared-setup savings. These are
predictions, not new benchmark results.

For job j ready at R_j, let S_j be acquisition time and W_j=S_j-R_j. For a
chosen schedule, S_next = S_previous + D_previous + C_previous; add other runs'
work in the same recurrence. If Q_j is the platform's effective acquisition
limit, then:

`P(queue cancellation) = P(union over j of {W_j > Q_j})`.

Given a distribution of schedules and Q, evaluate the recurrence for each
schedule, count those with any exceeded limit, and weight by schedule probability.
For a fixed schedule with independent limits whose CDF is F_j, the conditional
probability is `1 - product(1 - F_j(W_j))`. Durations, job count, competing work
and cycle time enter through W_j. Independence is a modelling assumption;
correlated outages invalidate that product. If all six boundaries independently
had risk p, total risk would be `1-(1-p)^6`, versus p with one job (e.g. 11.4%
versus 2% at an **illustrative**, unmeasured p=2%). Five cancelled runs out of
40 is descriptive 12.5%, not an estimate of p or of first-attempt queue risk.
The bundle lacks R_j, Q_j and attempt data, so a numeric calibrated probability
is not identifiable. Consolidation makes the *internal* queue-wait contribution
zero; initial acquisition and provider cancellation remain possible.

## Workflow correction and result semantics

One self-hosted job now retains the required name `CI required result`. It cannot
interleave its steps with another job on this slot. Python contracts, the longest
measured suite (~14–15 minutes), run before Go/UI work after their prerequisites.
No check is removed: history scanner, public hygiene, PR identity, scope decision,
Hermes template validation, UI installation/test/build, Go build/vet/full tests,
restrictive umask packages, race suite and complete Python/offline launcher remain.
The submitted-head checkout is used for history checks; a second default event
checkout and immediate policy check precede merge-dependent tests. The existing
native divergent-PR fixture still proves why those contexts differ.

Concurrency is keyed by workflow and **run ID**, with cancellation disabled.
A shared global group or per-ref group with cancellation disabled is not a FIFO:
new arrivals can replace pending runs. A unique key prevents this workflow from
cancelling a separate PR/main run. It provides no initial-queue fairness guarantee.
Hosted runners remain forbidden; policy and negative tests still enforce literal
self-hosted routing. This deliberately updates the exact execution contract,
not the hosted-runner policy. The retired job/DAG mutation cases are replaced
by every-field/step mutations plus retained semantic history, shell, routing,
privilege, OpenSSH and launcher-containment counterexamples.

The job has `if: always()` so an untrusted event does not produce a successful
skipped required check. Its first checkout has the full original trust guard;
every repository/action step requires successful trusted prerequisites. The
last inline result fails skipped/missing required steps, failures and cancellations;
only scope-exempt heavy work and non-PR identity checks may skip. It reports
failed versus cancelled versus not-started/prerequisite-unavailable steps.
A job cancelled before acquisition cannot execute its own result step. Diagnosing
that case requires external attempt/step/runner-assignment and annotation evidence;
it is never inferred from `needs.result` or a timestamp alone.

Every step has a timeout, and the 180-minute job cap exceeds the sum of all
step caps (including independent work after failures). Typical work is ~33 minutes;
this is a backstop for the worst bounded sequence, not a queue workaround or a
claim of runtime improvement. Existing `-p 4` and witness coverage limits remain.

## Idle latch and helper correction

At November 30 21:44:42Z the host journals stop-runner; at 21:44:49Z it journals
CLOSED and Worker probe unknown/refusal. Only one such incident is in these
retained lines, not all five reported over two weeks. No transport-status line
or guest exception accompanies it. Baseline `worker_absent()` calls
`admission_close()` before logging a failed probe, so the displayed order does
**not** prove that the probe started after the stop. The helper/teardown race
is independently reproducible from source, but causal attribution of this
particular live latch remains open.

`worker_identity.py:ExeReads.read` checks PPID/starttime while retrying EACCES.
The prefilter can encounter a reparented unrelated process and throw before
reading its executable. The new dedicated `ProcessChanged` handler is confined
to this unclassified prefilter. It requires a fresh executable read bracketed
by a stable incarnation; only an unrelated executable can be ignored. Worker,
Listener, same-named/deleted candidates, incomplete/permission-denied records,
authentication-time identity changes and sticky layout changes remain UNKNOWN.
A vanished entry still requires the existing fresh process-entry absence proof;
a vanished parent or executable alone does not prove Worker absence.

Host `worker_absent()` preserves every initially conclusive path. Only transport
status 2, after a closure completed **in this invocation**, admits up to two
additional read-only probes across the whole invocation (not per idle sample). Each is preceded by the exact session's held or
held-unreconciled `admission.py --status` reply. That existing API validates
terminal unit state, no systemd job/control/main PID, and empty hierarchical
cgroup. A mismatch, failed read, other transport status or malformed reply
refuses. No mutation is repeated. Each extra status observation has the existing
100.5-second bound; each extra Worker transport is bounded at five seconds with
half a second for supervised transport cleanup, plus 0.1-second pause: at most 212.2
seconds of added observation budget, excluding the original one-time closure
and normal logging/scheduling. The existing capped-output supervisor reaps escaped descendants; terminating a timed-out read-only transport is not
permission to kill the runner or retry a mutation. A clean-origin closure becomes
dirty and must pass the complete idle and normal snapshot-reset proof before
release. A busy answer still prevents shutdown. Retained vetoes do not gain this
retry permission; pending UNKNOWN and STUCK gates remain unchanged.

The differential fixture retains the exact pre-fix resetter and compares normal
busy/absent and nonretryable errors against it, including platform calls and
protected state. New cases cover transient 2→absent/busy, persistent 2, observer
modes, changed held session and the clean-origin closure. Existing terminal-unit
and cgroup tests remain the proof behind the guard. Source fixtures use synthetic
process trees and fake transports, not real guests.

## Witness cuts, network and self-healing decision

The task reports cuts 159–183 seconds into a Go test step and a three-minute
setup-go download timeout. No matching step logs or witness journals are in
the bundle, so neither timing is independently proven here. In source,
`job-witness.sh:scan_workers` makes at most three scan attempts; an exhausted
scan error exits, and a scan gap over one second durably marks uncertainty.
The runner's witness dependency and admission monitor then stop execution.
The shared helper change removes the reproduced unrelated-process error for
both callers. It does **not** prove elimination of load-induced gaps. Increasing
or disabling the coverage guard to keep CI green is rejected.

On another cut capture, for the exact job attempt and deployed file hashes:

1. UTC and monotonic journals for witness, admission monitor/failure, managed
   runner and host reset services, including attempt/duration exception lines.
2. Scan-start, scan-finish and observation-publication monotonic timestamps,
   process/task counts and CPU/memory/I/O pressure. If journals lack these,
   stage a separately reviewed diagnostic-only witness patch first; do not
   alter MAX_SCAN_NS or drop durable gap writes.
3. The protected generation/count/gap/observer records and admission phase,
   systemd ActiveState/SubState/Job/MainPID/ControlPID/Result/ControlGroup plus
   cgroup.events, retaining the session binding privately.
4. GitHub attempt, runner assignment, step start/end and cancellation annotation.
   Correlate the same attempt; redact credentials and arbitrary process arguments.

Go is pinned to 1.24.11 with GOTOOLCHAIN=local. Before setup-go, an explicit
preflight requires the baseline's exact toolcache completion marker and executable
version. Setup-go uses that entry with check-latest false; missing/wrong cache
fails immediately rather than downloading. This requires a **new verified
snapshot**. Action acquisition, gitleaks installation, Go modules, npm and Python
packages still depend on network/cache health; they are not claimed offline.
The plan warms/pins what is already versioned without copying job credentials.
No blind retry of jobs or runner operations is introduced.

Do **not** automatically clear a pre-existing latch, even with transport status 2,
a clean counter and a stopped unit. Exit 2 also covers damaged config/layout,
permission failures and lineage uncertainty. A later clean sample cannot reconstruct
missed witness coverage, prove what an unknown mutation did, or renew a consumed
release. This patch prevents a narrowly bounded transient observation from creating
that outcome during a known closure; it does not heal old latches. Remaining
latches follow owner reconciliation, with original records preserved.

## Evidence since writing

The owner supplied a later host-journal observation after the PR #186 diagnostic
was deployed: at **2026-12-01 22:47:53Z** the resetter logged
`diagnostic read=worker-probe transport=2`, followed by `Worker probe unknown`.
For this incident the guest helper itself exited 2; this was not a transport
failure. The next timer tick, three minutes later, proceeded with a normal dirty
reset without manual recovery. These are supplied observations, not fresh live
probes from this offline follow-up.

This confirms a helper-side inconclusive probe occurred and that this particular
refusal did not become a persistent manual-recovery latch. It narrows the failure
layer but does not identify the helper exception, prove the unrelated-process
identity race caused it, or explain which retained state allowed the next tick.
PR #186's diagnostic deployment does not establish deployment or effectiveness of
the CIFIX1 re-observation/helper changes. A later ordinary reset is not evidence
of an in-invocation re-observation, automatic clearing of an old veto, or safe
replay of UNKNOWN. Exact installed hashes, original task/receipt state and guest
exception traces remain necessary; A01/C-01 and the 20-run/seven-day acceptance
gates stay open.
