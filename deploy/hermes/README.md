# Hermes no-Controller templates (P6a)

Templates and docs ONLY for the no-Controller scheme (Kanban schedule on
guest 231, P6 live setup). Nothing here is live: no credentials, no real
hosts, no secret values. Documentation values only: `192.0.2.0/24`,
`example.invalid`, `pve-node`, `<pve-ssh-alias>`, `<user>`.

Subject: Hermes Agent v0.21.6 (upstream `908e4a4b`, install stamp
`818c13be`). Provenance: `P1b hermes-noncontroller-capability-2026-10-13.md`
as CORRECTED on branch `agent/p1b-v2-20261013` @ `942b75c` (the original @
`233a67e` contains superseded uncertainty/retry claims — use the corrected
revision) + `WP1 hermes-kanban-capability-2026-10-12.md`
(`agent/wp1-hermes-kanban-20261012` @ `9f4620e`) + `P1c-v2
hermes-escalation-probe-2026-10-13.md` (corrected after independent review;
@ `db41084`). Config keys verified read-only against that pinned checkout
(incl. a live resolver run: `platform_toolsets.cli: [kanban]` selects
precisely the Kanban built-ins; with the actual parsed configs the
resolver returns `{kanban, homelab-ops-mcp}` — the MCP server-name merge
is intentional, `tools_config.py:698-710`); anything those documents label NOT_PROBED/ABSENT is an
open item below, never a capability. Independently reviewed twice
(CHANGES_REQUESTED both); this revision addresses the re-review's 2 P1 +
3 P2 (+ P3 provenance).

## Files

| Template | Maps to P6 live setup as |
|---|---|
| `profiles/planner/config.example.yaml` | `planner` profile `config.yaml`: `provider: anthropic` (PROVEN), Sonnet 5.5 default / Opus 5.5 escalation (owner design). `ANTHROPIC_API_KEY` lives ONLY in the planner profile's private 0600 `.env`, referenced by NAME, never in config (source-proven profile secret lookup; deployment isolation NOT_PROBED — legacy default `.env` backfill noted, `profiles.py:1566-1591`). Built-ins disabled via `agent.disabled_toolsets` + explicit `platform_toolsets: {cli: [kanban]}`. Least-authority ops list (read + reconcile only). |
| `profiles/planner/SOUL.example.md` | Planner SOUL: A-relay (comment on original + complete own esc card; cannot unblock), GLM-never-plans rule, unconditional protected targets. |
| `profiles/scheduler/config.example.yaml` | `scheduler` profile `config.yaml`: `provider: zai` (PROVEN), GLM credential via `providers.<name>.key_cmd` STRING (shape in-file; validate live). Built-ins disabled + explicit platform allowlist. Read-only ops list. |
| `profiles/scheduler/SOUL.example.md` | Scheduler SOUL: routing table, A-relay escalation, Shape B documented as alternative, unconditional protected targets. |
| `profiles/runner/config.example.yaml` | `runner` profile `config.yaml`: same model surface as scheduler, one process per card, exact P2 tool names (no `rollback_vm101`) + `idempotency_key` rule. Built-ins disabled + explicit platform allowlist. |
| `profiles/runner/SOUL.example.md` | Runner SOUL: work-the-card loop, A-relay escalation, unconditional protected targets. |
| `profiles/vm101-runner/config.example.yaml` | `vm101-runner` profile `config.yaml`: same as runner + `snapshot_vm101`/`rollback_vm101` (rollback needs explicit confirmation); VM101-class work only, concurrency 1, snapshot first. Built-ins disabled + explicit platform allowlist. |
| `profiles/vm101-runner/SOUL.example.md` | vm101-runner SOUL: STANDALONE (Hermes loads one SOUL.md per profile — no import mechanism; shared sections kept in sync by hand). Snapshot-first, concurrency-1, A-relay, unconditional protected targets. |
| `kanban.example.yaml` | `kanban:` mapping documents `auto_decompose: false` (default true would call the aux LLM inheriting the dispatching home's model before dispatch — `config_defaults.py:1941`, `kanban_watchers.py:304-307`, `kanban_decompose.py:303-326`; MANUAL decomposition still calls `auxiliary.kanban_decomposer` via the same path — `kanban.py:1316`, `plugin_api.py:1603-1606` — so the template pins `auxiliary.kanban_decomposer` to the planner model below), `dispatch_in_gateway: true` (only on 231), `reconcile_orphans: true`, `dispatch_profiles: [planner, runner, vm101-runner]`, `failure_limit: 1` with per-card `--max-retries 0` for mutating cards (first-crash block is NOT released by raising `failure_limit` or fresh-profile assignment — explicit unblock required), `max_in_progress_per_profile: 1` (caveats in-file). |
| `mcp.example.yaml` | Shared entry shape for the ONE local stdio server `homelab-ops-mcp`; per-profile allowlists live in the profile configs. Accepted timeout key `timeout`. Mid-call stdio loss = outcome_uncertain, do NOT retry, settle via reconcile_* only. Default `include: []` (registers nothing) until P6 wires the probed tool list. |

Each profile declares its OWN `homelab-ops-mcp` entry (`mcp_servers` is read
from the active profile's config — PROVEN), disables the forbidden
built-in toolsets in its own config via `agent.disabled_toolsets:
[terminal, browser, code_execution, delegation, cronjob, file,
computer_use, skills]` — subtracted LAST at tool granularity even when
the `hermes-cli` composite re-enables them (`model_tools.py:331-336`,
issue `17309`) — AND pins the explicit platform allowlist
`platform_toolsets: {cli: [kanban]}` (authoritative over the legacy
`toolsets` key, which alone falls back to the composite incl.
cronjob+file — `tools_config.py:637-640`; verified by resolver run).
Why both: `disabled_toolsets` alone leaves the composite's remaining
built-ins (cronjob_manage = a SEPARATE script executor running .sh via
bash else python through `subprocess.Popen` OUTSIDE MCP —
`cronjob_tools.py:1110-1121`, `cron/scheduler_script.py:400-430,486`;
plus file/computer_use/skills local paths), and `toolsets: [kanban]`
alone is only a legacy opt-in, not a restrictive allowlist. An MCP
`include` filter affects only that server and NEVER disables built-ins
(`tools_config.py:577-588`). Hermes reaches execution ONLY through
`homelab-ops-mcp`. DEPLOYMENT ACCEPTANCE (NOT_PROBED live): rerun
tool-name resolution + availability checks on the guest after wiring and
extend `disabled_toolsets` if the resolver exposes any further
execution-capable built-in (review P1-1). What `disabled_toolsets` does
NOT close (mandatory deployment ACCEPTANCE GATES, NOT_PROBED here — do
not claim the boundary closed):
- The gateway's OWN cron scheduler over profile homes
  (`gateway/run.py:5623-5670`; no_agent/script jobs run pre-agent via
  `cron/scheduler.py:1517-1544`, script launched at
  `cron/scheduler_script.py:486`) — independent of `disabled_toolsets`.
- Config-owned shell hooks (`hermes_cli/main.py:2998-3003` registers;
  `agent/shell_hooks.py:141-176` ignores `disabled_toolsets`, `:339`
  executes via `subprocess.Popen`; workers always pass `--accept-hooks` —
  `kanban_db_dispatch.py:2752-2754`). The templates define NO hooks
  (fresh defaults have `hooks: {}`), but resolver checks cannot prove
  absence on the live guest.
- Execution-capable plugin callbacks in any served/launch home.
Gate (run on the live guest BEFORE serving any profile; operator-owned,
names only — no values recorded):
`hermes cron list` shows NO script/no_agent jobs for these profiles (pass
= empty job stores), every served/launch profile home contains NO `hooks:`
block (pass = `hooks: {}` or absent everywhere), and the cron scheduler
is disabled or has empty job stores for these profiles (pass = no tick
fires a script). Exception: the approved GLM credential helper
(`providers.<name>.key_cmd` STRING printing ONLY the token) is credential
minting, not task execution — it stays. Re-run this inventory after every
config change.

## Escalation — A-relay (Shape A as written does NOT work end to end)

A dispatched planner worker CANNOT release the blocked original: bound
exactly as `_default_spawn` binds it (`HERMES_KANBAN_TASK` +
`HERMES_KANBAN_RUN_ID` + `HERMES_KANBAN_CLAIM_LOCK`), the probe observed
`kanban_list`/`kanban_unblock` orchestrator-only errors and cross-task
`kanban_complete` refused (`kanban_tools.py:83-102,250-308`; P1c-v2 A4).
No profile naming or toolset configuration changes this — deterministic
source refusal. End-to-end release needs the relay:

1. Runner: `kanban_create(assignee=planner,
   idempotency_key=<orig-id>:escalate:round-<n>, reason + facts + origin +
   round)` (unique per round — same key after esc `done` returns the done
   card; probe A1) — original card created with `max_retries=0` (required;
   probe A3).
2. Runner: `kanban_block` original with `kind=needs_input`, optional edge
   ONLY as `esc->orig` (reverse deadlocks dispatch; probe A2), exit 0
   immediately (probe C1).
3. Planner worker: `kanban_comment` decision on the ORIGINAL (its only
   write path there) + `kanban_complete` its OWN esc card (done before
   release if the edge exists; probe GATE).
4. UNBOUND orchestrator/operator step (no `HERMES_KANBAN_TASK` — never a
   dispatched worker): `kanban_list(blocked)` -> `kanban_show(esc)` done ->
   `kanban_unblock(original)` -> ready, failures reset, re-dispatched.

This release actor MUST exist in the deployment. Where it lives is an OPEN
OWNER DECISION (operator, cron-orchestrator, or a gateway turn) — no
profile here pretends to be it. Without it both cards stall (monitor
blocked age). Shape B (`request_review`/`request_changes` round-trip,
probe B1-B3) is the documented alternative needing no orchestrator.

## What is NOT done here

- No live config: nothing copied to any Hermes home, nothing pointed at a
  real server or model endpoint.
- No credentials: no keys, tokens, or values — names only, and the
  `key_cmd` sketches are commented out pending live shape confirmation.
- No real hosts: `pve-node.example.invalid`, `<pve-ssh-alias>`,
  `/home/<user>` are placeholders.
- No live probes: no gateway started, no model call, no Proxmox/SSH touch.
  The CLI `dispatch` verb is DEPRECATED (PROVEN) — P6 uses the
  gateway-embedded dispatcher.
- No `docs/CURRENT_STATE.md` edit (orchestrator's surface only).

## Open items (confirm live during P6; never assert as capability)

1. Exact model catalog strings (Sonnet 5.5 / Opus 5.5 / GLM 5.3 Flash).
   Live model calls were NOT_PROBED in P1b (no key by constraint).
2. RESOLVED from pinned source: `model.default` AND `model.model` BOTH
   accepted (`cli-config.yaml.example:75-77`). Templates use `default`.
3. PARTIALLY resolved: `key_cmd` is a STRING on custom-provider entries
   (`providers.<name>.key_cmd`, `cli-config.yaml.example:223-255`,
   `runtime_provider_custom.py:567-573`; contract: print ONLY the token).
   The live helper command + entry wiring remain OPEN.
4. `homelab-ops-mcp` executable, argv, and the `idempotency_key` (+
   rollback-confirmation) parameter spellings on mutating tools (surface
   design; confirm against the probe server). Tool NAMES use the P2-assigned
   surface (`P2-TASK.md:8-10`).
5. `max_runtime_seconds` budgets per resource profile (P6 decision, not set
   here).
6. Per-profile-only concurrency mapping (NOT_PROBED — the PROVEN key is one
   int for all profiles; this template sets `1` and documents the caveat).
7. Shape B failure coupling: failures preserved across review transitions,
   `max_retries=0` kept — reviewer-side crash blocks the shared card on
   first failure (PARTIAL, mechanism-read; probe B2). Prefer A-relay for
   failure isolation.
8. CLI boot fault: the installed `hermes` launcher refused to boot in the
   P1b/WP1 environments (`no dependency environment is committed`);
   CLI-surface evidence is source + venv-import level except Q3 (live at the
   DB layer). Owner gate to repair before end-to-end CLI evidence.
9. Checked/sufficient pinned version v0.21.6 observed in the probes; true
   minimum NOT_PROBED/unknown; upgrading is an owner gate. Profile secret
   lookup (`.env` scoping) is source-proven only; deployment isolation
   (OS/account) is NOT_PROBED (review P2-2).
10. UNBOUND release actor placement (operator / cron-orchestrator / gateway
    turn) — OPEN OWNER DECISION. No profile here pretends to be it.
11. Platform guard enforcement (VMID fencing, idempotency, uncertain
    settlement, limits, audit) is a MANDATORY P2/deployment acceptance
    dependency: the homelab-ops-mcp implementation lane is reviewed
    separately, its review verdict is CHANGES_REQUESTED, and NO
    implementation SHA is approved — none is named here as implemented
    fact. In particular a destroy_worker ID guard alone does not prove
    every other tool can never touch LXC210 (review P2-3).

## Live probe plan (P6, in order — owner/operator runs these, not this task)

1. **Non-mutating stdio probe server.** Stand up a `homelab-ops-mcp` probe
   exposing ONLY read-only tools, wire one profile entry against it,
   confirm: stdio launch, `${VAR}` secret-scope resolution, `include`
   allowlist behavior, `connect_timeout`/`timeout` handling, pre-dispatch
   respawn-and-retry-once vs mid-call outcome_uncertain-no-replay
   (`mcp_tool_handlers.py:43-50,272-304`), and `agent.disabled_toolsets`
   subtraction under the real resolver. No Proxmox-mutating tool is wired
   before this passes.
2. **`--max-retries 0` scratch card.** Create a scratch card with
   `--max-retries 0` + `--idempotency-key <card>:create` on a scratch board,
   drive worker exits 0/1/75/78, confirm the P1b Q3 fate table live
   (P2-2 corrected: `1`-block needs explicit unblock; sticky 78/0-blocks;
   75 requeue with untouched counter). Confirms the never-retry recipe
   before any mutating card.
3. **A-relay end-to-end (NOT A-as-written — refuted at library level, must
   NOT be attempted live as designed).** Runner escalates with a round key,
   blocks with `needs_input`, exits 0; planner worker comments + completes
   esc; UNBOUND orchestrator/operator step unblocks the original; original
   resumes — with worker-log exit trailers confirming no requeue on either
   side. Also confirm esc->orig gating order (esc done before unblock).
4. **Shape B round-trip.** `kanban_request_review(reviewer=planner)`:
   review-lane dispatch + claim, reviewer `kanban_request_changes`, card
   back ready on the implementer; observe failure-counter coupling.
5. **Exit-75-during-escalation** (quota wall between create and block),
   **exit-78 on the planner card** (sticky block, operator unblock),
   **`dispatch_profiles` + `max_in_progress_per_profile=1`** under the real
   two-profile dispatcher layout incl. review-lane reservation, and
   **toolset wiring as deployed** (planner sees list/unblock unbound;
   runner never does).

## Validation of this template set

- All 6 YAML templates parse with `yaml.safe_load` (PyYAML) — see commit
  message. `timeout` (not `tool_timeout`) verified as the accepted
  per-server key against pinned source (`mcp_tool_common.py:44-57`).
- `bash scripts/check-public-hygiene.sh` clean (working tree and `--cached`).
- `git diff --check` clean. No Go/UI/scripts changes, so no further gates.
  (README scope note: template validation only — not runtime acceptance or
  a merge-gate waiver.)
- Structural assert (run from the repo root after any edit to
  `kanban.example.yaml` — `safe_load` success alone does NOT prove nesting;
  `auxiliary:` is top-level per `cli-config.yaml.example:899` and must not
  interrupt the `kanban:` mapping):

```sh
python3 -c "
import yaml
cfg = yaml.safe_load(open('deploy/hermes/kanban.example.yaml'))
k = cfg['kanban']
assert (k['dispatch_in_gateway'], k['dispatch_profiles'], k['auto_decompose'],
        k['reconcile_orphans'], k['dispatch_stale_timeout_seconds'],
        k['failure_limit'], k['max_in_progress'],
        k['max_in_progress_per_profile']) == (
    True, ['planner', 'runner', 'vm101-runner'], False, True, 14400, 1,
    None, 1)
assert (cfg['auxiliary']['kanban_decomposer']['provider'],
        cfg['auxiliary']['kanban_decomposer']['model']) == (
    'anthropic', 'claude-sonnet-5-5')
print('kanban/auxiliary nesting OK')"
```

- Same indentation risk in every other `deploy/hermes` YAML: assert the
  key paths `model`, `agent`, `platform_toolsets`, `mcp_servers` (profile
  configs) and `mcp_servers` (mcp template) exist at top level, e.g.
  `python3 -c "import yaml; [print(f, sorted(yaml.safe_load(open(f)))) for
  f in [...]]"`.
