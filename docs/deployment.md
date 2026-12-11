# V3 deployment gates

> **Status: frozen legacy deployment guide.** Superseded by the
> [D40 architecture](architecture.md) and the
> [connection gates](design/hermes-controller-card-task-mapping.md#connection-gates-and-acceptance). Do not use this body
> for new setups. Controller and agentd refuse startup by default; only the owner
> may authorize the [documented break-glass](migration/frozen-audit-disposition-2026-10-14.md#legacy-go-executable-guard-n02).

V3 is staged so that dynamic capacity is proven before it becomes the default. The Windows bootstrap remains an independent recovery path, but its V2 entrypoint is frozen. The numbered list is the staged gate plan, not a record that each stage passed; acceptance status is in `docs/CURRENT_STATE.md`.

1. Freeze V2, inventory live state, preserve Git, and publish the V3 source.
2. Implement and test Controller, codex-agentd, model discovery, and provider compatibility without enabling an unverified model.
3. Create privileged `<k3s-control-guest>` and prove K3s-agent compatibility in at least three disposable lifecycle cycles. The explicit `/dev/kmsg` device and K3s containerd `disable_apparmor` drop-in are allowed; other host mounts, Docker sockets, host keys, or unsafe devices remain forbidden.
4. Build the secret-free template, narrow runtime Proxmox identity, and K3s executor. Demonstrate dedicated-LXC commit and publication flows.
5. Add Kueue only after plain K3s succeeds. Complete failover, recovery, security, and release CI gates before destructive reconciliation.

The V3 source manifest is inspectable with:

```powershell
pwsh -NoProfile -File .\deploy\bootstrap\v3\Invoke-V3Migration.ps1 -ShowPlan
```

Do not use this command to provision infrastructure; it only reports the checked-in phase contract. Without `-ShowPlan` it throws (`deploy/bootstrap/v3/Invoke-V3Migration.ps1:42-47`); the manifest holds `PLAN_VERSION = "v3-final"` and phases P0 through P30.

## Controller process

`cmd/controller` takes two flags: `--listen` (default `127.0.0.1:8080`) and `--database` (default `controller.sqlite`) (`cmd/controller/main.go:29-30`). It serves with `http.ListenAndServe`, so there are no read or write timeouts (`cmd/controller/main.go:40`). The port 18080 used in examples is a deployment choice made through `--listen`, not a default. This repository ships no systemd unit for the Controller; the task UI BFF unit only names a `codex-controller-v3.service` it should start after (`deploy/systemd/codex-task-ui-bff.service`).

Required environment (`cmd/controller/config.go:34-48`): `PROXMOX_BASE_URL`, `PROXMOX_NODE`, `PROXMOX_TOKEN`, `PROXMOX_TEMPLATE_VMID` (3900–3902), `KUBERNETES_BASE_URL`, `KUBERNETES_NAMESPACE`, `KUBERNETES_TOKEN`, `KUBERNETES_WORKER_IMAGE`, `KUBERNETES_SERVICE_ACCOUNT`. Model routes come from `CODEX_OPENAI_ROUTE_BASE_URL`, `CODEX_OPENAI_ROUTE_SECRET_NAME`, `CODEX_OPENAI_ROUTE_SECRET_KEY` and `CODEX_CCH_ROUTE_BASE_URL`, `CODEX_CCH_ROUTE_SECRET_NAME`, `CODEX_CCH_ROUTE_SECRET_KEY` (`cmd/controller/config.go:207-233`); the route settings carry Kubernetes Secret references, never credential values. Optional: `PROXMOX_POOL`, `KUEUE_QUEUE_NAME`, `KUBERNETES_CPU_REQUEST`/`_LIMIT`, `KUBERNETES_MEMORY_REQUEST`/`_LIMIT`. Protected routes are enabled by `CODEX_TASK_RECOVERY_OPERATOR_TOKEN`, `CODEX_SESSION_OPERATOR_TOKEN` and `CODEX_ROUTING_STATE_TOKEN` (at least 32 characters; see [security](security.md)). `CODEX_CONTROLLER_INTAKE_PAUSED` (default off; exact `1`/`true` pause, `0`/`false`/empty open, any other value refuses startup) makes every work-creating route answer `503 {"error":"intake_paused"}` and withholds initial worker turns while observation, cancellation, release and recovery continue ([Controller README](../cmd/controller/README.md#intake-pause)). Session runtime settings are `SESSION_RUNTIME_TEMPLATE_VMID`, `SESSION_WORKSPACE_SIZE_GIB`, `SESSION_PROXMOX_TOKEN` and the `SESSION_BOOTSTRAP_*` and `SESSION_SSH_*` variables (`docs/runbooks/session-runtime-operator.md`).

If the required environment is incomplete, the Controller still starts, with no dispatcher: `GET /v1/ready` returns `503` and attempts cannot be routed; it refuses to start only when `CODEX_SESSION_OPERATOR_TOKEN` or `CODEX_TASK_RECOVERY_OPERATOR_TOKEN` is set while the environment is invalid (`cmd/controller/main.go:103-109`). `CODEX_ROUTING_STATE_TOKEN` is not part of that check: with an invalid environment and a valid routing token the Controller still starts, `ready` is `503` and the routing-state routes answer. `GET /v1/health` is always `200` and `GET /v1/ready` is `200` only when a dispatcher is configured (`internal/api/server.go:1012-1018`). With a valid environment, attempt creation additionally needs a complete route configuration, otherwise `POST /v1/tasks/{id}/attempts` returns `503` (`internal/api/server.go:697-702`, `cmd/controller/config.go:207-233`). The 3000–3899 range, the reserved IDs and the 3900–3902 template range are fixed in code (`cmd/controller/config.go:17-20`, `cmd/controller/main.go:80`).

## Task UI backend

`cmd/task-ui-bff` listens on loopback (`127.0.0.1:8081` by default) and proxies
an allowlist of `/ui/api` routes to the Controller. Non-browser clients use the
`TASK_UI_AUTH_TOKEN` bearer token. Browsers reach it through the tunnel hostname
only with Cloudflare Access mode (`TASK_UI_ACCESS_TEAM_DOMAIN`,
`TASK_UI_ACCESS_AUD`, `TASK_UI_PUBLIC_ORIGIN`), in which the BFF verifies the
Access token itself and refuses cross-site request shapes. Never let a proxy
inject the bearer token for browser traffic. Deployment, verification, rollback
and limits: [self-hosted task UI](integrations/self-hosted-ui.md#cloudflare-access-mode).

## Worker runtime gate

`cmd/agentd` is the headless worker entrypoint. It requires non-empty,
absolute `CODEX_HOME` and a safe `CODEX_ATTEMPT_ID` whose value equals the final
directory name of `CODEX_HOME` (`cmd/agentd/main.go:571-594`). For a Codex-backed
route it starts the official Codex App Server with that attempt-specific
`CODEX_HOME` (`--codex` names the executable). When `CODEX_MODEL` or
`CODEX_MODEL_PROFILE` is `glm-5.3-flash` or `muse-spark-1.3-contributor`, it
instead runs the built-in tool-loop runner, which needs `CODEX_WORKSPACE`,
`CODEX_OPENAI_BASE_URL` and `CODEX_API_KEY` and checks `CODEX_WIRE_API`
(`cmd/agentd/main.go:204-241`, `cmd/agentd/config.go:59-70`). If
`CODEX_REPOSITORY`, `CODEX_BASE_REF` and `CODEX_WORKSPACE` are all set, agentd
prepares that workspace before starting (setting only some is a startup error;
`cmd/agentd/main.go:596-624`).

Without `--listen`, agentd reads newline-delimited JSON requests containing
`prompt` from stdin and writes one result per request. The first request starts
a thread; later requests resume the same thread and start a new turn. A result
holds `thread_id`, the event method names and, when known, `commit_sha`. After a
turn agentd validates and commits the workspace itself when `CODEX_WORKSPACE`
and `CODEX_VALIDATION_COMMAND` (a JSON command array) are both set, running Git
locally and never pushing (`internal/worker/commit.go:14-36`). If only one of
the two is set, or the command is not a non-empty JSON array of non-blank
strings, the turn **fails** with a commit-configuration error
(`internal/worker/commit.go:18-33`), and that error is returned before the
external commit file is read (`cmd/agentd/main.go:115-118`). A failed validation
or Git commit also fails the turn (`internal/git/commit.go:35-80`); the commit
helper never returns an empty SHA without an error. A tool-loop worker always
has `CODEX_WORKSPACE` (it refuses to start without it,
`cmd/agentd/main.go:215-218`), so for it `CODEX_VALIDATION_COMMAND` is
effectively required.

The external fallback applies only when the commit configuration is wholly
absent (neither `CODEX_WORKSPACE` nor `CODEX_VALIDATION_COMMAND` set; the helper
then returns an empty SHA). In that case `CODEX_COMMIT_SHA_FILE` (an absolute,
attempt-scoped path written by an external flow) is read, and `commit_sha` is
set only when the file holds exactly 40 hexadecimal characters
(`cmd/agentd/main.go:119-121,647-658`). A missing, unreadable, or invalid file
leaves the field absent. Both paths are evaluated again after each successful
follow-up turn.

For a persistent Pod worker, pass `--listen 0.0.0.0:8080`; the worker then
serves `GET /v1/healthz`, `GET /v1/result` and `POST /v1/messages` while
preserving one Codex thread (`cmd/agentd/main.go:403-458`). The Controller
reaches it through the Kubernetes Pod proxy on port 8080
(`internal/executor/k3s/kubernetes_runtime.go:479-481`). agentd's own listener
has no authentication and no private-address check; it must be reachable only
through that proxy path. A second concurrent request returns `409`.

Build a Linux amd64 artifact with:

```powershell
$env:GOOS = "linux"
$env:GOARCH = "amd64"
$env:CGO_ENABLED = "0"
go build -trimpath -ldflags "-s -w" -o codex-agentd ./cmd/agentd
```

Historical evidence, not re-verified by the P30 documentation pass: on
2026-09-22/23 the P27 worker-image gate was recorded as verified for `<base-template>` and
the GLM Chat adapter. The stopped template's K3s/containerd image store was
recorded as containing `localhost/codex-worker:agentd-glm-chat-ua-b88eb21e`, and
a Controller-dispatched task on that image passed validation, produced a local
commit, and released its dedicated LXC (`docs/migration/p27-scale-out-preflight-2026-09-23.md`,
`docs/migration/p29-release-ci-2026-09-23.md`). That record does not
prove that templates `<fixed-template>` or `<glm-template>` contain the same cached image, or close
the broader P25 provider and failure matrix. No model key or `CODEX_HOME`
contents belong in the template.

Worker-template migration targets are LXC3900–3902; the Controller accepts only
a template VMID in that range and never allocates it (`cmd/controller/config.go:19-20`,
`cmd/controller/main.go:77-80`). LXC3004, LXC3005, LXC3006, LXC3013 and LXC3090
are also on the Controller's reserved list and are never allocated dynamically.
The migration record preserved `<legacy-template-source>`, `<legacy-template-base>`, `<legacy-template-fixed>` and `<legacy-template-verified>` as
legacy/rollback resources until the 3900–3902 migration is explicitly verified;
they are not deletion targets. That all Codex LXCs are privileged, that only
3900–3902 are approved as new dynamic-worker templates, and that dynamic worker
system roots use `local` SSD storage and DHCP are deployment facts recorded in
the migration notes; no code in this repository proves them.

## Recorded storage layout (P22–P25 checkpoint, historical)

At the P22–P25 checkpoint (2026-09-22) the control and special-runner system
disks were recorded on `local` SSD storage: `<control-guest>` with a 32G `local` rootfs and
`<runner-guest>` with a 100G `local` system disk. The `pool` storage class is reserved for
data and workloads that explicitly need the mechanical array; dynamic worker
system rootfs stays on `local`. These sizes are historical records and were not
re-read in this pass (source: `docs/migration/p22-p25-runtime-2026-09-22.md`). The one value fixed in code is the Session runtime
workspace storage, which is `pool` (`cmd/controller/config.go:284`).

## Private MCP gateway

The optional ChatGPT- and Hermes-facing interface is a separate process built
from `cmd/mcp-gateway` and installed as `codex-mcp-gateway` (the name the unit's
`ExecStart` uses). It wraps the transport-neutral `internal/mcp` tools; it adds
no scheduler or second task database, but it does open the Controller SQLite
file directly (see [architecture](architecture.md)). Settings are flags with
environment fallbacks (except `MCP_GATEWAY_PRINCIPALS_FILE`, which is environment only) (`cmd/mcp-gateway/main.go:35-41,72-115`):

```text
MCP_GATEWAY_LISTEN=127.0.0.1:8090          # default; 0.0.0.0, :: and * are refused
MCP_GATEWAY_DATABASE=/var/lib/codex-controller/controller.sqlite   # required
MCP_GATEWAY_TOKEN=<operator-managed bearer token>                  # required
MCP_GATEWAY_CONTROLLER_URL=http://127.0.0.1:18080                  # optional
MCP_GATEWAY_CONTROLLER_TOKEN=<optional bearer sent to the Controller>
MCP_GATEWAY_PRINCIPALS_FILE=/etc/codex/mcp-gateway-principals.json # optional, environment only (no flag)
```

The token is supplied through `/etc/codex/mcp-gateway.env` with restrictive file
permissions; it is never a tool argument, response field, fixture, or log value.
`MCP_GATEWAY_CONTROLLER_TOKEN` is sent as `Authorization: Bearer ...` to the
Controller, but ordinary Controller routes do not verify it today (finding B17;
[security](security.md)), so it does not authenticate the gateway. Named
principals and per-tool allowlists are described in
[Hermes](integrations/hermes.md).
Install `deploy/systemd/codex-mcp-gateway.service` under a dedicated
`codex-mcp` user. The unit's `UnsetEnvironment` covers only `PROXMOX_TOKEN`,
`KUBERNETES_TOKEN`, `CCH_API_KEY` and `CODEX_MODEL_SECRET_KEY`
(`deploy/systemd/codex-mcp-gateway.service`); keep every other credential
(`SESSION_PROXMOX_TOKEN`, `GITHUB_TOKEN`, OpenAI keys) out of
`/etc/codex/mcp-gateway.env` (see [security](security.md)). Keep the database path within the unit's
`ReadWritePaths` and do not bind the gateway to `0.0.0.0`.

The transport serves JSON-RPC over HTTP `POST` and supports MCP `initialize`,
`ping`, `notifications/initialized`, `tools/list` and `tools/call`; any other
method returns `-32601` (`internal/mcp/transport.go:177-243`). It does not check
the request path, so clients use `/mcp` by convention. `GET` returns `405`, and
`GET /.well-known/oauth-*` returns `404` because OAuth is not implemented
(`internal/mcp/transport.go:119-130`). Bodies are bounded; the HTTP server sets
header, read, write (2 minute) and idle timeouts (`cmd/mcp-gateway/main.go:60-70`).

Of the ten tools, `get_task`, `list_tasks`, `get_task_events`, `submit_task`,
`send_message` and `cancel_task` always operate on the authoritative Controller
SQLite state. `dispatch_task` and `continue_task` need
`MCP_GATEWAY_CONTROLLER_URL` and fail closed without it; with it they, and
`start_attempt` and `retry_task`, are forwarded to the existing Controller HTTP
API (`internal/mcp/server.go:171-176,228-250,295-345`). Attempts created without
the URL have no frozen route and cannot be dispatched later; set the URL first. The
gateway never adds a second scheduler.

The live P22–P25 evidence, including the successful GLM Chat Completions
terminal loop and release reconciliation, is recorded in
`docs/migration/p22-p25-runtime-2026-09-22.md`.
