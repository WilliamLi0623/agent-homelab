# Session runtime operator routes (P28 Task 4)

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
| `POST .../{session}/{epoch}/replace` | `generation` | Durable replacement on the same VMID and workspace. Retry with the same generation to continue. |
| `POST .../{session}/{epoch}/delete` | none | STOPPED/FAILED → DELETED. The workspace volume is detached and retained. |
| `POST .../{session}/{epoch}/reconcile` | none | Read-only observation of an UNKNOWN outcome. Never replays a side effect. |

Responses always carry the persisted `runtime` view (when one exists) and a sanitized `error` code. Raw infrastructure errors are logged server-side only.

| Status | `error` | Meaning |
|---|---|---|
| 200 | none | Operation completed. |
| 202 | `outcome_unknown` | The side effect may or may not have happened. Do **not** repeat the operation; call `reconcile`. |
| 409 | `reconciliation_needed` | Observation cannot prove a safe next state. An operator decision is required. |
| 409 | `conflict`, `vmid_occupied`, `runtime_not_ready` | State or identity conflict. |
| 400, 401, 404, 413 | | Invalid request, bad token, unknown Session/epoch, body too large. |
| 503 | `retryable` | A read-only step (pre-reservation probe or reconcile observation) timed out. Nothing changed; it is safe to try again. |
| 500 | `internal_error` | Unexpected failure. `GET` the runtime before acting again; never assume nothing happened. |

Operations are detached from the HTTP client and bounded at 30 minutes. A dropped connection does not cancel an in-flight Proxmox call. If the 30-minute bound interrupts a call, the outcome is persisted as UNKNOWN and reported as `outcome_unknown`. Re-read state with `GET` instead of resending a mutating request.

## Safety

- Live use requires the separately approved Task 4 acceptance gate: a fresh Controller-owned generation, no adoption of diagnostic LXC4000/4001, and no template mutation.
- Ordinary worker cleanup never touches the 4000–4999 Session range.
- `replace` and `delete` destroy the runtime root disk only after the workspace detach is verified. They still need the immediate operator confirmation required for exact-guest destructive operations.
