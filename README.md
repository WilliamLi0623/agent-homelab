**English** · [简体中文](README.zh-CN.md) · [繁體中文](README.zh-TW.md) · [日本語](README.ja.md) · [한국어](README.ko.md)

# Agent Homelab

Agent Homelab is an experimental, self-hosted control plane for running headless
coding agents in isolated workers. Each coding task runs in its own short-lived
Kubernetes Pod on a dedicated KVM K3s VM (under `CODEX_CAPACITY_MODE=k3s-pod`
and Kueue admission, replacing earlier dynamic Proxmox LXC workers), runs the
agent under a narrow per-attempt protocol, collects the result as a verified
Git bundle, and deletes the worker. Scheduling and prioritization belong to
Hermes Kanban; execution belongs to the Controller alone.

> **Status:** Active homelab deployment (`k3s-pod` + Kueue on a dedicated KVM K3s worker VM, authenticated TLS MCP bridge from Hermes, read-only task console, and Prometheus/Grafana custody monitoring). See [Project status](#project-status) and [docs/CURRENT_STATE.md](docs/CURRENT_STATE.md) for verified capabilities and deployment boundaries.

## Architecture

```mermaid
flowchart LR
    kanban["Hermes Kanban<br/>(scheduling)"] -->|"TLS MCP"| gateway["MCP gateway"]
    gateway --> controller["Controller<br/>(execution)"]
    console["Task console<br/>(behind Cloudflare Access)"] --> bff["Task UI backend<br/>(read-only)"]
    bff --> controller
    controller -->|"Job + Kueue"| k3s["K3s server<br/>(KVM worker VM)"]
    k3s --> pod["Short-lived Worker Pod"]
    controller <-->|"worker protocol"| pod
    gateway -->|"list_tasks (15s)"| bridge["homelab-kanban-bridge"]
    bridge -->|"back-sync & D40 retry"| kanban
    bridge -->|"HTML alerts"| telegram["Telegram"]
    custody["codex-custody + node_exporter"] -->|"scrape (firewalled)"| monitor["Prometheus + Grafana"]
```

Live execution runs on a dedicated KVM K3s worker VM (`CODEX_CAPACITY_MODE=k3s-pod`)
with Kueue admission, while the Proxmox host retains lifecycle/ops automation
(`tools/ops/refresh-worker-image.sh`, `tools/ops/homelab-healthcheck.sh`). See
[Project status](#project-status).

- **Hermes Kanban** keeps what is to be done, its priority and its record. It
  reaches the Controller at task level through the MCP gateway: one card
  attempt corresponds to one Controller task, and the card mirrors the
  Controller's execution state.
- **The Controller** ([`cmd/controller`](cmd/controller/)) owns execution
  state. It alone creates and releases workers, starts and cancels runs and
  collects results. It does not push branches or open pull requests.
- **Workers** in `CODEX_CAPACITY_MODE=k3s-pod` are ephemeral hardened
  Kubernetes Pods scheduled on a dedicated KVM K3s VM and admitted through Kueue
  without runtime Proxmox API access (legacy `dynamic-lxc` mode for VMIDs
  3000–3899 / templates 3900–3902 remains supported behind explicit config).
- **The worker protocol** ([`internal/workerprotocol`](internal/workerprotocol/))
  binds each attempt to a versioned execution specification (repository, base
  commit, branch, validation command). Control requests are authenticated per
  attempt, and the result comes back as a size-limited Git bundle that the
  Controller verifies and keeps.
- **The task console** ([`ui/`](ui/)) is an operator and diagnostic UI served
  through the task UI backend ([`cmd/task-ui-bff`](cmd/task-ui-bff/)). In the
  supported design the console sits behind an identity-aware proxy (Cloudflare
  Access). The backend listens on loopback by default and, in Access mode,
  verifies the Access token itself.

The boundary between scheduling and execution is recorded in the
[owner decision](docs/design/controller-kanban-boundary-owner-decision-20261110.md)
and the [card-to-task mapping](docs/design/hermes-controller-card-task-mapping.md).
[docs/architecture.md](docs/architecture.md) has more detail and lists the
superseded documents of earlier designs.

## Project status

What works today (verified live on the maintainer homelab):

- **Controller & K3s Pod execution (`k3s-pod` + Kueue)**: runs coding tasks in short-lived Kubernetes Pods on a dedicated KVM K3s worker VM (with optional `gVisor` `RuntimeClass` manifest `deploy/k3s/runtimeclass-gvisor.yaml` alongside default `runc`), raised `muse` default multi-turn cap (`32`), handles mid-run Controller restarts cleanly, cancels process groups (`cancel_task` -> `CANCELLED`), enforces `base_ref` validation against Git option injection (`workflowcontract.ValidateBaseRef` + `--end-of-options`, PR #283), settles deterministic Git-invalid bundles as `ErrResultInvalid` to release live custody reservations (PR #284), tears down finished Pods/Jobs automatically, and supports dual-tier model routing (`worker` -> `glm-5.3-flash`, `worker-strong` -> `muse-ember-1.1` / `muse-spark-1.3-contributor` / `gpt-6.3-astra`).
- **Repository `WORKFLOW.md` & read-only host toolchains**: enforces repo-owned `WORKFLOW.md` validation/profile/toolchain contracts against `CODEX_WORKFLOW_ALLOWLIST_FILE` (allowing MCP `dispatch_task` to omit `validation_command`), mounts read-only host toolchains (`/opt/codex-toolchains`, surfaced on `/v1/status` `toolchains`), and wires offline per-attempt `PUB_CACHE`/`FLUTTER_ROOT` without baking SDKs into the worker image.
- **Hermes TLS MCP, Kanban closed loop & Telegram push**: `hermes-gateway` connects over private authenticated TLS (`https://<controller-guest>:8090/mcp`) with a 9-tool execution allowlist (`submit_task`, `start_attempt`, `dispatch_task`, `cancel_task`, `get_task`, `get_task_by_idempotency_key`, `list_tasks`, `list_task_attempts`, `get_task_events`). `tools/ops/homelab-kanban-bridge.py` (`deploy/hermes/homelab-kanban-bridge.{service,timer}`, 15s poll) syncs Controller terminal states back to Hermes Kanban (`review` on `SUCCEEDED`, `blocked` + linked D40 retry card via `tools/ops/hermes-failure-retry-card.py` on `FAILED`/`CANCELLED`, refusing auto-retry on `UNKNOWN`) and delivers escaped HTML Telegram notifications.
- **Read-only task console (`codex-task-ui-bff` + `ui/dist`)**: serves the React console, `/ui/api/status`, attempt diffs, published PR links, and read-only `RetryHandoffCard` (suppressed on `UNKNOWN`) while rejecting writes (`403 read_only_mode`). Includes single `/diff` fetch, zero SSE on terminal tasks, keyboard navigation (`/` / `j` / `k` / `Esc`), sticky desktop split-pane, file-jump chips with Expand/Collapse All, and `Permissions-Policy`/`COOP`/`Cache-Control` response headers (PR #281).
- **Operator custody, publication & monitoring**: `cmd/codex-publish` (`--confirm --draft` + SQLite `git_publications` write-back), `cmd/codex-custody` (JSON quota + `flock` pruning + `--prom-out` Prometheus metrics), `tools/ops/` (`homelab-healthcheck.sh`, `refresh-worker-image.sh`, `sync-homelab-repos.sh`), and `deploy/monitoring/` (5 alert rules + Grafana overview dashboard, port `9100` firewalled to the monitoring guest).

Earlier designs are frozen and kept for reference: dynamic Proxmox LXC workers, a worker path without a Controller (`homelab-ops-mcp`, `homelab-run-agent`), and older Session tooling.
The project's canonical status, decisions and open gates are in
[docs/CURRENT_STATE.md](docs/CURRENT_STATE.md).

## Requirements

To build and test the source you need no homelab, provider login or credential:

- Go (`go.mod` declares 1.25.0; CI uses 1.27.5)
- Git, Bash and standard Unix utilities
- Python 3; some contract tests also need `PyYAML` from
  [`tests/requirements.txt`](tests/requirements.txt)
- OpenSSH `ssh-keygen` (used by local test fixtures)
- Node.js 22 and npm, for the task console

Linux-only behavior needs a Linux run. Running the system itself needs
a Proxmox VE host, a K3s worker VM, a built worker image, and private
deployment configuration (see [docs/deploy/README.md](docs/deploy/README.md) and
[`deploy/ansible`](deploy/ansible) for Ansible roles and documented manual
prerequisites).

## Quick start

### Build and test

From the repository root, run the merge gate:

```sh
go build ./...
go vet ./...
go test ./... -count=1
git diff --check
bash scripts/check-public-hygiene.sh
```

Run the Python contract tests (install
[`tests/requirements.txt`](tests/requirements.txt) first; a full run takes
several minutes):

```sh
go run ./cmd/contract-runner
```

Changes under `scripts/` also run `bash scripts/test-check-scripts.sh`. The
[source bootstrap guide](docs/development/bootstrap.md) covers prerequisites,
offline module caches and temporary-directory settings.

### Task console

```sh
npm --prefix ui ci --no-audit --no-fund
npm --prefix ui test -- --run
npm --prefix ui run build
npm --prefix ui run dev
```

The development server listens on port 4173 and proxies `/ui/api` to a task UI
backend on `127.0.0.1:8081`. The backend's Cloudflare Access settings are in
the [Cloudflare Access mode](docs/integrations/self-hosted-ui.md#cloudflare-access-mode)
section of the self-hosted UI guide.

## Repository layout

| Path | Contents |
| --- | --- |
| `cmd/controller`, `internal/api`, `internal/orchestrator` | Controller: task API, execution state, observation loop |
| `internal/capacity`, `internal/executor` | Worker capacity lifecycle and Kubernetes Job/Pod execution on K3s + Kueue |
| `cmd/agentd`, `internal/workerprotocol`, `internal/workercontrol` | Worker agent and the Controller–worker protocol |
| `cmd/mcp-gateway`, `internal/mcp` | Authenticated TLS MCP gateway (9 task-level tools including read-only `list_tasks`) |
| `cmd/task-ui-bff`, `ui/` | Read-only Task UI backend and React task console |
| `cmd/codex-publish`, `cmd/codex-custody` | Operator custody-verified Git/Draft-PR publication and quota/metrics/prune CLIs |
| `cmd/responses-bridge` | Authenticated standalone Responses API bridge |
| `cmd/homelab-ops-mcp`, `cmd/homelab-run-agent` | Frozen worker path without a Controller (preserved) |
| `deploy/`, `deploy/k3s/`, `deploy/hermes/`, `deploy/monitoring/` | Ansible roles, systemd units, K3s/Kueue & optional `gVisor` `RuntimeClass` manifests, Hermes bridge timer, Prometheus alerts & Grafana dashboard |
| `tools/`, `tools/ops/`, `tests/` | Image refresh, mirror sync, healthcheck, `hermes-failure-retry-card.py`, `homelab-kanban-bridge.py`, provisioning tools and Python contract tests |
| `docs/` | Architecture, design records, runbooks and the [project board](docs/CURRENT_STATE.md) |

Component READMEs under `cmd/`, `deploy/`, `tools/`, `tests/` and `docs/` hold
the operator reference.

## Security model

These rules are verified on the live deployment and enforced by automation:

- The platform, not an agent prompt, limits what an agent can touch: ephemeral
  short-lived Pods on a dedicated KVM K3s worker VM, per-attempt credentials
  and isolation, isolated Go/tmp caches, and deployment-configured limits.
- Workers must not receive a Proxmox credential, hypervisor SSH key, host
  mount or Docker socket. For execution, Hermes holds only the TLS gateway
  credential: no Proxmox token, Kubernetes credential or worker SSH key.
- An operation whose outcome is unknown (`UNKNOWN`) is settled by reading back
  the authoritative record, never by repeating it (`--check-invariants`).
- Prometheus `node_exporter` metrics on TCP `9100` are restricted by `iptables`
  to the monitoring host and loopback.
- Credentials and real hostnames or addresses never enter the repository.
  Examples use documentation values such as `192.0.2.0/24` and
  `example.invalid`.

Report vulnerabilities privately as described in [SECURITY.md](SECURITY.md),
which also lists what must never be committed.

## Contributing

Read [CONTRIBUTING.md](CONTRIBUTING.md) before you start. Every change passes the
merge gate above, and every commit uses a GitHub noreply e-mail address.
[AGENTS.md](AGENTS.md) holds the instructions for the maintainer's coding agents.

## License

Dual-licensed under [Apache-2.0](LICENSE) or [MIT](LICENSE-MIT), at your option.
