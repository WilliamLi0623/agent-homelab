# Codex Homelab

An experimental homelab for isolated, headless coding tasks. The selected
**no-Controller architecture** puts planning and scheduling in **Hermes Kanban**
and its planner, scheduler and runner profiles. Worker operations go through the
`homelab-ops-mcp` MCP server; the forced-command `homelab-run-agent` is the intended
worker execution boundary. The legacy Controller/K3s execution line is frozen
and abandoned as the path for new setups; its code and resources are preserved.

This repository is a **work in progress and not yet a turnkey reproducible install**.
The replication plan is being designed. Source code, templates and datasets do
not establish live deployment acceptance.

## Implementation and deployment status

This matrix describes the checked-in tree. Canonical decisions, tasks and gates
are recorded in [current state](docs/CURRENT_STATE.md).

| Status | Component or evidence | What is established |
| --- | --- | --- |
| Implemented in this repository | [Ops MCP server](cmd/homelab-ops-mcp/main.go) and [ops package](internal/opsmcp/) | Local stdio MCP transport, worker lifecycle and run tools, reconciliation, audit and platform adapters are present with source tests. This is source evidence, not proof of deployed enforcement or end-to-end execution. |
| Implemented in this repository | [Hermes template files](deploy/hermes/README.md) | Planner, scheduler, runner and VM101 runner profile templates, Kanban configuration and MCP wiring examples are checked in. These are template artifacts, not an installed Hermes service. |
| Implemented in this repository | [Scheduler evaluation datasets](docs/evals/noncontroller-scheduler/README.md) | Routing, planner decomposition, planner anomaly and injection JSONL datasets and a documented scoring method are present. Datasets do not establish evaluation acceptance. |
| Implemented in this repository; integration fenced | [Forced-command run agent](cmd/homelab-run-agent/) | P3 source and native runner tests are present. Ops can parse bounded native observations, but starts and authoritative run settlement remain refused: complete request binding, protocol versioning and independent artifact custody are missing. See the [ops contract gaps](cmd/homelab-ops-mcp/README.md). Installed enforcement and runtime readiness remain unverified. |
| Implemented in this repository | [Scheduler evaluation scorer](cmd/homelab-eval-score/) | Scorer source is present alongside the datasets. Source presence does not establish evaluation acceptance, installation or runtime readiness. |
| Template or not deployed | Hermes profiles and the complete no-Controller execution path | The checked-in configuration remains templates. Live setup, credential and account isolation, platform enforcement, reconciliation and end-to-end acceptance gates remain open. No deployment acceptance is claimed here. |

## Responsibility boundaries

The selected design is described in [architecture](docs/architecture.md):

- **Hermes Kanban and its profiles** decompose and prioritize tasks, choose the
  harness and worker profile, and decide when to create, reuse or release an instance.
- **Ops MCP and the forced-command run agent** provide worker lifecycle and run
  operations. Hermes reaches execution through these tools rather than calling
  Proxmox or K3s directly.
- **The platform boundary** is intended to enforce the restricted Proxmox pool
  and token, tag checks, SSH forced commands, per-run isolation and configured
  limits independently of agent prompts. This requires live acceptance evidence.

An `UNKNOWN` outcome requires reading the platform's own record and reconciling
it before any further action; it is never permission to repeat a mutation.
See the [Hermes template guide](deploy/hermes/README.md) for its open live probe
and deployment gates. Configuration examples must use documentation placeholders;
real deployment values and credentials belong in private runtime configuration.

The ops server's `tail_run` exposes bounded structured status events, not raw
worker logs. Returned content remains untrusted; filtering does not establish
that arbitrary worker output is safe to disclose.

## Frozen archival material

The legacy Controller documents, services and bootstrap scripts are **frozen
archival material, not the supported installation**, and **must not be used for
new setups**. They are retained for historical inspection and recovery of the
preserved environment. The checked-in `cmd/controller` and `cmd/agentd` now refuse
startup by default, before flags, configuration, stores or listeners. The
[frozen audit disposition](docs/migration/frozen-audit-disposition-2026-10-14.md#legacy-go-executable-guard-n02)
documents the owner's explicit break-glass opt-in, retained defects and reuse
prohibitions. This source guard does not stop already-running or older binaries;
a binary rebuilt with modified source can bypass it. No deployed retirement is
claimed.

This includes the [Controller source](cmd/controller/), the old
[MCP gateway](cmd/mcp-gateway/), [task UI BFF](cmd/task-ui-bff/) and
[routing agent](cmd/codex-routing-agent/), the [legacy service units](deploy/systemd/)
and [bootstrap scripts](deploy/bootstrap/), including the V2 rebuild and V3
migration entry points. They do not install the selected no-Controller design.

The [security guide](docs/security.md), [deployment guide](docs/deployment.md),
[operations guide](docs/operations.md), [recovery guide](docs/recovery.md),
[legacy Hermes/MCP integration](docs/integrations/hermes.md),
[ChatGPT MCP app integration](docs/integrations/chatgpt-mcp-app.md) and
[self-hosted UI integration](docs/integrations/self-hosted-ui.md) describe the
legacy path. The architecture document also retains a labelled legacy snapshot
below its current design overview. Treat those historical instructions as archival,
not as a quick-start or evidence that current gates have passed.

## License

See [LICENSE](LICENSE).
