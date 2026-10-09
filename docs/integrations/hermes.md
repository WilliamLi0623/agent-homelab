# Hermes integration (MCP gateway client)

Hermes is an interaction and delegation layer above the Controller. It reaches the
Controller only through the existing MCP gateway (`cmd/mcp-gateway`), with its own named
gateway principal, a server-enforced tool allowlist and read-only tool annotations. The
Controller stays the only authority for task state, routing, capacity and recovery. See
`docs/migration/hermes-interaction-assessment-2026-10-09.md` (corrections C1, C2, C5).

## Topology

```text
Hermes operator guest  ->  MCP gateway (private address, port 8090)  ->  Controller store / Controller API
        (only route)            named principal "hermes"
```

- The operator guest reaches the **gateway port only**. It must never have a network path
  to the Controller port: ordinary Controller `/v1` routes have no request
  authentication, so network placement is their only protection (blocker B17,
  assessment section 9). A host firewall on the Controller guest restricts the Controller
  port (applied 2026-10-09 per the orchestrator's task record; the rules are not in this
  repository and this pass did not verify them from the Hermes guest). The design for
  Controller request authentication is
  `docs/migration/controller-request-auth-design-2026-10-09.md`; it is design only and
  not implemented. Do not start the Hermes parallel run (phase H4) until the path is
  proven closed from the guest.
- The guest holds one credential for this integration: the Hermes gateway token. It holds
  no Controller, Proxmox, Kubernetes, Session or recovery-operator credential.
- The gateway listens on loopback by default. Reaching it from another guest needs a
  private, non-wildcard `MCP_GATEWAY_LISTEN` address (the gateway refuses `0.0.0.0`,
  `::` and `*`) and a firewall rule that admits only the operator guest. The bearer token
  is sent in a header, so place TLS in front of the gateway or keep the path on a
  trusted private segment.

## Principals

Without `MCP_GATEWAY_PRINCIPALS_FILE` the gateway behaves exactly as before: the single
`MCP_GATEWAY_TOKEN` is one principal named `default` that may use every tool. The shared
token stays required when a principals file is used.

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

`tools/list` carries MCP 2025-06-18 annotations on every tool. Hermes uses
`readOnlyHint` to auto-allow reads and to ask approval for everything else.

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

## Hermes configuration

Put the token in the Hermes profile's private `.env` (variable name
`CODEX_GATEWAY_HERMES_TOKEN`) and reference it; do not write it into `config.yaml`. An
unset variable in `headers` makes Hermes fail the connection closed.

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

- `trust: untrusted` makes every tool without `readOnlyHint: true` require approval, and
  only read-only calls are replayed after a transport session expires; a write returns
  `outcome_uncertain` and must be checked with `get_task` / `get_task_events`, never
  repeated blindly (an `UNKNOWN` outcome is not permission to replay a mutation).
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
network isolation; those are the phase H2 and H4 acceptance checks.
