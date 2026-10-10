# V3 security model

The controller runtime uses a narrow Proxmox identity limited to dynamic VMIDs
3000–3899. It cannot modify protected LXCs, persistent guests, host network,
or host storage. Static migration uses separately protected administration
credentials. The VMID range is enforced in code (`cmd/controller/config.go:17-18`,
`internal/api/server.go:599` rejects release reconciliation VMIDs outside 3000–3899); the Proxmox
token privileges themselves are a deployment fact that source code cannot prove,
so this document does not claim they were re-checked.

The CC Hub key host, key path, and dashboard URL belong only in private runtime
configuration. The source file is root-owned `0600`; the dashboard is not
assumed to be the API Base URL. Bootstrap creates a scoped Kubernetes Secret
when a CC Hub ModelProfile needs it. Keys, OpenAI authentication, GitHub tokens,
Proxmox credentials, and private SSH keys are absent from Git, worker templates,
images, logs, and task worktrees. (Handling rules for private configuration are
policy; `bash scripts/check-public-hygiene.sh` enforces the Git part only.)

Every task has a clean worktree and attempt-specific `CODEX_HOME`. Windows is
limited to `C:\WebCodexWorkspace`; it is administration and recovery, not
heavy execution. (Policy statement, not checked against code.)

The K3s adapter binds every live operation to the durable task and attempt
identity. It checks Job labels before observation, messaging, result retrieval,
and cancellation; it also checks Pod labels and Job ownership before proxying a
message or result request (`internal/executor/k3s/kubernetes_runtime.go:427-477`; the callers are `Observe`, `SendMessage`, `Cancel` and `CollectResult` at lines 334-394).
During release, the Controller deletes the exact attempt Job and its Pods,
waits until both are absent, and only then removes the worker Node
(`internal/executor/k3s/node_lifecycle.go:107`,
`internal/orchestrator/release_operations.go:55-83`). The Controller polls
Proxmox for a bounded interval after Stop (30 seconds, 250 ms steps by default)
so status propagation does not turn a transient observation into an unsafe
replay (`internal/orchestrator/release_operations.go:102-141`). A timeout or
identity mismatch remains fail-closed and requires explicit reconciliation.

## Controller request authentication (finding B17)

Ordinary Controller routes have **no request authentication**: health, ready,
status, task create/list/read, messages, turns, events and the event stream,
attempts, dispatch, complete, cancel and retry
(`internal/api/server.go:244-260`). Anyone who can reach the Controller port
can read tasks and start work. The `Authorization` header that the MCP gateway
and the UI BFF send when `MCP_GATEWAY_CONTROLLER_TOKEN` or
`TASK_UI_CONTROLLER_TOKEN` is set is **not checked** by these routes.

Only these routes check a bearer token, each with its own credential
(`internal/api/server.go:261-265`):

| Routes | Credential | Behavior when unconfigured |
| --- | --- | --- |
| task and release recovery (`.../reconcile`, `.../release/reconcile`, `.../recovery`) | `CODEX_TASK_RECOVERY_OPERATOR_TOKEN` | `503` fail-closed |
| `/internal/v1/session-runtimes/...` | `CODEX_SESSION_OPERATOR_TOKEN` | routes absent |
| `POST /internal/v1/routing-state` | `CODEX_ROUTING_STATE_TOKEN` (at least 32 characters) | route absent |

Current mitigation: network placement, plus a host firewall on the Controller
guest that restricts port 18080 (applied 2026-10-09 per the orchestrator's
task record). The rules, their persistence across reboot and the deployed
binary identity are not reproduced in this repository and were not verified by
the documentation pass; treat them as reported, not proven.

The rule the firewall is meant to implement, stated as policy and not as a
description of what is currently configured: the Controller port admits
loopback and the Controller guest's own address only, plus any host the owner
explicitly adds (for example a separate gateway host, a BFF host or an operator
workstation). The Hermes operator guest is never one of them. Hermes reaches the
MCP gateway port only; because ordinary Controller routes have no request
authentication, any Hermes path to the Controller port would bypass the
gateway's named principal and tool allowlist (see
[Hermes](integrations/hermes.md)).

The design for named Controller service principals, scopes, rollout modes and
audit is `docs/migration/controller-request-auth-design-2026-10-09.md`. It is
design only; nothing in it is implemented, and the design lists open owner
questions (including that the MCP gateway's direct SQLite writes bypass any
Controller HTTP authentication).

## ChatGPT MCP app boundary

The optional ChatGPT interface uses the private MCP gateway and Secure MCP
Tunnel. The gateway has its own bearer token (`MCP_GATEWAY_TOKEN`), optionally
named per-client principals with tool allowlists
(`MCP_GATEWAY_PRINCIPALS_FILE`, see [Hermes](integrations/hermes.md)), and must
not receive Proxmox, Kubernetes, CCH, GitHub, or OpenAI credentials as tool
arguments. The systemd unit unsets those variables for the process
(`deploy/systemd/codex-mcp-gateway.service`).

The gateway is **not** read-only in general. It opens the Controller SQLite
file directly, so `submit_task`, `send_message` and `cancel_task` write the
store without the Controller HTTP layer, and `start_attempt` and `retry_task`
do too unless `MCP_GATEWAY_CONTROLLER_URL` is set (`internal/mcp/server.go:213-392`).
Without that URL only `dispatch_task` and `continue_task` fail closed, and attempts
created that way carry no frozen route, so a later dispatch returns `409`. With it,
dispatch, continuation, `start_attempt` and `retry_task` are forwarded to the
existing Controller HTTP API; the adapter may not open a second K3s/Proxmox
execution path or silently fall back to append-only `send_message`. The
forwarded requests carry `Authorization: Bearer $MCP_GATEWAY_CONTROLLER_TOKEN`
when set, but see the B17 section: ordinary Controller routes do not verify it.
