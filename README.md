# Codex Homelab

An experimental control plane for isolated, headless coding tasks on dynamic Proxmox LXCs.

Codex Homelab V3 accepts a task through an API, MCP, CLI, or task console; the controller selects a model and execution class; a dedicated LXC joins K3s; Codex produces a local commit; and the controller publishes a branch and PR.

## Status

Canonical current status, tasks, blockers and decisions: [docs/CURRENT_STATE.md](docs/CURRENT_STATE.md).

V3 migration is in progress. The former V2 bootstrap is frozen in the runtime environment and cannot run. Do not treat this repository as a production orchestration system until compatibility, failure-injection, and security gates pass.

## Inspect the migration plan

From a clone of this repository, print the checked-in V3 phase manifest:

```powershell
pwsh -NoProfile -File .\deploy\bootstrap\v3\Invoke-V3Migration.ps1 -ShowPlan
```

The command is read-only. It prints `PLAN_VERSION=v3-final` followed by P0 through P30.

## Execution model

- **Normal tasks:** `dedicated-lxc` is the default. One active task receives one disposable LXC in VMID range 3000–3899; privileged worker templates are reserved in 3900–3902.
- **Special tasks:** `vm-special` uses VM101 only for incompatible, dangerous, or recovery work. Normal tasks must not route there.
- **Models:** OpenAI/Codex remains the primary route. GLM-5.3 Flash now uses the coding-agent User-Agent through the GLM Chat Completions adapter; the updated worker image completed a Controller-dispatched task. This does not establish the full Responses/tool-use, OpenAI regression, or failure-injection matrix. Muse Spark remains the configured full-coding fallback; verify its live provider path before relying on it.
- **Secrets:** Runtime model credentials are never committed, embedded in an LXC template, or mounted from Proxmox into a task.

Read [architecture](docs/architecture.md) for responsibility boundaries, [deployment](docs/deployment.md) for staged gates, [operations](docs/operations.md) for task workflows, and [security](docs/security.md) for isolation rules.

## License

See [LICENSE](LICENSE).
