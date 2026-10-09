# V3 operations

The controller is the authoritative task interface. Operators use the REST API,
MCP, or the task console; they do not SSH into normal workers. The dedicated
`codexctl` client is retired (removed in S3); there is no CLI to install or
call. Use the REST/MCP paths below (equivalently available through MCP tools
and the task console), and the protected `curl` recovery runbook in this
document for UNKNOWN attempt and release settlement.

`GET /v1/health` reports controller liveness only; it does not prove the
dispatcher, workers, or capacity paths work. `GET /v1/status` reports the
controller state and task counts; it is not a nodes/capacity/providers
inventory (those Controller endpoints remain unimplemented stubs). Recovery
never marks an UNKNOWN outcome from intuition: the protected endpoints below
settle only an operator-observed target with explicit confirmation and
evidence, and every write is attributable in the audit trail. Each task event
stream records observable state transitions and reconciliation receipts.

VM101 and WebCodex remain diagnostics and recovery paths. They are not the
normal task queue, task database, autoscaler, or model router.

## Verified runtime checkpoint

The active Controller is LXC210. Its configured worker image is
`localhost/codex-worker:agentd-glm-chat-ua-b88eb21e`. A GLM-5.3 Flash task on
that image passed Controller validation, created a local commit, and completed
the guarded worker-release lifecycle. The coding-agent User-Agent is
`codex_cli_rs/<version> (<OS> <version>; <arch>) <terminal>`.

This checkpoint verifies one GLM Chat Completions worker task. It does not
prove the OpenAI direct regression matrix or all P25 failure-injection and
isolation cases. A separate remote Linux test verified Codex CLI 0.155.0 →
Muse Responses → one file tool workflow, three dependent terminal calls, and
two independent commands in one turn; details and limits are in
[`p26-responses-provider-probe-2026-09-22.md`](migration/p26-responses-provider-probe-2026-09-22.md).
This is not yet a Controller-dispatched Muse task.

The active Controller remains statically configured for
`glm-5.3-flash` / `chat-completions` / `max`. K3s passes an attempt's model
profile separately but does not derive model, wire protocol, base URL, or
reasoning effort from it; mismatched profiles are rejected by the worker.
Therefore attempt-level OpenAI ↔ Muse routing is not currently proven and must
not be inferred from the standalone Codex CLI test.

P28 secret/isolation evidence is in
[`p28-secret-isolation-audit-2026-09-23.md`](migration/p28-secret-isolation-audit-2026-09-23.md);
P29 release checks are recorded in
[`p29-release-ci-2026-09-23.md`](migration/p29-release-ci-2026-09-23.md).

## Sending a task

The operator sends a task to the Controller on LXC210. The Controller is the
only component that talks to the Proxmox API; an operator does not send a task
directly to `pveproxy`, a dynamic LXC, or a K3s Pod.

The current fixed Controller address is:

```text
http://192.0.2.146:18080
```

For a health check from Windows:

```powershell
curl.exe -s http://192.0.2.146:18080/v1/health
curl.exe -s http://192.0.2.146:18080/v1/status
```

A convenient way to create an idempotent Task record over plain REST
(equivalent: MCP `submit_task`):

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

The REST call above creates the durable Task, but the authoritative live
dispatch sequence is still explicit: create an Attempt with the exact model
profile, then dispatch that Attempt with a prompt and validation command
(MCP `start_attempt` + `dispatch_task`, or the `/attempts` and `/dispatch`
REST endpoints below).

The following PowerShell example shows the complete Controller boundary without
placing a Proxmox token in the request:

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
  -ContentType application/json -Body (@{ profile = "openai-primary" } | ConvertTo-Json)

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
  -> Controller publication and cleanup
```

The Controller owns Proxmox lifecycle, workspace isolation, credentials,
validation, commit, and cleanup. Do not SSH into a worker to run Codex or to
manually create a commit.

### Dynamic VMID allocation safety

The SQLite `capacity_nodes` ledger is not the only source of truth for a
dynamic VMID: stopped or manually-created Proxmox guests can exist outside the
ledger. Before cloning, the Controller performs a read-only Proxmox status
check and skips any VMID that is already present. If a VMID is acquired by a
different external operation in the small preflight-to-clone window, an exact
`CT <vmid> already exists` response is treated as a deterministic collision;
the uncreated ledger claim is removed and the next candidate is selected.

Network failures, timeouts, malformed responses, and other ambiguous provider
errors remain `UNKNOWN` and are never automatically replayed. This distinction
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

Appending a message records a durable user follow-up on the Task without
creating an attempt and without promising live delivery to a running worker.
Continuing the active worker is a separate retained path: `POST
/v1/tasks/$TaskID/turns` (MCP `continue_task`) delivers one idempotent
follow-up turn to the existing attempt through a configured message sender;
it neither appends a duplicate message nor opens a new attempt. Both paths
require their own preconditions (existing task/attempt, idempotency keys);
neither is SSH, a TTY, or live conversation. What remains unproven in any
given deployment is the configured sender reaching a live worker, not the
durable message/continuation contract itself.

MCP exposes the same Controller boundary through `submit_task`,
`start_attempt`, `dispatch_task`, `get_task`, `get_task_events`, and
`send_message`. MCP and REST are equivalent control surfaces; neither bypasses
the Controller or sends credentials to Codex.

To cancel a task or retry a terminal task:

```powershell
$Controller = "http://192.0.2.146:18080"
$TaskID = "TASK_ID"
Invoke-RestMethod -Method Post -Uri "$Controller/v1/tasks/$TaskID/cancel"
Invoke-RestMethod -Method Post -Uri "$Controller/v1/tasks/$TaskID/retry"
```

Do not mark an UNKNOWN attempt as failed or completed from intuition. Use
the protected recovery endpoints only after checking the Controller,
Kubernetes, Proxmox, Git, and publication evidence.
### Protected task recovery (break-glass REST)

Task/attempt and release reconciliation stay behind the dedicated
task-recovery operator credential (`CODEX_TASK_RECOVERY_OPERATOR_TOKEN`),
separate from normal service, MCP/BFF, Session-operator, and routing-state
credentials. The Controller refuses recovery writes when that credential is
unconfigured, and rejects missing, wrong-scope, or mismatched requests
without side effects.

Keep the credential in private configuration only. The samples below send it
from a private header file that is never committed, pasted, or logged.
Replace every placeholder with the real deployment values:

```sh
CONTROLLER="http://192.0.2.146:18080"
# Private file holding one line: Authorization: Bearer <task-recovery-operator-token>
# curl reads the header file directly; the credential never appears in argv.
AUTH_HEADER="$HOME/.config/codex-homelab/task-recovery-auth-header"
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

2. Settle the observed UNKNOWN attempt. The request must echo the exact
observed target and result alongside an explicit confirmation and an
evidence reference (all required; arbitrary strings are not authentication
and not PVE proof):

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
operator, confirmation, and evidence reference. A repeated confirmation is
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

Release reconciliation additionally binds the observed release step, the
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
    "vmid": 3010,
    "generation": "gen-release",
    "kube_node": "codex-3010",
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
