# W6 lifecycle receipt boundary

Source and synthetic transport evidence only. The production start and settlement
fences remain closed; every live recovery acceptance cell in the
[recovery contract](../runbooks/noncontroller-recovery.md) remains OPEN. This change
authorizes no deployment, guest action, recovery, credential use or publication.

The HTTP adapter requires one bounded JSON document with exactly one `data` member.
Missing, malformed, duplicate or null evidence is UNKNOWN. The sole null exception
is the synchronous LXC config PUT acknowledgment, followed by exact guest readback.
HTTP 401, 403, 404 and other unsuccessful responses do not prove absence. A task
404 does not prove that the original mutation did not happen.

Allocation and destroy reclaim use the same successful cluster resource census.
Every row, including templates and unrelated guests, needs a unique positive VMID,
node and guest type (`lxc` or `qemu`). An incomplete row invalidates the entire
census. A guest omitted from that valid census is explicitly absent. An occupied
VMID cannot be reclaimed, even if its current config endpoint returns 404. Dynamic
worker observations additionally require the configured LXC node/pool, pool
membership, exact card/profile/create key/template/host/fingerprint metadata,
worker/card tags and a valid stopped/running state. Create completion requires
RUNNING plus the original successful boot task. Live token visibility and actual
Proxmox compatibility still need independently authorized verification; a synthetic
census does not prove installed permissions or visibility.

Clone intent already retains the request key, source template, target VMID and
LXC node/host/fingerprint binding before submission. The clone UPID identifies the
**source template**, while the boot and destroy UPIDs identify the **target VMID**.
Every task status reply must carry the exact original UPID, node, type, ID, user,
PID, process start and start time. Numeric process/time fields must agree with the
hexadecimal UPID components. Only stopped/OK settles a task; running is pending.
Partial, duplicate or foreign fields retain UNKNOWN. Receipt and predecessor
readback are saved before a successor write.

Destroy intent now also retains `Destruction` in the v3 journal: the exact destroy
request/key, original create key, source template and target binding. Its original
UPID remains in `Receipt` and is saved before task observation. Restart checks the
binding against the original create record and current configured node/host pin.
A missing legacy binding cannot be reconstructed from current inventory. Existing
historical completion receipts retain their original readback semantics. This is
an additive receipt field, not a journal migration or a change to W7 admission;
older binaries that reject the new field remain incompatible and must not be used
to reopen this journal.

Destroy settlement still requires W2's independently verified custody, the
original successful destroy task, and explicit target absence from the complete
census. Only then is the original create reservation released. This does not enable
idle-worker reuse, host reuse, a new attempt before SETTLED, or any UNKNOWN bypass.

X3 correction: lost clone/config/boot/destroy replies without a durably saved
original receipt remain UNKNOWN even when a matching guest, tags or absence are
visible. The former config readback shortcut assumed synchronous-only submission;
the async-capable adapter does not establish that contract before submission.
Only a received, saved null acknowledgement (`ack`) or the original successful
`vzconfig` task plus exact config readback can authorize boot. Legacy `readback`
markers cannot authorize a successor; observed markers fail journal validation.
Restarts reread the original task and guest; they never resubmit an issued
mutation. Worker reconciliation may issue a previously unissued config/boot
successor only after its predecessor is proven, as already specified by W4.
There is no new scheduler or repair command. Missing original task identities
need owner recovery from authoritative submission evidence, never a VMID-only
task guess; see the [current lifecycle contract](../../cmd/homelab-ops-mcp/README.md#lxc-lifecycle-contract-w4a-source-and-fakes)
for bounded waits and the recovery boundary. No live recovery acceptance follows.

The W6 tests exercise the actual adapter with recorder-backed HTTP and TLS
`httptest` servers, including null acknowledgments, error bodies, duplicate fields,
denied inventories, reply loss and journal restart cuts. Socket-backed cases skip
with the listener error when the sandbox prohibits loopback. Recorder-backed
passes establish parsing/journal behavior only, not TLS or live compatibility.
The W4 and VM101 transport fixtures now return complete task identity fields;
minimal status/exitstatus fakes no longer establish compatibility.
