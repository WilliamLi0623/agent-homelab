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
