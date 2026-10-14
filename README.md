# Codex Homelab

An experimental control plane for isolated, headless coding tasks on dynamic Proxmox LXCs.

Codex Homelab V3 accepts a task through the Controller REST API, the MCP gateway or the Web UI/BFF (the `codexctl` CLI is retired); the Controller resolves the model route; a dedicated LXC joins K3s; Codex produces a local commit; and the Controller records validation and the local ref and releases the worker. Branch push and PR creation (`internal/publication`) are not wired into any shipped binary: no `cmd/` or other package imports it.

## Status

Canonical current status, tasks, blockers and decisions: [docs/CURRENT_STATE.md](docs/CURRENT_STATE.md).

V3 migration is in progress. The former V2 bootstrap refuses to run when the V3 runtime freeze marker exists
(`deploy/bootstrap/rebuild.ps1`); this pass did not verify that deployment marker. Do not treat this repository as a production orchestration system until compatibility, failure-injection, and security gates pass.

## Inspect the migration plan

From a clone of this repository, print the checked-in V3 phase manifest:

```powershell
pwsh -NoProfile -File .\deploy\bootstrap\v3\Invoke-V3Migration.ps1 -ShowPlan
```

The command is read-only. It prints `PLAN_VERSION=v3-final` followed by P0 through P30.

## Execution model

- **Normal tasks:** `dedicated-lxc` is the only execution class the shipped Controller uses: intake always sets it (`internal/domain/task.go:40-48`), REST intake rejects an `execution_class` field and MCP `submit_task` has no such argument, and the dispatch path has no class selector (`internal/api/server.go:84-91`, `internal/mcp/server.go:401-407`, `internal/orchestrator/broker.go:33-43,57-81`). One active task receives one disposable LXC in VMID range 3000–3899; privileged worker templates are reserved in 3900–3902.
- **Special tasks (design intent, not implemented):** `shared-lxc` and `vm-special` exist only as enum values (`internal/domain/task.go:8-10`); no code selects or routes to them. The intended policy is that VM101 serves only incompatible, dangerous or recovery work and that normal tasks never route there. The Controller does not route to VM101.
- **Models:** the Controller resolves one fixed route per routing mode and role (`internal/modelrouter/routes.go:121-143`): in `normal` mode OpenAI `gpt-6-luna` over Responses at `high` effort for both roles; in `quota_fallback` mode GLM-5.3 Flash over Chat Completions at `max` effort for the worker role and Muse Spark over Responses at `xhigh` for the orchestrator role. The router performs no health-based selection or failover, and the mode changes only through the protected routing-state endpoint, which is also the sink of an automatic switch: running `cmd/codex-routing-agent` with the routing token enables automatic same-account provider switching: it posts `quota_fallback` on a quota signal and `normal` again when ordinary usage is allowed. Policy (`AGENTS.md`, D5) keeps that disabled in production until its gates pass, so the agent must not be deployed there; whether it runs anywhere is not verified here. Historical evidence (2026-09-23): one Controller-dispatched GLM-5.3 Flash task completed on the updated worker image. That does not establish the OpenAI or Muse worker paths, automatic switching, or the failure-injection matrix; see [operations](docs/operations.md).
- **Secrets (policy):** runtime model credentials must not be committed or embedded in an LXC template. The Controller carries only Kubernetes Secret references for model routes, never credential values (`cmd/controller/config.go:207-233`); that no template or Proxmox mount holds a credential is a deployment fact this pass did not verify (see [security](docs/security.md)).
- **Authentication:** ordinary Controller `/v1` routes carry no request authentication (finding B17); only recovery, Session-operator and routing-state routes have bearer tokens. Network placement is the protection today. See [security](docs/security.md).

Read [architecture](docs/architecture.md) for responsibility boundaries, [deployment](docs/deployment.md) for staged gates and process configuration, [operations](docs/operations.md) for task workflows and the protected recovery runbook, [recovery](docs/recovery.md) for reconciliation rules, [security](docs/security.md) for isolation rules, and `docs/integrations/` for the [MCP gateway and Hermes](docs/integrations/hermes.md), [ChatGPT MCP app](docs/integrations/chatgpt-mcp-app.md) and [self-hosted UI](docs/integrations/self-hosted-ui.md) clients.

## License

See [LICENSE](LICENSE).

The source-only `homelab-ops-mcp` tail replies are labelled `untrusted` and
bounded to 200 lines, 4096 bytes per line and 64 KiB total. Redaction handles
credential fields in JSON, labelled assignments and headers, private-key blocks
(including truncated blocks), and configured secret values across whitespace and
escapes. Unknown unlabelled secrets cannot be recognised; raw logs stay on the
worker. Redaction does not establish that arbitrary log text is safe to disclose.
