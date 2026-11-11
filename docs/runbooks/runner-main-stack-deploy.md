# Deploy the coherent main runner stack (option B)

Plan only, 2026-11-11; source reference `main` at `7eb5b90`. Nothing here has
run live. The owner's RUNNERB decision selects option B; it supersedes the
undecided delivery choice in `docs/CURRENT_STATE.md:262-267`, not the live gates.
The orchestrator executes each separately confirmed step after independent review.
**The mixed stack is incompatible; B2 is blocked until the new B1 passes.** The
commands below make the eventual full installation reviewable, not authorized.

## Compatibility and evidence

The supplied `RUNNERB-INVENTORY.md` is a historical hash-match report, not a
fresh probe: host resetter `1a47fe4`, guest witness `1faf05a`, identity helper
`3e8cd8c`, baseline `runner-filtered-14`, idle/busy limits 150/150, no admission
bundle. Common files and the witness/reset units match main. Egress hashes were
not matched. Runner 2.338.2 has plain `bin`/`externals`. The supplied
`RUNNERB2-INPUT.md` resolves the historical caller: its installed-resetter
excerpt at `1a47fe4`, lines 188-194, calls `worker_identity.py --probe "$1"`
with **one argument**, accepts only exit 10 as absence and maps exit 2 to
`Worker probe unknown`. Other source citations refer to the `7eb5b90` tree.

| Guest / host combination | Assessment and source boundary |
| --- | --- |
| Installed witness/helper + installed `1a47fe4` resetter | Reported working legacy protocol; gaps mark DIRTY, scan failure/death still stops the bound runner. No new compatibility proof. |
| Main witness + main helper, common.sh and witness unit unchanged, no admission; installed resetter | **Resolved: incompatible.** The helper requires `--probe RUNNER_DIR RUNNER_UID` (`deploy/runner/worker_identity.py:341-355`); the supplied one-argument caller exits 2, yielding `Worker probe unknown`. B1 cannot install the main witness under the unchanged host. |
| Main witness/helper, old one-line identity config | **Incompatible even without admission:** exact two-line `RUNNER_DIR` then non-root `RUNNER_UID` config is mandatory (`worker_identity.py:79-100`). Config/layout changes invalidate an already pinned observer (`:116-132`); change only while stopped. |
| Main resetter with old host config or without host-admission.sh | **Incompatible:** UID required before transport; helper sourced unconditionally (`deploy/runner/runner-reset.sh:18-35,99-102`). Adding admission guest files alone does not repair this. |
| Main resetter/host-admission with legacy guest or without admission bundle | **Incompatible:** host calls fixed admission operations, matching session/receipts and UID-aware Worker probe (`deploy/runner/host-admission.sh:33-77,180-215`; `runner-reset.sh:196-208`). |
| Full main host + full main guest, matching configs and fresh disabled/HELD baseline | Source-compatible intended B2. Requires capture, explicit baseline receipt and one-use bootstrap; old enabled image is incompatible (`host-admission.sh:109-177`; `deploy/runner/admission.py:365-383`). Live acceptance remains open. |

The witness can run independently and still returns numbers, `baseline-mismatch`
or `observation-gap` through `--read-counter` (`deploy/runner/job-witness.sh:237-274`).
A gap writes durable DIRTY state and continues (`:157-163,321-342`); with admission
enabled, its monitor converts that uncertainty to closure
(`deploy/runner/admission.py:261-284,324-341`). This does **not** establish whole-stack
compatibility. Do not mix the main witness with the old helper: its exception
contract includes `IdentityChanged` (`job-witness.sh:124-126,318-320`).

Yes, main needs the W11 runner UID configuration, derived from the protected
managed unit's fixed `User=`, not directory ownership or a host UID. Missing UID
is covered by `tests/ci/test_runner_identity_fix.py:140-154,191-223`; the unused
October snapshot is recorded at `docs/CURRENT_STATE.md:688-700`.

The W11 rollback followed gap-triggered cancellations (`docs/CURRENT_STATE.md:638-661`).
Main's liveness writes omit fsync, authority writes retain it (`job-witness.sh:83-101`);
the scan prefilter is cheaper (`worker_identity.py:239-254`), empty/benign teardown
retries remain bounded (`:179-227,259-287`), and scans pause 0.2 s (`job-witness.sh:342`).
These include #130/`aabf899`, `f85b952`, `f8f7ef8`; none proves that real CI gaps
disappear. Eight reported Go steps all had gap bursts (`docs/CURRENT_STATE.md:220-238`).
The separate proposed Go `-p 4` change is pending, not part of this deployment.

## Operator convention and UNKNOWN

All commands are on the host as root; guest commands use `pct exec`. Replace
placeholders privately. Do not paste units/configs/journals containing deployment
values into public evidence. Never read runner registration/credential files.
Use an existing protected evidence directory outside guest rollback custody:

```sh
VMID='<runner-guest>'; SVC='<runner-service>.service'; RD='/<runner-install>'
NEW='<new-baseline>'; SRC='/<reviewed-source>'; STAGE='/<root-owned-stage>'
E='/<root-owned-evidence>'; GS='/<guest-root-owned-stage>'
LIB=/usr/local/lib/homelab-runner; CFG=/etc/homelab-runner
HS=/var/lib/homelab-runner-reset
SHA='<full-reviewed-main-commit>'
intent() { printf '%s RUNNERB vmid=%s snapshot=%s step=%s\n' "$(date -u +%FT%TZ)" "$VMID" "$NEW" "$1" >> "$E/intent.log" && sync -f "$E/intent.log" && sync -f "$E"; }
unit_read() { pct exec "$VMID" -- systemctl show "$1" -p ActiveState -p Job -p MainPID -p ControlPID -p ControlGroup -p UnitFileState -p Result; }
```

Before **each mutation row**, obtain exact owner confirmation, run
`intent '<unique-step-id>'`, check its success, submit the row once, then perform
its read-back and append/sync a result line using `intent '<step-id>-confirmed'`.
Do not paste a whole table as a script. File rows repeat one explicitly selected
file at a time. A multi-action helper is one invocation with its own internal
durable intent/read-back sequence, not permission to invoke it twice.

Timeout, disconnect, nonzero submission, interrupted write, missing task result,
or inconsistent read-back means **UNKNOWN**. Stop dependent steps. Read
`pvenode task list --vmid "$VMID"`, then `pvenode task status '<original-UPID>'`
and `pvenode task log '<original-UPID>'`, `pct status "$VMID"`, and the original
systemd `Job`, Result, PIDs and cgroup. A stopped unit requires empty Job, zero
MainPID/ControlPID and empty hierarchical cgroup (`admission.py:114-154`).
File UNKNOWN settles by source/destination hashes, types and modes; snapshot
UNKNOWN by original terminal task plus snapshot/config/storage read-back, never
by running snapshot again. Missing evidence stays UNKNOWN. No force stop, retry,
latch/receipt deletion or bootstrap replay. See `host-admission.sh:218-232` for
read-back-only stop reconciliation; other pending steps need their own evidence.
For unit read-backs use `unit_read "$SVC"`; if ControlGroup is nonempty, read
`pct exec "$VMID" -- cat '/sys/fs/cgroup/<verified-unit-cgroup>/cgroup.events'`.
Require canonical cgroup ancestry and `populated 0`, not merely a failed unit.
For staged/installed files use `sha256sum`, `stat -c '%u:%g %a %F %n'`,
`namei -l` and `getfacl -p` (via pct for guest files); symlinks/unsafe ancestry block.

## B0 — freeze inputs and establish a recoverable starting point

B1 observes today's running stack first. Perform B0's pause/stop/backup/staging
only after B1 passes, immediately before B2. Read-only inventory may precede B1.
Before any service change, read the existing reset config privately, exact guest
identity, storage and snapshot order. Require unprivileged/non-template, no extra
mounts, audited rootfs identity, no protected guest ID, and no other operator.
Read `pct config "$VMID"`, `pct config "$VMID" --snapshot runner-filtered-14`,
`pct listsnapshot "$VMID"` and `zfs list -t snapshot -o name,creation -s creation`.
Also confirm enough storage for retained recovery material; delete nothing.

**Recovery gate:** on this ZFS rootfs, `pct rollback` refuses a non-newest snapshot.
Use the October file-level recovery below (`RUNNERB2-INPUT.md`;
`docs/CURRENT_STATE.md:627-637`), not rollback to `runner-filtered-14` after B2's
snapshot. Before replacement, retain copies and SHA-256 of **every existing
host and guest file B2 replaces**, outside guest rollback custody in `$E`.
Use B2's manifest plus all affected unit drop-ins and the managed runner unit;
include scripts, identity/admission/reset/egress configs and rendered rules.
Record original absent paths, owner/group/mode/ACLs and unit enablement too.
Each copied file must match its source hash; missing backups block B2.

| Step | Command / read-only requirement | Read-back / gate |
| --- | --- | --- |
| B0.0 | Read installed script/config hashes privately against the supplied inventory and `RUNNERB2-INPUT.md`. | Freeze the pre-B tuple; drift requires review. The one-argument caller is resolved, not an open investigation. Never run a live reset as a compatibility test. |
| B0.1 | Owner pauses new workflow submissions; read repository run queue and runner busy state through already-authorized GitHub access. | No queued/in-progress/waiting run; no concurrent dispatch/merge. Retain run IDs/status only. Local idle cannot prove the remote queue empty. |
| B0.2 | `systemctl stop homelab-runner-reset.timer` | `systemctl show homelab-runner-reset.timer -p ActiveState`; require inactive. |
| B0.3 | `systemctl disable homelab-runner-reset.timer` | `systemctl is-enabled homelab-runner-reset.timer`; require disabled (normally exit 1). |
| B0.4 | Read `systemctl show homelab-runner-reset.service -p ActiveState -p Job -p Result` and `find "$HS" -mindepth 1 -maxdepth 1 -printf '%f\n'`. | Wait read-only for original reset completion. Require inactive, empty Job and **only reset.lock**. Any pending/STUCK/dirty-busy/receipt is a reconciliation gate, not something to remove for installation. |
| B0.5 | `flock -n "$HS/reset.lock" true` | Exit 0 proves momentary availability; timer stays off, sole operator retained. Do not hold this lock across resetter invocations: they acquire it themselves. |
| B0.6 | `pct exec "$VMID" -- systemctl show "$SVC" -p User -p Group -p DynamicUser -p ActiveState -p Job -p ExecStart -p ExecStop -p KillMode -p SendSIGKILL -p Restart -p UnitFileState` | Inspect privately; fixed non-root account, graceful stop, no automatic kill escalation. Check root-owned ancestry/ACLs of units, scripts and configs. |
| B0.7 | `pct exec "$VMID" -- systemctl stop "$SVC"` | `unit_read "$SVC"` plus cgroup/original job; authenticated Worker absence using the **installed one-argument** helper (only exit 10 means absent). Require empty managed service and no unmanaged Listener. Unknown probe blocks. |
| B0.8a | `install -d -o root -g root -m 0700 "$E/pre-B-host"` | Require previously absent destination; verify protected directory/ancestry. |
| B0.8, per existing host file | `cp -a --parents '<original-host-path>' "$E/pre-B-host"` | Compare SHA-256 and metadata for every host manifest file and drop-in, including any existing host-admission.sh. Preserve the original reset.conf with `SNAPSHOT=runner-filtered-14`, 150/150. |
| B0.9a | `install -d -o root -g root -m 0700 "$E/pre-B-guest"` | Previously absent protected destination on the host, outside guest rollback custody. |
| B0.9, per existing guest file | `pct pull "$VMID" '<original-guest-path>' '<unique-pre-B-guest-copy>'` | Under `$E/pre-B-guest`, compare host-copy SHA-256 with guest source SHA-256; record original path and metadata separately. Cover the entire guest manifest and affected units/drop-ins; record absence instead of fabricating a backup. |

Stage reviewed main files on the host from an immutable checkout: require
`git -C "$SRC" rev-parse HEAD` equals `$SHA` and a clean tree, then record
`git -C "$SRC" ls-tree -r "$SHA" deploy/runner` and
`sha256sum "$SRC"/deploy/runner/*` in protected evidence. Compare installed
common/unit hashes to these; inventory alone is insufficient. Stage only the
manifest below; include no JIT registration files or diagnostic wrappers.
For each staged file, use `install -o root -g root -m '<mode>' '<source>' '<stage-file>'`
as its own confirmed step, then `sha256sum '<stage-file>'` and `stat` read-back.
Create missing stage/backup parent directories separately using
`install -d -o root -g root -m 0700 '<directory>'` (via pct in the guest), then
read their ancestry/mode. Preserve source file modes when comparing artifacts.

B0 ends with owner confirmation of **existing** baseline `runner-filtered-14`,
its disk/config, pre-B host/guest backups and recovery procedure. Take no extra B0
snapshot. If stopping here, restore changed service enablement after read-back and separate confirmation;
no software has changed and no new baseline is claimed.

## B1 — read-only measurement of today's installed stack

**Current outcome: B1 NOT RUN, B2 NOT RELEASED.** Wait until the separate CI
pull request changing the full Go test command to `go test -p 4` (pending review)
is merged and used by the measured runs. Observe the **installed** witness during
the full Go test step over **at least five consecutive full CI runs**. B1 makes
no live mutation: no witness/helper/config installation, host-script patch,
shadow witness, service change or new snapshot; the existing resetter operates
normally. Updating guest identity.conf cannot repair the resolved host ABI.

Read the witness journal through the host using the established read-only
guest-journal custody method, preserving it outside rollback custody **before
each automatic rollback**. A final pull can miss the failing boot. Record run IDs,
workflow SHA, exact Go command/parallelism, step UTC bounds, load/process count,
per-boot installed hashes and journal coverage; count gap warnings and witness
refusals for every full Go test step. Retain scoped errors/attempt durations,
scan intervals, restarts, cancellations and reset/read-back results; no job stdout
or credentials. Missing/truncated/rate-limited evidence blocks a pass. No rerun-only
success counts; workload/version changes restart the five-run series.

- **Zero gap warnings in every full Go test step and no witness refusal:**
  proceed through B0 to B2, subject to its review and owner gates. Main's witness
  is cheaper than the installed one, so this is a favourable signal by
  **inference, not proof** that main will avoid gaps under that workload.
- **Gaps persist:** B2's admission monitor is expected to cancel jobs as in
  October. Stop and return the per-run counts and timing to the owner; **do not
  deploy B2**. A refusal/restart or runner-shutdown cancellation also blocks
  promotion. Preserve evidence; B1 changed no stack files to restore.

Do not relax freshness bounds or hide gaps. The separate 3,000-process
p99 <=100 ms / >=4x benchmark remains required evidence, not a replacement for
real CI (`runner-reset-egress.md:1252-1265`; `tests/ci/test_runner_scan_benchmark.py:53-107`).

## B2 — full main bundle, contingent on a recorded B1 pass

Enter B0's quiet window after B1 passes; recheck hashes/latches, retain B1 evidence
outside the guest, select a distinct `$NEW='<new-baseline>'`. Preserve 150/150 host limits
unless the owner separately selects a change; do not silently restore October's
30/60. B0's complete external backups must be verified. Archive any prior
installation receipts only after reconciliation and a separate owner recovery
decision; never move them aside to renew consumed bootstrap authority.
Begin after the installed resetter's confirmed normal reset following the last
B1 job, with no jobs admitted afterward; retain its task/disk evidence. Inventory
workspace, caches outside it, per-job logs and processes. Residue requires an exact
cleanup and evidence-preservation procedure before capture. Setting a zero counter is
not cleaning a disk; never bless the post-measurement dirty guest as the baseline.

Prepare protected stage files, each with its own hash and root:root mode:

| Location / mode | Exact manifest |
| --- | --- |
| Host `$LIB`, 0755 | `common.sh`, `runner-reset.sh`, `host-admission.sh` |
| Host `/etc/systemd/system`, 0644 | `homelab-runner-reset.service`, `homelab-runner-reset.timer`; retain audited `20-live.conf` separately until release |
| Guest `$LIB`, 0755 | `common.sh`, `job-witness.sh`, `worker_identity.py`, `admission.py`, `render-egress.py`, `verify-egress.py`, `verify-egress.sh` |
| Guest `/etc/systemd/system`, 0644 | `homelab-runner-witness.service`, `homelab-runner-egress.service`, `homelab-runner-admission.service`, `homelab-runner-admission-monitor.service`, `homelab-runner-admission-monitor.timer`, `homelab-runner-admission-failure.service` |
| Guest `$SVC.d`, 0644 | Preserve/hash audited `10-witness.conf`, render `20-egress.conf` as in `deploy/runner/install-egress.sh:60`, render `30-admission.conf` substituting only `/<runner-install>` with `$RD` |
| Config | Host `reset.conf`, guest `identity.conf`, `admission.conf`: 0600; retained `egress-vars.nft` and rendered `egress-applied.nft`: 0644 |

`runner-jit.sh`, `runner_jit.py`, `jit_guest.py` and the JIT template unit are a
separate opt-in registration design (`deploy/runner/runner-jit.sh:2`); do not
install/enable them for this persistent-runner option B.

Resolve `RU` from the guest's audited service user using
`pct exec "$VMID" -- systemctl show "$SVC" -p User --value`, then
`pct exec "$VMID" -- id -u '<service-user>'`; verify DynamicUser=no and RU > 0.
Render the following data-only files privately, substituting literal values,
no quotes or shell expansions; read back hashes, ownership and exact key order:

```text
# host reset.conf (comments optional)
VMID=<runner-guest>
SNAPSHOT=<new-baseline>
GUEST_SERVICE=<runner-service>.service
RUNNER_DIR=/<runner-install>
RUNNER_UID=<guest-runner-uid>
IDLE_SECONDS=150
DIRTY_BUSY_TICKS=150
LOCKFILE=/var/lib/homelab-runner-reset/reset.lock
EXPECT_HOSTNAME=<expected-guest-name>
# guest identity.conf: ONLY these two lines
RUNNER_DIR=/<runner-install>
RUNNER_UID=<guest-runner-uid>
# guest admission.conf: ONLY these two lines
GUEST_SERVICE=<runner-service>.service
SNAPSHOT=<new-baseline>
```

Do not copy all three sections into one file. Host validation is
`runner-reset.sh:12-38`; guest config parsers are `worker_identity.py:87-100`
and `admission.py:98-105`. Audit `/run` volatility and cgroup v2 before continuing.

Each following table row is a separate confirmed mutation, with reads afterward:

| Step | One submission | Required read-back |
| --- | --- | --- |
| B2.1 | `pct exec "$VMID" -- systemctl disable "$SVC"` | `pct exec "$VMID" -- systemctl is-enabled "$SVC"`: disabled; runner already inactive/empty from B0. |
| B2.2 | `pct exec "$VMID" -- systemctl stop homelab-runner-witness.service` | `pct exec "$VMID" -- systemctl show homelab-runner-witness.service -p ActiveState -p Job`; inactive, no job. |
| B2.3, per guest destination | `pct exec "$VMID" -- mv -T '<existing-file>' '<unique-retained-file>'` | Hash retained file against inventory; original absent. Only existing protected regular files; keep retained files outside unit/drop-in search directories. Archive guest state/journal before any baseline reset. |
| B2.4, per guest file | `pct push "$VMID" '<host-stage-file>' '<guest-stage-file>' --user 0 --group 0 --perms '<mode>'` | `pct exec "$VMID" -- sha256sum '<guest-stage-file>'`; compare staged manifest, verify trusted ancestry. |
| B2.5, per guest file | `pct exec "$VMID" -- install -o root -g root -m '<mode>' '<guest-stage-file>' '<destination>'` | `pct exec "$VMID" -- sha256sum '<destination>'`; `stat`/ACL read-back. Follow the manifest, including UID/admission configs and rendered drop-ins. |
| B2.6, per host destination | `mv -T '<existing-file>' '<unique-retained-file>'` | Confirm retained hash and original absence; include live override so effective service remains dry-run during preparation. |
| B2.7, per host file | `install -o root -g root -m '<mode>' '<host-stage-file>' '<destination>'` | Hash/stat read-back, compare reviewed manifest and approved config. |
| B2.8 | `pct exec "$VMID" -- systemctl daemon-reload` | `pct exec "$VMID" -- systemctl cat "$SVC"` and B0.6 properties: non-root User/Group, correct WorkingDirectory, direct Listener `run --once`, Restart=no, SendSIGKILL=no, all three dependencies and privileged fixed precheck (`30-admission.conf:3-16`). |
| B2.9 | `systemctl daemon-reload` | `systemctl show homelab-runner-reset.service -p ExecStart`; dry-run; timer disabled/inactive. |
| B2.10 | `pct exec "$VMID" -- "$LIB/job-witness.sh" --set-clean-baseline "$NEW" "$SVC" --confirm-runner-stopped` | Both services inactive; UID-aware probe below proves no Worker before submission. Afterward read zero jobs/generation and exact clean-baseline, root:root 0700 directory/0600 files (`job-witness.sh:183-196,281-292`). |
| B2.11 | `pct exec "$VMID" -- systemctl start homelab-runner-witness.service` | Active/READY; `pct exec "$VMID" -- "$LIB/job-witness.sh" --read-counter "$NEW"` returns 0; no gap/restart. |
| B2.12 | `pct exec "$VMID" -- systemctl start homelab-runner-admission.service` | `pct exec "$VMID" -- python3 -I -S "$LIB/admission.py" --bootstrap-status "$SVC" "$NEW"`; held, unused, zero/Worker-free. Any retained old admission state requires reconciliation, not overwriting. |
| B2.13, each unit separately | `pct exec "$VMID" -- systemctl enable '<unit>'` | Enable witness, egress, admission boot gate, monitor timer only; read is-enabled for each. Runner remains disabled; failure/monitor services need no enable. |
| B2.14 | `pct exec "$VMID" -- systemctl start homelab-runner-admission-monitor.timer` | Read timer and monitor/failure Result; HELD/runner empty throughout. |

The main-only absence probe, after installation and setting numeric `$RU`, is:
```sh
pct exec "$VMID" -- /bin/bash -p -c 'python3 -I -S /usr/local/lib/homelab-runner/worker_identity.py --probe "$1" "$2"; rc=$?; [ "$rc" = 10 ] || exit 2; printf "absent\n"' _ "$RD" "$RU"
```
Require exit 0 **and** `absent`; transport failure is not absence. Baseline state
read: `pct exec "$VMID" -- cat /var/lib/homelab-runner-witness/jobs-seen /var/lib/homelab-runner-witness/generation /var/lib/homelab-runner-witness/clean-baseline`.

Egress is an explicit part of B2 because installed hashes were unmatched.
Retain resolver/port policy unchanged, render on the host with
`python3 -I -S "$SRC/deploy/runner/render-egress.py" "$SRC/deploy/runner/egress.nft" '<approved-vars-copy>' > "$STAGE/egress-applied.nft"`.
Stage/install through the individual file rows above. Before activation run
`pct exec "$VMID" -- nft -c -f "$CFG/egress-applied.nft"`; require exit 0.
Then separately confirm `pct exec "$VMID" -- systemctl restart homelab-runner-egress.service`;
read active state, `nft list table inet homelab_runner_egress` via pct and runner
dependencies. Avoid bundled `install-egress.sh --apply`: its several mutations
are decomposed here. Verify no-sudo and non-root connectivity controls below.

| Capture / release step | One submission | Required read-back |
| --- | --- | --- |
| B2.15 | `pct shutdown "$VMID" --timeout 60 --forceStop 0` | Original PVE task terminal success, `pct status "$VMID"` stopped. Runner stayed disabled/HELD, zero/no Worker before shutdown; graceful witness stop left no gap/active marker. |
| B2.16 | `pct snapshot "$VMID" "$NEW"` | Original task success; `pct config "$VMID" --snapshot "$NEW"`, `pct listsnapshot "$VMID"`, ZFS order: NEWEST. Owner confirms exact captured baseline before next step. Keep every older snapshot; take no newer diagnostic snapshot. |
| B2.17 | `pct start "$VMID"` | Task success/running; witness ready/zero, runner disabled/inactive/Result=success and empty cgroup, fresh HELD session, no admissible marker, no Worker; egress active. |
| B2.18, three separate observations | `"$LIB/runner-reset.sh" --live` | On this verified clean HELD guest, normal tick must leave it held and emit no reset/release/start intent; monitor also runs. No dirty manufacture; any mutation/refusal blocks acceptance. |
| B2.19 | `"$LIB/runner-reset.sh" --record-baseline --confirm-baseline "$NEW"` | Protected immutable `$HS/baseline` matches target/config hashes/current held session/generation; no release/start. |
| B2.20 | `"$LIB/runner-reset.sh" --bootstrap-release --confirm-baseline "$NEW"` | One bootstrap-used claim, matching completed/release receipts, matching guest RELEASED binding, runner active; no pending/veto. Review private receipts; do not publish release values. |
| B2.21 | `install -o root -g root -m 0644 '<audited-retained-20-live.conf>' /etc/systemd/system/homelab-runner-reset.service.d/20-live.conf` | Hash/stat matches pre-B live override (exact --live command). |
| B2.22 | `systemctl daemon-reload` | Effective ExecStart is reviewed runner-reset.sh --live, no bootstrap mode. |
| B2.23 | `systemctl enable homelab-runner-reset.timer` | Enabled, still inactive. |
| B2.24 | `systemctl start homelab-runner-reset.timer` | Active, next trigger, clean host latches, journal; separately verify intended GitHub runner online before admitting an authorized job. |

This is the `121f8e9` bootstrap contract as retained in source
(`host-admission.sh:144-177,192-215`; `tests/ci/test_runner_bootstrap.py:255-341`).
No guest/gate/witness restart or config change between B2.19 and B2.20.
Timer cannot bootstrap a clean guest. Lost release/start reply retains receipts;
never resend bootstrap or manually start the Listener to recover it.
B2 ends with read-back and owner acceptance of the **already captured** `$NEW`,
not another snapshot of consumed admission/job state. Rollback below applies.

## Acceptance — exact installed hashes, all cells initially NOT RUN

Use `runner-reset-egress.md:317-374` as the seven-cell acceptance contract:

1. Restore/cold-boot the new baseline: disabled, HELD, zero, no Worker/Listener,
   no stale marker authority. Test absent/stale/wrong-generation/symlink/job-writable
   markers, refused startup, failed-empty and enabled unit cases; preserve failure
   evidence before a separately confirmed reset-failed recovery.
2. The three held observations and explicit bootstrap above, then a harmless full
   job: 0 -> 1/job=1, completes without cancellation, Listener exit/confirmed stop,
   reset and new release; no spurious VETO/pending during the first job.
3. Back-to-back second job normally waits for next generation. Record remote
   assignment separately; inject detectable second Worker in a confirmed fault
   window, require >=2/VETO/one stop and cancellation evidence if the race occurs.
4. **October NOT-RUN:** short SIGSTOP/SIGCONT, SIGKILL/watchdog, stale/mismatched
   evidence, delayed monitor/launch failure, restart/runtime loss, including during
   first job. Measure stop latency/UNKNOWN; no reopening/repeated stop; monitor and
   failure path exceed five starts and run at least 60 s in each phase.
5. **October NOT-RUN:** real cadence collisions; 250 ms ordinary lock expiry gives
   exact 75/non-submission receipt, not spurious VETO. Failure hold at 400 ms closes;
   >2 s retains revoke request/exit 1, later healthy monitor stops once. Include
   handler death, runtime loss, new-session acknowledgement and release races.
6. **October NOT-RUN:** lost replies/crashes/lock overlap at stop, boot, validation,
   pending settlement, bootstrap claim, release and start. Original platform
   evidence only; populated failed cgroup/queued job stays UNKNOWN. Unsafe/changed
   receipts, target drift, dirty/gap/dead witness, prior authority and repeat
   bootstrap must refuse, even after reboot or settled pending-clear.
7. **October NOT-RUN:** no-sudo, egress, workspace/cache canary erasure on success,
   failure and cancellation; A4/unmanaged Listener and required-check controls.
   `pct exec "$VMID" -- runuser -u '<service-user>' -- sudo -n true` must be denied.
   Run `verify-egress.sh` as that user with privately supplied EGRESS_TEST variables
   via `pct exec ... -- runuser ... -- env ...`; prove positive target reachability
   and corresponding nft drops, DNS UDP/TCP, public HTTPS, IPv6/ND and admin access.
   Missing/skipped/failed/cancelled required checks must block merging; preserve
   trusted actors/fork restrictions (`docs/ci-runner-hardening.md:203-254`).

Each injection needs its own reviewed exact target/command, intent, read-back
and recovery window before execution; this list is not a batch fault script.
Repeat the B1 five-full-run criterion with admission active, including the heavy
Go step. Archive evidence outside rollback custody continuously. Any unexplained
gap, cancellation, spurious veto or missing evidence blocks acceptance/promotion.

## Nondeleting recovery of the pre-B stack onto a new baseline

Applies after B2 changes or owner abandonment; a B1 failure only stops promotion.
Follow the October precedent (`RUNNERB2-INPUT.md`; `docs/CURRENT_STATE.md:627-637`):
file-level restore from B0's hash-recorded host/guest backups, then a **new newest
baseline**. **No snapshot deletion, no recursive or forced rollback.** Preserve
every snapshot, volume and B file; do not roll back to `runner-filtered-14`.

Pause new runs; stop, then disable the host timer as separate B0 steps with
read-back. Settle every original task and preserve host receipts/config/journal
and guest witness/admission evidence outside rollback custody. Read back an
already submitted stop; never issue another hold. With no stop and main admission
installed, separately confirm
`pct exec "$VMID" -- python3 -I -S "$LIB/admission.py" --hold` and require
stopped/empty read-back and Worker absence. For a partial installation use the
verified installed stop/probe protocol. Busy/unknown is never absence.

Each row/substep is **one mutation with intent, exact confirmation and read-back**.
Repeat file/unit rows separately; runner stopped until R13, queue paused through R15.

| Step | One submission / restoration requirement | Read-back / gate |
| --- | --- | --- |
| R1, per active unit | `pct exec "$VMID" -- systemctl stop '<unit>'` | Stop admission-monitor timer first, then monitor/failure/boot-gate services and witness, as installed; each inactive, empty Job/PIDs/cgroup, original operations settled. |
| R2, per main-only enabled unit | `pct exec "$VMID" -- systemctl disable '<unit>'` | Disabled; use B0's original-absence/enablement record. Do not disable retained pre-B dependencies. |
| R3, per changed/added file | `mv -T '<current-file>' '<unique-retained-B-file>'` (via `pct exec` for guest files) | Retained SHA-256 and original absence; move main-only units, drop-ins, configs and host-admission.sh outside all active search paths. Preserve an external copy before any later reset. |
| R4, per host file | `cp -a '<pre-B-host-copy>' '<original-host-path>'` | B0 SHA-256, ownership/mode/ACLs; restore common/reset scripts, reset.conf, units and live override. |
| R5, per guest file/substep | Stage B0's external copy with B2.4, then restore with B2.5, separately. | Hash each stage and destination against B0; restore original metadata (each needed metadata change separately), witness/helper/common/egress files, configs, units and drop-ins. Originally absent paths stay absent. |
| R6, separately per system | `systemctl daemon-reload` (via `pct exec` for guest) | Effective units match B0; no main-only admission dependency, host ExecStart is the original --live; timer still disabled/inactive. |
| R7, per unit | `pct exec "$VMID" -- systemctl enable "$SVC"`; restore other units' original enablement separately. | Managed runner enabled as before but still stopped/empty; witness and egress enablement matches B0. |
| R8 | `pct exec "$VMID" -- systemctl restart homelab-runner-egress.service` | Restored rules active; read nft table, verify no-sudo/egress controls, original protected layout and B0 hashes. |

Reconcile then archive completed B receipts to unique protected evidence paths,
one move/read-back at a time under exact recovery authorization; retain reset.lock's
inode. Unsettled pending/STUCK is never moved away to enable old code. Inventory
workspace, caches, logs and processes as in B2; residue requires a separately
confirmed cleanup/evidence-preservation procedure before capture. A zero counter
does not clean a disk. Select a distinct `$NEW='<new-recovery-baseline>'`.

| Capture / resume step | One submission | Required read-back |
| --- | --- | --- |
| R9 | `pct exec "$VMID" -- "$LIB/job-witness.sh" --set-clean-baseline "$NEW" "$SVC" --confirm-runner-stopped` | Use the restored witness's verified baseline CLI; runner/witness inactive and old helper proves absence first. Read zero jobs/generation, exact clean baseline and protected modes. |
| R10 | `pct shutdown "$VMID" --timeout 60 --forceStop 0` | Original task terminal success and guest stopped; no force stop. |
| R11 | `pct snapshot "$VMID" "$NEW"` | Original task success, exact disk/config, snapshot list and ZFS order: **NEWEST**. Owner confirms; retain every older snapshot. |
| R12 | `install -o root -g root -m 0600 '<staged-pre-B-reset.conf-with-new-SNAPSHOT>' "$CFG/reset.conf"` | Only `SNAPSHOT=` differs from B0 and equals `$NEW`; old parser/config and 150/150 retained. Hash/stat read-back; other restored manifest files match B0. |
| R13 | `pct start "$VMID"` | Original task success/running; old witness ready, counter 0/no gap, original enabled runner online/idle, no admission dependency; recheck no-sudo/egress. No job admitted yet. |
| R14 | `systemctl enable homelab-runner-reset.timer` | Enabled, inactive; settled host latches and restored live ExecStart. |
| R15 | `systemctl start homelab-runner-reset.timer` | Active/next trigger, journal reads the new baseline without refusal; owner confirms restored pre-B behaviour on `$NEW`. |

No acceptance result from B carries over. Take no newer diagnostic snapshot after
R11; normal resets must target the new newest recovery baseline.

## What remains open

A01/C-01 stay **OPEN**. Passing five runs is bounded availability evidence,
not proof of gap-free operation, power-loss durability or strict per-job isolation.
STUCK/dirty-busy tolerance, A4/provenance, unmanaged Listeners, writable binaries,
storage authenticity, updater transitions and the upstream `--once` assignment
race remain open (`docs/CURRENT_STATE.md:645-661,715-718`). Main drains a matching
authorized job but still vetoes uncertainty; it does not remove that tradeoff.
The historical caller and nondeleting recovery method are resolved by the supplied
input; live source/backup hashes, merged `-p 4`, B1 measurements, all
fault/load/packet/required-check cells and independent review remain gates.
No local tests, dry-run, HTTP success or source merge closes them.
