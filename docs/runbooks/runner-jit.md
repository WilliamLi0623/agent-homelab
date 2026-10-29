# One-job JIT runner: source-only runbook

This is rollout **step 1 only**: an additive host controller, guest helper,
unit template and offline tests. Nothing is installed or enabled. The current
`runner-reset.sh`, W11 admission machinery, witness, egress filter, workflows
and labels are unchanged. A01/C-01 remains open. No credential or live action
is authorized by this page.

The selected design is repository-level JIT registration with a GitHub App.
Hermes retains scheduling ownership; this companion replaces only the CI
runner's reset/registration cycle when a later cutover is authorized. It does
not create guests or schedule jobs.

## Cycle and retained evidence

1. The root host process takes the **same lockfile as the existing resetter**
   and a JIT lock, both for the entire cycle. The old reset timer must be
   disabled at cutover; matching the lock alone is not a mode switch. Pending,
   stuck and admission-veto latches refuse work before any PVE call. The target
   and snapshot must be the expected unprivileged, non-template LXC with the
   same rootfs and no added mount points. Protected guests, workers and
   Sessions are rejected.
   Both current and snapshot configurations use the identical grammar and
   identity rules as `runner-reset.sh`'s `validate_config`: only empty lines
   and lines starting with `#` are skipped; every other line must match
   `^[a-zA-Z][a-zA-Z0-9_]*:[[:blank:]]*(.*)$`. Raw `lxc.*` directives,
   including mounts, cgroups and hooks, are therefore refused as malformed,
   and `mp<N>` keys are forbidden. Duplicate rootfs, unprivileged, hostname
   or template fields are refused. Values retain trailing whitespace;
   rootfs must be nonempty, unprivileged exactly `1`, hostname exact, and
   template absent/empty or exactly `0`, as in the resetter.
2. Before minting, require a running guest, clean witness counter **0**, no
   Worker, no running JIT instance and an inactive, disabled/masked persistent
   runner unit. The guest helper checks for registration filenames without
   opening them. Its root-owned launch template must already be supplied.
   Generation 1 establishes an initial shutdown/rollback/start/clean-witness
   receipt itself, after those preconditions. Each subsequent generation uses
   the preceding cycle's reset boot identity; an unexpected reboot refuses.
3. Names are `homelab-runner-g<N>`. Generations start at 1 and advance by one
   only after the previous record is COMPLETE. A pre-existing remote name
   refuses admission. Persist `POST_PENDING` with file and directory fsync
   **before exactly one** generate-jitconfig request. Persist the returned id;
   the encoded config stays in memory and goes through **pct stdin**, never a
   host file, command argument, environment variable or log.
4. The root guest helper creates an exclusive `config-N` file under the
   tmpfs runtime directory, mode **0400**, owned by `runner`. The enclosing
   directory is root-owned, mode 0755. It verifies the actual covering mount is
   tmpfs, including nested mounts. A lost delivery is never repeated. The host
   starts `homelab-runner-jit@<generation>.service` once. `Restart=no`; no `runsvc.sh`, no
   persistent registration and no boot enablement.
5. The guest's root `ExecStopPost` writes an exit receipt. The host waits on
   that receipt **and** inactive/failed systemd state with no control process,
   pending job or populated cgroup. This is a two-second unit-exit observation,
   not an idle-window sampler. A witness gap does not stop an in-flight job.
   After exit, require Worker absence and a recognised witness result under
   the table below. A counter >=2, baseline mismatch, malformed/empty output
   or failed read durably halts the generation before any reset operation.
6. Record intent before each shutdown, rollback and boot, submit once, then
   read back. After the new boot passes preconditions and clean-witness checks,
   read the GitHub runner **by exact name**. Normally it is absent. If an idle
   orphan remains, its id must match the recorded id; persist DELETE intent,
   delete once and read back absence. A 404 alone is not proof. Only then
   record COMPLETE. The invocation ends here; it never launches N+1 itself.

The tmpfs check decodes mountinfo path escapes and follows mount ID/parent ID
links through every covering mount, including bind mounts with a non-root
filesystem root. It requires one complete chain with a single visible leaf;
same-point tmpfs-over-disk is accepted only when tmpfs is that leaf, regardless
of line order or numeric ID order. Deeper disk mounts, branches, cycles, missing
links, hidden ancestor mounts and unreadable or malformed mountinfo refuse
custody. Mounts must remain stable between this check and the config file open.

Host records are root-only JSON in `/var/lib/homelab-runner-jit`, one file per
generation, with retained phase/status events, runner id and reset boot
identity. They contain no response bodies or secrets. Config identity is
hashed into the record; changed target/credential configuration refuses an
existing journal. Preserve records across host reboot and upgrades. Never
delete/edit a record to make an uncertain generation reusable. Partial PVE
steps require owner reconciliation against original platform task records;
the controller has no automatic retry or latch-clear command.

`--action status` is the default and prints only a validated phase. The
`cycle` action resumes observation/reconciliation or starts a fresh sequential
generation; COMPLETE re-runs are no-ops. `stop-idle` is an explicit exceptional
path: prove local Worker absence, **DELETE first**, read back remote absence,
recheck Worker absence, then stop the Listener. Only authoritative exit
readback (the recorded boot identity, exit receipt and stopped unit/cgroup)
permits persisting `EXITED` and resetting. Command success alone leaves
`STOP_UNCONFIRMED`: false, unavailable or boot-mismatched readback keeps this
non-actionable state. Fresh `cycle` and `stop-idle` invocations refuse it;
they do not repeat DELETE/stop, shut down, roll back or mint another generation.
If assignment races DELETE, a busy/unknown probe refuses the stop. This conservative test behavior
does not settle GitHub's real DELETE-vs-assignment semantics. Assignment after
the final Worker-absence sample but before `systemctl stop` remains an
**UNVERIFIED** boundary window; the local recheck cannot make those operations
atomic. Both this window and the real DELETE/assignment semantics require
separate throwaway acceptance.

## Witness protocol and refusal latch

JIT uses only `job-witness.sh --read-counter SNAPSHOT`. Its complete successful
response vocabulary is a canonical ASCII decimal in `0..99999999999999999999`,
`observation-gap`, or `baseline-mismatch`. The script emits one trailing LF;
the parser also accepts the same token without that LF. Extra lines, whitespace,
CRLF, signs, leading zeros, non-ASCII digits, invalid bytes and out-of-range
numbers are malformed. No `.strip()` or Unicode decimal conversion is used.
An unsuccessful command (including timeout/transport refusal or oversized
output) is unavailable regardless of its stdout, even if it printed `0`.

This is the single action table implemented by `WITNESS_ACTIONS`. “Reset” means
only that this witness check permits continuing after the other exit, Worker
absence, target and latch checks; it is not independent reset authority.
“Halt” atomically persists `phase=HALTED` with the listed constant status.

| Response / outcome | Existing `runner-reset.sh` treatment | JIT before reset (exit, orphan, idle-stop, bootstrap) | JIT clean check (pre-mint and after boot) |
| --- | --- | --- | --- |
| `0` | `clean`; no dirty reset | Permit reset check | Permit clean check |
| `1` | `authorized` with an admission receipt, otherwise `dirty` | Permit reset check | Halt: `witness-not-clean` |
| Canonical decimal `2..99999999999999999999` | `dirty` | Halt: `witness-multiple-jobs` | Halt: `witness-multiple-jobs` |
| `observation-gap` | Warn and treat as `dirty` | Permit reset check after exit/absence; never trigger an in-flight stop | Halt: `witness-not-clean` |
| `baseline-mismatch` | `mismatch`; close admission and explicitly refuse reset | Halt: `witness-baseline-mismatch` | Halt: `witness-baseline-mismatch` |
| Empty, unknown or malformed successful stdout | `dirty`; warn unless the result matches the resetter's unbounded positive-decimal regex | Halt: `witness-invalid-output` | Halt: `witness-invalid-output` |
| Nonzero exit / command unavailable | Replace result with `unavailable`, warn and treat as `dirty` | Halt: `witness-unavailable` | Halt: `witness-unavailable` |

The resetter uses shell command substitution, which removes trailing LFs; JIT
deliberately validates the stricter wire format. The resetter's dirty handling
is not JIT permission to reset malformed or unavailable evidence. After its
own reset, the resetter requires `clean` as well. Other witness modes are not
counter responses: `--read-admission` returns a positive generation only for
clean evidence, `--read-observation` returns a validated JSON observation,
and baseline preparation prints a confirmation. All are rejected as counter
data unless indistinguishable from a legitimate count; JIT never calls those
modes. Witness validation failures exit nonzero, with diagnostics on stderr.

Every JIT witness read uses this table, including the first bootstrap reset,
lost-POST orphan recovery and the post-boot readiness loop. Readiness can retry
other preflight failures; it cannot retry a refused witness into a healthy
result. Invalid evidence prevents all **subsequent** shutdown/rollback/boot
submissions. A refusal after boot preserves that already-submitted reset in
the event history and forbids COMPLETE or further work. On exceptional
idle-stop, DELETE/absence and authoritative stop/exit still precede the witness
read; a refusal does not undo those completed actions.

`HALTED` survives new Journal/API/Guest/Cycle objects and host restart. Both
`cycle` and `stop-idle` refuse the same generation, even if a later witness
looks clean. The next generation is refused because the prior record is not
COMPLETE. Records retain only the constant reason and existing identity/event
fields, never raw witness stdout or stderr.

For witness `HALTED` reconciliation, keep the driver stopped and preserve the
generation record and event history. The operator must inspect the configured
guest/snapshot/rootfs identity, the witness's protected baseline and observation
records, the original boot/exit evidence and Worker absence, and read back the
exact remote runner name/id. A clean-looking new probe does not settle earlier
invalid evidence. Diagnose a mismatch against the selected snapshot; do not
rewrite the baseline marker to make the check pass. Settle any original pending
platform/API operation by its own records, without replay. Any repair, baseline
preparation or reset needs separate exact owner authorization and verified
registration-free clean-boot evidence. Arrange an owner-reviewed reconciliation
and terminal receipt that preserves the halted generation's evidence before
authorizing a successor. This source-only step supplies no latch-clear or
terminal-receipt command: do not erase the record, change its phase to COMPLETE,
reuse its number or start another journal to bypass reconciliation.

## Configuration and credential custody (not applied)

The host entry is `deploy/runner/runner-jit.sh`. It uses `common.sh`'s root and
trusted-path checks, and Python repeats them for config and state. Dependencies
are the existing host tools (`pct`, systemd in the guest), Python standard
library and **openssl**; no package download is required. Child environments
are minimal, redirects and environment proxies are disabled, HTTP responses
are bounded, and core dumps are disabled. No automatic install script ships.

Supply a deployment-created root-owned **0600** JSON file with `--config
"$JIT_CONFIG"` or `HOMELAB_RUNNER_JIT_CONFIG`. It must be outside the repository,
with no symlink or writable ancestor, and must not be `reset.conf`. The latter's
parser is unchanged and rejects new keys. Required keys:

| Keys | Deployment value |
| --- | --- |
| `app_id`, `installation_id` | Positive integer App and installation ids |
| `private_key_file` | Absolute host-only PEM file path outside any repository, root-owned 0600, trusted ancestors; never supply PEM content |
| `api_url`, `repository` | Direct HTTPS API origin (documentation example `https://example.invalid`); repository `<owner>/<repo>`; no redirects |
| `vmid`, `snapshot`, `hostname` | Authorized CI guest id, registration-free baseline, expected guest hostname (documentation value `pve-node`) |
| `runner_dir`, `runner_uid`, `persistent_service` | Exact guest installation directory, numeric non-root `runner` uid and old managed unit |
| `reset_lockfile` | Exactly the existing resetter's lock under `/var/lib/homelab-runner-reset` |
| `runner_group_id`, `labels` | Explicit validated group id and labels; labels must include `self-hosted`, `Linux`, `X64` |

Host state directory mode is 0700; create it only during the later authorized
installation. App/key paths, ids and provider origins are deployment data,
never examples to copy into source. Installation requires the owner to audit
the original reset lock setting and baseline storage/snapshot identity.

Install the App on **only this repository**, with **Administration: read &
write** and implicit Metadata read, no extra permissions or webhooks. This
permission can alter or delete the repository and its protections: host root
is the custody boundary. No existing CLI login is used. The host signs a
short-lived RS256 App JWT using `openssl dgst -sha256 -sign`. After checking
file trust and rejecting repository ancestry for both config and key, the host
opens the key and passes only an inherited descriptor (`/dev/fd/N`) to openssl;
the configured key path never enters child argv. The descriptor closes when
signing finishes, including on failure, before the token request. Signing input
goes over stdin. The host exchanges the JWT for an installation token nominally valid
for **one hour**. It requests only this repository and `administration: write`,
checks the returned expiry and refreshes only in memory before expiry. An auth
or rate-limit rejection latches; there is no refresh/retry loop after 401/403.
Neither the private key, JWT nor installation token enters the guest. Rotation,
uninstallation and configuration changes require a reconciled, owner-managed
transition; they do not reset the generation counter.

Path checks and subsequent config/key opens are not atomic. The root-owned,
non-writable files and ancestor requirement is the trust boundary; it does
not protect against a privileged process replacing a path between check and
open. Deployment must keep these paths stable while the controller runs.

The guest requires a root-owned 0644 `/etc/homelab-runner/jit-launch.json`,
with exactly `runner_dir`, `runner_uid`, `persistent_service`, `argv`. These
are non-secret settings. `argv` is the **single injectable launch template**;
its first argument must be the configured installation's `bin/Runner.Listener`
and it must contain `{jitconfig}` exactly once. There is deliberately no
working default. A *candidate*, **UNVERIFIED**, is:

```text
["<runner-dir>/bin/Runner.Listener", "run", "--jitconfig", "{jitconfig}"]
```

Settle this interface against the throwaway runner version before installing
any credentials. Substitution uses `execve`, never a shell. With this candidate
the config is visible in the Listener's argv and readable by the job user;
it is a one-job identity, not an admin token. Guest stdout/stderr are discarded
by the unit to prevent journal exposure. Whether the Listener itself writes
credentials or the config into `_diag`/disk remains an acceptance gate; the
source cannot claim to control arbitrary upstream diagnostics.

The new template binds only to the **egress** unit. For the existing managed
unit, the contemplated witness-binding removal is **documentation only**:
inspect its effective dependencies, then an owner-reviewed drop-in would reset
the list and preserve egress (plus any other required non-witness bindings):

```ini
[Unit]
BindsTo=
BindsTo=homelab-runner-egress.service
```

Merely adding another BindsTo line does not remove the old witness binding.
Do not apply this example or alter the current service in step 1. The
persistent unit stays disabled in the future registration-free baseline.

## Failure table

| Observation | Durable result / recovery |
| --- | --- |
| Pending/STUCK, dirty witness, Worker, active unit or invalid baseline | No mint; reconcile the exact precondition, preserve existing latches |
| Lost reply, timeout, 5xx or malformed POST success | POST_PENDING; read by name, never POST again for N. If found, record id, reset and remove orphan. If absent, retain UNKNOWN because POST may still finish later |
| 409/name exists | REJECTED/name-conflict; do not adopt or delete an unrelated runner |
| 401 expired/revoked credential | REJECTED; owner repairs scoped credential and reconciles the journal, no automatic retry |
| 403 secondary/rate limit or permission denial; 429 | REJECTED; no retry storm; owner investigates permission/limit and reconciles |
| Crash after id recorded, before start submission | Discard that generation's config, reset and remove orphan; never re-mint or start it |
| Lost delivery/start/stop/reset reply | Pending phase retained; original platform operation must be reconciled, never resubmitted |
| Stop command returned, but exit readback is false, unavailable or boot-mismatched | STOP_UNCONFIRMED; no automatic progression or replay, including after host restart; follow the operator procedure below |
| DELETE reply lost, 404 or race | GET by name. Absence confirms removal; remaining entry retains DELETE_PENDING, no second DELETE; id mismatch or busy entry refuses |
| Listener failure/cancellation | Exit receipt and stopped-unit proof trigger normal reset and orphan reconciliation |
| Guest crash, boot identity change, host killed mid-PVE operation | Fail closed for owner platform reconciliation; do not infer a completed rollback from a clean-looking guest |
| Witness baseline mismatch, malformed/empty output, failed read, or nonzero/gap at a clean check | HALTED with the table's constant reason; no reset after refusal, COMPLETE or successor, including after restart; follow witness reconciliation above |
| Listener does not exit within 55 minutes | RUNNING with timeout status; no automatic stop. Explicit stop-idle follows DELETE-first; a job/unknown Worker vetoes it |
| Counter >=2 at any witness read | HALTED/witness-multiple-jobs; no new registration or automatic reset |

Queues wait while admission is closed. A still-running generation can finish
its single server-assigned job; a source-only test is not proof of GitHub's
assignment limits or queue expiry behavior. Operator reconciliation of an
absent UNKNOWN POST or REJECTED generation is intentionally not automated in
step 1; preserve evidence, settle remote outcomes and arrange a reviewed
terminal receipt without reusing its number.

For `STOP_UNCONFIRMED`, keep the driver stopped and preserve the generation
record and its event history. The operator must read the exact runner name/id
back from GitHub, and inspect the original guest boot identity, generation's
root exit receipt, systemd unit/job/PIDs and cgroup, plus Worker absence.
Missing evidence or a different boot does not establish that the original
stop completed; retain the latch until the original outcome is settled.
Do not repeat DELETE or stop to obtain a successful response. Once evidence
settles the outcome, arrange an owner-reviewed reconciliation/terminal receipt
and, if required, a separately authorized reset with clean-boot evidence before
any next generation. Step 1 supplies no automatic reconciliation or latch-clear
command; do not edit the phase to `EXITED`, erase the record or reuse its number
to bypass this procedure.

## Rollout, rollback and unverified items

1. **This change:** source and fake API/pct tests only; independent non-author
   reviews and the repository merge gate precede any deployment decision.
2. **Separately approved throwaway:** a scratch private test repository, an
   App restricted to it, and a separately approved guest. Build a baseline
   without registration files, persistent runner boot enablement or W11
   admission units. Keep witness/egress. Run at least 20 cycles and queue three
   jobs at once: distinct generations, fresh workspaces, no boundary
   cancellations. Include heavy load with witness gaps, kill Listener, drop
   API replies, crash/rollback before connection, revoke credentials, DELETE
   races, restart the host process, and check orphan removal. Inspect snapshot
   filenames and host/guest journals and diagnostic files for synthetic secrets.
3. **Separately approved production cutover:** no PR in flight; stop the old
   timer/runner, prepare and verify the registration-free newest baseline,
   configure the scoped production App, then test one manual CI and one PR.
   Keep the old persistent registration offline and its old snapshots for a
   soak week. No automatic host service/timer is supplied by this step.
4. **Rollback:** stop the JIT driver, reconcile/delete the current JIT
   registration by the DELETE-first rule, confirm no Worker, then restore the
   owner-recorded pre-JIT host configuration/script and retained persistent
   baseline and re-enable the old timer. Do not restore a dirty JIT snapshot.
   If the old GitHub registration was removed, rollback requires a separately
   authorized fresh persistent registration. Revoke/uninstall the new App if
   abandoning JIT; retain audit records and backups.

**UNVERIFIED:** exact `run --jitconfig` argument/environment/file interface;
whether JIT writes registration files or diagnostics; repository default
runner group and label behavior (both are explicit inputs, not assumed
defaults); runner groups on personal accounts; self-update behavior and
per-cycle downloads; DELETE-vs-assignment semantics and assignment after the
final absence sample but before `systemctl stop`; offline ephemeral
auto-cleanup time; installation-token down-scoping behavior; baseline tool
caches; per-job overhead and loss-of-contact timing; actual tmpfs/unit/PVE
compatibility and durable power-loss recovery. The supplied evaluation also
left the source of the hosted aggregator's `--job` rerun rule unverified;
this change does not alter that policy. No live result, independent approval,
production readiness or A01/C-01 closure is claimed here.

Offline tests (no socket or real credential required):

```sh
python3 -m unittest discover -s tests/ci -p test_runner_jit.py -v
```

These tests are discovered by the existing `tests/ci` job; no workflow change
is needed. Run the full merge gate and `bash scripts/test-check-scripts.sh`
as well. Synthetic secrets stay inside fake transports and temporary fixtures.
