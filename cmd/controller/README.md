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
