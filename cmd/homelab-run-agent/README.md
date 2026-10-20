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

Compatibility is exact v1 client ↔ v1 runner only. New-to-old requests are
refused by the old parser's unknown flags; old-to-new requests are refused for
missing version/binding. Test-only real-binary fixtures exercise this exchange
without opening the production mutation fence. No installed-peer negotiation,
upgrade, rollback, PVE access, live SSH or production activation is claimed.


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
source-only filesystem custody fake and ops receipt checks are documented in the
[ops contract](../homelab-ops-mcp/README.md#w2-independent-custody-contract-source-and-fakes-only).
Production SSH start/collection/settlement remains fenced. Storage/trust choice,
installed binary confinement and whole-chain independent review remain open.
