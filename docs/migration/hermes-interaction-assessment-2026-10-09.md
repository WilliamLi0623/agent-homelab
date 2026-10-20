# Hermes as interaction entry: feasibility assessment and plan amendment (2026-10-09)

Work package: `WP-HERMES-01`. Author: Claude (Opus 5.5), orchestrator/planner, at the
owner's request to assess an external Hermes integration report and add it to the plan.
State: **PROPOSED, off the critical path.** Nothing was installed, deployed, published or
deleted for this record. Owner decisions H-D1 to H-D4 (section 6) gate every phase after H0.

## 1. Verdict

Feasible, with corrections. Adopt the report's core boundary: Hermes is an interaction and
delegation layer above the Controller; the Controller stays the only authority for task
state, routing, capacity, Proxmox/K3s actions, UNKNOWN settlement and recovery. Hermes never
receives Proxmox, Kubernetes, Session or recovery-operator credentials.

Five report recommendations are changed here (section 4). The largest change: Hermes
connects through the **existing MCP gateway** with Hermes's own MCP client, instead of a new
Python REST plugin, so MCP is kept rather than retired. `codexctl` retirement already runs
as `WP-ARCH-SIMPLIFY-01` and is not redefined here.

Hermes does not create model quota. Under the 2026-10-09 quota situation (Muse weekly limit
reached, codex-b reviewer intermittently at its usage limit), its value is a single
natural-language entry point and the ability to route Hermes's own reasoning to a provider
that still has quota. It does not change the reviewer policy or the single-writer rule.

## 2. Hermes facts verified on 2026-10-09

Source: the official repository `NousResearch/hermes-agent` (MIT), read through the GitHub
API at tag `v0.21.6`.

| Claim in the report | Finding | Effect |
| --- | --- | --- |
| Latest stable is v0.21.5 | Superseded: **v0.21.6** published 2026-10-08. It fixes four dashboard authentication issues and one where automatic git calls (session snapshots, subagent worktrees, worktree cleanup) could run `clean`/`smudge`/`process` filters from an untrusted repository's own config. | Pin v0.21.6 or a later reviewed tag. The git-filter fix matters because Hermes would operate on our worktrees. |
| Pin a release, no auto-update | Confirmed necessary: the v0.21.5 to v0.21.6 window has 8,867 non-merge commits and 2,106 merged PRs in two weeks. | Pin the tag; disable update checks; upgrade only after a smoke test. |
| Codex, Claude Code, OpenCode delegation is bundled | Confirmed: `skills/autonomous-ai-agents/{codex,claude-code,opencode}/SKILL.md`. | No custom delegation harness. |
| AGY needs a custom skill | Superseded: `optional-skills/autonomous-ai-agents/antigravity-cli/SKILL.md` exists (drives `agy -p`). | Use the optional skill. Blocker B11 (headless command execution) still applies. |
| Hermes can consume MCP | Confirmed, with controls: per-server `include`/`exclude` tool allowlists; `trust: untrusted` makes every tool without `readOnlyHint: true` require user approval; after a transport session expiry only read-only tools are replayed, write tools return `outcome_uncertain`. | Matches the project's UNKNOWN rule (no blind replay of a mutation). Basis for correction C1. |
| Dashboard: loopback 9119 behind a reverse proxy | Default bind `127.0.0.1:9119`. A non-loopback bind requires an auth provider and fails closed without one. A DNS-rebinding guard requires the Host header to match the bind. | The report's proxy block (`Host $host` to a loopback bind) must be proven in a PoC; it may be rejected. |
| Muse Code subscription plugin | Catalog entry `plugin-catalog/hermes-muse-code.yaml` points to a single community repository (3 stars, last push 2026-09-27). | Deferred: low maturity, subscription terms unverified, and Muse quota is the current constraint anyway. |

## 3. Repository facts verified

Checked at `da96d8d` (primary lane candidate, branch `agent/codexctl-recovery-prep-20261009`)
and `d6f398b` (`main`) where unchanged.

- **Ordinary Controller routes have no request authentication.** `internal/api/server.go:244-265`
  registers `/v1/tasks...` (create, dispatch, complete, cancel, retry, messages, turns) without
  a check; only task recovery (`CODEX_TASK_RECOVERY_OPERATOR_TOKEN`, `taskRecoveryOnly`),
  Session operator routes and `/internal/v1/routing-state` require bearer tokens. The default
  listen address is `127.0.0.1:8080` (`cmd/controller/main.go:29`). Network placement is the
  only protection, so "Hermes calls the Controller directly" is unsafe. The BFF forwards
  `TASK_UI_CONTROLLER_TOKEN`, but the Controller does not check it.
- **MCP gateway** (`cmd/mcp-gateway`, `internal/mcp`): bearer token (`MCP_GATEWAY_TOKEN`),
  private listen address, runs as the `codex-mcp` user with infrastructure tokens unset
  (`deploy/systemd/codex-mcp-gateway.service`). Tools: `submit_task`, `start_attempt`,
  `get_task`, `list_tasks`, `send_message`, `continue_task`, `cancel_task`, `retry_task`,
  `dispatch_task`, `get_task_events`. No recovery tools. No MCP tool annotations. One token,
  so every client shares one principal.
- **BFF** (`cmd/task-ui-bff/main.go:134-164`): requires `TASK_UI_AUTH_TOKEN`; allowlist covers
  task list/create/get, attempts, messages, events and stream, turns, cancel, retry.
- **Running a durable task needs three calls**: `submit_task` (or `POST /v1/tasks`) only
  creates the row; `start_attempt` and `dispatch_task` make it execute. The report's adapter
  exposes create only, so a task created from Hermes would never run.
- **codexctl**: `WP-ARCH-SIMPLIFY-01` S0-S2 (protected REST recovery plus curl runbook,
  parity, docs) is implemented at `da96d8d`, awaiting independent review; S3 deletion of
  `cmd/codexctl/main.go` and `main_test.go` stays separately gated. Its S1 recovery path
  replaces the report's "keep codexctl for reconcile break-glass".

## 4. Corrections to the report

- **C1 Adapter = existing MCP gateway.** Hermes uses its MCP client against the gateway with
  `include` limited to the tools in section 5 and `trust: untrusted`. Reasons: the gateway is
  tested Go code with its own allowlist, bearer auth, redaction and a low-privilege service
  user; Hermes's MCP semantics already give approval for writes and no replay of uncertain
  writes; a Python plugin would duplicate the allowlist in a second language without our
  test suite. MCP therefore stays in P4. Retiring only the ChatGPT tunnel exposure
  (`codex-mcp-tunnel.service`) is a later, separate owner decision (H5). A native plugin is
  the fallback only if the PoC proves the MCP client incompatible.
- **C2 Host split.** `<development-guest>` is a privileged development LXC where agents run with full
  access and `dev` has passwordless sudo; any credential stored there is readable by every
  agent. It may host Hermes only for development delegation, with no Controller, MCP gateway
  or provider-production credentials. An operator-facing Hermes holding a real gateway token
  runs on a separate unprivileged guest (VM preferred, as in the report) that can reach only
  the gateway port.
- **C3 Version.** Pin v0.21.6 or later, not v0.21.5.
- **C4 AGY.** Use the bundled optional `antigravity-cli` skill; no custom skill.
- **C5 Gateway principal.** Hermes needs its own gateway credential so audit can tell Hermes
  from other MCP clients. The gateway currently accepts one token; adding a second
  named principal is a small, tested change (H2) and must not widen any tool.

Kept from the report: Web UI stays as the observation/approval fallback; Hermes model
fallback applies to Hermes's own reasoning only and never to Controller execution routing;
no P28 Session tools until `/v1/sessions` opens through its own gates; Hermes outage leaves
UI and REST working; Hermes state (`HERMES_HOME`) is backed up and treated as secret.

## 5. Tool exposure (Hermes MCP `include` list)

| Tool | Hermes | Approval |
| --- | --- | --- |
| `get_task`, `list_tasks`, `get_task_events` | included | none once annotated `readOnlyHint` (H2); until then approval |
| `submit_task`, `send_message`, `continue_task` | included | per call; idempotency key required by the gateway contract |
| `start_attempt`, `dispatch_task` | included from H4 only | per call; the Controller still decides route and capacity |
| `cancel_task`, `retry_task` | included | per call |
| recovery, release reconcile, routing state, Session routes | not exposed | operator curl runbook or UI only |

## 6. Phases and owner decisions

| Phase | Work | Acceptance | Gate |
| --- | --- | --- | --- |
| H0 | This assessment and plan amendment | Recorded on the board and in the plan | done by this record |
| H1 | Hermes v0.21.6 in `<development-guest>` as `dev`, development delegation only | `hermes doctor` passes; bundled skills run a read-only task in a scratch worktree for Claude Code, Codex and OpenCode; no Controller/gateway credential on the host; update checks off; never assigned to a registered lane without the orchestrator | **H-D1** install in `<development-guest>`; **H-D2** which provider/credential Hermes reasons with |
| H2 | Gateway changes and Hermes contract tests (Claude Code worker in tmux, `<development-guest>`): `readOnlyHint` on read tools, second named token principal, `docs/integrations/hermes.md` with the config template; local test stack Hermes -> gateway (test token) -> Controller on a temporary SQLite DB | Read tools run without approval, write tools need approval, wrong token and gateway down fail closed, expired session gives `outcome_uncertain` and no replay, duplicate `submit_task` with one idempotency key returns one task; full merge gate | Starts after `WP-ARCH-SIMPLIFY-01` S2 is accepted (both touch `internal/mcp`) |
| H3 | Operator guest for Hermes: unprivileged, reaches only the gateway; dashboard on loopback or with its own auth provider; HTTPS proxy proven against the Host guard; `HERMES_HOME` backup | Reboot survives; no PVE/K8s/Session credential; direct Controller port unreachable from the guest | **H-D3** guest type and VMID outside 3000-4999/3990; infrastructure mutation per `AGENTS.md` |
| H4 | Parallel run against the real gateway with Hermes's own token | Same task identical in Hermes, UI and REST; cancel/retry approvals; restart and stream reconnect; no duplicate effects | Gateway redeploy follows the runtime deployment gate (B8); token issuance is an owner credential action |
| H5 | Cutover decision | Hermes primary, UI fallback; decide whether to retire the ChatGPT MCP tunnel | **H-D4** owner |

Effort estimate: H1 0.5 day, H2 1-2 days, H3 1 day, H4 1-2 days. None of it is on the
G-LIFECYCLE critical path, and it does not take coding capacity from WP-01B or P28 while
those lanes have ready work.

## 7. Risks

| Risk | Mitigation |
| --- | --- |
| Prompt injection drives a write | `include` allowlist, `trust: untrusted`, no recovery or infrastructure tools, Controller-side validation unchanged |
| A second orchestrator competes with the board | Hermes acts on registered lanes only through the orchestrator's assignment; one writer per worktree |
| Credentials readable in `<development-guest>` | No Controller/gateway credential in `<development-guest>` (C2) |
| Hermes churn breaks the setup | Tag pin, no auto-update, smoke test before upgrade, backup before upgrade |
| Untrusted repository config runs during Hermes git calls | v0.21.6 minimum (C3) |
| Ordinary Controller routes are unauthenticated | Hermes never gets a network path to the Controller port; see section 9 (SEC-CTRL-AUTH) |

## 8. Owner decisions (2026-10-09) and H1 result

| Decision | Owner answer | Consequence |
| --- | --- | --- |
| H-D1 install in `<development-guest>` | Approved | H1 executed (below) |
| H-D2 Hermes reasoning model | Asked whether flash-class models suffice | GLM 5.3 Flash adopted as default after the bake-off below; DeepSeek V4.1 Flash kept as configured fallback; Gemini 3.8 Flash not adopted |
| H-D3 operator guest | Privileged LXC; orchestrator picks a fixed VMID | VMID **`<hermes-guest>`**, hostname `hermes-ops`, outside every reserved range; creation script for the PVE host prepared (the development LXC has no PVE credential, by design). Because a privileged container's root is close to host root after any escape, guest `<hermes-guest>` runs Hermes with the MCP toolset only (no terminal, code execution, browser or coding-agent CLIs) and holds only the Hermes gateway token |
| H-D4 retire the ChatGPT MCP tunnel | Approved | Executed in H5, after the Hermes parallel run (H4) passes, so the current entry is not removed before its replacement works |

**H1 (executed 2026-10-09, `<development-guest>`, user `dev`).** Installer from tag `v0.21.6` run with
`--commit 818c13be1dc4fd28987e1e881a9408224afd4535 --non-interactive`; `hermes --version`
reports v0.21.6 and the checkout is at that commit. `hermes doctor`: no blocking issue (only
optional tools without dependencies, and npm advisories in optional browser/web workspaces).
Curator background maintenance paused. Configuration: custom provider `cch` (the
OpenAI-compatible endpoint already approved for OpenCode); the key is read through
`key_cmd` from the existing private key file, so no second copy of the credential exists.
No Controller, MCP gateway or infrastructure credential is on the host. Observed: Hermes
detects and uses `dev`'s GitHub CLI login automatically, like every other agent in this
LXC. The passive update check (GitHub API, at most once a day) cannot be switched off by a
documented key; updates are never applied without `hermes update`.

Delegation check (Hermes on GLM 5.3 Flash, bundled skills, read-only, scratch copy):
`claude-code` skill ran `claude -p ... --model claude-sonnet-5-5 --allowedTools Read`
and reported the correct answer (6 test files) in 38 s; `opencode` skill ran
`opencode run --model cch/glm-5.3-flash ...` and reported the correct 9 `cmd/` entries in
39 s. No file in the scratch copy changed. The `codex` skill was not exercised, to keep the
codex accounts' quota for reviews. H1 acceptance is met except that Codex cell.

**H-D2 bake-off (same three read-only prompts per model, scratch copy of `da96d8d`).**

| Prompt | GLM 5.3 Flash | DeepSeek V4.1 Flash |
| --- | --- | --- |
| s1 quote a review receipt and a lane directive without inference | correct, exact quotes, 21 s | not run: endpoint answered HTTP 503 "weekly usage limit", reset 2026-10-09 11:39 UTC (the same plan limit that stopped Muse) |
| s2 count `cmd/` entries, list MCP tool names, count MCP tests, with commands | correct (9, 10 tools, 6 tests), 25 s | stopped |
| s3 production listen address and `/v1` authentication, separating source from deployment | correct and found the documented `0.0.0.0:18080` (section 9); hit the 20-iteration cap, then summarized | stopped |

Assessment: Hermes here routes, delegates, asks for approval and summarizes; the heavy
reasoning stays with the delegated coding agents, the reviewer and the planner, and safety
rests on deterministic controls (allowlist, approval, no credentials), so a flash-class
model is sufficient. What matters is tool-calling reliability and faithful reporting, which
GLM 5.3 Flash showed. DeepSeek shares the exhausted weekly plan on this endpoint and is
retested after the reset. Gemini 3.8 Flash is reachable here only through Antigravity's
OAuth; Hermes would need a new Google API or Vertex credential, with no shown benefit.

## 9. New finding: SEC-CTRL-AUTH (raised by this assessment)

Historical records state the production Controller `codex-controller-v3` listened on
`0.0.0.0:18080` (`docs/migration/p22-p25-runtime-2026-09-22.md:14`,
`docs/migration/p27-dual-interface-2026-09-22.md:31`), and `docs/operations.md` shows
cross-host calls to port 18080. Together with section 3 (no request authentication on
ordinary `/v1` routes), any host that can reach that port, including every agent in the
development LXC, could create, dispatch, complete, cancel or retry tasks without a token.
This is historical evidence (2026-09-22), not a fresh probe.

Plan: (1) the runtime operator reads the live listen address and firewall rules (read
only); (2) if the port is reachable beyond the Controller host, bind it to loopback or a
private interface reachable only by the BFF/gateway hosts, or add Controller request
authentication with named service principals; (3) H4 does not start until the operator
guest `<hermes-guest>` is proven unable to reach the Controller port. This item is independent of
Hermes and is recorded as blocker B17 on the board.
