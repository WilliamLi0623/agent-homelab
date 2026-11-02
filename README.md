# Agent Homelab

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
| Implemented in this repository | [Ops MCP server](cmd/homelab-ops-mcp/main.go) and [ops package](internal/opsmcp/) | Local stdio MCP transport, worker lifecycle and run tools, journal v2 attempts and historical completion receipts, reconciliation, audit and platform adapters are present with source tests. Worker reconciliation can continue never-submitted config/boot steps after confirmed predecessor readback. This is source evidence, not proof of deployed enforcement or end-to-end execution. |
| Implemented in this repository | [Hermes template files](deploy/hermes/README.md) | Planner, scheduler and runner templates share the checked ops input contract. The VM101 runner template is dormant: no tools, no dispatcher entry and a zero run limit. These are template artifacts, not an installed Hermes service. |
| Implemented in this repository | [Scheduler evaluation datasets](docs/evals/noncontroller-scheduler/README.md) | Routing, planner decomposition, planner anomaly and injection JSONL datasets and a documented scoring method are present. Datasets do not establish evaluation acceptance. |
| Implemented in this repository; integration fenced | [Forced-command run agent](cmd/homelab-run-agent/) | P3 source and native runner tests are present. Ops can parse bounded native observations, but starts and authoritative run settlement remain refused: complete request binding, protocol versioning and independent artifact custody are missing. See the [ops contract gaps](cmd/homelab-ops-mcp/README.md). Installed enforcement and runtime readiness remain unverified. |
| Implemented in this repository | [Scheduler evaluation scorer](cmd/homelab-eval-score/) | Scorer source is present alongside the datasets. Source presence does not establish evaluation acceptance, installation or runtime readiness. |
| Implemented in this repository | [Offline provisioning preflight](docs/provisioning/prerequisites.md) | Verifies explicit manifests and supplied artifact, recipe and notice bytes without downloading or installing. A `ready` result establishes offline consistency, not provenance authenticity or install readiness; C-07 remains partial. |
| Source contract; activation blocked | [Coordinated recovery](docs/runbooks/noncontroller-recovery.md) | The no-Controller backup/restore boundary and synthetic checks are documented. All RC-1 through RC-7 acceptance cells remain open. |
| Source controls plus reported live reset deployment and scoped acceptance | [Self-hosted CI](docs/ci-runner-hardening.md) and [runner reset/egress](docs/runbooks/runner-reset-egress.md) | Trusted-actor gates, a hosted status aggregate, supported race/umask/profile checks, witness, egress and host reset are present. The earlier live reset's four-run step 8 exercise was accepted on 2026-10-20 per the supplied task. The newer STUCK-stop policy is source-only pending deployment acceptance. A01/C-01 remains open. |
| Template or not deployed | Hermes profiles and the complete no-Controller execution path | The checked-in configuration remains templates. Live setup, credential and account isolation, platform enforcement, reconciliation and end-to-end acceptance gates remain open. No deployment acceptance is claimed here. |

The [board's October 19 checkpoint](docs/CURRENT_STATE.md) records live host
reset, the #82 redeploy and four step 8 runs: successful first/second jobs,
an intentionally failed job and a cancelled job whose Worker exited before
reset. The supplied DOCSREF task records acceptance on **2026-10-20**.
These are reported observations on one runner, not fresh live probes here or
proof of required-check enforcement, strict per-job isolation or whole-main
approval.

In the current source, reaching the dirty/busy deferral limit durably latches
**STUCK** and attempts one graceful stop of the managed runner. After confirmed
stop, automation leaves it stopped and refuses further reset/restart work until
owner recovery; an uncertain stop retains pending state and is never retried
automatically. The latch alone does not prove the runner stopped and cannot
prevent an external restart or reboot. See the
[STUCK policy and recovery limits](docs/runbooks/runner-reset-egress.md#stuck-one-managed-service-stop-then-owner-recovery).
Deployment of this newer policy remains unverified; broader admission while
DIRTY and **A01/C-01 remain OPEN**.

Current work and gates:

- Complete worker preparation, host enrollment, full native run request binding,
  protocol compatibility and independent artifact custody. Production start and
  settlement remain fenced; historical completion receipts do not close them.
- Verify installed Hermes input resolution, shared journal/lock identity,
  credentials and account isolation against the [W8 template contract](deploy/hermes/README.md#checked-ops-configuration-w8-offline-only).
  VM101 activation remains separately gated.
- Obtain owner-authorized STUCK-stop deployment evidence and close the remaining
  admission, required-check enforcement, lost-contact and isolation acceptance
  gaps. The four-run reset exercise does not close those gates.
- Complete coordinated recovery acceptance (RC-1 through RC-7). Publication,
  visibility changes and release tags still require owner authorization and
  applicable identity, signature, hygiene, review and acceptance checks.

## Build and source checks

Start with [CONTRIBUTING.md](CONTRIBUTING.md) and the
[source bootstrap guide](docs/development/bootstrap.md). No model login or
private infrastructure is needed for the synthetic source checks. From the
repository root, run the merge gate required by [AGENTS.md](AGENTS.md):

```sh
go build ./...
go vet ./...
go test ./... -count=1
git diff --check
bash scripts/check-public-hygiene.sh
```

UI changes also require `npm --prefix ui ci --no-audit --no-fund`,
`npm --prefix ui test -- --run` and `npm --prefix ui run build`.
Changes under `scripts/` also require `bash scripts/test-check-scripts.sh`.
The bootstrap guide lists tool prerequisites and cache/temp settings; Linux-only
behavior needs a Linux run. Source checks do not prove deployment acceptance.

## Source map

| Area | Entry points |
| --- | --- |
| Worker operations and native execution | `cmd/homelab-ops-mcp`, `internal/opsmcp`, `cmd/homelab-run-agent` |
| Hermes profiles and deployment gates | [Template guide](deploy/hermes/README.md) and [current architecture](docs/architecture.md) |
| Offline evaluation | `cmd/homelab-eval-score`, `internal/evalscore`, [datasets and scorer contract](docs/evals/noncontroller-scheduler/SCORING.md) |
| Authenticated standalone Responses bridge | `cmd/responses-bridge`, `internal/responsesbridge`, [caller and upstream contract](cmd/responses-bridge/README.md) |
| Provisioning and recovery contracts | `tools/provisioning`, `tests/contracts`, [prerequisites](docs/provisioning/prerequisites.md), [recovery](docs/runbooks/noncontroller-recovery.md) |
| CI policy and runner hardening | `.github/workflows/ci.yml`, `scripts/check-ci-runner-policy.sh`, `deploy/runner`, `tests/ci` |

[W12 operator runbook](docs/runbooks/w12-operator-runbook.md), [receipt templates](docs/runbooks/w12-receipt-templates.md) and [gates and OPEN items](docs/runbooks/w12-gates-and-open-items.md) describe the owner-gated procedure; they authorize no live action.

For independent review, immutable artifacts and installation evidence, use the
[release checklist](docs/release-checklist.md). No release or production use is
established by this overview.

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

For a compatible executor, the ops server's `tail_run` exposes bounded structured
status events, not raw worker logs. Native P3 events remain incompatible and are
refused. Returned content remains untrusted; filtering does not establish that
arbitrary worker output is safe to disclose.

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
[routing agent](cmd/codex-routing-agent/), the [Session UI](cmd/codex-session-ui/)
and [Session artifact installer](cmd/codex-artifact-install/), the [legacy service units](deploy/systemd/)
and [bootstrap scripts](deploy/bootstrap/), including the V2 rebuild and V3
migration entry points. They do not install the selected no-Controller design.

The [security guide](docs/security.md), [deployment guide](docs/deployment.md),
[operations guide](docs/operations.md), [recovery guide](docs/recovery.md),
[Hermes integration's legacy section](docs/integrations/hermes.md#superseded-hermes-to-controller-integration-notes),
[ChatGPT MCP app integration](docs/integrations/chatgpt-mcp-app.md) and
[self-hosted UI integration](docs/integrations/self-hosted-ui.md) describe the
legacy path. The Hermes and architecture documents also retain current D38
overviews above their labelled legacy snapshots. Treat those historical
instructions as archival, not as a quick-start or evidence that current gates have passed.

## License

See [LICENSE](LICENSE).
