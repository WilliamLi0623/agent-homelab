# Native run contract v1

This source contract is for standard **LXC workers 3000–3899**. It does not
activate the ops start/settlement path or establish live guest isolation. VM101
run starts remain disabled. Preparation, custody, cancellation budgets and
installed authentication acceptance are separate gates.

Every forced command requires exactly `--protocol-version 1`. An unversioned
peer, another version or an unknown/duplicate flag is refused before intent or
launch. Read/cancel/collect commands use `--run-id`; start uses `--request` with
unpadded base64url JSON (at most 4096 decoded bytes). There is no fallback or
implicit migration of an old record. The JSON requires each of these exact keys
once, with no nulls, unknown fields or trailing value:

| Field | Meaning |
| --- | --- |
| `protocol_version` | Integer 1, distinct from the private record write counter |
| `run_id`, `card_id` | Immutable run and Kanban card identifiers |
| `attempt` | Positive W5 attempt number, at most 2147483647 |
| `host`, `worker_id` | Deployment-pinned SSH host identity and standard LXC worker ID |
| `worktree` | Exact canonical absolute existing worktree path under configured roots |
| `base` | Exact lowercase 40- or 64-digit commit hash; symbolic refs are refused |
| `objective_file` | Canonical relative regular-file path inside that worktree; no symlink components |
| `objective_sha256` | SHA-256 of the exact objective bytes |
| `harness` | `codex`, `claude-code` or `opencode` |
| `runtime_seconds` | Deployment-owned wall budget, integer 1–86400 |
| `file_size_bytes` | Deployment-owned hard per-file write limit, integer 1048576–1073741824 |

`internal/runcontract.Request` defines the canonical field order and JSON
serialization for the full SHA-256 `request_hash`. Public status and every
native event carry that hash, protocol version and the recorded attempt. Ops
compares them against its full pinned request, rather than filling missing
identity fields from local assumptions. Worktree paths, host names, objective
text and private process tokens are not exposed by public status/events.

The worker requires `HOMELAB_RUN_AGENT_HOST` and
`HOMELAB_RUN_AGENT_WORKER_ID` supplied by deployment configuration, in addition
to the existing state/roots/tmux configuration. These values must match the
request before intent and again in the worker. They are configuration pins,
not independently discovered or authenticated platform identity; trusted
host-key enrollment and worker preparation remain W4/W8 acceptance work.

Before intent, start verifies the branched worktree's HEAD and the objective
digest. Immediately before spawning the harness, the worker rechecks HEAD,
canonical worktree and objective bytes. The objective is nonempty UTF-8 without
NUL, bounded to 16 KiB, and those exact bytes become the prompt. A repeated run
ID must match the entire original request; it returns the existing record and
never launches again. Changed execution inputs conflict. A legacy or damaged
binding cannot launch through the internal worker entry point.

Public output remains a closed, count-only schema. Harness text is discarded,
including JSON that claims to be a status event. Events retain consecutive
native `sequence`, cumulative raw-byte/line counts, and source truncation.
Counters must fit signed 64-bit MCP fields; records are bounded to 4096 bytes
and the complete native log to 512 KiB. Old, malformed, duplicate-key,
cross-request and incompatible records fail closed. Terminal observations
require quiescence and zero live processes; missing proof projects uncertainty
and cannot authorize collection. Native bundle creation still establishes no
independent durable custody or cleanup permission.

Compatibility requires this exact v1 schema on both sides. Pre-W3 requests
without budgets and new requests sent to pre-W3 peers are refused; there is no
default budget or record upgrade. Test-only real-binary fixtures exercise this exchange
without opening the production mutation fence. No installed-peer negotiation,
upgrade, rollback, PVE access, live SSH or production activation is claimed.

## Cancellation and budgets (W3, source only)

Ops selects both budgets from deployment configuration, pins them in its journal
and includes them in the native request hash. The durable creation timestamp
starts the wall budget, including time awaiting worker admission. Restart never
renews it. The supervisor receives the absolute deadline and hard `RLIMIT_FSIZE`
before invoking the harness. That inherited hard limit bounds individual regular
files, not total disk usage, memory, CPU, process count or guest resources.
Kernel/cgroup policy and production budget selection remain owner gates.

Cancellation durably records `cancel_requested` and a deterministic
`cancel_receipt` bound to the request. The receipt proves intent only. Before
worker acknowledgement the run remains UNKNOWN; a late worker acknowledges
without executing the harness. A worker writes admission intent before spawning
and releases the supervisor's private admission pipe only after recording its
PID/start-time identity. Crash or lost reply never authorizes another launch.
The supervisor has its own deadline even if the worker is lost.

After spawn, terminal cancellation requires descendant quiescence using the
process group, pidfds and subreaper ancestry. The supervisor re-enumerates and
reaps until two empty descendant censuses are each backed by `wait4` returning
`ECHILD`; a zero return means children still exist and never authorizes proof.
Cancellation and worker budget expiry kill observed descendants while keeping
the supervisor alive to complete that proof. Cleanup timeout or incomplete
observations retain UNKNOWN with `quiescent=false`. If the supervisor disappears before
proof, an empty process scan cannot establish termination of detached children;
status remains UNKNOWN. Inherited output descriptors have bounded waits. The X5
ops server reconciles the original cancellation key and quiescence
receipt after reply loss, with one submission through its private production
adapter. Cancellation requires journaled intent and all X1 trust pins;
settlement additionally requires independently verified durable custody. Every
native lease stays held under W2, including
cancelled and expired runs; cancellation alone never establishes SETTLED.


## Retained bundle export (W2)

`collect` validates the finished, quiescent result against the recorded source
branch on its first export. It writes a self-contained Git bundle, including all
base objects, capped at 64 MiB, then verifies digest/size and importability in an
empty repository. The immutable descriptor is stored beside the bundle. Later
collection verifies those sealed bytes without depending on the source branch or
worktree. Changed source identity before sealing, incomplete exports, missing or
corrupted bytes and mismatched descriptors fail closed; exports are not rebuilt
over uncertain artifacts.

`bundle --protocol-version 1 --run-id <run-id> --offset 0 --size 1024 --sha256 <digest>`
is a distinct binary channel for a previously sealed bundle. Offset and size are
canonical decimal integers, size is 1–32768, and the window must lie within the
bundle. It requires the exact digest and verifies the retained bundle before
returning the requested bytes. There is no arbitrary path, shell or release
argument. `collect`, status and events remain structured metadata, without bundle
bytes or harness text. Bundle contents are result artifacts and must travel only
to the separately authorized custody boundary; they are not diagnostic logs.

Finished and locally exported do not establish independent custody. Native
worktree leases stay held; no release/acknowledgement verb is enabled. The
[ops custody contract](../homelab-ops-mcp/README.md#independent-custody-and-retained-leases)
describes X5's pinned Linux durable storage and verified receipts. Production
start requires all X1 pins and the same-attempt X2 creation receipt. Only the
journaled `retain_run` server path submits native collect and bounded bundle
reads; `collect_run` verifies existing independent custody. Exported `ForcedSSH`
methods refuse direct calls. Native leases remain held, including after verified
custody. Installed authentication/confinement, live storage acceptance and
whole-chain independent review remain open.
