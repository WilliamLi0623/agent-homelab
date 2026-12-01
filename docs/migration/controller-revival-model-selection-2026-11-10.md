# Controller restoration: explicit GLM worker selection

On 2026-11-10 the owner requested restoring the legacy Controller and selected
"沿用当前 GLM 5.3 Flash" for its coding workers. Restoration and acceptance are
still in progress. This record does not establish deployment or end-to-end success.

The restoration configuration uses:

```text
CODEX_CONTROLLER_WORKER_MODEL=glm-5.3-flash
CODEX_CCH_ROUTE_BASE_URL=https://cch.example.invalid/v1
CODEX_CCH_ROUTE_SECRET_NAME=<configured-model-secret>
CODEX_CCH_ROUTE_SECRET_KEY=<configured-secret-key>
```

The endpoint and Secret references are private deployment settings. The operator
uses the existing GLM credential reference at its existing Kubernetes boundary.
Credential values do not belong in this document, command arguments or logs.

The explicit worker route is frozen as `fixed_glm`, provider `cch`, model
`glm-5.3-flash`, protocol `chat-completions`, reasoning effort `max`, and generation
1. Its complete endpoint and Secret references are part of the immutable attempt
snapshot. Changing a default does not rewrite an existing attempt's snapshot.

Fixed selection is independent of quota observations. It creates no quota-state
record and makes no exhaustion claim. A legacy request profile is still a worker
role marker; the caller cannot use it to select another model. Only the worker
role can resolve `fixed_glm`.

An unset worker-model option retains the existing normal/quota routing policy.
An unsupported nonempty option or incomplete GLM route configuration is an error.
The explicit GLM configuration requires its CC Hub endpoint and Secret reference;
it does not require credentials for another provider.
