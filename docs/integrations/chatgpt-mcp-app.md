# ChatGPT MCP app integration

> **Status: frozen Controller integration.** Superseded by the
> [D38 architecture](../architecture.md) and [Hermes templates](../../deploy/hermes/README.md).
> This retained tunnel/gateway guide is not a supported entry point for new setups;
> no live retirement or replacement acceptance is established here.

This integration provides a ChatGPT-facing view over the existing Controller;
it does not restore WebCodex and does not move scheduling into ChatGPT.

Status: the Hermes assessment's decision table records retiring this ChatGPT tunnel
entry as Approved, executed only after the Hermes parallel run (H4) passes, so the
current entry is not removed before its replacement works (`docs/migration/hermes-interaction-assessment-2026-10-09.md`,
decision H-D4, phase H5). Until then it stays as documented here.

```text
ChatGPT custom MCP app
        -> Secure MCP Tunnel
        -> 127.0.0.1:8090 codex-mcp-gateway
        -> Controller SQLite / Controller API
        -> K3s and Proxmox execution
```

## Prerequisites

1. Install and configure `codex-mcp-gateway` on the private Controller host.
2. Keep `MCP_GATEWAY_DATABASE` pointed at the authoritative Controller database.
3. Set `MCP_GATEWAY_CONTROLLER_URL` to the existing private Controller URL
   when write-through dispatch/continuation is required. `MCP_GATEWAY_CONTROLLER_TOKEN`
   is optional and is sent as a bearer header, but ordinary Controller routes do not
   check it today (finding B17; `docs/security.md`), so setting it adds no protection
   until Controller request authentication is implemented.
4. Generate a separate high-entropy `MCP_GATEWAY_TOKEN`; never reuse a Proxmox,
   Kubernetes, CCH, GitHub, or OpenAI credential.
5. Keep the gateway on loopback (its default, `127.0.0.1:8090`) and use an
   outbound Secure MCP Tunnel when ChatGPT must reach it. The tunnel runs from
   `deploy/systemd/codex-mcp-tunnel.service` (`tunnel-client run --profile
   codex-homelab-mcp`, settings in `/etc/codex/tunnel-client.env`, which must stay out of Git). Do not publish port 8090 directly.
6. Verify that the ChatGPT workspace/account has Developer Mode and custom MCP
   app support. Plan availability and write-action permissions are account and
   workspace policy, not something this repository can grant.

OpenAI documents custom MCP apps through the Apps SDK and Developer Mode. Write
actions are confirmation-gated, and private MCP servers can be connected through
the Secure MCP Tunnel without opening inbound network access:

- [Build with the Apps SDK](https://help.openai.com/en/articles/12515353-build-with-the-apps-sdk)
- [Developer mode and MCP apps in ChatGPT](https://help.openai.com/en/articles/12584461-developer-mode-and-mcp-apps-in-chatgpt)
- [Secure MCP Tunnel](https://developers.openai.com/api/docs/guides/secure-mcp-tunnels)

## Protocol and authentication

The gateway accepts bounded (1 MiB) JSON-RPC HTTP `POST` requests and supports
`initialize`, `tools/list`, `tools/call`, `ping`, and the
`notifications/initialized` notification (`internal/mcp/transport.go:176-243`).
Clients use the path `/mcp`, but the gateway does not check the path. Every
`POST`, notifications included, is authenticated before its body is read
(`internal/mcp/transport.go:131-145`) and must carry:

```text
Authorization: Bearer <MCP_GATEWAY_TOKEN>
Content-Type: application/json
```

The checked-in tool contract is
`docs/integrations/chatgpt-mcp-tool-contract.json`. Tool results are built from fixed task, attempt and event fields, and the
gateway adds no credentials or environment values to them; caller-supplied objective
and message text is returned as stored, and scrubbing of it was not verified.

## Tool usage

Typical flow (steps 1 and 2 are writes; steps 3 and 4 are read-only):

1. `submit_task` with repository, base ref, objective, and an idempotency key.
2. `start_attempt` with the returned task ID. `profile` is only a legacy worker-role
   marker (default `openai-primary`, which means the `worker` role). Only with
   `MCP_GATEWAY_CONTROLLER_URL` set does the Controller resolve and freeze the real
   route. Without it, `start_attempt` (and `retry_task`) write the attempt straight to
   SQLite with no frozen route, and a later dispatch returns `409 attempt has no frozen
   route snapshot` (`internal/mcp/server.go:238-246,336-340`; `internal/api/server.go:432-435`).
   Set the URL before creating executable attempts; enabling it later does not repair
   existing attempts.
3. `get_task` and `get_task_events` to observe durable state.
4. `list_tasks` to reconcile the task list after reconnecting.

The append-only `send_message` tool records a message for audit purposes. The
worker continuation path is `continue_task`, which additionally requires the
active attempt ID and a message idempotency key. A repeated key returns the
existing delivery record and never resends the message. Known limitation on main: one
MCP `continue_task` currently leaves two continuation records and two user messages,
because the gateway's Controller client posts `/turns` with a generated key
(`internal/mcp/controller_client.go:92-96`); see "Interacting with Codex after dispatch"
in [operations](../operations.md). A transport failure is
reported as `UNKNOWN`; it is not automatically replayed.

When `MCP_GATEWAY_CONTROLLER_URL` is configured, the gateway uses an HTTP adapter
to call the existing Controller dispatch, continuation, attempt and retry
endpoints (`internal/mcp/controller_client.go:42-109`). The adapter owns no
scheduler, task state, or execution handles; the Controller remains
authoritative. If the URL is omitted, `dispatch_task` and `continue_task` fail
closed. That is not a read-only mode: without the URL, `submit_task`,
`send_message`, `cancel_task`, `start_attempt` and `retry_task` still write the
Controller SQLite file directly; the attempts it creates have no frozen route and
cannot be dispatched later.

An error from `dispatch_task` may hide a created worker or Job, including an
`UNKNOWN` outcome. Non-2xx replies, transport failures, decode failures and invalid
dispatch responses become the generic MCP error `tool execution failed`
(`internal/mcp/controller_client.go:67-76,140-150`, `internal/mcp/transport.go:288`).
`dispatch_task` takes no idempotency key. Do not dispatch again from that error.
Use `get_task` to inspect the task, then the operator recovery runbook to inspect
attempt and recovery state; MCP has no tool for reading an attempt.

## Confirmation and recovery rules

- Treat `submit_task`, `start_attempt`, `dispatch_task`, `send_message`,
  `continue_task`, `cancel_task`, and `retry_task` as writes. `cancel_task`
  records `CANCELLED` and does not by itself stop a running worker.
- Show the target task ID, attempt ID, repository, and intended operation before
  a write confirmation.
- Never place a secret in tool arguments to make an operation work.
- If a tool returns `UNKNOWN`, do not retry the side-effecting request with a
  new key. `get_task_events` shows only event IDs, types and times, never a
  continuation's delivery state, so it cannot confirm or settle a
  `continue_task` outcome. The only readback is to repeat `continue_task` with
  the exact original `task_id`, `attempt_id`, `body` and `idempotency_key`: an
  already stored request returns its existing record (including `UNKNOWN`) and
  does not call the worker again (`internal/store/continuations.go:56-73,148-154`);
  a changed `body` under the same key is a conflict. There is no continuation
  settlement tool or route, so an unresolved `UNKNOWN` stays open for operator
  escalation.
- If the gateway is unavailable, use the self-hosted UI/BFF or the Controller REST
  API from loopback, the Controller guest or a host the owner has explicitly
  admitted. Do not expose the Controller or Proxmox API to ChatGPT.

## Local smoke probe

With the gateway running locally, this probes authentication and discovery
without creating a task:

```powershell
$body = '{"jsonrpc":"2.0","id":1,"method":"tools/list","params":{}}'
Invoke-RestMethod -Method Post -Uri http://127.0.0.1:8090/mcp `
  -Headers @{ Authorization = "Bearer $env:MCP_GATEWAY_TOKEN" } `
  -ContentType 'application/json' -Body $body
```

Do not paste the token into shell history or documentation.
