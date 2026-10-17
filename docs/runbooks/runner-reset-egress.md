# Runner snapshot reset and guest egress

This is a repository-only implementation of the owner's 2026-10-17 decisions.
The PVE host rolls back one configured unprivileged LXC; root-owned nftables
inside that guest restricts OUTPUT. No new credential is required. No live
installation, storage move, snapshot, connectivity check, GitHub run or reset
was performed by this change. **A01/C-01 remains OPEN.** Independent review of
the exact delivered commit and owner authorization precede installation.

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

Before any step, read `pct config "$RUNNER_VMID"` and `pct status
"$RUNNER_VMID"`; confirm hostname, `unprivileged: 1`, rootfs, and absence of
extra mounts or container sockets. Retain an owner-controlled configuration
record and old volume identity. Confirm `pct config --snapshot`, rollback,
move-volume options and shutdown semantics on the installed PVE version.
This source has not been tested against that installation. The guest needs
Bash, systemd, nftables at `/usr/sbin/nft`, Python 3, coreutils/findutils and
procps (`pgrep`). The host needs Bash, pct, flock, timeout, logger and sync.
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
   unit, system directories, nft files, configuration, or snapshot marker.
   Root-owned nftables is ineffective if the job can regain root.

3. **Clean workspace and caches while the runner is stopped.** Inventory and
   obtain exact approval for workspace, tool/dependency caches, shell history,
   leftover processes and per-job logs. Preserve required evidence separately.
   Delete only the approved paths; do not remove the runner installation or
   read/copy its registration credentials. Check with a directory listing and
   process inventory that no job data or `Worker_*.log` remains. This includes
   caches outside the workspace; snapshot reset will otherwise preserve them.
   Create the marker after cleanup (guest root):

   ```sh
   pct exec "$RUNNER_VMID" -- install -d -o root -g root -m 0755 /var/lib/homelab-runner
   pct exec "$RUNNER_VMID" -- touch /var/lib/homelab-runner/snapshot-marker
   pct exec "$RUNNER_VMID" -- chown root:root /var/lib/homelab-runner/snapshot-marker
   pct exec "$RUNNER_VMID" -- chmod 0644 /var/lib/homelab-runner/snapshot-marker
   pct exec "$RUNNER_VMID" -- find "$RUNNER_DIR/_diag" -maxdepth 1 -type f -name 'Worker_*.log' -print
   # Required result: no Worker logs. Inspect marker ownership and parent mode too.
   ```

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

5. **Create the initial clean snapshot.** Read back the root-owned marker and
   empty Worker log directory again. With the service enabled for boot but
   currently stopped, shut down the container and read back stopped. Record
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
   `nft -c -f`, installs root:root files, and adds `Requires`/`After` to the
   runner. The egress unit runs **before network-pre.target**, rather than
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
   and timeout exit 124 is incomplete evidence. The root operator must correlate
   private/metadata failures with nft drop counters; a refused connection alone
   does not prove the firewall caused it. Also test unlisted public TCP ports,
   non-resolver DNS, IPv6 ULA/link-local, required link-local neighbor discovery
   and continuing admin input access. Verify the runner cannot change nftables.
   No pre-existing private connections should survive initial activation:
   the established/related rule deliberately preserves existing connections.

   **Do not point the reset timer at the pre-egress snapshot.** With admission
   still paused, repeat cleanup/empty-log and marker checks, shut down once,
   and create the distinct `$FILTERED_SNAPSHOT`. Read its config and task
   result back. This snapshot must contain the installed filter, vars and
   enabled unit, the runner drop-in, no sudo, empty job data and the marker.
   Start, verify boot-time firewall and enabled runner service, and run the
   non-root probes again. Keep both snapshots and the old volume. This extra
   snapshot is necessary because rollback would erase a later installation.

7. **Observe resets, then enable live resets.** Install the reviewed reset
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
   IDLE_SECONDS=30
   LOCKFILE=/var/lib/homelab-runner-reset/reset.lock
   EXPECT_HOSTNAME=<expected-hostname>
   ```

   This is strict `key=value` data, **not shell syntax**: no quoting, expansion
   or spaces around `=`. EXPECT_HOSTNAME can be omitted; use it in production.
   The VMID is required, with no deployment default. Snapshot names are
   letters followed by letters/digits/underscore/hyphen, at most 40 characters;
   `current` is refused. RUNNER_DIR must be an absolute path of letters,
   digits, slash, underscore and hyphen, with no trailing slash. IDLE_SECONDS
   is 1..3600. LOCKFILE must be directly in the protected host state directory.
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
   Status/dry-run perform read-only guest probes, and may create the host
   lock file, but never stop a service/guest or roll back. Default invocation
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
   immediately before mutation. It stops the runner gracefully, confirms it
   inactive and Worker absent, requests shutdown with a 60-second timeout,
   and uses force-stop only after a non-success lasting at least 60 seconds
   plus a positive running-state read-back. An early shutdown error never
   permits force-stop. It rolls back once, starts once, then waits for the
   guest service active. Service active does **not** prove GitHub online.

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
Back-to-back jobs can start before the timer/idle window; jobs can remove or
backdate their writable Worker logs, and short processes can fall between
samples. Dirty detection requires a newer `Worker_*.log` and a trusted marker;
missing directories, marker failures and probe errors refuse action, but
absence of logs is not proof against hostile job code. Snapshot restoration
does not undo network effects or prove registration credentials were never
exposed. Egress permits public HTTPS/HTTP, including possible public relays;
it is not a domain allowlist or exfiltration barrier. Public-address services
on a local network require additional operator policy. Input is unchanged;
DHCP, NTP and other new outbound protocols are denied. Supply compatible
static addressing/time configuration and verify boot networking, including
IPv6 ND, before live acceptance. Strict per-job isolation remains unproven.

The root-owned host file `/var/lib/homelab-runner-reset/pending` is synced
before every live step and retained on failure. A failed or interrupted run
leaves future timer invocations blocked. Disable the timer, preserve the
pending file and journal, inspect PVE task completion, snapshot identity,
guest status and service/Worker state. Obtain a specific recovery decision;
do not replay an unknown rollback/start/stop. Once the outcome is established
and any needed owner-approved recovery is read back, archive the exact
pending record outside that path. Only then can observation resume. Do not
manually delete the lock file while a process might still hold its inode.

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
shell syntax checks, safety-contract mutations, independently checked network
constants and fake-PVE behavior. Existing CI already discovers this file;
no workflow change is needed. The source nft template uses named standard
network constants rendered to ordinary CIDRs because the publication guard
forbids literal private addresses, even in policy source. The rendered rules
are self-contained and inspectable with `install-egress.sh --print`.

Fake commands do not validate installed PVE/nft versions, kernel capabilities,
real systemd ordering, privileges, packet filtering, snapshot consistency or
GitHub acceptance. `nft -c -f` must be executed successfully on the intended
guest before applying. The delivery handoff records sandbox commands and
limitations. No source test or dry-run closes A01/C-01.
