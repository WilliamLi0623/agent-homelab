# V3 operations

> **Status: frozen legacy operations guide.** Superseded by the
> [D40 architecture](architecture.md) and [current state](CURRENT_STATE.md).
> The D39 revival lane alone operates LXC210 until connection. Controller and
> agentd refuse startup by default in this source. The retained commands
> below authorize no live action.

The controller is the authoritative task interface. Operators use the REST API,
the MCP gateway or the Web UI/BFF; they do not SSH into normal workers. The
dedicated `codexctl` client is retired (removed in S3; `cmd/` no longer holds
it): there is no CLI to install or call. Normal operation is the REST, MCP and
UI paths below, and recovery is the protected REST path with the dedicated
recovery operator token (the `curl` runbook in this document) for UNKNOWN
attempt and release settlement.

**Authentication today.** Ordinary Controller `/v1` routes have no request
authentication (finding B17, `internal/api/server.go:244-260`): anyone who can
reach the Controller port can read tasks and start work. Network placement is
the protection; a host firewall on the Controller guest restricts port 18080
(reported applied 2026-10-09; the rules are not in this repository and were not verified
by the P30 pass). Only the recovery, Session-operator and routing-state routes
check a bearer token. The design for Controller request authentication is
`docs/migration/controller-request-auth-design-2026-10-09.md`; it is design
only and not implemented. See [security](security.md).

`GET /v1/health` reports controller liveness only (always `200`); it does not
prove the dispatcher, workers, or capacity paths work. `GET /v1/ready` returns
`200` only when a dispatcher is configured and `503` otherwise
(`internal/api/server.go:1008-1018`); it still does not prove a worker can be
created. `GET /v1/status` returns `{"controller":"ok","tasks":<count>}` and
nothing else (`internal/api/server.go:1020-1027`). There is no nodes, capacity
or providers inventory route in the Controller route table
(`internal/api/server.go:244-265`); the retired CLI's commands for them only
ever printed "Controller endpoint is not implemented". Recovery
never marks an UNKNOWN outcome from intuition: the protected endpoints below
settle only an operator-observed target with explicit confirmation and
evidence. Each settlement is written to the task event stream with the fixed
operator label `task-recovery-operator` plus the supplied confirmation and
evidence reference (`internal/api/server.go:579,666`); the label does not
identify a person, so put who observed what into `confirmation` and
`evidence_ref`. Each task event stream records observable state transitions and
reconciliation receipts.

`<runner-guest>` and WebCodex remain diagnostics and recovery paths. They are not the
normal task queue, task database, autoscaler, or model router.

## Recorded runtime checkpoint (historical, 2026-09-22/23)

This section records what earlier sessions observed on the live system. It is
not a fresh probe; the P30 pass read code and documents only and did not run
anything against a host. Current status and blockers are in
`docs/CURRENT_STATE.md`.

At the 2026-09-23 updated-image checkpoint (`docs/migration/p27-scale-out-preflight-2026-09-23.md`, section "updated GLM worker image") the active Controller was `<control-guest>` with worker image
`localhost/codex-worker:agentd-glm-chat-ua-b88eb21e`. A GLM-5.3 Flash task on
that image was recorded as passing Controller validation, creating a local
commit, and completing the guarded worker-release lifecycle. The coding-agent
User-Agent the GLM adapter sends is built as
`codex_cli_rs/<version> (<OS> <version>; <arch>) <terminal>`
(`internal/muse/chat.go:131`).

That checkpoint covers one GLM Chat Completions worker task. It does not prove
the OpenAI direct regression matrix or all P25 failure-injection and isolation
cases. A separate remote Linux test verified Codex CLI 0.155.0 → Muse Responses
→ one file tool workflow, three dependent terminal calls, and two independent
commands in one turn; details and limits are in
[`p26-responses-provider-probe-2026-09-22.md`](migration/p26-responses-provider-probe-2026-09-22.md).
That is not a Controller-dispatched Muse task.

The checkpoint also recorded a Controller statically configured for
`glm-5.3-flash` / `chat-completions` / `max` (the `CODEX_MODEL*` variables the
Controller still reads, `cmd/controller/config.go:74-91`). Do not assume the
current deployment matches it. In the code on main, a new or retried attempt
must receive a validated route snapshot: the Controller resolves it from the
routing mode (`normal` → OpenAI `gpt-6-luna`, `quota_fallback` → GLM-5.3 Flash
for the worker role; `internal/modelrouter/routes.go:121-143`) and the
`CODEX_OPENAI_ROUTE_*` and `CODEX_CCH_ROUTE_*` Secret references. Without that
configuration `POST /v1/tasks/{id}/attempts` and `.../retry` return `503`
"worker route is not available" (`internal/api/server.go:693-707,734-741`).
The route is frozen on the attempt and revalidated at dispatch
(`internal/api/server.go:423-436`). This applies to Controller-backed creation: MCP
`start_attempt` and `retry_task` without `MCP_GATEWAY_CONTROLLER_URL` store no
snapshot, and dispatch then returns `409` (`internal/api/server.go:432-435`). When an attempt carries a snapshot, the
Job's model, wire API, reasoning effort, base URL and Secret reference come from
that snapshot rather than from the Controller's static `CODEX_MODEL*` variables
(`internal/executor/k3s/kubernetes_runtime.go:178-183`); without a snapshot, a request whose model profile differs from the adapter's configured one is rejected at Job creation (`kubernetes_runtime.go:173-175`). What the live
deployment is configured with, and whether OpenAI or Muse attempts work end to
end through the Controller, is not proven here and must not be inferred from the
standalone Codex CLI test. The routing mode changes only through the protected
`POST /internal/v1/routing-state` route (see "Other protected routes"), and that
route is the sink of an automatic switch: `cmd/codex-routing-agent` polls Codex quota (every 30 s by default) and, on a `rate_limit_reached`, credit or usage-depletion signal or `OrdinaryUsageAllowed=false`, posts `quota_fallback`, and posts `normal` again when ordinary usage is allowed (at startup it re-posts the saved generation only after a fresh quota read confirms the same mode; a changed mode is persisted as a new generation before posting, `internal/codexrouting/coordinator.go:47-60,121-160`), with `CODEX_ROUTING_STATE_TOKEN` to this route (`cmd/codex-routing-agent/main.go:29-74,96-97`, `internal/codexrouting/quota.go:26-48`). Running that agent with the routing token therefore enables automatic same-account provider switching. Policy (`AGENTS.md`, D5) keeps automatic switching disabled until its gates pass, so the agent must not be deployed in production; whether it runs anywhere was not verified by this pass.

P28 secret/isolation evidence is in
[`p28-secret-isolation-audit-2026-09-23.md`](migration/p28-secret-isolation-audit-2026-09-23.md);
P29 release checks are recorded in
[`p29-release-ci-2026-09-23.md`](migration/p29-release-ci-2026-09-23.md).

## Sending a task

The operator sends a task to the Controller on `<control-guest>`. The Controller is the
only component that talks to the Proxmox API; an operator does not send a task
directly to `pveproxy`, a dynamic LXC, or a K3s Pod.

The examples below use `http://192.0.2.146:18080`, a documentation-range
placeholder. The real Controller address and port are deployment configuration
(`--listen`, default `127.0.0.1:8080`; `cmd/controller/main.go:29`) and are not
recorded in this repository. Reach the Controller only from loopback, the
Controller guest itself or a host the owner has explicitly added to the
firewall (see "Authentication today" above and [security](security.md));
the Hermes guest is never such a host; the examples are PowerShell and `sh`
but any HTTP client works.

```text
http://192.0.2.146:18080
```

For a health check (PowerShell shown; use `curl -s` on Linux):

```powershell
curl.exe -s http://192.0.2.146:18080/v1/health
curl.exe -s http://192.0.2.146:18080/v1/status
```

A convenient way to create an idempotent Task record over plain REST
(`POST /v1/tasks`, `internal/api/server.go:1029-1061`; the MCP `submit_task`
tool writes the same record directly in SQLite). `repository`, `base_ref`,
`objective` and `idempotency_key` are all required. A first call returns `201`;
repeating the same key returns `200` with the existing Task; reusing a key for a
different request returns `409`:

```powershell
$Controller = "http://192.0.2.146:18080"
$Task = Invoke-RestMethod -Method Post -Uri "$Controller/v1/tasks" `
  -ContentType application/json -Body (@{
    repository = "owner/repo"
    base_ref = "main"
    objective = "Inspect the repository and fix the failing test"
    idempotency_key = "task-20260922-001"
  } | ConvertTo-Json)
```

The REST call above creates the durable Task, but dispatch is still an explicit
sequence: create an Attempt, then dispatch that Attempt with a prompt and
validation command (MCP `start_attempt` + `dispatch_task`, or the `/attempts`
and `/dispatch` REST endpoints below). The Attempt body is optional. Its
`profile` / `model_profile` field is only a legacy worker-role marker: `worker`,
`openai-primary`, `muse-spark-1.3-contributor` and `glm-5.3-flash` are all
accepted and all mean the one `worker` role, anything else is `400`
(`internal/api/server.go:1063-1081`). The Controller, not the caller, resolves
the provider, model and effort from the routing mode, and answers `503` when no
worker route is configured.

The following PowerShell example shows the complete Controller boundary without
placing a Proxmox token in the request. `validation_command` must be a
non-empty array; the Controller appends a fixed execution-contract sentence to
the prompt, and answers `202` on acceptance, `409` when dispatch fails or the
execution spec conflicts with a prior dispatch of the same attempt (every dispatcher
error maps to the same `409` body, including an `UNKNOWN` Job creation, where the
broker keeps the capacity claim: `internal/orchestrator/broker.go:73-75`,
`internal/api/server.go:454-458`; read the attempt and recovery state before any
re-dispatch). The handler also answers `400` for a missing
`attempt_id`, `prompt` or `validation_command`. Every non-conflict error from
`EnsureAttemptExecutionSpec`, including a Store failure, also maps to `400`
(`internal/api/server.go:442-451`); that response does not prove invalid caller input.
The handler answers `404` for
an unknown task or an attempt that does not belong to it, `409` for a missing or invalid
frozen route snapshot, `500` when loading the task, attempt or route fails, and `503`
when no dispatcher is configured (`internal/api/server.go:395-461`):

```powershell
$Controller = "http://192.0.2.146:18080"
$Task = Invoke-RestMethod -Method Post -Uri "$Controller/v1/tasks" `
  -ContentType application/json -Body (@{
    repository = "owner/repo"
    base_ref = "main"
    objective = "Inspect the repository and fix the failing test"
    idempotency_key = "task-20260922-002"
  } | ConvertTo-Json)

$TaskID = $Task.task.id
$Attempt = Invoke-RestMethod -Method Post -Uri "$Controller/v1/tasks/$TaskID/attempts" `
  -ContentType application/json -Body (@{ profile = "worker" } | ConvertTo-Json)

$AttemptID = $Attempt.attempt.id
Invoke-RestMethod -Method Post -Uri "$Controller/v1/tasks/$TaskID/dispatch" `
  -ContentType application/json -Body (@{
    attempt_id = $AttemptID
    prompt = "Inspect the repository, make the smallest safe fix, and run the tests."
    validation_command = @("sh", "-c", "go test ./...")
  } | ConvertTo-Json)
```

The dispatch path is:

```text
Controller
  -> Proxmox clone/start in VMID 3000-3899
  -> K3s node and isolated Job
  -> codex-agentd/Codex
  -> validation and local commit
  -> Controller completion record (validation and local ref) and worker release
```

A background loop in the Controller observes dispatched attempts every five
seconds and completes them. Per-attempt errors are collected in the pass report and
do not stop the loop, but if listing the pending attempts fails (or the loop is
unavailable) `RunOnce` returns an error, `Run` returns, and `startObservationLoop`
logs `controller observation loop stopped` and does not restart it: completion then
happens only through the manual trigger until the Controller restarts
(`internal/orchestrator/observation_loop.go:35-40,69-78`, `cmd/controller/main.go:216-225`); `POST /v1/tasks/{id}/attempts/{attemptID}/complete`
is a manual trigger of the same step (`cmd/controller/main.go:204,216-225`).
Branch push and PR creation are not part of this path: `internal/publication`
is not wired into any binary.

The Controller owns Proxmox lifecycle, credentials, the durable completion
record and cleanup; the worker (`codex-agentd`) prepares the attempt workspace,
runs the validation command and makes the local commit
(`internal/worker/commit.go:14-36`). Do not SSH into a worker to run Codex or to
manually create a commit.

### Dynamic VMID allocation safety

The SQLite `capacity_nodes` ledger is not the only source of truth for a
dynamic VMID: stopped or manually-created Proxmox guests can exist outside the
ledger. Before cloning, the Controller performs a read-only Proxmox status
check and skips any VMID that is already present. If a VMID is acquired by a
different external operation in the small preflight-to-clone window, an exact
`CT <vmid> already exists` response is treated as a deterministic collision;
the uncreated ledger claim is removed and the next candidate is selected
(`internal/capacity/manager.go:128`, `internal/capacity/proxmox.go:305-306`).

Network failures, timeouts, malformed responses, and other ambiguous provider
errors in the clone path remain `UNKNOWN` and are not replayed by that path (the
release path has the separate restart gap described in [recovery](recovery.md)). This distinction
prevents a collision fix from weakening the no-duplicate-side-effect rule.

## Interacting with Codex after dispatch

Use the task and event APIs, rather than an interactive shell in the worker:

```powershell
$Controller = "http://192.0.2.146:18080"
$TaskID = "TASK_ID"
Invoke-RestMethod -Method Get -Uri "$Controller/v1/tasks"
Invoke-RestMethod -Method Get -Uri "$Controller/v1/tasks/$TaskID"
Invoke-RestMethod -Method Get -Uri "$Controller/v1/tasks/$TaskID/events"
Invoke-RestMethod -Method Post -Uri "$Controller/v1/tasks/$TaskID/messages" `
  -ContentType application/json -Body (@{
    body = "Also inspect the failing test output and explain the remaining issue."
  } | ConvertTo-Json)
```

`GET .../events?after=<event-id>` returns events after a cursor (`400` for an
unknown cursor), and `GET .../events/stream` serves the same events as
server-sent events, resuming from `?after=` or `Last-Event-ID`. The stream of a
task that has ended closes once every existing event is written; the stream of an
active task stays open, also past the terminal events of earlier attempts. Other
reads: `GET /v1/tasks/{id}/messages` and `GET /v1/tasks/{id}/attempts`.

Appending a message records a durable user follow-up on the Task without
creating an attempt and without promising live delivery to a running worker.
Continuing the active worker is a separate retained path: `POST
/v1/tasks/$TaskID/turns` (MCP `continue_task`) with `attempt_id`, `body` and
`idempotency_key` delivers one idempotent follow-up turn to the existing
attempt through a configured message sender; it does not open a new
attempt, and answers `503` when no sender is configured
(`internal/api/server.go:770-824`). The REST route alone records one continuation
and one user message per key. The MCP `continue_task` path does not: with a
Controller URL the gateway records a continuation under the caller's key
(`internal/mcp/server.go:306`) and its Controller client then posts `/turns` with a
generated key (`internal/mcp/controller_client.go:89-96`), so the Controller records a
second continuation and a second user message. A review probe on 48e744d recorded
two durable user messages per MCP call (DELIVERED and UNKNOWN). This is a known source
limitation on main; it holds as a single message only once the unmerged Controller-backed
fix lands. Repeating the exact original key still returns the stored record and makes no
second worker call, but does not repair the extra message. Never send a new key. Both paths
require their own preconditions (existing task/attempt, idempotency keys);
neither is SSH, a TTY, or live conversation. What remains unproven in any
given deployment is the configured sender reaching a live worker, not the
durable message/continuation contract itself.

The MCP gateway exposes ten tools: `submit_task`, `start_attempt`,
`dispatch_task`, `get_task`, `list_tasks`, `get_task_events`, `send_message`,
`continue_task`, `cancel_task` and `retry_task` (`internal/mcp/server.go:178-199`).
They cover the same operations as the REST routes but are not the same code
path: `submit_task`, `get_task`, `list_tasks`, `get_task_events`,
`send_message` and `cancel_task` read or write the Controller SQLite file
directly, without the Controller HTTP layer; `dispatch_task`, `continue_task`,
`start_attempt` and `retry_task` go through the Controller HTTP API only when
`MCP_GATEWAY_CONTROLLER_URL` is set (without it the first two fail closed and
the last two write the store directly). Each gateway client authenticates with
its own bearer token and, with a principals file, a per-tool allowlist
([Hermes](integrations/hermes.md)). Neither surface sends credentials to Codex.

To cancel a task or retry a terminal task (cancel needs no body for a first
attempt, otherwise `expected_attempt_id`; `idempotency_key` is optional; retry
accepts the same optional role-marker body as the attempt route):

```powershell
$Controller = "http://192.0.2.146:18080"
$TaskID = "TASK_ID"
Invoke-RestMethod -Method Post -Uri "$Controller/v1/tasks/$TaskID/cancel"
Invoke-RestMethod -Method Post -Uri "$Controller/v1/tasks/$TaskID/retry"
```

`cancel` only records the request: a durable cancellation with the outcome
`CANCELLED` and a `task.cancellation_requested` event
(`RequestTaskCancellation` in `internal/store/execution_cancellation.go`). From
then on the attempt gets no new turn or seal. While work may exist outside the
Controller the reply is `202` and the Task keeps its state. The observation loop
(`internal/orchestrator/execution_maintenance.go`) then settles the cancellation
once the worker is proven stopped or gone: by its own stop receipt, by a Job that
failed with no Pod left to run (see below), by the absence of the Job and its
Pods, or because the records show that no worker turn was ever started. Only then
is the Task `CANCELLED`, with a `task.cancelled` event, and only after that does
the loop release the capacity; without a proof the claim is kept. So neither a
`202` nor the state `CANCELLED` shows that the capacity is free. Send the same
request again to read the recorded cancellation: `state` is `SETTLED` once it is
decided, and `cleanup_state` is `DONE` once the capacity is released. If no
execution or capacity was ever recorded for the attempt, the first reply is
already `200` with both. Any other Task that has ended is refused with `409`, and
so is a cancel without `expected_attempt_id` once the Task has a second attempt.

`retry` creates a new Attempt with a freshly resolved route and returns `201`. It
is `409` unless the Task is `FAILED`, `BLOCKED` or `CANCELLED` and its latest
attempt is terminal; an `UNKNOWN` latest attempt always blocks it until
reconciled (`retryTask` in `internal/store/tasks.go`, `Retry` in
`internal/domain/task.go`).

Do not mark an UNKNOWN attempt as failed or completed from intuition. Use
the protected recovery endpoints only after checking the Controller,
Kubernetes, Proxmox, and Git evidence (there is no publication step to check;
see above).

### Worker Jobs that fail on the platform

A worker Job that outlives `KUBERNETES_ACTIVE_DEADLINE_SECONDS` (which bounds the
whole Job, not one turn), or a worker that is
killed (for example for its memory limit), leaves a failed Job whose worker no
longer answers. The Controller then settles the attempt from the platform's own
record instead of the worker's
(`internal/executor/k3s/platform_terminal.go`, `internal/store/platform_terminal.go`).
It only reads, and it needs all of the following:

- the Job has the recorded UID, spec label and route;
- the Job has the condition `Failed=True`, not `Complete`, and no active or
  terminating Pod in its status;
- one complete, unfiltered Pod list of the namespace holds no Pod of that Job or
  attempt outside the phases `Succeeded` and `Failed`. A Pod being deleted that
  is not yet in one of them still counts as running.

The proof is stored as the task event `execution.platform_terminal`, bound to the
execution handle and the Job UID, in the same transaction as its effects. An
attempt without a cancellation becomes `EXECUTION_FAILED` (a failed turn that is
already recorded keeps its own outcome), also when its turn had
succeeded but its result was not yet retained: that result is lost. A sealed
result that the Controller already holds still completes. A waiting cancellation
becomes `CANCELLED`. The next observation pass releases the capacity, also after a
Controller restart. No turn, seal or stop is sent again and no new attempt is
started; use `retry` for that.

Without the complete proof nothing is recorded and the claim is kept. When the
Job did fail but its Pods are the obstacle, the Controller log has one line per
attempt and reason: `worker Job failed but its Pods are not proven terminal`,
with `pod-not-terminal`, `pod-malformed`,
`pod-owner-mismatch`, `pod-list-unreadable`, `pod-list-incomplete` or
`pod-list-oversized` (above 16 MiB). An unreachable node usually leaves
no line at all: Kubernetes does not report the Job as failed while a Pod may
still be ending. Not settled this way: a Job that is `Complete` or suspended, a
cleanup whose Job deletion has an unknown outcome, an `UNKNOWN` attempt without a
cancellation (cancel it, or use the attempt recovery), and a sealed attempt whose
local custody cannot be read.
A Pod that was force-deleted, or removed together with its Node, counts as gone,
although its container may still run on a partitioned node.

### Protected task recovery (break-glass REST)

Task/attempt and release reconciliation stay behind the dedicated
task-recovery operator credential (`CODEX_TASK_RECOVERY_OPERATOR_TOKEN`),
separate from normal service, MCP/BFF, Session-operator, and routing-state
credentials. The Controller itself enforces only that the token is at least 32
characters, has no leading or trailing whitespace, and differs from the
routing-state and Session operator tokens (`internal/api/server.go:275-290`);
the MCP/BFF tokens belong to other processes and are not compared, so keep them
distinct yourself. When the credential is unconfigured the three recovery routes
answer `503`; a missing or wrong bearer is `401`; both happen before the body
is read (`internal/api/server.go:292-304`). If the token is set while the
Controller environment is invalid, the Controller refuses to start instead of
running without recovery (`cmd/controller/main.go:103-107`). A request whose
body does not match the expected task, attempt and state is rejected without
state changes.

Keep the credential in private configuration only. The samples below send it
from a private header file that is never committed, pasted, or logged.
Replace every placeholder with the real deployment values:

```sh
CONTROLLER="http://192.0.2.146:18080"
# Private file holding one line: Authorization: Bearer <task-recovery-operator-token>
# curl reads the header file directly; the credential never appears in argv.
AUTH_HEADER="$HOME/.config/codex-homelab/task-recovery-auth-header"   # example path
TASK_ID="TASK_ID"
ATTEMPT_ID="ATTEMPT_ID"
```

1. Observe the durable state first through the protected readback route and
confirm the UNKNOWN outcome (attempt state plus any prior settlement audit;
release claim and progress when present):

```sh
curl -s --header "@$AUTH_HEADER" \
  "$CONTROLLER/v1/tasks/$TASK_ID/attempts/$ATTEMPT_ID/recovery"
```

2. Settle the observed UNKNOWN attempt. `outcome` must be one of
`PROVIDER_FAILED`, `EXECUTION_FAILED`, `VALIDATION_FAILED`, `COMPLETED` or
`CANCELLED` (`internal/api/server.go:1138-1144`). The request must echo the exact
observed target and result alongside an explicit confirmation and an
evidence reference (all required; arbitrary strings are not authentication
and not PVE proof). Only an attempt that is `UNKNOWN` can be settled; the
response is the attempt with its new state:

```sh
curl -s -X POST --header "@$AUTH_HEADER" -H 'Content-Type: application/json' \
  "$CONTROLLER/v1/tasks/$TASK_ID/attempts/$ATTEMPT_ID/reconcile" \
  -d '{
    "outcome": "EXECUTION_FAILED",
    "expected_task_id": "TASK_ID",
    "expected_attempt_id": "ATTEMPT_ID",
    "expected_outcome": "EXECUTION_FAILED",
    "confirmation": "observed executor host logs: attempt lost on worker restart",
    "evidence_ref": "evidence fixture pve-task-log-0042"
  }'
```

3. Read the settlement and its audit back over the same protected route:
the attempt carries the terminal state and `attempt_audit` records outcome,
operator (always the fixed label `task-recovery-operator`), confirmation, and
evidence reference. A repeated confirmation is
rejected without a second effect, and ordinary retry stays blocked while
anything is UNKNOWN. After losing a response, read the state back instead of
resubmitting blindly. Release receipts additionally survive later
progression, claim removal, and Controller restart, because the readback
serves the durable settlement event alongside the live progress row. The
readback validates a receipt before returning it (event identity and time,
worker VMID and occurrence marker, an attempt outcome equal to the durable
attempt state, a release step/resolution/state combination the settlement can
produce, and agreement with the consumed confirmation); an invalid or
contradictory record yields a sanitized `500` and is never shown as a receipt.

Release reconciliation takes `vmid` (3000–3899), `generation`, `kube_node`,
`proof` (at most 2048 bytes), `expected_step` (one of `CORDON`, `DRAIN`,
`REMOVE_NODE`, `VERIFY_NODE_REMOVED`, `VERIFY_IDENTITY`, `STOP`,
`VERIFY_STOPPED`, `DESTROY`; `NONE` and `DONE` are not settleable), `resolution`,
`nonce` (at most 128 bytes), `expected_updated_at`, `confirmation` and
`evidence_ref` (at most 1024 bytes each), and answers `{"status":"reconciled"}`
(`internal/api/server.go:591-690`). It additionally binds the observed release step, the
resolution of the external effect, a single-use confirmation nonce, and the
progress marker (`updated_at`) from step 1, plus the durable claim identity.
Which resolution a step accepts depends on its kind. For the mutation steps
(`CORDON`, `DRAIN`, `REMOVE_NODE`, `STOP`, `DESTROY`), `effect_observed`
settles the observed step as `COMPLETED` without replaying it, and
`effect_absent` is refused and keeps UNKNOWN, because an unverified absence
claim cannot rule out a still-buffered mutation. For the `VERIFY_*` steps,
`effect_absent` reopens the step as `PENDING` (no external effect happened, so
the trusted re-check runs again), and `effect_observed` is refused because a
verification is performed, never completed by assertion. `NONE` and `DONE` are
bookkeeping markers and are never settleable. The settlement never marks the
whole release done:

```sh
NONCE="$(date +%s)-$$"
curl -s -X POST --header "@$AUTH_HEADER" -H 'Content-Type: application/json' \
  "$CONTROLLER/v1/tasks/$TASK_ID/attempts/$ATTEMPT_ID/release/reconcile" \
  -d '{
    "vmid": <worker-h>,
    "generation": "gen-release",
    "kube_node": "codex-<worker-h>",
    "proof": "observed node and guest identity",
    "expected_step": "CORDON",
    "resolution": "effect_observed",
    "nonce": "'"$NONCE"'",
    "expected_updated_at": "PROGRESS_UPDATED_AT_FROM_STEP_1",
    "confirmation": "observed cordon fence holds",
    "evidence_ref": "evidence fixture release-0042"
  }'
```

Generate one fresh nonce per observation and never reuse a nonce: an
identical replay after a new UNKNOWN occurrence is rejected, while a fresh
observation (new nonce plus the current `updated_at` marker) for the new
occurrence settles. A stale `expected_step`, changed VMID/generation/node,
outdated marker, missing proof, ambiguous resolution, or a non-UNKNOWN
progress row is rejected without state changes. Never replay an external
mutation or report success for an uncertain outcome. A genuinely stuck
UNKNOWN whose effect cannot be verified present is left UNKNOWN for owner
escalation; recovery confirms observed facts, it never gambles on ambiguity.

### Other protected routes

Two other operator surfaces exist on the Controller, each with its own token and
neither covered by the runbook above:

- Persistent Session runtime and account/thread routes under
  `/internal/v1/session-runtimes/...` exist only when
  `CODEX_SESSION_OPERATOR_TOKEN` is set (the account and thread routes also need
  the Session bootstrap settings). The operator procedures are in
  [`docs/runbooks/session-runtime-operator.md`](runbooks/session-runtime-operator.md)
  (`internal/api/session_runtime_operator.go:89-102`,
  `session_account_operator.go:62-65`, `session_thread_operator.go:43-45`).
- `POST /internal/v1/routing-state` sets the routing mode and exists only when
  `CODEX_ROUTING_STATE_TOKEN` is at least 32 characters. The body is
  `{"mode":"normal"|"quota_fallback","observed_at":<RFC 3339>,"generation":<n>}`
  with `generation` at least 1 and `observed_at` within five minutes of the
  Controller's clock; a stale generation is `409`
  (`internal/api/server.go:337-382`, `cmd/controller/config.go:236-242`). This
  route is the only way the mode changes, but it is also what an automatic switch
  calls: `cmd/codex-routing-agent` polls Codex quota (every 30 s by default) and, on a `rate_limit_reached`, credit or usage-depletion signal or `OrdinaryUsageAllowed=false`, posts `quota_fallback`, and posts `normal` again when ordinary usage is allowed (at startup it re-posts the saved generation only after a fresh quota read confirms the same mode; a changed mode is persisted as a new generation before posting, `internal/codexrouting/coordinator.go:47-60,121-160`), with `CODEX_ROUTING_STATE_TOKEN` to this route (`cmd/codex-routing-agent/main.go:29-74,96-97`, `internal/codexrouting/quota.go:26-48`). Running that agent with the routing token therefore enables automatic same-account provider switching. Policy (`AGENTS.md`, D5) keeps automatic switching disabled until its gates pass, so the agent must not be deployed in production; whether it runs anywhere was not verified by this pass.
