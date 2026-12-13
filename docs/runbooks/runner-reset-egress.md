# Runner snapshot reset and guest egress

## RUNNERFIX source update, 2026-12-04 (not deployed)

Source fixes for the 2026-12-04 runner-stack audit (F1 P1; F2, F4 P2; F7, F9
P3). Nothing here was deployed or run against a live guest.

### Symptoms addressed

- **Silent strand on a clean counter (F1).** The witness counter is 0, but
  the guest is no longer released: the host closed it after a failed Worker
  probe, the guest monitor vetoed it (`marker-stale`, `monitor-invalid`,
  `revocation-pending`, OnFailure `--hold`), the guest or PVE host rebooted
  (a new HELD session), or the Listener exited without a job. Before: every
  later tick logged `dirty=clean idle=yes` and exited 0, with no admission read
  and no ALERT, and the runner stayed down.
- **`pending step=release` after ordinary lock contention (F2).** `--release`
  lost the 0.25 s admission-lock wait and returned the typed
  `lock-busy:no-submission` reply (exit 75), which the host treated as an
  UNKNOWN delivery and latched.
- **A read-only `--status` revoking a running job (F4).** `--status` held the
  exclusive admission lock while it ran the witness observation, so the
  monitor could not refresh the 2 s marker and then vetoed with
  `marker-stale`, stopping the Listener mid-job.
- **`__pycache__` under `/usr/local/lib/homelab-runner` (F7)** after
  read-only witness calls from the host or the unsandboxed precheck.

### What changed

- Host (`runner-reset.sh`, `host-admission.sh`). On a clean tick, once this
  host has released the guest at least once (a `completed-*` receipt exists)
  or holds an `admission-veto` record, the resetter reads `--status`
  (read-only) before the idle loop:
  - `released:`/`running:` bound to both host receipts, with
    `systemctl is-active` of the runner reporting `active` (exit 0): unchanged,
    no mutation.
  - A conversion: `held:`/`held-unreconciled:` (the runner unit is stopped);
    or released and the Listener stopped without a job. This is either the
    baseline-18 reply `stopped:SESSION:TOKEN:GENERATION` (the precheck ran,
    the unit is inactive or failed with no process or cgroup, no job seen,
    count 0), or, on baseline 17, `released:` plus `systemctl is-active`
    reporting `inactive` (exit 3). A conversion takes the ordinary dirty path:
    hold read-back, idle proof, shutdown, rollback, start, fresh release. A
    fresh rollback replays nothing; it is the designed way to get a clean
    released guest. The #195 unused-release step is a conversion too.
  - On baseline 17 a **failed** released unit makes `--status` itself fail
    (`runner boot/failure state unreconciled`), so the host sees an
    inconclusive read: ALERT + refuse every tick (manual). Baseline 18 proves
    that state as `stopped:` and converts it.
  - Anything else (read failure, timeout, lock busy, `unknown:`, `finished:`,
    unbound or malformed reply, inconclusive runner state, a host-closed
    session differing from the guest's held session, host stop `UNKNOWN`):
    `ALERT: clean witness ...` and `REFUSE`, exit 1, with no mutation, on every
    tick. The repeated-refusal alert policy then fires.
  - A host that never released the guest (no `completed-*`, no
    `admission-veto`: before the explicit first release) is unchanged. The
    first release stays the operator bootstrap transition.
- Host: bounded conversions. The host keeps
  `/var/lib/homelab-runner-reset/clean-conversions`: identity, `conversions=N`
  and `released=TOKEN|-`. It is mode 0600, atomically replaced, file- and
  directory-synced, and survives host reboot. Each live conversion writes N+1
  **before** the hold, shutdown or rollback it authorizes.
  - Conversion 1 logs `WARNING`. Conversion 2 logs
    `ALERT: consecutive clean-tick conversion 2 of limit 3` and still resets.
  - The third consecutive conversion does not reset. It logs
    `ALERT: clean-tick conversion 3 reaches limit 3`, writes the existing
    `stuck` latch and refuses. Every later invocation refuses before any PVE
    call until owner recovery.
  - The limit is 3: one conversion is the normal recovery from a reboot or veto
    and one more rules out a transient on the fresh boot. A third means the
    fresh rollback itself does not yield a usable runner, so each further
    rollback would only churn.
  - The count returns to 0 only on positive evidence. Either a job was
    admitted (a dirty counter with the guest `released:`/`running:` bound to
    the host receipts, the `authorized` path), or the same bound release read
    back released with an active runner on two consecutive clean ticks (it
    stayed released across a tick). One released tick only records the token.
  - The ordinary dirty-idle reset, dry-run and `--status` never change the
    record.
  - The host creates a zero record only at its first-ever closure or first
    release (no prior `completed-*`), or on positive evidence. A missing (for
    example deleted) or malformed, wrong-mode, wrong-identity or over-limit
    record makes any conversion refuse with
    `ALERT: clean-tick conversion record missing or invalid`, every tick and
    with no mutation. It is never silently reset to zero.
  - Owner recovery, after reconciling the guest by read-back:
    `runner-reset.sh --reset-conversions --confirm-reconciled` sets the record
    to 0. It is host-local, makes no PVE call and is refused while `pending`
    exists. Then clear `stuck` with the existing STUCK owner procedure. A
    host upgraded while its guest is stranded (records from before this
    change, no counter) needs this one command before the first conversion.
- Host. `--release` returning exactly exit 75 with
  `lock-busy:no-submission` is a proven non-submission: the host records the
  guest's (read-back held) session as `stop=CLOSED`, deletes the undelivered
  `release-TOKEN` authorization (keeps `completed-TOKEN`), clears
  `pending step=release` and refuses this tick. The next tick takes the full
  reset above. Every other release failure, including exit 75 without that
  reply, still latches `step=release` (UNKNOWN).
- Guest (`admission.py`). `--release` waits up to 5 s for the lock
  (`RELEASE_LOCK_WAIT_SECONDS`, was 0.25 s). `--status` takes no lock: it
  reads the durable record and boot session before and after the read and
  reports the typed `lock-busy:no-submission` (exit 75) if they changed. The
  monitor's checks, freshness bound and stop rules are unchanged. A monitor
  tick on an already `stop=CLOSED`, unchanged HELD/VETO record whose unit
  reads back stopped no longer rewrites the record (F9); if the unit is no
  longer stopped, the original durable UNKNOWN + ALERT path runs, still
  without a second stop submission.
- Guest (`job-witness.sh`). The `worker_identity.py` loader sets
  `sys.dont_write_bytecode = True` before the import. The other Python
  invocations run a script as `__main__` and import only the standard
  library, so they write no bytecode into the installed tree.

### What remains manual

- A host `admission-veto` with `stop=UNKNOWN` and any existing `pending` latch
  still need the manual read-back procedures in this runbook. They now raise
  an ALERT on every clean tick instead of passing silently.
- A host-closed session with a guest that has since rebooted into another
  held session refuses with an ALERT on every tick. Reconcile it by
  read-back; it is not reset automatically.
- A persistent cause of held-and-clean guests ends in STUCK after two
  conversions (see bounded conversions above). Recover with
  `--reset-conversions --confirm-reconciled` and the STUCK owner procedure,
  after finding the cause.
- On baseline 17, a released runner unit that failed refuses with an ALERT
  every tick (the guest cannot prove it); baseline 18 converts it.
- F3 (revocation between confirmed release and the runner start still
  latches `step=start-runner`), F5 (a full guest state filesystem turns a
  hold into UNKNOWN), F6 (100 ms witness publication window) and F8 (host
  mutation timeout 100 s against a guest worst case of about 112 s) are
  unchanged. See the 2026-12-04 RUNNERFIX notes for the recommendations.

### Deployment note

- Host files: `/usr/local/lib/homelab-runner/runner-reset.sh` and
  `host-admission.sh` on the PVE host. `common.sh` is unchanged. New host
  state: `clean-conversions` (see above) and the `--reset-conversions` mode. Deploy them
  with the usual procedure: stop `homelab-runner-reset.timer` and confirm
  that no reset is in flight, back up the installed files, install atomically
  (root-owned, not group/other writable), run `runner-reset.sh --dry-run` and
  `--status` and read the output, then restart the timer.
- Guest files: `admission.py` and `job-witness.sh` in
  `/usr/local/lib/homelab-runner/` inside the runner guest. They are part of
  the rollback snapshot, so they take effect only with a new baseline
  `runner-filtered-18`, created and recorded through the
  [deployment plan](../development/ci-reliability-deploy-plan-20261201.md).
  Units, drop-ins and `worker_identity.py` are unchanged.
- The host change works with the current guest files (baseline 17). Its
  only guest contract is the existing `--status` replies and the `--release`
  exit 75 + `lock-busy:no-submission` reply, which baseline 17 already
  returns. It also accepts the new baseline-18 `stopped:` reply. Every other
  reply stays inconclusive (ALERT + refuse).
- Host-first risk on baseline 17: the old `--status` holds the guest's
  exclusive admission lock while it runs the witness observation and
  `systemctl show`. Before, the host read it only while a job ran (counter
  1). With this host it runs on **every clean tick** of a released guest. If
  one read keeps the lock longer than the monitor can tolerate, the monitor's
  2 s marker freshness bound (`MAX_AGE_NS`, about 1.5 s of lock hold) vetoes
  the idle runner. The next tick then converts it, and with the bounded
  counter that may end in STUCK. A job assigned in that window can be cut.
  - Measure on baseline 17 before enabling the timer. On the guest, as root,
    time about 20 consecutive read-only reads while the runner is released
    and idle, and again during a CI job:
    `time /usr/bin/python3 -I -S /usr/local/lib/homelab-runner/admission.py --status`.
    Count monitor vetoes in the same window
    (`journalctl -u homelab-runner-admission-monitor.service` for
    `marker-stale`).
  - Proceed host-first only if the maximum is well below 1 s and no
    `marker-stale` appears. Otherwise deploy host and guest together.
  - Either way, ship baseline `runner-filtered-18` promptly: its `--status`
    takes no lock.

## RELBIND source update, 2026-12-02 (not deployed)

Symptom: a normal reset reaches `intent=release`, then reports
`REFUSE: release binding mismatch` and retains `pending` with `step=release`.
A later `held:<session>` with the receipt's session does not by itself prove
whether the release was applied, revoked, or ever used. Ordinary `--status`
intentionally remains compatible: it reports both HELD and VETO as held when
the managed unit is stopped and reconciled.

The supplied second-incident journal records monitor exit 1, its OnFailure
handler starting, and that handler reporting `closed` at 01:43:23, between
host release intent at 01:43:21 and mismatch at 01:43:25. This proves failure
handling ran in that window. The inferred trigger is a monitor lock timeout
reading the old publication sequence between the durable RELEASED record and
the matching marker. That unlocked check treated the missing marker as a
safety failure. The journal does not identify the exact failed predicate;
expired authority or another contention check failure remains possible.
A capture of the failing contention predicate (record phase and marker
presence/binding/age classification, without token values) would decide it.

The new sequence durably consumes a release in **RELEASING**, persists its
marker, then commits **RELEASED**. Neither RELEASING nor its marker authorizes
a start. A contended monitor can defer during publication; a monitor that
acquires the lock after an interrupted publication vetoes it. Genuine expired,
dirty, malformed or revoked authority still fails closed. No freshness limit,
stop rule or mutation retry changes. Both the first revocation reason and a
`start_attempted` bit are durable; the privileged start precheck writes that
bit before granting permission. Legacy records lack unused-start proof and
cannot qualify for automatic settlement.

After successful delivery followed by exactly the same session's held status,
the live resetter can request the bounded, read-only operation
`--release-status SESSION TOKEN GENERATION`. Its only successful reply is
`revoked-clean:SESSION:TOKEN:GENERATION:REASON`, proving all of:

- The consumed binding matches a durable VETO, stop CLOSED in that session,
  a retained reason, no start permission and no consumed job.
- The runtime marker is absent; the managed unit is disabled, inactive,
  successful, with no pending job, PIDs or populated cgroup, and its main
  start timestamp is zero.
- Fresh witness admission and coherent observation agree on the release
  generation, counter zero and no Workers. Witness gaps or stale evidence refuse.

The host additionally requires both exact protected completion/release receipts
and its current `step=release` intent. It saves the current session's veto with
an `unused` release binding before clearing pending, and logs
`release not in effect; guest held` with the fixed reason code. It does not
start the runner. The next timer cycle performs the ordinary idle checks and
full shutdown/rollback/start cycle even if the witness remains clean. An
ordinary historical veto without this new binding keeps its previous behavior.
This proof is bounded to the managed unit and audited privileged precheck; it
does not establish absence of arbitrary root-started processes or remote jobs.

Lost delivery replies, unavailable read-back, dirty/stale witness, different
binding, incomplete stop, any start permission, pre-existing pending, bootstrap
release and UNKNOWN runner start retain the pending latch. A clean counter
alone never clears it. A revocation occurring after confirmed release but
before the separate start can still fail that start and require reconciliation.

### RELBIND read-back and manual recovery

Use audited private variables `RUNNER_VMID`, `RUNNER_SERVICE`, `SNAPSHOT`,
`RUNNER_DIR` and `RUNNER_UID`. Keep receipts and token-bearing output private.
Read the original host pending, admission-veto, completion and release records
under `/var/lib/homelab-runner-reset/`; compare every identity field, not just
the session. On the host, these commands are observations:

```sh
pct status "$RUNNER_VMID"
pct exec "$RUNNER_VMID" -- /usr/bin/python3 -I -S /usr/local/lib/homelab-runner/admission.py --status
pct exec "$RUNNER_VMID" -- /usr/local/lib/homelab-runner/job-witness.sh --read-admission "$SNAPSHOT"
pct exec "$RUNNER_VMID" -- /usr/local/lib/homelab-runner/job-witness.sh --read-observation "$SNAPSHOT"
pct exec "$RUNNER_VMID" -- systemctl show "$RUNNER_SERVICE" -p ActiveState -p Job -p MainPID -p ControlPID -p ControlGroup -p UnitFileState -p Result -p ExecMainStartTimestampMonotonic
pct exec "$RUNNER_VMID" -- /usr/bin/python3 -I -S /usr/local/lib/homelab-runner/worker_identity.py --probe "$RUNNER_DIR" "$RUNNER_UID"
pct exec "$RUNNER_VMID" -- journalctl -b -u homelab-runner-admission-monitor.service -u homelab-runner-admission-failure.service -u "$RUNNER_SERVICE"
```

Also inspect the protected guest `admission.json`, boot session and marker
presence locally; never paste their token values into an incident report.
Confirm canonical cgroup emptiness and authoritative original PVE/systemd
operation outcomes. On the new bundle, the bound `--release-status` query can
corroborate unused revocation, using the exact private receipt fields.

The supplied incident report describes this manual recovery sequence; it was
not performed or independently verified by this source change. Each live
mutation still needs the owner's exact confirmation and a durable intent:

1. Stop `homelab-runner-reset.timer`; confirm it is inactive and no reset
   service or platform action remains in flight. Stopping the timer alone
   does not settle an outstanding action.
2. Confirm the same session/generation by read-back, held admission, runner
   never started in that boot, clean witness and no Worker. Preserve original
   journals and receipts. Any uncertainty stops recovery; never resend release.
3. Run `runner-reset.sh --clear-pending --confirm-reconciled` once. This clears
   only the reconciled latch. **Retain `admission-veto` and all receipts.**
4. Run one authorized `runner-reset.sh --live` full reset and read back its
   original completion, new session/generation and managed unit state. On an
   older bundle a clean held counter may cause a no-op: that is not a completed
   reset. Keep the veto and obtain the existing separately authorized witness
   quiescence/full-reset procedure rather than altering counters or receipts.
5. Restart `homelab-runner-reset.timer` only after successful reconciliation
   and reset read-back; confirm its active state and subsequent observations.

The fix removes manual pending-clear only for the narrowly proven current
unused revocation above. Existing incident latches still need manual recovery.
Guest `admission.py` is in the rollback snapshot: install the coherent bundle
and create/verify a new baseline through the
[deployment plan](../development/ci-reliability-deploy-plan-20261201.md).

## CIFIX source update, 2026-12-01 (not deployed)

The [reliability analysis](../development/ci-reliability-20261201.md) and
[ordered deployment plan](../development/ci-reliability-deploy-plan-20261201.md)
record the new source contracts and current evidence limits. Dated operational
claims below are historical, not a statement of the installed version today.
The workflow now needs one acquisition and a baseline containing Go 1.24.11's
complete toolcache entry (Go 1.27.5's since 2026-12-13; see
[the preserved workflows](../../deploy/runner/workflows/README.md)). Deploy and verify that new snapshot before publishing
the workflow. Hosted-runner and actor restrictions remain in force.

During a closure completed in the current invocation, a Worker probe transport
status 2 may receive at most two additional read-only observations. Each requires
the same session's terminal, empty unit/cgroup proof first. The additional
observation budget is at most 212.2 seconds; persistent uncertainty refuses.
A newly closed clean boot must pass the full idle/reset path before release.
This is not automatic recovery of an existing veto: UNKNOWN pending operations,
STUCK, old admission vetoes and witness gaps retain their reconciliation rules.
No stop, shutdown, rollback, release or start is retried. Read-only probe
transport timeout cleanup never permits killing a Worker.

The process prefilter now tolerates an incarnation change only when a fresh,
stable executable observation proves an unrelated process. Worker/Listener
ambiguity, bad layout, denied reads and incomplete exit proofs remain unknown.
The same helper serves the witness; historical teardown cuts still need correlated
guest journals and scan timing before claiming resolution. Do not relax the
one-second coverage budget. Use the deployment plan's 20-run/seven-day acceptance
record; offline passes alone do not close A01/C-01.

> **NOT INSTALLED — source only.** Following the owner's 2026-10-27 rollback
> decision, the live runner runs the pre-W11 witness. These reviewed witness
> liveness and scan-cost changes are merged as source for a possible future
> deployment; no installation or measurement of these changes on the live runner
> has happened. Benchmark acceptance (**p99 scan time at 3,000 steady processes
> <= 100 ms and at least 4x lower than the pre-change p99 measured in the same
> run**) is **NOT demonstrated live**. Behavior below describes source contracts
> and future acceptance procedures; dated operational reports are historical.

This runbook covers the owner's 2026-10-17 reset/egress decisions and the
2026-10-20 STUCK-stop policy below. The earlier live reset was reported deployed,
with scoped four-run step 8 acceptance reported by the supplied DOCSREF task on
2026-10-20; the board records execution on 2026-10-19. The newer STUCK-stop
policy is a source change only; its deployment and live acceptance remain
separate owner-run steps.
The PVE host rolls back one configured unprivileged LXC; root-owned nftables
inside that guest restricts OUTPUT. No new credential is required. No live
installation, storage move, snapshot, connectivity check, GitHub run or reset
was performed by this change. **A01/C-01 remains OPEN.** Independent review of
the exact delivered commit and owner authorization precede installation.

## W11 source status and unperformed acceptance

**W11b, 2026-10-25 — BOUNDED CLOSURE; source and offline fixtures ONLY.
A01/C-01 remains OPEN.** The owner-selected B+C design now permits one
observed job to drain per released generation. A normal first Worker no
longer triggers a stop. This is not strict per-job isolation or a guarantee
of one remote assignment. No live service, PVE, snapshot, registration,
network or GitHub operation was performed. The historical live order and
STUCK discussion below describe the earlier bundle; their enabled-boot,
wait-until-idle and active-runner-before-validation instructions are **not
the W11b installation or recovery procedure**.

### Generation and witness protocol

`admission.py` accepts only fixed guest-root operations. Its root:root 0600
`/etc/homelab-runner/admission.conf` contains exactly `GUEST_SERVICE` then
`SNAPSHOT`, one `key=value` line each. Host `--session` checks both bindings.
There is no job notification endpoint, arbitrary command or supplied target.
State directories under `/var/lib/homelab-runner-admission` and
`/run/homelab-runner-admission` are root:root 0700 with protected ancestry;
records and markers are regular 0600 files. `/run` must be volatile.

Boot issues a fresh session in **HELD**, removes any admissible marker and
preserves any original stop identity and UNKNOWN outcome, including across
same-boot gate restarts and interrupted initialization. A restored disk
marker never grants boot authority. Only a host release following completed,
validated reset, or the explicit installation bootstrap below, can consume
that session once. `--read-admission` still
requires a zero witness counter for release and startup. The separate
`--read-observation` returns a coherent generation/counter/Worker sample for
monitoring a released generation; it does not authorize a release.

The witness commits a root-owned atomic `observation` after each scan's
counter writes, including its monotonic scan-start time and current Worker
PID set. Reading requires a live witness, matching baseline, generation and
observer marker, no gap, fresh progress (at most one second), and coherent
surrounding state. A counter/sample publication collision waits up to 100 ms
for a coherent record; a persistent mismatch refuses. Gaps, stale records and
generation/baseline mismatch are never retried away. A PID that reappears after observed absence increments the counter again.
Replacement wholly between scans remains a sampling limit. No new independent process probe is paired with an old
zero counter. This is sampled executable/parent identity, not GitHub job
identity or service provenance. The admission marker has a two-second age
limit and must match session, release token and witness generation.

| Released-generation observation | Action |
| --- | --- |
| Counter 0, no Worker, no job recorded | Await the first job; a clean start is permitted. |
| Counter 0 -> 1, exactly one Worker | Consume the generation's sole job allowance durably (`job=1`); keep the running job alive and refresh the marker. |
| Counter 1, no Worker | The allowance is consumed, including a short job missed between monitor ticks. VETO and close the managed Listener through durable stop intent and read-back. |
| Counter >= 2 | Detectable second assignment: VETO and stop, even if a Worker is running. |
| Counter returns to 0 after consumption, or Worker/count inconsistency | VETO and stop; never replenish the allowance. |
| Gap, stale progress, dead witness, baseline/generation mismatch, missing/unsafe/mismatched/stale marker | VETO and stop regardless of a running job. |

A consumed generation cannot pass a new start check. Witness recovery,
marker recreation and duplicate release cannot reopen it. The independent
monitor runs every 500 ms **after completion**, with 100 ms timer accuracy;
these thresholds are not measured maximum closure latency. Scheduling,
storage, transport and service shutdown add delay. The monitor and failure
units have `StartLimitIntervalSec=0`. A genuine monitor launch/check failure
activates the fixed root `--hold` failure service. A successful oneshot is
normally inactive; the runner is bound to the persistent boot gate, not the
transient monitor's active state.

### Listener and stop semantics

The managed runner drop-in clears the existing `ExecStart=` and replaces it
with this exact command shape, substituting the audited absolute installation
path at deployment:

```ini
ExecStart=
ExecStart=/<runner-install>/bin/Runner.Listener run --once
Restart=no
```

The Listener keeps the original unprivileged User/Group and working directory.
`runsvc.sh` is bypassed because its service-host restart loop can launch another
Listener; update/exit-code restarts are intentionally not handled. Updates and
unexpected exits require operator reconciliation. Preserve witness/egress
`BindsTo`/`After`, the fixed privileged precheck and `SendSIGKILL=no`.

**`--once` has a known upstream race that can occasionally accept a second
job.** The counter >= 2 path makes an observed second Worker visible as a
latched VETO and stopped service. A job that already started in this race
window is cancelled and must be rerun after reset; record its remote outcome
and root witness/admission evidence. Do not automatically rerun it or claim
that unobserved short-lived jobs cannot occur. For the normal first-job path,
the Listener exits itself, or the monitor stops it after the Worker disappears.
A stop with no Worker present cancels nothing at that observation; a new
assignment can still race that observation and the stop.

Closure records VETO (or boot HELD) and original stop UNKNOWN durably, removes
the marker, makes at most one stop submission and reads back the unit.
`stopped()` accepts `ActiveState=inactive` **or `failed`**, empty `Job=`, zero
`MainPID` and `ControlPID`, and no unit child processes: either systemd reports
no allocated `ControlGroup`, or the canonical cgroup v2 `cgroup.events` reports
hierarchical `populated 0`. A missing/inaccessible/noncanonical cgroup, populated
children, incomplete/duplicate properties or transitional unit state is UNKNOWN.
This requires cgroup v2 on the installed guest. `failed` can mean ExecStartPre
refused before launching any Listener; it is stopped evidence, not permission
to release. Do not issue an unnecessary stop to erase that failed state.

Timeout/lost reply never proves closure. Later ticks reconcile the original
stop without resubmission. A failed command or a durable veto alone is not a
stopped runner. No force-stop, automatic SIGKILL or cleanup of persistent
Sessions is introduced.

### Host draining, locking and recovery

The host retains its exclusive reset lock, target/config/storage revalidation,
immutable completion/release receipts and pending latch. DIRTY or observation
uncertainty closes admission before idle waiting, regardless of forged busy.
The only drain exception is a fresh guest release/running observation whose
session, token, generation and full target binding match **both** protected
host completion and release receipts. A released zero also covers the first
Worker arriving just before the next witness scan. Busy alone grants nothing.
The authorized job defers reset without a stop, pending latch or dirty/busy
escalation; the host waits for Worker exit through subsequent observations.
After exit, admission closes and the full existing idle interval and final
Worker-absence check still precede shutdown/rollback. Unmanaged busy can still
prevent cleanup and trigger STUCK, which remains owner-cleared only.

Ordinary guest operations (monitor, session, status, bootstrap-status, release
and boot) wait up to **250 ms** for the shared lock, less than the monitor's
500 ms completion-relative interval, polling at most every 10 ms. The once-only
start precheck (`--check`) instead waits up to **five seconds**, within the
60 second unit start timeout and host's 90 second start budget. Waiting does
not renew its marker: expiration still denies start and persists VETO.
An exhausted ordinary or precheck lock wait exits **75**
before state mutation or command submission. This is a definite non-submission,
not UNKNOWN from a transport timeout. The monitor unit treats 75 as a skipped
observation and tries at its next scheduled tick, avoiding a spurious
OnFailure -> hold -> VETO. Startup still refuses on 75.

The host retries only read-only `--status`, `--session`, `--bootstrap-status` and `--release-status`
queries returning 75 **and** exactly `lock-busy:no-submission` (with an optional
single terminating newline). It makes at most four attempts, separated by
100 ms: up to 1.3 seconds of guest lock waiting plus backoff, excluding command
execution. Before launching the supervisor, the reset shell reads the
locale-independent first field of `/proc/uptime`. At startup the supervisor
samples `CLOCK_BOOTTIME` first and then reads that same file. It subtracts the
elapsed uptime and a 10 ms allowance for truncation from the 100-second budget
and adds the remainder to the earlier `CLOCK_BOOTTIME` sample, so a pause between
the samples consumes budget. This works with native procfs on a PVE host and
with container-relative uptime from lxcfs. Unreadable or malformed uptime
fails the observation, as does uptime moving backwards by more than 20 ms.
A supervisor that starts after the budget has elapsed returns 124 before
querying. The deadline covers supervisor startup, transport and validator
launch, reply validation and backoff. The supervisor checks it on
`CLOCK_BOOTTIME` after reaping each attempt's processes and before accepting
a reply. A Bash builtin watchdog compares fresh uptime samples with the
reset shell's start between waits of up to 100 ms. EOF on the coprocess's
completion pipe indicates supervisor exit and takes priority over the
watchdog deadline. At the 100-second deadline plus 500 ms of teardown grace,
the watchdog checks again for EOF before sending SIGKILL to its own private
group, which also contains the supervisor and bounds a stalled supervisor
exec. The coprocess reaps both stages from outside that group and returns the
supervisor's status.
Delaying exec of Bash itself via a file lease on the root-owned system binary
requires host root, which is outside the threat model. Bash uptime reads may
discard embedded NULs, an accepted residual because malformed kernel or lxcfs
uptime implies a compromised host. If the deadline expires
during backoff, an already accepted busy receipt still proves non-submission. Before retrying
or returning, the supervisor sends SIGKILL to each attempt's process group
and kills and reaps its direct and adopted descendants across process groups
and sessions within the watchdog deadline, including on SIGTERM, SIGINT and
SIGHUP. A failed child scan fails the observation. Cleanup continues until no
children remain or the watchdog kills the supervisor. If the supervisor receives
SIGKILL, Linux sends SIGKILL to the direct transport and validator. Their
descendants can outlive that signal. The transport reads from `/dev/null`
and the validator reads from the transport pipe. The host reset shell and
its surrounding Bash command substitutions retain the reset lock. The
reply capture shell permanently closes fd 9 before launching the coprocess,
so the watchdog, supervisor and observation children hold no descriptor on
the lock. Replies are capped at 4096 bytes (the largest current
`admission.py` replies fit within 256 bytes).
The validator reads at most 4097 bytes from the pipe and rejects oversize or
NUL-containing replies. Watchdog setup uses Bash builtins, with the supervisor
as the only external command. The shell captures the supervisor's bounded,
status-suffixed reply and forwards it only when the suffix matches the
supervisor's exit status for success or the accepted busy receipt. A timeout,
expiry before acceptance, or oversized reply fails with no forwarded output
and a non-zero status other than 75.
This covers stop confirmation, restored state/session, release read-back and
both bootstrap proofs without changing their ordering or binding checks.
Persistent contention retains each caller's existing refusal/UNKNOWN latch;
the host drain-status path instead defers with exit 75 before creating a veto
or pending latch. It is not dirty evidence. A transport exit 75 without that
exact helper receipt remains observation uncertainty and follows the closure
path. Other host command failures remain closed; a pending mutation is retained for explicit reconciliation,
not blindly resent. No hold, release or runner start is retried. No freshness
condition is added to session or held/bootstrap observations; released status
and start still enforce the existing two-second marker age, with no renewal
by host retries. If contention finds a pending revocation or a stale,
mismatched or unreadable released marker, the monitor exits 1 instead,
activating the safety hold. Freshness guards remain mandatory.

Safety `--hold` (including the failure unit's exact entrypoint) first publishes
a fresh random nonce in `/var/lib/homelab-runner-admission/revoke-request`.
The regular root:root 0600 file in the protected 0700 state directory uses
atomic replacement, file fsync and directory fsync **without acquiring the
admission lock**. Only then does hold wait up to **two seconds** for that lock,
polling at most every 10 ms. This is the safety exception to ordinary contention:
the request must survive handler death, lock exhaustion and `/run` loss. At
the cap it exits **1**, alerts that stop is unconfirmed and leaves the request;
it never returns the exit-75 non-submission receipt. A 400 ms collision is
waited out normally. Stop intent is still written under the lock before any
stop submission, and UNKNOWN still permits original read-back only.

Before trusting witness/marker freshness, check/status and monitor compare
the request nonce with the session's `revoke` fence. A mismatch denies startup
and released status; the precheck only vetoes to avoid deadlocking its own
systemd start transaction. Monitor forces VETO and performs the existing
durable intent -> one stop -> read-back protocol. A held-session release with
a mismatching nonce closes and refuses, even with a clean witness. The request
alone never proves that stop was submitted or confirmed. A permanently stuck
lock, failed persistence or unavailable systemd still requires alert and
authoritative reconciliation; bounded waits do not promise bounded stop time.

The nonce is deliberately retained rather than deleted. Boot preserves the
older `revoke` fence while an original stop is unsettled, so restart cannot
acknowledge a lost hold. After CLOSED read-back, a **new HELD session** captures
the current nonce. Only a matching host release, after stopped/disabled/
reconciled unit and clean witness validation, makes that acknowledgement usable.
Boot alone grants nothing. If a pending request survived an unsettled restart,
first reconcile closure; a subsequent new held session is required for release.
This adds no automatic restart/release recovery. A concurrent hold always writes
a new nonce; even if release already passed its checks, it cannot erase that
nonce and the resulting grant fails the next check/status/monitor. Missing or
malformed retained requests cannot match a previously acknowledged fence.

`--status` remains read-only. A stopped unit that is enabled-for-boot or has an
unreconciled failure reports `held-unreconciled`, not release-ready `held`.
Release requires **UnitFileState=disabled**, inactive/no-job/no-process state
and `Result=success`; enabled-runtime, static or unknown states also refuse.
The host may use `held-unreconciled` to confirm closure, but refuses it during
restored-state validation. An enabled runner whose boot precheck failed is
therefore safely stopped, yet cannot waste a reset by being silently released.

On a pre-existing host pending latch, automatic invocations still exit before
PVE calls. `--reconcile-admission` reads back only the original matching stop
and clears only that stop's pending record; it never resubmits, releases or
clears STUCK. Pending shutdown/rollback/start/release requires its own original
platform evidence. After restoration, the host validates the new HELD session,
clean witness and stopped/disabled/reconciled unit, persists completion,
settles pending, persists release authority, delivers once, reads back that
binding and then journals/submits one start. UNKNOWN delivery/start is never
retry authority. A delivered release alone does not start the runner.

### Explicit first release from the clean baseline

The normal timer deliberately does nothing to a clean HELD guest. Zero is
necessary for release but is never host authorization. Initial installation
uses two operator-invoked host modes, both requiring the exact configured
snapshot confirmation, the existing exclusive host lock and protected config:

```sh
/usr/local/lib/homelab-runner/runner-reset.sh --record-baseline --confirm-baseline "$CLEAN_SNAPSHOT"
/usr/local/lib/homelab-runner/runner-reset.sh --bootstrap-release --confirm-baseline "$CLEAN_SNAPSHOT"
```

These commands are separate installation steps; **never put either in the
timer/service**. `--record-baseline` records the operator's completed capture
attestation and validates the booted clean HELD guest; it does not release or
start anything. The root-only `baseline` receipt contains VMID, hostname,
snapshot, runner service/install directory, SHA-256 hashes of the protected
host config and complete current/snapshot PVE config read-backs, and the
current guest session and witness generation. Atomic hard-link publication
refuses to replace any existing receipt (including a symlink), syncing the
file and directory. Configuration hashes detect drift; they do not authenticate
snapshot contents or storage identity. The owner must verify the captured
disk and snapshot order in the installation step.

Both commands refuse pending, STUCK, dirty-busy, admission-veto, prior
completion/release receipts or a consumed bootstrap **before PVE calls**.
The guest's locked, read-only `--bootstrap-status` checks the exact service
and snapshot, an unused HELD session, no UNKNOWN stop or pending revocation,
no admissible marker, inactive/disabled/reconciled and process-free unit,
and a fresh coherent zero/Worker-free witness generation. The host also
probes Worker absence independently. Bootstrap compares all these bindings
to the immutable receipt and revalidates target/config, guest generation
and Worker absence before consuming authority. Do not restart the guest,
gate or witness, or change configuration, between recording and bootstrap:
the receipt is bound to that current generation, never a replacement session.

`bootstrap-used` is durably published once before any release submission.
Then the host records `pending` with `step=bootstrap-release` and enters the
**same** completion/release receipt and delivery path as normal reset:
completed receipt -> pending settlement -> release receipt -> durable release
intent -> one guest release -> matching authoritative guest status -> durable
start-runner intent -> one start -> active read-back. Bootstrap does not
shutdown, rollback, create a new generation or submit a stop. The guest also
revalidates clean/disabled/stopped state on release and its precheck on start.

Any crash or lost reply retains evidence; UNKNOWN requires reading back the
original guest admission/session/token/generation and original systemd job.
A lost release reply never triggers start. A lost start reply can mean an
active runner. Disable the timer and preserve the receipts and pending
record during owner reconciliation; use the existing confirmed pending-clear
procedure only after settlement. Never rerun bootstrap to recover either
outcome. Even clearing pending or rebooting cannot reuse `bootstrap-used`.
A crash after consumption but before submission loses availability, not
authority; further recovery is an exact owner decision. Do not delete or
rewrite receipts to bypass refusal. Do not stop the witness to manufacture a
dirty counter for first release.

For a failed runner unit, preserve its original Result, ExecMainStatus, Job,
cgroup/process read-back and admission records. With the owner-approved exact
recovery target and the timer disabled, first settle any outstanding operation
and establish stopped/Worker-absent state. Log durable intent for
`systemctl reset-failed -- "$RUNNER_SERVICE"`, submit once, then read back
ActiveState, Job, MainPID, ControlPID, ControlGroup, UnitFileState and Result.
Record the result outside the rollback guest. `reset-failed` neither cleans the
guest nor grants release; a new validated reset generation is still required.
Never clear a VETO or pending record merely because reset-failed succeeded.

### Deployment prerequisites and NOT-RUN acceptance

Installation remains separately owner-authorized. Install/hash the exact host
and guest bundle, root-owned units/configuration and all ancestry/ACLs. Audit
R1/R2 repair and disposition the storage boundary before relying on reset.
A4 forged busy, unmanaged Listeners, writable installation and storage identity
are not fixed; all remain open with A01/C-01.

Before creating the baseline, the runner unit must be **DISABLED for boot**
(`systemctl is-enabled` reports `disabled`), stopped, and reconciled. Enable only
the required witness/egress/boot-gate/monitor units as authorized. With both the
runner and witness stopped and no Worker present, re-set the witness baseline
using `--set-clean-baseline "$CLEAN_SNAPSHOT" "$RUNNER_SERVICE"
--confirm-runner-stopped`, then start only the witness to verify zero. Keep
admission held, shut down gracefully and verify stopped before the snapshot.
The planned snapshot must be the **NEWEST** on the ZFS-backed rootfs or rollback
is refused. Do not take an extra/intermediate snapshot before the planned
capture, nor any newer snapshot afterward; reconcile the actual snapshot order
before rollback. Retain existing backups. Set the host `SNAPSHOT=` in protected
`reset.conf` and the guest `SNAPSHOT=` to this exact new label; an old enabled
image is incompatible. Verify `systemctl show -p ActiveState -p Job --
"$RUNNER_SERVICE"` output format on the installed systemd (key=value lines,
empty Job for no pending job), plus the additional process/cgroup/Result/boot
properties consumed by the gate. The offline parser is not installed proof.

After the snapshot task succeeds, read back its exact target/config and
NEWEST position. With the timer disabled, record durable intent for one guest
boot, submit it once and read back running plus witness readiness. The runner
must remain DISABLED/inactive/HELD, with counter 0 and no Worker. In this same
installation step run `--record-baseline --confirm-baseline "$CLEAN_SNAPSHOT"`
on the host and retain the protected receipt outside the rollback guest.
Verify the receipt and its identity before the separately authorized
`--bootstrap-release --confirm-baseline "$CLEAN_SNAPSHOT"`. Read back matching
completed/release receipts, current RELEASED session and managed service
activity with no pending latch. Only then resume the normal timer as authorized.
Do not create an intermediate dirty generation or manually start the Listener.

All of the following remain **NOT RUN** against a live installation:

1. Restore the new baseline: require DISABLED, HELD, clean witness, no Worker,
   no managed Listener, no old marker authority, and verified snapshot ordering.
   Try absent/stale/wrong-generation/symlinked/job-writable markers and explicit
   starts. Inject a refused ExecStartPre; verify failed-and-empty counts as
   stopped, release refuses until the intent-logged reset-failed recovery, and
   enabled-for-boot is rejected independently.
2. From the actual captured baseline, alternate monitor and normal host ticks
   three times: require HELD, counter 0, inactive runner and no host mutation.
   Record the baseline receipt and perform the explicit bootstrap above. Under
   the owner's exact authorization, dispatch a harmless acceptance workflow.
   Observe boot HELD -> bootstrap -> release -> start -> first Worker -> job
   exit -> Listener exit or confirmed monitor stop -> host reset -> new release.
   Require that the **authorized job
   completes** and **no job is cancelled** in the normal case. Correlate job
   result, witness 0 -> 1, job=1, stop intent/read-back and fresh held session;
   inspect no pending latch or spurious VETO during the running job.
3. Deliberately queue a second harmless job without an idle interval. Confirm
   normal --once exit leaves it queued for the next generation. If the upstream
   race starts it, require counter >= 2 detection, VETO, one stop, and observable
   cancellation/rerun evidence. Separately inject the detectable second-Worker
   case in an approved fault window. A second assignment disproves strict
   isolation; absence of the race in one run does not prove it impossible.
4. Stall/kill the witness, inject stale progress/generation/baseline/marker
   mismatches, delay the monitor under load and force monitor launch failure or
   start-budget refusal. Test during the first job too: uncertainty must veto.
   Measure detection/stop times, original job read-back and preserved UNKNOWN.
   Restore witness/markers and restart the boot gate, including runtime loss;
   require no reopening or repeated stop. Verify the monitor/failure units run
   beyond five starts and continue for at least 60 seconds in each phase.
5. Run concurrent monitor/start-time check/host session/status/release/hold at
   the actual cadence. Require no spurious VETO, pending latch or second stop
   for ordinary collisions. Exhaust the ordinary 250 ms and precheck five-second
   waits separately: verify exit 75 and definite non-submission. For host
   observations, verify bounded retry on the exact receipt, matching read-back
   before advancing, and the existing refusal/deferral on exhaustion. Precheck
   exhaustion must still deny startup. A genuine launch/safety failure must
   still trigger hold. Hold
   the real lock for 400 ms during the failure unit's exact `--hold` entrypoint:
   require VETO and confirmed stop. Separately hold it past two seconds: require
   exit 1 and a durable root-only revoke-request, then release the lock and run
   a healthy monitor with fresh witness/marker evidence; require one stop and
   VETO. Repeat across handler death, boot-gate restart and runtime loss. Test
   same-session release refusal, new-session acknowledgement only after original
   stop settlement and host validation, and another request racing release.
6. Inject lost response, crash and lock overlap at stop, guest start, restored
   validation, pending settlement, release delivery and managed start. Reconcile
   original outcomes without resubmission. Include failed units with retained
   main/child processes and queued systemd jobs; they remain UNKNOWN.
   Include bootstrap receipt/claim durability, release delivery and start
   fault windows. Verify missing/unsafe/changed receipts, wrong snapshot or
   target/config, enabled boot, failed/active unit, Worker presence, stale/gap/
   dead/incoherent witness, VETO/revocation, pending/STUCK/dirty-busy and repeat
   bootstrap all refuse without release/start. Verify repetition remains
   refused after guest reboot or reconciled pending-clear, and a zero witness
   with a valid receipt still cannot make the normal timer bootstrap.
7. Perform the existing no-sudo, egress, canary-erasure, required-check and A4/
   unmanaged Listener acceptance separately. Retain sanitized evidence outside
   the guest. Exact live targets/snapshots/fault windows, installed-version and
   required-check acceptance each remain owner gates; unperformed cells stay OPEN.

The executable offline timeline is
`python3 -m unittest discover -s tests/ci -p test_runner_drain.py -v`.
It uses the real admission CLI and host scripts with fake systemd, witness and
PVE transport, begins at the captured clean HELD baseline and explicitly
records/bootstrap-releases it without an injected dirty counter, then repeats
the full host reset sequence for 12 generations alongside a
500 ms monitor loop, and models natural Listener exit and post-job closure.
The composed timeline shares an injected admission clock across guest CLI
processes: CPU scheduling and fake-command latency do not advance its marker
or lock deadlines. The timer cadence, concurrent host calls, actual flock,
file/directory syncs and stop-intent/read-back checks remain real. Worker and
closure transitions wait for the corresponding durable record instead of
assuming a fixed sleep was enough. This is an ordering/concurrency test, not
a measurement of guest scheduling latency.

Separate deadline regressions hold the real admission lock, wait for each
CLI's first flock attempt, then advance the injected clock past 250 ms for
ordinary observations or five seconds for `--check`. While the lock remains
unavailable, these require exit 75, unchanged state/marker, no revocation request
and no stop;
the next unlocked monitor tick must retain the release. Advancing beyond the
two-second marker limit instead requires a safety failure and eventual durable
VETO -> stop -> CLOSED, with no stop resubmission. A delayed first observation
also reproduces `job=0`, `phase=VETO`, `stop=CLOSED`, empty `revoke`: that state
alone does not establish a lock-only failure. The witness stub is always fresh,
unlike a real witness whose scan progress must be at most one second old.

The earlier timeline combined that always-fresh stub with real deadlines and
unconditional success assertions. Under CPU/I/O pressure or a starved monitor,
legitimate lock refusal or marker expiry could fail those assertions. The
controlled clock removes that test-timing dependency; production freshness,
lock bounds and all safety holds are unchanged. Installed load acceptance in
steps 4–5 above is still NOT RUN; offline scheduling experiments do not justify
loosening those safety bounds or establish the cause of a particular hosted
failure without its marker-age/monitor evidence.

The `HostReadbackContention` regressions in `test_runner_admission.py` run the
real reset/admission shell scripts with fake `pct`: transient and exhausted
contention, exact receipt matching, binding mismatches, bootstrap fences and
single mutation submissions. Their stubbed backoff checks ordering and counts,
not installed latency.

All offline witness fixtures now share a controlled freshness clock, including
baseline reset/startup and coherent-observation readers. The publication-order
test delays a real synced write past 100 ms of host time while logical time stays
within budget. A separate timeout oracle advances retry time to exactly 100 ms
and requires refusal before a successor appears at 105 ms; mutations that remove
the wait or its cap must both fail. Stalled-observer tests advance the shared
clock while the real daemon is stopped, then wait for its own committed recovery
records. Readiness waits for entry into the scan barrier, not an assumed sleep.

In-process admission tests use a private clock instead of modifying Python's
global time module. Lock-collision and failure-hold fixtures handshake with real
flock attempts before advancing time across the 250 ms and two-second limits.
Retry acknowledgements follow the positive-deadline decision, so an exiting
child cannot masquerade as a waiter. Mutants with shortened ordinary waits and
both shortened and extended safety holds must fail assertions, not watchdogs.
Host transport-expiry fixtures signal submission before injecting expiry and
terminating the fake command, so interpreter startup cannot consume their budget.
Host idle sampling uses a stubbed sleep; the 500 ms completion-relative monitor
cadence remains real, with state assertions waiting for durable records.
Subprocess, socket, thread and polling timeouts remain test-harness watchdogs,
not evidence of installed latency tolerance. No production clock seam, deadline
change or exported test option is introduced.
Fake-host invocations allow 60 seconds and test pools allow 600 seconds so
paths with over sixty interpreter launches can reach their assertions under
load. These watchdogs do not replace the controlled safety-bound oracles, and
a timeout or other harness error never counts as a successful mutation kill.

The counting, graceful-shutdown and terminal identity fixtures likewise control
freshness; scan/sample waits observe completion. Fake proc entries are published
complete and removed atomically before physical cleanup, so fixture construction
or deletion cannot manufacture an observation gap. Separate
stale-progress, scan-gap and PID-reappearance tests retain their safety oracles.
The timeline also detects/cancels a synthetic second assignment. Existing marker,
UNKNOWN/restart, reset, identity and mutation suites remain required. Fixture
success proves source behavior only, not live timing, power-loss durability,
root/job isolation, binary integrity, remote assignment or readiness.

`python3 -m unittest discover -s tests/ci -p test_runner_bootstrap.py -v`
checks bootstrap preconditions, immutable receipts, one-use authority, intent
ordering, UNKNOWN read-back/no replay and behavioral mutation guards. Platform
commands and host syncs are faked; disk power-loss acceptance remains NOT RUN.

The failure-hold regressions run with
`python3 -m unittest discover -s tests/ci -p test_runner_revocation.py -v`.
They use the real CLI/flock with fake systemd and include the 400 ms review
scenario, cap exhaustion, restart recovery and a short-deadline mutation guard.

## W11c runner self-update layout and unknown-probe alerts

**Incident supplied by the orchestrator, 2026-10-25; not a fresh live probe.**
At 2026-10-24 08:50Z the runner updated from 2.337.0 to 2.338.0 on a job
boundary. It retained the old version directories and replaced `bin` and
`externals` with links to `bin.2.338.0` and `externals.2.338.0`. The former
identity check rejected every symlink. Witness startup failed until systemd's
start limit was reached, the runner stayed stopped, and the host refused with
`Worker probe unknown` for roughly 29 hours without reaching STUCK. Restoring
the older baseline repeated the update. The supplied recovery renamed the
directories and captured a new baseline; that was operator work, not work
performed or independently verified by this source change.

The source accepts real `bin`/`externals` directories or, independently, one
symlink at either name. Its target must be a sibling named `<name>.<version>`,
with two to four numeric version components (`^[0-9]+(\.[0-9]+){1,3}$`). A bare
sibling name or its exact absolute path under the configured `RUNNER_DIR` is
accepted. Dot components, nested paths, outside targets, dangling links,
versionless aliases and chains are refused. The target must be a real directory;
all ancestors through `RUNNER_DIR` and the executable leaves must be free of
symlinks. Each executable must be a regular executable file, owned by root or
the runner account, with no group/other write bits. The permitted non-root owner
is the required numeric `RUNNER_UID` in the protected root-only identity config,
bound during installation to the managed unit's `User=` account. Installation
directory ownership grants no executable authority: a root-owned installation
may contain runner-owned binaries, and an unrelated directory owner's binaries
are refused. No environment override or account lookup occurs during scans.

Process, live-thread and Listener-parent comparisons use resolved executable
paths. A noncurrent `Runner.Worker` image is UNKNOWN, including one still running
from the retained old version. Every scan revalidates the configured layout at
entry and completion, even when no process was found. The witness pins resolved
paths and file/directory inode, owner and mode identities for its process
lifetime, including retry attempts and the configured runner UID. An observed
change permanently invalidates that observer, even if the old links/inodes are
restored. Failure to revalidate an already pinned layout/config also invalidates
it. The witness bypasses scan retries, durably records the existing observation
gap before exiting, retains the active marker and publishes no further progress
or READY/WATCHDOG notifications. Transient process-exit retries remain bounded
and unchanged. A new witness may validate a stable layout, but cannot clear the
gap: only the existing stopped clean-baseline preparation can do that. Recovery
does not reopen admission. These are sampled checks, not atomic filesystem snapshots
or binary-content attestation; writable installation and A4 remain open.

**Refresh the baseline snapshot after each runner release**, through the
owner-authorized held-runner preparation, cleanup, validation and snapshot
procedure. Retain the prior snapshot/evidence. Verify the installed bundle and
new layout before capture, and ensure the snapshot includes the intended updated
runner, witness and admission controls. Rolling back to an older runner version
can trigger the same self-update again. No snapshot, restart or deployment is
authorized by this documentation; installed behavior and A01/C-01 remain OPEN.

**Alert policy: N = 5 minutes.** Every `Worker probe unknown` refusal now emits
the fixed `ALERT: Worker probe unknown` line to stderr and the host's persistent
`homelab-runner-reset` journal tag, alongside the failed reset oneshot. Feed that
signal to the existing journal/failed-unit alert monitoring; unexpected refusals
sustained for **more than five elapsed minutes** require operator escalation,
even with no STUCK latch. The threshold is an operational monitoring rule, not
a new retry or timer counter: use journal timestamps, since timer ticks occur
after completion and manual probes also log. No external notification service
is shipped here; delivery/escalation must be verified in installed monitoring.
UNKNOWN still preserves, but never increments, the dirty/busy streak. It grants
no reset/retry authority. Pending, admission and STUCK semantics are unchanged;
their own failed-unit/UNKNOWN alerts also remain actionable if they prevent
subsequent probes. Do not clear latches or restart blindly to silence an alert.

Read-only installed-layout verification (guest root, privately configured
`RUNNER_DIR`, `RUNNER_UID` and `RUNNER_SERVICE`; retain only sanitized evidence):

```sh
namei -l -- "$RUNNER_DIR/bin/Runner.Worker" "$RUNNER_DIR/bin/Runner.Listener" "$RUNNER_DIR/externals"
for name in bin externals; do
    stat -c '%F uid=%u gid=%g mode=%a %n' -- "$RUNNER_DIR/$name"
    if test -L "$RUNNER_DIR/$name"; then readlink -- "$RUNNER_DIR/$name"; fi
done
service_user=$(systemctl show -p User --value -- "$RUNNER_SERVICE")
test -n "$service_user" && test "$(id -u -- "$service_user")" = "$RUNNER_UID" || exit 1
python3 -I -S /usr/local/lib/homelab-runner/worker_identity.py --report "$RUNNER_UID"
if python3 -I -S /usr/local/lib/homelab-runner/worker_identity.py --probe "$RUNNER_DIR" "$RUNNER_UID"; then
    printf 'Worker present\n'
else
    rc=$?
    printf 'Probe exit=%s (10=absent, other=UNKNOWN)\n' "$rc"
fi
systemctl show "$RUNNER_SERVICE" -p User -p ActiveState -p SubState
systemctl show homelab-runner-witness.service -p ActiveState -p Result -p NRestarts
journalctl -u homelab-runner-witness.service --since '-10min'
```

**Inconclusive Worker-probe diagnostic (diagnostics only).** When the Worker
probe is inconclusive and the admission closure has returned, the host logs one
extra line immediately before the existing `ALERT`/`REFUSE` lines:

```text
... runner-reset vmid=<vmid> diagnostic read=worker-probe transport=<n>
```

`<n>` is the exit status of the bounded guest exec (`timeout 30 pct exec`) as
observed by the host; 0 means the exec succeeded but its reply was neither
`busy` nor `absent`. `pct exec` normally passes the guest command's status
through, and the inline probe wrapper exits 2 on any helper error other than
"absent", so `transport=2` normally points at the guest helper. Statuses such as
1, 124 (consistent with the host timeout, which it does not prove) or 255
normally point at the exec/transport layer. These are indications, not proof of
a root cause. The line carries no guest output.

No line is written when the admission closure itself refuses or exits before
returning. In `--dry-run`/`--status` the closure returns without closing
admission, and the line still precedes `ALERT`/`REFUSE`. The witness-counter
read, the inline guest script and the parsing of its reply are unchanged.
The call's status is discarded, so a journal sink that returns failure for this
line is ignored. A stderr reader or journal sink that is closed or blocks at
this point affects the script as the immediately following existing
`ALERT`/`REFUSE` lines would. The offline tests compare these cases against the
reconstructed 999b222 resetter.

On the host, inspect `journalctl -t homelab-runner-reset --since '-10min'`
and `systemctl show homelab-runner-reset.service -p Result -p ExecMainStatus`.
Confirm monitored alert delivery for a sustained refusal in a separately
authorized acceptance window. Live updater transitions, systemd start-limit
recovery, alert delivery and refreshed-snapshot acceptance are **NOT RUN** here.
The offline incident regression uses real version directories and symlinks,
private proc records, the actual shared helper and the witness's embedded Python
entrypoint; systemd, host transport and notification sockets are fakes.

## Boundaries and prerequisites

Use one designated runtime operator. For **each** mutation below, record a
timestamped intent in the host's persistent root-controlled journal, identify
the exact guest/service/volume/snapshot, submit once, and read back its state.
Record the result and evidence separately from intent. If an operation times
out or its result is unknown, inspect PVE task records and guest state; do not
repeat it. This document is a procedure, not permission to mutate a deployment.
Keep guest/job output out of the host journal; never print credential files.

Set these variables privately on the host; placeholders are deliberately not
usable defaults. Do not commit the real values or copy credentials here.

```sh
RUNNER_VMID='<runner-vmid>'
RUNNER_SERVICE='<runner-service>.service'
RUNNER_USER='<runner-user>'
RUNNER_DIR='<absolute-runner-install-directory>'
ZFS_STORAGE='<zfs-storage>'
CLEAN_SNAPSHOT='<clean-snapshot>'
FILTERED_SNAPSHOT='<filtered-clean-snapshot>'
EXPECTED_HOSTNAME='<expected-hostname>'
```

The dedicated runner VMID must be outside protected IDs 101 and 210 and the
ranges 3900–3999 (templates/key source) and 4000–4999 (persistent Sessions).
The resetter refuses these targets before any PVE call in every mode,
including pending-latch reconciliation/clear (`--clear-pending
--confirm-reconciled`). Check the configured ID before any manual PVE call too.

Before any step, read `pct config "$RUNNER_VMID"` and `pct status
"$RUNNER_VMID"`; confirm hostname, `unprivileged: 1`, rootfs, no `template: 1` in either current or snapshot config, and absence of
extra mounts or container sockets. Retain an owner-controlled configuration
record and old volume identity. The resetter rejects added mount-point keys
(`mp0`, `mp1`, …) in both current and snapshot configs before mutation,
including on revalidation immediately before the first mutation. It requires
a nonempty rootfs and compares its reported value across current/snapshot
configs and successive observations in the same invocation, refusing observed
disagreement or drift. Equality of those observations does **not** authenticate
or externally pin the intended storage volume. That storage identity residual
still depends on this manual configuration/storage audit.
Confirm `pct config --snapshot`, rollback,
move-volume options and shutdown semantics on the installed PVE version.
This source has not been tested against that installation. The guest needs
Bash, systemd, nftables at `/usr/sbin/nft`, Python 3, coreutils/findutils
(including `readlink -e`). The host needs Bash 5 or newer with job control,
python3, pct, flock, logger, sync and `timeout` for reset operations outside
the read-only admission watchdog.
Package installation, if needed, is a separately recorded operator action.

A journal entry example (fixed event labels; no credentials):

```sh
logger -t homelab-runner-setup -- "$(date -u +%FT%TZ) intent=move-rootfs vmid=$RUNNER_VMID"
# Submit the specific command once, then read the platform task and config back.
logger -t homelab-runner-setup -- "$(date -u +%FT%TZ) observed=move-rootfs-complete vmid=$RUNNER_VMID"
```

The same intent / one submission / read-back rule applies to sudo removal,
cleanup, guest shutdown/start, each snapshot, installation and timer changes.
Configure persistent journald on the host before rollout. Guest journals are
rolled back; they are not the durable reset evidence.

## Live order

1. **Wait for the no-sudo workflow PR to merge.** Read back the exact merged
   workflow and successful CI result: OpenSSH is checked for presence, not
   installed by a job using sudo. This patch does not edit workflows. Pause
   admission and wait for the current job to finish. Record the required check
   names and branch protection; `CI required result` must remain unchanged.
   Check that the runner's own unit is enabled, then stop it inside the guest
   and read back `inactive` and absence of `Runner.Worker`. Keep admission
   paused through image preparation so the clean snapshot cannot start a job.

2. **Remove unrestricted sudo.** Inventory the runner's effective sudo policy
   as root, including group grants. After exact confirmation, preserve the
   specific sudoers.d entry in a root-only recovery location outside the guest
   and remove that entry. Validate the resulting policy with `visudo -c` in
   the guest. Do not restore passwordless sudo to get a job to pass.

   ```sh
   pct exec "$RUNNER_VMID" -- runuser -u "$RUNNER_USER" -- sudo -n true
   # Required result: nonzero because authorization is denied, not a missing binary.
   pct exec "$RUNNER_VMID" -- id -u
   # Required result: 0; host root administration remains available.
   ```

   Review `sudo -l -U "$RUNNER_USER"` as guest root and group/socket/file
   permissions for other ways to gain root. The runner must not write its
   unit, system directories, nft files, configuration, or witness state.
   Root-owned nftables is ineffective if the job can regain root.

3. **Clean workspace and caches while the runner is stopped.** Inventory and
   obtain exact approval for workspace, tool/dependency caches, shell history,
   leftover processes and per-job logs. Preserve required evidence separately.
   Delete only the approved paths; do not remove the runner installation or
   read/copy its registration credentials. Check with a directory listing and
   process inventory that no job data or `Worker_*.log` remains. This includes
   caches outside the workspace; snapshot reset will otherwise preserve them.
   Install the witness **before starting the runner**. Stage the reviewed
   bundle in the guest under a root-owned directory with non-writable parents.
   In the following guest-root commands, `BUNDLE` is that staging directory;
   set `RUNNER_SERVICE` and `CLEAN_SNAPSHOT` to the same privately recorded
   values used on the host. Check all existing destinations are root-owned
   regular files/directories, never symlinks, before installation.

   ```sh
   install -d -o root -g root -m 0755 /usr/local/lib/homelab-runner
   install -o root -g root -m 0755 "$BUNDLE/common.sh" "$BUNDLE/job-witness.sh" "$BUNDLE/worker_identity.py" /usr/local/lib/homelab-runner/
   install -o root -g root -m 0644 "$BUNDLE/homelab-runner-witness.service" /etc/systemd/system/
   install -d -o root -g root -m 0755 /etc/homelab-runner
   # Derive the UID in the guest from the reviewed root-managed service.
   # Check the unit/drop-ins are protected and DynamicUser=no before this step.
   service_user=$(systemctl show -p User --value -- "$RUNNER_SERVICE")
   test -n "$service_user" || exit 1
   RUNNER_UID=$(id -u -- "$service_user") || exit 1
   test "$RUNNER_UID" -gt 0 || exit 1
   # RUNNER_DIR and this guest UID must also be recorded in host reset.conf.
   (umask 077; printf 'RUNNER_DIR=%s\nRUNNER_UID=%s\n' "$RUNNER_DIR" "$RUNNER_UID" > /etc/homelab-runner/identity.conf)
   chown root:root /etc/homelab-runner/identity.conf
   chmod 0600 /etc/homelab-runner/identity.conf
   python3 -I -S /usr/local/lib/homelab-runner/worker_identity.py --report "$RUNNER_UID"
   install -d -o root -g root -m 0700 /var/lib/homelab-runner-witness
   install -d -o root -g root -m 0755 "/etc/systemd/system/$RUNNER_SERVICE.d"
   printf '[Unit]\nBindsTo=homelab-runner-witness.service\nAfter=homelab-runner-witness.service\n' > "/etc/systemd/system/$RUNNER_SERVICE.d/10-witness.conf"
   chmod 0644 "/etc/systemd/system/$RUNNER_SERVICE.d/10-witness.conf"
   systemctl daemon-reload
   systemctl stop "$RUNNER_SERVICE" homelab-runner-witness.service
   /usr/local/lib/homelab-runner/job-witness.sh --set-clean-baseline "$CLEAN_SNAPSHOT" "$RUNNER_SERVICE" --confirm-runner-stopped
   systemctl enable --now homelab-runner-witness.service
   systemctl is-active homelab-runner-witness.service
   /usr/local/lib/homelab-runner/job-witness.sh --read-counter "$CLEAN_SNAPSHOT"
   systemctl cat "$RUNNER_SERVICE"
   # Required: counter 0, witness active, BindsTo/After on witness.
   ```

   `--set-clean-baseline` requires both services inactive and no exact
   authenticated Worker process (definition and limits below). It writes `jobs-seen` as `0` plus a protected
   `clean-baseline` record naming the intended snapshot and zero baseline.
   All state files are root:root 0600 in a root:root 0700 directory. Each write
   fsyncs a temporary file, atomically renames it, then fsyncs the directory.
   The observer never initializes a missing counter to zero. Its daemon
   holds an exclusive lock; only stopped, confirmed preparation can clear
   the count and sticky `gap`. Preparation invalidates the old baseline first,
   clears `gap`, `observer-active` and scan progress, resets `generation` and
   writes the valid baseline last. Read back ownership/modes and verify the runner user cannot
   read or modify this directory. Keep the runner stopped and admission
   paused until image preparation is complete.

4. **Move rootfs to snapshot-capable ZFS, retaining the old volume.** With
   exact owner confirmation and durable intent, shut down gracefully and read
   back `stopped`. Record the old rootfs identity, then submit once:

   ```sh
   pct move-volume "$RUNNER_VMID" rootfs "$ZFS_STORAGE" --delete 0
   pct config "$RUNNER_VMID"
   ```

   Read the PVE task result, new rootfs, ZFS snapshot capability and retained
   old volume back. Do not reclaim the old volume. Start once, read back
   running and the runner unit active, then verify the intended runner is
   online in GitHub. Keep admission paused. Stop the runner again and check
   Worker absence before the next step. If the move has an uncertain outcome,
   stop here and reconcile; never blindly reissue move-volume.

5. **Create the initial clean snapshot.** Stop the runner and witness again,
   check Worker absence, and repeat `--set-clean-baseline` above for
   `$CLEAN_SNAPSHOT`. Restart only the witness and read back counter `0`.
   This reset must occur immediately before capturing the clean disk; any
   intervening Worker requires cleanup and fresh baseline preparation. With the service enabled for boot
   but currently stopped, shut down the container and read back stopped. Record
   intent, run `pct snapshot "$RUNNER_VMID" "$CLEAN_SNAPSHOT"`, and read it
   back using `pct config "$RUNNER_VMID" --snapshot "$CLEAN_SNAPSHOT"` and
   the PVE task record. Start the guest once, verify its state, then stop the
   runner service while admission stays paused. Retain this initial snapshot.

6. **Install and verify egress, then capture it in the reset snapshot.** Stage
   the reviewed `deploy/runner/` bundle as root in a root-owned directory whose
   parents are not group/other writable. Verify artifact hashes against the
   reviewed commit. In the guest create `/etc/homelab-runner` as root:root 0755
   and `egress-vars.nft` as root:root 0644. Its only accepted data is:

   ```nft
   # Documentation addresses: replace with actual numeric resolvers privately.
   define RESOLVERS = { 192.0.2.53, 2001:db8::53 }
   define ALLOWED_PUBLIC_TCP = { 80, 443 }
   ```

   IPv4-only, IPv6-only and mixed resolver lists work. Each define occupies
   one line; no shell expansions, other nft statements, hostnames or IPv6
   scope IDs are accepted. The public port define is optional; 80/443 always
   remain enabled, additional listed TCP ports are explicit exceptions, and
   53 cannot be added. Choose a reachable numeric resolver; avoid a local
   forwarding stub unless its upstream is also listed. DNS exceptions allow
   only UDP/TCP 53, even when the resolver lies in a blocked range.

   First collect an authorized positive baseline for the private test target,
   so an unavailable private service cannot masquerade as a firewall denial.
   Set `RUNNER_SERVICE` in the guest root environment and run from the staged
   bundle:

   ```sh
   ./install-egress.sh --print
   ./install-egress.sh --dry-run
   ./install-egress.sh --apply
   systemctl is-enabled homelab-runner-egress.service
   systemctl is-active homelab-runner-egress.service
   nft list table inet homelab_runner_egress
   systemctl cat "$RUNNER_SERVICE"
   ```

   The installer requires the runner service inactive, validates with
   `nft -c -f`, installs root:root files, and adds `BindsTo`/`After` on **both**
   egress and witness units to the runner. The egress unit runs **before network-pre.target**, rather than
   after it; the explicit runner dependency blocks runner startup on a failed
   firewall load. Existing input rules are untouched. Audit other firewall
   managers: no later global flush/reload may remove this table.

   As the runner user, supply a known private numeric target with port,
   a known public HTTPS host, and a DNS name with an A answer. These are
   placeholders for operator-selected probes, not working targets:

   ```sh
   export EGRESS_TEST_PRIVATE_ADDR='192.0.2.10:443'
   export EGRESS_TEST_PUBLIC_HOST='example.invalid'
   export EGRESS_TEST_DNS_NAME='example.invalid'
   /usr/local/lib/homelab-runner/verify-egress.sh --dry-run
   /usr/local/lib/homelab-runner/verify-egress.sh
   ```

   IPv6 private targets use `[address]:port`. The probe also denies metadata
   TCP/80, tests public TCP/443, and queries every configured resolver over
   both UDP and TCP. Exit 0 requires every check to pass; exit 1 is failure,
   and timeout exit 124 is incomplete evidence. **PASS labels are connectivity
   observations only.** A reachable private target BEFORE filtering and
   corresponding drop counters AFTER filtering remain mandatory manual controls. The root operator must correlate
   private/metadata failures with nft drop counters; a refused connection alone
   does not prove the firewall caused it. Also test unlisted public TCP ports,
   non-resolver DNS, IPv6 ULA/link-local, required link-local neighbor discovery
   and continuing admin input access. Verify the runner cannot change nftables.
   No pre-existing private connections should survive initial activation:
   the established/related rule deliberately preserves existing connections.

   **Do not point the reset timer at the pre-egress snapshot.** With admission
   still paused, repeat cleanup, stop runner and witness, and run the guest
   command `job-witness.sh --set-clean-baseline "$FILTERED_SNAPSHOT"
   "$RUNNER_SERVICE" --confirm-runner-stopped` using the installed absolute
   script path. Start only the witness and confirm `--read-counter
   "$FILTERED_SNAPSHOT"` returns `0`; shut down once and create the distinct
   `$FILTERED_SNAPSHOT`. Read its config and task
   result back. This snapshot must contain the installed filter, vars and
   enabled units, both runner dependencies, no sudo, empty job data and the
   zero witness counter bound to this snapshot name.
   Start, verify boot-time firewall and enabled runner service, and run the
   non-root probes again. Keep both snapshots and the old volume. This extra
   snapshot is necessary because rollback would erase a later installation.

7. **Prove observer failure behavior before enabling even the dry-run timer.**
   Keep admission paused. On this snapshot-restorable guest, read back the
   effective units (guest-root commands; use the privately set service name):

   ```sh
   systemctl show "$RUNNER_SERVICE" -p BindsTo -p After -p ActiveState -p SubState
   systemctl show homelab-runner-witness.service -p Type -p NotifyAccess -p WatchdogUSec -p WatchdogTimestampMonotonic -p MainPID -p ActiveState -p SubState -p NRestarts -p Result
   systemctl show homelab-runner-witness.service -p ProtectHome
   systemctl show homelab-runner-egress.service -p Type -p RemainAfterExit -p ActiveState -p Before
   cat /proc/sys/kernel/yama/ptrace_scope
   stat -c '%U:%G %a %n' /var/lib/homelab-runner-witness /var/lib/homelab-runner-witness/*
   cat /var/lib/homelab-runner-witness/scan-progress
   ```

   Require witness `ProtectHome=read-only`, `Type=notify`, `NotifyAccess=main`, watchdog 10 seconds,
   active/running and a progressing watchdog timestamp; require both names in
   the runner's `BindsTo` and `After`. READY is sent only after state validation,
   exclusive lock, durable active marker and an initial proc scan. The runner
   must remain inadmissible while witness initialization is delayed. The
   watchdog is sent only by the progressing scan loop, never a separate thread.
   On the real guest, observe READY and the first atomically published
   `scan-progress` value, then confirm progress continues. In the uninstalled
   source, the two liveness files (`scan-progress`, `observation`) are ephemeral evidence written
   without fsync; the durable authority is the generation, active marker,
   jobs-seen counter, gap and clean-baseline state. Before enabling even the dry-run
   timer, run an authorized stress workload with short-lived processes under
   real CI load; record scan intervals, witness restarts, readiness and gap
   state. Normal scans must remain well below the one-second gap limit.
   Static unit tests and synthetic process fixtures do not establish this.
   `BindsTo` with `After` stops the runner when a dependency loses active state;
   a restarted witness does not itself authorize restarting runner admission.
   The oneshot egress service cannot detect an out-of-band nft table removal;
   retain the firewall-manager audit and packet controls above.

   **Live-found defects (supplied operational evidence, not reproduced here).**
   The first live witness start failed before its first successful scan:
   `ProtectHome=yes` hid the runner installation under `/home`, so identity
   validation's `readlink -e` failed and the unit crash-looped. The source fix
   is `ProtectHome=read-only`; all other sandbox directives remain, with only
   `/var/lib/homelab-runner-witness` writable through `ReadWritePaths`.
   A live guest drop-in at
   `/etc/systemd/system/homelab-runner-witness.service.d/10-protecthome.conf`
   was used before the fix merged:

   ```ini
   [Service]
   ProtectHome=read-only
   ```

   It is redundant after installing the fixed unit; inspect the effective
   setting above. The egress service does not set `ProtectHome` and loads
   rules from `/etc`. The reset service/timer run on the **PVE host**, not in
   the guest, and do not set `ProtectHome`; their identity probe runs in the
   guest through `pct exec`. No corresponding unit change is needed.
   A second live failure under CI load exposed nonterminal processes losing
   `/proc/PID/exe` briefly while exiting. The scanner now retries those reads
   with small sleeps within a shared 0.5-second budget per scan; disappearance
   or the existing full terminal-group proof permits skipping, while a
   persistent exe-less process remains **UNKNOWN**. These fixes still require
   the real-guest READY/progress and stress checks above. They do not close
   A01/C-01 or any other live acceptance gate.

   **Third live finding: witness exits during heavy CI.** With the PR #76
   witness installed, supplied evidence reports exits 27–66 seconds after
   Secret scan, Go build/test or race jobs started, at least four times in ten
   starts. Light UI, Hermes and Python jobs usually survived. The generic
   `REFUSE: witness unavailable` hid the exception; runner `BindsTo` stopped
   the job with the witness. A separate root scanner at four scans per second
   initially found no exception or slow scan, and under `strace -f` the witness
   initially survived more than 15 minutes of heavy jobs. Later `strace`
   captured `getdents64` on `/proc` returning `ENOENT`: `proc.iterdir()` raised
   `FileNotFoundError` outside the per-entry handlers, aborting the whole scan.
   After the PR #76/#77 diagnostics, the journal also showed a `ValueError`
   for a zombie thread-group leader that still had live threads (the fourth
   finding below).

   The source now resolves and validates both executable paths in Python,
   with no scan-time fork/exec. Witness and identity CLI errors report only
   the exception type and message to stderr, without environment or file
   contents. The witness retries an entire failed scan on `OSError` or
   `ValueError`, at most three attempts, and starts no further retry once
   the original one-second scan budget is exhausted. Each attempt revalidates
   configuration and discards partial results; persistent uncertainty still
   refuses and retains the active marker. `SystemExit` is not retried.
   A slow attempt can exceed the budget through I/O or scheduling: the original
   scan-start/last-scan gap checks remain, with READY/WATCHDOG only after a
   complete scan and durable writes. Writes and notifications are not retried.

   Both observed cases are fixed in source (`15ea6d1`, `3e8cd8c`). Supplied
   follow-up evidence records witness v4 installed on the runner guest and
   a real main CI run at `0af320f` completed with the witness at `NRestarts=0`
   and no `REFUSE`. These are supplied operational observations, not fresh
   verification here or proof of a production fix. **A01/C-01 stays OPEN**:
   fault-injection acceptance and the host-side reset (dry-run only) remain
   pending owner-run steps at that checkpoint. Before enabling the reset timer, preserve the
   real-guest journal (including every failed-attempt type/message), restart
   counts, scan intervals, durable progress/gap state and runner state; repeat
   authorized stress checks as needed and investigate any refusal or gap.

   **Fourth live finding: zombie leader with live threads.** Supplied PR #77
   guest evidence during the Go race detector job reports four consecutive
   `ValueError: process group still has a possibly live thread` lines, followed
   by `REFUSE: witness unavailable`. The condition persisted across whole-scan
   retries: a terminal leader can lose `/proc/PID/exe` while other threads still
   have a live executable. The process kind was not captured; a Go test binary
   with an exited main thread is an unproven hypothesis.

   For a `Z`/`X` leader with live threads, the scanner now reads
   `/proc/PID/task/TID/exe`, bracketed by leader and thread incarnation checks
   and task snapshots. Vanishing threads trigger a fresh snapshot within the
   existing shared 0.5-second exit budget. An unrelated executable is skipped;
   a Worker uses the same Listener lineage and executable-resolution checks.
   Deleted binaries, changed identities and unreadable evidence still refuse;
   permission and other I/O errors propagate. Fully terminal groups still need
   two matching snapshots. Normal scans add no process reads or subprocesses.
   The v4 installation and CI result above do not establish fault-injection
   acceptance or a production fix; the remaining owner-run checks still apply.
   **A01/C-01 stays OPEN.**

   Record intent and the exact witness MainPID, then submit once:

   ```sh
   systemctl kill --kill-whom=main --signal=SIGKILL homelab-runner-witness.service
   systemctl show "$RUNNER_SERVICE" -p ActiveState -p SubState
   systemctl show homelab-runner-witness.service -p MainPID -p ActiveState -p NRestarts -p Result
   /usr/local/lib/homelab-runner/job-witness.sh --read-counter "$FILTERED_SNAPSHOT"
   journalctl -u homelab-runner-witness.service -u "$RUNNER_SERVICE"
   ```

   Required read-back: runner stops, witness restarts under a new PID/generation,
   and the next read stays **DIRTY** (`observation-gap`, or unavailable while
   recovering), including after it becomes healthy and before any timer tick.
   Record `jobs-seen`, `generation`, `gap` and marker ownership/modes. Also test
   SIGSTOP on the exact witness PID: it must cease watchdog updates, become
   unavailable to clean reads, and be killed/restarted by the manager's watchdog.
   Read back watchdog failure/restart and stopped runner; do not infer this from
   unit text alone. A shorter stall followed by SIGCONT must also stay dirty.
   These failure injections are live operator gates, not actions performed here.
   Reconcile the failure evidence, restore the verified clean snapshot once,
   and read back zero, no gap, correct baseline, filter, no-sudo and dependency
   properties before enabling the timer. Do not simply delete `gap` or the
   marker. If restoring is unavailable, stop and use approved cleanup plus the
   confirmed baseline preparation and a fresh verified snapshot.

   **Observe resets, then enable live resets.** Install the reviewed reset
   script and `common.sh` on the **PVE host**, root:root 0755, under
   `/usr/local/lib/homelab-runner/`; install the reset service/timer root:root
   0644 under `/etc/systemd/system/`. Create the root-owned host state directory
   `/var/lib/homelab-runner-reset` with mode 0700. Create root:root 0600
   `/etc/homelab-runner/reset.conf` in a root-owned non-writable parent:

   ```text
   VMID=<runner-vmid>
   SNAPSHOT=<filtered-clean-snapshot>
   GUEST_SERVICE=<runner-service>.service
   RUNNER_DIR=<absolute-runner-install-directory>
   RUNNER_UID=<numeric-runner-uid-in-guest>
   IDLE_SECONDS=30
   DIRTY_BUSY_TICKS=60
   LOCKFILE=/var/lib/homelab-runner-reset/reset.lock
   EXPECT_HOSTNAME=<expected-hostname>
   ```

   This is strict `key=value` data, **not shell syntax**: no quoting, expansion
   or spaces around `=`. EXPECT_HOSTNAME is required; both current and snapshot
   configs must match it exactly. Templates, privileged/rootfs-less configs
   and added mount-point keys (`mp0`, `mp1`, …) in either config are refused
   before any guest mutation. Duplicate identity keys are refused. Rootfs
   volume identity remains subject to the manual audit above; W11's reported
   rootfs equality/drift checks do not authenticate it. The VMID is required,
   with no deployment default, and must be
   outside the protected IDs/ranges above in every mode, including latch-clear.
   Snapshot names are
   letters followed by letters/digits/underscore/hyphen, at most 40 characters;
   `current` is refused. RUNNER_DIR must be an absolute path of letters,
   digits, slash, underscore and hyphen, with no trailing slash. It is retained
   as the expected guest installation identity. It must match the guest's
   root:root 0600 `/etc/homelab-runner/identity.conf`, whose entire content is
   exactly `RUNNER_DIR=<absolute-path>` then `RUNNER_UID=<decimal-uid>`, each
   with a final newline. RUNNER_UID is required in both configs, is 1..4294967294
   with no leading zero, and names the fixed guest service account, not a host
   UID or the installation directory owner. The host passes both expected values
   to every probe; either mismatch is UNKNOWN. The egress installer resolves the
   managed unit's `User=` and checks its UID against the protected config before
   installing anything. Keep the unit/drop-ins root-controlled and inspect
   `DynamicUser=no`; account/unit changes require reviewed config and baseline
   preparation. The host admission records also bind this UID. Existing configs
   without it and old admission records are refused: upgrade the bundle and
   configs together while held, and reconcile retained records through the
   existing owner recovery protocol, never by deleting them to bypass refusal.
   Unknown/duplicate
   keys, symlinked config ancestry, writable/non-root config ancestry, invalid
   paths and missing/non-executable binaries fail closed. Under that directory,
   `bin/Runner.Worker` and `bin/Runner.Listener` must resolve through the narrow
   [W11c updater layout](#w11c-runner-self-update-layout-and-unknown-probe-alerts).
   Python validates directory ancestry, exact link targets, executable type,
   access, ownership and write bits without a subprocess. The immediate parent
   executable must be the resolved `Runner.Listener`, not a shell running `runsvc.sh` or
   a same-named executable elsewhere. Verify this actual lineage on the target
   before rollout; an installation with different parentage needs review.
   IDLE_SECONDS is 1..3600. DIRTY_BUSY_TICKS is optional, defaults to 60, and
   accepts decimal integers 1..9999 with no leading zero. LOCKFILE must be directly in the protected host state directory.
   No runner credential file is read, transported or logged by the resetter.

   ```sh
   /usr/local/lib/homelab-runner/runner-reset.sh --status
   /usr/local/lib/homelab-runner/runner-reset.sh --dry-run
   systemctl daemon-reload
   systemctl enable --now homelab-runner-reset.timer
   systemctl cat homelab-runner-reset.service
   journalctl -u homelab-runner-reset.service
   ```

   The shipped service is dry-run. Observe clean/dirty and busy/idle cases
   before enabling live mode. A timer fires one minute after completion of
   the previous observation; flock also excludes manual overlapping runs.
   Status/dry-run perform read-only guest probes and may create the host
   lock file and write journal observations. They do not advance or clear the
   dirty/busy counter, create a STUCK/pending latch, stop a service/guest or
   roll back. Default invocation
   is also dry-run. The idle interval is sampled at one-second intervals.

   After exact live-mode approval, disable the timer, wait for any active
   observation to finish, and install a root-owned 0644 drop-in at
   `/etc/systemd/system/homelab-runner-reset.service.d/20-live.conf`:

   ```ini
   [Service]
   ExecStart=
   ExecStart=/usr/local/lib/homelab-runner/runner-reset.sh --live
   ```

   Record intent, reload systemd, read back the effective ExecStart, then
   enable the timer. Read back its next trigger and journal results. The script
   validates current LXC identity and snapshot before observing, and again
   immediately before mutation. For dirty/idle reset it stops the runner
   gracefully, confirms it inactive and Worker absent, then submits exactly one
   `pct shutdown "$RUNNER_VMID" --timeout 60 --forceStop 0`. **There is no
   automatic force-stop.** Any nonzero result (including outer CLI timeout),
   or success while still running, retains the pending latch and exits
   nonzero without stop, rollback or start. Elapsed time cannot settle a PVE
   task. Only confirmed stopped success allows one rollback and one start.
   After service readiness it also requires the restored witness counter to
   be available and zero. After the freshness check, `--read-counter`
   revalidates gap absence, counter, generation, active marker and baseline;
   any change refuses the read without retry and is treated as **DIRTY**.
   A changed/unavailable read or nonzero value retains the latch for operator
   reconciliation; a nonzero value could mean a bad baseline or an early job.
   This sampled check does not establish instantaneous witness or runner
   service liveness at return, atomic job admission or GitHub online state.

   ### Operating the live reset

   **Supplied observations from 2026-10-18/19, not fresh probes here.** On
   2026-10-19 the owner enabled live mode through `20-live.conf`. The first
   live reset recorded stop-runner intent, graceful shutdown without a force
   stop, rollback to the filtered snapshot, and start, followed by
   `reset complete; runner service active (GitHub online state not established)`.
   The next observation read `dirty=clean`. The completion message reports
   sampled local runner service readiness and a zero, available restored
   witness. The fixed witness read uses the revalidation described above;
   these historical observations do not establish that this fix was installed,
   instantaneous service liveness at return or that GitHub sees the runner online.

   The resetter logs `intent=stop-runner`, `intent=shutdown`, `intent=rollback`
   and `intent=start` before those mutations. A live dirty/busy escalation now
   records `intent=stuck-stop-runner` before its sole service-stop submission;
   that path never proceeds to shutdown, rollback or start. Each completed
   observation logs a `mode`/`dirty`/`idle` line. Read the host journal with a relative window:

   ```sh
   journalctl -u homelab-runner-reset.service --since "-15min"
   journalctl -t homelab-runner-reset --since "-15min"
   ```

   `journalctl --since` interprets unqualified absolute times in the host's
   **local time zone**, not UTC; the resetter's embedded timestamps are UTC.
   In the observed idle-observation case, the run holds the host lock through
   `IDLE_SECONDS` plus probe time (observed about 30–90 seconds). Busy
   observations can end the idle loop early; early refusals and live mutations
   have different lock durations. A manual `--status` or `--dry-run` during
   that window prints `REFUSE: another reset is running` and exits 1. That
   overlap refusal is expected, not a fault; wait for the active run to finish.
   The timer runs one minute after completion of the previous run.

   In the observed short-stall test, SIGSTOP for 3 seconds followed by SIGCONT
   left the witness running and marked the guest **DIRTY**, while the runner
   stayed active. It keeps admitting jobs until the host reset runs. SIGKILL
   or a watchdog kill restarted the witness, stopped the runner through
   `BindsTo`, and recorded an observation gap. A recovered short stall does
   not close admission by itself.

   **Disabling live mode requires exact owner approval.** Record intent,
   disable the timer, wait for the active run to finish, remove the
   `20-live.conf` drop-in, reload systemd, read back the effective dry-run
   ExecStart, then enable the timer and inspect its next trigger and journal.
   Do not delete the pending latch by hand: reconcile the platform outcome
   first, then use `--clear-pending --confirm-reconciled` as documented below.

   **Later supplied evidence:** the [board's October 19 checkpoint](../CURRENT_STATE.md)
   records the #82 resetter/witness redeploy with matching artifact hashes and
   four step 8 runs on source main `ca2c6af`. The first and second jobs succeeded,
   with workspace/cache markers absent in the second; the failed-first job
   failed as intended. The cancelled job's Worker kept running until it exited,
   and reset waited for that exit without force-stopping it. The final read-back
   reported active services, witness counter zero and no latches. The supplied
   DOCSREF task records acceptance of this live reset exercise on **2026-10-20**.
   These are attributed results, not fresh probes here or acceptance of the
   later STUCK-stop source change. The earlier pending-step-8 status is
   superseded for those four runs only. **A01/C-01 remains OPEN**: lost-contact
   reconciliation, required-check enforcement, broader admission while DIRTY
   and strict per-job isolation are not established by that exercise.

8. **Acceptance on the exact installed commit.** Record artifact hashes and
   the real runner identity/labels. Admit a synthetic first job which creates
   a unique harmless file in the workspace and another in a selected cache;
   confirm it reaches this runner and finishes. Hold further admission until
   a successful reset is journaled. Read back the guest, firewall, no-sudo
   state, runner online status and absence of both files. Admit a second job
   that asserts both files are absent and completes. Also exercise failed and
   cancelled first jobs and loss of contact with operator reconciliation.
   Verify `CI required result` and its branch-protection requirement are
   unchanged, including absent/failed/cancelled check enforcement. Archive
   sanitized evidence; leave any unexecuted acceptance item open.

## Limits and recovery

There is an accepted race: a job assigned in the instant between the idle
re-check and shutdown can be lost. GitHub shows the runner lost; the job must
be re-run after reconciliation. Waiting for an idle interval, then stopping
the listener gracefully and re-checking Worker absence minimizes the window
but cannot make the remote assignment atomic with host shutdown.

This periodic observer is **not a guarantee of a reset before every job**.
Back-to-back jobs can start before the timer/idle window. In the uninstalled
source, both the root witness (a 0.2-second wait after each scan) and resetter
use the same `worker_identity.py` scanner. A Worker must have the configured canonical `/proc/PID/exe` and its
immediate parent must have the configured Listener executable. PID starttime
and parentage are re-read to reject an identity change during a matched scan.
Process names are not authority: job-owned Python/sleep processes can call
`prctl(PR_SET_NAME)` on themselves, but a `Runner.Worker` comm alone, a copied
executable elsewhere does not count. A matching Worker executable with a wrong,
missing or disappearing parent is **UNKNOWN**, never proof of absence. This
includes a previously authenticated Worker reparented to PID 1 after Listener
exit. During initial observation the resetter refuses without shutdown,
rollback or service stop; if uncertainty occurs in the read-back after a STUCK stop, it
retains both STUCK and pending instead. Witness failure retains its uncertainty
marker and cannot prepare a clean baseline.

The source scanner first reads the executable link to skip unrelated processes
without opening their `stat` files. A possible Worker is then authenticated using a fresh
executable read bracketed by incarnation checks; the prefilter result cannot
supply identity or lineage. A changed candidate executable refuses the scan.
Exec into a Worker after an unrelated executable was sampled is detected on a
later scan, the same sampling limit as before. Reuse before the authentication
window with the same Worker image must still pass the new process's Listener
checks and reports busy; reuse during that window is uncertainty.

An ENOENT is discarded after rechecking that the process entry itself is gone,
or, for a missing executable link, proving the retained group terminal. That
proof requires a leader in state `Z` or `X`, every task in state `Z`/`X` in two
matching task-list/stat reads, and unchanged leader parentage/starttime across
the scan. Fully exited, unreaped groups are then skipped as authoritatively
exited, so they do not block idle reset, witness readiness or baseline preparation.
A zombie leader with live threads is classified using a live thread's executable,
with leader and thread incarnation checks around the read. Unrelated executables
are skipped; Workers still require authenticated Listener lineage and unchanged
executable resolution. Thread disappearance retries from a fresh task snapshot.
Missing executable evidence for the full budget, malformed or denied records,
changed identities and nonterminal entries still without an executable link
remain **UNKNOWN**. No sleep is added to a normal
scan; retries share at most 0.5 seconds of waiting across all entries, rather
than accumulating a new budget per process. Filesystem I/O and scheduling can
still exceed that budget and trigger the existing gap control. Kernel threads
receive no special exemption. These hermetic
fixtures do not prove real-kernel zombie-group semantics, PID-namespace visibility
or LXC behavior; those remain target-environment verification gates.
Read/permission errors are unknown, not absent; detected replacement of
a running configured binary is unknown. Proc sampling is not an atomic process
snapshot and does not provide binary attestation or per-job isolation.

The bounded missing-executable/task retries retain the same incarnation
locally, including an empty task directory during final teardown. An empty
listing alone is never exit proof: the process must vanish or a fresh complete
group must pass the existing checks. An identity change, permission failure or
incomplete enumeration still invalidates the whole observation: retrying just that entry
with a new identity would discard uncertainty while retaining earlier PID
observations. The witness discards the partial set, revalidates configuration
and enumerates again, at most three attempts within the unchanged one-second
budget. A pinned installation change remains terminal for that observer.

The witness increments a durable counter once for each new authenticated PID
observed during its process lifetime. Restart may double-count (safe dirty
bias); no wall-clock value determines cleanliness. Logs, clock rollback,
rotation and deleted logs cannot clear this counter. This assumes the expected
Listener lineage and unprivileged job code without ptrace/injection access to
the Worker or Listener. Read back Yama/ptrace policy and process isolation on
the target; sudo removal alone does not establish them.

**Process provenance remains a separate residual (A4, OPEN).** Even when both
configured executable files are unchanged and protected from writes, unprivileged
job code can manufacture a matching Listener/Worker pair by executing those
files itself, for example with `LD_PRELOAD` or exec. Path/parent checks cannot
distinguish that pair from the runner service's processes. A forged busy signal
defers cleanup until the configured tick bound produces a loud **STUCK** marker
and one attempt to stop the managed runner service. Cleanup then waits for the
owner. A surviving forged Worker keeps the stop outcome UNKNOWN even if the
managed service is inactive; the resetter does not kill that process.
A job executing only the real Worker outside a Listener instead causes repeated
UNKNOWN refusals, with no automatic stop/reset; UNKNOWN preserves any existing
streak and is not counted as an authenticated busy tick. Both cases can block
cleanup. Root-observed runner service MainPID ancestry is the follow-up design
and requires an owner decision. This round does not implement that boundary or
claim A4 closure; this residual is independent of writable-install risk below.

**Writable runner installation remains an explicit limit.** The egress installer
runs the identity helper's `--report` before any installation, printing numeric
owner/group/mode for the install directory, `bin`, and both executables, plus
an unconditional warning. Review job-user access through ancestors, groups and
ACLs as well. Directory permissions are reported, not changed; W11c additionally
refuses executable ownership outside root/the configured runner UID and group/other
write bits. Upstream self-update can still require runner-owner write access.
If job code can overwrite
or replace these binaries/directories, it can forge executable identity; that
attack is **out of scope** here. Path checks are not a claim of protected binary
contents. Preserve the report and this residual risk in live acceptance.
The root-only directory/files protect against direct unprivileged state writes;
verify that boundary on the target as well. Polling can miss a Worker living less than one second (a real CI job cannot
under the task's workload assumption: checkout alone takes seconds). This is
a sampling limit, not proof of atomic job admission.

Each validated daemon start advances the root-only `generation` and durably
writes `observer-active`. Only graceful SIGTERM/SIGINT completion removes that
marker (or explicit stopped baseline preparation). An existing marker on start
means an unclean predecessor: write `gap` with the new generation and increment
`jobs-seen` **before** publishing a new marker. Gap is written first so an
interrupted counter update still cannot become clean. Graceful restarts without
a gap preserve zero; kill, failure and watchdog restarts retain uncertainty.
Neither a healthy restart nor a graceful stop clears an existing gap.

The 10-second watchdog alone cannot detect a shorter stall that recovers in time.
As a conservative addition, the observer records `scan-progress` with generation
and monotonic scan-start time. A gap exceeding one second between scans (including
slow scans) is durably dirty; clean reads reject stale/missing/invalid progress.
The uninstalled source's scan performance criterion is **p99 scan time at 3,000
steady processes <= 100 ms and at least 4x lower than the pre-change p99 measured
in the same run**.
This criterion is **NOT demonstrated live**; no live measurement of these
changes has happened. The source witness interval is scan + 0.2 s sleep + durable
counter writes and must stay well under `MAX_SCAN_NS = 1 s`. The opt-in
[`benchmark_runner_scan.py`](../../tests/ci/benchmark_runner_scan.py) reports
p50/p90/p99 for before and after, source hashes and checked phase completeness.
Run it serially with the actual pre-change identity and witness files supplied
through `--before-identity` and `--before-witness`. It exits nonzero if the p99
criterion fails, any phase fails (including witness or cleanup), measurements
are incomplete, or the steady load is not 3,000 owned sleepers. Quantiles
include failed scans; reported scan errors also prevent a successful overall
result. Smaller runs are diagnostics only and cannot establish acceptance.
Slow I/O or scheduling can
produce extra resets, intentionally. Progress is written only after scan/counter
updates; there is no wall-clock freshness decision. A stall that recovers before
the next timer read still records a sticky gap. On graceful shutdown the same
interval check runs before marker removal. These source protocols do not prove
the target systemd dependency or watchdog behavior; establishing that requires
the separately authorized live probes above.

A missing, unreadable, malformed or incorrectly owned counter, missing
baseline record, missing active marker, malformed generation/progress, gap record
or inactive/stalled witness is treated as **DIRTY** when observed by the read
protocol, with unavailability logged loudly. After validating scan progress
and its monotonic freshness, `--read-counter` revalidates gap absence, counter,
generation, active marker and the full baseline. Any change refuses the read
without retry and the resetter treats it as **DIRTY**. This prevents the
reviewed stale-zero/fresh-progress splice during stall recovery under the
trusted single-writer and stopped-baseline-preparation protocol. Service
activity is sampled before the state reads and is not reread at return;
these checks do not establish instantaneous service liveness or atomic job
admission. A stop or job arriving after a valid observation remains a sampling
limit. An explicit snapshot/baseline-name or recorded
zero-baseline mismatch refuses reset before mutation. Snapshot disk contents
cannot be read while stopped through this interface: the operator must prove
zero before taking the snapshot. The post-start zero check uses the same
revalidation: a changed, unavailable or nonzero read refuses completion and
retains the pending latch. It neither proves a correctly captured baseline nor
closes admission; after a successful start, the guest and runner can remain
active while the latch blocks further automatic resets.
Snapshot restoration
does not undo network effects or prove registration credentials were never
exposed. Egress permits public HTTPS/HTTP, including possible public relays;
it is not a domain allowlist or exfiltration barrier. Public-address services
on a local network require additional operator policy. Input is unchanged;
DHCP, NTP and other new outbound protocols are denied. Supply compatible
static addressing/time configuration and verify boot networking, including
IPv6 ND, before live acceptance. Strict per-job isolation remains unproven.

### STUCK: one managed service stop, then owner recovery

The 2026-10-20 owner decision supersedes the former alert-only STUCK policy
that left the managed runner admitting jobs during the 2026-10-19 incident.
It is a narrow bounded-closure mitigation related to
[option C](../design/runner-admission-while-dirty.md#c-host-side-stop-before-the-idle-window),
triggered at the existing busy limit, not on every DIRTY observation. It does
not implement that proposal's broader admission/generation protocol.

Each completed **live** observation with dirty witness state and an authenticated
busy Worker increments host `/var/lib/homelab-runner-reset/dirty-busy` under the
existing flock. Its first value, 1, records the first tick of the streak; it
stores VMID/snapshot/hostname and a tick count, not a wall-clock deadline. Files
are mode 0600, atomically replaced, file-synced before rename and directory-synced
afterward in the root-owned 0700 host state directory. Records survive host and
guest restarts; unreadable/garbage/wrong-permission or identity-mismatched
retained records fail closed. A known clean or idle live observation clears an
un-escalated streak; failed/unknown probes preserve it and exit nonzero. Status,
dry-run and default invocation leave the counter and latches unchanged. The
default remains **60 live ticks**, roughly an hour plus probe time at the
completion-relative timer cadence; manual live runs count, so this is not a
wall-clock guarantee. A dirty/idle live observation still follows the ordinary
reset path instead of escalating to STUCK.

At the limit, the resetter durably writes `stuck`, logs **STUCK**, revalidates
both current and snapshot identity, and durably writes the identity-bound
`pending` record with `step=stuck-stop-runner`. The pending file and directory
are synced and `intent=stuck-stop-runner` is journaled **before** exactly one
`pct exec` submission of `systemctl stop --` for the configured runner unit.
That submission has a 90-second host timeout. Only success followed by two
bounded read-backs (30 seconds each), unit `ActiveState=inactive` and Worker
absence, records `STUCK: managed runner inactive and Worker absent` and clears
pending. **STUCK remains, and the invocation still exits nonzero as an alert.**
It performs no guest shutdown, force-stop, rollback, start or runner restart.

A failed/timed-out stop, unavailable/malformed service read-back, still-active
unit, present Worker or unknown Worker probe leaves **UNKNOWN** and pending
alongside STUCK. A timeout of the host command does not cancel the guest's
systemd stop job. Inspect the original job and actual state; never submit a
second stop to resolve uncertainty. Every later automatic/live/status/dry-run
invocation refuses **before any PVE call**, even if the guest is now idle,
clean, or still running. The explicit reconciled pending-clear command is the
only exception and leaves STUCK intact. A pre-existing STUCK record from the
old script also refuses without a new stop: upgrade is not permission to replay
an action. A crash after writing STUCK but before writing intent may leave STUCK
alone with no submission. **Latch presence or absence of pending is not proof
of a stopped runner**; retain the confirmation journal and verify guest state.

Read `systemctl show homelab-runner-reset.service -p Result -p ExecMainStatus`
and the host journal. The failed oneshot is the alert; there is no external
notification service. No automatic recovery or admission reopening occurs.

**Graceful-stop contract and limits.** Busy no longer vetoes this one service
stop: it may interrupt a current or assigned job. The resetter submits the same
graceful `systemctl stop` used by the idle-reset path and adds no force-kill,
`pct stop`, or timeout escalation. Before deploying, the owner must inspect the
effective runner unit's `ExecStop`, `KillSignal`, `KillMode`, `TimeoutStopUSec`,
`SendSIGKILL` and restart/dependency policies. Require graceful shutdown with
no force-killing stop hook or timeout escalation (`SendSIGKILL=no`); these
installed-unit properties are prerequisites, not enforced or proven by this
source patch. A stop that cannot finish within the host bound remains UNKNOWN;
it does not grant permission to kill a Worker. Ordinary guest shutdown still
uses `--forceStop 0` and requires confirmed stopped success before rollback.

Stopping the managed service **does not defeat a job-created replacement
Listener**, writable runner binaries or stolen/reused runner identity. The
service and Worker read-backs are sampled local evidence, not proof that GitHub
cannot assign another job or that an unmanaged Listener cannot appear. Host
transport failure can leave admission open. STUCK is a host automation latch,
not a guest boot/start veto: an external restart or reboot can reopen admission
because the runner remains enabled. Keep those actions prohibited during
recovery; a guest-enforced hold needs a separately reviewed change. A4 process
provenance, strict per-job isolation and A01/C-01 remain OPEN.

**Owner recovery procedure (no automatic clearing):**

1. Disable the timer under the owner's exact authorization, let the current
   reset process and any original stop job settle, and retain the host lock
   discipline. Preserve `stuck`, `dirty-busy`, any `pending`, the protected
   configuration and journal in an owner-controlled evidence directory outside
   the guest. Do not delete the lock file or change identity to bypass a latch.
2. Verify the exact VMID is unprotected and both current/snapshot configs,
   hostname, rootfs/storage identity and mounts match the intended target.
   Read guest state, the managed unit's state/job/result and Worker/Listener
   processes. Resolve the original stop outcome from those records, including
   a continuing stop job after host timeout. An active runner or surviving
   Worker requires owner reconciliation; neither STUCK nor a failed command
   proves admission closed. Do not blindly resubmit or force-kill.
3. If pending exists, reconcile it fully and use `--clear-pending
   --confirm-reconciled` below. This clears only pending, never STUCK, and does
   not restart anything. Verify pending absence and preserve its evidence.
4. With admission held closed, resolve contamination through the owner's
   separately authorized recovery procedure. Verify the resulting guest,
   witness/baseline, egress and no-sudo state; clearing STUCK does not clean a
   guest. The timer remains disabled. Once the owner deliberately authorizes
   reopening admission, journal intent, restart the managed runner once and
   read back its result and intended registration. Reconcile any UNKNOWN
   restart before taking another action.
5. Only after that deliberate recovery, archive and remove the exact `stuck`
   and `dirty-busy` records and sync the host state directory. Do not remove
   pending by hand. Run status/dry-run and inspect the journal before an
   owner-authorized timer resume. Unexpected state leaves the latch in place.

The root-owned host file `/var/lib/homelab-runner-reset/pending` is atomically
replaced and synced before every live step and retained on failure. All later
timer/live/dry-run/status invocations refuse **before any PVE call** while it
exists. `--status` logs why work is stopped, the unconfirmed step and the
recovery steps to stderr and the host journal. There is no automatic retry.

For recovery, record intent and disable the timer; let any running reset
process settle and preserve the exact pending file and journal in an
operator-controlled evidence location. For `stuck-stop-runner` or
`stop-runner`, reconcile the original systemd stop job, service state and Worker
absence as above; do not assume there was a guest shutdown. For a shutdown
intent, **read the PVE task log for the original shutdown task** and establish
its terminal outcome; an outer CLI timeout or `running` status is not a terminal
task result. Confirm the exact
guest with `pct status "$RUNNER_VMID"`. If the operator decides a manual
stop is necessary after resolving that task, record that specific decision,
submit `pct stop "$RUNNER_VMID"` once and read back its task and stopped
state. Never replay an unknown rollback/start/stop. Reconcile snapshot,
service/Worker and all pending operations before proceeding.

After authoritative reconciliation and any owner-approved recovery, use this
**explicit** host command (do not remove the pending file by hand):

```sh
/usr/local/lib/homelab-runner/runner-reset.sh --clear-pending --confirm-reconciled
/usr/local/lib/homelab-runner/runner-reset.sh --status
/usr/local/lib/homelab-runner/runner-reset.sh --dry-run
```

Latch-clear first refuses protected VMIDs before any PVE call. It holds the
same flock, requires the confirmation flag, compares
recorded VMID/snapshot/hostname to the protected config, revalidates **both**
PVE configs and reads the guest state before clearing only pending. If STUCK
exists, it is validated and retained; status/dry-run still refuse until the
owner finishes STUCK recovery above. It does not stop, roll back or start
anything and cannot prove the operator actually
read the task log; the flag attests to that manual reconciliation. A changed
config/latch identity is refused, not silently adopted. If the guest remains
stopped, observation refuses until a separately authorized manual start is
settled. Read back the journal and absence of the pending file before
re-enabling dry-run observation. Do not delete the lock file while any process
might hold its inode.

Rollback procedures also require intent and read-back:

- Disable resets with `systemctl disable --now homelab-runner-reset.timer`.
  This does not cancel an in-flight service: inspect its journal and pending
  record and let a known operation settle. Remove only the live drop-in,
  reload, and read back `--dry-run` before re-enabling observation. Do not
  delete snapshots, retained volumes or evidence as part of this rollback.
- To remove egress after exact approval, first disable resets and stop the
  runner. In the guest run `systemctl disable --now
  homelab-runner-egress.service`, then `nft delete table inet
  homelab_runner_egress`. Read back table absence. Remove the specific runner
  `20-egress.conf` drop-in and reload systemd only if approved; otherwise it
  correctly continues to require the filter. Disabling the unit alone does
  not remove the rules. Keep admission closed until replacement isolation
  exists. A reset to the filtered snapshot reinstates egress, so reconcile
  snapshot/configuration before any timer resumes.
- Storage recovery uses the retained old volume only after stopping the guest
  and confirming exact old/new volume identities. Select an owner-reviewed
  reattachment/restore procedure for the installed PVE version; never repeat
  an uncertain move or delete either volume. The old image predates hardening:
  keep admission closed and reapply no-sudo/egress before use.

## Offline evidence scope

`python3 -m unittest discover -s tests/ci -p test_runner_hardening.py` runs
shell syntax checks, scratch-script guard mutations against behavioral
fixtures, witness process/counter checks and a rendered-rule packet/order
oracle. Static drop deletion checks are retained as supplementary evidence. Existing CI already discovers this file;
no workflow change is needed. The source nft template uses named standard
network constants rendered to ordinary CIDRs because the publication guard
forbids literal private addresses, even in policy source. The rendered rules
are self-contained and inspectable with `install-egress.sh --print`.

The guard mutation mapping is executable in `GuardMutations`: configuration
syntax/value guards map to `test_config_guard_cases`; current/snapshot identity
guards and their validation calls to `test_current_and_snapshot_preconditions`;
transport/status/probe/baseline refusals to the observation-error cases; lock,
pending/recovery, idle/dry-run, service-stop, shutdown/rollback/start, readiness
and restored-zero guards to their corresponding behavior methods. Trusted-path
calls map to `test_trusted_path_calls`, common ownership/mode/symlink guards to
`test_common_path_guards`, and the embedded identity-probe exit-status guard to its protocol test.
Each guard must map to a callable test; unmapped refusal guards fail the harness.
All 62 adopted guard cases remain (the name probe is now the identity probe); additional config/state guards are covered too. Four stdlib multiprocessing workers run only the
mapped method per mutant, with reusable immutable command fixtures and private
mutable copies. Grouped adversarial cases select the refusal message of the
mutated guard, and stop at the first failed assertion. Results are reported in source order. Each mutant must parse as
Bash and cause an assertion failure; harness errors do not count as detection.
The full unmutated behavior suite still runs once. No workflows/timeouts changed;
the handoff records measured before/after runtimes, not target-runner CI timing.
The obsolete elapsed-time text substitution no longer changed the script, so
each distinct shutdown outcome runs once, with an added real shortened CLI
timeout and outstanding-task/latch control; no behavioral mutant is removed.

`test_runner_identity.py` uses hermetic temporary process trees (exe links,
stat/comm/status records), never ambient `/proc` or privileged processes. Both
callers exercise orphaned Workers, disappearing parents and wrong-parent
executables; different-executable lookalikes still permit absence. Integration
fixtures substitute the test UID and omit host config ancestry checks, while
separate tests execute the **original** config-trust function with injected OS
metadata for foreign owners, writable ancestors and symlink ancestry. These
fixtures do not prove real root/job-user isolation.

`test_runner_identity_mutations.py` adds executable Python identity/config and
shell streak/threshold/STUCK mutants to the existing 64 shell mappings. Four
processes execute private behavioral fixtures; each mutant must parse and cause
an assertion failure, with errors/timeouts rejected as harness failures. This
includes deleting the original root-owner predicate, losing lineage, treating
EACCES or an unproven exit as absence, and discarding durable busy/stuck state.
STUCK-stop fixtures record the pending contents at submission and the ordering
of sync, journal, stop and read-back. They cover stop errors/timeouts, failed or
active service read-back, surviving/unknown Workers, persistence failures,
identity guards, non-mutating observers and owner-only recovery. Additional
mutants remove the stop, intent, observer gate and sticky refusal.
The new witness mutants also reject scan-time subprocesses, unbounded retries,
a relaxed one-second budget and missing exception types. Deterministic monotonic
fixtures exercise transient recovery, partial-result discard and durable gaps.
Independent reset control tests also use four processes with private fixtures;
their individual names, failures, errors and skips are replayed to unittest.
Missing results or pool timeouts fail the suite. Witness timing tests remain serial.

Fake commands do not validate installed PVE/nft versions, kernel capabilities,
real systemd ordering, privileges, packet filtering, snapshot consistency or
GitHub acceptance. **Kernel/network-namespace packet tests are still required in an authorized
environment**, including IPv6 ND, mapped/translation paths and conntrack.
`nft -c -f` must be executed successfully on the intended guest before applying. The delivery handoff records sandbox commands and
limitations. No source test or dry-run closes A01/C-01.
