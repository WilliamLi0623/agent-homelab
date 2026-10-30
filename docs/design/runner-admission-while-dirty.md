# Runner admission while the guest is dirty

> **NOT INSTALLED — source only.** Following the owner's 2026-10-27 rollback
> decision, the live runner runs the pre-W11 witness. These reviewed witness
> liveness and scan-cost changes are merged as source for a possible future
> deployment; no installation or measurement of these changes on the live runner
> has happened. Benchmark acceptance (**p99 scan time at 3,000 steady processes
> <= 100 ms and at least 4x lower than the pre-change p99 measured in the same
> run**) is **NOT demonstrated live**. Behavior below describes source contracts
> and future acceptance procedures; dated operational reports are historical.

**W11b — owner-selected B+C, 2026-10-25; source and synthetic fixtures only.
BOUNDED CLOSURE. A01/C-01 remains OPEN.** The original 2026-10-19 option
analysis below is historical context, not the current implementation or an
installed-version claim. No live system, registration, snapshot or GitHub
setting was accessed or changed.

The merged W11 monitor incorrectly reused the zero-only release reader during
execution, so every first Worker could trigger stop and cancel its job. W11b
keeps clean-only release/start admission and adds an atomic witness observation
for the released generation. Counter 0 with no Worker waits for the first job;
the first 0 -> 1 observation consumes its one authorized job (`job=1`) without
stopping that Worker. Counter 1 with no Worker closes admission, including when
a short job finished between monitor ticks. Counter >= 2, counter regression,
Worker/count inconsistency, witness gap/death/stale progress, baseline/generation
mismatch or marker mismatch/staleness latches VETO and stops. The counter is a
local sampled Worker observation, not authenticated GitHub job identity.

The drop-in clears ExecStart and invokes
`/<runner-install>/bin/Runner.Listener run --once` directly as the existing
unprivileged service user. It bypasses runsvc.sh's restart loop and sets
`Restart=no`; update/exit-code restarts are intentionally not handled.
**--once has a known upstream race that can occasionally accept a second job.**
An observed second Worker is stopped, its job is cancelled and must be rerun
after reset, with the counter/VETO/remote outcome retained as evidence. A stop
after the first Worker exits cancels nothing at that observation, but remains
subject to a new assignment racing the stop. This is BOUNDED CLOSURE, not a
server-enforced one-assignment limit or repair of unmanaged Listeners.

The host closes DIRTY/uncertain admission before idle waiting, except when a
fresh guest observation matches both immutable host completion/release receipts
for the single authorized job. It waits for that Worker to exit without a
pending latch, stop or dirty/busy escalation, then closes and applies the full
idle/absence/reset requirements. A released zero covers the first scan race;
busy without this bound release does not grant drain authority. UNKNOWN stop,
start or release delivery remains read-back-only, never permission to resubmit.
A pre-existing pending latch still exits before PVE calls.

The first clean HELD baseline has an explicit installation transition:
`runner-reset.sh --record-baseline --confirm-baseline <snapshot>` creates an
immutable host receipt after capture/boot verification; separately authorized
`--bootstrap-release --confirm-baseline <snapshot>` consumes it for the current
held session and coherent zero witness generation. Both require the exact
target/config identity, inactive and DISABLED runner, no Worker, no unsafe
guest admission state and no retained pending/STUCK/dirty-busy/veto/prior
release evidence. The receipt binds complete host/current/snapshot config
hashes and guest generation; bootstrap revalidates them under the host lock.
An immutable `bootstrap-used` claim precedes the shared normal completion,
release, read-back and once-only managed-start protocol. Lost replies are
UNKNOWN, never permission to resubmit, even after pending-clear or guest boot.
The timer remains dirty-only and never bootstraps from a zero witness. See the
runbook for the exact capture/receipt ordering and owner recovery boundaries.

Ordinary guest operations use a bounded 250 ms lock wait, shorter than the
500 ms completion-relative monitor interval. Exit 75 means no state mutation
or submission occurred; it refuses startup and skips that monitor tick without
a spurious failure-handler VETO. Safety `--hold`, including OnFailure, instead
publishes a root-only, atomic, file- and directory-synced `revoke-request` nonce
in persistent state **before** waiting up to two seconds. Exhaustion exits 1,
retains the request and leaves closure unconfirmed. The next monitor consumes
the request through the existing VETO/intent -> one stop -> read-back protocol;
start/status and release cannot authorize the revoked session even with a
fresh clean witness. Restart and runtime loss preserve that fence.

The nonce is retained, not unlinked: a concurrent publisher must never lose
its request to release cleanup. After confirmed original-stop settlement, a
new HELD session captures the nonce; only its validated host release makes
that acknowledgement usable. An unsettled restart preserves the older fence
and still vetoes. Each later hold publishes a fresh nonce, invalidating even
an in-progress release without overwriting its admission record. Freshness
remains mandatory, and a stuck lock or alert is not proof of stop. See the
runbook for recovery and NOT-RUN live acceptance.

Stopped read-back accepts inactive or failed only with no systemd job,
main/control process or populated unit cgroup (including descendant groups).
A failed ExecStartPre can leave a stopped unit. It cannot authorize release:
release requires disabled-for-boot, inactive and reconciled Result=success.
The host distinguishes held-unreconciled from release-ready held. Recovery
includes separately intent-logged `systemctl reset-failed`, never automatic
failure clearing. The baseline runner must be DISABLED, and the planned ZFS
snapshot must be NEWEST; both services are stopped for witness baseline reset,
and host/guest SNAPSHOT settings must match the new capture.

[Offline drain model](../../tests/ci/test_runner_drain.py) executes the real
host and guest protocol with platform fakes, starting from the captured clean
HELD baseline through explicit bootstrap, then concurrent monitor and full
host calls across repeated generations. Existing admission, identity,
reset and mutation regressions remain required. The
[runbook](../runbooks/runner-reset-egress.md#w11-source-status-and-unperformed-acceptance)
defines precise state/read-back semantics, deployment ordering and NOT-RUN
live acceptance (normal job completion, second-job detection and fault cases).
Source success is neither installed acceptance nor independent review.

Unmanaged Listeners, A4 forged busy, writable installation and storage identity
remain unresolved. Observed rootfs equality does not authenticate storage.
**Audit R1/R2 repair and the storage-boundary disposition must precede reliance
on reset.** Installed-version and required-check acceptance, exact targets,
snapshots and fault windows remain separate owner authorizations. No A01/C-01
closure, deployment readiness or publication authority is claimed.

Original proposal source base: `75e2a9f7a5a7dabe0a664cd4bbc9e55539192f94`.
Scope remains the self-hosted CI runner, not Hermes scheduling or worker
lifecycle. The canonical board is unchanged by this slice.

## Evidence and the problem

The [reset/egress runbook](../runbooks/runner-reset-egress.md),
[runner bundle](../../deploy/runner/) and
[hardening checklist](../ci-runner-hardening.md) describe the current source
controls and their limits. Source inspection for this proposal found:

- At the original proposal base, the root witness waited 0.5 seconds after
  each process scan. The uninstalled WITFIX2 source reduces that wait to 0.2
  seconds. Its criterion is
  **p99 scan time at 3,000 steady processes <= 100 ms and at least 4x lower than
  the pre-change p99 measured in the same run**, with p50/p90/p99 reported.
  This criterion is **NOT demonstrated live**; these changes have not been
  measured on the live runner.
  Scan + 0.2 s sleep + durable counter writes must stay well under
  `MAX_SCAN_NS = 1 s`; a median alone does not establish this margin.
  It retains a job counter, observation gaps, generation
  and monotonic scan progress. A scan
  gap over one second is DIRTY; the service watchdog is ten seconds.
- The runner depends on the witness and egress services through `BindsTo`
  and `After`. A recovered short witness stall can mark the guest DIRTY
  without making the witness service inactive, so that dependency does not
  stop the runner. A watchdog failure or witness death does stop it.
- The reset timer runs one minute after the preceding observation completes.
  The resetter samples idle before stopping the runner. Jobs can arrive
  back-to-back before either the timer or the idle window allows a reset.
- A host-side `pending` latch prevents automatic replay of an uncertain reset
  operation. It is not communicated as an admission veto to the guest. After
  guest start, a failed readiness or restored-zero check can leave that latch
  present while the runner remains active.
- A4 is independent of binary modification: job code can execute unchanged
  Listener/Worker binaries to forge busy. The current bound produces STUCK
  and leaves admission open. The runner also owns its installation and can
  modify binaries; self-update remains enabled. Executable paths and immediate
  parentage establish neither binary integrity nor service provenance.

The supplied independent `audit3-runner-REVIEW.md`, dated 2026-10-19, reviews
export target `72507766b1c5c32f55bc5a844d9473e3f0b5017f` and returns
**CHANGES_REQUESTED**. R1 identifies missing protected-target exclusions;
R2 reproduces a false clean witness read across concurrent multi-file updates;
R3 identifies unbound storage identity and extra mounts. The corresponding
guards/read protocol are still absent at this proposal's source base. This
proposal does not repair or close them, or assess other repair branches.
The auditor's probes and supplied live-reset outcome were read, not rerun.

The board retains older dry-run-only statements, while the current runbook
records owner-reported live enablement and one reset. Neither is a fresh
deployment probe here. No service, guest, credential, registration or fault
injection was accessed for this proposal. An observed reset is not proof of
clean admission or A01/C-01 acceptance.

## Threat model and required meaning of admission

Assume a job can execute arbitrary unprivileged code as the runner service
account, persist processes and change files writable by that account. Root
state, units, trusted script ancestry and host control remain outside its
authority. Job root access, guest escape or host compromise defeats this
model. Real permissions, ACLs, process injection restrictions and the writable
installation must be evaluated before relying on that boundary.

Distinguish three events: GitHub assigns a job; the local Worker prepares and
runs it; the resetter restores the guest. Blocking workflow steps after
assignment does not prevent assignment, and observing DIRTY does not erase
contamination. Here, **fail closed means the runner stops and stays stopped**
until authorized recovery establishes a new admissible generation. A failed
hook, a failed resetter or a STUCK alert alone does not meet that definition.
Stopping only the managed service is insufficient against a job-created
replacement listener using the writable installation and existing identity.

Two possible requirements need an owner choice:

1. **Bounded closure:** stop the managed runner after DIRTY/pending is detected,
   accepting detection latency and interruption of a current or assigned job.
2. **One job per restored generation:** let the first job finish, but never
   assign a second job to that generation; also withhold the first assignment
   until reset completion is settled. Polling plus a service stop cannot prove
   this atomically against the remote dispatcher.

DIRTY includes the expected first job itself once the witness observes its
Worker. A policy that stops on every nonzero counter may kill every first job.
Allowing an existing job to drain requires authoritative job identity and a
way to disable further assignment independently of that job; treating A4 busy
as such authority would restore the existing hole.

Any future option must preserve no-sudo, egress, witness uncertainty, protected
targets and persistent Sessions, graceful guest shutdown without automatic
force-stop, and durable intent / one submission / authoritative read-back.
UNKNOWN never authorizes retry. Keep `CI required result`, trusted-actor/fork
policy and merge enforcement. No job gains generic sudo, host credentials,
Proxmox access or a general root command service.

## Options at a glance

These are conditional design assessments, not acceptance results. "Bounded"
always leaves an observation/stop race. No row claims to repair A4 provenance.

| Option | Short-stall DIRTY admission | Back-to-back jobs | A4 forged busy | Complexity / cost |
| --- | --- | --- | --- | --- |
| A: job-started hook | May refuse steps if invoked; assignment already occurred | Only with a separate one-use grant; bypassable in this layout | Not authenticated; can deny service | Medium to high if privileged broker added |
| B: systemd clean gate and dirty stop | Bounded local stop with independent freshness monitor | Startup checks alone do nothing; reactive stop races | Can stop regardless of busy, but A4 remains | Medium to high; may interrupt first job |
| C: host stops runner on first dirty/pending detection | Bounded by host detection and stop completion | Shortens window; cannot eliminate it | Busy cannot veto stop under new policy; forgery remains | Medium to high; host/guest recovery protocol |
| D: ephemeral registration per restored generation | No second assignment; pre-first-job gap still needs a gate | Server enforces one assignment per ephemeral registration | Cannot grant a second job; can still block cleanup | High; registration authority and external reconciliation |
| E: retain current behavior | Open | Open | Existing STUCK behavior, admission open | Low change cost; residual risk retained |

## A. Root-owned job-started hook

GitHub documents `ACTIONS_RUNNER_HOOK_JOB_STARTED` as synchronous, after job
assignment and before execution, running as the runner service account. A
nonzero exit fails the job; it does not promise listener shutdown. There is
no built-in hook timeout. Hook selection can come from the environment or
installation `.env` file. See [GitHub's hook contract](https://docs.github.com/en/actions/how-tos/manage-runners/self-hosted-runners/run-scripts).

**Trust and first-job behavior.** Put the hook and all ancestors outside the
runner installation under root ownership, with no writable ancestry or ACLs.
Root ownership does not make the hook run as root. The existing witness state
is deliberately root-only and its reader requires root, so this hook cannot
simply call that reader. Do not make witness state job-writable or give the
runner general sudo to work around this.

The runner user cannot legitimately edit the root-owned systemd unit, but can
replace installation files, including `.env`, launch scripts and executables.
The upstream Listener [loads `.env` into its process environment](https://github.com/actions/runner/blob/main/src/Runner.Listener/Program.cs),
setting keys even when inherited from the service. A root-set environment
variable alone therefore does not establish a mandatory hook. A root-owned
leaf inside a writable parent can be replaced. A prior job can tamper for the
next launch, or bypass hook execution through changed binaries. A current
Listener need not reload `.env` mid-job for this to be a cross-job risk.

The upstream Worker [selects the hook during job initialization](https://github.com/actions/runner/blob/main/src/Runner.Worker/JobExtension.cs).
Its Worker exists by then; zero-counter admission can either pass or reject
the first job depending on witness timing. Allowing count 1 is not a fix:
the count measures observed PIDs, not authenticated job permits. A later
short-lived or missed Worker cannot safely be distinguished that way.

A stronger variant needs a root broker that atomically consumes one grant
for a verified reset generation, bound to the genuine service/job incarnation,
and never replenishes it on hook failure or listener restart. An independent
root monitor must stop the runner on refusal, timeout, missing hook invocation
or witness uncertainty. The host pending latch is not visible to a guest hook:
the broker would also need an authenticated host release, absent by default
after boot, as described in C. This requires service provenance and an enforceable
hook path/invocation boundary; the current layout supplies neither. It is
substantially more than installing a root-owned script.

**Failure and proof limits.** An honest hook can block workflow steps on a
known dirty generation. It cannot prove no assignment or pre-hook preparation
occurred, cleanup happened, or a compromised Listener called it. A broker adds
privileged IPC parsing, peer authentication, replay/duplicate handling, grant
crash consistency and denial-of-service surface. Use a fixed narrow protocol,
no job-supplied command/path/environment evaluation, and bounded execution.
On any uncertainty the proposed result is a latched stop, not an endless
hook or repeated failed jobs. A4 remains a provenance/availability residual.

**Original proposed acceptance cases (live execution remains NOT-RUN here):**

1. Exercise first-job hook entry before and after witness PID counting. Show
   the naive zero check's race; a redesigned permit must admit exactly once.
2. Queue two jobs with no idle interval; deny the second permit, prove no
   second workflow payload executes, and separately record assignment outcome.
3. As the job user, change `.env`, replace launch/binary files, change the
   selected hook, and try a second Listener. Treat any bypass as rejection of
   this option as a security boundary; demonstrate protected hook ancestry.
4. Inject broker death, hung hook, missing interpreter, grant-write failure,
   duplicate requests and forged caller/generation. Require no grant renewal,
   a stopped runner and no unsafe privileged operation.
5. Repeat the short SIGSTOP/SIGCONT gap and A4 fake pair; no uncertainty may
   issue a grant. Confirm an honest failing hook alone leaves a listener
   capable of receiving another job, documenting why a stop is required.

## B. Systemd startup gate plus runtime dirty stop

**Mechanism.** Propose a root-written admissible marker, maintained from a
coherent witness observation and a host-issued reset-release generation.
Start with no marker on boot or restart. Revoke it for gaps, stale progress,
DIRTY or reset pending. A root check in `ExecStartPre` validates ownership,
type, generation, freshness and release state; `ConditionPathExists` can be
an additional coarse check. The former must not inherit the unprivileged
runner's inability to read protected state: use a separately reviewed root
gate unit or a narrowly scoped privileged precheck, never a root Listener.

Systemd conditions check startup, not each job. File removal does not stop
an already active service. A false condition skips startup rather than
necessarily recording failure. `BindsTo` with `After` propagates loss of a
dependency's active state; it does not monitor arbitrary file contents. See
the upstream [unit manual](https://github.com/systemd/systemd/blob/main/man/systemd.unit.xml)
and [service manual](https://github.com/systemd/systemd/blob/main/man/systemd.service.xml).

An additional root admission-guard service must become inactive/fail on
revocation, with the runner bound to it. The witness can remain active for
evidence; deliberately failing it on every normal job would create restart
gaps and needlessly couple observation to admission. A freshness monitor must
be independently scheduled: a SIGSTOPped witness cannot revoke its own marker.
Preserve the witness/egress dependencies and sandbox. The witness's current
`ProtectSystem=strict` and restricted `ReadWritePaths` mean a marker outside
its state directory needs a deliberate permission/unit design, not a silent
expansion of write access.

**Failure and proof limits.** This can prove that the managed unit refused
startup or stopped after a local veto, under the trusted-unit assumptions.
It does not establish atomic job assignment. A sampled stop races queued
jobs and may interrupt the first legitimate Worker as soon as its PID makes
the guest DIRTY. Inspect effective `ExecStop`, signal handling, `KillMode`,
timeout and restart policy on the installed service: stopping a Listener is
not a proven drain-only operation. Do not add automatic force killing as
an unstated consequence. Stop failure must leave a durable veto and alert;
it cannot be called closed until read-back proves the runner stopped.

If clean markers alone are snapshotted, rollback can resurrect permission
while the host still has pending intent. A marker must be invalid on boot
until root reconciles the current host release. Witness recovery or marker
recreation must not automatically restart admission. A4 can trigger a stop
and deny service rather than hold admission open if busy is never a stop
veto; it still does not authenticate provenance. Extra units, marker races,
stale permissions, reboot ordering and restart loops are new attack surface.
Writable binaries or a replacement Listener still defeat service-only scope.

**Original proposed acceptance cases (live execution remains NOT-RUN here):**

1. Start with absent, stale, wrong-generation, symlinked or job-writable
   marker; require the runner inactive. Test file deletion during an active
   job to distinguish startup-only checks from runtime dependency stop.
2. Inject the existing three-second stall, witness SIGKILL and watchdog
   SIGSTOP. Record time from stale progress/gap to stopped runner, including
   a monitor delayed by CPU/I/O pressure. Recovery must not reopen admission.
3. Queue back-to-back jobs and observe first-job interruption, second-job
   races and GitHub outcomes. Test stop timeout and effective restart/kill
   policy; fail acceptance if only a failed unit, not stopped execution, results.
4. Restore a snapshot containing a stale clean marker with host pending still
   present; no runner start is allowed before an explicit matching release.
5. Run forged busy pairs and job-user marker/unit/IPC tampering. Record A4
   denial of service and attempt a job-created replacement Listener; do not
   treat the managed unit becoming inactive as proof that it cannot exist.

## C. Host-side stop before the idle window

**Mechanism.** Change the resetter's live policy to persist an admission veto
and stop the managed runner as soon as DIRTY is detected, before idle
sampling and regardless of authenticated busy. Preserve idle/Worker absence
as requirements for guest shutdown and rollback, not for closing admission.
Do not conflate this new stop policy with the current owner-deferred A4
policy. Existing status/dry-run modes must remain non-mutating observers.

Using only the existing timer still leaves its completion-relative interval
and probe latency. A guest-root dirty notification or more frequent host
observation can reduce latency; neither proves instantaneous closure. A
notification must only request a fixed identity-bound veto, never a host
command, path or reset. Root-owned host records remain authoritative.

**Pending requires an explicit protocol.** In the successful path, hold
admission closed across guest start, validate restored state while the
Listener is still held, settle reset completion, then durably authorize a
release for that generation. The guest boot must default to hold; its
snapshot cannot override host pending. This needs a narrow guest gate such
as B, or registration withheld as in D. Starting an enabled Listener and
checking zero afterward retains the current early-job hole.

On a pre-existing pending latch, current code exits before any PVE call.
Do not quietly insert a repeated stop into that branch. A future independent
admission-stop action needs its own durable intent and result, sharing the
single-operator/lock discipline. An uncertain stop is read back and reconciled,
not resubmitted by the next tick. If a failed original start left an active
runner, a hold must prevent admission without retrying that start. Failure
to deliver the hold means closure is unproven and requires operator recovery.

**Failure and proof limits.** This removes busy as a veto on a managed
service stop, so A4 cannot indefinitely keep that service admitting jobs
after observed DIRTY. It does not fix A4, storage identity, protected-target
guards, false clean reads or an unmanaged Listener. It can interrupt the
first job, and a job can start before detection/stop confirmation. A lost
host transport can leave the runner active, so host-only C cannot promise
fail-closed behavior on host failure. B's local hold can complement it but
still has its own observation latency. Additional root transport operations,
notification parsing, cross-boot state and uncertain outcomes increase
complexity; no generic job-to-host execution channel is acceptable.

**Original proposed acceptance cases (live execution remains NOT-RUN here):**

1. In the fake reset command log, require durable stop intent and confirmed
   service stop before any idle waiting or shutdown. DIRTY plus A4 busy must
   attempt the authorized stop; read-only modes must issue no mutation.
2. Inject stop transport timeout, lost response, host crash and lock overlap.
   Restart the observer; assert no repeated stop/reset submission and retain
   UNKNOWN intent. Confirm closure only from authoritative service read-back.
3. Inject failures after guest start, before restored-state validation, while
   settling pending and during release delivery. Reboot/restore with pending
   present; admission stays held through every crash point and duplicate
   release messages cannot open another generation.
4. Run the short-stall and continuously queued-job scenarios; measure the
   actual maximum observed detection/stop window and lost/failed job behavior.
   A second job inside that window disproves strict per-job isolation.
5. Test a malformed/spoofed dirty notification, stale generation, protected
   target and storage drift. No unauthorized target or arbitrary command may
   be reached; missing notification or host outage must be reported honestly.

## D. One-job ephemeral runner, re-registered after each reset

GitHub documents that `--ephemeral` registration receives one job and is
automatically deregistered afterward. It also warns that shutdown of a
persistent runner does not guarantee no assignment. This is the only option
here with a documented server-side one-job assignment property. See
[ephemeral runner semantics](https://docs.github.com/en/actions/reference/runners/self-hosted-runners#ephemeral-runners-for-autoscaling).

**Proposed lifecycle.** Restore a clean, unregistered baseline with the
Listener held; validate witness, no-sudo, egress and storage; reconcile pending
and record a new host generation; register once as ephemeral for the approved
repository/group/labels; read back that binding; then release the first job.
After completion, failure or cancellation, quarantine and reset before any
new registration. Never restore an already-consumed registration from the
snapshot. A fresh registration is not evidence that the guest was cleaned.
No assumption is made that every failure reaches normal deregistration.

This needs an owner-selected registration authority outside the job boundary:
for example an approved GitHub App installation identity or suitably scoped
access token. For repository registration, GitHub's
[REST contract](https://docs.github.com/en/rest/actions/self-hosted-runners#create-a-registration-token-for-a-repository)
requires appropriate administrative permission; the issued registration token
expires after one hour. Repository and organization scopes differ and must
be selected explicitly. No credential values, file locations, enrollment
commands or credential handling implementation are proposed here.

The owner must assign custody, short-lived registration delivery, removal
and stale-registration reconciliation, and safe external evidence retention.
The authority to mint another registration must never be available to job
code. The runner necessarily uses its runtime identity; ephemeral mode does
not make that identity or the first job's data immune to compromise. Registration
material must not survive in the reset snapshot or appear in workflow logs.

**Failure and proof limits.** This prevents a second assignment to the same
ephemeral registration, including a malicious first job keeping that Listener
busy. A4 can still prevent cleanup or cause denial of service; it cannot
authorize the next registration. A short stall before the first assignment
can still admit that one job unless B's hold/freshness control also applies.
It proves neither secure erasure nor coherence of the current witness reader.
If reset, registration, remote read-back or release is unavailable/UNKNOWN,
keep the Listener held and reconcile the original operation without registering
again. A replacement Listener must not gain a fresh reusable registration.

This is a larger change: a trusted registration lifecycle, external record
custody, remote identity reconciliation, rate-limit/outage behavior, image
update policy, and recovery after a job never completes. It may be out of
scope because the present resetter needs no new credential and has no
registration service. It must not become a second Hermes scheduler or add
Proxmox credentials/tools to jobs. Owner architecture and credential decisions
must precede a separately scoped implementation.

**Original proposed acceptance cases (live execution remains NOT-RUN here):**

1. Queue two synthetic jobs; server assignment evidence must show exactly one
   on the first registration, even with a continuously busy or restarted
   Listener. The second stays queued until a verified new generation exists.
2. Test successful, failed, cancelled, never-finished and disconnected first
   jobs. Reconcile server identity and terminal outcome; do not assume local
   process exit implies remote deregistration or permission to register again.
3. Inject reset failure, registration timeout/lost response, expired delivery,
   API denial/rate limit and crash before release. Require held/stopped runner,
   no duplicate registration and no new generation on uncertain completion.
4. Restore the baseline repeatedly; assert it contains no active/consumed
   registration. A job-user fake pair or replacement Listener must not obtain
   another registration or access the external registration authority.
5. Stall the witness before the first assignment and during the first job.
   Verify the local veto where included; distinguish that from the server's
   one-job property. Test artifact/cache erasure and external sanitized evidence
   continuity separately, with no credentials printed or retained in snapshots.

## E. Retain the existing controls and document the residuals

**Mechanism and cost.** Make no admission change; keep the witness, watchdog,
egress, no-sudo, timer, idle checks, pending latch and loud STUCK behavior.
This adds no privileged attack surface and has the lowest implementation
cost. It preserves availability through short stalls and busy jobs at the
cost of allowing more jobs on a contaminated generation.

**Failure and proof limits.** Short-stall DIRTY admission, back-to-back jobs
and A4 busy deferral all remain. Pending can coexist with an active runner.
Witness-death stop behavior does not make a recovered active witness safe for
admission. This option does not meet either stronger admission requirement;
it is an explicit owner risk acceptance, not a claim of fail-closed behavior.
The independent audit findings still require their own disposition.

**Proposed characterization tests, all unexecuted here:**

1. Repeat the three-second SIGSTOP/SIGCONT test; record DIRTY and still-active
   runner, then demonstrate a queued job can start before reset.
2. Queue two back-to-back jobs and retain workspace/cache canaries across the
   boundary; demonstrate why periodic reset is not per-job isolation.
3. Run the A4 forged pair to the tick bound and read STUCK plus open admission.
   Inject start/readiness failure and read pending plus actual runner state.
4. Retain SIGKILL/watchdog controls showing that those distinct failure modes
   stop the runner; do not generalize them to short stalls or pending.

## Verification strategy and release boundaries

Use the existing private process trees, monotonic-clock fixtures, fake
`pct`/`systemctl` logs and guard mutations in
[runner hardening tests](../../tests/ci/test_runner_hardening.py),
[identity tests](../../tests/ci/test_runner_identity.py) and
[identity mutation tests](../../tests/ci/test_runner_identity_mutations.py).
Add deterministic barriers at grant consumption, marker revocation, stop,
pending completion and release. Replay audit R2's stale-progress-to-fresh-gap
interleaving: no gate may combine a cached zero with fresh progress. This
requires a coherent committed observation protocol before any witness-derived
admission claim; copying the current reader behind a new marker is inadequate.

For any selected option, preserve existing regression/mutation coverage and
add the option-specific tests above. Fixture success proves source behavior
only. Installed acceptance needs independent exact-commit review, artifact
hashes, actual service ownership/ACL/cgroup and binary-layout inspection,
and owner-authorized real fault injection. Record first-job execution, a
continuously queued second job, short stalls, death/watchdog, A4, restart,
host outage and every pending crash point. Correlate monotonic root evidence
with remote assignment and check results; a local unit state alone is not
remote admission proof. Do not rerun lost jobs automatically to hide outcomes.

Use harmless workspace/cache canaries as in runbook step 8; verify erasure,
filtering and no-sudo after restoration separately. Retain evidence outside
the rolled-back guest without storing secret-bearing job output. Branch
protection must still refuse absent, skipped, failed and cancelled required
checks. Any skipped, failed or unperformed acceptance cell stays OPEN.

## Recommendation

Recommend **D with a root-controlled boot/release hold and freshness veto**
as the direction to evaluate if the requirement is a first job that completes
followed by no second assignment until reset. Its server-side limit avoids
relying on a sampled stop to win a back-to-back assignment race. This requires
a separate owner-approved architecture and credential scope; it is not a
small patch to the existing timer and does not by itself close pre-first-job
stalls, A4, writable-install risk or A01/C-01.

If the owner wants a smaller interim mitigation and accepts job interruption,
evaluate **B plus C**: a local latched stop on uncertainty, host admission
closure before idle waiting, and a held boot until reset release. Require
audit R1/R2 repair and storage-boundary disposition before relying on the
reset path. Label the result bounded closure, not strict per-job isolation.
Do not recommend A alone as a security boundary in the writable installation.
Choose E only through explicit acceptance of the continuing admission gaps.

## Decisions reserved to the owner

1. Select the admission requirement: bounded stop with possible job loss, or
   one assignment per restored generation with the first job allowed to finish.
   Specify tolerable latency, availability loss and manual job recovery policy.
2. Choose D, an interim B+C evaluation, or E; authorize a separate implementation
   scope and independent review. This proposal grants none of those approvals.
3. Decide whether DIRTY/busy, observation uncertainty and STUCK must close
   admission despite an active job, superseding the deferred A4 stop policy;
   separately decide service-provenance and writable-install/self-update policy.
4. For D, choose registration scope and authority, custody and enrollment,
   remote reconciliation and evidence retention. Approve any new credential
   use separately; this task authorizes no credential access or registration.
5. Approve the host/guest generation-release and recovery contract, including
   default hold after boot, pending/UNKNOWN handling, stale snapshots and stop
   failure. Decide audit R1/R2 and R3 disposition without waiving invariants.
6. Authorize exact live targets, service changes, snapshots and fault-injection
   windows only after reviewed implementation and offline checks. Require
   installed-version and required-check acceptance before any closure claim.
   **W11 B+C source/fixtures are implemented; deployment and live acceptance
   remain unperformed. A01/C-01 remains OPEN.**
