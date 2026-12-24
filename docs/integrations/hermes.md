# Hermes integration

> **Live deployment status (2026-12-19):** Hermes (`hermes-gateway` on `<hermes-guest>`) is **actively connected** to the Controller over private authenticated TLS MCP (`https://<controller-guest>:8090/mcp`, 9-tool allowlist: `submit_task`, `start_attempt`, `dispatch_task`, `cancel_task`, `get_task`, `get_task_by_idempotency_key`, `list_tasks`, `list_task_attempts`, `get_task_events`, `model_profile: "worker"`). `kanban.default_assignee: default`, `kanban.review_dispatch: false`, and the `SOUL.md` Kanban card -> Controller dispatch protocol are live; `tools/ops/homelab-kanban-bridge.py` (`deploy/hermes/homelab-kanban-bridge.{service,timer}`, 15s poll) back-syncs settled states into Hermes Kanban (`review` on `SUCCEEDED`, `blocked` + linked D40 retry card via `tools/ops/hermes-failure-retry-card.py` on `FAILED`/`CANCELLED`, strictly refusing auto-retry on `UNKNOWN`) and delivers escaped HTML Telegram notifications. The bridge learns of a new attempt only from the task state in `list_tasks`: a retry that starts and settles between two polls, or while the bridge is stopped, in the state already recorded for the task is not reported. A Controller task gets at most one retry card: when a later attempt of the same task fails, the bridge names the card that already holds the retry key and creates no other. The Controller executes jobs in `k3s-pod` mode with Kueue admission on `<k3s-worker-vm>`, custody results live under managed Git custody on `<controller-guest>`, and the read-only task console + Prometheus/Grafana monitoring are operational. See [Current state](../CURRENT_STATE.md) and [Monitoring](../../deploy/monitoring/README.md) for current operational details; sections below are kept as historical design and B17 remediation reference.

[D40](../design/controller-kanban-boundary-owner-decision-20261110.md) keeps
scheduling and card control in Hermes Kanban and assigns execution to the
Controller through the MCP gateway. See the
[draft card-to-task mapping](../design/hermes-controller-card-task-mapping.md)
for the original gateway contract and connection gates.

## Superseded D38 guest roles

The following worker path and templates are frozen and preserved. W12 live
steps are on hold.

Under the no-Controller decision recorded as D38, guest `<hermes-guest>` additionally runs the
Hermes Kanban dispatcher and one local stdio MCP server. Hermes reaches worker
operations through the `homelab-ops-mcp` tools and `homelab-run-agent` forced command;
it does not call Proxmox or K3s directly. The platform boundary enforces access. These
are selected roles, not a claim that guest configuration, tools or deployment are
complete.

The profile responsibilities are:

| Profile | Responsibility | Model / limits |
| --- | --- | --- |
| `planner` | Plan work and handle exceptions; unavailable planning blocks cards. | Claude planner profile. GLM does not plan around a missing Claude planner. |
| `scheduler` | Apply routine scheduling decisions to Kanban cards and choose worker profile/harness. | GLM 5.3 Flash. |
| `runner` | Perform one dispatched card through the authorized MCP and forced-command runner path. | GLM 5.3 Flash; no direct Proxmox/K3s access. |
| `vm101-runner` | Run a task assigned to the special VM101 runner slot. | GLM 5.3 Flash; VM101 remains a special runner, not a general cleanup target. |

Guest `<hermes-guest>` still has no terminal, code-execution, browser or coding-CLI toolsets, no
Proxmox root access and no generic shell key. Documentation examples use `192.0.2.0/24`,
`example.invalid`, `pve-node` and `<pve-ssh-alias>`; real deployment values belong in
configuration. The [template guide](../../deploy/hermes/README.md) contains the
profile/MCP configuration, Shape B same-card escalation contract and pinned
capability evidence. Its resolver, launcher, hook/cron/plugin and isolation gates
remain open. The frozen Ops server has a guarded native start path with full
request binding, projects versioned native events and verifies independent
custody receipts for settlement. Direct calls to the exported `ForcedSSH`
adapter refuse execution. See the
[ops integration contract](../../cmd/homelab-ops-mcp/README.md#p3-integration-and-production-custody-x5).
Installed Hermes remains unverified. See the
[offline preflight](../provisioning/prerequisites.md) for configuration checks
and [current state](../CURRENT_STATE.md) for open operational gates.

## Superseded Hermes-to-Controller integration notes

The material below preserves the pre-Kanban Hermes client design for reference.
Its allowlist, client configuration, replay instructions and H4 probes are
superseded as integration guidance. The D40 mapping draft requires read-only
reconciliation for ambiguous writes and tracks the necessary gateway gaps.

Hermes is an interaction and delegation layer above the Controller. It is meant to reach
the Controller only through the existing MCP gateway (`cmd/mcp-gateway`), with its own
named gateway principal, a server-enforced tool allowlist and read-only tool annotations
(the gateway side is verified in code; the live guest's network path and credentials
were not verified by the P30 pass). The
Controller stays the only authority for task state, routing, capacity and recovery. See
`docs/migration/hermes-interaction-assessment-2026-10-09.md` (corrections C1, C2, C5).

## Topology

```text
Hermes operator guest  ->  MCP gateway (private address, port 8090)  ->  Controller store / Controller API
        (only route)            named principal "hermes"
```

- The operator guest must reach the **gateway port only**. It must never have a network
  path to the Controller port, and is never a host admitted to it (admitting it would let
  it bypass the gateway's principal and tool allowlist): ordinary Controller `/v1` routes have no request
  authentication, so network placement is their only protection (blocker B17,
  assessment section 9). A host firewall on the Controller guest restricts the Controller
  port (applied 2026-10-09 per the orchestrator's task record; the rules are not in this
  repository and this pass did not verify them from the Hermes guest). The design for
  Controller request authentication is
  `docs/migration/controller-request-auth-design-2026-10-09.md`; it is design only and
  not implemented. Do not start the Hermes parallel run (phase H4) until the path is
  proven closed from the guest.
- Required configuration (not verified on the live guest): the guest holds one credential
  for this integration, the Hermes gateway token, and no Controller, Proxmox, Kubernetes,
  Session or recovery-operator credential.
- The gateway listens on loopback by default. Reaching it from another guest needs a
  private, non-wildcard `MCP_GATEWAY_LISTEN` address (the gateway refuses `0.0.0.0`,
  `::` and `*`) and a firewall rule that admits only the operator guest. The bearer token
  is sent in a header, so place TLS in front of the gateway or keep the path on a
  trusted private segment.

## Principals

Without `MCP_GATEWAY_PRINCIPALS_FILE` the gateway behaves exactly as before: the single
`MCP_GATEWAY_TOKEN` is one principal named `default` that may use every tool. The shared
token stays required when a principals file is used, and it still authenticates as
`default` with every tool (`cmd/mcp-gateway/main.go:204-213`). Never give Hermes the
shared token.

`MCP_GATEWAY_PRINCIPALS_FILE` points to a JSON list. Each entry holds the principal name,
the hex SHA-256 of its token (never the token) and the tools it may use:

```json
[
  {
    "name": "hermes",
    "token_sha256": "<64-hex-characters-sha256-of-the-hermes-token>",
    "tools": [
      "get_task",
      "list_tasks",
      "get_task_events",
      "submit_task",
      "send_message",
      "continue_task",
      "cancel_task",
      "retry_task"
    ]
  }
]
```

Compute the hash on the machine that generated the token, without writing the token to
shell history or a file:

```sh
printf %s "$TOKEN" | sha256sum | cut -d' ' -f1
```

The gateway refuses to start when any of these holds:

- the file is not a regular file (a FIFO or device is refused immediately, never opened
  for reading), the path itself is a symlink (give the real path), or its mode is wider
  than `0640` (use `0640` or `0600`, for example owner `root`, group `codex-mcp`);
- the list is empty, a name is empty, repeated, not `[A-Za-z0-9._-]{1,64}`, or `default`;
- a hash is missing, not exactly 64 hex characters, repeated, or the hash of
  `MCP_GATEWAY_TOKEN`;
- a hash is that of an empty or whitespace-only token: the empty string (what the command
  below prints when `$TOKEN` is unset), or any one- or two-character whitespace string
  such as `"\n"` (what `echo "$TOKEN" | sha256sum` prints). Check that `$TOKEN` is set
  before hashing. Longer whitespace-only tokens are not enumerated, but cannot
  authenticate either (see below);
- `MCP_GATEWAY_TOKEN` is empty after trimming whitespace (leading and trailing Unicode
  whitespace is trimmed from the configured token and from the presented credential
  alike);
- `tools` is empty, repeats a tool, or names a tool that is not in the gateway's tool table;
- the file has unknown fields or more than one JSON value.

The file is read once at start; change principals by editing the file and restarting the
gateway. Set `MCP_GATEWAY_PRINCIPALS_FILE` in the existing `EnvironmentFile`
(`/etc/codex/mcp-gateway.env`); the systemd unit needs no change, and the unit's
`codex-mcp` user only needs read access to the file.

### Enforcement and audit

- Authentication runs before the request body is parsed, so it applies to every `POST`,
  notifications included (`internal/mcp/transport.go:131-145`).
- `tools/list` returns only the principal's tools.
- `tools/call` for any other name returns the JSON-RPC error `-32001 Tool not permitted`,
  identical for existing and non-existing tools, before any store or Controller code runs.
- A credential that is empty after trimming (nothing, spaces, tabs, or Unicode whitespace
  such as U+00A0, U+2003 or U+3000) is refused before any comparison, whatever the
  configured hashes are.
- A missing, malformed or unknown credential gets the same `401` body as before; it never
  says which part failed. Tokens are compared in constant time through their SHA-256.
- Each `tools/call` writes one log line with the principal name, tool name and outcome
  (`ok`, `denied` or `error`), for example
  `mcp tools/call principal=hermes tool="get_task" outcome=ok`. Tokens, hashes,
  arguments and objective text are never logged.

### Tool annotations

`tools/list` carries MCP 2025-06-18 annotations on every tool (server side,
verified: `internal/mcp/server.go:39-58`). The intended Hermes behavior is to use
`readOnlyHint` to auto-allow reads and ask approval for everything else; that is
**unverified client behavior** (no Hermes client code or receipt is in this
repository; it is a phase H2/H4 acceptance check). Only the server-side
allowlist described above is enforced by this repository.

| Tool | readOnlyHint | idempotentHint |
| --- | --- | --- |
| `get_task`, `list_tasks`, `get_task_events` | true | true |
| `submit_task`, `continue_task` | false | true |
| `send_message`, `cancel_task`, `retry_task`, `start_attempt`, `dispatch_task` | false | false |

`destructiveHint` and `openWorldHint` are `false` on every tool (none deletes data or
reaches outside the Controller) and are always sent explicitly, because the MCP default
for both is `true`.

### What the principal does not give you

- The principal limits which gateway tools Hermes may call; it is not Controller
  authentication. `submit_task`, `send_message`, `cancel_task` and the three read tools
  read or write the Controller SQLite file directly, so the Controller's HTTP layer never
  sees them (`internal/mcp/server.go:213-392`). `continue_task` and, from H4,
  `start_attempt` and `dispatch_task` reach the Controller as the gateway itself, with the
  single `MCP_GATEWAY_CONTROLLER_TOKEN` (ignored by ordinary Controller routes), so
  Controller-side logs cannot tell Hermes from another gateway client. Gateway log lines
  carry the principal name.
- `retry_task` goes through the Controller only when `MCP_GATEWAY_CONTROLLER_URL` is set;
  `cancel_task` records `CANCELLED` and a `task.cancelled` event and, in the code read for
  this pass, does not stop a running Job or release its worker
  (`internal/store/tasks.go:94-124`). After a cancel, read `get_task_events` and leave
  worker state to the operator recovery runbook.
- Hermes stays an interaction layer: it never becomes an authority for task state,
  routing, capacity or recovery (`docs/migration/hermes-interaction-assessment-2026-10-09.md`).

## Hermes configuration (proposed; client behavior unverified)

Everything in this section describes how the Hermes client is meant to behave and
should be configured. None of it has been verified against a Hermes client in this
repository: the gateway's tests prove the gateway side only (authentication,
allowlist, annotations, audit), not approvals, replay or environment-variable
handling. Treat the client statements as proposed until the H2/H4 receipts exist.

Put the token in the Hermes profile's private `.env` (variable name
`CODEX_GATEWAY_HERMES_TOKEN`) and reference it; do not write it into `config.yaml`.
Hermes is expected to fail the connection closed on an unset variable in `headers`
(unverified client behavior; confirm in H2 before relying on it).

```yaml
mcp_servers:
  codex_controller:
    url: "https://gateway.example.invalid/mcp"
    headers:
      Authorization: "Bearer ${CODEX_GATEWAY_HERMES_TOKEN}"
    trust: untrusted
    tools:
      include:
        - get_task
        - list_tasks
        - get_task_events
        - submit_task
        - send_message
        - continue_task
        - cancel_task
        - retry_task
      resources: false
      prompts: false
```

- `trust: untrusted` is expected to make every tool without `readOnlyHint: true` require
  approval, to replay only read-only calls after a transport session expires, and to
  return `outcome_uncertain` for a write. **These are UNVERIFIED Hermes client
  behaviors** taken from Hermes documentation (assessment correction C1); this
  repository has no client implementation or receipt for them. Whatever the client does,
  an `UNKNOWN` or uncertain outcome is never permission to replay a mutation, and the
  readback differs by tool:
  - `submit_task`: repeat with the same `idempotency_key`; the existing task is returned.
  - `continue_task`: `get_task` and `get_task_events` cannot show delivery state (events
    carry only ID, type and time, and the continuation state is updated without an
    event). The only readback is to repeat the call with the exact original `task_id`,
    `attempt_id`, `body` and `idempotency_key`; a stored request returns its record and
    state without calling the worker again
    (`internal/store/continuations.go:56-73,148-154`). There is no continuation
    settlement, so an unresolved `UNKNOWN` stays open for operator escalation. Never
    send a new key. Known limitation on main: one `continue_task` currently records two
    continuations and two user messages (`internal/mcp/controller_client.go:92-96`;
    see "Interacting with Codex after dispatch" in [operations](../operations.md)); readback does not repair or add to that.
  - `cancel_task`, `retry_task`: read `get_task` for the task state; neither reports
    worker state.
- `include` is a convenience, not the control: the gateway principal above enforces the
  same list even if this client configuration is wrong or changed. Keep the two lists
  identical.
- `start_attempt` and `dispatch_task` are **not** in the Hermes principal or `include`
  list. They are added in phase H4 only, as a deliberate change to both lists after the
  gateway-to-Controller path has been proven.
- Recovery, release reconcile, routing-state and Session operations are not MCP tools and
  stay with the operator runbook.

## Verifying a deployment

With the Hermes token in `$TOKEN` on the operator guest, listing should show exactly the
eight tools and a wrong token should give a bare `401`:

```sh
curl -sS -X POST https://gateway.example.invalid/mcp \
  -H "Authorization: Bearer $TOKEN" -H 'Content-Type: application/json' \
  -d '{"jsonrpc":"2.0","id":1,"method":"tools/list","params":{}}'
```

A passing probe or an HTTP 200 does not by itself prove approvals, replay behavior or
network isolation; those are the phase H2 and H4 acceptance checks, and until their
receipts exist the Hermes client behavior in this document is unverified. The probe
verifies only the gateway's authentication and tool list.
