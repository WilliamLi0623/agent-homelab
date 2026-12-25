# Session runtime operator routes (P28 Task 4)

> **Status: frozen Controller/Session runbook.** See the
> [D38 architecture](../architecture.md) and [current state](../CURRENT_STATE.md).
> This historical procedure is not the current worker path and grants no live
> mutation authority. Persistent Sessions remain protected.

Operator-only Controller routes that drive the Controller-owned persistent Session-LXC lifecycle. These routes are not the browser Session API (Task 7) and must never be exposed to a browser or the task UI BFF.

## Enablement

The routes exist only when both of these are true:

- The Session runtime is configured: `SESSION_RUNTIME_TEMPLATE_VMID`, `SESSION_WORKSPACE_SIZE_GIB`, and `SESSION_PROXMOX_TOKEN` are set, plus the `SESSION_BOOTSTRAP_*` settings when bootstrap is enabled.
- `CODEX_SESSION_OPERATOR_TOKEN` is set to at least 32 characters, with no surrounding whitespace, and differs from `CODEX_ROUTING_STATE_TOKEN`.

If the token is set but invalid, set without a Session runtime, or set while the rest of the Controller environment is invalid, the Controller fails startup instead of silently disabling the routes. Keep the token in the root-only Controller environment file. Never print it, commit it, or pass it on a command line that is logged.

## Routes

Every request needs `Authorization: Bearer <operator token>`. Bodies are JSON (at most 4 KiB) and reject unknown fields.

| Method and path | Body | Effect |
|---|---|---|
| `POST /internal/v1/session-runtimes` | `session_id`, `epoch_id`, `binding_id`, `generation`, `title`, `backend` (`codex-a`, `codex-b`, `spark-glm`), `identity_id` | Idempotently creates the Session and its first epoch, then the runtime. An identical retry of a READY runtime returns it without another clone. |
| `GET /internal/v1/session-runtimes/{session}/{epoch}` | none | Reads the binding, archived generations, and any pending replacement. |
| `POST .../{session}/{epoch}/stop` | none | READY → STOPPED |
| `POST .../{session}/{epoch}/resume` | none | STOPPED → READY |
| `POST .../{session}/{epoch}/replace` | `generation` | Durable replacement on a **new** Session VMID. The new generation is cloned isolated without a workspace; the workspace is reassigned to it with PVE `move_volume` (the volume ID changes); the old guest is destroyed only after it no longer references the workspace. Retry with the same generation to continue. |
| `POST .../{session}/{epoch}/delete` | `discard_workspace: true` (required) | STOPPED/FAILED → DELETED. PVE destroys every volume a guest references, so this **destroys the workspace**; without the flag the request is refused (409 `workspace_retained`). |
| `POST .../{session}/{epoch}/reconcile` | none | Observes Proxmox for an UNKNOWN outcome and records only what it proves (database writes only). Never issues a Proxmox side effect. |

Responses always carry the persisted `runtime` view (when one exists) and a sanitized `error` code. Raw infrastructure errors are logged server-side only.

| Status | `error` | Meaning |
|---|---|---|
| 200 | none | Operation completed. |
| 202 | `outcome_unknown` | The side effect may or may not have happened. Do **not** repeat the operation; call `reconcile`. |
| 409 | `reconciliation_needed` | Observation cannot prove a safe next state. An operator decision is required. |
| 409 | `workspace_retained` | Delete was refused because it would destroy the workspace; nothing changed. |
| 409 | `conflict`, `vmid_occupied`, `runtime_not_ready` | State or identity conflict. |
| 400, 401, 404, 413 | | Invalid request, bad token, unknown Session/epoch, body too large. |
| 503 | `retryable` | A read-only step (pre-reservation probe or reconcile observation) timed out. Nothing changed; it is safe to try again. |
| 500 | `internal_error` | Unexpected failure. `GET` the runtime before acting again; never assume nothing happened. |

Operations are detached from the HTTP client and bounded at 30 minutes. A dropped connection does not cancel an in-flight Proxmox call. If the 30-minute bound interrupts a call, the outcome is persisted as UNKNOWN and reported as `outcome_unknown`. Re-read state with `GET` instead of resending a mutating request.

## Safety

- Live use requires the separately approved Task 4 acceptance gate: a fresh Controller-owned generation, no adoption of diagnostic `<session-test-guest>`/`<session-bootstrap-guest>`, and no template mutation.
- Ordinary worker cleanup never touches the 4000–4999 Session range.
- `replace` destroys the old guest only after observation proves the workspace is mounted on the new generation; a lost or ambiguous clone, move, or destroy is never re-issued and is reported as `outcome_unknown` / `reconciliation_needed`. A step that Proxmox definitely rejected (4xx), or whose recorded task ended failed, is settled and reported as `reconciliation_needed`; the replacement stays pending, and after the cause is fixed a `replace` with the same generation sends that step again.
- `delete` destroys the guest and its workspace together and requires an explicit discard. It is refused unchanged if the guest references any other pool volume.
- Moving the workspace renames its volume ID to the new VMID (for example `pool:subvol-<session-bootstrap-guest>-disk-0`). While a replacement is pending, `GET` shows `pending_replacement.phase`, both VMIDs, and both volume IDs; between the move and completion the workspace lives on `target_vmid`.
- A workspace move is re-issued only when both guest configs, the volume, and the active PVE task list prove it never happened; PVE additionally re-validates both config digests inside its locks. A legacy unused workspace is moved to a free `unusedN` on the target and then attached as `mp0`. A clone is re-issued only when every earlier clone is recorded as rejected or failed and the reserved target VMID is free; a guest left there by a failed clone must be removed first.
