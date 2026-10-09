# P30 operator documentation accuracy pass (2026-10-09)

TASK: V3 acceptance row P30, final accuracy pass. BASE: `origin/main` at `2fd73eb`.
Method: every command, route, flag, environment variable, file path and
operational claim in the in-scope documents was compared with the code on that
base (route table, `cmd/*/main.go`, `deploy/systemd`, `internal/*`, `ui/`).
Nothing was run against a host and no code was changed. Line numbers are in the
base tree. "Not verifiable" means the claim describes live deployment, policy or
an external service that source code cannot prove; such claims are now marked
historical, reported or unverified in the document itself.

Scope: `README.md`, `docs/operations.md`, `docs/architecture.md`,
`docs/deployment.md`, `docs/recovery.md`, `docs/security.md`,
`docs/integrations/{hermes,chatgpt-mcp-app,self-hosted-ui}.md`.
(`docs/integrations/chatgpt-mcp-tool-contract.json` was read as a cross-check:
its ten tool names match `internal/mcp/server.go:178-199`.)

## Cross-cutting corrections

1. **`codexctl` is retired.** `README.md` still listed a CLI; `docs/operations.md`
   already said retired. Verified `cmd/` has no `codexctl` directory. README now
   names REST, the MCP gateway and the Web UI/BFF.
2. **B17.** No doc stated that ordinary `/v1` routes are unauthenticated. Verified
   the route table `internal/api/server.go:244-260` (no wrapper) against the three
   token-gated groups `261-265`, `internal/api/session_*_operator.go`. Added to
   README, operations, architecture, security, Hermes, ChatGPT and UI docs, with
   the firewall (reported applied 2026-10-09, not verifiable here) and the design
   pointer `docs/migration/controller-request-auth-design-2026-10-09.md` (design
   only). The optional `MCP_GATEWAY_CONTROLLER_TOKEN` and `TASK_UI_CONTROLLER_TOKEN`
   are sent as bearer headers (`internal/mcp/controller_client.go:137-139`,
   `cmd/task-ui-bff/main.go:186-188`) but no ordinary route checks them; the docs
   called them "service auth".
3. **Publication is not wired.** README, architecture and operations said the
   Controller "publishes a branch and PR". `grep` finds no import of
   `internal/publication` outside the package itself. What the code does: the
   background loop (`cmd/controller/main.go:204,216-225`) and
   `POST .../complete` call `ResultConsumer.Complete`
   (`internal/orchestrator/result_consumer.go:134-138`), which records validation
   and a local ref and releases capacity. Docs corrected; `recovery.md` no longer
   claims a GitHub reconciliation step exists.
4. **Model routing.** `architecture.md` said "full-coding routes OpenAI primary
   then Muse; GLM remains fail-closed until its adapter is implemented", and README
   said Muse is the configured full-coding fallback. Code:
   `internal/modelrouter/routes.go:121-143` (normal → OpenAI `gpt-6-luna`
   responses/high; `quota_fallback` → GLM-5.3 Flash chat-completions/max for the
   worker, Muse for the orchestrator), no health selection or failover
   (`routes.go:119-120`), GLM chat adapter implemented (`internal/muse/chat.go`).
   Attempt creation needs a route or returns 503 (`internal/api/server.go:693-707,734-741`).
   `profile`/`model_profile` is a legacy role marker (`server.go:1063-1081`).
5. **MCP gateway is not read-only and not an HTTP client for everything.**
   `internal/mcp/server.go:213-392`, `171-176`: six tools use SQLite directly;
   `start_attempt`/`retry_task` use the Controller only with
   `MCP_GATEWAY_CONTROLLER_URL`. `security.md` and `chatgpt-mcp-app.md` called the
   no-URL mode "read-only". Auth runs for notifications too
   (`internal/mcp/transport.go:131-145`); the old text exempted them.
6. **Cancel does not stop workers.** `cancelTask` (`internal/api/server.go:757-768`)
   calls `Store.CancelTask` (`internal/store/tasks.go:94-124`): state plus event
   only. No code path in the Controller cancels the Job from this route. Documented
   as a limit (operations, Hermes, ChatGPT, UI).

## Per document

### README.md
- Verified: `-ShowPlan` is read-only and prints `PLAN_VERSION=v3-final` then P0-P30
  (`deploy/bootstrap/v3/Invoke-V3Migration.ps1:8-47`); VMID ranges and execution
  classes (`internal/domain/task.go:8-10`, `cmd/controller/config.go:17-20`).
- Corrected: CLI claim, publication claim, models bullet (item 4), added the
  authentication bullet and links to recovery and the three integration docs.
- Not verifiable: GLM task result of 2026-09-22 (kept as dated historical evidence);
  VM101 routing policy (design statement).

### docs/operations.md
- Verified: all route paths and verbs (`server.go:244-265`); request/response
  fields and status codes for create, attempt, dispatch, turns, messages, cancel,
  retry (`server.go:84-123,395-461,716-824,1029-1061`); `CODEX_TASK_RECOVERY_OPERATOR_TOKEN`
  rules (`server.go:275-304`, `cmd/controller/main.go:103-107,198-203`); recovery
  request fields and limits (`server.go:558-690`); release steps, resolutions and
  the `effect_absent`/`effect_observed` rule (`internal/store/release_progress.go:15-24,130-131,255-276`);
  collision handling (`internal/capacity/proxmox.go:305-306`, `manager.go:128`).
- Corrected: "nodes/capacity/providers endpoints remain unimplemented stubs"
  (no such routes exist; only the retired CLI printed that text); `/v1/ready`
  semantics; the "statically configured for glm" paragraph (now marked historical;
  current route code described); example `profile = "openai-primary"` replaced by
  `worker` with the role-marker explanation; "every write is attributable":
  the recorded operator is the fixed label `task-recovery-operator`
  (`server.go:579,666`), so attribution rests on the confirmation text; the
  "fixed Controller address" (now a documentation placeholder; default listen is
  `127.0.0.1:8080`); "Controller validates and commits" (the worker does,
  `internal/worker/commit.go:14-36`); MCP "equivalent" to REST (it is not the
  same path); added cancel/retry preconditions, event cursor and stream, tool
  list (ten tools), other protected routes (Session operator, routing state).
- Not verifiable: LXC210 as active Controller, the worker image tag and the
  GLM/Muse results (now under a dated "recorded" heading); that `curl --header @file`
  works on the operator's curl (documented curl feature, not code); that the
  firewall exists.

### docs/architecture.md
- Verified: VMID/template ranges and reserved list (`cmd/controller/config.go:17-20`,
  `main.go:80`); `CODEX_HOME` = attempt ID rule (`cmd/agentd/main.go:571-594`);
  gateway/BFF as separate processes; task path and completion path (items 3, 5).
- Corrected: publication, routing, invariants (VMID range enforced in code, Proxmox
  token privilege not provable), added the authentication boundary.
- Not verifiable: LXC220 taint, VM101 role, guest names, "dynamic workers contain
  no provider key before claim" (template/image content). Marked as design facts
  in the document.

### docs/deployment.md
- Verified: `cmd/agentd` env, flags and endpoints (`cmd/agentd/main.go:288-289,403-458,571-624`),
  pod proxy port (`internal/executor/k3s/kubernetes_runtime.go:479-481`); build
  command; gateway env names, defaults, wildcard refusal, unit (`cmd/mcp-gateway/main.go:20-127`,
  `deploy/systemd/codex-mcp-gateway.service`); JSON-RPC methods and status codes
  (`internal/mcp/transport.go:119-243`).
- Corrected: agentd text said it "does not infer the SHA or run Git"; it prepares the
  workspace, validates and commits locally (`internal/worker/commit.go`), falling
  back to `CODEX_COMMIT_SHA_FILE`; added the undocumented `GET /v1/result`;
  added the Controller process section (flags, required env, route env, ready
  behavior, no unit in repo); added `MCP_GATEWAY_PRINCIPALS_FILE`; path is not checked
  by the gateway; "dispatch/continuation fail closed" completed with the
  start/retry behavior; image and storage notes relabelled historical.
- Not verifiable: image presence in templates 3900-3902, LXC privilege/DHCP/storage
  facts, the 32G/100G sizes (cited to the 2026-09-22 migration note).

### docs/recovery.md
- Verified: release step order (`internal/store/release_progress.go:15-24,51-54`,
  `internal/orchestrator/release_operations.go:55-141`), label/ownership checks
  (`kubernetes_runtime.go:427-477`), deterministic branch (`server.go:463`).
- Corrected: the order was wrong. The code verifies the Proxmox identity and stops
  the worker **before** deleting the Kubernetes Node (`release_operations.go:67-83`).
  Progress is checkpointed **after** each step (`capacity_adapter.go:217,245-256`),
  not before; documented, including the idempotency dependency. Added the REST
  recovery pointers; removed the unreachable GitHub reconciliation step.
- Not verifiable: that restart/failure scenarios pass as release gates
  (acceptance state, not code).

### docs/security.md
- Verified: Job/Pod label and ownership checks (callers `Observe`, `SendMessage`,
  `Cancel`, `CollectResult`, `kubernetes_runtime.go:334-394`); release ordering and
  the bounded stop poll (30 s, 250 ms; `release_operations.go:102-141`);
  gateway unit unsets (`deploy/systemd/codex-mcp-gateway.service`).
- Corrected: the read-only claim, the "authenticated adapter" claim, the missing B17
  section and token table.
- Not verifiable: Proxmox token ACL, CC Hub key-file permissions, the `C:\WebCodexWorkspace`
  policy, firewall rules. Now stated as policy or reported facts.

### docs/integrations/hermes.md
- Verified against `internal/mcp/principals.go` (file shape, mode check,
  blank-hash list, reserved name, 64 KiB), `principals_open_unix.go` (FIFO and
  symlink handling), `transport.go:176-243` (`-32001`, audit line), `server.go:39-58`
  (annotations), `cmd/mcp-gateway/main.go` (wildcard refusal, required token).
  The file was already accurate on these points.
- Added: B17 pointer and firewall status, authentication-before-parse, a "what the
  principal does not give you" section (direct SQLite writes, shared Controller
  credential, cancel semantics).
- Not verifiable: Hermes client behavior (`trust: untrusted`, `include`, approval
  and replay rules, `${VAR}` expansion) comes from Hermes documentation, not this
  repository; phase H4 acceptance.

### docs/integrations/chatgpt-mcp-app.md
- Verified: protocol methods, bearer header, `/mcp` convention, tool names and
  required arguments (`transport.go`, `server.go:178-199`), tunnel unit
  (`deploy/systemd/codex-mcp-tunnel.service`).
- Corrected: "except notifications", the "read-only flow", "authenticated adapter",
  the write list (added `send_message`), the loopback Controller wording; added the
  retirement status (assessment H-D4) and cancel limit.
- Not verifiable: the OpenAI help-center and Secure MCP Tunnel links, plan
  availability of Developer Mode.

### docs/integrations/self-hosted-ui.md
- Verified: BFF allowlist (`cmd/task-ui-bff/main.go:134-165`), body limit, error
  redaction, flags and env (`:30-86`), auth on `/ui/api` only (`:101-122`), Vite
  config (`ui/vite.config.ts`), npm scripts (`ui/package.json`), event client
  (`ui/src/api/events.ts`).
- Corrected: BFF "rejects public listener addresses by default" (it refuses only
  wildcard hosts, with no override flag); unit "binds to loopback" (the BFF default
  does); `Last-Event-ID` resume (the UI uses `?after=`); static files are
  unauthenticated; install command (`npm ci`, matching the repository gate); the
  second Vite proxy and second page; the claim that the UI shows UNKNOWN as needing
  reconciliation (no such rendering found).
- Not verifiable: reverse-proxy header injection, Tailscale deployment, whether
  `codex-controller-v3.service` exists on the host (not defined in this repo).

## Could not verify (summary)

- Anything about the running system: guest roles and names, deployed binary
  identity and flags, image tags in templates, storage layout, firewall rules and
  persistence, Proxmox token privileges, key-file modes.
- External documentation and services: OpenAI Apps SDK / Developer Mode / Secure
  MCP Tunnel pages, Hermes client semantics.
- Gate/test status of the restart, failover and failure-injection scenarios
  (acceptance rows in `docs/CURRENT_STATE.md`).
- Windows-only text (PowerShell examples, `C:\WebCodexWorkspace`) was kept; the
  commands were read, not executed.

## Observations for the orchestrator (no code changed)

- Release-step intent is not persisted before each step; only the outcome is
  (`capacity_adapter.go:245-256`). `AGENTS.md` and `docs/recovery.md` say "persist
  intent before every infrastructure mutation"; for the release path this holds
  only at claim and progress-row creation.
- `internal/publication` is unused by any binary; README previously implied
  otherwise. Whether to wire or delete it is an architecture decision.
- `cmd/controller` serves with `http.ListenAndServe` (no timeouts), already noted in
  the auth design (A2).
- The recovery audit operator is a constant, so recovery writes cannot be attributed
  to a person without the free-text confirmation.
