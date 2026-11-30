# Agent Homelab

An experimental homelab for isolated, headless coding tasks. Under
[D40](docs/design/controller-kanban-boundary-owner-decision-20261110.md), Hermes
Kanban owns the task record, priority and control. The Controller alone
executes. Hermes reaches it at task level through the existing MCP gateway.
Each card attempt maps to one Controller task, and Kanban mirrors the
Controller's execution state. The connection remains undeployed. The D38
`homelab-ops-mcp`, forced-command `homelab-run-agent` and W12 worker path is
frozen and preserved.

This repository is a **work in progress and not yet a turnkey reproducible install**.
The replication plan is being designed. Source code, templates and datasets do
not establish live deployment acceptance.

## Implementation and deployment status

This matrix describes the checked-in tree. Canonical decisions, tasks and gates
are recorded in [current state](docs/CURRENT_STATE.md).

| Status | Component or evidence | What is established |
| --- | --- | --- |
| Frozen D38 source | [Ops MCP server](cmd/homelab-ops-mcp/main.go) and [ops package](internal/opsmcp/) | Local stdio MCP transport, worker lifecycle and run tools, journal v3 attempts and historical completion receipts, reconciliation, audit and platform adapters are present with source tests. Worker reconciliation can continue never-submitted config/boot steps after confirmed predecessor readback. Deployed enforcement and end-to-end execution remain unverified. |
| Frozen D38 templates | [Hermes template files](deploy/hermes/README.md) | Planner, scheduler and runner templates share the checked ops input contract. The VM101 runner template is dormant: no tools, no dispatcher entry and a zero run limit. These are template artifacts, not an installed Hermes service. |
| Implemented in this repository | [Scheduler evaluation datasets](docs/evals/noncontroller-scheduler/README.md) | Routing, planner decomposition, planner anomaly and injection JSONL datasets and a documented scoring method are present. Datasets do not establish evaluation acceptance. |
| Frozen D38 source | [Forced-command run agent](cmd/homelab-run-agent/) | The Ops server has a guarded native start path with full request binding, projects versioned native events and verifies independent custody receipts for settlement. Direct calls to the exported `ForcedSSH` adapter refuse execution. Filtered `tail_run` output remains untrusted. Installed enforcement and runtime readiness remain unverified. See the [P3 integration contract](cmd/homelab-ops-mcp/README.md#p3-integration-and-production-custody-x5). |
| Implemented in this repository | [Scheduler evaluation scorer](cmd/homelab-eval-score/) | Scorer source is present alongside the datasets. Source presence does not establish evaluation acceptance, installation or runtime readiness. |
| Implemented in this repository | [Offline provisioning preflight](docs/provisioning/prerequisites.md) | Verifies explicit manifests and supplied artifact, recipe and notice bytes without downloading or installing. A `ready` result establishes offline consistency, not provenance authenticity or install readiness; C-07 remains partial. |
| Frozen D38 recovery contract | [Coordinated recovery](docs/runbooks/noncontroller-recovery.md) | The no-Controller backup/restore boundary and synthetic checks are documented. All RC-1 through RC-7 acceptance cells remain open. |
| Source controls plus reported live reset deployment and scoped acceptance | [Self-hosted CI](docs/ci-runner-hardening.md) and [runner reset/egress](docs/runbooks/runner-reset-egress.md) | Trusted-actor gates, a hosted status aggregate, supported race/umask/profile checks, witness, egress and host reset are present. The earlier live reset's four-run step 8 exercise was accepted on 2026-10-20 per the supplied task. The newer STUCK-stop policy is source-only pending deployment acceptance. A01/C-01 remains open. |
| Decided direction; connection undeployed | [Hermes card-to-Controller task mapping](docs/design/hermes-controller-card-task-mapping.md) | Draft for owner review. Connection requires R1–R5 to pass the merge gate, settlement of 18 legacy UNKNOWN rows, and verification of the Controller's Proxmox token scope. |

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

- Review the D40 mapping and gateway gaps, and satisfy the revival,
  reconciliation and token-scope gates before connecting Hermes.
- Verify Hermes credential and network isolation, the restricted toolsets,
  and end-to-end read-back and settlement on the D40 path before acceptance.
- Obtain owner-authorized STUCK-stop deployment evidence and close the remaining
  admission, required-check enforcement, lost-contact and isolation acceptance
  gaps. The four-run reset exercise does not close those gates.
- Publication, visibility changes and release tags require owner authorization and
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
| Controller execution and task gateway | `cmd/controller`, `internal/api`, `cmd/mcp-gateway`, `internal/mcp` |
| Frozen D38 worker operations and native execution | `cmd/homelab-ops-mcp`, `internal/opsmcp`, `cmd/homelab-run-agent` |
| Hermes integration | [D40 mapping design](docs/design/hermes-controller-card-task-mapping.md) and [architecture](docs/architecture.md) |
| Offline evaluation | `cmd/homelab-eval-score`, `internal/evalscore`, [datasets and scorer contract](docs/evals/noncontroller-scheduler/SCORING.md) |
| Authenticated standalone Responses bridge | `cmd/responses-bridge`, `internal/responsesbridge`, [caller and upstream contract](cmd/responses-bridge/README.md) |
| Provisioning and recovery contracts | `tools/provisioning`, `tests/contracts`, [prerequisites](docs/provisioning/prerequisites.md), [recovery](docs/runbooks/noncontroller-recovery.md) |
| CI policy and runner hardening | `.github/workflows/ci.yml`, `scripts/check-ci-runner-policy.sh`, `deploy/runner`, `tests/ci` |

[W12 operator runbook](docs/runbooks/w12-operator-runbook.md), [receipt templates](docs/runbooks/w12-receipt-templates.md) and [gates and OPEN items](docs/runbooks/w12-gates-and-open-items.md) preserve the frozen D38 procedure. W12 live steps are on hold.

For independent review, immutable artifacts and installation evidence, use the
[release checklist](docs/release-checklist.md). No release or production use is
established by this overview.

## Responsibility boundaries

- **Hermes Kanban and its profiles** decompose and prioritize cards, control
  admission and retry, and record mirrored execution state.
- **The Controller** owns execution state and alone provisions workers, starts
  and cancels runs, collects results, and releases workers.
- **The D40 platform boundary** relies on the gateway principal and tool
  allowlist, the Controller's scoped Proxmox token, worker VMID range, per-run
  isolation and deployment-configured limits. Hermes holds only the gateway
  credential for execution.

An `UNKNOWN` outcome requires read-back from the authoritative record and
reconciliation before any further mutation. Configuration examples use
documentation placeholders. Deployment values and credentials belong in
private runtime configuration.

## Preserved deployment material

The historical Controller and Session instructions describe the earlier
deployment. D39 lifted the Controller freeze for the designated revival lane.
The checked-in `cmd/controller` and `cmd/agentd` now refuse
startup by default, before flags, configuration, stores or listeners. The
[frozen audit disposition](docs/migration/frozen-audit-disposition-2026-10-14.md#legacy-go-executable-guard-n02)
documents the owner's explicit break-glass opt-in, retained defects and reuse
prohibitions. This source guard does not stop already-running or older binaries;
a binary rebuilt with modified source can bypass it. LXC210 and its database
are preserved.

The preserved material includes the [Controller source](cmd/controller/), the old
[MCP gateway](cmd/mcp-gateway/), [task UI BFF](cmd/task-ui-bff/) and
[routing agent](cmd/codex-routing-agent/), the [Session UI](cmd/codex-session-ui/)
and [Session artifact installer](cmd/codex-artifact-install/), the [legacy service units](deploy/systemd/)
and [bootstrap scripts](deploy/bootstrap/), including the V2 rebuild and V3
migration entry points.

The [security guide](docs/security.md), [deployment guide](docs/deployment.md),
[operations guide](docs/operations.md), [recovery guide](docs/recovery.md),
[Hermes integration's legacy section](docs/integrations/hermes.md#superseded-hermes-to-controller-integration-notes),
[ChatGPT MCP app integration](docs/integrations/chatgpt-mcp-app.md) and
[self-hosted UI integration](docs/integrations/self-hosted-ui.md) describe the
earlier deployment. The architecture and Hermes integration guides also
preserve the superseded D38 worker design.

## License

See [LICENSE](LICENSE).
