# P27 Codex host routing capability evidence

Date: 2026-09-23
Codex CLI: `0.156.1`

The real Codex-to-bridge smoke tests below used the installed `<diagnostic-worker>` CLI
`0.155.0`; the quota/App Server schema probe above used `0.156.1`.

This document records sanitized evidence for the fixed role-routing implementation. It intentionally excludes account identifiers, reset-credit identifiers, access tokens, prompts, and provider credential values.

## Account quota signal

- Generated the installed CLI app-server JSON schema with `codex app-server generate-json-schema --experimental`.
- The schema exposes RPC `account/rateLimits/read` and `GetAccountRateLimitsResponse.ordinaryUsageAllowed` as nullable boolean. Its schema description says `null` means unavailable and must not be interpreted as recovery.
- `RateLimitReachedType` includes `rate_limit_reached`, `workspace_owner_credits_depleted`, `workspace_member_credits_depleted`, `workspace_owner_usage_limit_reached`, and `workspace_member_usage_limit_reached`.
- `ThreadResumeParams` accepts `threadId`, `modelProvider`, and `model`; `ThreadSettingsUpdateParams` supports `model` and `effort` but has no provider field. Therefore provider changes cannot rely on `thread/settings/update`.
- A live read through a separately launched local app-server succeeded after granting the CLI permission to initialize its local SQLite runtime. Sanitized result: `ordinaryUsageAllowed=true`, no reached type; quota is not exhausted at this observation. This observation is not a trigger for fallback and must not be treated as a future-state guarantee.
- Transient API request errors and usage percentages/reset timestamps are not substitutes for the account-level `ordinaryUsageAllowed` signal. A null or failed read preserves the current mode.

## Provider and continuation probes

All CC Hub probes below ran remotely on the Linux `<pve-ssh-alias>` host with the
required coding-agent User-Agent format:
`codex_cli_rs/0.156.1 (Linux 7.0.14-14-pve; x86_64) bash/5.2`. Credentials
were read from the existing protected secret source; they were not
printed or persisted in fixtures.

- `/v1/models` returned HTTP 200 and advertised `glm-5.3-flash`,
  `deepseek/deepseek-v4.1-flash`, and `muse-spark-1.3-contributor`.
- Direct `/v1/responses` returned HTTP 503 `no_available_providers` for both
  GLM-5.3 Flash and DeepSeek V4.1 Flash. The earlier isolated Muse Responses
  text probe returned 200, but did not prove tool use or continuation; neither
  response behavior is relied on by the selected GLM Chat-backed route.
- `/v1/chat/completions` returned HTTP 200 for GLM text/tool use and DeepSeek
  tool use. Both returned ordinary `tool_calls` structures. GLM streaming
  delivered a fragmented tool call followed by `[DONE]`.
- A live GLM Chat probe with `reasoning_effort="max"` returned HTTP 200 and
  valid assistant text. This confirms the upstream accepts the configured
  worker reasoning level; it does not prove Codex completion through the
  bridge.
- For both GLM and DeepSeek, a second Chat Completions request containing the
  matching tool result and original call ID returned the expected value. This
  verifies upstream tool-call continuation, not Codex execution through the
  bridge.
- A loopback-only Linux bridge binary configured with the explicit coding-agent
  User-Agent passed `/healthz`, Responses streaming text, one function call,
  and a follow-up request with the matching `function_call_output`. Observed
  stream events from that build were `response.created`,
  `response.output_item.added`, one or more `response.output_text.delta`,
  `response.output_item.done`, and `response.completed`. The final
  continuation contained `TEST_VALUE_42`.
- The bridge live probe was a direct HTTP protocol smoke test. It did **not**
  use Codex to execute the requested tool, did not test 3+ sequential or
  parallel calls, and did not exercise the real Codex client’s same-thread
  OpenAI↔GLM switch.
- That remote binary predates the latest local SSE lifecycle/error-hardening
  changes. Full lifecycle ordering has passed a local fixture test but still
  needs a fresh remote bridge smoke test on the latest binary.

The Codex CLI task/thread was not modified. A disposable, per-invocation
Codex smoke task reached the local Responses bridge and exposed the actual
request shapes sent by the client. The request included Responses namespace
dynamic tools, root `reasoning` with an effort value, `store`, and `include`.
The namespace tools were not inferred from documentation; they were captured
from the live request. The bridge source accepts the root `prompt_cache_key`
and `client_metadata` fields as ignored, non-forwarded metadata, with focused
passing tests.

With the ephemeral `cch_bridge` provider explicitly configured with
`supports_websockets=false`, GLM `max`, `web_search="disabled"`, and empty
MCP configuration, the latest Linux runs passed both of these checks with
zero retries:

- text prompt returned exactly `BRIDGE_OK` and emitted `turn.completed`;
- one `command_execution` for `pwd` exited 0, returned `/root`, and emitted
  `turn.completed`.

When `supports_websockets=false` was omitted, an earlier run showed one retry
on a client-cancelled follow-up. The explicit HTTP/SSE setting is therefore
part of the current route evidence. The `[DONE]` immediate-completion fix and
its regression test are included. A heartbeat implementation emits
`response.in_progress` every 500 ms while the Chat stream is idle; an
integration test verifies it reaches the client while upstream remains open.

Historical status, superseded by the 2026-09-24 Linux bridge E2E checkpoint
below: a real three-command turn executed `pwd`, read `/etc/hostname`, and read
`/etc/os-release` as three separate `command_execution` items, each exit 0,
and returned the correct OS summary. However Codex emitted six reconnect
warnings during that turn. The three commands appeared exactly once each in
the captured event stream, but this is not sufficient to claim general
no-duplicate-side-effect safety or a clean uninterrupted multi-tool turn.
The bridge logs show client-cancelled streams; no provider credentials,
prompts, tool arguments, or tool output are logged. The 500 ms progress
heartbeat did not eliminate the reconnects. Multi-tool protocol reliability
remains a blocker to acceptance.

The smoke invocation set `web_search="disabled"` only through its ephemeral
CLI override. CC Hub Chat Completions cannot execute hosted Responses tools,
so this avoids sending an unsupported `web_search` tool during the protocol
probe. No saved Codex configuration was changed.

## Gate — authoritative status as of 2026-09-24

| Gate | Status | Boundary / evidence |
| --- | --- | --- |
| Quota schema and local live read | **Verified for local CLI 0.156.1** | `<diagnostic-worker>` CLI 0.155.0 does not expose `account/rateLimits/read`; remote quota transport remains pending on a supported CLI. |
| Provider-selection schema contract | **Verified** | `thread/resume` accepts `modelProvider` and `model`; this does not prove runtime switching or history continuity. |
| Remote GLM and DeepSeek Chat tool-call/result continuation | **Verified** | Upstream Chat Completions continuation only. |
| Bridge Responses text/SSE lifecycle and function-call continuation | **Verified** | Linux E2E ended in `response.completed`; direct bridge and Codex text/function probes passed. |
| Actual Codex terminal call | **Verified** | `pwd` returned `/root`, exit 0, and `turn.completed`. |
| Three sequential Codex calls | **Verified for this E2E** | Three calls ran once each in one turn; all successful turns had zero reconnect/retry warning lines. |
| Two parallel independent Codex calls | **Verified for this E2E** | Both completed in one turn with distinct call IDs. |
| File creation and reread | **Verified for this E2E** | `marker.txt` round-tripped exact contents. |
| Disposable coding task and independent test rerun | **Verified for this E2E** | The one-line parity fix passed an independent `python3 -m unittest -v` rerun and `git diff --check`. |
| Same-thread cross-provider routing | **Not supported by the accepted policy** | Keep threads pinned. The observed Spark → OpenAI resume failed on provider-specific reasoning history; this is not a remaining success gate. |
| Effective subagent provider/model/effort metadata | **Pending** | Runtime route metadata is not yet authoritative. |
| Authoritative quota App Server live transport | **Partially verified** | Local CLI 0.156.1 and `<diagnostic-worker>` CLI 0.155.0 root `pct exec` context both returned a sanitized live quota result; the actual service user's `CODEX_HOME`/runtime remains unverified. |
| Coordinator deployment/transition recovery | **Pending** | Not deployed or enabled. |
| Production P25 isolation/failure matrices | **Pending** | Full production E2E remains open. |
| Automatic fallback enablement | **Disabled** | Remains disabled until the pending gates above pass. |

### Remote same-thread probe attempt — 2026-09-24

On `<diagnostic-worker>`, Codex CLI `0.155.0` had the App Server create a disposable thread
with the requested `openai` / `gpt-6-luna` route. Its first harmless turn
completed with status `failed`; a second minimal diagnostic classified the
structured turn error as authentication-related. The raw error text was not
emitted or persisted. No GLM resume was attempted, so this is **not** evidence
of a provider-switch or continuity result. The probe process was stopped after the
failure; two disposable test threads remain in `<diagnostic-worker>`'s root Codex history.
No credential was copied from the Windows host, and no remote config or
service was changed. Automatic fallback remains disabled. The authentication-
related error classification must be investigated before the same-thread
acceptance probe can continue.

### Read-only access and login-state follow-up — 2026-09-24

The configured direct SSH alias for `<diagnostic-worker>` resolves to hostname `<diagnostic-worker>`,
which did not resolve from the Windows host during this follow-up. The
configured `<pve-ssh-alias>` alias resolved to the host's tailnet address (shown as documentation value `192.0.2.10`) and
worked; Proxmox reported VMID `<diagnostic-worker>` running. Read-only `pct exec` checks inside
the container confirmed `/usr/local/bin/codex` is CLI `0.155.0`.

The current `codex login status` invocation reported an unauthenticated state
and exited with status 1. The configured credential file was absent, and the
`OPENAI_API_KEY`, `CODEX_API_KEY`, `CODEX_ACCESS_TOKEN`,
`OPENAI_IDENTITY_TOKEN_FILE`, and `CODEX_HOME` environment variable names
were absent from that `pct exec` environment. No auth/config file contents were
read. A bounded check of `/root` and immediate `/home/*` directories found
only the root Codex home and no auth file. The earlier note that the remote
login-status command “succeeds” is not proof of an authenticated state and
cannot be reconciled with this current result without its original sanitized
output. Absent remote auth is a plausible explanation for the first-turn
error, not yet a proven root cause.
At that checkpoint, no login, model request, thread resume, credential
transfer, or remote configuration change had been performed. The login gate
was subsequently cleared as recorded below. Automatic fallback remains
disabled.

### Remote login recovery and same-thread history check — 2026-09-24

The user completed Codex device authorization directly. A sanitized
`codex login status` check inside `<diagnostic-worker>` now exits 0 and reports only
`authenticated`; no account details or credential contents were emitted.
The installed CLI's App Server schema confirms `thread/resume` accepts
`modelProvider` and `model` fields.

A harmless, read-only `gpt-6-luna` turn completed with the exact marker
`P27_AUTH_OK` and no tool calls. Resuming that same disposable thread through
`codex exec resume` returned the same marker when asked to recall it, proving
that authentication and same-thread history continuation work on this host.
The first resume attempt was rejected because the process was outside a
trusted Git directory; retrying with the explicit `--skip-git-repo-check`
option succeeded. No existing user thread was touched.

The same-thread provider test then used process-scoped Codex overrides for
`cch` / `muse-spark-1.3-contributor` / Responses / `xhigh`. With the full
Codex tool inventory, CC Hub returned HTTP 503: `Recursive JSON schemas are
not currently supported`. With optional tool families disabled, the same
thread successfully produced `P27_SPARK_OK` and recalled `P27_AUTH_OK`. A
separate reduced-surface probe kept the terminal/exec tool available; Spark
executed `printf TOOL_SCHEMA_OK`, Codex returned its exact output, and the
turn completed. These calls establish one-way OpenAI → Spark text and terminal
use only under a reduced tool inventory; they do not pass the round-trip gate.

Switching that same thread back to OpenAI/Luna failed with HTTP 400 because
the request history contained a Spark-generated reasoning item ID in the
provider-specific `rs_<id>:rs_<id>` form, which OpenAI rejected as an invalid
item ID. No tool ran on the failed return attempt. A future recovery switch
cannot be called safe until this provider-specific history state is handled
without losing required conversation continuity. The exact offending ID and
CC Hub session ID are intentionally not persisted.

The CC Hub key came from the root-only PVE source (mode 0600) and was streamed
over stdin into each one-shot LXC process. It was not placed in argv, config,
files, fixtures, or logs. No persistent LXC configuration or service was
changed. Automatic fallback remains disabled.

An independent source audit also found that the current `internal/agentd`
client receives App Server event parameters but `service.go` persists only
the event method name. Worker route fields are requested configuration, not a
provider/model/effort acceptance receipt. Effective subagent route metadata
therefore remains unverified.

Local verification after this checkpoint: `go test
./internal/responsesbridge ./internal/codexrouting -count=1` passed. The
default Windows Go build-cache path returned access denied, so the same test
command was rerun successfully with a unique temporary `GOCACHE`; no repository
cache or production configuration was changed.

A broader read-only regression pass also succeeded:
`go test -timeout 90s ./... -count=1` and `go vet ./...` both exited 0 using
separate unique temporary Go build caches. `git diff --check` passed before
this documentation-only update. These are local code gates only; they do not
clear Task 1's live provider-switch gate or authorize coordinator deployment.

An independent source audit confirmed that the current `internal/agentd`
client receives App Server event parameters but `service.go` persists only the
event method name. The current worker route fields are requested configuration,
not a provider/model/effort acceptance receipt. Therefore the existing agentd
event path cannot prove effective subagent routing; that matrix item remains
pending until an actual runtime source exposes correlated effective metadata.

Local Codex config was backed up to
`%USERPROFILE%\.codex\config.toml.pre-p27-routing-20260924.bak`; only
`agents.default_subagent_reasoning_effort` changed from `medium` to `high`.
The main route remains `gpt-6-luna` / `high` on the existing `openai`
provider, and `default_subagent_model` remains `gpt-6-luna`. The backup hash
matched the source before editing, and `codex --strict-config doctor --json`
exited 0 afterward. This affects newly created subagents only; no process was
restarted. Effective runtime metadata and fallback provider selection remain
pending, so this config edit does not enable automatic fallback.

## Implementation checkpoint

The repository now contains a fixed route resolver and immutable per-attempt
route snapshots:

| State | Main/orchestrator | Subagent and worker |
| --- | --- | --- |
| normal | OpenAI Responses, GPT-6 Luna, `high` | OpenAI Responses, GPT-6 Luna, `high` |
| authoritative quota exhausted | CC Hub Responses, Spark, `xhigh` | CC Hub Chat Completions, GLM-5.3 Flash, `max` |

Ordinary provider HTTP errors, usage percentages, reset timestamps, and
unavailable quota reads do not change the routing state. New attempts resolve
the policy once and persist a route generation; later mode changes do not alter
that attempt. Broker and K3s worker executor both reject non-worker routes
before capacity allocation / Kubernetes API calls. K3s Jobs receive the
persisted route, use Kubernetes `SecretKeyRef` for credentials, and include a
route fingerprint for idempotency checks without placing the referenced Secret
name in labels.

A loopback-only `responses-bridge` service is implemented for the GLM path.
It converts supported Responses requests to Chat Completions, preserves tool
call IDs and tool-result association, emits the full P27 text stream lifecycle,
rejects malformed streamed and non-streamed tool calls, rejects unknown
request fields rather than silently dropping them, and classifies client
cancellation separately. It accepts the observed namespace dynamic-tool shape
through deterministic reversible aliases, and treats `store` and `include` as
stateless request metadata. It does not schedule work, persist conversations,
or retry provider requests. Its initial hardening commit is `cc439ec` (`fix:
harden Responses bridge tool streams`); current P27 bridge updates are part of
the routing commit.

Final local verification after the coordinator restart-ordering fix, worker
role guards, and bridge hardening passed:
`go test -timeout 60s ./... -count=1`, `go vet ./...`, `git diff --check`,
`npm run test -- --run` (3 files / 10 tests), and `npm run build`. No local or
remote Codex configuration, Controller deployment, installed bridge service,
or live provider route has been changed.

The quota-state classifier, App Server quota RPC client, isolated
stdio-process transport, authenticated HTTP state sink, coordinator, and
durable mode/generation file store are implemented. A mocked integration test
drives authoritative quota observations through the Controller endpoint,
attempt snapshot, and dispatch boundary; ordinary upstream 503 leaves state
unchanged. The App Server stdio transport has not been live-tested against the
installed Codex CLI on the target host, and the quota coordinator has not been
deployed or enabled. The PVE host used for remote CC Hub probes has no Codex
binary; an alternate SSH alias was unavailable due to public-key rejection.
Automatic fallback remains disabled.

Review found and corrected a coordinator restart ordering defect: startup now
reads the current authoritative quota before publishing a persisted route
mode. A persisted generation is republished idempotently only after a fresh
matching observation; if the mode changed, the next generation is persisted
and published, while an unknown/read-error observation leaves the Controller
untouched. Regression tests first reproduced the prior restart republish gap,
then passed after the fix.

Historical status, superseded by the 2026-09-24 Linux bridge E2E checkpoint
below: the latest Linux bridge runs passed exact text `BRIDGE_OK` and one real Codex
`command_execution` for `pwd`, which returned `/root` with exit 0 and
`turn.completed`, each with zero retries when the ephemeral provider set
`supports_websockets=false`. A three-command turn also completed successfully
with all three commands executed once and the correct final summary, but it
emitted six reconnect warnings. The 500 ms `response.in_progress` heartbeat
did not remove this behavior. Therefore three-call semantics are characterized
but clean multi-tool streaming and no-duplicate-side-effect acceptance remain
unproven. Parallel calls, file-edit/coding-agent workflow, and OpenAI↔GLM
client routing regression are pending. The deployed/test provider configuration
must explicitly disable WebSockets because the bridge only implements HTTP/SSE.
The real Codex request has now
characterized namespace dynamic tools, root reasoning effort, `store`, and
`include`; the source accepts root `prompt_cache_key` and `client_metadata` as
ignored, non-forwarded metadata. The `[DONE]` immediate-completion fix has a
regression test. No three-tool, parallel-tool, coding-agent, or
no-duplicate-side-effect safety claim is made. Reasoning content is not
exposed or persisted.
Production P25 isolation and provider-failure matrices also remain pending.

## Runtime warnings / access

The first app-server launch from the restricted shell could not initialize SQLite under the user Codex directory. The read-only quota probe succeeded only after explicitly granting the CLI access required for its runtime initialization. CLI startup also emitted a warning that it could not clean stale arg0 temporary aliases. The test process disabled the unavailable `webcodex` MCP endpoint; this did not change the user's saved configuration. No credentials or active-thread state were changed.

## Additional implementation checkpoint — 2026-09-24

- When Controller routing state is absent, a new attempt now uses the validated
  configured normal Luna/High route at initial generation 1. If that normal
  route is not configured, attempt creation still fails closed. No quota mode
  is inferred or written by this default.
- Dispatch validates a persisted route against the immutable role/model/wire/
  effort policy, not against mutable current endpoint or Secret references. A
  configuration rotation therefore does not rewrite or strand an already
  frozen attempt route.
- The production Broker rejects a missing frozen route before capacity claim.
  The Controller constructs a route-required K3s runtime, which rejects a nil
  route before any Kubernetes API request. The legacy K3s runtime constructor
  remains available to existing isolated compatibility tests; production does
  not use it.
- The quota parser now accepts both the generated schema's backward-compatible
  `rateLimits` object and `rateLimitsByLimitId`, captures primary/secondary
  percentages and reset instants for diagnostics, and discards account/limit
  identifiers. Classification still relies only on explicit
  `ordinaryUsageAllowed` and recognized `rateLimitReachedType`; 100% usage or a
  reset timestamp alone cannot change mode.
- Added isolated App Server JSONL transport tests for initialization ordering,
  malformed/missing responses, cancellation, and child cleanup. Live app-server
  transport, same-thread provider switching, effective subagent route metadata,
  and local/remote config application remain unverified and disabled.
- Added regression coverage that dispatch preserves an attempt's frozen route
  after endpoint/Secret configuration changes, and that missing initial route
  state selects only the configured normal route.

## Parallel implementation checkpoint — 2026-09-24

- Independent bridge review found a second observed namespace-tool encoding:
  nested functions may use the standard `function: { ... }` wrapper. The bridge
  now extracts its name, description, parameters, and `strict` metadata before
  applying the same deterministic reversible alias and restoring the original
  namespace and call ID. A wrapper-form round-trip regression test passes.
- Independent quota-routing review confirmed fail-closed classification,
  support for both quota response schema forms, App Server lifecycle cleanup,
  and secret-safe errors. It added a regression asserting App Server JSON-RPC
  error text cannot expose account/limit identifiers. Store review found no
  additional migration or snapshot fix necessary.
- A prior broad review report claiming route files were deleted and Broker
  guards missing was checked against this exact worktree and retracted by that
  reviewer; the claims were false. The Broker explicitly rejects missing or
  non-worker routes before capacity allocation, and production K3s rejects a
  missing/non-worker route before Kubernetes API calls.
- Integrated verification on Windows: `go test -timeout 90s ./... -count=1`
  passed; `go vet ./...` passed; `git diff --check` and
  `git diff --cached --check` passed. UI verification passed:
  `npm run test -- --run` (3 files / 10 tests) and `npm run build`.
- The following earlier E2E summary is historical and superseded by the
  2026-09-24 Linux bridge E2E checkpoint below. These are source/unit/build
  gates only. No saved local or remote Codex
  configuration was changed; no Controller, bridge service, coordinator, or
  worker image was deployed. Live App Server quota transport, dynamic
  same-thread OpenAI↔GLM routing, effective subagent provider/effort, clean
  three-call Codex streaming, file-edit coding-agent flow, and production P25
  isolation/failure E2E remain open. Automatic fallback remains disabled.

## Linux bridge E2E checkpoint — 2026-09-24

A fresh Linux run of the just-built bridge exposed a real SSE failure: the
upstream stream was cancelled immediately after the HTTP response headers,
although the client remained connected. Root cause was `HTTPUpstream.Do`
deferring its timeout-context cancellation even though it returns the response
body for the caller to read later. A focused transport test first failed with
`context canceled`; the fix now keeps the timeout alive until response-body
`Close`, while still cancelling on transport errors and non-2xx responses.

After rebuilding from this worktree and running on `<diagnostic-worker>` behind loopback
`127.0.0.1:17861`, direct Linux probes returned HTTP 200 for non-stream text
(`BRIDGE_OK`) and SSE text (`STREAM_FIXED_OK`). The SSE emitted a stable
response/message ID lifecycle and ended in `response.completed`. The bridge
received the CC Hub key over the PVE-to-LXC stdin pipe; the key was not in
arguments, files, Codex config, fixtures, or logs. The bridge process had a
bounded timeout and bound only to loopback.

Using Codex CLI `0.155.0`, an ephemeral `cch_bridge` Responses provider,
GLM-5.3 Flash `max`, and `supports_websockets=false`:

- A real `pwd` terminal call returned `/root` and completed normally.
- Three sequential terminal calls (`pwd`, listing the returned `/root`, then
  reading `/etc/hostname`) each ran once and completed in one turn.
- Two independent terminal calls (`pwd` and `hostname`) both completed in one
  turn with distinct call IDs.
- Codex created and reread `marker.txt` with exact contents
  `P27_FILE_EDIT_OK` in a disposable `/run` workspace.
- In a disposable Git repository, Codex inspected an intentionally failing
  Python implementation, changed only `main.py`, and the resulting
  `python3 -m unittest -v` passed both tests. Independent inspection confirmed
  the one-line parity fix and `git diff --check` passed.

All those successful Codex turns completed without reconnect/retry warning
lines; bridge logs reported successful upstream streams, with no prompts or
tool contents. A later read-only Codex verification request exceeded its
90-second client timeout after the bounded 300-second bridge test process had
expired; this did not alter the disposable repo or invalidate the independently
rerun passing tests. Temporary test files and binaries were placed under
LXC/PVE `/run` (tmpfs); no prior test servers were stopped or removed.

As measured on 2026-09-24, the remote quota RPC appeared unsupported: the
`<diagnostic-worker>` CLI `0.155.0` schema probe did not find `account/rateLimits/read`, and
the attempted RPC returned JSON-RPC `-32600`. A fresh re-probe on 2026-09-27
corrected that conclusion: the same `/usr/local/bin/codex` symlink still
resolves to CLI `0.155.0`, the regenerated experimental schema contains the
RPC, and a correctly initialized App Server call succeeded. The sanitized
result in the root `pct exec` context was `ordinaryUsageAllowed=true`.
The previous `-32600` cause has not been established; it must not be described
as a version limitation. This does not yet prove that the production worker's
service account or `CODEX_HOME` uses the same auth/config context, nor does it
prove that a model turn works. The Windows `codex-worker` SSH alias still has
an authentication failure; `<diagnostic-worker>` was reached through the verified PVE host.
The `codex-agentd.service` queried inside `<diagnostic-worker>` is currently inactive, so
this success is only a disposable root `pct exec` App Server read, not proof
for an active worker service. No remote service, config, or credential file
was changed.

The live bridge text stream, actual Codex tool loop, three sequential calls,
two independent calls, file edit, and bounded disposable coding task now pass
on Linux. Effective subagent route metadata,
dynamic transition/recovery through the deployed coordinator, and production
P25 isolation/failure matrices remain open. No persistent config or production
service was changed, and automatic fallback remains disabled.

## Routing decision and Responses re-probe — 2026-09-27

Same-thread provider round-trip is no longer a success gate: provider-specific
history makes the observed Spark → OpenAI continuation fail, so threads are
pinned to one provider. The remaining local fallback gate is automatic
quota-driven provider selection for a newly created Codex Desktop thread; an
explicit App Server `thread/start` request works, but Desktop has not been
shown to consult the coordinator.

At the user's direction, keep the existing direct OpenAI path and direct
CC Hub Responses path for Spark. Do not add a second Spark proxy. A Spark
thread remains pinned to Spark for its lifetime; do not attempt a same-thread
switch back to OpenAI because the Codex request history currently contains a
Spark reasoning item ID that OpenAI rejects. After authoritative quota
recovery, OpenAI is the normal route for newly created threads. This is a
safe per-thread policy, not proof that local Codex automatically applies
quota state when creating threads; that integration remains an acceptance
gate, and automatic fallback remains disabled.

A fresh minimal, non-streaming PVE probe used the existing root-only CC Hub key
transiently and the documented coding-agent User-Agent. Both
glm-5.3-flash and deepseek/deepseek-v4.1-flash returned HTTP 503
no_available_providers from /v1/responses. The response session identifier
was deliberately not retained. Neither model is a currently usable direct
Responses replacement. The prior Spark probes remain: a reduced tool surface
including terminal/exec completed, while the full Codex tool inventory was
rejected for recursive JSON Schema. No repository files, saved Codex
configuration, or production services were changed by these probes.

The locally installed Codex CLI 0.156.1's generated experimental App Server
schema also defines `ThreadStartParams.modelProvider` and `model`. This confirms
the protocol can request a provider/model when starting a new thread; it does
not prove the desktop thread-creation path consumes current quota state or
automatically selects those values. No automatic fallback is enabled on this
evidence alone.

On 2026-09-27, an isolated local CLI 0.156.1 App Server session created two
`ephemeral=true` threads without starting turns. Their `thread/start` responses
reported `openai / gpt-6-luna` and `osc / muse-spark-1.3-contributor`, matching
the requested provider/model pairs. The temporary App Server process exited
afterward. This verifies explicit App Server new-thread selection only; it
does not verify that Codex Desktop or the quota coordinator automatically
chooses a provider for a user's new thread.

A fresh read-only `account/rateLimits/read` on 2026-09-27 returned
`ordinaryUsageAllowed=true`; the local CLI reports `0.156.1`, and
`codex --strict-config doctor --json` exits successfully. The read is a current
snapshot only and does not change the routing policy; no quota fallback should
be active from this signal.

MCP route-snapshot persistence was repaired in commit `8bbf83c`. Controller-
forwarded MCP `start_attempt` and `retry_task` now use the existing Controller
attempt APIs; Controller remains the only route resolver, while local-only MCP
construction preserves its existing store path. The main agent reran
`go test ./internal/mcp ./cmd/mcp-gateway ./internal/api -count=1` successfully,
and the commit passes `git diff --check`. This closes the MCP gateway route-
snapshot implementation gate, not the separate live Codex route-selection,
quota-transition, or production P25 gates.

The existing `TestQuotaCoordinatorToFrozenAttemptRouteIntegration` exercises
the coordinator against a mocked quota reader and an in-process authenticated
Controller endpoint: fallback generation 1 is frozen into an attempt, a
recovery publishes normal generation 2 without rewriting the old attempt, a
new attempt uses the normal route, and a simulated upstream 503 leaves the
state unchanged. On 2026-09-27, on the Windows development host with Codex CLI
0.156.1, the main agent ran `go test ./... -count=1` and `go vet ./...`; both
passed. These are local simulated integration/code gates, not live desktop
routing or production P25 isolation evidence.

## Local session UI App Server probe — 2026-09-28

The Windows host has Codex CLI `0.156.1`. Its generated experimental App
Server schema exposes `thread/start` fields `modelProvider`, `model`, and
arbitrary `config`, plus `ephemeral`; the result reports the effective
`model`, `modelProvider`, `reasoningEffort`, `approvalPolicy`, and thread
ephemeral flag. `TurnStartParams` has an explicit `effort` field. Approval
request/response schemas include command execution, file change, and
permissions callbacks.

An App Server started with a new, empty temporary `CODEX_HOME` accepted three
no-turn `ephemeral=true` thread starts. Returned metadata matched OpenAI /
`gpt-6-luna` / `high`, `osc` / `muse-spark-1.3-contributor` / `xhigh`, and a
session-scoped `cch_bridge` / `glm-5.3-flash` / `max` provider definition
pointing only at loopback. All three kept `approvalPolicy=on-request`. No model
turn ran and no credential was copied into the temporary home. This proves
session-scoped main-thread provider/model/effort config parsing and pin metadata
in CLI 0.156.1; it does not prove authenticated requests, effective subagent
inheritance, bridge availability, or actual tool execution.

Attempting the same App Server startup under the existing user `CODEX_HOME`
failed before JSON-RPC initialization with a SQLite state-runtime
initialization error. A scoped write permission request did not resolve it.
No thread was created in the user home. The root cause must be understood
before relying on concurrent App Server access to that directory.

Accordingly, the local-session UI implementation may proceed for the verified
normal OpenAI route and test plumbing, but automatic exhausted-mode fallback
must remain disabled until effective subagent provider/model/effort is
verified from runtime metadata. Do not interpret this probe as closing the
P27 quota-driven routing gate. No global Codex config or remote host was
changed.

### Read-only CODEX_HOME SQLite diagnosis — 2026-09-29

Without launching another App Server or reading database contents, a local
metadata check found `CODEX_HOME=C:\Users\<user>\.codex` and these files in
its `sqlite` directory: `codex-dev.db` (778,240 bytes; last written 2026-09-24),
`codex-dev.db-wal` (4,173,592 bytes; last written 2026-09-29 15:26 local), and
`codex-dev.db-shm` (32,768 bytes; last written 2026-09-29 15:44 local). The
current user has `FullControl` on the directory. The process inventory showed
the Codex desktop host and Codex processes running at the time of inspection.
No database bytes, credentials, or process command lines were read.

This rules out a simple absence of the SQLite directory and does not show an
obvious user-ACL denial. Recent WAL/SHM timestamps are consistent with active
Codex database use, but do not prove which process holds a lock or that locking
caused the App Server initialization error. Therefore the root cause remains
unconfirmed; do not retry App Server against this shared CODEX_HOME until the
specific SQLite error and lock/initialization boundary are identified. The
inspection did not modify the directory or any files.

### Bounded session-history display — 2026-09-29

The local session UI now requests recent history from the same App Server
thread through an authenticated loopback endpoint. The implementation uses the
installed CLI 0.156.1 generated schema to allow only user text and assistant
`commentary`/`final_answer` (or phase-unknown) messages. Reasoning items, tool
calls/results, and non-text content are excluded. It reads at most 20 recent
turns, returns at most 200 visible messages / 512 KiB, and reports truncation;
no second transcript store was introduced. Mock/protocol tests and local Go/UI
validation pass. No live history payload was captured or rendered because the
shared CODEX_HOME App Server SQLite initialization issue remains unresolved.

A follow-up no-turn probe in a credential-free temporary CODEX_HOME confirmed
that `thread/start` accepts `threadSource="codex-session-ui"` and returns that
marker together with the requested OpenAI/Luna/high metadata. `thread/list`
must explicitly filter `sourceKinds=["appServer"]`; its default interactive
source filter returned no App Server test threads. The disposable persistent
no-turn thread was not returned by `thread/list` before any turn/history was
written. The UI therefore cannot rely on App Server listing alone for a newly
created, not-yet-turned session; a minimal local thread-ID/route registry is
needed for restart recovery. No prompt or turn was sent and no current-home
history was created.

Correction, 2026-12-25: the source filter above was wrong, because a no-turn
thread is not listed with any filter. With codex-cli 0.180.0, a temporary
CODEX_HOME and loopback providers, a thread started over stdio and given one turn
was recorded with the source `vscode`: `sourceKinds=["appServer"]` did not return
it, and `sourceKinds=["vscode"]` did. Without `modelProviders` only threads of the
default provider were listed. `thread/list` reported `threadSource` as null;
`thread/read` and `thread/resume` returned the marker. Restart recovery now follows
these observations.

The session client now multiplexes App Server events and server-initiated
approval callbacks to the matching `codex-session-ui` thread. Command approval
choices are restricted to the server-advertised one-shot `accept`, `decline`,
or `cancel`; file-change choices use the same one-shot set. Session-wide
acceptance, persistent policy amendments, permission-profile grants, and
unknown approval methods are not supported. Unsupported requests are rejected
with an explicit JSON-RPC error rather than accepted or left pending. Fake
App Server tests cover create/turn/approval/resume/second turn/interrupt and
history-based recovery; no live authenticated turn was attempted.

Route pins remain in process memory only. After a process restart, the client
can reconstruct only recognized provider/model/effort tuples from App Server
threads marked `threadSource="codex-session-ui"`; the quota generation is
unknown and recorded as zero. The installed App Server did not list a
persistent no-turn thread, so a thread created before its first turn cannot
currently be recovered through this history-based path. The user CODEX_HOME
SQLite startup failure remains unresolved and blocks live session acceptance.

## Local session UI Task 6 checkpoint — 2026-09-29

Deterministic local integration coverage now exercises one route lifecycle
through the real quota coordinator, App Server JSONL client, session manager,
HTTP API and SSE handler. It creates a normal OpenAI / `gpt-6-luna` / `high`
thread at generation 1, streams visible assistant text and a command-approval
request, sends an explicit one-shot `accept`, continues the same thread, then
simulates authoritative exhaustion and recovery for newly created Spark
`xhigh` and Luna `high` threads at generations 2 and 3. The original thread
remains pinned and resumes without provider overrides.

The Spark exhaustion step is a mock-only route test using an explicitly
fallback-enabled test handler. The production session service still sets
`FallbackEnabled=false`; a separate regression verifies exhausted-mode session
creation fails closed. No GLM `max` subagent runtime selection is claimed.
Effective subagent provider/model/effort remains the hard P27 routing gate.

App Server EOF and malformed JSON now produce a sanitized `stream_error`,
close the event channel, retain the thread, and leave an in-flight turn
ambiguous rather than marking it complete. The UI-disconnect simulation
continues the same App Server thread without replaying the initial request.
If the bounded session notice queue is already full, the manager drops its
oldest queued event only to reserve a slot for the terminal error; an existing
queue-overflow error uses the same rule so the failure cannot disappear.
Existing tests also cover quota read/publication failures, bridge 401/429/503
classification without retry, bridge stream interruption without
`response.completed`, approval rejection, request bounds and secret redaction.

Verification on this host: `go test ./... -count=1`, `go vet ./...`, all 22 UI
tests, and a separate-directory Vite production build passed. The default
sandbox denied Vite's child process (`spawn EPERM`); rerunning the same tests and
build with the approved elevated execution succeeded. The build output was
written to a new temporary directory, preserving existing `ui/dist`. `go test
-race` remains unavailable because `CGO_ENABLED=0`.

[The local session UI runbook](../runbooks/codex-session-ui.md) records a loopback-only PowerShell launch,
stop and rollback procedure. It is documentation, not evidence of a live
service start. The existing user `CODEX_HOME` still fails App Server startup
during SQLite initialization, so no authenticated local UI session, native
Desktop liveness check, or live provider failure injection was performed.
Remote configuration/deployment and production P25/P26 isolation acceptance
remain open.
