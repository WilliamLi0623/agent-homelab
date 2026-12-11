# Controller restoration runtime

The executable requires request authentication and a complete controlled execution
configuration. It validates these inputs before taking the database lifetime lock,
opening/migrating SQLite, reconciling Sessions or starting the observation loop.
Its default file owner is root; no environment or CLI option relaxes that owner.
The explicit in-process archival test dependencies are not selected by `main`.

The selected default worker route must also be fully configured. For the owner's
GLM restoration choice, set `CODEX_CONTROLLER_WORKER_MODEL=glm-5.3-flash` and the
existing `CODEX_CCH_ROUTE_BASE_URL`, `CODEX_CCH_ROUTE_SECRET_NAME` and
`CODEX_CCH_ROUTE_SECRET_KEY` references. This is explicit fixed routing and creates
no quota-exhaustion observation.

Set `CODEX_CONTROLLER_EXECUTION_CONFIG` to an absolute, canonical root-owned 0600
regular file with one link. Symlink traversal, oversized/ambiguous JSON and unknown
fields are refused. Example values are illustrative deployment configuration:

```json
{
  "version": 1,
  "master_key_file": "<absolute-master-key-file>",
  "key_id": "worker-control-v1",
  "source_policy_file": "/etc/codex-controller/repository-policy.json",
  "custody_root": "/var/lib/codex-controller/custody",
  "custody_git_binary": "/usr/bin/git",
  "custody_limits": {
    "QuotaBytes": 4294967296,
    "MaxExpandedBytes": 268435456,
    "MaxObjects": 65536,
    "Timeout": 60000000000
  },
  "worker": {
    "control_root": "/var/lib/codex-worker/control",
    "repository_policy_path": "/etc/codex-worker/repository-policy.json",
    "repository_policy_secret_name": "worker-repository-policy",
    "repository_policy_secret_key": "policy.json",
    "result_author_name": "<configured author>",
    "result_author_email": "configured-author@users.noreply.github.com"
  }
}
```

Provision the master once as exactly 32 random bytes in a root-owned 0600 file.
Keep its identity stable for existing attempts; never overwrite it as a startup
repair. Credential bytes and source-policy credential adapters stay private.

The source-policy file uses `repositorysource.SourcePolicy` JSON fields:

```json
{
  "GitBinary": "/usr/bin/git",
  "ResourceLimiterBinary": "/usr/bin/prlimit",
  "ScratchRoot": "/var/lib/codex-controller/source",
  "Timeout": 30000000000,
  "Repositories": {
    "owner/repo": {
      "Transport": "https",
      "Location": "https://example.invalid/repository.git"
    }
  }
}
```

Durations use Go duration nanoseconds. Resource and custody defaults and limits are
validated by their packages. Set quotas against actual available storage. Custody
`QuotaBytes` bounds the worst-case reservations of results whose custody is not
yet settled; settled results are charged their actual bytes against
`QuotaBytes` plus the optional `RetainedQuotaBytes` (0 shares `QuotaBytes`).
Custody is never deleted automatically: when that total is used up, new results
are refused until custody is removed under a separately approved procedure. Source
scratch and custody directories must already exist privately and must be disjoint;
neither may contain the database or configuration/credential files. The source
allowlist must contain at least one repository. Fetch credentials use the declared
repository adapter boundary, never ambient Controller credentials.

The worker policy is a separate private configuration at the worker's repository
access boundary. Kubernetes mounts it read-only as a regular `subPath` file; it is
not a copy of the Controller master. The image must provide the private control
directory and approved Git/resource-limiter executables. Worker author identity
must be a configured GitHub noreply identity.

`CODEX_CONTROLLER_PRINCIPALS_FILE` is held to the same file standard through the
same helper: an absolute clean path with no symlink in any parent or the final
component, a regular file owned by the Controller's own uid (root in
production), mode exactly `0600`, exactly one link, 1 byte to 64 KiB. A refusal
names the failed check (for example `mode must be exactly 0600`), never the path
or the contents. Execution-configuration refusals likewise name the check, for
example `execution config file: owner must be uid 0` or
`custody root and source scratch root overlap`.

`PROXMOX_BASE_URL` and `KUBERNETES_BASE_URL` must use `https`; plain `http` is
accepted only for a loopback host (a literal loopback IP or `localhost`), so the
bearer tokens never travel in cleartext. Settings that are accepted but have no
effect (a `CODEX_SESSION_THREAD_*` pin without Session bootstrap or without
`CODEX_SESSION_OPERATOR_TOKEN`, the legacy `CODEX_MODEL*`/`CODEX_WIRE_API`/
`CODEX_OPENAI_BASE_URL` group under controlled execution, `CODEX_OPENAI_ROUTE_*`
with `CODEX_CONTROLLER_WORKER_MODEL`) are logged once at startup as `WARNING`
lines that name the variables only.

## Start and stop

Before anything else, `main` exits 1 unless `HOMELAB_LEGACY_EXECUTABLE_UNFREEZE`
holds the owner's break-glass value; `cmd/agentd` has the same guard. The value,
the owner's opt-in and the retained defects are in the
[frozen audit disposition](../../docs/migration/frozen-audit-disposition-2026-10-14.md#legacy-go-executable-guard-n02).
The guard is a source check: it does not stop an already-running or older
binary, and a binary rebuilt from modified source bypasses it.

The Controller binds its listen address first and logs `controller listening`
only after the bind succeeds; a bind failure refuses startup before SQLite,
Session startup reconciliation or the observation loop. On `SIGTERM` or
`SIGINT` it closes the listener, waits up to 30 s for in-flight requests, then
cuts the remaining connections (event streams included), waits up to a further
30 s for their handlers to return and for the observation loop to stop through
its context, closes SQLite and exits 0. It never closes the store while a
handler still runs: if handlers do not return in time it exits 1 without
closing it, the same durable state a crash leaves. A request or pass cut by the
stop is not retried; its outcome is settled later by read-back like any other
unknown outcome. Give the unit a `TimeoutStopSec` above 60 s (systemd's 90 s
default is enough).

Production assembly uses the controlled coordinator, prepared broker, custody-gated
capacity adapter and strict result consumer. Release operations are connected to
the database's frozen route source and durable original Job/Pod identities.
Controlled cleanup refuses replacement resources before deletion; node drain
does not delete additional ordinary Pods. Local constructor tests do not establish live
platform identity, caller access, worker termination or successful deployment.

## Intake pause

`CODEX_CONTROLLER_INTAKE_PAUSED` stops the Controller from accepting or starting new
work while it keeps observing, cancelling, completing, releasing and settling what
already exists. It is off by default.

| Value | Effect |
| --- | --- |
| unset, empty, `0`, `false` | intake open (default) |
| `1`, `true` | intake paused |
| anything else (including `TRUE`, `yes` or surrounding whitespace) | configuration error: the Controller refuses to start, before the lifetime lock, SQLite or any loop |

While paused:

- Every work-creating route answers `503` with the body `{"error":"intake_paused"}`
  and `Cache-Control: no-store`, after its own authentication (an unauthenticated or
  unauthorized caller still gets `401`/`403`) and before the body is read. Nothing
  is written and no idempotency key is consumed, so the same request can be sent
  again after intake reopens. The routes are `POST /v1/tasks`,
  `POST /v1/tasks/{id}/messages`, `POST /v1/tasks/{id}/turns`,
  `POST /v1/tasks/{id}/attempts`, `POST /v1/tasks/{id}/dispatch`,
  `POST /v1/tasks/{id}/retry` and the Session operator routes that create,
  resume or replace a runtime, start a guest login or start an epoch thread.
  The MCP gateway maps the refusal to the tool error text `intake_paused: ...`.
- The observation loop does not send the initial worker turn of an attempt whose
  worker has not started yet; it records nothing for that attempt and observes it
  again on the next pass. Attempts already started keep being observed, sealed,
  collected and released; cancellation, maintenance and release keep running.
- Reads, health, cancellation, completion, routing-state publication, the
  task-recovery observation and settlement routes, and the Session stop, delete,
  reconcile, read and thread reconcile/verify routes keep working.
- `GET /v1/health` reports `"intake":"paused"` (otherwise `"open"`), and
  `GET /v1/status` reports `"intake_paused":true`. One startup log line states the
  intake state.

The switch is read only at startup; changing it needs a restart. It is not a
replacement for network or credential restrictions. Example systemd drop-in
(`systemctl edit` for the Controller unit), default off:

```ini
[Service]
# Pause intake: refuse new work, keep settlement/cancellation/observation.
# Exact values only: 1/true pause; 0/false/empty open; anything else fails startup.
Environment=CODEX_CONTROLLER_INTAKE_PAUSED=0
```
