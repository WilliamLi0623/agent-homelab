# Frozen audit disposition, 2026-10-14

This is the bounded WP-2 remainder disposition, not a task or status board.
The old Controller line is frozen/abandoned under D38; the defects below remain
unsupported. Retirement fences entry points; it does not repair their archived
implementations or approve them for reuse.

Inputs: the supplied `TRIAGE-PLAN.md` findings table and WP-2 contract,
`audit-rvA.md`, and `audit-rvB.md`. The triage attributes its source anchors to
`b131a2c7c403e18e747c280b62028a9494f30648`; the audits describe the earlier
`b434817` export. Those historical probes were not rerun as fresh evidence.
The original WP-2 delivery used supplied baseline `7d2c35f`, imported without
history at local `e08f2750d946347b71537c68f5ffa066229565df`. Upstream ancestry and
historical signatures were not verified there. Anchor numbers below are retained
from the triage table, before retirement guards shifted bootstrap source lines;
each entry states the category rather than copying deployment values.

## Finding dispositions

Every row's reason is the frozen/abandoned old Controller line. The explicit
prohibitions apply to extracting archived bodies as well as invoking old binaries.
A02 covers only the frozen clients; B18 covers only the legacy known-defect tests.
Duplicate IDs retain their own entries for traceability.

| ID | Category and triage source anchors | Disposition, reason and reuse prohibition |
| --- | --- | --- |
| A02 | credential-bearing redirects: `internal/capacity/proxmox.go:68`, `internal/capacity/proxmox.go:111`, `internal/capacity/proxmox.go:116`, `internal/muse/client.go:46`, `internal/mcp/controller_client.go:138`, `cmd/task-ui-bff/main.go:187`, `internal/codexrouting/http_sink.go:62`, `internal/sessionruntime/proxmox.go:789`, `internal/sessionruntime/proxmox.go:814`, `internal/publication/github.go:96`. | **retained, not repaired** — old Controller line frozen/abandoned. Credential-bearing legacy clients follow redirects; Session GETs remain distinct from the already guarded mutation path. Reuse of these clients for authenticated or mutation transport is prohibited. The live Responses bridge portion belongs to WP-4. |
| A03 | unauthenticated worker control/results: `cmd/agentd/main.go:412`, `cmd/agentd/main.go:424`, `cmd/agentd/main.go:446`, `internal/executor/k3s/kubernetes_runtime.go:319`. | **retained, not repaired** — old Controller line frozen/abandoned. The old agentd exposes control/results without caller authentication or attempt identity, including the K3s-created listener. Reuse or installation as the D38 forced-command runner is prohibited; the installer refuses unconditionally and the executable now refuses by default under N02 below. |
| A04 | terminal lacks OS isolation: `internal/muse/terminal.go:62`, `internal/muse/terminal.go:83`, `internal/muse/terminal.go:90`, `internal/muse/runner.go:96`. | **retained, not repaired** — old Controller line frozen/abandoned. The Muse terminal's working directory, environment filtering and command blacklist are not OS confinement. Reuse as isolated task execution is prohibited. |
| A05 | validation inherits/logs credentials: `internal/git/commit.go:21`, `internal/git/commit.go:24`, `internal/git/commit.go:64`, `internal/git/commit.go:66`, `internal/git/commit.go:79`, `cmd/agentd/main.go:335`, `cmd/agentd/main.go:355`. | **retained, not repaired** — old Controller line frozen/abandoned. Validation/Git inherit the parent environment; combined output and validation arguments reach returned errors and initial/JSONL worker stderr. Reuse as runner validation or safe diagnostics is prohibited. |
| A08 | sanitation omits process quiescence: `internal/sessionruntime/bootstrap_image_sanitize_command.go:68`, `internal/sessionruntime/bootstrap_image_sanitize_command.go:76`, `internal/sessionruntime/bootstrap_image_sanitize_command.go:86`, `internal/sessionruntime/bootstrap_production_driver.go:84`, `internal/sessionruntime/bootstrap.go:371`. | **retained, not repaired** — old Controller line frozen/abandoned. Absent credential files do not establish process or service quiescence. Reuse of Session sanitation as evidence permitting network release is prohibited. |
| A09 | direct destroy bypasses freeze: `deploy/bootstrap/rebuild.ps1:9`, `deploy/bootstrap/stages/20-destroy.ps1:1`, `deploy/bootstrap/stages/20-destroy.ps1:5`, `deploy/bootstrap/stages/20-destroy.ps1:6`, `deploy/bootstrap/stages/20-destroy.ps1:23`, `deploy/bootstrap/stages/20-destroy.ps1:30`. | **retained, not repaired** — old Controller line frozen/abandoned. The original destroy order and stale-readiness logic remain archived; existing unconditional bootstrap guards fence invocation. Reuse of the body, allowlist or old readiness flags for destruction is prohibited. |
| A13 | old agentd installer targets protected guests: `deploy/worker/Prepare-AgentRuntime.ps1:6`, `deploy/worker/Prepare-AgentRuntime.ps1:22`, `deploy/worker/Prepare-AgentRuntime.ps1:30`, `deploy/worker/Prepare-AgentRuntime.ps1:37`. | **retained, not repaired** — old Controller line frozen/abandoned. The installer still contains its original unconstrained target selection, agentd build, copy and SSH body, now inside a comment after the unconditional refusal. Reuse as an installer, including for protected guests, workers, templates or Sessions, is prohibited. |
| A14 | predictable secret staging: `deploy/bootstrap/stages/60-configure-runner.ps1:21`, `deploy/bootstrap/stages/60-configure-runner.ps1:26`, `deploy/bootstrap/stages/60-configure-runner.ps1:29`, `deploy/bootstrap/stages/70-connect-webcodex.ps1:43`, `deploy/bootstrap/stages/70-connect-webcodex.ps1:45`, `deploy/bootstrap/stages/70-connect-webcodex.ps1:68`. | **retained, not repaired** — old Controller line frozen/abandoned. Predictable secret staging and incomplete cleanup remain in the commented bootstrap bodies. Existing guards precede authentication reads and staging. Reuse of these bodies as a secret installer is prohibited. |
| A15 | sole-client-key claim unsupported: `internal/sessionruntime/bootstrap_guest_identity_command.go:101`, `internal/sessionruntime/bootstrap_guest_identity_observe.go:66`, `docs/migration/p28-session-bootstrap-2026-10-01.md:265`. | **retained, not repaired** — old Controller line frozen/abandoned. The observer proves expected-key occurrence only; preserved unrelated keys prevent any sole-client-key or exclusive-access inference. Reuse of this evidence as an exclusive-key guarantee is prohibited. The separate historical wording correction belongs to WP-3. |
| B01 | broadened worker range: `internal/capacity/proxmox.go:59`, `internal/capacity/proxmox.go:88`, `internal/capacity/proxmox.go:386`. | **retained, not repaired** — old Controller line frozen/abandoned. The old configurable capacity range can include protected IDs. Reuse of this runtime or its configuration validation in active ops is prohibited. |
| B02 | redirect repeats mutation: `internal/capacity/proxmox.go:68`, `internal/capacity/proxmox.go:99`, `internal/capacity/proxmox.go:116`. | **retained, not repaired** — old Controller line frozen/abandoned. Duplicate of A02's frozen mutation case: a redirect can submit a second mutation within one call. Reuse as a single-submission transport is prohibited; active ops checks do not repair this adapter. |
| B03 | incomplete platform evidence: `internal/capacity/proxmox.go:220`, `internal/capacity/proxmox.go:280`, `internal/capacity/proxmox.go:352`. | **retained, not repaired** — old Controller line frozen/abandoned. All three subcases remain: missing clone exitstatus accepted, missing inventory treated as availability, and a write response closed without validating a receipt or completion. Reuse for allocation or settlement is prohibited. |
| B04 | release checkpoints follow side effect: `internal/capacity/release_lifecycle.go:81`, `internal/capacity/release_lifecycle.go:89`, `internal/orchestrator/capacity_adapter.go:229`, `internal/orchestrator/capacity_adapter.go:245`, `internal/orchestrator/capacity_adapter.go:255`. | **retained, not repaired** — old Controller line frozen/abandoned. Release checkpoints follow side effects; failed/cancelled bookkeeping and concurrent issuers leave replay windows. Reuse as a replacement lifecycle or journal is prohibited. |
| B05 | executor loses uncertainty: `internal/executor/k3s/executor.go:104`, `internal/executor/k3s/executor.go:110`, `internal/executor/k3s/executor.go:112`, `internal/executor/k3s/executor.go:122`, `internal/executor/k3s/executor.go:223`, `internal/executor/k3s/executor.go:237`, `internal/orchestrator/broker.go:75`, `internal/orchestrator/broker.go:79`. | **retained, not repaired** — old Controller line frozen/abandoned. Post-create bookkeeping can lose UNKNOWN, broker cleanup can follow uncertain errors, and generic Job observation cannot settle an individual message/cancel identity. Reuse of the executor/broker state machine is prohibited. |
| B06 | result objects die with worker: `internal/executor/k3s/kubernetes_runtime.go:274`, `internal/orchestrator/result_consumer.go:180`, `internal/orchestrator/result_consumer.go:195`, `internal/orchestrator/result_consumer.go:207`. | **retained, not repaired** — old Controller line frozen/abandoned. A result SHA is not possession of durable Git objects; the ephemeral workspace can be removed after recording only metadata. Reuse of this completion/cleanup chain is prohibited; replacement collection needs independent durability evidence. |
| B07 | cancelled task still dispatches: `internal/api/server.go:407`, `internal/api/server.go:454`, `internal/api/server.go:757`, `internal/store/tasks.go:94`, `internal/mcp/server.go:320`. | **retained, not repaired** — old Controller line frozen/abandoned. Cancellation changes a task label without fencing dispatch or proving worker termination. Reuse or reopening of Controller intake, dispatch and cancellation is prohibited. |
| B08 | reconciliation creates PR/ignores SHA: `internal/publication/publication.go:73`, `internal/publication/publication.go:80`, `internal/publication/publication.go:83`, `internal/publication/publication.go:95`, `internal/publication/publication.go:98`. | **retained, not repaired** — old Controller line frozen/abandoned. Reconciliation may create a PR and reports readiness without observing the requested branch SHA. Reuse or wiring this unwired library into active publication is prohibited. |
| B09 | duplicate tool-call identity executes twice: `internal/muse/runner.go:73`, `internal/muse/runner.go:83`, `internal/muse/runner.go:96`, `internal/muse/runner.go:104`. | **retained, not repaired** — old Controller line frozen/abandoned. Duplicate tool-call identities can execute twice, with no durable uncertainty ledger. Reuse of the old Muse action loop is prohibited. |
| B10 | buffered completion missed: `internal/agentd/client.go:124`, `internal/agentd/client.go:125`, `internal/agentd/client.go:131`, `internal/agentd/client.go:146`. | **retained, not repaired** — old Controller line frozen/abandoned. Buffered completion before the RPC reply is not recognized by collection. Reuse as replacement runner transport is prohibited. |
| B11 | cancelled RPC can block/send later: `internal/agentd/client.go:152`, `internal/agentd/client.go:162`, `internal/codexsession/protocol.go:158`, `internal/codexsession/protocol.go:176`, `internal/codexsession/protocol.go:349`, `internal/codexsession/protocol.go:361`. | **retained, not repaired** — old Controller line frozen/abandoned. Blocking reads, writes, mutex admission and queued requests are not bounded by caller cancellation; expired requests may be sent later. Reuse as a bounded transport is prohibited. |
| B12 | descendant-held pipes defeat shutdown: `internal/codexsession/process.go:122`, `internal/codexsession/process.go:145`, `internal/codexsession/process.go:154`, `internal/codexsession/process.go:157`, `internal/muse/terminal.go:62`, `internal/muse/terminal.go:69`. | **retained, not repaired** — old Controller line frozen/abandoned. Descendant-held pipes can defeat process close and terminal timeout. Reuse as a process-tree supervisor or proof of quiescence is prohibited. |
| B13 | stalled observation starves all attempts: `internal/orchestrator/observation_loop.go:43`, `internal/orchestrator/observation_loop.go:76`, `internal/executor/k3s/kubernetes_runtime.go:72`, `internal/orchestrator/result_consumer.go:80`. | **retained, not repaired** — old Controller line frozen/abandoned. A stalled sequential observation can starve every attempt; observation and terminal errors lack durable settlement in this path. Reuse as Hermes scheduling or reconciliation is prohibited. |
| B14 | continuation creates second identity: `internal/mcp/server.go:306`, `internal/mcp/controller_client.go:92`, `internal/mcp/controller_client.go:95`, `internal/api/server.go:783`. | **retained, not repaired** — old Controller line frozen/abandoned. The old MCP/Controller hop creates a second continuation identity rather than preserving the caller's operation. Reuse of this gateway composition or its shared-store ledger is prohibited. |
| B15 | cursor loses newer events: `internal/store/events.go:52`, `internal/store/events.go:100`, `internal/store/events.go:111`, `internal/store/events.go:170`. | **retained, not repaired** — old Controller line frozen/abandoned. Variable-precision timestamp text and random IDs can omit newer events. Reuse of the Controller cursor/schema as an active event stream is prohibited; no migration is introduced. |
| B16 | full branch ref fails clone: `internal/workspace/workspace.go:60`, `internal/workspace/workspace.go:63`, `internal/workspace/workspace_test.go:37`, `internal/workspace/workspace_test.go:44`. | **retained, not repaired** — old Controller line frozen/abandoned. The workspace helper passes a full branch ref to clone; its fake-argv test preserves the bad command. Reuse of the helper or test as replacement checkout acceptance is prohibited. |
| B17 | timing tests do not prove interleaving: `internal/store/session_issuance_test.go:1223`, `internal/store/session_replacement_issuance_test.go:1413`, `internal/executor/k3s/p18_runtime_test.go:39`, `internal/executor/k3s/p18_runtime_test.go:45`. | **retained, not repaired** — old Controller line frozen/abandoned. Sleep-based assertions do not establish lock contention or that the intended mutation was submitted before timeout. Reuse of these obsolete tests as active concurrency acceptance is prohibited. |
| B18 | CI excludes defects/race gates: `internal/api/p18_failure_matrix_test.go:22`, `internal/orchestrator/p18_helpers_test.go:19`. | **retained, not repaired** — old Controller line frozen/abandoned. The opt-in known-defect skips remain unsupported legacy evidence. Reuse of skipped tests or a normal green run as Controller lifecycle acceptance is prohibited. Active CI/race coverage belongs to WP-9 and is unchanged here. |
| C-04 | executable frozen destruction: `deploy/bootstrap/rebuild.ps1:9`, `deploy/bootstrap/rebuild.ps1:31`, `deploy/bootstrap/Common.ps1:9`, `deploy/bootstrap/stages/20-destroy.ps1:5`, `deploy/bootstrap/stages/20-destroy.ps1:23`, `deploy/bootstrap/stages/20-destroy.ps1:30`. | **retained, not repaired** — old Controller line frozen/abandoned. Duplicate of A09: a wrapper marker alone did not protect direct stages or Common initialization. Existing inline guards/comment archives fence these entries. Reuse of their destruction/state-writing bodies is prohibited. |
| C-05 | example YAML is not runtime config: `config.example.yaml:1`, `config.example.yaml:12`, `config.example.yaml:16`, `cmd/controller/config.go:33`, `internal/capacity/proxmox.go:59`. | **retained, not repaired** — old Controller line frozen/abandoned. The root YAML is a legacy example, is not consumed by live ops, and cannot configure D38. Reuse as active runtime configuration, or wiring it into the abandoned Controller, is prohibited; only comments are added. |
| C-06 | Session library bakes topology into code/SQL: `internal/sessionruntime/manager.go:30`, `internal/sessionruntime/proxmox.go:21`, `internal/sessionruntime/proxmox.go:435`, `internal/sessionruntime/bootstrap_network_stage.go:165`, `internal/sessionruntime/bootstrap_guest_address_console.go:245`, `internal/store/migration18.go:31`, `cmd/controller/config.go:284`. | **retained, not repaired** — old Controller line frozen/abandoned. Persistent Session code and SQL embed deployment topology. Reuse as portable provisioning or as disposable-worker lifecycle logic is prohibited; Session SQL, storage and network semantics remain untouched. |

## Entry inventory and source boundary

The retirement literal is identical to the existing bootstrap convention:

```powershell
throw "Legacy V2 bootstrap is retired and frozen and refuses to run."
```

The installer now places this statement before parameter binding/default evaluation,
build, copy, SSH or filesystem initialization. Its prior bytes are retained inside
a standalone block comment. There is no switch, environment variable or marker
bypass; even a former dry-run invocation refuses. The static checker also requires
the installer when it is missing from the Git index or replaced with a symlink.

| Entry group | Disposition |
| --- | --- |
| `deploy/bootstrap/Common.ps1`, `Assert-LegacyRetired.ps1`, `rebuild.ps1`, `Freeze-V2.ps1` | Existing inline refusal and comment-only archive retained, including before Common's logs/snapshot creation and Freeze-V2's state/marker writes. |
| `deploy/bootstrap/stages/`: `00-preflight`, `10-snapshot`, `15-preserve-git`, `18-independence-test`, `18-independence-child`, `19-readiness-gate`, `20-destroy`, `30-create-control`, `40-create-runner`, `50-configure-control`, `60-configure-runner`, `70-connect-webcodex`, `75-restrict-windows-runner`, `80-verify` (all `.ps1`) | All 14 direct stages retain their existing unconditional guards; no state, readiness flag or caller authorizes execution. |
| `deploy/worker/Prepare-AgentRuntime.ps1` | Added unconditional refusal with original body archived; static inventory now totals 19 guarded entries. |
| `deploy/bootstrap/v3/Invoke-V3Migration.ps1` | Exact existing manifest exception: `-ShowPlan` prints archival text; default invocation throws. Neither mode is deployment authority. |

Source/import inventory keeps the old worker under `cmd/agentd` (agentd,
Muse, Git and workspace), the capacity/executor/store/observation stack under
`cmd/controller`, the old gateway under `cmd/mcp-gateway`, and Session libraries
under their retained Session/artifact commands. The publication library has no
non-test shipped importer. These remain build targets, not active install artifacts.
The active ops command uses its separate ops package and journal; the ops, bridge
and scorer command dependency inventory contains none of the retained defect
packages above. Hermes templates name the ops executable, not the old worker or
Session bootstrap. This is source/dependency evidence only: installed artifacts,
service state and external consumers were not inventoried or changed. The original
WP-2 disposition changed no Go code. The N02 follow-up below adds only Go entry-point
guards and their tests; internal packages, existing tests, migrations, board and CI
remain unchanged.

## Legacy Go executable guard (N02)

The N02 finding in `audit-main-REVIEW.md` showed that direct invocation of the
retained Controller and agentd could still reach their old intake/mutation graph.
Both `cmd/controller/main.go` and `cmd/agentd/main.go` now check retirement as the
first action in `main()`. Unless the exact opt-in below is present, they print a
fixed refusal pointing to this record on stderr and exit 1, before parsing flags,
loading runtime configuration, opening SQLite/its lifetime lock, preparing a
workspace, starting a Codex process or opening a listener. Even `-help` refuses
without the opt-in. Missing, empty, boolean, differently cased and whitespace-padded
values do not opt in; no trimming or case folding is applied.

**Owner break-glass for the retained line only:** the exact environment assignment
is `HOMELAB_LEGACY_EXECUTABLE_UNFREEZE=owner-break-glass-retained-line`. This restores
the prior startup path for the selected process, including its unresolved defects.
Use requires the owner's explicit authorization for that retained-line recovery;
it is not a supported setup step or approval to restart the frozen service. Do not
persist it in service units, images, CI or quick starts. Removing the variable
restores refusal on the next invocation; it does not stop a running process. The
PowerShell guards above remain unconditional and have no such opt-in.

This is an accidental-start safeguard in these two source entry points, not an
authorization or isolation boundary. Older binaries, an already-running service,
a binary rebuilt with modified source, or a different caller of the retained
internal helpers can bypass it. No deployment, installed binary inventory or
process quiescence is established, and none of the retained defects is repaired.
The four D38 commands and their internal packages are unchanged.

The compatibility inventory found CI building/testing all Go packages, the inert
worker installer retaining an agentd build command, and frozen K3s job templates
invoking agentd. No Makefile exists. Existing tests call handler/configuration
helpers directly; those remain available for archival tests. Historical build/run
instructions in the legacy guides do not opt in or authorize startup.

The new `TestLegacyExecutableRetirement` tests in both command packages build and
execute the command in a temporary directory with a synthetic, explicit environment.
They check exit 1, the fixed stderr refusal, empty stdout and no store/lock/config
or workspace creation for missing and incorrect opt-ins, including `-help` and
invalid flags. The exact opt-in is exercised only with `-help`, which never starts
the legacy runtime. These tests failed against the unguarded entry points before
the fix. Mutation checks and exact command results are recorded in the delivery
handoff; they are local source evidence, not installed enforcement.

## Verification limits

- The new negative static fixtures failed before the checker extension; the extended
  checker then rejected the original unguarded installer. After retirement,
  `bash scripts/check-legacy-guard.sh` passes for 19 guarded entries and
  `bash scripts/test-check-scripts.sh` passes. These are static source checks.
- **PowerShell behavioral acceptance: PENDING.** PowerShell is not installed here.
  `pwsh -NoProfile -File tests/legacy/Test-Retirement.ps1` has not run and is
  not a pass. The new Linux PowerShell 7.3+ suite copies exact scripts, uses private
  synthetic state, mocks SSH/scp/pct/qm/build and filesystem commands, and checks
  exact refusal plus unchanged filesystem inventory. It covers absent/present
  freeze markers, stale successful readiness, destructive/apply arguments, protected,
  worker, template and Session IDs, direct invocation/dot-sourcing, inherited error
  preferences, and the manifest's inert `-ShowPlan`. Its assertions are intended
  acceptance criteria until executed in a suitable environment.
- Full compatibility checks and their exact results are recorded in the delivery
  handoff. Socket restrictions are environment limitations, not product failures.
  Existing skipped legacy tests remain unproven; no active acceptance derives from
  them. Independent review, live infrastructure, authenticated use, installed
  enforcement and publication verification remain outside this delivery.
