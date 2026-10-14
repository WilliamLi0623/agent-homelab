# Hermes non-Controller capability check (P1b) — 2026-10-13 (corrected v2)

Pinned subject: **Hermes Agent v0.21.6** (same checkout as the WP1 base
document: `hermes --version` reports
`Hermes Agent v0.21.6 (2026.9.24) · upstream 908e4a4b`; install-stamp commit
`818c13be1dc4fd28987e1e881a9408224afd4535`).
Checked/sufficient source version for everything below is **v0.21.6 at the
install stamp**; the true minimum supporting release is NOT_PROBED/unknown
(no earlier-version comparison was made — the companion document likewise
declines a minimum-version claim).
Companion base: `docs/migration/hermes-kanban-capability-2026-10-12.md`
(dispatcher, heartbeat, idempotency, `failure_limit`/`max_retries`/
`max_runtime_seconds`, `reconcile_orphans`, `dispatch_profiles`,
`dispatch_in_gateway`, `max_in_progress_per_profile`, exit 75/78 requeue,
REST/WebSocket API). That document is not repeated here; this file answers
ONLY what was still open for the no-Controller scheme (Hermes guest +
Kanban schedule, Claude `planner` profile plans, GLM 5.3 Flash
`scheduler`/`runner` profiles dispatch, every execution via a local stdio
MCP server wrapping the Proxmox API + SSH forced commands).

> Correction / supersession note (2026-10-13, this document only — the
> companion file is not edited): the companion WP1 document's Q3 states
> that per-task `--max-retries 1` "makes ANY first non-success attempt
> block the card, which subsumes the 75-requeue path into a block" and
> that "a 75-requeue does NOT replay the card's completed work". That
> claim is wrong or incomplete: exit 75 requeues UNCONDITIONALLY
> (rate-limited run, no failure counted, no breaker trip regardless of
> `max_retries`/`failure_limit`), the card is re-dispatched, and previous
> mutations MAY be repeated — there is no at-most-once guarantee. What
> was observed: the same card dispatched again (two spawns, two runs);
> what was NOT observed: the fake-spawn probes make no tool calls, and a
> retry worker receives prior attempts as context, so the next model can
> reconcile, skip an idempotent operation, or block instead of repeating.
> The Q3 exit-code evidence in the companion is otherwise
> unaffected; only the "subsumes into a block" / "completed work is not
> replayed" conclusion is superseded by the Q3+Q6 evidence below.

Probe environment and hard constraints observed:

- Every probe ran with scratch `HERMES_HOME` values only
  (`/home/<user>/scratch/p1b-v2-20261013`, plus `rec/` and `cap/` sub-homes
  for isolated probes; mode `0700`, freshly created). The real Hermes
  home was only listed, never opened for write; no provider key was
  used; no model call was made; no network; no `pm repair`;
  `hermes-agent` source read-only.
- The installed `hermes` launcher still refuses to boot for ANY subcommand
  (same fault as the base document: `no dependency environment is committed
  for this install`). CLI-level evidence is therefore NOT_PROBED wherever a
  bootable CLI would be required — EXCEPT that the installed dependency venv
  imports the kanban DB layer cleanly, so the state machine was additionally
  proven live: `dispatch_once` with a fake `spawn_fn` plus
  `detect_crashed_workers` on scratch `kanban.db` files (WAL), with the
  worker exit-code trailer written to the scratch worker log. No gateway was
  started.
- Source root cited below as `<hermes-agent>` = the installed checkout
  (read-only; never edited). Upstream paths only; no hostnames, addresses,
  tokens, or emails appear.
- Verdict labels: PROVEN (observed), PARTIAL (present but bounded or
  indirectly evidenced), NOT_PROBED (needs a model call / network / bootable
  CLI), ABSENT (looked for, not found).

## Q1 — Per-profile model provider (Anthropic planner + chat-completions scheduler/runner)

**PROVEN** (source + provider manifests; live model call NOT_PROBED by
constraint — no provider key).

- Each Hermes profile owns its model block in its own `config.yaml`:
  `model.default` (or `model.model`), `model.provider`, `model.base_url`
  (plus `api_key` only for explicit custom endpoints). Accepted provider
  values are enumerated in `<hermes-agent>/cli-config.yaml.example:72-130`,
  including `provider: "anthropic"` (requires `ANTHROPIC_API_KEY`) and
  `provider: "zai"` (requires `GLM_API_KEY`) side by side; per-profile read
  is `profiles.py:753-773` (`_read_config_model`, raw read of THAT
  profile's `config.yaml`), and the dashboard writes one profile's model
  without touching the other (`web_routers/profiles.py:1049-1060`,
  `PUT /api/profiles/{name}/model` via a `HERMES_HOME` override).
- The Anthropic backend is a registered provider profile with
  `api_mode="anthropic_messages"` and
  `env_vars=("ANTHROPIC_API_KEY", "ANTHROPIC_TOKEN",
  "CLAUDE_CODE_OAUTH_TOKEN")`
  (`plugins/model-providers/anthropic/__init__.py:50-52`); the GLM backend
  is a registered `ZaiProfile` with
  `env_vars=("GLM_API_KEY", "ZAI_API_KEY", "Z_AI_API_KEY")`
  (`plugins/model-providers/zai/__init__.py:74-79`). So yes: profile
  `planner` can carry `provider: anthropic` while `scheduler`/`runner`
  carry `provider: zai` (chat-completions-compatible endpoint) — the
  per-task `--model/--provider` override path (`kanban_parser.py:200-208`,
  validated by `_validate_model_override` in `kanban_db.py:1036-1044`)
  confirms provider is a per-card as well as per-profile axis.
- Credential isolation: every named profile owns a `0600` `.env`
  (`profiles.py:1478-1482`, `_seed_file_if_missing(... 0o600)`; pre-existing
  profiles backfilled without overwrite, `profiles.py:1566-1591`). Secret
  reads inside a profile scope resolve against THAT profile's `.env`
  (`config.py:2886-2900` `get_env_value` via `agent.secret_scope`; env-ref
  policy `config.py:1527-1544`: under multiplexing a miss is a miss, never
  another profile's value). So an `ANTHROPIC_API_KEY` kept in the
  `planner` profile's `.env` is not visible to `scheduler`/`runner`
  turns — provided the operator does NOT also export it in the parent
  process environment (global vars pass through; `config.py:2894-2900`).
  Legacy profiles predating per-profile `.env` seeding were backfilled
  with a COPY of the default install's `.env`
  (`backfill_profile_envs`, `profiles.py:1566-1591`) — so profile `.env`
  files are a logical credential scope, not demonstrated OS/account
  isolation, and a real deployment's credential separation still needs
  its own acceptance evidence. OAuth grants (`auth.json`,
  `.anthropic_oauth.json`) are per-profile credential files too
  (`profiles.py:155-158`).
- Resolution order for the Anthropic token (no key was present to exercise
  it — NOT_PROBED live): explicit `ANTHROPIC_TOKEN` /
  `CLAUDE_CODE_OAUTH_TOKEN` env, then `ANTHROPIC_API_KEY`, then pool /
  Claude Code credentials (`agent/anthropic_credentials.py:691-712`).

## Q2 — Local stdio MCP client per profile

**PROVEN** (source + config reference; live server launch NOT_PROBED —
no model turn was run, only config-layer reads).

- A local stdio server is a first-class `mcp_servers.<name>` entry:
  `command` (executable), `args`, `env` mapping, `cwd` is resolved per
  entry (`website/docs/reference/mcp-config-reference.md:20-22,48-50`;
  launch tuple `(command, env, cwd)` in
  `tools/mcp_tool_transport.py:125-136`, spawned via the MCP SDK stdio
  client in `_run_stdio`, `mcp_tool_transport.py:354-426`).
- Tool allowlist: `mcp_servers.<name>.tools.include` (whitelist, exact
  names or fnmatch globs) and `.tools.exclude` (blacklist); include wins
  when both are set; explicit `include: []` registers nothing
  (`mcp-config-reference.md:114-151`; runtime `_tool_filters` in
  `hermes_cli/mcp_config.py:218-230`).
- Environment passing: string values anywhere in a server entry (`env`,
  `args`, `url`, …) may use `${VAR}` / `${env:VAR}` refs, resolved from
  the ACTIVE profile's secret scope with process-environment fallback
  (`mcp-config-reference.md:75-86`; safe-env build
  `_config._build_safe_env(config.get("env"))` at
  `mcp_tool_transport.py:127`). Per-profile secrets therefore work the
  same way as Q1: put the MCP token in that profile's `.env`.
- Startup/timeouts: `connect_timeout` per server entry (default 60 s,
  `mcp-config-reference.md:58`; enforced on `session.initialize()` and on
  `hermes mcp add --connect-timeout`, `mcp_config.py:435-464,628-676`);
  per-tool-call budget `_DEFAULT_TOOL_TIMEOUT = 300 s`
  (`tools/mcp_tool_common.py:41`, wired as `tool_timeout` in
  `tools/mcp_tool.py:325`). OAuth servers add `oauth.timeout`
  (`mcp.md:426`). `mcp_servers` itself is read from the active profile's
  config (`mcp_config.py:210-213` via `load_config()`), so each profile
  can declare its own `homelab-ops-mcp` entry.
- Server exits mid-call: the stdio session runs inside a managed task with
  a reconnect loop — a transport TaskGroup drop maps to a clean
  `"reconnect"` (respawn + re-handshake) rather than a hot loop
  (`mcp_tool_transport.py:481-507`); orphaned children of failed attempts
  are reaped before respawn (`mcp_tool_transport.py:392-397`,
  lifecycle reaper `tools/mcp_tool_lifecycle.py:244-391`); connect-retry
  cooldowns are dropped on restart so recovery re-attempts immediately
  (`mcp_tool_lifecycle.py:109-117`). A dead child found BEFORE dispatch is
  safe to recover: the transport respawns and retries the call once (no
  call reached the server), and a child that dies again immediately parks
  with "do NOT retry this tool"
  (`tools/mcp_tool_handlers.py:35-40,_handle_stdio_child_exited_and_retry`,
  `:273-304`). A MID-CALL stdio death is instead ambiguous outcome: the
  server may have applied a side effect before its response pipe
  disappeared, so Hermes reconnects for future calls but NEVER replays
  that operation — it returns `outcome_uncertain=True` with "Do NOT retry
  automatically; inspect the external state first"
  (`tools/mcp_tool_handlers.py:43-44`, `:303-304`). The same UNKNOWN
  boundary holds for an expired transport session mid-write
  (`_SESSION_OUTCOME_UNCERTAIN_MSG`, `:48-52`: "NOT automatically retried
  to avoid a duplicate side effect … Verify whether the operation took
  effect (e.g. with a read-only tool) before re-invoking it"). No live
  model turn was run here, so a subsequent model retry is NOT_PROBED and
  must not be assumed: after an outcome-uncertain error the next mutation
  requires reconciliation (read-only state check) before any re-invocation,
  per the AGENTS.md invariant that UNKNOWN never permits replay. The
  child stderr is preserved to the MCP stderr log for diagnosis
  (`mcp_tool_transport.py:415-426`, `hermes_cli/logs.py:51`).

## Q3 — Exit codes 0/1/75/78 → card fate; never-retry config for mutating cards

**PROVEN live** on scratch `kanban.db` files (WAL) via the installed venv:
`dispatch_once` with a fake `spawn_fn` (writes the worker's
`[kanban-worker-exit] rc=<code>` trailer to the scratch worker log, returns
a dead PID) followed by `detect_crashed_workers` with
`HERMES_KANBAN_CRASH_GRACE_SECONDS=0`. Cards: `assignee=default`,
`--max-retries 0`, dispatcher `failure_limit=1`. Observed:

| Worker exit | Run booked | Card lands | `consecutive_failures` | Auto-retry? |
|---|---|---|---|---|
| `1` (ordinary failure) | `crashed` (+ `gave_up`, limit_source `task`) | `blocked`, `last_failure_error="pid … exited with code 1 …"` | 1 | No: non-sticky `gave_up`, but `failures(1) >= effective_limit(0)` holds it in `recompute_ready`; `promoted: 0` observed |
| `75` (`EX_TEMPFAIL`, quota wall) | `rate_limited` (NOT `crashed`; excluded from the crashed return) | back to `ready`, failure counter untouched (`0`), no `gave_up` | 0 | Yes — spaced by the rate-limit cooldown (`HERMES_KANBAN_RATE_LIMIT_COOLDOWN_SECONDS`, default 300 s; `kanban_db_dispatch.py:76-80,1525-1583`). **This is the one hole in "never retry".** |
| `78` (`EX_CONFIG`, revoked credential / gone model / broken TLS) | `crashed` + `gave_up` with `terminal_provider: true` | `blocked` (**sticky** — `recompute_ready` skips; needs `hermes kanban unblock`) | 1 | No |
| `0` while still `running` (no terminal board call) | `protocol_violation` (+ `gave_up` at budget) | `blocked` (**sticky**) | 1 (violation-only budget decides the trip — `_account_crashes` uses it, then `_record_task_failure` increments `consecutive_failures`; `kanban_db_dispatch.py:1230,1391`) | No |

Event trail for the `rc=1` card (proves the funnel):
`created → claimed → tip_scratch_workspace → spawned → crashed → gave_up`.
Stickiness observed via `_has_sticky_block`: `rc=1 → False` (counter-held),
`rc=78 → True`, `rc=0 → True`.

Source anchors: constants `KANBAN_RATE_LIMIT_EXIT_CODE = 75` /
`KANBAN_TERMINAL_PROVIDER_EXIT_CODE = 78` (`kanban_db.py:307-314`); mapping
`_single_query_exit_code` (`cli_single_query.py:152-197`); classification
`_classify_dead_worker_exit` (`kanban_db_dispatch.py:1072-1131`); breaker
`_record_task_failure` (`kanban_db_dispatch.py:1351-1465`, threshold
`failures >= effective_limit` with per-task override winning,
`kanban_db_dispatch.py:1393-1400`); sticky definition
(`kanban_db.py:2003-2028`); user-facing table
(`website/docs/user-guide/features/kanban.md:575-630,1442-1443`).

Never-retry recipe for a mutating card: `--max-retries 0` + dispatcher
`failure_limit` low (e.g. `1`). Result: exit `1`/`0`/`78` block the card
on the first attempt. Caveats: (a) exit `75` still requeues by design —
no `disable_75_78` switch exists (ABSENT as a named toggle, confirmed in
the base doc Q3); a quota wall during a mutation therefore re-runs the
card, so the mutation itself must be idempotent or externally fenced;
(b) the `rc=1` (plain-crash) block on a `max_retries=0` card is
counter-held, NOT sticky, but with the per-task override in place neither
raising the dispatcher `failure_limit` nor reassigning to a fresh profile
releases it: the override wins (`kanban_db_dispatch.py:1393`,
`kanban_db.py:2099-2109`), and after a counter reset `0 >= 0` still
holds the card (`promoted: 0` observed for both; see recovery table in
the method note). The `78`/`0` blocks stay sticky until explicit
`unblock` regardless. The working release is explicit `hermes kanban
unblock <id>` (orchestrator-only surface; resets `consecutive_failures`
to 0 and restores `ready`) or changing the per-task override itself.
Contrast `max_retries=1`: the same first `rc=1` blocks the card, but a
reassignment (counter reset 1→0, and `0 >= 1` is false) DOES promote it
back to `ready` (`promoted: 1` observed) — so `0` and `1` are not
interchangeable for recovery planning.

## Q4 — Runner-driven reassignment (escalation) and self-block with reason

**PARTIAL** — the two halves split:

- Self-block with reason from inside a worker: **PROVEN** (source).
  `kanban_block` is a worker-lifecycle tool (`tools/kanban_tools.py:811`,
  in `_RUN_LIFECYCLE_TOOLS`, `kanban_tools.py:111-114`), guarded to the
  worker's OWN card (`_worker_guard` → `_enforce_worker_task_ownership`,
  `kanban_tools.py:250-300`) with run-ownership CAS (`expected_run_id`),
  transitioning `running → blocked` with a required human-readable
  `reason` (+ optional `kind`) via `kb.block_task`.
- Runner → planner escalation of the SAME card: **PARTIAL, supported only
  through the review lifecycle.** A dispatcher-owned worker CAN change its
  existing card's assignee through `kanban_request_review(reviewer=...)`
  (`tools/kanban_tools.py:879`, `hermes_cli/kanban_db.py:3362` — the
  review handoff reassigns the card to the reviewer), and the reviewer can
  hand it back via `kanban_request_changes` (`kanban_tools.py:919-931`,
  `kanban_db.py:3430-3438`, implementer recovered from the latest
  `review_requested` event). Observed live through the actual worker tool
  handler with task/run environment bindings: the original card landed
  `review` with assignee `planner`. ABSENT is only a general-purpose
  worker `assign`/`reassign` tool and any reassignment that keeps the
  implementer lane: the operator-side `assign_task` / `reassign_task`
  (`kanban_db.py:1481-1511,2529-2544`) are exposed only to operator paths
  (CLI/dashboard), and `assign_task` REFUSES a still-running (claimed)
  card (`RuntimeError`, must `reclaim_first`). A dispatcher-spawned worker
  therefore CANNOT hand its own card to another profile while staying in
  the implementer lane.
- Worker-visible tool inventory (registration order,
  `kanban_tools.py:1293-1315`): `kanban_show`, `kanban_complete`,
  `kanban_block`, `kanban_schedule`, `kanban_request_review`,
  `kanban_request_changes`, `kanban_heartbeat`, `kanban_comment`,
  `kanban_attach`, `kanban_attach_url`, `kanban_attachments`,
  `kanban_create`, `kanban_link`. `kanban_list` and `kanban_unblock` are
  orchestrator-only (`_ORCHESTRATOR_TOOLS`, `kanban_tools.py:1294`; `kanban
  unblock` is likewise orchestrator-only on the CLI, `kanban.py:1022`).
- Supported escalation shapes (source-evidenced): (a) the runner creates
  a NEW card with `assignee=planner` via `kanban_create` (allowed for
  workers; dispatcher spawns any assignee that passes `profile_exists`
  + `dispatch_profiles`, `kanban_db_dispatch.py:2049-2065,1696-1760` —
  and a reassignment resets the failure streak, `kanban_db.py:1495-1500`,
  so the planner card starts fresh); (b) `kanban_request_review` with
  `reviewer=<planner-profile>` moves the card to `review` AND reassigns
  it to the reviewer (`kanban_db.py:3289-3300`, reviewer must be an
  installed profile, `kanban_tools.py:893-898`), and the review lane IS
  dispatched (review rows enumerated + spawned in the same tick,
  `kanban_db_dispatch.py:2362,2389-2421`, gated by
  `review_dispatch_enabled()`, `:1794`); (c) an operator (or a
  non-worker orchestrator context) reassigns via CLI/dashboard
  after reclaim.

## Q5 — `max_in_progress_per_profile` semantics for a cap of 1

**PROVEN** (source + live tick on a scratch board with `runner`/`planner`/`default`
profiles present).

- Key: `kanban.max_in_progress_per_profile` (positive int; default `None`
  = no cap; `config_defaults.py:1926-1932`, base doc Q2). Per tick the
  dispatcher counts `running` rows per assignee from the DB, then refuses
  to spawn once `current >= cap`, recording
  `skipped_per_profile_capped(task_id, assignee, current)` — a
  "busy, retry later" deferral to the next tick, distinct from
  `skipped_unassigned` ("needs routing")
  (`kanban_db_dispatch.py:2066-2073,2340-2380`). In-tick spawns increment
  the in-memory counter so later rows in the SAME tick respect the cap
  (`_count_spawn`, `kanban_db_dispatch.py:2089-2093`).
- For the runner (`cap = 1`): at most one `running` card with
  `assignee=runner` system-wide per board DB **along the controlled
  dispatcher path** — a second ready card waits for the next tick after
  the first leaves `running` (complete / block / crash-reclaim). Observed
  live: dry-run dispatch with `cap=1` produced one spawn and one capped
  deferral. This is NOT a board-wide execution fence: `claim_task` itself
  does not enforce the cap — two direct claims for one profile produced
  two running cards on the scratch board (`direct_claims_running: 2`
  observed). The cap is per assignee and per board DB, not a lock on any
  infrastructure resource. Caveats: (a) the count is per board DB — two
  homes (or two boards) sharing nothing each enforce their own cap; one
  dispatcher per profile per DB is still required (base doc Q1 safety
  note); (b) the cap gates SPAWN only, not claims held by dead workers —
  a wedged worker still occupies the slot until reclaim (TTL / crash
  sweep / heartbeat backstop, Q6); (c) values `<= 0` / non-int disable
  the cap (`kanban_db_dispatch.py:2367-2374`), so `0` does NOT mean "run
  none".

## Q6 — Claim / heartbeat / stale-reclaim when a worker dies mid-card

**PROVEN** (source + the Q3 live probe deaths, which exercised exactly
this path).

- Claim: atomic CAS `UPDATE … SET status='running' … WHERE status='<source>'
  AND claim_lock IS NULL`, `rowcount != 1` = lost, under `BEGIN IMMEDIATE`
  + WAL (base doc Q6; `kanban_db.py:2149-2228`). Observed live: dispatched
  card moved `ready → running` with `claim_lock=<host>:<pid>` (the claimer
  id is built as `<host>:<pid>` from the real machine hostname plus PID,
  `kanban_db.py:1019-1027` — the placeholder here is a documentation
  substitution, never a measured lock value).
- Heartbeat: worker tool `kanban_heartbeat` extends `claim_expires` AND
  writes a heartbeat event (`kanban_tools.py:932-948` →
  `heartbeat_claim`, `kanban_db.py:2316-2340`); TTL env
  `HERMES_KANBAN_CLAIM_TTL_SECONDS` (default 900 s,
  `kanban_db.py:279-300`); in-process liveness is additionally bridged
  from API traffic (`_touch_activity`); the dispatcher extends (not
  reclaims) a TTL-expired claim whose host-local worker PID is still
  alive (`claim_extended` event, `kanban_db.py:2457-2493`) — with a 1 h
  wedged-worker backstop (`DEFAULT_CLAIM_HEARTBEAT_MAX_STALE_SECONDS`,
  `kanban_db.py:288`) that reclaims a live-but-progressless worker.
- Death mid-card (observed live, Q3): the next tick's
  `detect_crashed_workers` (`kanban_db_dispatch.py:1296-1318`) reaps the
  dead PID (past the 30 s fork-grace, `kanban_db.py:305-319`), classifies
  via the exit trailer (`_classify_dead_worker_exit`), restores the
  SOURCE phase (`ready`, or `review` for reviewer runs —
  `_retry_status_for_run`, `kanban_db.py:2261-2273`), closes the run
  (`crashed` / `rate_limited` / `reclaimed`), appends the event, then
  books the breaker (`_account_crashes` → `_record_task_failure`).
  Stale-TTL death (worker alive check impossible, e.g. host reboot)
  follows the parallel path `release_stale_claims`
  (`kanban_db.py:2342-2447`): kill attempt → CAS restore of source phase
  → `reclaimed` run/event → breaker accounting (a reclaim COUNTS toward
  the breaker since #111306 — no silent infinite reclaim loop).
- Claim CAS is one owner per claimable state — NOT an at-most-once
  dispatch / never-replay guarantee. Restoring `ready`/`review` after a
  death or reclaim deliberately permits another successful claim and
  another dispatch. Re-derived live on the scratch DB: a two-tick
  fake-spawn probe spawned the same exit-75 card twice with
  `max_retries=0` (rate-limit cooldown explicitly zero for the probe),
  opening two runs (`same_card_spawn_count: 2, run_count: 2,
  second_tick_rate_limited: true`); and two sequential claims of one card
  after reclaim got distinct run ids (`distinct_runs: true`) while a
  competing claim during the first ownership returned `None`. Source:
  `_claim_and_open_run` (`kanban_db.py:2149`), retry-state restoration
  (`:2261`), stale release (`:2397`), dead-worker classification
  (`kanban_db_dispatch.py:1097`). What CAS gives you is concurrent-claim
  exclusion (only one winner per claimable state) plus run-ownership
  binding — NOT "the card runs once". A worker that already mutated
  Proxmox/SSH state and then dies is re-dispatched from the source phase
  with prior attempts as context only. External idempotency (durable
  intent, idempotency keys on the mutating `homelab-ops-mcp` tools,
  pre-flight state checks, reconciliation before retrying an UNKNOWN
  mutation) is therefore mandatory regardless of the breaker settings —
  pre-flight reads alone do not establish an atomic mutation fence.

## Checked version + gaps (recommendation only — upgrading is an owner gate)

- Checked/sufficient source version for Q1–Q6: **v0.21.6** (the pinned
  checkout; upstream `908e4a4b`, install stamp `818c13be`). Everything
  above was observed in it; no newer feature is required for the listed
  set. The true minimum is NOT_PROBED/unknown, and the claim stays
  conditional on the unprobed model/MCP execution paths and the
  review-lane-only escalation capability.
- Gaps / qualifications for the owner:
  1. Worker-side cross-profile escalation exists ONLY through the review
     lifecycle (`kanban_request_review(reviewer=planner)` handoff, return
     via `kanban_request_changes`) — the scheme must use that or
     `kanban_create(assignee=planner)` fan-out, not in-place reassignment
     in the implementer lane.
  2. Exit `75` always requeues past `--max-retries 0` — mutating tools
     must be idempotent regardless of the breaker setting.
  3. The CLI binary still does not boot in this environment
     (`no dependency environment is committed`; `pm repair` needs network
     and would mutate the install) — CLI-surface evidence above is
     source + venv-import level, except Q3/Q5/Q6 which are live at the DB
     layer. `hermes --version` already flags `Update available`.
  4. Two dispatchers on one `kanban.db` still race (one dispatcher per
     profile per DB; board-scoped tick lock is best-effort) — unchanged
     from the base document.
  5. No end-to-end run with a real stdio MCP server or a real model call
     was made (forbidden here): first live validation should be a
     non-mutating stdio probe server + a `--max-retries 0` scratch card
     before any Proxmox-mutating tool is wired.
  6. The dispatcher spawn cap (`max_in_progress_per_profile`) bounds only
     the controlled dispatcher path; direct claims bypass it, and it is
     per assignee per board — not a lock on any guest or infrastructure
     resource.

## Method note (reproducibility)

- Read-only source commands against the installed checkout (never edited):
  `hermes --version`, content search over `hermes_cli/kanban*.py`,
  `hermes_cli/config*.py`, `hermes_cli/profiles.py`,
  `hermes_cli/mcp_config.py`, `hermes_cli/cli_single_query.py`,
  `tools/kanban_tools.py`, `tools/mcp_tool*.py`,
  `plugins/model-providers/{anthropic,zai}/__init__.py`,
  `website/docs/{user-guide/features/kanban.md,user-guide/features/mcp.md,
  reference/mcp-config-reference.md}`, `cli-config.yaml.example`.
- Live probes (installed venv python ONLY, scratch `HERMES_HOME` values
  ONLY, env `HERMES_KANBAN_DB` unset — default DB path under each scratch
  home; per-probe env noted below): `init_db` → `create_task` →
  `dispatch_once` (fake `spawn_fn`: append trailer
  `[kanban-worker-exit] rc=N` to the scratch worker log, return dead PID
  `999999`) → assertions on `status`/`consecutive_failures`/
  `last_failure_error` → `detect_crashed_workers` → `_has_sticky_block`
  per card → `recompute_ready`. Probe scripts remain outside the
  worktree under `/home/<user>/scratch/p1b-v2-20261013/` (mode `0700`); the
  real Hermes home was never written. Claim locks are shown ONLY as the
  documentation placeholder `<host>:<pid>` — the real claimer id embeds
  the machine hostname (`_claimer_id`, `kanban_db.py:1019-1027`), so no
  measured lock value is ever printed.
  - Q3 exit-code matrix (base home): 4×
    `create_task(assignee=default, max_retries=0)` → `dispatch_once`
    (fake spawn, `HERMES_KANBAN_CRASH_GRACE_SECONDS=0`,
    `failure_limit=1`) → exit-code table above. Event trail for `rc=1`:
    `created → claimed → tip_scratch_workspace → spawned → crashed →
    gave_up`; `_has_sticky_block`: `rc=1 → False`, `rc=78 → True`,
    `rc=0 → True`.
  - Claim-CAS re-derivation (base home, fresh DB): exit-75 card with
    `max_retries=0`, `HERMES_KANBAN_RATE_LIMIT_COOLDOWN_SECONDS=0` +
    `HERMES_KANBAN_CRASH_GRACE_SECONDS=0`, two `dispatch_once` ticks →
    `{"same_card_spawn_count": 2, "run_count": 2, "max_retries": 0,
    "second_tick_rate_limited": true, "failures": 0, "status_after":
    "running"}`; sequential claims after reclaim → `{"distinct_runs":
    true}` with the competing mid-ownership claim returning `None`
    (`probe_cas.py`).
  - Recovery re-derivation (`rec/` home, fresh DB): `rc=1` card with
    `max_retries=0` blocks with `failures=1`; `recompute_ready(100)` →
    `promoted: 0`, still `blocked`; `assign_task` to `planner` resets
    failures to 0 but `recompute_ready(100)` → `promoted: 0`, still
    `blocked`; `unblock_task` → `["ready", 0]`. Contrast card with
    `max_retries=1`: same first block, but after reassign
    `recompute_ready(1)` → `promoted: 1`, status `ready`
    (`probe_recovery.py`).
  - Cap + review-handoff re-derivation (`cap/` home, fresh DB):
    `dispatch_once(dry_run, max_in_progress_per_profile=1)` →
    `{"dry_spawned": 1, "dry_capped": 1}`; two direct `claim_task` for
    `runner` → `{"direct_claims_running": 2}`; worker-side
    `_handle_request_review(reviewer=planner)` with task/run env bindings
    → `{"status": "review", "assignee": "planner"}` (`probe_cap.py`).
- Model-call-dependent claims (Anthropic vs GLM routing, live MCP server
  launch, gateway-embedded dispatch) are labelled NOT_PROBED with the
  reason, not inferred.

---

NOT part of this document's claims: `go test ./...` fails in a scratch
export on the exact base too (environmental, 3 packages); this document is
docs only.
