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
  (`deploy/bootstrap/v3/Invoke-V3Migration.ps1:8-47`); VMID ranges
  (`cmd/controller/config.go:17-20`). Round 4 correction: the earlier note that execution
  classes were verified checked only the enum constants (`internal/domain/task.go:8-10`),
  which is not an executable route; see Round 4.
- Corrected: CLI claim, publication claim, models bullet (item 4), added the
  authentication bullet and links to recovery and the three integration docs.
- Not verifiable: GLM updated-image task result (dated 2026-09-23 in
  `p27-scale-out-preflight-2026-09-23.md`, kept as historical evidence); VM101 routing
  policy (design intent, not implemented).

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
- Not verifiable: `<control-guest>` as active Controller, the worker image tag and the
  GLM/Muse results (now under a dated "recorded" heading); that `curl --header @file`
  works on the operator's curl (documented curl feature, not code); that the
  firewall exists.

### docs/architecture.md
- Verified: VMID/template ranges and reserved list (`cmd/controller/config.go:17-20`,
  `main.go:80`); `CODEX_HOME` = attempt ID rule (`cmd/agentd/main.go:571-594`);
  gateway/BFF as separate processes; task path and completion path (items 3, 5).
- Corrected: publication, routing, invariants (VMID range enforced in code, Proxmox
  token privilege not provable), added the authentication boundary.
- Not verifiable: `<k3s-control-guest>` taint, `<runner-guest>` role, guest names, "dynamic workers contain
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
  back to `CODEX_COMMIT_SHA_FILE` only when the commit configuration is wholly absent (round 2: partial or invalid configuration fails the turn before that file is read); added the undocumented `GET /v1/result`;
  added the Controller process section (flags, required env, route env, ready
  behavior, no unit in repo); added `MCP_GATEWAY_PRINCIPALS_FILE` (environment-only; the gateway has no flag for it,
  `cmd/mcp-gateway/main.go:113`; the file itself is checked: regular file, no symlink on
  unix, mode at most 0640, `internal/mcp/principals.go:106-122`,
  `principals_open_unix.go:21-23`; the earlier note that the path is not checked was wrong); "dispatch/continuation fail closed" completed with the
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

## Round 2 (codex-a review of aff1f45, CHANGES_REQUESTED, 2026-10-10)

Findings and fixes (docs only):

1. **P1 firewall admission** (`docs/security.md`): removed Hermes from the list of
   Controller clients to admit. The rule is now stated the other way round: the
   Controller port admits loopback and the Controller guest's own address, plus
   hosts the owner explicitly adds; the Hermes guest is never one of them and
   reaches the gateway port only, because admitting it would bypass the gateway
   principal and tool allowlist. It is written as policy, not as a description of the
   live firewall (no firewall receipt exists in this repository).
2. **P2 continuation readback** (`self-hosted-ui.md`, also `hermes.md`,
   `chatgpt-mcp-app.md`): the round-1 text said an ambiguous outcome could be read
   back through task events. Code: events expose only ID, type and time
   (`internal/api/server.go:134-138`); `task.continuation_requested` is written at
   request time (`internal/store/continuations.go:98`) and the later
   DELIVERED/REJECTED/UNKNOWN state is updated without an event
   (`continuations.go:148-175`); there is no GET route for continuations
   (`server.go:244-265`); `GET .../messages` shows text, not state
   (`server.go:144-149`). Documented the one readback that exists, repeating
   `POST .../turns` or `continue_task` with the exact original attempt, body and key
   (existing record returned, no sender call, `continuations.go:56-73,148-154`,
   `server.go:796-798`; different body is 409), that the UI does not keep the key,
   that a new key must never be used, and that there is no continuation settlement:
   an unresolved UNKNOWN stays open for escalation.
3. **P2 commit-file fallback** (`deployment.md`): `CommitConfiguredWorkspace` rejects
   one-of-two configuration and an invalid command (`internal/worker/commit.go:18-33`)
   and `session.resultFor` returns that error before reading the file
   (`cmd/agentd/main.go:115-121`); `git.Commit` never returns an empty SHA without an
   error (`internal/git/commit.go:35-80`); tool-loop workers always have a workspace
   (`main.go:215-218`). The fallback is documented as available only when
   `CODEX_WORKSPACE` and `CODEX_VALIDATION_COMMAND` are both absent. The round-1
   verification claim in this report was corrected accordingly (agentd entry).
4. **P2 Hermes client guarantees** (`hermes.md`): approval, replay, `outcome_uncertain`,
   `readOnlyHint` handling and fail-closed `${VAR}` expansion are marked UNVERIFIED
   client behavior at the point of use, the configuration section is titled
   "proposed; client behavior unverified", and the verification section says the probe
   proves only gateway authentication and the tool list. Server-side allowlist,
   annotation and audit claims, which were verified in code, are kept.

Rechecked for the same kind of overstatement (every occurrence of "Hermes",
"firewall" and "admit" in the nine in-scope documents):
- `hermes.md` intro and topology: "reaches the Controller only through the gateway"
  and "the guest holds one credential" were stated as fact; now "is meant to" /
  "required configuration (not verified on the live guest)", and the guest is stated
  as never admitted to the Controller port.
- `operations.md`, `security.md`, `hermes.md`: the firewall is "reported applied
  2026-10-09" everywhere, never as verified; "a host the firewall admits" in
  `operations.md` and `chatgpt-mcp-app.md` replaced with the explicit admission rule.
- `chatgpt-mcp-app.md`: the UNKNOWN procedure pointed at `get_task_events`; replaced
  with the same-key readback and the no-settlement statement. Its H-D4 retirement
  note quotes the assessment's decision table and was left as a quotation.
- `architecture.md`, `README.md`, `deployment.md`, `recovery.md`: mention Hermes or
  the firewall only by link or by the unauthenticated-route statement; no change.
- Gateway-side Hermes claims (principal file validation, `-32001`, audit line,
  annotations) were rechecked against `internal/mcp/principals.go`, `transport.go` and
  `server.go` and are unchanged.

Round 3 update: the codex-a probes against 48e744d were re-run here on a scratch copy
(log `_inputs/claude-p30-20261009/r3-logs/red-r3-candidate.log`): one MCP `continue_task`
leaves two durable user messages (DELIVERED and UNKNOWN), same-key readback returns the
same record with one worker call; offline `start_attempt` stores no route and dispatch
returns 409. operations.md, chatgpt-mcp-app.md, security.md and deployment.md now say so;
the fix is outside this docs lane. Original round-2 observation:

Observation (no code changed): the gateway's `continue_task`
calls `DeliverContinuation` in the shared SQLite store with the caller's key and, as
its sender, `ControllerClient.SendMessageForAttempt`
(`internal/mcp/controller_client.go:83-109`), which posts to `/v1/tasks/{id}/turns`
with a generated key; that route runs `DeliverContinuation` again. One MCP
continuation therefore appears to create two continuation records and two user
messages. This was read in round 2 and exercised by the round 3 probe above.

## Round 4

Findings from the codex-a review of 8fee0fd, all docs only.

- P2 execution class: at this source `SharedLXC` and `VMSpecial` are enum declarations only
  (`internal/domain/task.go:8-10`); intake sets `DedicatedLXC` (`task.go:40-48`); REST intake
  rejects `execution_class` (`internal/api/server.go:84-91`); MCP submit has no such argument
  (`internal/mcp/server.go:401-407`); the broker carries no class (`internal/orchestrator/broker.go:33-43,57-81`).
  README (intro and execution model) and `architecture.md` (intro, VM101 row, invariant) now say
  dedicated-lxc is the only class in use and mark shared/VM101 routing as design intent. The
  earlier claim here that execution classes were verified checked enum constants only.
  Reviewer probe `TestP30ReviewerSpecialExecutionClassUnavailable` reproduced on a scratch export
  of 8fee0fd (log `_inputs/claude-p30-20261009/r4-logs/red-r4-candidate.log`).
- P3 deployment.md: the invalid-environment startup refusal checks `CODEX_SESSION_OPERATOR_TOKEN` and
  `CODEX_TASK_RECOVERY_OPERATOR_TOKEN` only (`cmd/controller/main.go:103-109`); a routing-state token does
  not trigger it (probe `TestP30ReviewerRoutingTokenDoesNotFenceInvalidEnvironment`). Named explicitly.
- P3 date: the updated-image GLM receipt is under the 2026-09-23 heading of
  `p27-scale-out-preflight-2026-09-23.md` (lines 85-128); README and operations.md now say 2026-09-23.
  The migration records themselves are unchanged.
- README re-scan: sentence by sentence. Besides the two items above, the "Authentication", "Models",
  "Secrets" and the publication statements are source-cited or already qualified; the plan-inspection
  command is read-only per the earlier check. No other design-intent statement is presented as implemented.
  The "Secrets" bullet was a policy statement worded as fact; it is now labelled policy, with the
  source-verified Secret-reference point cited and the template/Proxmox-mount claim marked unverified.

## Round 5

Findings from the independent Opus review of d3faac4 (docs only). Each was checked against the code first.

- P2-1 Proxmox identity (security.md, architecture.md invariants): `PROXMOX_TOKEN` capacity range 3000-3899 is a code
  constant (`cmd/controller/config.go:17-18,109`, `main.go:113`), but with the Session runtime configured a second,
  distinct `SESSION_PROXMOX_TOKEN` is required (`config.go:64-72`) and handed to the Session Proxmox runtime
  (`main.go:123-127,208-213`), which allocates persistent guests in 4000-4999 (`internal/store/session_runtime.go:13-14`,
  `internal/sessionruntime/manager.go:189`). The old "narrow identity ... cannot modify persistent guests ... enforced in
  code" text contradicted `deployment.md:23`; reworded, Proxmox-side privileges marked unverified.
- P2-2 routing agent (README, architecture, operations x2): `cmd/codex-routing-agent` polls every 30 s (default,
  `main.go:46-53`), classifies `rate_limit_reached`, credit/usage depletion and `OrdinaryUsageAllowed=false` as
  `quota_fallback` (`internal/codexrouting/quota.go:26-48`) and posts it with `CODEX_ROUTING_STATE_TOKEN`
  (`main.go:65,96-97`). All four places now say the protected route is the sink of an automatic switch, running the agent
  enables automatic same-account switching, policy (AGENTS.md, D5) forbids it in production, deployment not verified.
- P2-3 gateway unit (security.md): `UnsetEnvironment` in `deploy/systemd/codex-mcp-gateway.service` names only
  `PROXMOX_TOKEN KUBERNETES_TOKEN CCH_API_KEY CODEX_MODEL_SECRET_KEY`; the BFF unit also unsets `GITHUB_TOKEN`. Text now
  lists exactly that and says the rest is a deployment rule for the environment file.
- P3: operations.md dispatch `409` covers an UNKNOWN Job creation (`broker.go:73-75`, `api/server.go:454-458`); the MCP
  duplicate-message caveat now has pointers in chatgpt-mcp-app.md and hermes.md; security.md no longer suggests a separate
  gateway host (the gateway opens the SQLite file directly); the architecture invariant for dynamic workers and the VMID rule
  are marked design intent; the observation loop exits for good when `RunOnce` fails (pending-spec listing error), logged only
  (`observation_loop.go:35-40,69-78`, `main.go:216-225`); the principals-file entry above is corrected (environment-only).
- Re-scan for design intent or deployment fact written as enforced fact, across README, architecture, security, deployment,
  operations, recovery and the three integration docs (grep for enforced, never, cannot, must not, only, guarantee, fail
  closed, then read each hit in context). One more found and fixed: the CC Hub / key-handling paragraph in security.md
  (root-owned 0600 file, keys absent from templates and images) is now policy/unverified. Others rechecked and left: Hermes
  client behavior (already marked unverified), VMID template list and reserved IDs (cited to config.go), commit helper
  (cited), recovery "never gambles" (procedural), gateway auth statements (cited to principals.go and transport.go).

## Round 6

Second independent Opus review of 9d14e73 (docs only); each finding checked against the code.

- P2-A recovery.md opening rule: rewritten as design intent plus the real gap. The release checkpoint is written after a
  step returns (`COMPLETED`, or `UNKNOWN` on error: `internal/orchestrator/capacity_adapter.go:245-256`); restart resumes after
  the last `COMPLETED` step (`:226-231`); a `COMPLETED` attempt whose `release_progress` is not `DONE`/`COMPLETED` stays in the
  pending list (`internal/store/execution_specs.go:106-118`), so the observation loop (`cmd/controller/main.go:204,216-225`)
  re-runs the step with no reconciliation. Stated as "tracked in an open work item"; no file link, since the audit document
  is not on main.
- P2-B deployment.md gateway unit: only `PROXMOX_TOKEN KUBERNETES_TOKEN CCH_API_KEY CODEX_MODEL_SECRET_KEY` are unset
  (`deploy/systemd/codex-mcp-gateway.service` line 12); other credentials must stay out of the environment file.
- P3: (1) routing agent also posts `normal` when ordinary usage is allowed; at startup it republishes the saved generation only after
  a fresh quota read confirms its mode (`internal/codexrouting/coordinator.go:47-60,121-160`): README, architecture, operations x2. (2) hermes.md: the shared token still
  authenticates as `default` with every tool (`cmd/mcp-gateway/main.go:204-213`); never give it to Hermes. (3) chatgpt-mcp-app.md
  and hermes.md pointed at a non-existent heading; now "Interacting with Codex after dispatch". (4) deployment.md marks the
  principals file environment-only. (5) security.md and architecture.md: the gateway needs the SQLite file readable and
  writable (`ReadWritePaths=/var/lib/codex-controller`). (6) the 30 s routing-agent default is at
  `cmd/codex-routing-agent/main.go:46-53`. (7) chatgpt-mcp-app.md mirrors the dispatch UNKNOWN note and states that
  `dispatch_task` carries no idempotency key (`internal/mcp/controller_client.go:140-150`, request body at `:67-71`).
  (8) operations.md lists every dispatch status: 202, 400, 404, 409, 500, 503 (`internal/api/server.go:395-461`).
  (9) recovery.md: publication timeouts marked not wired.
- Sweep: every sentence containing never, always, only, enforced, enforces, cannot, must not or guarantee in the nine
  in-scope documents was read in context: 158 sentences (README 7, architecture 10, security 16, recovery 4, deployment 22,
  operations 42, chatgpt-mcp-app 14, hermes 35, self-hosted-ui 8). Changed: operations.md "never automatically replayed"
  (scoped to the clone path), architecture.md event "never chain-of-thought" (design intent), chatgpt-mcp-app.md "tool results
  contain no credentials" (fixed fields; scrubbing unverified), self-hosted-ui.md "never embeds a secret" (cites `ui/src`).
  The rest are cited in place, procedural policy, or already marked reported/unverified.
