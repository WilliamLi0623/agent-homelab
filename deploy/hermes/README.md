# Hermes no-Controller templates (P6a)

Templates and docs ONLY for the no-Controller scheme (Kanban schedule on
guest 231, P6 live setup). Nothing here is live: no credentials, no real
hosts, no secret values. Documentation values only: `192.0.2.0/24`,
`example.invalid`, `pve-node`, `<pve-ssh-alias>`, `<user>`.

WP-7 adds a read-only [offline prerequisite/artifact contract](../../docs/provisioning/prerequisites.md)
with a [schema](../../artifacts/manifest.schema.json) and deliberately
[unresolved manifest example](../../artifacts/manifest.example.json). C-07 remains
partial: the Hermes dependency environment/launcher, real verified artifacts and
clean disposable guest evidence must still be supplied by their assigned owners.
The root [versions.lock](../../versions.lock) is legacy V3/Controller inventory,
not an authoritative D38 lock. An offline preflight pass does not establish
installation or deployment readiness.

WP-10 specifies [coordinated no-Controller recovery](../../docs/runbooks/noncontroller-recovery.md)
and tests synthetic snapshot identity, lost-reply reconciliation and refusal of
incomplete evidence. C-10 remains partial: coordinated live snapshots, cross-system
journal binding, full runner reconciliation/artifact custody, exit-75 requeue
fencing and authorized disposable restore/upgrade/rollback/resume are OPEN. The
production start fence stays closed; an offline contract pass is no activation
or recovery-readiness claim.

Subject: Hermes Agent v0.21.6 (upstream `908e4a4b`, install stamp
`818c13be`). Provenance: `P1b hermes-noncontroller-capability-2026-10-13.md`
as CORRECTED on branch `agent/p1b-v2-20261013` @ `942b75c` (the original @
`233a67e` contains superseded uncertainty/retry claims — use the corrected
revision) + `WP1 hermes-kanban-capability-2026-10-12.md`
(`agent/wp1-hermes-kanban-20261012` @ `9f4620e`) + `P1c-v2
hermes-escalation-probe-2026-10-13.md` (APPROVED; @ `904da96` — Shape B
sections B1-B3; earlier draft @ `db41084` superseded). Config keys verified
read-only against that pinned checkout
(incl. a live resolver run: `platform_toolsets.cli: [kanban]` selects
precisely the Kanban built-ins; with the actual parsed configs the
resolver returns `{kanban, homelab-ops-mcp}` — the MCP server-name merge
is intentional, `tools_config.py:698-710`); anything those documents label NOT_PROBED/ABSENT is an
open item below, never a capability. Independently reviewed five times
(latest p6ar4 verdict APPROVE @ `cd74076`); this revision implements the
owner escalation decision (Shape B, 2026-10-13) on top of that approval.

## Files

| Template | Maps to P6 live setup as |
|---|---|
| `profiles/planner/config.example.yaml` | `planner` profile `config.yaml`: `provider: anthropic` (PROVEN), Sonnet 5.5 default / Opus 5.5 escalation (owner design). `ANTHROPIC_API_KEY` lives ONLY in the planner profile's private 0600 `.env`, referenced by NAME, never in config (source-proven profile secret lookup; deployment isolation NOT_PROBED — legacy default `.env` backfill noted, `profiles.py:1566-1591`). Built-ins disabled via `agent.disabled_toolsets` + explicit `platform_toolsets: {cli: [kanban]}`. Backend reads only, including run reconciliation and completion metadata; worker continuation belongs to runner. |
| `profiles/planner/SOUL.example.md` | Planner SOUL: Shape B review answers via `kanban_request_changes` only (never complete/unblock another card), idempotent for the shared-counter trade-off, GLM-never-plans rule, unconditional protected targets. |
| `profiles/scheduler/config.example.yaml` | `scheduler` profile `config.yaml`: `provider: zai` (PROVEN), GLM credential via `providers.<name>.key_cmd` STRING (shape in-file; validate live). Built-ins disabled + explicit platform allowlist. Read-only ops list. |
| `profiles/scheduler/SOUL.example.md` | Scheduler SOUL: routing table, Shape B escalation, unconditional protected targets. |
| `profiles/runner/config.example.yaml` | `runner` profile `config.yaml`: same model surface as scheduler, one process per card, exact P2 tool names (no `rollback_vm101`) + `idempotency_key` rule. Built-ins disabled + explicit platform allowlist. |
| `profiles/runner/SOUL.example.md` | Runner SOUL: work-the-card loop, Shape B escalation (`kanban_request_review`), unconditional protected targets. |
| `profiles/vm101-runner/config.example.yaml` | `vm101-runner` profile `config.yaml`: same as runner + `snapshot_vm101`/`rollback_vm101` (rollback needs explicit confirmation); VM101-class work only, concurrency 1, snapshot first. Built-ins disabled + explicit platform allowlist. |
| `profiles/vm101-runner/SOUL.example.md` | vm101-runner SOUL: STANDALONE (Hermes loads one SOUL.md per profile — no import mechanism; shared sections kept in sync by hand). Snapshot-first, concurrency-1, Shape B escalation, unconditional protected targets. |
| `kanban.example.yaml` | `kanban:` mapping documents `auto_decompose: false`, `review_dispatch: true` (Shape B lane), `dispatch_in_gateway: true` (only on 231), `reconcile_orphans: true`, `dispatch_profiles: [planner, runner, vm101-runner]`, `failure_limit: 1` with per-card `--max-retries 0` for mutating cards, `max_in_progress_per_profile: 1` (caveats in-file); plus the top-level `auxiliary.kanban_decomposer` planner-model route. Install BOTH mappings in every served/launch home. |
| `mcp.example.yaml` | Shared entry shape for the ONE local stdio server `homelab-ops-mcp`; per-profile allowlists live in the profile configs. Accepted timeout key `timeout`. Mid-call stdio loss = outcome_uncertain, do NOT retry, settle via reconcile_* only. Default `include: []` (registers nothing) until P6 wires the probed tool list. |

`reconcile_worker` may submit never-submitted config/boot writes after validating
the original create receipts and binding. It is excluded from planner and
scheduler; the authorized runner continues the original operation. A planner
returns instructions through the same-card `kanban_request_changes` handoff,
preserving card, attempt and step key. `reconcile_run` observes run records and
`collect_run` reads completion metadata without backend export. MCP annotations
describe behavior; the profile include list controls tool reachability.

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

## Escalation — Shape B (owner decision 2026-10-13)

Escalation uses `kanban_request_review` / `kanban_request_changes`
same-card handoff. There is no escalation card, no `kanban_block`, no
unbound-orchestrator release step and no profile that unblocks — the
release-actor question from earlier drafts is closed by this decision.
Provenance: approved probe `hermes-escalation-probe-2026-10-13.md` @
`904da96`, sections B1-B3 (subject Hermes Agent v0.21.6).

1. Runner (or vm101-runner) stuck/uncovered/refused/outcome_uncertain/
   failed twice/needs splitting/ambiguous: `kanban_request_review` on its
   OWN card with reviewer="planner" (installed profile) and
   summary="<attempted> / <blocker> / <planner must decide> / round <n>".
   No artifacts required (B1 PROVEN: running -> review, reassigned to
   planner; run-id fence enforced). Per-round marker in the summary —
   idempotency keys do NOT apply (no new card). Then stop: no heartbeat,
   no completion.
2. The dispatcher spawns the review lane (kanban.review_dispatch, default
   true — set explicitly in kanban.example.yaml; reviewer claims via
   claim_review_task, review -> running with a NEW reviewer run — B2).
   Reservation note: ready_budget holdback can stall a ready card one slot
   under backlog — size max_spawn so it cannot starve the planner lane;
   the exact starvation boundary is NOT_PROBED.
3. Planner answers ONLY through `kanban_request_changes`
   (reason=<decision/instructions>): card returns to ready on the original
   implementer profile (B3 PROVEN — requires the planner's active review
   run). It never completes, unblocks or edits another card.
4. Accepted trade-off (B2): consecutive_failures PRESERVED across review
   moves and the card keeps max_retries=0, so a planner-side crash during
   review blocks the shared card on the first failure (PARTIAL,
   source-read). The planner SOUL is idempotent and avoids crash-counted
   exits; exit 75 always requeues.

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
7. Shape B failure coupling (accepted trade-off): failures preserved
   across review transitions, `max_retries=0` kept — planner-side crash
   during review blocks the shared card on first failure (PARTIAL,
   source-read; probe B2). The planner SOUL is idempotent for this
   reason.
8. CLI boot fault: the installed `hermes` launcher refused to boot in the
   P1b/WP1 environments (`no dependency environment is committed`);
   CLI-surface evidence is source + venv-import level except Q3 (live at the
   DB layer). Owner gate to repair before end-to-end CLI evidence.
9. Checked/sufficient pinned version v0.21.6 observed in the probes; true
   minimum NOT_PROBED/unknown; upgrading is an owner gate. Profile secret
   lookup (`.env` scoping) is source-proven only; deployment isolation
   (OS/account) is NOT_PROBED (review P2-2).
10. REMOVED (owner decision 2026-10-13): Shape B needs no release actor —
    no escalation card, no block, no unblock step. There is no open
    owner decision on actor placement.
11. Platform guard enforcement (VMID fencing, idempotency, uncertain
    settlement, limits, audit) is a MANDATORY P2/deployment acceptance
    dependency. **Historical, unverified lane-review checkpoint:** the
    homelab-ops-mcp lane was recorded as CHANGES_REQUESTED, with no approved
    implementation SHA. That checkpoint does not establish the current review
    verdict or deployed enforcement; see the
    [current source and integration limits](../../cmd/homelab-ops-mcp/README.md).
    In particular a destroy_worker ID guard alone does not prove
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
3. **Shape B end-to-end.** Runner calls `kanban_request_review
   (reviewer=planner)` with run-id fence + round marker in the summary,
   then stops; dispatcher spawns the review lane; planner claims via
   `claim_review_task` and answers ONLY via `kanban_request_changes`;
   card returns ready on the implementer and resumes — with worker-log
   exit trailers confirming no requeue on either side. Observe the
   failure-counter coupling (B2 trade-off).
4. **Exit-75-during-review** (quota wall on the shared card),
   **exit-78 on the planner review run** (sticky block, operator unblock),
   **`dispatch_profiles` + `max_in_progress_per_profile=1`** under the real
   dispatcher layout incl. review-lane reservation sizing (starvation
   boundary NOT_PROBED), and **toolset wiring as deployed**.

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
        k['review_dispatch'], k['reconcile_orphans'],
        k['dispatch_stale_timeout_seconds'], k['failure_limit'],
        k['max_in_progress'], k['max_in_progress_per_profile']) == (
    True, ['planner', 'runner', 'vm101-runner'], False, True, True, 14400,
    1, None, 1)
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

## V1 attempt and worker lifecycle contract (W5)

Ops journal v2 uses exactly `<card_id>:attempt:<N>:<step>` with a canonical
positive N, starting at 1. These are ops keys, separate from Kanban board-tool
idempotency. Exit 75 and dispatcher requeue preserve the original complete request,
card, attempt and key. UNKNOWN is reconciled at that identity; a new card, host,
worker or step key cannot authorize another submission.

A subsequent attempt advances by one only after authoritative terminal confirmation
AND independent durable result custody. `AttemptSettler` is trusted adapter evidence,
not a tool argument. Production returns not-settled until the custody package lands;
`ValidateStart` and native settlement remain fenced. New create/start admission is
conservatively serialized across unsettled runs in the shared journal, because a
replacement card has no independently proven lineage. Missing/restored journals and
independent journal roots remain the separate recovery-admission gate.

V1 refuses `reuse_worker` and `switch_harness` requests explicitly, including those
options on start/create calls. Select a harness for a fresh settled attempt; never
continue an old thread or perform automatic switching. Create a fresh worker per
attempt, collect results into durable custody, then use separately authorized
cleanup. Idle workers are not reused. A host already pinned to an earlier run is
refused for another run; host-generation enrollment and VMID-to-host attestation
remain W4 work. VM101 stays disabled. These source/fake contracts do not authorize
live create/start/destroy operations or claim installed Hermes acceptance.
