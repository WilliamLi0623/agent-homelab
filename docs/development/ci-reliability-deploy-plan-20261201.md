# CI reliability deployment and acceptance plan, 2026-12-01

**Not executed.** The delivered commit is source only. The orchestrator imports
it as a signed commit, obtains both required exact-SHA reviews and runs the
non-sandbox merge gates before publication. The owner confirms each live mutation
for its exact target. This plan supplies the reviewable actions; it grants no
permission. Preserve A01/C-01, UNKNOWN, Controller and Session gates.

**Toolchain change 2026-12-13:** the preserved self-hosted workflow now pins
Go 1.27.5; read every Go 1.24.11 below (step 6 and the acceptance checks) as
1.27.5 if this plan is ever executed.

Use one runtime operator. Supply audited deployment values in private shell
variables, never in source: `SOURCE`, `RECEIPTS`, `RUNNER_VMID`, `RUNNER_SERVICE`,
`RUNNER_DIR`, `RUNNER_UID`, `OLD_BASELINE`, `NEW_BASELINE`, `RUNNER_TOOL_CACHE`,
`GO_ARCHIVE` and its independently verified `GO_CHECKSUM_FILE`. `$SOURCE` is an
export of the reviewed SHA, not a moving checkout. Require a new unused baseline
name. Do not overwrite or delete the old snapshot, volume, credentials, records
or backup. The existing [coherent-stack runbook](../runbooks/runner-main-stack-deploy.md)
and [bootstrap protocol](../runbooks/runner-reset-egress.md#explicit-first-release-from-the-clean-baseline)
remain prerequisites; reconcile any differences in installed units before acting.

Every mutation below has a durable intent receipt **before** its one submission.
For example, on the operator's protected receipt filesystem:

```sh
printf '%s\n' "$REVIEWED_SHA step=$STEP target=$TARGET" > "$RECEIPTS/$STEP.intent"
sync -f "$RECEIPTS/$STEP.intent"
sync -f "$RECEIPTS"
```

Use an unused receipt filename for each action and verify it first. Record the
command's exit and authoritative read-back separately. No loop retries mutations.
A timeout/lost reply is UNKNOWN: leave admission closed, read the original
platform/systemd task to its terminal state, and stop this sequence. The abort
column means stop progressing, not automatically undo or resubmit anything.
The read-only transport cleanup in the new probe never authorizes killing a
Worker or service.

## Ordered installation

1. **Read-only inventory and freeze.** Record exact host/guest file hashes,
   unit definitions and properties, the private reset/admission/identity configs,
   guest identity and current/snapshot PVE configs. Commands include
   `pct config "$RUNNER_VMID"`,
   `pct config "$RUNNER_VMID" --snapshot "$OLD_BASELINE"`,
   `pct status "$RUNNER_VMID"`, `pct listsnapshot "$RUNNER_VMID"`,
   `systemctl cat homelab-runner-reset.service homelab-runner-reset.timer`, and
   guest `systemctl cat "$RUNNER_SERVICE" homelab-runner-witness.service`.
   Read pending/veto/STUCK and original task records privately. Confirm the
   target is the designated unprivileged runner, no added mounts, protected
   VMIDs excluded, rootfs/storage identity unchanged, cgroup v2 available,
   `run --once`, Restart=no and SendSIGKILL=no. Abort on drift, running reset,
   unexpected Worker or any unresolved operation. Never infer installed #180
   from the repository; the board previously reported an older host file.

2. **Quiesce host automation.** Intent `disable-reset-timer`; submit once
   `systemctl disable --now homelab-runner-reset.timer`. Read
   `systemctl is-enabled homelab-runner-reset.timer` and
   `systemctl show homelab-runner-reset.timer homelab-runner-reset.service -p ActiveState -p Job -p Result`.
   A timer stop does not stop an in-flight service. Wait/read its original task;
   abort while pending. Do not delete or replace the reset lock inode.

Before step 3, the owner pauses workflow submissions and verifies the guest
   is a clean post-reset generation with no subsequently admitted job. If it
   contains job residue, obtain a separately authorized clean restore/cleanup
   and verify it first; zeroing the witness does not clean the disk.

3. **Close guest admission, preserving the original intent.** If the guest is
   already conclusively held, do not submit another hold. Otherwise, after the
   current authorized job drains, intent `hold-runner`; submit once
   `pct exec "$RUNNER_VMID" -- /usr/bin/python3 -I -S /usr/local/lib/homelab-runner/admission.py --hold`.
   Read guest `admission.py --status`, the exact service's state/job/PIDs/result,
   its canonical cgroup.events and `worker_identity.py --probe "$RUNNER_DIR" "$RUNNER_UID"`.
   Require held/held-unreconciled for the current session and probe exit 10.
   Resolve failed unit result explicitly before baseline release. UNKNOWN is an
   abort, not a reason to issue a second stop. Preserve all prior vetoes.

4. **Stop the observer only after the runner is stopped and empty.** Intent
   `stop-witness`; submit once
   `pct exec "$RUNNER_VMID" -- systemctl stop homelab-runner-witness.service`.
   Read its terminal unit state and journal; retain generation, counter, gap,
   progress and observer marker records before any baseline preparation.
   Abort on a continuing job or an unclean observer exit that is unexplained.

5. **Install one coherent reviewed stack while held.** Before replacement,
   preserve hash-verified copies of every affected host/guest file outside the
   guest's rollback disk, including scripts, configurations, units and drop-ins.
   Record original absent paths, ownership/modes/ACLs and unit enablement. Missing
   or mismatched backups block installation and the nondeleting recovery path.
   Stage files and SHA-256
   manifest outside the guest's rollback disk and verify them against the
   reviewed export. The host bundle is `common.sh`, `host-admission.sh`,
   `runner-reset.sh`; the guest bundle is `common.sh`, `worker_identity.py`,
   `job-witness.sh`, `admission.py` plus the reviewed admission/witness/egress
   units and runner drop-ins from the coherent-stack runbook. Do not select
   only one of the new host files: `admission_closed_now` binds them together.
   For each file, intent `install-<role>-<basename>`; submit exactly one
   `install -o root -g root -m 0755 "$STAGED_FILE" "$DESTINATION"` for scripts
   (0644 for unit/drop-in files). Staging/copying to the guest likewise gets
   its own intent and checksum read-back before installation. Destinations are
   the existing `/usr/local/lib/homelab-runner/` and systemd unit locations,
   with protected ancestry. Read back `sha256sum`, owner/mode and `bash -n`
   for changed shell files. Abort at the first mismatch; leave the stopped
   guest held for operator repair. No automatic rollback to a mixed bundle.
   Intent `reload-guest-units`; run `systemctl daemon-reload` once in the guest;
   read effective unit properties and dependencies. Install/reload host units
   only if their verified installed hashes differ from the reviewed bundle,
   with separate intent/read-back. No timer starts here.

6. **Prepare the pinned toolcache offline.** Before this step, the orchestrator
   obtains the Linux amd64 Go 1.24.11 archive and authenticates its checksum
   through the official release channel. Neither a digest nor a download is
   invented by this patch. Verify `sha256sum -c "$GO_CHECKSUM_FILE"` against
   the exact staged archive. Determine the *runner service's* actual
   RUNNER_TOOL_CACHE; do not use an operator's unrelated shell cache.
   Under an intent for each creation/extraction, create an unused staging
   directory, extract the verified archive with `--strip-components=1` there,
   verify `bin/go version` is exactly `go version go1.24.11 linux/amd64`, then
   install that tree at `$RUNNER_TOOL_CACHE/go/1.24.11/x64` and create
   `$RUNNER_TOOL_CACHE/go/1.24.11/x64.complete` only after complete verification.
   Use a recorded manifest for the whole installed tree, readable by the
   runner account and outside its workspace. If the entry already exists,
   verify it; do not overwrite a mismatched cache. Run the workflow's exact
   cache-preflight script as the runner account with GOTOOLCHAIN=local.
   Missing marker, wrong version or different service environment aborts.
   This is the required cache; optional prewarming of pinned gitleaks v8.30.1,
   the repository module cache, PyYAML==6.0.3 and package-lock npm dependencies
   must use a clean reviewed source export, synthetic artifacts and no job or
   account credentials. Record commands/manifests separately. Do not snapshot
   arbitrary prior CI work, action tokens, registry credentials or job caches.

7. **Baseline-transition gate, then bind configuration.** The shipped bootstrap
   is first-installation-only: retained baseline/bootstrap-used/completed/release
   receipts or vetoes prevent reuse, even after changing SNAPSHOT. On an existing
   installation, STOP HERE for the owner's separately reviewed transition record
   enumerating every settled old receipt and its preservation/retirement action.
   This record must authorize a distinct clean installation, not renew an old
   release or erase an unexplained latch. There is no generic auto-clear command
   in this plan. Missing live inventory prevents specifying those exact record
   names here; this is an explicit rollout dependency. The remaining steps apply
   only after that approved transition has established eligible installation
   state. Preserve the original lock inode and all old evidence.

   **Bind the clean baseline configuration.** Prepare reviewed root:root 0600
   guest `admission.conf` with its original exact GUEST_SERVICE and the new
   SNAPSHOT name; keep identity.conf's audited RUNNER_DIR/RUNNER_UID unchanged.
   Intent `install-guest-baseline-config`; install that prepared file once,
   read its exact key set/values privately and hash it. Host reset.conf must
   preserve all audited identity/storage settings and IDLE_SECONDS/dirty-busy
   limits; change only SNAPSHOT after the snapshot exists. Do not add a retry
   setting: the re-observation bound is fixed in source. Abort on any identity
   change or need to bypass an existing veto. Baseline config changes are not
   a mechanism for erasing an unresolved session.

8. **Create the new baseline through the existing explicit bootstrap.** With
   runner and witness inactive and no Worker, intent `prepare-clean-baseline`;
   submit once in the guest:
   `job-witness.sh --set-clean-baseline "$NEW_BASELINE" "$RUNNER_SERVICE" --confirm-runner-stopped`.
   Read protected zero jobs-seen/generation and clean-baseline; verify absence
   of gap/observer marker as the preparation contract specifies. This destructive
   replacement of observer history needs the owner's exact confirmation and
   preserved receipts. Verify the runner is disabled. For each of witness, egress, admission gate
   and admission monitor timer, confirm its boot enablement. If a required unit
   is disabled, log its own intent, enable it once, and read `is-enabled`.
   Start witness once under intent and read fresh zero/READY; start the admission
   gate once under intent and read `--bootstrap-status` for the new baseline,
   held/unused with no Worker. Any retained unknown state aborts. Start the
   monitor timer once under intent and read its result, with runner still held.
   These are the existing B2.11–B2.14 checks, never runner startup.
   Then intent `shutdown-for-snapshot`; submit once
   `pct shutdown "$RUNNER_VMID" --timeout 60 --forceStop 0`, read the original
   PVE task success and stopped state. Intent `create-baseline`; submit once
   `pct snapshot "$RUNNER_VMID" "$NEW_BASELINE"`; read original task success,
   snapshot listing/config/rootfs, newest ZFS snapshot order and the toolcache/stack manifest. Snapshot
   failure or unknown outcome aborts without a retry or deletion.

9. **Install host baseline binding.** Intent `install-host-baseline-config`;
   install the prepared 0600 reset.conf once. Read it back against the intended
   exact identity/new snapshot. Confirm the step 7 transition has left no
   conflicting host evidence; do not move receipts aside to make this check pass.

10. **Boot, record and release once.** Intent `boot-new-baseline`; submit once
    `pct start "$RUNNER_VMID"`; read original task success and running state.
    Require witness active/fresh zero for NEW_BASELINE, admission held/unused,
    runner disabled/inactive/reconciled and empty, correct egress, no-sudo,
    service account, cgroup and complete toolcache/stack hashes. Perform the
    three separate clean HELD observations from B2.18; any intent or refusal
    blocks rollout. Intent `record-baseline`; submit once
    `runner-reset.sh --record-baseline --confirm-baseline "$NEW_BASELINE"`.
    This command requires the guest **running**, not stopped. Read its immutable
    baseline receipt, current session/generation and config/snapshot hashes.
    Without restarting the guest, gate or witness, intent `bootstrap-release`;
    submit once
    `runner-reset.sh --bootstrap-release --confirm-baseline "$NEW_BASELINE"`.
    Read its completion/release receipt and guest session/generation, then the
    managed unit result. Guest active is not proof of GitHub online; separately
    read runner registration/assignment. Any unknown release/start aborts;
    do not issue a duplicate token, bootstrap or start.

11. **Enable observation, then publish the workflow.** Run `runner-reset.sh
    --status` and `--dry-run`, retaining exit/output and proving neither
    mutates the guest. Intent `enable-reset-timer`; submit once
    `systemctl enable --now homelab-runner-reset.timer`; read enabled/active,
    next activation and host journal. Only after this baseline is verified,
    publish the reviewed workflow/policy/test change through the owner's merge
    process. Otherwise its cache prerequisite intentionally fails. Keep the
    `CI required result` required context and all trust/runner restrictions.
    Do not restore the former per-ref cancelling group or enable hosted runners.

## Acceptance and abort criteria

Record the exact imported SHA, installed file hashes, baseline and configuration
hashes for every run. Exercise manual full dispatch, a trusted PR with divergent
base, a main merge push, and overlapping PR/main submissions. Record light/full
scope, all step outcomes, start/end, queue-ready and acquisition timestamps,
runner registration and run/attempt IDs. Test untrusted guard behavior with
offline fixtures; do not authorize untrusted code on the runner as a live test.

Require at least **20 consecutive first-attempt runs** with zero infrastructure
cancellations, and **seven days** with zero new idle latches. Include full suites
in at least ten runs and both overlapping and idle periods. No rerun is counted
as an original success. Separate product failures, explicit operator cancellations,
pre-acquisition cancellation, active witness cuts and service/transport latches.
If classification lacks evidence, label it unknown and retain the acceptance gap.
Measure p50/p95 initial wait, execution, total run time, job-end-to-next-ready,
stop-to-active, probe re-observation count/elapsed and witness scan/gap latency.
Compare against the evidence's ~33-minute work and 53m29s/74m47s total examples;
no predicted saving is an acceptance receipt. Zero failures in 20 runs is not a
proof of zero risk (one-sided 95% binomial upper bound about 14%).

Verify the first and subsequent reset preserve pinned Go cache and source hashes,
while workspace/job residue disappears. Confirm setup-go reports a local
1.24.11 cache hit without toolchain download. Test unknown/malformed, wrong
session, populated cgroup and timeout cases in isolated synthetic rehearsal,
not by sabotaging an active job. The existing manual reset-acceptance workflow
still tests its original scope; it alone does not prove all these new criteria.

Any unexplained new latch, witness cut, second Worker, cache miss, wrong SHA or
unknown mutation stops acceptance and leaves admission held. Capture the traces
listed in the analysis. Timer-disable and any restorative action get their own
owner confirmation, durable intent and authoritative read-back. Recovery may
select the retained old snapshot and matched old host/guest bundle only after
all unknown operations are settled **and only while that snapshot is newest**.
After step 8 creates NEW_BASELINE, this ZFS rootfs refuses rollback to the older
snapshot. Returning directly to it would require deleting the newer snapshot(s),
which requires the owner's immediate explicit confirmation of each exact deletion;
this plan grants none and does not propose deletion or forced rollback.

The fix-forward path is the coherent-stack runbook's
[nondeleting recovery procedure](../runbooks/runner-main-stack-deploy.md#nondeleting-recovery-of-the-pre-b-stack-onto-a-new-baseline):
preserve the failed rollout's evidence and every snapshot, keep admission closed,
settle original operations, restore the matched host/guest files and metadata from
verified external backups, then capture a distinct **new newest recovery baseline**
and bind configuration to it. Prepare the reviewed recovery record for this
installation before acting; that historical procedure's pre-B service layout is
not permission to remove this installation's admission controls. The baseline
transition gate in step 7 still applies. Each live restoration/capture/release
requires its own intent, single submission and authoritative read-back. Restoring
old code restores its limitations and also requires reverting the new workflow
cache prerequisite if incompatible.
Never delete snapshots, rewrite history, replay UNKNOWN, weaken witness timing,
or automatically clear an old veto to complete this rollout.

## RELBIND addendum, 2026-12-02 — not executed

Include the reviewed `admission.py`, `host-admission.sh` and `runner-reset.sh`
as one coherent bundle in steps 5–10. The guest now persists RELEASING before
marker publication and RELEASED only afterwards, retains revocation reasons,
and records start permission before the privileged precheck succeeds. The host
uses a bound read-only unused-revocation proof and retains a veto directing the
next full reset. Neither half of this protocol should be installed alone.
The existing units/drop-in remain required, including the privileged `--check`,
monitor timer and failure hold. Old records cannot prove an unused start;
upgrading files does not grant them automatic settlement authority.

The guest file is part of the baseline snapshot. Verify its exact hash in the
new newest baseline and again after the first rollback; copying it only to the
running guest loses the fix at the next reset. Keep all old snapshots and
receipts. Step 7's separately reviewed baseline-transition gate still applies;
this addendum does not authorize a snapshot change or renewed bootstrap.

Before live acceptance, rehearse in the synthetic guest: monitor contention
between consumed record and marker, interruption before final commit, legitimate
hold/expiration between successful delivery and read-back, and clean next-cycle
reset with distinct session/token. Require zero runner starts for the settled
revocation, no duplicate release, retained veto before pending removal, and a
new full cycle on the next invocation. Dirty/gapped/stale or changed-generation
witness, started unit, wrong binding, UNKNOWN stop/delivery/start and old pending
must stay latched. Positive clean release must still start exactly once.
Retain correlated monitor/failure/reset journals and exact record/file hashes
through the 20-run/seven-day acceptance period. A sandbox test pass is not live
acceptance or evidence that either historical incident's precise predicate is
known. Use the runbook's RELBIND recovery procedure for old latches; never replay
the original release or clear a veto to force rollout.
