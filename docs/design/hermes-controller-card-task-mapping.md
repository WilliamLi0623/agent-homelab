# Hermes Kanban card attempts and Controller tasks (D40)

**Draft for owner review.** D40 is the decided direction. Hermes and the
Controller are unconnected, and this design authorizes no configuration,
credential use, deployment or live test. The [D40 decision](controller-kanban-boundary-owner-decision-20261110.md)
and [D39 revival record](controller-revival-owner-decisions-20261110.md) govern
the connection. The D38 worker path, enrollment helper and W12 records are frozen
and preserved.

## Authority and identity

Hermes Kanban owns card objectives, priority, admission, cancellation requests
and retry decisions. The Controller owns execution state and alone creates and
releases workers, starts and cancels runs, and collects results. The MCP gateway
enforces task access and exposes the Controller's records. Hermes mirrors those
records in Kanban. Adapters and UIs never schedule work or call Proxmox or K3s.

| Identity | Owner and lifetime |
| --- | --- |
| Card ID | Kanban's stable logical work record across retries. |
| Card attempt ID | A durable, globally unique, immutable ID allocated by Kanban once per deliberate execution attempt. Rotation of a runner, dispatcher restart or a transport reconnect retains it. |
| Submission idempotency key | Exactly the card attempt ID. The checked-in intake key is unique across the Controller store, so the ID must stay unique across boards and restores that share a Controller. |
| Controller task ID | Allocated by the Controller's intake. Each card attempt binds to exactly one task and each Hermes task binds to exactly one card attempt. The binding survives card closure and archive. |
| Controller attempt ID | Internal execution identity under the task. In the proposed flow each Hermes task uses only its initial Controller attempt. This ID is distinct from the card attempt ID and may be cached for dispatch and read-back. |

Kanban persists the attempt identity, immutable inputs (or an immutable reference
and digest), the eventual Controller IDs, and each requested action and observed
receipt. Record the action before making a call. Use one durable claim per card
attempt and conditional updates to keep concurrent handlers from issuing writes or
applying a stale snapshot to a newer attempt. On takeover, an action recorded as
possibly sent is eligible for read-back only. Losing the Kanban mapping requires
restoring the original identity and reconciling against the Controller. Retain the
binding while a Controller task or result can outlive its card. If the card is
archived with outstanding work, keep the binding visible to the operator and keep
reconciling it. A vanished or closed card never triggers implicit cancellation or
replacement.

## Submit, dispatch and read back

1. When Kanban admits a card, persist its attempt and freeze its repository,
   base ref, objective and approved execution inputs. Submit once with the card
   attempt ID as the key. Validate the response against the request and bind the
   returned task ID. Persist the binding before requesting execution.
2. The current source splits intake, creating the initial Controller attempt,
   and dispatch. The proposed flow records intent and reads back each stage
   before advancing to the next. A Controller-side task operation may ultimately
   coordinate those stages, provided their durable read-back is available. Dispatch
   asks the Controller to provision capacity and start a run.
   Hermes gives task inputs and uses the Controller's worker role and configured
   policy. It never selects a worker VMID, Job, credential or provider account.
3. After an ambiguous intake outcome, look up the durable intake by key and
   verify principal ownership and request identity. After start or dispatch,
   look up the bound task and its initial attempt and operation receipt. Adopt
   the existing IDs and state when the read proves the effect. A conflict or
   mismatched ID leaves the attempt in reconciliation. An empty result alone
   cannot exclude an in-flight commit. If authoritative read-back proves the
   operation was never admitted and cannot still take effect, clear the pending
   intent and allow a first submission for that stage using the same identity.
   Require operator reconciliation when the available evidence is inconclusive.

The existing store records one intake row per key and compares the stored
SHA-256 digest with the digest of the submitted repository, base ref, objective
and execution class. A matching digest returns the existing task. A different
digest returns an idempotency conflict. The digest uses NUL-separated fields,
and the intake handlers accept strings with embedded NULs. Distinct field tuples
can therefore have the same encoding and return the same task.

D40 requires an unambiguous binding of the exact intake fields and submitting
principal to the key. Verify that binding through read-only lookup before
adopting a task after an ambiguous or duplicate submission. Dispatch inputs
also need their own immutable binding and receipt. A possibly accepted mutation
stays on hold until authoritative read-back settles it.

## Mirror execution, cancel and retry

Use bounded polling of the authoritative snapshot. Events may prompt a refresh.
Apply only a fresh observation for the bound attempt, retaining raw Controller
state, observation time and a stale indicator when reads fail. The card
projections below describe Kanban display and control semantics; their storage
and representation in the installed Kanban client still need validation.

| Controller task state | Card execution projection |
| --- | --- |
| `RECEIVED`, `PLANNED` | Submitted, awaiting dispatch. |
| `WAITING_FOR_CAPACITY`, `QUEUED` | Queued; preserve the Controller's precise reason or phase. |
| `DISPATCHED`, `RUNNING` | In progress; preserve the phase. |
| `VALIDATING`, `PUBLISHING` | In progress; preserve the phase. A publishing phase alone supplies no publication reference. |
| `SUCCEEDED` | Succeeded. Show result custody and release settlement separately. |
| `FAILED` | Failed. Show the recorded failure class and any unsettled release. |
| `BLOCKED` | Blocked; surface the recorded reason for review. |
| `CANCELLED` | Cancellation recorded. Show cancellation as settled only once the Controller confirms quiescence or proves no run was started. Track release separately. |

The full Controller attempt enum supplements the task snapshot. `CREATED`,
`STARTING` and `RUNNING` refine the execution phase. `PROVIDER_FAILED`,
`EXECUTION_FAILED` and `VALIDATION_FAILED` supply failure detail.
`COMPLETED` and `CANCELLED` supply execution outcome detail; the task and
settlement records govern closure. The task enum has no `UNKNOWN`.
An `UNKNOWN` attempt, execution handle, capacity or release record, a possibly
submitted action with no receipt, or an unrecognized or inconsistent snapshot
sets a reconciliation hold on the card. Keep the last observed task state,
including any durable successful result, visible under the hold. Only
authoritative read-back can clear it. Physical settlement uses the Controller
operator's platform records keyed to the original identity. Hermes has no
recovery-operator credential.

- **Cancel.** Record cancellation intent against the exact active attempt.
  A card proved never submitted can be cancelled locally. If intake or
  dispatch may have occurred, reconcile it first. Submit one cancellation
  request for the bound task, then read back the receipt, actual execution
  outcome and release status. A concurrent success remains visible and wins
  if the Controller finalized it first. A task-state update alone supplies
  insufficient evidence of stopping a run. Pending cancellation or release
  continues to block retry, even if Kanban closes or hides the card.
- **Retry.** After a retryable outcome is known and execution and capacity
  obligations are settled, Kanban may authorize another attempt. Allocate a new
  card attempt ID and submit a new Controller task with that ID as the key.
  Keep the previous mapping and outcome. The existing `retry_task` tool
  appends an attempt under the old task and stays outside this integration.
- **Timeouts.** Bound request time, polling cadence and execution budget
  separately. Retry reads with capped backoff and jitter. An expired write
  deadline leaves a possibly sent action in reconciliation; transport expiry
  never establishes failure or cancellation. A stale read is visible and
  disables writes that depend on it. If an execution budget expires, the
  Controller owns stop and settlement. Kanban may request cancellation in
  accordance with its policy and the same action/read-back rules.
- **Results.** Mirror a bounded summary and immutable, access-controlled
  references keyed to task and attempt IDs. R4 must establish custody of the
  Git object, commit/ref binding, validation outcome and declared artifacts
  independently of worker lifetime. Use the Controller's durable completion
  record as the source, with digests where applicable, and report result
  unavailable while custody is unproven. Track release independently of result
  availability. Worker URLs, raw logs and credentials stay outside the card.
  A local ref supplies no evidence of remote publication.

## Gateway contract and source gaps

The table describes checked-in source behavior and proposed requirements. Tool
names in the first column exist today. The design specifies capabilities for
the gaps and leaves API shapes to the implementation review.

| Existing surface | Readiness for D40 |
| --- | --- |
| `submit_task` and Controller `POST /v1/tasks` | Both use `Store.CreateTask`, which records intake and task atomically. The gateway tool currently writes SQLite directly. Route Hermes writes through the authenticated Controller boundary with ownership enforced. Read-only lookup by submission key is missing from the gateway and the Controller revival code and is required for D40. |
| `start_attempt`, `dispatch_task` | With an effective Controller base URL configured on the gateway (a nonblank `--controller` flag takes precedence over `MCP_GATEWAY_CONTROLLER_URL`), they call Controller HTTP through that configured client. This is gateway deployment configuration, not a URL supplied by a card; the card stores the task/attempt binding and receipts. Without an effective URL, start writes SQLite and dispatch refuses. Dispatch takes a Controller attempt ID, prompt and validation command and returns placement details. D40 needs receipt-backed read-back and Controller-enforced execution input policy; project task-level state to the client. Require authenticated upstream routing and fail closed if it is unavailable. |
| `get_task`, `get_task_events`, `list_tasks` | These currently read SQLite. Reads expose task state and event metadata; event payloads and intake keys are absent from the MCP projection. `list_tasks` lists all tasks and cannot recover a lost intake response reliably. The HTTP API has `GET /v1/tasks/{id}/attempts`; the gateway has no corresponding tool. D40 needs principal-scoped reads of intake identity, active attempt, action receipts, reconciliation and release state, and result references. Protected recovery observations remain operator-only. |
| `cancel_task`, Controller `POST /v1/tasks/{id}/cancel` | Both currently call the store cancellation operation, which updates task state and adds an event. Running cancellation, outcome read-back and settlement are R5 requirements. |
| `retry_task`, `send_message`, `continue_task` | Exclude from initial allowlist. The former changes the attempt under an existing task, and the latter two are outside the initial submit/observe/cancel flow. |

Source references: [gateway wiring](../../cmd/mcp-gateway/main.go),
[MCP tool handlers](../../internal/mcp/server.go),
[Controller HTTP client](../../internal/mcp/controller_client.go),
[Controller routes](../../internal/api/server.go),
[intake and cancellation store](../../internal/store/tasks.go),
[task states](../../internal/domain/task.go),
[attempt states](../../internal/domain/attempt.go) and
[result consumer](../../internal/orchestrator/result_consumer.go).

Note (implemented post-D40): `taskResponse` and MCP `taskView` now return `created_at` and `idempotency_key`; `dispatchTask` optionally enforces `internal/workflowcontract` (3-tier validation command precedence: request -> pinned `WORKFLOW.md` -> controller allowlist default); and `codex-publish --confirm` writes back `remote_state` and `pull_request_url` to `git_refs` (schema v27), surfaced read-only in `attemptDiffResponse`.

Use a dedicated named Hermes bearer principal and the gateway's
server-enforced allowlist. Scope it to submission, the minimum task-level
start/dispatch capability, read-back and cancellation after those
capabilities meet the contract. Exclude global listing, operator recovery,
manual completion, Sessions, routing and infrastructure controls. The current
allowlist filters tool names only. Enforce task ownership on every read and
write at the authoritative boundary and bind it durably to intake. Keep the
existing all-tools default credential outside Hermes. Terminate TLS on the
approved private gateway path and deny guest access to the Controller port.
Use separate gateway-to-Controller authentication under R2 and verify the
identity binding, refusal of redirects, and failure without authenticated
upstream. In this baseline the gateway sends a configured upstream bearer
token, but ordinary Controller routes do not authenticate it.

Restated H-D3 for review: the Hermes guest runs the Kanban dispatcher with a
task-level MCP connection to the gateway. Its only execution credential is
the named gateway request credential. It has no Controller, Proxmox,
Kubernetes, worker SSH or recovery credential, generic shell key, terminal,
code-execution, browser or coding-CLI toolsets. The local D38 stdio path remains
frozen. Gateway placement, TLS termination and guest network admission require
deployment agreement and evidence.

The source has HTTP timeouts and bounded request bodies, but no per-principal
rate limits. Before connection, enforce configured request rates and burst
limits for reads and writes, bound in-flight calls, and preserve capacity for
read-back and cancellation when dispatch is throttled. Limit active work and
resource consumption in the Controller independently of gateway traffic and
Kanban priority. Reject excess calls before admission with an explicit
no-effect response. If rejection cannot be distinguished from admission, read
back the original action. Log principal, action and outcome with safe
correlation identifiers and exclude secrets, full arguments and result bodies.

## Failure and restart rules

| Event | Read-back before any further write |
| --- | --- |
| Lost reply or link timeout | Recover intake by key if the task ID is missing. Otherwise inspect the bound task, attempt and exact stage receipt. Keep uncertainty open if the record is absent or conflicting. |
| Duplicate submit or concurrent runner | Serialize locally. Store key uniqueness limits intake to one row per key. D40 requires exact field and principal matching, with a conflict on mismatch. Adopt the existing task only after the required read-only lookup verifies that binding. |
| Gateway restart | Reauthenticate and resume reads against the authoritative Controller. The gateway keeps no authoritative action outcome in memory. Disable mutation replay on reconnect, including client or proxy retries. |
| Controller restart | Reconstruct task, execution, cancellation, result and release progress from durable records. For a pending external effect the Controller operator checks the original Proxmox, Kubernetes and run records before classifying the outcome. Never replay an unresolved `UNKNOWN`. |
| Hermes restart | Recover the active attempt, IDs and action intents from durable Kanban state. Read back each possibly sent stage before claiming more work. A restarted card runner retains the same attempt ID. |

## Connection gates and acceptance

Before connection, merge R1 through R5 after signed import, the required
independent exact-revision reviews and CI. These slices cover worker opt-in
propagation, request authentication, durable intents, result custody and
per-attempt worker authentication, and running cancellation and failure
settlement. Settle all 18 legacy `UNKNOWN` rows from the original platform records (10
execution handles, five capacity records, three release records), with
owner-confirmed scope for any live step. Check the actual Controller's Proxmox
ACL with a read-only export and the offline checker. If the scope is wider than
the worker range and template require, the owner alone replaces the token under
exact confirmation. Use a restricted token and resource pool, and verify their
effective scope before use. Identify the clone template and Kubernetes state.
The W12 template rebuild stays on hold.
The integration capabilities above and the separate Hermes deployment gates
need evidence before onboarding the guest.

1. **Offline first.** Use synthetic credentials and fake platform adapters.
   Exercise the state mapping for every task and attempt enum and the
   reconciliation override, equal and changed-payload duplicates, concurrent
   submit, and a deliberate retry with a fresh key. Cut each write before
   admission and after commit, restart each component independently, and show
   that read-back recovers the original IDs or leaves a hold without replay.
   Race cancellation against completion, test execution deadline versus
   transport timeout, and prove stored results remain retrievable after worker
   release. Exercise stale and out-of-order observations and archived cards
   with outstanding tasks.
2. **Offline boundary tests.** Check principal allowlist and task ownership
   across foreign task IDs and keys, invalid credentials, missing upstream
   authentication, redirects, admission limits and read/cancel capacity under
   load. Test the packaged Hermes client with a fake gateway to prove credential
   resolution, absence of automatic write replay and enforcement of the
   restricted toolsets. Verify that recovery operations remain operator-only.
3. **Owner-confirmed live steps after the gates pass.** A designated operator
   verifies the exact Controller revision, token scope, template and cluster
   state, then proves the guest can authenticate to the gateway and cannot
   reach the Controller or infrastructure interfaces directly. Use a scoped
   disposable card to verify one attempt maps to one task, a real run yields a
   durable result and the worker settles. Use separate explicitly scoped
   probes for cancel during execution and lost-reply/restart read-back. Record
   card and Controller identities, artifact digests, receipts and platform
   observations on the exact revisions. For each mutation require exact
   target/state, durable intent, a single submission and read-back. Stop for
   reconciliation on uncertainty. The revival lane alone operates LXC210
   until connection is authorized.

## Owner decisions for deployment

- Where should the private gateway and TLS endpoint run, and which guest or
  network identity should be admitted to it?
- Who is the independent live verifier for the restored Controller and the
  Hermes connection, and what disposable live scope is authorized?
- May other clients submit tasks in service, or must every task enter through
  a Kanban card? The draft assumes Hermes exclusively submits its own mapped
  tasks and that other clients cannot mutate them.
- What worker network containment must the Controller enforce before live
  probes? For W12 only, the owner accepted the residual risk of proceeding
  without a worker-containment procedure. The W12 procedure remains open and
  absent. See the [W12 owner decision](w12-owner-decisions-20261101.md) and
  [gates register](../runbooks/w12-gates-and-open-items.md).
