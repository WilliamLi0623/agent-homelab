# V3 recovery

> **Status: frozen legacy recovery guide.** The
> [D38 recovery contract](runbooks/noncontroller-recovery.md) is also frozen
> and preserved. See the [D40 direction](design/controller-kanban-boundary-owner-decision-20261110.md)
> and [current state](CURRENT_STATE.md) for the revival and connection gates.

Rule (design intent): persist intent before every infrastructure mutation; a
timeout or interrupted process must produce `UNKNOWN`, never an automatic replay.
The release path does not yet meet this: a failed step is checkpointed `UNKNOWN`
only if its checkpoint write succeeds. A crash or failed checkpoint after an
external effect leaves the previous checkpoint, and a later observation-loop pass
can run the step again, even without a restart (see "Release order" below).
This gap is tracked in an open work item. Automatic release steps check external
identity before continuing; the protected reconcile routes record operator-supplied
observations without querying Proxmox or Kubernetes themselves. Relevant identities
and source checks are:

- Proxmox: VMID, generation metadata, guest type, and exact name.
- Kubernetes: deterministic Job and Node names, and the `task_id`/`attempt_id`
  labels on the Job and its Pods
  (`internal/executor/k3s/kubernetes_runtime.go:427-477`).
- Git: the deterministic attempt ref `refs/heads/codex/<task-id>/<attempt-id>`
  (`internal/api/server.go:463`). The Controller records
  this as a local ref with the validation result; it does not push it.
- GitHub: a PR by deterministic branch is the intended check once branch
  publication is wired. `internal/publication` is not imported by any binary
  today, so there is nothing for the Controller to reconcile against GitHub.

## Release order

A dynamic worker is released in the durable step order below
(`internal/store/release_progress.go:15-24,51-54`, steps run by
`internal/orchestrator/release_operations.go`):

1. `CORDON`.
2. `DRAIN`: delete the exact attempt Job and Pods and wait until both are
   absent, then drain the Node.
3. `REMOVE_NODE`: verify the Proxmox identity and stop the worker **first**,
   then delete the Kubernetes Node (a live agent could otherwise re-register
   it; `release_operations.go:67-83`).
4. `VERIFY_NODE_REMOVED`, `VERIFY_IDENTITY`.
5. `STOP` and `VERIFY_STOPPED` (kept as a durable re-verification step).
6. `DESTROY`, then `DONE`.

The release progress row is created before the first step; the outcome of each
step is written after it returns (`COMPLETED`, or `UNKNOWN` with the error
summary when the step fails; `internal/orchestrator/capacity_adapter.go:217,245-256`).
A later release attempt resumes from the last recorded step and refuses to run
while the progress is `UNKNOWN` (`capacity_adapter.go:218`), so an `UNKNOWN`
step is settled only through the protected recovery routes below. The code does
not write an intent record before each individual step; a crash between a
step's external effect and its checkpoint resumes from the previous recorded
step, which is why the steps must stay idempotent (the code states this for
`STOP`, `release_operations.go:71-73`). On a later pass, including after restart,
the release resumes at the step after the last `COMPLETED` one (`capacity_adapter.go:226-231`), and a `COMPLETED`
attempt whose `release_progress` is not `DONE`/`COMPLETED` stays in the pending list,
so the observation loop retries it with no reconciliation
(`internal/store/execution_specs.go:106-118`, `cmd/controller/main.go:204,216-225`).

## Settling an UNKNOWN outcome

There is no CLI. The protected REST path is the only recovery interface:

- `GET  /v1/tasks/{id}/attempts/{attemptID}/recovery` reads the durable attempt
  state, settlement audit, capacity claim and release progress.
- `POST /v1/tasks/{id}/attempts/{attemptID}/reconcile` settles an UNKNOWN
  attempt to a terminal outcome.
- `POST /v1/tasks/{id}/attempts/{attemptID}/release/reconcile` settles one
  UNKNOWN release step.

All three require the dedicated recovery operator token
(`CODEX_TASK_RECOVERY_OPERATOR_TOKEN`) and are fail-closed when it is not
configured (`internal/api/server.go:261-263,275-304`). Copy-paste runbook with
the request fields, nonce rule and the `effect_observed` / `effect_absent`
semantics: [operations](operations.md#protected-task-recovery-break-glass-rest).
Reconciliation confirms observed facts; a genuinely stuck UNKNOWN whose effect
cannot be verified is left UNKNOWN for owner escalation.

Controller restart, K3s restart, worker loss, provider failure, gateway outage,
and publication timeouts (publication is not wired into any binary, so there is no live publication path to time out) are release gates, not manual-retry exceptions. Their
acceptance state is tracked in `docs/CURRENT_STATE.md` and is not claimed
proven by this document.
