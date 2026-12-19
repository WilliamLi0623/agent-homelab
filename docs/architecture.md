**English** · [简体中文](architecture.zh-CN.md) · [繁體中文](architecture.zh-TW.md) · [日本語](architecture.ja.md) · [한국어](architecture.ko.md)

# Architecture

## D40 direction (live baseline)

Hermes Kanban owns scheduling, card priority and control (`hermes-gateway` on
`<hermes-guest>`). The Controller (`<controller-guest>`) owns execution alone
and starts/cancels runs, observes progress, and collects verified Git bundle
custody. Hermes reaches the Controller at task level over an authenticated
private TLS MCP gateway (`https://<controller-guest>:8090/mcp`, 9-tool execution
allowlist including read-only `list_tasks`), while `homelab-kanban-bridge`
(`tools/ops/homelab-kanban-bridge.py`, `deploy/hermes/homelab-kanban-bridge.{service,timer}`,
15s interval) back-syncs settled states to Hermes Kanban (`review` on
`SUCCEEDED`, `blocked` + linked D40 retry card via
`tools/ops/hermes-failure-retry-card.py` on `FAILED`/`CANCELLED`, refusing
auto-retry on `UNKNOWN`) and delivers escaped HTML Telegram notifications. The
read-only task UI (`codex-task-ui-bff` + React SPA behind Cloudflare Access)
exposes status, single-fetch diffs, published PR links, keyboard navigation,
`RetryHandoffCard` (suppressed on `UNKNOWN`), and hardened security headers
without mutation access (PR #281). Live workers execute in
`CODEX_CAPACITY_MODE=k3s-pod` as short-lived, isolated Kubernetes Pods with
Kueue admission on a dedicated KVM K3s worker VM (with optional `gVisor`
`RuntimeClass` manifest `deploy/k3s/runtimeclass-gvisor.yaml` alongside default
`runc`); deterministic Git semantic failures settle as `ErrResultInvalid` to
release live custody reservations (PR #284). Operator host CLIs
(`cmd/codex-publish`, `cmd/codex-custody`) and `tools/ops/sync-homelab-repos.sh`
handle controlled branch/Draft-PR publication, mirror/image sync, and
quota/invariant/Prometheus textfile exports scraped by Prometheus +
Alertmanager + Grafana (`deploy/monitoring`). See
[Current state](CURRENT_STATE.md), the
[D40 decision](design/controller-kanban-boundary-owner-decision-20261110.md), and
[draft mapping](design/hermes-controller-card-task-mapping.md).

## Superseded documents

These pages describe the earlier Controller and Session deployment or its
security posture. They are kept for reference, each opens with a status banner,
and none is a guide for a new setup:

- the [deployment](deployment.md), [operations](operations.md) and
  [recovery](recovery.md) guides, the [security snapshot](security.md) and the
  [threat model](threat-model.md);
- the [ChatGPT MCP app integration](integrations/chatgpt-mcp-app.md), the
  [legacy section of the Hermes integration](integrations/hermes.md#superseded-hermes-to-controller-integration-notes)
  and the [self-hosted task UI](integrations/self-hosted-ui.md) apart from its
  [Cloudflare Access mode](integrations/self-hosted-ui.md#cloudflare-access-mode)
  section.

Preserved material from that deployment includes the Session UI
(`cmd/codex-session-ui`), the Session artifact installer
(`cmd/codex-artifact-install`), the service units in `deploy/systemd` and the
bootstrap scripts in `deploy/bootstrap`, including the V2 rebuild and V3
migration entry points.

## Frozen D38 worker path

The 2026-10-12/13 D38 decision assigned the responsibilities below. D40
superseded its execution path. The D38 worker path and W12 are frozen and
preserved. Ops MCP, the native run agent and offline scorer have source
implementations. Hermes configuration is still templates. Their presence does not establish installed enforcement or
end-to-end execution. See the [source overview](../README.md) and
[current state](CURRENT_STATE.md) for component status and acceptance gates.

| Responsibility | Owner | Boundary |
| --- | --- | --- |
| Schedule | Hermes Kanban with Hermes planner, scheduler/runner and `vm101-runner` profiles | Decompose and prioritize cards, choose harness and worker profile, and decide when to create, reuse or release an instance. GLM 5.3 Flash handles routine scheduling; planning and exception handling use the Claude planner profile. |
| Execute | `homelab-ops-mcp` tools and forced-command `homelab-run-agent` | The MCP tools provide the worker operations; the forced-command runner starts, cancels and collects runs. Worker instances use VMIDs 3000-3899; VM101 remains a special runner. |
| Enforce | Platform boundary | The codex-workers Proxmox pool and restricted token, tag checks, SSH forced commands, per-run isolation and deployment-configured limits constrain actions independently of agent prompts. Hermes does not call Proxmox or K3s directly. |

LXC210 and its database are preserved. Before connection, the designated D39
revival lane alone operates LXC210 and submits only its own test tasks.
On the frozen D38 worker path, settle UNKNOWN only from the original operation's
receipts and authoritative platform records, with the required guest/run and
custody observations. Matching tags alone cannot replace a missing lifecycle
receipt; uncertainty never permits repeating a submitted mutation. See the
[lifecycle contract](../cmd/homelab-ops-mcp/README.md#lxc-lifecycle-contract-w4a-source-and-fakes)
for per-step evidence requirements and [current state](CURRENT_STATE.md)
for D39 and D40 gates. The [Hermes template guide](../deploy/hermes/README.md) names the
pinned capability evidence, profile restrictions and outstanding live probes.

In the frozen D38 source, the Ops server starts native runs through a private
path that checks trust pins, the worker binding and the creation receipt before
recording durable intent and submitting. Direct calls to the exported
`ForcedSSH` adapter return `ErrUnsupportedRunContract` before transport.
The server binds observations to the full request and projects versioned native
events through `tail_run`. Native terminal observations alone cannot settle the
journal or authorize worker cleanup. Settlement requires verified independent
custody. See the [P3 integration contract](../cmd/homelab-ops-mcp/README.md#p3-integration-and-production-custody-x5).

The [offline preflight](provisioning/prerequisites.md) checks explicit artifact
manifests and bytes, and the [offline scorer](evals/noncontroller-scheduler/SCORING.md)
grades structured submitted results. Neither schedules work or proves live actions.
The [recovery contract](runbooks/noncontroller-recovery.md) keeps activation blocked
and all RC-1 through RC-7 acceptance cells open.

CI uses [trusted-actor worker gates](ci-runner-hardening.md), a status-only self-hosted
aggregate and [runner witness/egress/reset controls](runbooks/runner-reset-egress.md).
Source policy and reported hardening do not close A01/C-01 or prove runner isolation.

## Legacy V3 architecture and code snapshot

> **Status: historical V3 snapshot.** See the D40 direction above.
> Controller and agentd refuse startup by default; the owner's explicit break-glass
> is described in the [frozen disposition](migration/frozen-audit-disposition-2026-10-14.md#legacy-go-executable-guard-n02).
> The retained body below describes the old line, not a supported setup.

The controller decides **what** logical task happens. The model router decides **which** model handles an attempt. The execution broker is meant to decide **which execution class** applies (design intent: today every task is `dedicated-lxc` and the broker has no class selector). Capacity Manager creates and removes dynamic LXCs; K3s places Pods; Kueue later controls admission and quota. These responsibilities must remain separate.

## Persistent roles

| Resource | Role | Normal coding work |
| --- | --- | --- |
| `<control-guest>` `codex-control` | Controller API (`cmd/controller`), SQLite, model router, execution broker, capacity manager | forbidden |
| MCP gateway, task UI BFF | separate processes (`cmd/mcp-gateway`, `cmd/task-ui-bff`); the gateway opens the Controller SQLite file directly, so it runs where that file is readable and writable (the unit's `ReadWritePaths` is `/var/lib/codex-controller`) | not applicable |
| `<k3s-control-guest>` `k3s-control` | privileged K3s server and control-plane services | forbidden by taint |
| `<runner-guest>` `codex-special-runner` | exceptional compatibility, recovery, and dangerous workloads | design intent: explicit `vm-special` only; not implemented, no code routes there |
| LXC3000–3899 | dedicated or shared K3s agent capacity | default path |

The roles are the historical V3 design, now superseded in live execution by
PR #249 (`CODEX_CAPACITY_MODE=k3s-pod`): in `k3s-pod` mode the Controller
admits ephemeral hardened Kubernetes Pods on a dedicated KVM K3s worker VM
with Kueue quota admission instead of cloning dynamic Proxmox LXCs (`3000–3899`)
and without requiring a Proxmox API token at runtime. The dynamic-LXC adapter
(`capacity_mode=dynamic-lxc`) remains available behind explicit configuration.

## Task path

`REST/MCP gateway/Web UI → Controller (BFF and gateway are separate processes) → model route → Execution Broker → Capacity Manager → Proxmox LXC → K3s agent → task Job → codex-agentd → Codex or the built-in tool loop → validation → local commit → durable completion record and worker release`.

- REST is served by the Controller itself (`internal/api/server.go:244-265`). The UI BFF forwards a fixed allowlist of those routes (`cmd/task-ui-bff/main.go:134-165`).
- The MCP gateway does **not** call the Controller for every tool. `submit_task`, `get_task`, `list_tasks`, `send_message`, `cancel_task` and `get_task_events` read or write the Controller SQLite file directly (`internal/mcp/server.go:213-392`). Only `start_attempt`, `retry_task`, `dispatch_task` and `continue_task` go through the Controller HTTP API, and only when `MCP_GATEWAY_CONTROLLER_URL` is set (`internal/mcp/server.go:171-176`, `internal/mcp/controller_client.go:42-109`). Without it, `dispatch_task` and `continue_task` fail closed while `start_attempt` and `retry_task` write the store directly.
- A background loop in the Controller observes dispatched attempts every five seconds and completes them (`cmd/controller/main.go:204,216-225`); `POST /v1/tasks/{id}/attempts/{attemptID}/complete` is a manual trigger of the same completion step. Completion records validation and a local ref and then releases capacity (`internal/orchestrator/result_consumer.go:134-138`).
- Controlled branch push and PR creation live in `internal/publication` and the operator-only host binary `cmd/codex-publish` (dry-run by default with `--confirm=false`; requires explicit `--confirm` on `<control-guest>`). The Controller daemon and worker Pods still never push branches or open PRs automatically.

Every attempt uses an isolated workspace and attempt-specific `CODEX_HOME`: `codex-agentd` refuses to start unless the final directory of `CODEX_HOME` equals `CODEX_ATTEMPT_ID` (`cmd/agentd/main.go:579-591`).

## Model routing

A route is resolved per attempt from the Controller's routing state and frozen on the attempt (`internal/api/server.go:679-707,1083-1108`, `internal/modelrouter/routes.go:121-143`):

| Mode | Role | Provider / model | Wire API | Effort |
| --- | --- | --- | --- | --- |
| `normal` | orchestrator, worker (`worker-strong` when enabled) | OpenAI `gpt-6.3-astra` | Responses | `medium` |
| `quota_fallback` / `fixed_spark` | orchestrator, `worker-strong` | Muse Spark 1.3 Contributor (CC Hub) | Responses | `xhigh` |
| `quota_fallback` / `fixed_glm` | worker | GLM-5.3 Flash (CC Hub) | Chat Completions | `max` |

Optional dual-tier worker routing (`CODEX_CONTROLLER_STRONG_WORKER_MODEL`) allows routine tasks (`profile: "worker"`) to stay on `glm-5.3-flash` (`muse` default multi-turn cap raised to `32`) while explicit `profile: "worker-strong"` attempts escalate to `muse-ember-1.1` (`fixed_ember`, `xhigh`), `muse-spark-1.3-contributor` (`fixed_spark`, `xhigh`), or `gpt-6.3-astra` (`medium`). Language SDKs beyond Go/Node/Git are mounted read-only as `hostPath` (`type: Directory`) via `KUBERNETES_TOOLCHAIN_HOST_PATH` (`/opt/codex-toolchains`) and `KUBERNETES_TOOLCHAIN_PATHS` (with offline per-attempt `PUB_CACHE` symlinks and `FLUTTER_ROOT` resolution), with `/v1/status` exposing only safe directory names (`toolchains`), never host paths; `KUBERNETES_RUNTIME_CLASS_NAME` optionally selects a Kubernetes `RuntimeClass` (such as `gvisor`) for stronger Pod isolation.

Repository workflow hints (`WORKFLOW.md`) are parsed strictly from Controller-pinned bare mirrors (`internal/workflowcontract`), limited to narrowed fields (`validation_command`, `profile`, `toolchains`), hardened against Git option injection via `ValidateBaseRef` plus `--end-of-options` commit resolution (PR #283), and gated by a Controller allowlist (`CODEX_WORKFLOW_ALLOWLIST_FILE`). Read-only status/detail APIs expose `taskResponse.{created_at, idempotency_key}`, whitelisted `attemptResponse.route` (never `base_url` or `secret`), and `codex-publish` write-back (`remote_state`, `pull_request_url`).

`Resolve` is a pure lookup. It performs no health-based selection, retry or failover (`internal/modelrouter/routes.go:119-120`). The mode changes only through the protected routing-state endpoint, which is also the sink of an automatic switch: `cmd/codex-routing-agent` polls Codex quota (every 30 s by default) and, on a `rate_limit_reached`, credit or usage-depletion signal or `OrdinaryUsageAllowed=false`, posts `quota_fallback`, and posts `normal` again when ordinary usage is allowed (at startup it re-posts the saved generation only after a fresh quota read confirms the same mode; a changed mode is persisted as a new generation before posting, `internal/codexrouting/coordinator.go:47-60,121-160`), with `CODEX_ROUTING_STATE_TOKEN` to the endpoint (`cmd/codex-routing-agent/main.go:29-74,96-97`, `internal/codexrouting/quota.go:26-48`). Running that agent with the routing token therefore enables automatic same-account provider switching. Policy (`AGENTS.md`, D5) keeps automatic switching disabled until its gates pass, so the agent must not be deployed in production; whether it runs anywhere was not verified by this pass. A new or retried attempt is a new Attempt with a freshly resolved route; a dirty workspace is never handed to a different provider. The `profile` field on attempt and task requests is only a legacy role marker that maps to `worker` (`internal/api/server.go:1063-1081`); it cannot choose a provider or model.

## Authentication boundary (historical V3 snapshot; superseded by D40 principal auth)

In the current live D40 Controller (schema v26+), all `/v1` routes enforce Bearer principal token authentication, principal task ownership, and gateway TLS/rate limits (`docs/CURRENT_STATE.md`). Historically, before D40 principal authentication landed, only these Controller routes checked a bearer token: task recovery (`CODEX_TASK_RECOVERY_OPERATOR_TOKEN`), Session runtime, account and thread operator routes (`CODEX_SESSION_OPERATOR_TOKEN`), and routing state (`CODEX_ROUTING_STATE_TOKEN`). The ordinary `/v1` routes (create, list, read, message, turn, attempt, dispatch, complete, cancel, retry, events) had no request authentication (finding B17). Network placement and a host firewall on the Controller guest remain defense in depth; see [security](security.md).

## Invariants

- `dedicated-lxc` is the only class the code uses; shared LXC and VM101 routing are design intent (enum values only, `internal/domain/task.go:8-10`).
- Intended rule: only the Capacity Manager mutates VMIDs 3000–3899 and its identity does not touch persistent or protected guests. What the code does: the Controller's capacity manager allocates only in that range (`cmd/controller/config.go:17-18`, `main.go:113`); the Proxmox-side token privileges are a deployment fact not checked here, and with the Session runtime configured a separate `SESSION_PROXMOX_TOKEN` manages persistent guests in 4000–4999 (see [security](security.md)).
- Design intent, not code-enforced here: dynamic workers contain no provider key, Proxmox credential, GitHub token, private SSH key, or task data before claim. The Controller passes route Secret references to the Job, not values (`cmd/controller/config.go:207-233`); template contents and guest state are deployment facts this pass did not verify.
- `UNKNOWN` is a reconciliation state, not permission to replay a mutation.
- Design intent: observable events may contain commands and model-provided summaries, never hidden chain-of-thought. Through the API an event carries only ID, type and time (`internal/api/server.go:134-138`); what workers write into event payloads was not audited here.
