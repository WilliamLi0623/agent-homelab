# Hermes Kanban capability verification (WP1) — 2026-10-12

Pinned subject: **Hermes Agent v0.21.6** (installed for the dev user;
`hermes --version` reports `Hermes Agent v0.21.6 (2026.9.24) · upstream 908e4a4b`;
install stamp commit `818c13be1dc4fd28987e1e881a9408224afd4535`).
Evidence below is source reads against the installed checkout plus a
stdlib-level SQLite probe on a scratch DB. No gateway was started, no model
call was made, and the real Hermes home was never touched.

Probe environment and hard constraints observed:

- Every probe ran with `HERMES_HOME=/home/<user>/scratch/wp1-hermes-kanban-20261012`
  (mode `0700`, freshly created, left in place). The real home
  (`/home/<user>/.hermes`: `kanban.db` absent there; live `state.db` present) was
  only listed, never opened for write.
- The installed `hermes` launcher currently refuses to boot for ANY command
  (including `hermes kanban --help`): `hermes_bootstrap.py` →
  `activate_dependencies` → `pm/environments.py:445` raises
  `no dependency environment is committed for this install; run 'hermes pm repair'`.
  `pm repair` needs network and would mutate the install, both forbidden here,
  so CLI-level evidence is NOT_PROBED and all functional evidence below comes
  from source reads (exact `file:line`) plus the scratch-DB probe in Q6.
- Source root cited below as `<hermes-agent>` =
  the installed checkout for the dev user (read-only; never edited).
  Upstream paths only; no hostnames, addresses, tokens, or emails appear.
- Verdict labels: PROVEN (observed), PARTIAL (present but bounded or
  indirectly evidenced), NOT_PROBED (needs a model call / network / bootable
  CLI), ABSENT (looked for, not found).

## Q1 — Dispatcher, heartbeat, reclaim, idempotency, limits, orphans, gateway dispatch, profiles, hooks

**PROVEN.** All named capabilities exist in v0.21.6 with these accepted
config keys (all under the `kanban:` mapping in `config.yaml`; defaults from
`<hermes-agent>/hermes_cli/config_defaults.py:1886-1956`):

| Asked capability | Config key as accepted | Evidence |
|---|---|---|
| Kanban dispatcher (tick loop) | `dispatch_interval_seconds` (default 60) | `config_defaults.py:1901`; tick entry `kanban_db_dispatch.py:1953` (`dispatch_once`), daemon `kanban_db_dispatch.py:2979` (`run_daemon`) |
| Heartbeat | (worker tool `kanban_heartbeat`; claim TTL env `HERMES_KANBAN_CLAIM_TTL_SECONDS`) | `tools/kanban_tools.py:932`; `heartbeat_claim` in `kanban_db.py:2316`; TTL default `kanban_db.py:279` (`DEFAULT_CLAIM_TTL_SECONDS = 15*60`); wedged-worker backstop `kanban_db.py:288` (`DEFAULT_CLAIM_HEARTBEAT_MAX_STALE_SECONDS = 3600`) |
| Stale-dispatch reclaim | `dispatch_stale_timeout_seconds` (default 14400; 0 = off) | `config_defaults.py:1947`; reclaimer `release_stale_claims` in `kanban_db.py:2342` |
| Idempotency keys | CLI `--idempotency-key` on create; `idempotency_key` task column + index | `kanban_parser.py:181,231`; `kanban_db_connect.py:847` (column DDL), `kanban_db_connect.py:953` (`idx_tasks_idempotency`) |
| failure_limit | `failure_limit` (default 2) | `config_defaults.py:1904`; breaker `kanban_db_dispatch.py:1351-1398` |
| Per-task max_retries | CLI `--max-retries N`; `max_retries` task column (NULL = fall through to dispatcher `failure_limit`) | `kanban.md:949`; `kanban_db.py:869-872` (column comment); precedence `kanban_db_dispatch.py:1366-1398` |
| Per-task max_runtime_seconds | CLI `--max-runtime 30m\|2h\|1d\|<seconds>`; `max_runtime_seconds` task column; killer `enforce_max_runtime` | `kanban.md:948`; `kanban_db.py:840` (column); `kanban_db_dispatch.py:649-677` |
| reconcile_orphans | `reconcile_orphans` (default True) | `config_defaults.py:1951`; tick wiring `kanban_db_dispatch.py:1966,2196` |
| dispatch_in_gateway | `dispatch_in_gateway` (default True) | `config_defaults.py:1896` |
| dispatch_profiles | `dispatch_profiles` (None = any profile; set = fail-closed allowlist) | `config_defaults.py:1938`; predicate `kanban_db_dispatch.py:1696-1760` |
| Task hooks | `kanban_task_claimed` / `kanban_task_completed` / `kanban_task_blocked` | `hermes_cli/plugins.py:162` (registry); fired in `kanban_db.py:2227,2761,3231-3233`; docs `website/docs/user-guide/features/kanban.md:707` (claimed fires in dispatcher process, completed/blocked in worker process) |

Dispatcher safety notes (source only): one dispatcher per profile is
required — two dispatchers on one `kanban.db` race for claims
(`config_defaults.py:1883-1885`); each tick additionally takes a
non-blocking board-scoped dispatch lock (`test_kanban_dispatch_lock.py`
docstring; `kanban_db_dispatch.py:1971`). The CLI `dispatch` verb itself is
marked DEPRECATED in favour of the gateway-embedded dispatcher
(`kanban_parser.py:378-380`).

## Q2 — Per-assignee concurrency limit

**PROVEN.** Key: `kanban.max_in_progress_per_profile` (positive int; default
`None` = no per-profile cap). Evidence: `config_defaults.py:1926-1932`
("no single profile runs more than N workers even if the global caps allow;
blocked tasks defer to the next tick"). Sibling global cap:
`kanban.max_in_progress` (default `None` = derived from host memory,
`MemTotal / 512 MiB` clamped to `[2, 8]`; `config_defaults.py:1915-1925`).

## Q3 — Worker exit codes 75 and 78, disable, requeue/card-replay semantics

**PROVEN.**

- Exit 75 = `KANBAN_RATE_LIMIT_EXIT_CODE` (BSD `EX_TEMPFAIL`): provider
  rate-limit / billing wall. The run is booked `rate_limited` and the card is
  released back to its source phase (`ready`, or `review` for reviewer runs
  via `_retry_status_for_run`) WITHOUT counting a failure, so a quota window
  can never trip the breaker. Evidence: `kanban_db.py:307-309`;
  `cli_single_query.py:156-162`; `_classify_dead_worker_exit`
  `kanban_db_dispatch.py:1097-1106`; mapping `_exit_code_kind`
  `kanban_db_dispatch.py:249-257`.
- Exit 78 = `KANBAN_TERMINAL_PROVIDER_EXIT_CODE` (BSD `EX_CONFIG`): terminal
  provider error (credential revoked 401/403, model gone 404, TLS broken).
  The dispatcher trips the breaker on the FIRST occurrence (no spending of
  the `failure_limit` budget) and parks the card `blocked` with
  `terminal_provider: true`. Evidence: `kanban_db.py:311-314`;
  `cli_single_query.py:163-167`; `kanban_db_dispatch.py:1107-1118`;
  run-outcome table in `kanban.md:1443`.
- Disable: no dedicated `disable_75_78` switch was found (**ABSENT** as a
  named toggle). Behaviour is modulated indirectly: 75 goes through the
  rate-limit cooldown (`HERMES_KANBAN_RATE_LIMIT_COOLDOWN_SECONDS`, default
  300 s; `kanban_db_dispatch.py:76-80`); 78 trips the breaker immediately by
  design. Setting per-task `--max-retries 1` makes ANY first non-success
  attempt block the card, which subsumes the 75-requeue path into a block.
- Requeue replay: a 75-requeue does NOT replay the card's completed work —
  the card returns to `ready`/`review` and the retry worker receives prior
  attempts as context (`build_worker_context`; `_CTX_MAX_PRIOR_ATTEMPTS = 10`,
  `kanban_db.py:328`). The completed event embeds a 400-char summary for
  handoffs (`kanban.md:1382`). Crash/timeout/reclaim can never silently turn
  a reviewer run into an implementation run (`_retry_status_for_run`,
  `kanban_db.py:2261-2273`).

## Q4 — Dispatched worker as a non-Hermes external CLI

**PROVEN (negative, as expected).** No. The spawn path is hardcoded to a
Hermes worker: `_worker_argv` builds `hermes -p <profile> --cli
--accept-hooks ... chat -q "work kanban task <id>"`
(`kanban_db_dispatch.py:2743-2777`); `_default_spawn` launches exactly that
argv via `subprocess.Popen` (`kanban_db_dispatch.py:2831-2960`). There is no
`worker_command` / `executor` / external-CLI config key; the spawn function
is only substitutable in-process (`spawn_fn` parameter for tests), not via
configuration.

## Q5 — REST or WebSocket API suitable for a read-only UI

**PROVEN.** The bundled dashboard kanban plugin exposes a REST + WebSocket
surface, documented in `website/docs/user-guide/features/kanban.md:871-896`
(all routes under `/api/plugins/kanban/`):

- Read-only reads sufficient for a monitor UI: `GET /board`,
  `GET /tasks/:id` (task + comments + events + links + `runs[]`),
  `GET /profiles`, `GET /orchestration`, `GET /config`,
  `GET /api/plugins/kanban/workers/active`,
  `GET /api/plugins/kanban/runs/{id}`, `GET /api/plugins/kanban/inspect`,
  plus `WS /events?since=<event_id>` (live `task_events` tail; WAL mode keeps
  the read loop from blocking claim transactions, `kanban.md:925`).
- Caveats for read-only use: (a) the surface also carries write verbs
  (`POST/PATCH/DELETE /tasks…`, `POST /dispatch…` nudges the dispatcher) —
  a strictly read-only UI must be enforced one layer up (reverse proxy or a
  trimmed client), it is not a server mode; (b) plugin routes are
  unauthenticated by design on localhost and the docs warn against
  `hermes dashboard --host 0.0.0.0` on a shared host (`kanban.md:913-921`).
  The GUI itself is a thin read-through-the-DB / write-through-`kanban_db`
  layer with no domain logic (`kanban.md:845-868`).

## Q6 — Atomic claim and WAL behaviour on a scratch kanban.db

**PROVEN** by a scratch-DB probe reproducing the documented claim CAS.

- Documented mechanism (source): `kanban_db.py:1-14` (module docstring:
  "WAL + `BEGIN IMMEDIATE` + compare-and-swap on `tasks.status`/`claim_lock`
  — SQLite serializes writers so one claimer wins, losers see zero rows");
  the CAS itself is `_claim_and_open_run` (`kanban_db.py:2149-2193`):
  `UPDATE tasks SET status='running', … WHERE id=? AND status='<source>' AND
  claim_lock IS NULL`, `rowcount != 1` = lost; wrapped in `write_txn`
  (`kanban_db_connect.py:1241-1250`, `BEGIN IMMEDIATE` with boundary retry).
  Connections use WAL + long busy timeout (`kanban_db_connect.py:52-84`,
  and `sqlite_util.py:31-75`).
- Live probe (stdlib `sqlite3` only, no Hermes imports, no model, no
  network): on a fresh scratch DB
  (`/home/<user>/scratch/wp1-hermes-kanban-20261012/probe-kanban.db`,
  `PRAGMA journal_mode=WAL`, file removed after the run) two threads
  rendezvoused on a barrier and issued the identical CAS
  (`BEGIN IMMEDIATE; UPDATE … WHERE id='probe-card-1' AND status='ready' AND
  claim_lock IS NULL; COMMIT`). Observed output:
  `journal_mode: wal`; `results: {'A': ('won', …), 'B': ('lost', …)}`;
  final row `('probe-card-1', 'running', <winner lock>)`; exactly one winner
  (`assert len(winners) == 1` passed). This mirrors the losers-see-zero-rows
  path (`cur.rowcount != 1 → None`) in `claim_task` (`kanban_db.py:2196-2228`).
- Label rationale: the probe exercises the exact documented SQL + txn
  boundary rather than the unbootable `hermes` binary (see headnote), so Q6
  is PROVEN for the mechanism; end-to-end `claim_task()` through the real
  CLI remains NOT_PROBED until the dependency-env fault is repaired by the
  owner (out of scope here).

## Q7 — Minimum version and security fixes; is v0.21.6 enough?

**PARTIAL.** Everything asked in Q1–Q6 is present in the pinned v0.21.6
checkout (commit `818c13be`), so no upgrade is *required* for the listed
capability set — subject to the Q6 CLI-boot caveat above (an install-health
issue, not a version gap). Minimum-version and security-fix claims are
deliberately NOT made here:

- The kanban doc page names no minimum version and no CVE/security-fix list
  (searched `kanban.md`; only functional text found), and the checkout's
  `SECURITY.md` states the trust model without a versioned fix ledger.
- `hermes --version` already flags `Update available — run 'hermes update'`.
- Recommendation (no action taken — upgrading is an owner gate): the owner
  should compare the pinned commit against upstream release notes for any
  kanban or SQLite/WAL security fixes newer than 2026-09-24 before basing
  scheduler work on this checkout, and separately repair the missing
  committed dependency environment (`hermes pm repair`) so the CLI evidence
  can be re-taken end-to-end.

## Method note (reproducibility)

- Read-only source commands used (all against the installed checkout, none
  modified it): `hermes --version`, `hermes --help`, `git log`, and content
  search over `hermes_cli/kanban*.py`, `hermes_cli/config_defaults.py`,
  `tools/kanban_tools.py`, `website/docs/user-guide/features/kanban.md`.
- The `hermes kanban *` CLI family could not be executed (boot fault above);
  no `pm repair`, no gateway, no provider key, no network.
- Scratch probe script was transient (stdlib only, under `/tmp`, since
  removed); scratch dir `/home/<user>/scratch/wp1-hermes-kanban-20261012`
  (mode `0700`) left in place per the task; probe DB files removed after the
  passing run. Real-home files were never written.
