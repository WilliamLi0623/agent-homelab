# Hermes no-Controller templates (P6a)

Templates and docs ONLY for the no-Controller scheme (Kanban schedule on
guest 231, P6 live setup). Nothing here is live: no credentials, no real
hosts, no secret values. Documentation values only: `192.0.2.0/24`,
`example.invalid`, `pve-node`, `<pve-ssh-alias>`, `<user>`.

Subject: Hermes Agent v0.21.6. Provenance: `P1b
hermes-noncontroller-capability-2026-10-13.md` + `WP1
hermes-kanban-capability-2026-10-12.md` (read-only capability findings on
sibling branches — facts only; anything they label NOT_PROBED/ABSENT is an
open item below, never a capability).

## Files

| Template | Maps to P6 live setup as |
|---|---|
| `profiles/planner/config.example.yaml` | `planner` profile `config.yaml`: `provider: anthropic` (PROVEN), Sonnet 5.5 default / Opus 5.5 escalation (owner design). `ANTHROPIC_API_KEY` lives ONLY in the planner profile's private 0600 `.env`, referenced by NAME, never in config (PROVEN isolation). |
| `profiles/planner/SOUL.example.md` | Planner SOUL: orchestrator toolset, escalation-card handling, GLM-never-plans rule. |
| `profiles/scheduler/config.example.yaml` | `scheduler` profile `config.yaml`: `provider: zai` (PROVEN), GLM key via the existing `key_cmd` pattern (repo H1; spelling OPEN). Routes, never mutates. |
| `profiles/scheduler/SOUL.example.md` | Scheduler SOUL: routing table, escalation rule A, option B documented as alternative. |
| `profiles/runner/config.example.yaml` | `runner` profile `config.yaml`: same model surface as scheduler, one process per card, mutating allowlist + `idempotency_key` rule. |
| `profiles/runner/SOUL.example.md` | Runner SOUL: work-the-card loop, escalation rule A, mutation/exit rules. |
| `profiles/vm101-runner/config.example.yaml` | `vm101-runner` profile `config.yaml`: same as runner + snapshot tools; fixed on VM101, concurrency 1, snapshot first (owner design). |
| `profiles/vm101-runner/SOUL.example.md` | vm101-runner SOUL: runner rules + snapshot-first, concurrency-1, VM101-only lane rules. |
| `kanban.example.yaml` | `kanban:` mapping in the live config on 231: `dispatch_in_gateway: true` (only on 231), `reconcile_orphans: true`, `dispatch_profiles: [planner, runner, vm101-runner]`, `failure_limit: 1` with per-card `--max-retries 0` for mutating cards, `max_in_progress_per_profile: 1` (caveats in-file). |
| `mcp.example.yaml` | Shared entry shape for the ONE local stdio server `homelab-ops-mcp`; per-profile allowlists live in the profile configs. Default `include: []` (registers nothing) until P6 wires the probed tool list. |

Each profile declares its OWN `homelab-ops-mcp` entry (`mcp_servers` is read
from the active profile's config — PROVEN). Hermes reaches execution ONLY
through this server; terminal, code-execution, browser and coding-CLI
toolsets stay disabled on guest 231 (enforced by their absence).

## What is NOT done here

- No live config: nothing copied to any Hermes home, nothing pointed at a
  real server or model endpoint.
- No credentials: no keys, tokens, or values — names only, and the
  `key_cmd` lines are commented out pending live confirmation.
- No real hosts: `pve-node.example.invalid`, `<pve-ssh-alias>`,
  `/home/<user>` are placeholders.
- No live probes: no gateway started, no model call, no Proxmox/SSH touch.
  The CLI `dispatch` verb is DEPRECATED (PROVEN) — P6 uses the
  gateway-embedded dispatcher.
- No `docs/CURRENT_STATE.md` edit (orchestrator's surface only).

## Open items (confirm live during P6; never assert as capability)

1. Exact model catalog strings (Sonnet 5.5 / Opus 5.5 / GLM 5.3 Flash).
   Live model calls were NOT_PROBED in P1b (no key by constraint).
2. `model.default` vs `model.model` spelling (both seen in source paths).
3. `key_cmd` spelling (owner H1 pattern; confirm against live
   `cli-config.yaml.example`).
4. `homelab-ops-mcp` executable, argv, exact tool names, and the
   `idempotency_key` parameter spelling on mutating tools (surface design;
   confirm against the probe server).
5. `max_runtime_seconds` budgets per resource profile (P6 decision, not set
   here).
6. Per-profile-only concurrency mapping (NOT_PROBED — the PROVEN key is one
   int for all profiles; this template sets `1` and documents the caveat).
7. Option B escalation (`kanban_request_review` with `reviewer=planner`):
   open questions in the scheduler SOUL — same-card handoff is PROVEN
   mechanism, but dispatch/failure-streak/return behavior is unprobed.
8. CLI boot fault: the installed `hermes` launcher refused to boot in the
   P1b/WP1 environments (`no dependency environment is committed`);
   CLI-surface evidence is source + venv-import level except Q3 (live at the
   DB layer). Owner gate to repair before end-to-end CLI evidence.
9. Minimum version v0.21.6 observed; upgrading is an owner gate.

## Live probe plan (P6, in order — owner/operator runs these, not this task)

1. **Non-mutating stdio probe server.** Stand up a `homelab-ops-mcp` probe
   exposing ONLY read-only tools (e.g. `inspect_*`), wire one profile entry
   against it, confirm: stdio launch, `${VAR}` secret-scope resolution,
   `include` allowlist behavior, `connect_timeout`/`tool_timeout` handling,
   and the dead-session reconnect path (in-flight call fails cleanly, model
   sees the error — PROVEN design, confirm live). No Proxmox-mutating tool
   is wired before this passes.
2. **`--max-retries 0` scratch card.** Create a scratch card with
   `--max-retries 0` + `--idempotency-key <card>:create` on a scratch board,
   drive worker exits 0/1/75/78, confirm the P1b Q3 fate table live
   (counter-held 1-block, sticky 78/0-blocks, 75 requeue with untouched
   counter). Confirms the never-retry recipe before any mutating card.
3. **Escalation shape A probe.** From a scratch worker card: `kanban_create
   (assignee=planner, idempotency_key=<card>:escalate, reason + facts)` +
   link, then `kanban_block` on the original, then stop. Confirm the planner
   card dispatches under `dispatch_profiles`, the original stays blocked,
   and the planner can unblock it.
4. **Escalation shape B probe.** Same stuck shape via
   `kanban_request_review(reviewer=planner)`: confirm review-lane dispatch,
   failure-streak behavior, and clean return via `kanban_request_changes`.
   Until this passes, option A stays the default.

## Validation of this template set

- YAML templates parsed with `yaml.safe_load` (PyYAML) — see commit message.
- `bash scripts/check-public-hygiene.sh` clean (working tree and `--cached`).
- `git diff --check` clean. No Go/UI/scripts changes, so no further gates.
