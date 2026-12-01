# Owner sheet: minimal JIT scratch pilot

**Offline implementation only. Live execution is BLOCKED until a new transport
adapter and recipient are independently reviewed and qualified.** There is no
live entry point, installer, credential loader or automatic service in
`runner_jit_minimal.py`. The existing `runner-jit.sh` invokes the older driver
and must not be used for this pilot. Production reset, timer, workflow and
selectors are unchanged.

The [design](../design/runner-jit-minimal-driver-20261201.md) specifies the
closed evidence types, journal, complete decision graph and review-finding
mapping. This sheet covers a private scratch repository, a dedicated scratch
guest and one self-hosted slot. There is no hosted fallback, production
cutover, automatic orphan cleanup or mid-cycle resume.

## Offline qualification

From the repository root, with synthetic data only:

```sh
PYTHONPATH=tests/ci python3 -B -m unittest test_runner_jit.MinimalJITTests -v
PYTHONPATH=tests/ci python3 -B -m unittest discover -s tests/ci -p 'test_runner_*.py'
python3 -B scripts/run-python-contracts.py
bash scripts/test-check-scripts.sh
git diff --check
bash scripts/check-public-hygiene.sh
```

The new tests remain in the existing `test_runner_jit` inventory shard; no
workflow, launcher partition or hash pin is changed. The large fault matrices
use real append/read operations with a mocked fsync result, separately from
real-fsync ordering and syscall-failure controls. These establish protocol
behavior under the stated faults, not physical storage durability.

## Port contract required before installation

`Driver(path, certificate, transport, approve).run()` is the library entry.
`Journal.initialize(path, certificate)` is a separate exclusive local operation,
never an automatic response to a missing journal. The parent directory must
already be protected and stable. No other writer may own this slot.

The certificate's target and **initial** boot remain immutable. A successful
cycle's restored boot is retained in the journal and used by the next cycle.
The next invocation supplies a new exact `job` value, encoded as
`<run-id>:<attempt>:<job-id>`, and its immutable 40-character head SHA. Job/head
are bound in every generation record, while the infrastructure fingerprint
stays constant. A previously completed job identifier cannot be released again.

A `Request` carries the certificate, action phase, generation, generated name,
immutable runner ID once known, current boot, original rollback task and unique
request nonce. Its labels are exactly `self-hosted`, `Linux`, `X64`, `jit-scratch`.
App/installation IDs and production repository/guest deny IDs are explicit.
Tokens and one-job configs are excluded from representations and journals.
The transport must not print or log them, put them in host argv/environment,
or expose exception/response text to operator output.

The following table defines the normalized reply protocol. It is **not** a
claim that raw GitHub or PVE replies already have these fields. The future
adapter must demonstrate an authoritative source for each field. It must not
copy expected identities from the request into observed evidence. Unknown or
unavailable fields remain failures; no synthesized success is permitted.

| Operation | One-call evidence contract |
| --- | --- |
| Every operation | `Reply(request.nonce, status, body_bytes, complete)` with bounded bytes, no redirects, a finite deadline, and literal completeness. Nonce associates this transport result with this exact call; it is not an authentication signature. Authenticate the endpoint independently. |
| `token` | Exactly one approved installation-token POST. Return 201 and `token`, integer remaining `expires_in`, exact `repository_ids` and exact `permissions={administration:write}` from verified issuance evidence. Retain original expiry in the private adapter audit. No refresh or retries. |
| `scope` | One repository GET, status 200, exact integer `id`, exact `full_name`, literal `private=true`. A separate read after the exact runner GET's 404 is required for absence. |
| `list` | One complete listing: `total_count` and `runners`, no hidden pagination. Any populated listing conflicts; any incomplete page halts. Use a truly empty exclusive scratch repository. |
| `register` | One JIT POST, status 201, exact returned runner ID/name/status/busy and `encoded_jit_config`. Never infer the ID by name. |
| `runner` | One exact-ID GET. Status 200 requires exact ID/name, online/offline and boolean busy. Only this endpoint's 404 becomes MISSING, followed by separate scope confirmation. |
| `local` | One authenticated observation endpoint exposes the complete target below, boot, generation, runner ID, Worker absence, integer witness, unit state, actual Listener identity, delivery and exit. Job exit also carries the exact run:attempt:job and head. After the approved release, an actual running Listener may report a present Worker while the driver waits; every exit/reset boundary requires Worker absence. Booleans must be derived from root-protected process/unit/cgroup/receipt evidence, not request parameters or a launcher PID. |
| `deliver` | Same receiving process validates expected boot/generation/launch identity and acknowledges readiness **before** accepting any config bytes. One transport transaction, no reconnect or retransmission. Return a bound acknowledgement; `DELIVERY` is a separate readback. |
| `start` | One generation-specific start, no restart policy; confirmation alone does not qualify the Listener. Follow with remote ID and actual Listener observations. |
| `release` | Release exactly the already-held owner-approved job gate. No workflow creation, scheduling or mutable-ref dispatch here. Acknowledgement binds generation, runner, job and head. |
| `shutdown` | One graceful shutdown of the attributed generation after fresh exit/Worker proof; no forced stop or SIGKILL escalation. |
| `stopped` | One authoritative stopped-target observation with complete target identity. It does not prove rollback. |
| `rollback` | One rollback submission; return its unique original task, complete target, generation and call nonce. No inference from stopped state. |
| `task` | One GET of the retained task: exact task/generation/target and either running without exit status or stopped with `exitstatus=OK`. A reused task is invalid. |
| `boot` | One start of the confirmed restored target. A separate `RESTORED` observation requires a different boot and fresh clean evidence. |
| `delete` | One DELETE of the immutable ID attributed by this generation's registration response. 204 with an empty body, then independent exact-ID and scope reads. A lost reply halts even if deletion might have succeeded. |
| `revoke` | One revocation of this invocation's installation token after remote runner absence and restored clean boot, 204 with an empty body. A lost reply halts; no replacement token. |

Local/PVE target evidence contains exact `vmid`, `node`, `rootfs`,
`storage_sha256`, `snapshot`, `snapshot_time`, `snapshot_config_time`,
`snapshot_marker`, `listener_sha256`, `launch_sha256`, `egress_sha256`, an empty
`attachments` list and literal `unprivileged=true`. The snapshot configuration
time must equal the certified inventory time. Storage must be exclusive local
scratch storage. Reject mounts, devices, hooks and unused volumes. Pins cover
all relevant launch/egress configuration, not only filenames or active units.

Each transport invocation must be one remote operation. A wrapper that runs
several `pct`, PVE or API queries inside a callback violates the journal
contract. If no single authenticated endpoint can supply a required observation,
the future adapter must expose separate journaled phases and obtain review of
that expanded graph. Do not replace the missing adapter with old multi-call
helpers or with hand-entered "clean" replies.

## Read-only preparation: one authorized read per row

Retain only selected metadata in protected operator records. Deployment values
stay out of repository files and public handoffs.

| Read, individually confirmed | Required evidence / stop rule |
| --- | --- |
| Scratch and production repository identities, separately | Distinct positive IDs; scratch is private; neither name nor ID is production. |
| App and installation metadata | Exact approved App/installation, scratch repository only, Administration write and required metadata access; no unrelated permissions. No key contents. |
| Scratch runner and eligible-job inventories | Complete pagination, no runners, no eligible backlog; exclusive dispatch/gate operator and disabled competing producers. Missing pages stop. |
| Each production path/unit identity | Record production timer, resetter, helper/library/config/lock identities for a disjointness comparison. No mutation. |
| Each candidate guest/template/storage/snapshot | Correct dedicated unprivileged guest, exclusive rootfs, no attachments/hooks, certified template manifest without registration/credential files or automatic Listener launch. |
| Each staged component | Reviewed immutable source/package hash, owner/mode/path trust and dependencies; no deployment based on directory name alone. |
| Listener in a disconnected disposable copy | Separately confirm each version/help/synthetic `run --jitconfig` invocation. Verify foreground one-job interface, update behavior and synthetic-marker diagnostics/persistence. Retain or dispose only under its own approval. |

## Preparation mutations: expand each target into its own approval

These are future owner actions, not commands authorized by this sheet. Record
for every action: exact target and prior state, approved submission, expected
readback, stop rule, and independently approved recovery. Submit once; retain
original task/request identifiers. A lost reply means manual readback of that
original operation, never a retry.

| Step / execution context | One separately approved action and readback | Recovery, separately approved |
| --- | --- | --- |
| 1 / PVE host | Clone the exact certified registration-free template once to `<scratch-vmid>`; verify terminal task and stopped exclusive scratch config. | Retain stopped/quarantined. Deletion is a different action. |
| 2 / PVE host | Boot once in isolated setup networking; verify original task and fresh boot, no Listener or Worker. | Graceful shutdown after fresh Worker absence. |
| 3 / scratch guest | Create one required directory; verify regular trusted ancestors, owner/mode and disjoint destination. Repeat separately per directory. | Retain, or remove that exact empty new directory under a new approval. |
| 4 / scratch guest | Install one reviewed component or unit at a time, with prior inode/hash or proved absence and subsequent hash/mode readback. | Restore that retained predecessor or quarantine. |
| 5 / scratch guest | Remove one sudo/group/socket privilege at a time; verify effective no-sudo, no host/container-runtime access. | Quarantine before any separate privilege restore. |
| 6 / scratch guest | Stop, disable or mask one persistent runner/admission activation at a time; verify load/activity/PIDs/jobs and canonical empty cgroup. | Leave fenced; a start is a separate action. |
| 7 / scratch guest | Install one reviewed egress configuration; validate syntax, then separately approve one application/reapplication and its terminal result. | Quarantine before ruleset changes. |
| 8 / scratch guest | Authorize each positive reachability probe before filtering, then each IPv4/IPv6 denied probe with matching nft drop-counter change; verify approved HTTPS/DNS and effective ruleset digest. | No clean certificate on mere failed connection or active oneshot unit. Reapplication is a separate mutation. |
| 9 / scratch guest | Prepare one clean witness baseline with witness stopped, inspect protected baseline/count files; separately enable/start witness when appropriate. | Preserve evidence and rebuild under separate approval. Do not use the live counter interface on an inactive witness. |
| 10 / PVE host | Graceful shutdown once, then separately create the registration-free scratch snapshot; verify task, storage custody, snapshot marker and both time observations. | Retain baseline; no deletion or replacement. |
| 11 / PVE host | Boot certified baseline once; verify distinct boot, current effective egress, witness zero, registration-free filenames, stopped launchers and Worker absence. | Graceful shutdown after fresh evidence. |
| 12 / host | Create one disjoint pilot directory or install one reviewed new adapter/driver file at a time after the live gate closes. Verify no symlink/mount/hardlink alias to production. | Restore exact predecessor or quarantine; production timer continues. |
| 13 / host | Provision approved host-only App key using out-of-band custody; inspect metadata only and prove it absent from guest/snapshot. | Separate revocation after issuance/registration reconciliation. |
| 14 / host | Install exact protected certificate and initialize one previously absent protected journal after all remote prerequisites are settled. Verify the sole initial idle record and file/directory durability. | Preserve it. Never replace a missing/unreadable historical journal with a new idle one. |
| 15 / scratch repository | Under separate workflow and gate approvals, create the held job, then read its exact run/attempt/job/head and keep it ineligible. | Separately cancel the exact attempt and verify terminal result. A mutable ref without verified held head is insufficient. |

## One generation: separately confirmed mutations

The future approval callback is local-only. Show exact action, App/installation,
repository, target/storage/snapshot, generation, job/head, runner ID and task
when known; flush queued terminal input and require a fresh random challenge
within a bounded window. Do not use approval to perform unjournaled remote
reads. Confirmation authorizes just the following mutation, after the listed
fresh driver evidence. Any refusal ends the invocation.

| Approval phase → action | Evidence after approval, before submission | Required readback / recovery |
| --- | --- | --- |
| MINT_CLEAN → token | Full clean pinned initial/restored boot, witness zero, Worker/launcher absence and effective egress | Issuance then separate repository scope. Unknown issuance: reconcile audit and expiry/revocation manually. |
| NAME → register | Explicit complete empty listing, then clean boot again | Judge the registration reply itself, then exact-ID GET. Lost or busy/online reply: no delivery or cleanup. |
| DELIVER_ID → deliver | Recorded ID offline/idle, current clean recipient, same receiver handshake | Separate delivery readback; lost delivery is never repeated. |
| START_ID → start | Recorded ID offline/idle, delivered config on same clean boot | Exact ID online/idle and actual pinned Listener. Busy under any local state halts. |
| RELEASE_ID → release held job | Exact ID online/idle, clean running Listener, approved immutable job/head | Bound gate-release acknowledgement; then attributed job exit. No further producer is admitted. |
| CLEANUP_ID → shutdown | Exact ID offline or scoped absent, then fresh matching job/boot exit, empty unit/cgroup and Worker absence | Stopped target readback. A still-running Listener is never retired by this driver. |
| TARGET → rollback | Fresh stopped target with every certified storage/snapshot field | Original task and separate terminal OK; stopped state alone grants nothing. |
| BOOT_CHECK → boot | Fresh stopped certified target after terminal rollback | Different boot, restored clean guest and effective policy. |
| DELETE_ID → delete, if present | Exact ID offline/idle, then fresh restored-boot clean local evidence | Exact-ID 404 plus separate scope read. Absence skips DELETE; ambiguous DELETE halts. |
| REVOKE → token revocation | Prior restoration and exact runner absence already confirmed | Confirmed revocation, then append idle. Failed idle write leaves manual journal inspection required. |

The invocation returns `idle` only after every required receipt. This is not
an approval to rerun a completed job. A successor needs a new held exact job.
No process resumes an interrupted generation, including before registration.

## Manual reconciliation for every refusal

Stop dispatch and further approvals. Preserve the journal, original request
nonces, exact runner/task IDs, job identity and safe receipt metadata. Each
read and each recovery mutation below receives its own owner confirmation.
A later healthy-looking reply does not clear any prior contradiction.

| Journal reason / entry refusal | Manual evidence and recovery boundary |
| --- | --- |
| `MALFORMED`, `UNKNOWN`, `DENIED` | Identify the recorded phase/endpoint. Settle that exact original operation using platform audit/task/runner records. Null, HTTP error, missing page or timeout never proves absence. Token failure requires audit plus expiry/revocation; never infer runner absence from it. |
| `CONFLICT` | Inspect complete listing for diagnosis. Do not adopt/delete same-name runners. Attribution must come from this generation's original registration response or independent platform request evidence. |
| `BUSY`, unexpected `ONLINE` / `OFFLINE` | Preserve the observed contradiction. Inspect exact runner sessions/jobs; gate or cancel a specific attempt only with separate approval. Wait for proved exit; no automatic cleanup after it later looks idle. |
| Unexpected `MISSING` / `ABSENT` | Confirm endpoint and exact scope. If registration was ambiguous, absence does not prove it cannot complete later. No successor or inferred ownership. |
| Unexpected `CLEAN`, `DELIVERED`, `RUNNING`, `EXITED`, `WAIT`, `RESTORED`, `STOPPED` | Inspect original boot/generation, real Listener, unit/job/PIDs/canonical cgroup, Worker, witness, exact job/head and effective egress. Do not infer a completed reset from cleanliness or unit inactivity. |
| Unexpected `TOKEN`, `SCOPE`, `ACK`, `TASK`, `DONE` | Receipt arrived in the wrong phase. Preserve it, establish exact endpoint/request attribution, settle original issuance or task and require a fresh independent review before continuation. |
| `interrupted` | Approval declined/expired, token expired, poll budget exhausted or local callback failed. Inspect the last intent. No retries, refresh, idle-stop or cleanup. Exceptions are deliberately not recorded verbatim. |
| Non-idle restart; last `approval-or-check`, OBSERVING, ACTING or OBSERVED | A crash may precede or follow the recorded call. Read the original outcome, never submit it again. A read interruption also fences the generation. |
| Journal unavailable/invalid/custody/chain failure; any write/fsync failure | Preserve all bytes including torn suffix. Stop all remote work. Audit missing/changed storage and the complete receipt chain. No repair by truncation, editing idle, deleting evidence or creating another journal. |
| Certificate/initial-boot mismatch or reused completed job | No new remote call. Compare authorized pins and completed-job history; do not change identity to bypass an outstanding attempt. |

HALT is absorbing. This module supplies **no manual close, clear or resume
API**. After authoritative reconciliation, a separately reviewed owner
procedure must decide retirement/replacement of the entire fenced pilot slot.
That decision cannot manufacture a successful cycle or erase its history.
Any reset or deletion during manual work must have independent attribution
and its own exact confirmation; an unrelated resource is never pilot cleanup.

## Acceptance and open gates

After the adapter/recipient gate closes, run twenty individually approved
normal cycles covering job success, failure, cancellation, idle waiting and
heavy load. Record job/attempt/head, runner, boot chain, task, witnesses and
queue-to-start/reset/approval timings. Prove synthetic workspace/cache marker
presence before rollback and absence afterward. Confirm no second assignment,
residue or synthetic-secret persistence in host/guest diagnostics. Failed
starts and HALTs do not count. Source tests are not these live results.

**Three eligible jobs queued against one slot: BLOCKED.** Serial held-job
releases do not establish a burst, acquisition during reset or queue-tail
improvement. That needs a separate reviewed job authorization protocol.

For each fault drill, approve injection, readback and each recovery separately:
lose each mutation reply; interrupt each observing/acting/result write; fill
journal storage; inject null/plural/truncated/wrong-identity replies; change
boot/snapshot/egress during approval; observe early busy; lose task readback;
expire/revoke the scoped token. Expected result is zero further calls and a
non-resumable journal, including when writing HALT fails. Use fake adapters
first. Live fault injection remains separately gated.

Still unproven: live adapter correctness, bounded process/descendant cleanup,
installed Listener interface and diagnostics, authenticated endpoint identity,
App down-scoping, real systemd/PVE task semantics, recipient custody, effective
restored egress, physical restoration and power-loss durability, assignment
races, twenty live cycles and measurable queue improvement. The offline core
makes no production readiness, deployment or publication claim.
