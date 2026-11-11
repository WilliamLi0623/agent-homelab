# S0-L A33 — named firewall group window (owner-run)

**On hold since 2026-11-10 (board D40, [record](../design/controller-kanban-boundary-owner-decision-20261110.md)).** The owner chose the
Controller as the executor behind Hermes Kanban. This path is frozen and
preserved: nothing here is prepared, requested or run until the owner reopens
it, and every cell keeps its recorded state.

**Candidate source procedure; A33 remains OPEN.** This tool replaces the bash
window. Offline tests do not establish firewall enforcement, PVE compatibility
or recovery on a host. Running it requires the owner's exact confirmation of the
single-node cluster firewall window and independent console recovery access.
It does not test the production worker policy (C02), authorize deployment, or
close any acceptance cell.

## Scope and admission

[`s0l_firewall_window.py`](../../tools/provisioning/s0l_firewall_window.py) uses
Python 3's standard library, in isolated mode. It temporarily enables the
**cluster** firewall option. A local `host.fw` with `enable: 0` expresses only
this node's host exemption; it is not a guest-scoped cluster switch.

Before writing intent, creating evidence or submitting a live change, it
requires successful reads establishing:

- root, a private operator directory, PVE 9.2 and the nf_tables backend for
  `iptables` and `ip6tables` (on Debian this is the `update-alternatives` setting; the
  tool never changes it, and a host pinned to `iptables-legacy` is refused); exactly one node directory, matching `hostname`;
- a canonical decimal VMID of 3–9 digits, excluding 101, 210 and 3000–4999;
  exactly one resource record, an LXC on this node in no pool;
- the exact tag set `{w12-rehearsal}`, no `netN` interface of any index, a
  running guest and a non-loopback tcp/22 listener;
- `vmbrs0r` is a bridge, with a readable empty port directory, no IPv4 or
  non-link-local IPv6 addresses, and no route for `192.0.2.0/24` in any routing table;
- disabled firewall status, no PVEFW or target guest chains in either
  `iptables-save` or `ip6tables-save` (with the nf_tables backend and no iptables-nft
  table, empty output means no chains; any other output must parse, and once the
  firewall is enabled the expected chains must be present), a readable empty firewall directory,
  and no local `host.fw`, including dangling symlinks;
- no stale active recovery marker or existing evidence directory; rollback
  timer/service and guest listener unit explicitly absent; writable intent
  location. Inactive loaded units are conservatively refused too.

The bridge's original administrative state, IPv6 link-local addresses and
firewall daemon's running or stopped state are recorded. The bridge is identified
only by its interface index. Its hardware address is retained in the private
plan as an observation, never compared for identity or cleanup: Linux can change
it when ports attach or detach. A changed interface index is still refused as
`bridge_identity`; after effects have started, unverified recovery stays UNKNOWN.
Existing link-local
addresses are preserved, including their prefixes; missing baseline addresses
prevent verified cleanup. Only addresses added during this window are removed.
Thus an initially address-free bridge must end address-free; a bridge admitted
with link-local addresses must end with exactly that recorded baseline.
Unreadable, malformed or unsuccessful observations are errors, never absence.

All invocations share an exclusive `flock` on the existing `/run/lock`
directory inode. No lock file is created during preflight. The owner must not
replace that directory or change the target, bridge, firewall files or named
units concurrently. This is coordination for this tool, not exclusion of other
administrators or PVE itself.

## Before approving a live window

Use the installed PVE 9.2 documentation and parser/compiler to check the three
candidate file forms, host exemption semantics, named-group expansion and the
actual veth/firewall-bridge path. Confirm that classic `pve-firewall` owns the
iptables-nft rules; unrelated nft tables must remain untouched. This tool never
flushes nft tables or conntrack. Version strings, service status and the offline
fake are not substitutes for that owner-side validation.

PVE's parser, systemd garbage collection, bridge port naming, IPv6 address
regeneration, asynchronous rule application and the actual ingress path have
**not been verified live** by this source change. A readback that has not yet
reached the required state fails closed. Preserve a verifier-signed receipt
with the exact reviewed commit and artifact hashes before considering A33.

## Run and sequence

Run from a trusted checkout as root on the confirmed PVE host. **Do not start a
mutating window until `--preflight-only` has passed on that target host in the
same session**, using the same VMID and operator directory:

```sh
python3 -I tools/provisioning/s0l_firewall_window.py --preflight-only <rehearsal-vmid>
```

This runs the window's same preflight under the same nonblocking host lock and
stops before intent or preparation. Success prints exactly `PREFLIGHT_OK` and
exits 0; refusal prints the usual fixed boolean receipt with `exit=REFUSED` and
exits 2. It creates, changes or deletes no file, evidence directory, marker,
plan, timer or unit and submits no mutating command. It refuses if another
window holds the existing directory lock; no lock file is created. The
`writable(...)` checks use file metadata and access checks, not a temporary
create/delete probe, so they do not change file or directory write timestamps.
Ordinary reads can still update access times according to the host mount policy.
`--preflight-only` cannot be combined with `--rollback` or `--probe`.

After that success and the owner's exact window confirmation, run:

```sh
python3 -I tools/provisioning/s0l_firewall_window.py <rehearsal-vmid>
```

The operator directory defaults to `$HOME`; `--home <private-directory>` selects
another existing, private directory. It contains `intent-w12-token.log`, a new
`w12-evidence-s0l` directory, and the active `s0l-fw-rollback.json` marker. Existing
evidence is retained and never overwritten; archive or select a new private
operator directory under the owner's procedure before a later window. Changing
that directory does not bypass the host lock or the systemd unit checks.

1. Append `INTENT`, fsync the file and its parent directory, and read the exact
   bytes back. Do the same for the private evidence log. Write and verify a
   frozen Python recovery copy, plan and ownership records before arming.
2. Submit a **one-shot** 300-second systemd timer and read back its active,
   waiting state and the service's stopped state. The forward budget is 180
   seconds; the complete window has a 240-second budget including cleanup.
   Commands have a maximum five-second execution timeout; synchronous rollback
   has up to 50 seconds within the remaining window. The Linux command runner
   uses a new session/process group and subreaper adoption. On timeout or
   interruption it kills the whole group even if the leader already exited,
   reaps its members and scans `/proc` until none remain. Adopted descendants
   that changed session/group are also killed and reaped, without touching
   pre-existing child processes. This drain has a one-second
   quiescence deadline. A failed scan, failed kill or remaining member is
   UNKNOWN, not a handled timeout: recovery cannot certify clean or disarm.
   The drain also runs on command success and decoding errors. A real-time
   alarm fences work outside commands; one second of the 240-second window
   is reserved for the final drain. No healthy run should overlap the timer. This local
   boundary does not establish completion of work delegated to PVE or systemd.
3. Attach the exact `net0` configuration and read it back, including the
   generated local MAC address and the expected bridge port. Add the host
   address and raise the bridge, verifying both. Start a transient tcp/2222
   listener inside the guest and read back its service and listening socket.
4. Establish the two positive baseline probes. Only then write and compare the
   **complete bytes, including trailing newlines**, of the host exemption,
   guest DROP policy with `GROUP s0l-test`, and cluster group allowing tcp/22
   from `192.0.2.1`. After each restart, require enabled/running status and both
   PVEFW and target `veth<vmid>i0-IN` chains in both saved rulesets.
5. Require this exact probe sequence:

   | Configuration | tcp/22 | tcp/2222 |
   | --- | --- | --- |
   | Before enabling | open | open |
   | Group allows host source | open | dropped |
   | Group source changed to `192.0.2.99` | dropped | — |
   | Original source restored | open | — |

   Each probe creates a new socket in a new process, binds to the bridge and
   host source address, and uses a distinct local port. No established socket
   is reused across policies. Only a **connect timeout** means `dropped`;
   connection refusal is `refused`, and bind, routing, command and runner
   timeout failures are `error`. An occupied source port fails the window;
   there is no conntrack flush or reuse fallback. Guest state, target identity,
   network attachment and both listeners are checked around the probes. These
   controls still require live packet-path validation.
6. Check the rollback service is explicitly stopped before synchronous cleanup.
   Execute the frozen recovery program with the already-held lock descriptor;
   standalone timer recovery acquires that same lock before acting. Check the
   recovery program's own exit status, even on the failure path. First settle
   every journaled original operation as described below. Remove only
   journaled files with matching identities and known bytes, restore network
   and daemon state, and verify all of the following with successful reads:
   disabled firewall, empty firewall directory and absent host file, no PVEFW
   or target guest chains in either IP family, no `net0`, empty bridge ports,
   exactly the baseline addresses, original bridge administrative state, and an
   explicitly stopped/absent guest listener unit.
7. Recheck the rollback service, retire the owned active marker and verify its
   absence, then durably record clean state and disarm intent. Only then stop
   the timer/service and require both units to be absent. Recheck the operation
   journal and clean state after cancellation too. The frozen recovery
   code, plan and ownership records remain in private evidence, so a timer is
   still executable if retirement or disarming fails. Subsequent recovery
   reconciles current state and does not replay already-completed teardown.

Every forward and undo mutation gets a durable pending operation record before
its single submission. A successful synchronous command reply completes that
record only after local group quiescence. If the original reply includes a PVE
UPID, the tool stores that exact ID and reads its task status until terminal,
within a two-second wait budget and the remaining window budget. It never
selects a replacement task from a listing. Successful forward work requires
`stopped`/`OK`; a terminal failed task permits rollback, not forward success.
The installed PVE task-response shape and synchronous CLI semantics still need
owner-side validation.

A timeout, interruption, nonzero status or unreadable/lost reply without an
identifiable terminal task leaves the operation unresolved. **One clean config
snapshot, repeated unchanged snapshots or an empty local group do not prove a
platform delegate is exhausted.** This version conservatively leaves UNKNOWN
and the armed timer intact instead of inferring completion. Even a delayed
effect that appears during cleanup cannot clear that hold. Frozen recovery
reads the same durable journal, so neither a second rollback nor timer expiry
can bypass it. Local quiescence failures are also held durably. Such holds need
owner reconciliation using authoritative platform evidence; the tool provides
no automatic journal-clear or retry command. A one-shot timer that encounters
an unresolved operation may exit UNKNOWN without restoring the host.

Completed listener stops are not resubmitted: both absent and
loaded/inactive/dead/success states are accepted. Only a loaded active/running
successful unit authorizes a stop; activating, deactivating, reloading, failed
or unreadable states hold recovery. A lost stop reply stays unresolved even
if a later observation shows inactive; it never authorizes another stop.

A failure after arming starts the cleanup path; it never resumes forward work.
SIGINT, SIGTERM and SIGHUP use that path. Further termination signals are ignored
while bounded cleanup is running.

## Results and recovery limits

For a mutating window, stdout has only seven fixed booleans and a fixed exit meaning:
`baseline_open`, `group_allows_host_source`, `other_port_blocked`,
`other_source_group_blocks`, `restored_source_allows`, `cleanup_ok` and
`A33_named_group_enforced`. The last boolean is true only for a window's exit 0;
`PREFLIGHT_OK` establishes admission checks only, not enforcement or recovery.

| Exit | Meaning |
| --- | --- |
| 0 | Exact probe sequence and verified clean final state; `PASS` |
| 1 | Probes did not establish enforcement; verified clean; `NOT_ENFORCED_CLEAN` |
| 2 | Refused before a live submission; `REFUSED` |
| 3 | Failure followed by successful, verified rollback; `FAILED_CLEAN` |
| 4 | State or recovery outcome unverified; `UNKNOWN` |
| 5 | Internal exception or handled signal followed by successful, verified rollback; `TERMINATED_CLEAN` |

**Fourth owner-run window — UNKNOWN (owner-reported, not reverified here).**
Preflight, timer arming and attachment succeeded. The first read after
attachment, synchronous cleanup and the fallback timer's rollback all refused
with `bridge_identity`, leaving the window's `net0` attached. Host recordings
showed the cause: the empty bridge reported an all-zero hardware address,
adopted the first port's address on attachment and returned to all-zero after
the last port detached. Its interface index and link-local address did not
change. The old tool compared both index and hardware address; its fake kept a
constant hardware address and missed this case. The source now checks index
alone for identity, while cleanup still requires empty ports, exactly the
recorded addresses and the original administrative state. Old plans containing
`mac` remain loadable by the updated rollback code; retained frozen recovery
copies are not rewritten by this source change. This correction and the
sanitized recording fixtures are offline evidence only; A33 stays OPEN.

All precondition refusals precede evidence/intent creation. A later local
persistence failure can leave partial private records while still returning 2;
it does not permit a live submission. Any logging failure after mutation
triggers recovery; a continuing logging failure prevents clean completion.

On UNKNOWN the tool does not intentionally disarm an armed timer while host
cleanup is unverified. **Do not assume recovery coverage from exit 4:** timer
submission/cancellation can itself be ambiguous, a timer may already have fired,
or systemd may be unavailable. Failed cancellation is not retried. An elapsed
one-shot timer is not still armed. Inspect the exact unit and platform state
through the independent console, retain the evidence, and reconcile before any
new window. The timer is a fallback, not a five-minute restoration guarantee.
After UNKNOWN, residue is removed only by an owner-confirmed, intent-logged
single step against the exact target, followed by a read-back of the platform
state. Do not run the tool again to remove residue or replay an uncertain
operation; reconcile its outcome before any further step.
SIGKILL, host reboot, an unresponsive kernel/mount or failed systemd recovery can
prevent restoration. This procedure does not install reboot recovery.

The private `events.log` and intent log contain one fixed event token per line
(for example `INTENT`, `PROBE`, `CLEAN`, `DISARM`, `UNKNOWN`), **not booleans only**.
They contain no raw command output, command arguments, free-form errors or
identifiers. `DISARM` records intent, not proof of cancellation. If persistence
itself fails, even an UNKNOWN record cannot be guaranteed. Separate private
`plan.json` and `ownership.json` are operational recovery material: they contain
target identity/configuration, baseline addresses, paths, inode identities,
expected file bytes, operation state and original task IDs when available.
Do not publish those files as a redacted acceptance receipt.

## Offline validation

```sh
python3 -B -m unittest tests.provisioning.test_s0l_firewall_window
python3 scripts/run-python-contracts.py --suite provisioning
bash scripts/test-check-scripts.sh
python3 scripts/check-ci-runner-policy.py .github/workflows/ci.yml
```

The stateful fake requires no PVE, root or network. It verifies source behavior,
including read/write failures, probe controls, signals, deadlines, locks and
rollback. It cannot establish live rule semantics or other-guest isolation.
C02, enabled host filtering, multi-node clusters and other PVE versions remain
outside this window's scope.
