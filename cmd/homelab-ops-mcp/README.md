# homelab-ops-mcp

This tool is part of the frozen and preserved D38 worker path.
[D40](../../docs/design/controller-kanban-boundary-owner-decision-20261110.md)
assigns execution to the Controller. The Hermes connection is undeployed.

## Proxmox transport

The preserved D38 Hermes configuration uses an **origin-only**
`HOMELAB_OPS_MCP_PVE_BASE_URL`, e.g. `https://pve-node.example.invalid:8006`.
Do not append `/api2/json`: the HTTP adapter appends it when building each
request. The offline Hermes contract rejects path prefixes (the lower-level
loader does not). See the [complete input and shared-state contract](../../deploy/hermes/README.md#checked-ops-configuration-w8-offline-only)
for the required environment names, private path checks and value-free
prelaunch validation. All profiles must resolve the same journal/audit paths;
separate stdio processes do not imply separate logical services.

The loader requires HTTPS with a hostname and no userinfo, query or fragment.
HTTP is refused even for localhost and literal loopback
addresses. This matches `site.network.pve_transport: "https"` in the
[offline preflight schema](../../artifacts/manifest.schema.json), enforced by
[`tools/provisioning/preflight.py`](../../tools/provisioning/preflight.py).
The HTTP boundary independently checks the request URL before attaching the
deployment token, including when called without `LoadConfig`. All redirects
are refused; mutating redirect responses retain UNKNOWN and must be reconciled.
Tests use synthetic tokens and fake transports or trusted test TLS servers.

## Local configuration check

Run `homelab-ops-mcp check-config` as the ops service account with the existing
deployment environment after changing `ops.env` or the trust bundle. The command
reads the process environment; it does not parse `ops.env` itself or add any
environment inputs. It accepts exactly that one argument. Extra arguments,
whitespace in the command name and unknown commands (including `stdio`) exit 2
before configuration. No-argument serving and `initialize-journal` are unchanged.

The check stops at the first refusal, in this order: `LoadConfig` (including
X1's six trust inputs, owner/mode/ancestry and digest checks, and custody-root
separation from journal/audit directories), production-pin revalidation, then
the same `CheckAdmission` used by startup and dispatch. Admission takes the
existing journal lock, so it can wait for its current holder; it never creates
or replaces the lock, journal or witness. The command does not serve, read stdin,
construct HTTP/SSH adapters, open the audit sink, create SSH snapshots, write
files or contact any network endpoint.

Success exits 0 and prints exactly one line to stdout, with empty stderr:

```text
check-config: ok config=true trust=true custody=true pins=true admission=true
```

A refusal prints only `check-config: refused <category>` to stderr, with empty
stdout. Configuration/trust/pin refusals exit 1: categories are the fixed
`ConfigError` input names (for example `ssh_identity`, `custody_root` or
`production_pins`), or `config` for untyped configuration errors. Admission
refusals exit 78 with the existing `AdmissionError` category (for example
`client_generation` or `lock_evidence`); an otherwise unclassified uncertain
outcome uses `outcome_uncertain` and also exits 78. No supplied values, paths,
hostnames, keys, fingerprints or underlying filesystem/parser errors are printed.

This is a local, point-in-time check. It does not test audit creation/appending,
temporary-directory readiness or SSH snapshot creation, custody writes/fsync,
free space or remaining custody quota. Those write-dependent operations are
not attempted. It does not check SSH binary execution, private-key usability,
authentication, network reachability, server certificate identity, token ACLs
or installed forced commands. A successful check does not guarantee later
startup or tool execution: evidence can change after the lock is released, and
per-operation UNKNOWN fences still apply. It never repairs or reconciles state.

## Startup and maintenance admission (W7, source and fakes)

Startup requires an existing v3 journal, its original stable lock inode and
`HOMELAB_OPS_MCP_CLIENT_GENERATION`, a canonical positive decimal uint64 witnessed
by the client/Kanban generation. Never read a newer journal to refresh a stale
client automatically. Every profile uses the same generation and journal/lock;
there is one logical service even when stdio processes differ.

The journal owns the generation counter and maintenance/recovery/captured gate.
A fsynced append-only witness in the lock inode binds each journal write to its
exact bytes and generation. Missing, older, newer, incompatible or witness-mismatched
state refuses with typed `AdmissionError` and exit 78 before backend access.
Startup neither creates missing files nor repairs evidence. The lock is never
recreated or replaced on startup. All ordinary backend calls and tool audit writes
serialize with maintenance under the same flock.

`homelab-ops-mcp initialize-journal` is an explicit, Linux-only fresh-install
command. Run it as the ops service account after preparing an **empty 0700**
directory and setting the existing `HOMELAB_OPS_MCP_STATE_PATH` to its canonical
absolute `journal.json` path. It reads only that environment input; it accepts no
additional arguments or flags and needs no Proxmox/SSH credentials. It calls
`InitializeJournal` to create journal v3 at generation 1, gate `active`, zero
operations and the original 0600 lock/witness. Success prints only
`journal_initialized`; refusal diagnostics contain no paths or configuration
values. A second invocation refuses with exit 78, retaining the original bytes
and lock inode. Invalid argv/path syntax exits 2.

Bootstrap refuses a missing directory, any existing member (including a journal,
lock, audit or retained intent), symlinks in any path component, wrong directory
ownership or a mode other than 0700. The directory must belong to the effective
service UID; root ownership is insufficient when running as another account.
All writes use a pinned directory descriptor. Partial initialization is retained
and refuses subsequent initialization; do not delete evidence and retry. Bootstrap
does not establish X1 ancestor trust, client/Kanban generation agreement, installed
storage/ACL policy or recovery freshness. Ordinary startup still refuses missing
state and never calls the initializer. Do not initialize per-profile roots.

`TransitionAdmission` records explicit, idempotent maintenance/recovery, capture
and resume transitions. It remains library-only. Neither primitive is an MCP
tool, and initialization is not a restore or resume command. Capture leaves admission closed and does not perform a
backup. Resume requires the matching captured generation/snapshot, supported journal
format, manifest digest and independently verified owner receipt, and refuses UNKNOWN
operations. It advances the generation, invalidating previous clients. The library
checks the receipt shape; it does not authenticate owner authorization or prove
multi-system consistency. No old-journal migration, automatic repair or live restore
is implemented. See the [recovery contract](../../docs/runbooks/noncontroller-recovery.md)
for compatibility, crash behavior and still-open operational acceptance.

## LXC lifecycle contract (W4a, source and fakes)

Worker inventory, configuration, clone, boot and destroy use LXC endpoints.
Standard and large clones use templates 3900 and 3901. Allocation chooses the
lowest free slot in 3000–3899 that occurs in the X1 worker-hosts binding file;
unbound lower IDs are ignored. Occupancy is checked against the all-kind census,
including guests outside the worker inventory, before intent. No available bound
slot refuses without submission. A selected slot whose host was pinned to any
prior run also refuses before intent, even after destruction or reassignment to
another VMID; equivalent DNS/IP spellings do not grant reuse. Changing a binding
requires the existing deployment/enrollment review gates; there is no host-reuse
override or automatic fallback to an unbound slot. VM101's separate snapshot/rollback endpoints are unchanged.
Creation persists an immutable VMID/template/card/attempt/profile and
node/host/SSH-fingerprint binding before any write. `ProxmoxHTTPConfig.WorkerHosts`
supplies trusted deployment bindings; none are inferred from tags, DNS or a
tool argument. X1 wires the loader-validated slot map into the command. Actual authenticated
key/host-generation enrollment remains pending; an unbound slot refuses before
submission.

Clone, configuration and boot each have durable intent, original reply and
readback records. Clone and boot require their exact node/type/source-or-target
UPID to finish successfully. Configuration accepts either a received synchronous
null acknowledgement (saved as `ack`) or an original `vzconfig` UPID for the
target VMID. The asynchronous task must be observed stopped with exit status
exactly `OK`; both paths also require exact metadata/tag readback. A create reply
is usable only after the bound guest is observed RUNNING. A fresh `start_run`
requires that same card/attempt's unreleased completed create, its validated W6
completion receipt and W4 lifecycle evidence. The requested `worker_id` and host
must match the saved creation binding, current X1 slot/fingerprint and current
RUNNING guest. Missing, unfinished, foreign or changed evidence refuses before
start intent/SSH and before recording another attempt's settlement. The checks
survive restart; inventory alone cannot replace the original create receipt. Repeated completed
calls return the historical immutable reply; `get_worker` reads current status.

Original clone/config/boot/destroy UPIDs are saved before read-only status polling.
`ProxmoxHTTPConfig.TaskWaitTimeout` and `TaskPollInterval` are deployment-owned
constructor settings, not tool arguments or new environment inputs. Zero selects
defaults of two minutes and one second. Timeout must be positive and at most ten
minutes; the interval must be 10 ms–5 s and no longer than the timeout. Invalid
settings refuse before submission. One total wait budget covers a create's steps
or a destroy's observations; caller cancellation and a shorter MCP call deadline
also bound HTTP reads and sleeps. Running tasks at the deadline remain UNKNOWN
with their original receipts and reservations. Denied, malformed, partial,
duplicate or foreign evidence is UNKNOWN; a terminal non-`OK` status latches
failure against the original task without persisting arbitrary error text.

`reconcile_worker` reads original receipts and may then issue a later step
whose intent has never been recorded, under the same create operation. Its MCP
annotation therefore declares a write. A submitted step is never repeated.
Missing clone/config/boot receipts remain UNKNOWN, even if matching metadata,
tags or a running guest are visible. The config adapter supports asynchronous
submissions and records no synchronous-only contract before issuance. Therefore
even a lost reply from a synchronous endpoint cannot settle by readback alone.
A future synchronous-only adapter would need to persist that established
contract with the intent before submission. It must never infer it from later
inventory. This rule supersedes the sentence in the frozen
[recovery contract](../../docs/runbooks/noncontroller-recovery.md) that a lost
config acknowledgement can settle by exact configuration readback: that clause
is obsolete, the runbook keeps its wording only because the document is frozen,
and a config step without its original receipt stays UNKNOWN. Legacy `readback` config markers establish neither a synchronous
acknowledgement nor an original task: pending operations cannot advance on them,
and journals marking them observed fail validation and require owner recovery.
There is no automatic conversion of these records. With a saved UPID, restart
and reconciliation read that same task; they never repeat the submitted mutation.
`reconcile_run` accepts only run-step keys and cannot advance worker creation.

**Lost-reply recovery:** this slice does not implement automatic task discovery or
a receipt-import command. Preserve the original journal and reservation for the
owner. Recovery requires authoritative platform submission/audit evidence tying
the original UPID to the recorded step, node, source/target and original request,
then reading that exact task to stopped/`OK` plus the required guest observation.
A `vzconfig` listing filtered only by target VMID/type is insufficient: the
journal has no per-step submission time window, and another actor's task could
match. Do not adopt a convenient task, manufacture `ack`/`readback`, edit the
journal ad hoc or replay a mutation to obtain a receipt. Receipt restoration
requires a separately reviewed, owner-authorized recovery procedure. If the
original identity cannot be established unambiguously, the operation stays
UNKNOWN with its reservation; no successor boot or release is permitted. The
same rule applies to lost clone, boot and destroy replies (clone task ID is the
source template; the other task IDs are the target VMID).

Destroy requires a matching worker/attempt, terminal evidence and independently
verified custody, and checks worker ID and bound host for active or UNKNOWN runs.
The original destroy UPID is saved before polling and retained across restart.
Reconciliation requires that exact task to succeed plus typed guest absence; a
missing/foreign UPID or a 404 alone cannot release the allocation. Host generation,
enrollment, checkout preparation and live PVE compatibility remain later work.
Journal-v2 files are refused by v3 admission; lifecycle receipts are never
reconstructed from inventory; historical non-RUNNING create results are refused.
Production start and settlement use the guarded X5 server path described below;
lease release and live acceptance remain gated.

## P3 integration and production custody (X5)

`Server` uses private `ForcedSSH` methods for production start, native
observation, cancellation and independent settlement. Start requires every X1
trust pin, the exact slot/host binding, and the server's validated X2 create receipt for the same card/attempt.
An incomplete configuration still returns `ErrUnsupportedRunContract` before
intent or SSH. Every exported `ForcedSSH` operation refuses with
`ErrUnsupportedRunContract` and no native submission, including observation,
validation and custody methods. Pass the executor to `NewServer`; requests,
run IDs and caller-supplied contexts confer no submission authority. The server
calls private submission methods only after validation and durable intent under
the journal lock. Native exclusive markers retain the one-submission boundary.
Native terminal observations require quiescence and zero live processes, but do
not establish settlement without verified independent custody.

Only `retain_run(run_id, card_id, idempotency_key)` initiates production custody.
Use the original `card:attempt:N:collect` key, never a new `retain` key. It shares
W2's existing `collect_run` journal operation and receipt format; no journal
migration or environment input was added. `collect_run` reads existing custody,
and `reconcile_run` reads the original operation after uncertainty. The exported
`Server.TransferRun` remains fake-only; production dispatch reaches a private
retention method through the new tool.

`get_run` and `tail_run` use private native observation methods through the
server for already pinned v1 requests. They require the supported protocol
version,
full request hash, recorded attempt, exact run/harness/base and closed native
schemas. Missing fields, duplicate/unknown keys, nulls, invalid strings/counts,
cross-request records and extra framing are refused. Status is capped at 4096
bytes and native events at 512 KiB with 4096-byte individual records. Native
sequence and counter provenance are preserved. `TailRun` projects these verified
events into MCP; no observation settles the ops journal or grants custody.

The [native contract](../homelab-run-agent/README.md) specifies request encoding,
canonical hashing, exact-base/objective checks and deployment host/worker pins.
`start_run` adds required `worker_id` and `objective_sha256` fields; the full
request hash also binds the attempt parsed from the canonical W5 key. The
production adapter requires the X1 pins and X2 creation evidence before intent/SSH. VM101 starts are explicitly
refused even with a fake executor; snapshot/rollback tools grant no start bypass.

The SSH subprocess has only `PATH` and `LANG`. It ignores ambient SSH config,
requires strict host-key verification, and disables forwarding, local commands,
proxies and connection sharing. Deployment host entries must therefore work
without user SSH config aliases or proxy directives. Commands are bounded by
the caller deadline and a 30-second maximum, plus a one-second pipe-drain bound;
transport errors expose no raw stderr. None of this proves installed sshd
forced-command enforcement or live authentication.

X1 supplies six required private paths: `HOMELAB_OPS_MCP_WORKER_HOSTS_FILE`,
`HOMELAB_OPS_MCP_SSH_KNOWN_HOSTS_FILE`, `HOMELAB_OPS_MCP_SSH_IDENTITY_FILE`,
`HOMELAB_OPS_MCP_SSH_LOGIN_FILE`, `HOMELAB_OPS_MCP_PVE_CA_FILE` and
`HOMELAB_OPS_MCP_CUSTODY_ROOT`. The [exact formats and validation rules](../../deploy/hermes/README.md#direct-ssh-enrollment-and-prepared-worker-paths)
require private 0600 files, a disjoint 0700 custody directory, root/service-account
ownership throughout the ancestry and no symlink traversal. Writable ancestors
require both trusted ownership and the sticky bit. SSH paths reject dollar, tilde
and percent expansion. `ConfigError` refusals contain no values and
occur before audit IO or stdio serving. This is source/fake configuration support,
not deployment or enrollment acceptance.

The production HTTP adapter receives the slot map and a private CA pool. Its
transport ignores proxy environment variables and system TLS roots. ForcedSSH
retains an unexported trust-options struct and applies pinned known_hosts,
identity and login to every native command. It creates private
copies at executor startup, supplies only their generated paths to OpenSSH, and
rechecks source and copy identities/digests before every command. The production
HTTP adapter also rechecks the original inputs before using its in-memory CA and
binding snapshots. Normal executor shutdown removes its copies. A fully configured custody root opens the Linux durable storage adapter. Its
receipt, verified against the original native result, is required for settlement. Bare destinations must pass `validWorkerHost`; `<user>@host` is
rejected, and the separate login file supplies `-l`.

Repository source acquisition remains separate: `start_run.repo` denotes a
prepared worker-side worktree, not a repository URL or the MCP process's local
cwd. The Hermes preparation notes retain the operator/W4 gates. VM101 remains
disabled in templates. X5 opens only the source paths described here; installed
authentication, service isolation and live acceptance remain unproven. Neither successful file validation nor an identity file's presence proves
that OpenSSH can authenticate with it or that sshd enforces the forced command.

The remaining contract gaps are explicit:

| Required semantic | P3 source contract and remaining gate |
| --- | --- |
| Run/card/attempt/host/worker/worktree/harness/base/objective binding | Native v1 persists the complete immutable request and hash, verifies the configured worker/host, exact HEAD and objective bytes before launch, and supplies those bytes as the prompt. Installed preparation and authenticated platform enrollment remain open. |
| Version compatibility | Every command and observation requires protocol v1. Old/incompatible peers refuse without launch. The private record `Version` remains a distinct optimistic write counter; no automatic migration is provided. |
| Native events in MCP | Verified native attempt/hash/version and sequence are preserved. Kind/state map to MCP enums while `native_kind` and `native_state` retain the source values. Counter overflow, cross-request streams and terminal events without quiescence are refused. |
| Lost reply and restart | A hermetic test-only submission persists shared ops intent before one real P3 start, drops its reply, and restarts both sides. Reconciliation reads the real record and retains UNKNOWN/reservation, including missing/corrupt/cross-run/terminal cases; exactly one fake tmux launch occurs. X5 uses the guarded production adapter with the same one-submission contract; independent custody is required for settlement. |
| Results and cleanup | Native collect seals a bounded self-contained bundle, including base objects, after validating the recorded branch. Repeated collection uses verified sealed bytes, independent of later source changes/loss. A bounded digest-pinned binary verb supplies production chunks. Native worktree leases remain held. X5 verifies custody in the separate durable root and journals its keyed receipt before ops reservation release; live storage and cleanup acceptance remain gated. |
| Quiescence, cancellation and limits | W3 binds deployment-owned wall and hard per-file write budgets into the request. Native cancellation has durable intent/readback; late workers cannot launch, and loss of supervisor proof retains UNKNOWN. Production ops cancellation requires the bound receipt plus quiescence, with one submission across lost reply/restart. Native leases remain held. Cancellation without a collectable result remains unsettled; installed guest resource enforcement is unverified. |
| Credentials and diagnostics | SSH receives no ambient provider secrets. P3 helper environments and public output have native tests; P3 intentionally passes selected provider credentials to its selected harness. This is not a claim that the entire worker environment is credential-free or that accounts are isolated. Harness text is discarded by P3 and only counters/status are exposed. |

The comparison is against this tree's `runner.go`, `output.go` and
`supervisor_linux.go`, exercised through the actual built runner with synthetic
SSH/tmux/harness fixtures. Source/native fixtures do not establish deployment acceptance. No live SSH/PVE, installed
artifact identity, token ACL, authentication, account isolation, deployment,
live budget enforcement or successful end-to-end execution acceptance is claimed.

W3 requires `HOMELAB_OPS_MCP_RUN_RUNTIME_SECONDS` (1–86400) and
`HOMELAB_OPS_MCP_RUN_FILE_SIZE_BYTES` (1048576–1073741824). Tool callers cannot
select these values. Ops pins the deployment values before intent; changing a
budget on retry conflicts with the existing run. Restart uses the recorded
request and original creation deadline, never a fresh allowance. Pre-W3
requests without budgets are refused. See the [native contract](../homelab-run-agent/README.md)
for admission barriers, cancellation receipts and the per-file limit's scope.

## Run tail replies

For a compatible executor, successful `tail_run` replies contain only `run_id`, `events`, `event_count`
and `truncated`. `events` contains structured status records from a closed
schema, with these fields:

| Field | Accepted values |
| --- | --- |
| `type` | `status`, `progress`, `exit` |
| `run_id` | A valid identifier matching the requested run |
| `attempt` | A positive integer |
| `state` | `running`, `done`, `failed`, `canceled`, `unknown` |
| `exit_status` | Optional integer from -1 through 255 |
| `byte_count`, `line_count` | Non-negative cumulative raw-output counts; harness text is discarded |
| `timestamp` | A valid UTC timestamp in `YYYY-MM-DDTHH:MM:SS[.fraction]Z` form, with 1–9 fractional digits when present |
| `outcome_uncertain`, `truncated` | Native uncertainty and raw-output truncation booleans |
| `protocol_version`, `request_hash`, `sequence` | Verified native version, full request SHA-256 and original sequence |
| `native_kind`, `native_state` | Original native enum values, preserved alongside MCP type/state |
| `quiescent`, `live_processes` | Native process evidence; terminal state requires quiescence and zero live processes |
| `window_truncated` | Optional boolean marking events omitted by reply count/byte limits; independent of source truncation |

Unknown fields are discarded. Records with duplicate keys, missing required
fields, malformed known fields, trailing content or more than 4096 bytes are
discarded. Raw worker logs are never returned to the caller; the reply does not
depend on redacting credentials from a raw text stream. The production adapter strictly validates the native schema before this
projection; malformed native records fail the entire request. P3 discards raw harness text instead of retaining
a raw worker log.

`lines` defaults to 50, must be positive and is capped at 200. The reply retains
the last requested number of accepted events; `event_count` is their count.
`truncated` is true if any accepted event reports truncation or accepted events
were dropped to meet the count or byte limit. The native adapter also bounds
the projected window below 65536 bytes and preserves the original sequences. Records totaling more than 65536 bytes cause
an outcome-uncertain error. These observations never settle a journal operation.

The contract is implemented in `internal/opsmcp/status_events.go` and
`internal/opsmcp/server.go`.

## Durable attempts (journal v3)

Every ops step key is exactly `card:attempt:N:step` (N starts at 1, no leading
zeroes); the journal stores N explicitly and validates it against the key.
Legacy keys and journals are refused without migration. Cancel/collect keys must
match the exact pinned run's attempt. Requeue and UNKNOWN retain the original key,
request and deterministic run ID. Each later attempt gets a distinct ID by hashing
its complete request including the numbered key.

New create/start calls are blocked journal-wide while any operation is UNKNOWN or
any run lacks authoritative terminal confirmation AND independent durable result
custody. This conservative v1 policy prevents replacement-card/host bypass; it is
not a scheduler or a maintenance gate. `AttemptSettler` supplies trusted custody
evidence; production requires a verified durable receipt. Terminal-only
`Released` metadata never authorizes a second attempt. The trust, creation, UNKNOWN and lease fences remain intact.

V1 explicitly refuses `reuse_worker` / `switch_harness` tools and reuse/switching
options. A new attempt may choose a different harness only after settlement, on a
fresh worker. Earlier attempt workers must be destroyed before creating the next
one for that card. Previously pinned hosts cannot be reused; the native request now
binds the configured host and worker ID, and W4a carries the exact VMID/host/fingerprint
binding, while authenticated host-generation/enrollment proof remains pending.
No idle timeout grants reuse or cleanup authority.

## Independent custody and retained leases

Finished, collected and authorized-to-release remain separate evidence.
`resultcustody.Receipt` binds card, attempt, run, request hash, collect key,
terminal status, base, result, SHA-256 and byte length. Its reference is a digest,
not a signature. Settlement revalidates independent bytes even after worker loss.

The production `DurableFilesystem` uses the X1-pinned, disjoint 0700 custody root.
It opens components relative to directory descriptors without following symlinks,
checks root identity and private member modes, and serializes writers using a
root-directory flock. Each SHA-256 key directory durably reserves one transfer.
Files are 0600; bundles are named by their SHA-256. Writes stage to exclusive
`.pending` files, fsync bytes, atomically rename without overwrite, then fsync the
directory. The receipt publishes last, after verification. Failed files and
incomplete keys remain as evidence. The fixed 1 GiB reservation quota allows at
most 16 keys, charging each attempted key 64 MiB including incomplete transfers;
there is no automatic deletion, compaction or quota bypass.

Native collect is submitted once. Bundle reads use at most 32 KiB per SSH call,
a 64 MiB total byte cap, a 30-second per-call bound and a 30-second whole chunk
transfer deadline. The full retention operation has a 60-second deadline. A
self-contained bundle must include both base and result objects. Verification
checks exact digest/size, one safe branch ref naming the result, no prerequisites,
base/result commit existence, descendant ancestry and strict Git object integrity
in an empty private bare repository. No checkout, remote fetch, peer configuration,
template, hook or alternate is executed/imported. Reads repeat verification.

A durable `.retain` marker precedes collect and chunk reads. Lost collect replies,
missing chunks, crashes or missing receipts stay UNKNOWN. A lost acknowledgement
with a complete independent receipt is reconciled by reading it; transfer is never
repeated. Preserve `.start`, `.cancel`, `.collect`, `.collection`, `.retain`, request
pins, journal/witness and the entire custody root together during recovery.

Cancelled runs, budget-expired runs and quiescent pre-launch failures with no
result return `ErrResultUnavailable` from retain/collect. Their terminal evidence
is journaled, capacity and native leases stay held, and every new create/start
remains blocked. Ambiguous pre-launch outcomes remain UNKNOWN instead. Follow the
[X5 operator hold procedure and failure matrix](../../docs/migration/x5-production-custody-2026-10-26.md).
No empty result, synthetic receipt, new card or new key resolves this block.

Native worktree lease release remains an unconditional no-op. X5 introduces no
release/destroy tool, automatic cleanup, VM101 access, switching or W7 recovery
bypass. Existing worker destruction still requires its original guarded custody
and platform receipts plus separate operational authorization; W5 requires that
cleanup before a subsequent attempt uses a fresh worker. Source/fake validation
is not live storage, authentication, power-loss or release acceptance.
