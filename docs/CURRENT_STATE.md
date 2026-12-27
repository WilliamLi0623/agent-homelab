# Current state (canonical)

## Checkpoint: 2026-12-27 (Read-only Codex scan of `main` at `ed1bef5`: verified fixes, PRs #304 to #310)

- **Scan and verification**:
  Ten parallel read-only sessions of the local Codex CLI (`gpt-6.3-astra`, reasoning effort high, read-only sandbox), one per code area, read `main` at `ed1bef5` and ran nothing. They reported 43 candidate findings. The findings were then checked area by area by verifier subagents of the orchestrator other than the scanning sessions, with a run where practical and by reading the code otherwise; the confirmed and uncertain ones were read a second time. Result: 10 confirmed (two P2, eight P3 by the verifiers' severity; eight of them fixed in #305 to #310, two left open), 2 uncertain, and 31 refuted (11), already documented or decided (9), or not on a live path (11). The ten sessions are not the formal review gate.
- **Merged to `main` (tip `b916270`)**:
  #304 `9758cc5` (the 2026-12-26 checkpoint); #305 `50ad2cf` (`internal/store`: task messages list in append order instead of by timestamp text; no migration); #306 `716d71a` (`internal/repositorysource`: a failed scratch setup removes the directory it created instead of leaving it charged against the scratch quota); #307 `f16ce67` (`cmd/codex-publish`: a full commit ID is refused as the default PR base, before any push, and the operator is asked for `--base-branch`); #308 `0a58d4f` (`tools/ops/sync-homelab-repos.sh`, `tools/ops/refresh-worker-image.sh`: an unsafe `--ref` is refused and guest scripts receive values as positional arguments; two repositories that map to one mirror name are refused); #309 `3501d0f` (`internal/muse`: each provider request of the tool loop runs under `Runner.RequestTimeout`, default 15 minutes; a comment in `cmd/agentd/config.go` now says the native route stores the provider key in the attempt-scoped `CODEX_HOME`); #310 `b916270` (`internal/codexsession`: when the request context ends before the approval answer is written, the approval stays pending and the reply is 503; a failed write answers 502 and the approval is dropped, so a second answer is never written; other failures answer 409 as before).
- **Evidence**:
  Hosted CI passed on every merged head (#305 to #310: 18/18 each). Linux full gate (build, vet, hygiene, `go test ./... -count=1`, 50/50 packages) passed on each of the six branch tips and on the six merged together; that merged tree is the tree of `b916270`. On Linux the new test of #306 passes with the fix (3 of 3 runs) and fails with the previous `resource_linux.go`. `tests/ops` (46 tests) passes on Linux for #308. Each behaviour fix had a regression test written first (the #309 comment correction has none), two non-author reads and a separate final check by subagents of the orchestrator.
- **Gates not passed (OPEN)**:
  The formal non-author review on `<impl-guest>` has not run for #289 to #310; it is pending. #304 to #310 were merged on the owner's instruction after hosted CI. Nothing of #305 to #310 is deployed. #308 was tested against stubbed `pct`, `qm`, `ssh` and `git` only, and the installed copies of the two scripts change only when an operator installs them. That the hosting service rejects a commit ID as a PR base (#307) was not tested against it. Hosted CI does not run `tests/ops`.
- **Behaviour changes to know before deploying**:
  `codex-publish` refuses a task whose `base_ref` is a commit ID, in the dry run too, until `--base-branch` is given (#307). The two ops scripts refuse `--ref` names with characters outside letters, digits and `._/-` (stricter than Git) and two repositories that map to one mirror name; `refresh-worker-image.sh` also refuses an `--extra-bundle` whose mirror name is not a plain `NAME.git` (#308). A tool-loop provider request ends after 15 minutes; the limit is per request, not per run (#309). For an approval answer, the Codex page now receives 503 (the request ended before anything was written; the approval stays answerable) or 502 (the write failed) where it received 409; other failures still answer 409 (#310).
- **Confirmed and not fixed (OPEN)**:
  The task, message and event list routes are unpaginated, and the MCP gateway rejects a Controller reply over its size limit (P2); the fix touches `internal/api/server.go` and `internal/mcp/remote_controller.go`, which an unmerged branch of another line edits, and `internal/store/tasks.go`. With several Telegram chats configured, one chat that keeps failing makes `tools/ops/homelab-kanban-bridge.py` resend to the others on every tick (P3); same reason. Uncertain, not confirmed: the task console and the bridge name `homelab-create-retry-card.py`, while the repository file is `tools/ops/hermes-failure-retry-card.py` (the bridge also looks for that name); whether an operator hits a missing file depends on the installed name, which the repository does not record, so it must be checked before either is changed.
- **Known limits left in place**:
  The tool-loop terminal is not OS confinement, and the live tool-loop routes use it although frozen-audit row A04 prohibits its reuse as isolated task execution (written when the Controller line was frozen; D40 revived that line, so the row needs a new disposition by the owner). The per-attempt Pod is the actual boundary; by reading the code (not run), model commands share agentd's UID and may be able to read its provider key. `send_message` has no idempotency key, by documented contract. Scratch directories leaked by binaries older than #306 look like crash remnants and need an operator. No recorded check shows that a worker Pod reached through the API server's Pod proxy receives no `Authorization` header; the code relies on the API server removing it. The cause of the single `TestResourceCheckoutCountsRepeatedBlobsAndEveryEntry` failure recorded on 2026-12-26 is still not known; the explanation offered by the scan was refuted by reading the code, not by a run.

## Checkpoint: 2026-12-26 (Second repository scan of `main` at `88ff176`: live-path fixes, PRs #295 to #303)

- **Merged to `main` (tip `ed1bef5`)**:
  #295 `09c8401` (two test-only suggestions from review: assert the public ID, method, kind and reason of the captured approval, and refuse a non-positive native poll interval); #296 `88ff176` (the 2026-12-25 checkpoint); #297 `a767d5a` (`internal/sessionruntime`, `internal/store`: a rejected clone or config no longer wedges Session Replace, a definitely rejected or failed replacement step returns `reconciliation_needed` instead of success, and a replacement that is COMPLETE but not cut over is found and finished; operator runbook updated); #298 `66637b2` (`internal/orchestrator`: a dispatch under way in the broker finishes when its HTTP client leaves; once the Controller stop begins, a dispatch with no admitted clone submits none and withdraws its reservation; a retry keeps the requested worker role); #299 `969c8d2` (`internal/executor/k3s`: a follow-up message whose reply is missing or unusable is read back once by its operation ID, settled if that yields a valid receipt, otherwise left UNKNOWN, and never posted again; a failed existence GET before the Job POST is a refusal; the cancellation proof reads the Pod list with the 16 MiB bound); #300 `171874a` (`internal/responsesbridge`, `internal/muse`: upstream error frames and cut-off replies are no longer reported as completed, and tool calls of a cut-off reply are refused); #301 `2097ed6` (`tools/ops/hermes-failure-retry-card.py`: the untrusted-data fence is longer than any backtick run in the feedback); #302 `aa8cb0b` (`internal/store` migration 28: four indexes on `execution_handles`, `task_events` and `task_messages`, no row change); #303 `ed1bef5` (`internal/codexsession`, `ui/src/codex`: recovery after a restart lists the service's own threads across providers and resumes those with a known route, a slow reader drops live text instead of failing its stream, each new stream replays the running turn and waiting approvals, and saved history reads the item shape of codex-cli 0.180.0 and `partial_answer` messages and follows the item cursor, up to 40 pages per read, instead of only the newest 100 items of a turn).
- **Evidence**:
  Hosted CI passed on every merged head (#297 to #303: 18/18 each). Linux full gate (build, vet, hygiene, `go test ./... -count=1`, 50/50 packages) passed on the tips of #295 and #297 to #302, and on the seven branches #297 to #303 merged together; that merged tree is the tree of `ed1bef5`. On the #303 branch alone the same gate failed once in `internal/repositorysource` (see known limits). UI on the #303 tip: 690 tests in 36 files and build. Each fix of #297 to #303 had a regression test written first, two non-author reads (correctness; tests with source mutations) and a separate final check, all by subagents of the orchestrator. #303 was probed against a real codex-cli 0.180.0 with a temporary home and a loopback dummy provider.
- **Gates not passed (OPEN)**:
  The formal non-author review on `<impl-guest>` did not run for #289 to #303: the sessions started on 2026-12-25 stopped at the account's usage limit, and the gate is pending. #295 to #303 were merged on the owner's instruction after hosted CI. None of #297 to #303 ran against a real Proxmox, a real cluster or the deployed Controller, and none is deployed. The item shape of the deployed codex-cli 0.177.4 was not captured; the flat shape is covered by a hand-written test case only.
- **Behaviour changes to know before deploying**:
  Once a dispatch is under way in the broker, a client disconnect no longer stops it (it is bounded at 15 minutes); task cancellation is still checked at every admission (#298). Muse chat turns now fail on any `finish_reason` other than `stop` (or `tool_calls` with calls), including a missing one; the bridge returns `incomplete` for `length` and `content_filter`, refuses tool calls in such replies and fails unknown values, while a missing value still counts as a normal end (#300). The first start of a binary from this version that opens the Controller database (the Controller, or the MCP gateway, which shares the file) builds four indexes inside the migration transaction (#302). The Codex session service waits up to 60 s for recovery and still refuses to start if one of its own threads cannot be read or resumed (#303).
- **Known limits left in place**:
  Replace can be retried but not abandoned, and the retry reuses the reserved target VMID (#297); Sessions wedged by a rejected clone or config under an older binary are not recovered. A rejected start after a completed replacement, and a rejected clone, config or start in Create, still return success with the binding STOPPED or FAILED. A clone admitted before a Controller stop can outlast the stop grace period and keeps its recorded intent, as after a crash; if the 15 minute dispatch bound ends after the worker is READY but before the Job exists, the worker stays READY until redispatch or cancel; a clone of truly unknown outcome still has no automatic settlement (#298). The retry card's objective is still written verbatim, and an open code fence in it can swallow the feedback fence (#301). The Muse Responses route still runs tool calls of a response with status `incomplete`. A Codex thread with no turn yet is not recovered (History on it returns an error), and a thread on an unknown route is skipped (#303). `ListSessionThreads`, used by thread reconciliation, still sends no source or provider filter. `TestResourceCheckoutCountsRepeatedBlobsAndEveryEntry` (`internal/repositorysource`) failed once in a Linux full run ("confirmed terminated operation retained its reservation") and passed 30 repetitions; the cause is not known.
- **Scan findings not fixed (OPEN)**:
  The scan of `88ff176` confirmed 64 findings (5 P1, 36 P2, 23 P3). #297 to #303 fix 20 of them on live paths (one P1 and 19 others); #298 also keeps the gateway's request timeout from cutting provisioning, though the gateway still reports the timeout. Seven open findings are on the frozen former worker path (four P1 and one P3 in `internal/opsmcp`, two P3 in `cmd/homelab-run-agent`) and are recorded here without a fix. 37 are open on live paths (20 P2, 17 P3): four in `tools/ops/homelab-kanban-bridge.py`, among them a Telegram resend case (held back while another branch edits that file), and others in `internal/mcp`, `cmd/responses-bridge`, `internal/sessionruntime`, `internal/sessionaccount`, `internal/workerartifact`, `internal/api`, `internal/executor/k3s`, `cmd/agentd`, `internal/muse`, custody Git handling (`cmd/codex-custody`, `internal/controllercustody`, `internal/repositorysource`), the Codex, task and event-stream code under `ui/`, the shell ops scripts and `deploy/`.

## Checkpoint: 2026-12-25 (Repository scan: fixes, console UI rewrite, Codex approval handling and K3s platform-terminal settlement, PRs #289 to #294)

- **Merged to `main` (tip `ca875ca`)**:
  #289 `86c4dbc` (repository-scan fixes, among others in `internal/store`, `internal/api`, `internal/agentd`, `internal/orchestrator`, `internal/executor/k3s`, `internal/controllercustody`, `cmd/task-ui-bff` and `tools/ops/homelab-kanban-bridge.py`, and a rewrite of the task console and Codex page under `ui/`); #290 `70d8b39` (`TestX4NativePreflightAndPollBound` no longer requires two status calls within 100 ms, the observed cause of that hosted-CI flake listed as OPEN in the 2026-12-13 checkpoint; its two 1.5 s wall-clock bounds remain); #291 `d39d852` (command approval fixture captured from a real App Server, codex-cli 0.177.4); #292 `cf9adb1` (wider timing margins for two tests in `internal/agentd` and `internal/store` that failed on a slow machine); #293 `86fd551` (`internal/codexsession` offers decline whenever a command approval lists accept, decline or cancel, declares `experimentalApi`, and answers approvals that carry `additionalPermissions`, `networkApprovalContext` or `grantRoot` as unsupported instead of showing them without that information); #294 `ca875ca` (`internal/executor/k3s` settles an attempt whose worker Job failed on the platform, recorded as task event `execution.platform_terminal`, no schema change).
- **Evidence**:
  Hosted CI passed on every merged head (#294: 18/18 at `1cf3f36`). Linux full gate (build, vet, hygiene, `go test ./... -count=1`, 50/50 packages) passed on the #289 tree and on the #294 tree before a one-line test-comment change. UI: 684 tests in 36 files, type check and build at `6f85c3c`. #294's new tests were checked against 44 source mutations (39 caught, 5 equivalent).
- **Gates not passed (OPEN)**:
  The formal non-author review on `<impl-guest>` did not run for any of #289 to #294; they were merged on the owner's instruction after hosted CI. An independent read-only Antigravity review covered #289 to #291 only, and its findings on #289 were fixed before merge. #294 has not run against a real cluster. The UI was not checked with a screen reader, and the zh-TW, ja and ko copy was not reviewed by native speakers.
- **Deployment notes for #294**:
  After the upgrade, an attempt already stuck behind a failed Job whose Pods are proven ended settles on the next observation or maintenance pass (failed, or cancelled if a cancellation was waiting; the cases that stay unsettled are listed in `docs/operations.md`). Its Pod logs are deleted with the Job, and the Kanban bridge may then report several retry cards at once. After a rollback, a binary older than #294 does not read the marker: it releases a marked attempt only under its own earlier rules, so a marked attempt that recorded a turn and has no other proof keeps its claim.
- **Known limits left in place**:
  Managed-network command approvals cannot be approved from the Codex page (answered as unsupported by design). A retry that fails again between two bridge polls is not reported separately (`docs/integrations/hermes.md`). One unexplained failure of two `internal/repositorysource` tests ("repository resource limit unavailable or exceeded") in a loaded full run did not recur in 12 repetitions. `TestReviewExternalOutputIsBounded` failed once in hosted CI with "text file busy" and passed on the next head.

## Checkpoint: 2026-12-19 (Custody Git-invalid P1 fix PR #284, `BoPoMoFo` FSRS-lite Draft PR #32, Telegram push & Hermes Kanban closed-loop bridge PR #285)

- **Worker OCI refresh & containerd cleanup**:
  Executed full `tools/ops/sync-homelab-repos.sh` refresh across `<controller-guest>` bare mirrors and `<k3s-worker-vm>` worker image (`agent-homelab@046e6de` + `BoPoMoFo@aff3c58`, 6/6 `source_checkout` self-tests passed) and pruned 7 superseded worker images.
- **Real business task E2E (`WilliamLi0623/BoPoMoFo` Draft PR #32)**:
  Dispatched Mythos 5.2's FSRS-lite stability growth fix (`packages/srs/lib/src/fsrs.dart` + `packages/srs/test/scheduler_test.dart`, `+237/-16`) through the private TLS MCP gateway (`task-0a8043d8cbfcb421550654dde7261a82`, `validation_exit_code: 0`) and published Draft PR #32 via `codex-publish --confirm --draft` (`PR_READY`, pending operator review and local `packages/persistence` test run).
- **Mythos 5.2 round-3 backend audit & P1 fix (PR #284, `05177cb`)**:
  Read-only audit reported 0 P0 and 1 P1 (`internal/store`, `internal/executor/k3s`, `internal/api` clean). Updated `internal/controllercustody` (`git_linux.go`, `store_linux.go`, `types.go`, `git_invalid_linux_test.go`) so deterministic Git semantic validation failures on fresh `importBare` (unrelated base, missing base, missing objects with `fsck` executed before `merge-base`, pack corruption) remove `repo.pending`, write `invalid.json`, return `ErrResultInvalid`, release the worst-case live reservation, and re-verify read-only via `VerifyBundleFile` (while keeping signals, timeouts, OS/I/O errors, interrupted `repo.pending`, and published `repo.git` fail-closed as `ErrCustody`). Deployed `codex-controller-v3` and `codex-publish` to `<controller-guest>` revival layout.
- **Telegram terminal push & Hermes Kanban closed-loop bridge (PR #285, `f365576`)**:
  Added stdlib `tools/ops/homelab-kanban-bridge.py`, `deploy/hermes/homelab-kanban-bridge.{service,timer}`, and `tests/ops/test_homelab_kanban_bridge.py` (`10/10` ops tests green), plus `failure_code`/`failure_detail` support in `tools/ops/hermes-failure-retry-card.py`. Enabled read-only `list_tasks` on `<controller-guest>` MCP gateway for principal `hermes`; configured `kanban.default_assignee: default`, `kanban.review_dispatch: false`, and `SOUL.md` dispatch protocol on `<hermes-guest>`; silently bootstrapped 58 historical terminal tasks and verified live end-to-end both `CANCELLED -> blocked (transient) + auto D40 retry card + Telegram push` and unassigned card `t_d97fa899 -> Hermes auto-dispatch -> K3s Pod SUCCEEDED (task-2b5ecd97820c93ec8dedca6f8aba8be4, validation_exit_code: 0) -> review back-sync + Telegram push` (`notify_failures=0`, `homelab-healthcheck.sh` exit `0`). Operational note: Hermes Kanban `task_links(parent_id, child_id)` enforces a blocking dependency while a parent card is `blocked`.

## Checkpoint: 2026-12-19 (Mythos 5.2 P1 security fix: `base_ref` validation & `ReadFromBareRepo` hardening, PR #281 UI re-verification, PR #282 & `BoPoMoFo` PR #31)

- **P1 security fix (`workflowcontract`, `api`, `mcp`)**:
  Hardened `workflowcontract.ReadFromBareRepo` against Git `show` option injection (`--output=...`) via `base_ref` by adding `workflowcontract.ValidateBaseRef`, enforcing it at `POST /v1/tasks` and MCP `submit_task`, resolving refs to verified hex commit OIDs with `git rev-parse --verify --end-of-options <ref>^{commit}`, and reading `WORKFLOW.md` with `git show --end-of-options <sha>:WORKFLOW.md`. Read-only audit of `<controller-guest>` confirmed zero suspicious `tasks.base_ref` rows and zero stray `*:WORKFLOW.md` files.
- **UI re-verification & `UNKNOWN` negative-path coverage**:
  Mythos 5.2 live browser re-verification of PR #281 (`c7c4f2d`) confirmed single `/diff` fetch, zero SSE on terminal tasks, `Cache-Control`/`Permissions-Policy`/`COOP` headers, sticky desktop split-pane, keyboard navigation, and `RetryHandoffCard` rendering; added UI regression test proving `UNKNOWN` attempts suppress `RetryHandoffCard`.
- **Completed test PR landings**:
  Merged signed cherry-pick PR #282 (`c05f869`, superseding unsigned zero-key worker PR #277 under `required_signatures`) and published/merged `WilliamLi0623/BoPoMoFo` PR #31 (`aff3c58`) from `task-2761d35115c60d4146ce2d63a907320b`.

## Checkpoint: 2026-12-18 (Mythos 5.2 absorptions completed: optional gVisor `RuntimeClass` & Hermes failure/review Kanban retry loop)

- **Optional `gVisor` (`runsc`) `RuntimeClass` manifest & VM validation (`deploy/k3s/runtimeclass-gvisor.yaml`)**:
  Installed `runsc` (`release-20261214.0`) + K3s containerd v3 `10-gvisor.toml` on `<k3s-worker-vm>`, applied `RuntimeClass/gvisor`, and passed standalone `gvisor` sandbox smoke verification (`Linux 4.19.0-gvisor`, `go1.27.5`, `git 2.56.1`, `prlimit`, `dart 3.14.4`). Live Controller `agent-homelab` task execution with `KUBERNETES_RUNTIME_CLASS_NAME="gvisor"` timed out >180s after entering `RUNNING`, so production `<controller-guest>` keeps default `runc` while `RuntimeClass/gvisor` remains available as optional opt-in for untrusted workloads.
- **D40-safe failure/review -> new Hermes Kanban retry card CLI (`tools/ops/hermes-failure-retry-card.py`)**:
  Added stdlib CLI + unit suite (`tests/ops/test_hermes_failure_retry_card.py`) and `<hermes-guest>` Hermes skill (`homelab-failure-retry-loop`) mapping settled `FAILED`/`CANCELLED` or review-rejected `SUCCEEDED` Controller tasks into linked `todo`/`triage` Kanban cards with derived `-retry-<n>` idempotency keys, strictly refusing `UNKNOWN`/non-terminal states and retry-budget overruns.
- **Default `muse` multi-turn cap & live `BoPoMoFo` E2E (`4000e2c`)**:
  Raised `internal/muse` `defaultMaxTurns` from `8` to `32` (matching `Terminal.MaxCommands`) and verified a full `WilliamLi0623/BoPoMoFo` Dart E2E task (`task-2761d35115c60d4146ce2d63a907320b`) via `WORKFLOW.md` + offline shared `PUB_CACHE` (`SUCCEEDED` / `COMPLETED`, `validation_exit_code: 0`, `packages/domain/test/entities_test.dart | 41 +`).

## Checkpoint: 2026-12-18 (Offline `PUB_CACHE`/`FLUTTER_ROOT` wiring, `sync-homelab-repos.sh`, Draft PR #277 publication verification, and 5-language README sync)

- **Verified real Draft PR publication & write-back**:
  Published `task-a058df603289de5ad93dc1742a027149` (`WORKFLOW.md` auto-selected validation) via `codex-publish --confirm --draft` as `WilliamLi0623/agent-homelab#277`, confirming SQLite `git_publications` persistence (`PR_READY`) and BFF `/ui/api/tasks/.../attempts/.../diff` write-back.
- **Airgapped per-attempt `PUB_CACHE` symlink + `FLUTTER_ROOT` detection**:
  Added `muse.PreparePubCache` and `muse.ResolveFlutterRoot` across `internal/muse/terminal.go` and `cmd/agentd/control_backend.go` so read-only host `/opt/codex-toolchains/pub-cache/{hosted,hosted-hashes,git}` caches symlink cleanly into each worker attempt's writable `PUB_CACHE` (allowing `dart pub get --offline` to write `active_roots` without mutating host storage or `pubspec.lock`).
- **Operator mirror/image sync CLI & 5-language README sync**:
  Added `tools/ops/sync-homelab-repos.sh` (supporting fast `--mirrors-only` bare-repo sync as well as full worker image refresh) and synced all five root READMEs (`README.{md,zh-CN.md,zh-TW.md,ja.md,ko.md}`).

## Checkpoint: 2026-12-18 (Repository WORKFLOW.md, MCP optional validation, Ansible role sync, and `muse-ember-1.1` strong-tier readiness)

- **Repository `WORKFLOW.md` & MCP gateway pass-through**:
  Added root `WORKFLOW.md` (`validation_command: ["go", "test", "./internal/workflowcontract/..."]`, `profile: "worker"`), updated `internal/mcp/server.go` and `internal/mcp/remote_controller.go` so `dispatch_task` permits omitted `validation_command` (resolved and gated by Controller `WORKFLOW.md` + `CODEX_WORKFLOW_ALLOWLIST_FILE`), and deployed the updated `codex-mcp-gateway` alongside `codex-controller-v3` and `workflow-allowlist.json` on `<controller-guest>`.
- **Ansible controller role convergence**:
  Synced `CODEX_CONTROLLER_STRONG_WORKER_MODEL`, `KUBERNETES_TOOLCHAIN_HOST_PATH`, `KUBERNETES_TOOLCHAIN_PATHS`, `KUBERNETES_RUNTIME_CLASS_NAME`, and `CODEX_WORKFLOW_ALLOWLIST_FILE` into `deploy/ansible/roles/controller/{defaults/main.yml,templates/controller.env.j2}`.
- **`muse-ember-1.1` (`fixed_ember`) strong-tier route readiness**:
  Added `ModeFixedEmber` (`fixed_ember`, `muse-ember-1.1`, `responses`, `xhigh`) across `internal/modelrouter`, `internal/store`, `cmd/controller`, and `cmd/agentd` alongside `gpt-6.3-astra` (`medium`) so either CC Hub Ember capacity or direct OpenAI Secrets can power `worker-strong`.

## Checkpoint: 2026-12-18 (Phase 1–3 Evolution: Console UX, Workflow Contracts, Write-back, Observability & Tightening)

- **Phase 1 — Read-only Task Console UX overhaul (PR #274, `0275304`)**:
  Aligned frontend SSE subscriptions with Controller uppercase/lowercase events + `controller.error` handling, switched task list to newest-first with 15s visibility-aware polling and `#task=`/`repo`/`state`/`q` hash deep-linking, added client-side multi-repo filtering, dark-mode state tokens (`color-scheme: dark`), file-collapsible/line-styled diff preview, and read-only `codex-publish` operator handoff card across all 5 locales.
- **Phase 2 — `WORKFLOW.md` contracts, metadata, `codex-publish` write-back & SSE fixes**:
  Added `internal/workflowcontract` (`Parse`, `ParseAllowlist`, `Resolve`, `ReadFromBareRepo` bounded to pinned bare mirrors) wired via `CODEX_WORKFLOW_ALLOWLIST_FILE` and `Server.EnableWorkflowContracts`; added `created_at` and `idempotency_key` to `taskResponse` and MCP `taskView`; added SQLite migration 27 (`git_refs.pull_request_url`), `Store.RecordGitPublication`, `codex-publish` write-back on `--confirm`, and `attemptDiffResponse.{remote_state, pull_request_url}`; added 15s SSE `: ping` heartbeats and uppercase terminal detection in `isTerminalEvent`; reconciled legacy `AGENTS.md` Hermes-unconnected wording with active D40 TLS MCP status.
- **Phase 3 — Whitelisted route/toolchain summaries, `hostPath: Directory`, & `RuntimeClassName`**:
  Exposed whitelisted `attemptResponse.route` (`mode`, `generation`, `provider`, `model`, `reasoning_effort`, zero credentials/URLs) and `/v1/status` `toolchains` names (`k3s.ToolchainNames`), tightened worker `hostPath` volume `type` to `Directory`, added optional `KUBERNETES_RUNTIME_CLASS_NAME`, and surfaced read-only toolchains, frozen routes, and published PR links in `ui/`.

## Checkpoint: 2026-12-18 (Dual-tier worker routing, gpt-6.3-astra medium upgrade, and read-only host toolchains)

- **OpenAI default & Hermes planner upgrade (`gpt-6.3-astra`, `medium`)**:
  Upgraded `internal/modelrouter` (`ModeNormal`), `cmd/controller`, `internal/codexsession`, and `LXC 231` Hermes `codex-b` profile from `gpt-6-luna`/`gpt-6.1-sol` to `gpt-6.3-astra` (`reasoning_effort: medium`), set `kanban.orchestrator_profile: codex-b`, and disabled Flash `kanban.auto_decompose`.
- **Dual-tier Worker routing (`worker` vs `worker-strong`)**:
  Added `ModeFixedSpark` (`fixed_spark`), `CODEX_CONTROLLER_STRONG_WORKER_MODEL`, and `profile: "worker-strong"` resolution in `internal/api` so routine tasks stay on `fixed_glm` (`glm-5.3-flash`, `max`) while high-complexity attempts can escalate cleanly.
- **Read-only host toolchains (`KUBERNETES_TOOLCHAIN_HOST_PATH` / `KUBERNETES_TOOLCHAIN_PATHS`)**:
  Mounted `/opt/codex-toolchains` read-only into K3s worker Pods and sanitized `CODEX_TOOLCHAIN_PATHS` + isolated `PUB_CACHE` inside `internal/muse` and `cmd/agentd` validation, enabling `WilliamLi0623/BoPoMoFo` Dart tests without bloating worker OCI images or weakening network egress isolation.

## Checkpoint: 2026-12-18 (5-language core guides, Alertmanager Telegram alerting, multi-repo onboarding, and DR backup verification)

Recorded after merging PRs #265 (`9e933ac`), #266 (`600baf3`), #267 (`11314be`), #268 (`9a19039`), #269 (`bab4ecb`), and hardening backup/Ansible automation.

- **5-language core documentation convergence (PRs #265, #267)**:
  Synced all five root READMEs (`README.{md,zh-CN.md,zh-TW.md,ja.md,ko.md}`), updated `docs/architecture.md` (removing stale undeployed notes and reflecting live `k3s-pod` + TLS MCP + Prometheus/Alertmanager/Grafana), and created 5-language versions for `docs/architecture`, `docs/deploy/README`, `deploy/monitoring/README`, and `CONTRIBUTING`.
- **Live Alertmanager -> Telegram alerting pipeline (PR #268)**:
  Added `deploy/monitoring/alertmanager.example.yml` (`bot_token_file`, numeric `chat_id`), deployed `prometheus-alertmanager` bound to loopback on `<monitor-guest>` with DNS aligned, wired `alerting.alertmanagers` in Prometheus, and verified a live smoke delivery (`alertmanager_notifications_total{integration="telegram"}=1`, `failed=0`).
- **Multi-repo worker image & second repository onboarding (`WilliamLi0623/BoPoMoFo`, PR #269)**:
  Extended `tools/provisioning/worker_image_{derive,layers}.py`, `tools/provisioning/test_worker_image.py`, and `tools/ops/refresh-worker-image.sh` with validated `--extra-source` / `--extra-bundle` and `--k3s-vmid` support (`tools/ops/homelab-healthcheck.sh` also gained `--k3s-vmid` in PR #266). Built and deployed dual-repo image `localhost/codex-worker:main-bab4ecb-go1275-git2561` (`sha256:727603d4fafab49924fa373a781394fdadba934fca611a4e389c5b73b2b26246`), updated K8s Secret `controller-revival-repository-policy`, passed 3x `bwrap` checks for both repos, completed a live TLS MCP E2E task on `WilliamLi0623/BoPoMoFo` (`task-7be61378fad820b924ddcea6539ab38d`, `SUCCEEDED`, `codex-publish` dry-run `HOMELAB_ONBOARDING_E2E.txt | 1 +`, `diff_truncated: false`), and pruned superseded worker images.
- **Backup/DR drill & Ansible role alignment**:
  Added `tools/ops/homelab-backup.sh` (hot `sqlite3 .backup`, `custody` archive, SHA-256 verification, `PRAGMA integrity_check`, custody `git fsck`), added optional `homelab_node_exporter_*` and `homelab_backup_*` support in `deploy/ansible/roles/controller`, and verified live scheduled backup + restore drill on the Proxmox host.

## Checkpoint: 2026-12-18 (UI console restoration & live Prometheus/Grafana monitoring deployment, PR #264)

Recorded after restoring the live task console on `<controller-guest>`, merging PR #264 (`998bc08`), and deploying Prometheus scraping, alerting rules, and Grafana dashboards across `<controller-guest>` and `<monitor-guest>`.

- **Live Web UI restored (`codex-task-ui-bff` on `<controller-guest>`)**:
  Built `ui/dist` (`16` test files, `155` tests passed) and deployed static assets to `<controller-guest>` with `TASK_UI_STATIC_DIR` configured in `ui-live.env`. Verified `GET /` (`200`), `/assets/*` (`200`), `GET /ui/api/status` (`200`, `read_only: true`), `GET /ui/api/tasks/<task_id>/attempts/<attempt_id>/diff` (`200`), and `POST /ui/api/tasks` (`403 read_only_mode`).
- **Prometheus custody metrics & healthcheck probes (PR #264, `998bc08`)**:
  Added `--prom-out` to `cmd/codex-custody` (atomically writing `.prom.tmp` and renaming to `.prom`), extended `tools/ops/homelab-healthcheck.sh` with UI BFF and custody invariant probes, added `deploy/monitoring/` (`prometheus-alerts.yml`, `codex-homelab-dashboard.json`, `README.md`), and added `homelab_custody_prom_out` to `deploy/ansible/roles/controller`.
- **Live monitoring & firewall isolation (`<controller-guest>` -> `<monitor-guest>`)**:
  - Deployed `prometheus-node-exporter` (port `9100`) and 5-minute `codex-custody-check.timer` on `<controller-guest>` writing `/var/lib/prometheus/node-exporter/codex_homelab.prom`, with `iptables` restricting TCP `9100` exclusively to `<monitor-guest>` and loopback (`DROP` verified from `<hermes-guest>`).
  - Configured `<monitor-guest>` Prometheus scrape (`job_name: codex-controller`), loaded `codex-homelab-alerts.yml` (5 alert rules), and provisioned `codex-homelab-overview.json` into Grafana (`/var/lib/grafana/dashboards`); verified `up{job="codex-controller"} == 1` and live `codex_controller_*` series.

## Checkpoint: 2026-12-18 (Autonomous hardening & live convergence: StopUnknown fix, unified 5-binary release, custody timer, UI BFF & containerd cleanup)

Recorded after merging PR #262 (`82a0e97`) and aligning Ansible deployment templates.

- **Cancellation & operator hardening (PR #262, `82a0e97`)**:
  - `WorkerCoordinator.ReconcileMaintenance` (`internal/executor/k3s/cancellation.go`) transitions `execution_maintenance` from `SUBMITTING` to `UNKNOWN` when a worker returns terminal `StopUnknown` (`State: "UNKNOWN"`).
  - `cmd/codex-publish` strips leading UTF-8 BOM from `--github-token-file` and `GITHUB_TOKEN`.
  - `cmd/codex-custody` supports `--max-usage-pct` and `--check-invariants` (`unknown_attempts=0`, `open_release=0`) for automated alerting.
- **Unified `<controller-guest>` deployment & hourly custody timer (`82a0e97`)**:
  All 5 host binaries (`codex-controller-v3`, `codex-mcp-gateway`, `codex-task-ui-bff`, `codex-publish`, `codex-custody`) converged onto the single `<controller-guest>` release directory `0860d80`, superseded older binary directories removed, and `codex-custody-check.timer` enabled (`--max-usage-pct 80 --check-invariants`).
- **Live UI BFF & containerd verification**:
  Verified `codex-task-ui-bff` (`GET /ui/api/status` -> `200`, `read_only: true`, `tasks: 46`; `GET /ui/api/tasks/.../diff` -> `200` returning clean `CLEAN_CACHE_E2E.txt` diff; `POST /ui/api/tasks` -> `403 read_only_mode`). Pruned 3 superseded `codex-worker` containerd images on `<k3s-worker-vm>`, retaining only active `localhost/codex-worker@sha256:92b1e07bad0602e45f66f1beffd1e092c3bb74ea9361e279f092cbec83edefa9` (`4598563`).
- **Ansible role alignment**:
  Added optional `homelab_install_ops_clis` and `homelab_custody_check_enabled` support to `deploy/ansible/roles/controller`.

## Checkpoint: 2026-12-18 (Ops hardening, Draft PR E2E, Hermes gateway activation, chaos drills, legacy cleanup)

Recorded after merging PR #258 (`cc45732`) and PR #259 (`4598563`) and completing full operational verification across `<controller-guest>`, `<k3s-worker-vm>`, `<build-guest>`, and `<hermes-guest>`.

- **Hermes gateway active & verified (`<hermes-guest>`)**:
  Cleaned stale `gateway.lock` / `gateway_state.json`, installed and started `hermes-gateway-7944f2ae.service` (`enabled`, running), and verified a live non-interactive conversational MCP turn (`get_task` returning `SUCCEEDED` for `task-26bd29364383a497fc55062ff20eba24`).
- **Real GitHub Draft PR publication E2E (`cmd/codex-publish --draft`, PR #258)**:
  Added `--draft` to `internal/publication` and `cmd/codex-publish`, deployed to `<controller-guest>`, and verified live against GitHub using a transient token via stdin (never written to disk): `--confirm --draft` pushed `00370a0fb413495abd149f86bc06ec4de8c9cf68` from verified custody and opened Draft PR #260 (`isDraft: true`, `remote_state: PR_READY`), `--confirm --reconcile --draft` idempotently returned #260, and the test Draft PR + remote branch were then closed cleanly.
- **Operator custody & refresh automation (PR #258)**:
  Added `cmd/codex-custody` (deployed on `<controller-guest>`) with JSON quota inspection and exclusive `flock`-synchronized `--prune` (`--confirm=false` dry-run default preserving unsettled/live keys, non-terminal tasks, `--older-than`, and `--keep-latest`). Added parameterized `tools/ops/refresh-worker-image.sh` (including `--add-repo`) and `tools/ops/homelab-healthcheck.sh` installed on the Proxmox host.
- **Chaos drills & worker cancellation fix (PR #259, `4598563`)**:
  - **Mid-run Controller restart drill (`task-f4a853f38cc03ce5fb37c8f4af3a59d9`)**: restarted `codex-controller-v3` while the task was `RUNNING` on `<k3s-worker-vm>`; Controller resumed observation without duplicate Jobs or `UNKNOWN`, converging cleanly (`VALIDATING -> PUBLISHING -> SUCCEEDED` / `COMPLETED`, `handles_for_attempt=1`, `CHAOS_RESTART_E2E.txt | 1 +`).
  - **Mid-run `cancel_task` drill & bug fix (`task-08c1d80f802f2d25beb37493a702f539`)**: initial `cancel_task` testing uncovered two cancellation bugs (`cmd/agentd/control_domain_linux.go` failing on `unix.ESRCH` during `/proc/<pid>/stat` read, and `internal/muse/terminal.go` missing process-group `Setpgid` + `SIGKILL` `Cancel`). Fixed in PR #259, rebuilt & rolled out `localhost/codex-worker@sha256:92b1e07bad0602e45f66f1beffd1e092c3bb74ea9361e279f092cbec83edefa9` (`4598563`), and re-verified live mid-run `cancel_task`: `RUNNING -> CANCELLED` (`attempt=CANCELLED`) settled automatically in `10.2s` with `capacity_nodes=0`, `unknown_attempts=0`, `open_release=0`, and an empty `codex` Namespace.
- **Legacy LXC K3s & dynamic LXC cleanup executed (owner-authorized)**:
  Preserved reusable base layers under `/pool/workerimg-base` (`base-image.tar`, `git-layer.tar`, `worker-repository-policy.json`, SHA-256 verified) and destroyed/purged decommissioned legacy LXCs (`220`, `3004`, `3005`, `3006`, `3013`, `3090`, `3900`, `3901`, `3902`), legacy build caches (`/pool/workerimg-20261207`, `/pool/workerimg-20261213`), and superseded `<controller-guest>` revival binary directories. Protected guests (`3990`, `4000–4002`, `5101`, `101`, `210`, `221`, `230`, `231`, `240–242`), backups, Proxmox tokens, and physical ZFS pool topology remain intact.

## Checkpoint: 2026-12-18 (Worker cache isolation, operator publish CLI, clean Go E2E)

Recorded after merging PR #255 (`eb1656e`) and PR #256 (`d0380fd`) and verifying live execution across `<controller-guest>`, `<k3s-worker-vm>`, `<build-guest>`, and `<hermes-guest>`.

- **Worker cache isolation (PR #255, `eb1656e`)**:
  `internal/muse/terminal.go` and `cmd/agentd/control_backend.go` isolate `HOME`, `XDG_CACHE_HOME`, `GOCACHE`, `GOMODCACHE`, `GOPATH`, `GOTMPDIR`, and `TMPDIR` outside the worker repository workspace so Go builds/tests never pollute commits with `.cache/go-build` files.
- **Operator-only controlled publication CLI (PR #256, `d0380fd`)**:
  Added `cmd/codex-publish` for the `<controller-guest>` host (`--confirm=false` dry-run default verifying SQLite task/attempt/execution/git-ref/custody state, bounded `ReadDiff`, and bare custody `repo.git` commit; `--confirm` / `--reconcile` HTTPS push with `http.followRedirects=false` and GitHub PR creation via `publication.Publisher`). Workers never receive GitHub credentials or `codex-publish`.
- **Clean Go `1.27.5` worker image & E2E verification (`d0380fd`)**:
  Rebuilt `codex-agentd`, `codex-publish`, and the 14-layer Go `1.27.5` / Git `2.56.1` OCI worker archive on `<build-guest>`, passed offline `worker_image_rootfs.py --expect-layers 14` and 3x `bwrap` `codex-agentd -self-test-source` (`4.750s`, `4.807s`, `4.763s`), deployed `codex-publish` on `<controller-guest>`, imported and activated `localhost/codex-worker@sha256:fc6c5c3b5cb9f663c0efac65dbe2feece4fd70417aa67cf01931fd0b90739e84` on `<k3s-worker-vm>`, and ran E2E task `task-26bd29364383a497fc55062ff20eba24` (`attempt-380eb237a9255c390758d3ce9976a4e8`) with `validation_command: ["go", "test", "./internal/domain/..."]`.
  - Observed real-time transitions (`DISPATCHED -> RUNNING -> VALIDATING -> SUCCEEDED` / `COMPLETED`).
  - Controller `/diff` and `codex-publish` dry-run on `<controller-guest>` both reported strictly `CLEAN_CACHE_E2E.txt | 1 +`, `1 file changed, 1 insertion(+)` (`truncated: false`) with zero `.cache/go-build` leakage.
  - Verified empty `codex` Namespace on `<k3s-worker-vm>` and clean SQLite invariants (`capacity_nodes=0`, `unknown_attempts=0`, `open_release=0`).
- **Hermes Ops notes synced (`<hermes-guest>`)**:
  Updated `/home/hermes/.hermes/SOUL.md` (`0600`) on `<hermes-guest>` (with backup) to remove obsolete pre-D40 unauthenticated-Controller text and reflect the active 8-tool MCP allowlist (`get_task_by_idempotency_key`, `list_task_attempts`); `hermes gateway` remains stopped and untouched pending explicit owner activation.

## Checkpoint: 2026-12-18 (Full P0–P3 rollout: D40 Hermes connection, real-time state, read-only UI, Go 1.27.5 image)

Recorded on 2026-12-18 after merging PRs #249–#253 and completing live rollout
and verification across `<controller-guest>`, `<k3s-worker-vm>`, `<build-guest>`,
and `<hermes-guest>`.

- **P0 — KVM K3s Pod migration & Kueue sync (PR #249, PR #250)**:
  `<controller-guest>` runs in `CODEX_CAPACITY_MODE=k3s-pod` against a
  dedicated KVM K3s `v1.37.0+k3s1` + Kueue `v0.19.5` worker VM with `PROXMOX_TOKEN=""`
  (closing D40 Condition 2), `ephemeral-storage: 32Gi` synced in
  `deploy/kueue/codex-queues.yaml`, Finding (b) pull race eliminated, and
  #196 LXC addon tolerations no longer required on the active cluster.
- **P1.1 — Finding (a) state lag closed (PR #251)**:
  Forward-only non-terminal lifecycle progression (`AdvanceAttemptLifecycle` /
  `AdvanceTaskState`) emits real-time intermediate task/attempt states
  (`WAITING_FOR_CAPACITY -> QUEUED -> DISPATCHED/STARTING -> RUNNING/RUNNING -> VALIDATING -> PUBLISHING -> SUCCEEDED/COMPLETED`)
  and was live-observed during execution.
- **P1.2 & P1.4 — D40 contract & Hermes TLS MCP live connection (PR #252)**:
  Controller database upgraded cleanly to schema version 26 (`task_ownership`).
  Added cross-principal task isolation, `read-all` scope,
  `GET /v1/tasks/by-idempotency-key`, per-principal rate limits preserving
  read/cancel headroom, `get_task_by_idempotency_key` & `list_task_attempts`
  MCP tools, per-principal `controller_token_file` upstream auth, and native
  TLS on `cmd/mcp-gateway`.
  `<hermes-guest>` is connected to the private TLS MCP gateway with an 8-tool
  allowlist (`hermes mcp list`: `8 selected`, enabled), private CA trust, and
  firewall rules blocking `<hermes-guest>` from direct Controller, K3s, and
  Proxmox VE API ports. Live E2E submitted from `<hermes-guest>` succeeded with
  real-time progression and clean Kubernetes/SQLite settlement.
- **P1.3 & P2.2 — Read-only Task Console & Custody Diff preview (PR #253)**:
  `ui-service` principal narrowed to `["read", "read-all"]` and
  `codex-task-ui-bff` configured with `TASK_UI_READ_ONLY=true` (enforcing the
  2026-12-11 scheduler-only task creation decision; `POST` routes fail closed
  with `403 read_only_mode`). Added `GET /v1/tasks/{id}/attempts/{attemptID}/diff`
  backed by `controllercustody.Store.ReadDiff` and read-only diff preview in
  `ui/` across all 5 locales.
- **P2.1 — Build guest & worker image upgraded to Go `1.27.5` on `main`**:
  `<build-guest>` upgraded to official `go1.27.5` (SHA-256 verified), bare
  mirror updated to latest `main`, new `codex-agentd` + 14-layer OCI worker
  image built and verified offline through Gates G0–G7, imported into
  `<k3s-worker-vm>` containerd, and activated on `<controller-guest>`. Live E2E
  task executing `go test ./internal/domain/...` against `base_ref: "main"`
  succeeded cleanly with verified custody and zero leftover Pods/claims.
- **P3 — Non-destructive Ansible updates**:
  `deploy/ansible/roles/controller` and `docs/deploy/README.md` support
  `k3s-pod`, `TASK_UI_READ_ONLY`, and private TLS MCP gateway configuration.
- **Preserved / Deferred Destructive Cleanups (Owner-Gated)**:
  Legacy `<k3s-control-guest>` (stopped, `onboot=0`), legacy templates/guests
  (`3900–3902`, `3004–3090`), backups, Proxmox tokens, and physical ZFS pool
  topology remain untouched pending separate explicit owner authorization.

## Checkpoint: 2026-12-18 (Option B migration to dedicated KVM K3s Pod workers)

Recorded following owner approval and execution of PR #249 (`848f81f` / merge
`050fbf5`, `feat/k3s-pod-worker-mode`).

- **Worker execution model (`CODEX_CAPACITY_MODE=k3s-pod`)**: The Controller
  on `<controller-guest>` now runs in `k3s-pod` mode using
  `PodCapacityAdapter` (static Kueue-gated Kubernetes Pod admission) instead of
  cloning dynamic Proxmox LXC workers (`3000–3899`). The Proxmox API token
  was cleared from the Controller (`PROXMOX_TOKEN=""`), closing D40 Condition 2
  with respect to Proxmox worker/pool breadth.
- **Dedicated KVM K3s host**: A dedicated KVM virtual machine running
  single-node K3s `v1.37.0+k3s1` and Kueue `v0.19.5` replaces the legacy
  privileged `<k3s-control-guest>` LXC (`onboot=0`, stopped and retained intact
  for rollback). The worker Namespace uses a minimal namespaced `Role` (no
  cluster-wide RBAC), `automountServiceAccountToken: false`, hardened Pod
  security contexts (`drop: ["ALL"]`, `RuntimeDefault` seccomp,
  `allowPrivilegeEscalation: false`), `activeDeadlineSeconds: 1800`, and
  worker egress containment via `NetworkPolicy` + host `nftables`.
- **Kueue & ephemeral storage**: `deploy/kueue/codex-queues.yaml` includes
  `ephemeral-storage: 32Gi` in `ClusterQueue/codex` `coveredResources` and
  `nominalQuota` alongside `cpu: "6"` and `memory: 8Gi` so Jobs with
  `KUBERNETES_EPHEMERAL_STORAGE_LIMIT` admit cleanly.
- **Live E2E verification**: Two consecutive live tasks against the pinned
  repository commit succeeded after cutover (`SUCCEEDED`, independent custody
  retained, Jobs/Pods deleted cleanly, zero open `capacity_nodes` / `UNKNOWN`
  rows / release progress rows). Observed end-to-end duration dropped to
  ~31 seconds (down from ~2m17s), eliminating the LXC first-boot pull race
  (Finding (b)) and dependency on cluster-DNS LXC addon tolerations (#196) on
  the active cluster.
- **Remaining open items from 2026-12-13 (actively being addressed next)**:
  - Finding (a) state lag during execution (all transitions currently flush on
    completion).
  - D40 Controller/gateway contract (per-principal task ownership, idempotency-key
    lookup, per-principal rate limits, private TLS gateway, connecting Hermes).
  - Enforcing the 2026-12-11 read-only decision on `cmd/task-ui-bff` / `ui/`.
  - Upgrading the build guest and worker OCI image toolchain from Go `1.24.11`
    to `1.27.5` with the latest `main` mirror.

## Checkpoint: 2026-12-13

Recorded by the orchestrator on 2026-12-13 from the owner's instructions in
session and from the operator and implementation sessions' reports; not fresh
GitHub verification. It supersedes conflicting current-status statements in
earlier checkpoints, which retain the history. Review, CI and owner-only gates
remain in force.

### Controller: first end-to-end task

- 2026-12-07/08: the Controller, the MCP gateway and the UI backend were
  installed from `main` at `40be8b4` (clean shutdown, stricter start-up checks,
  `KillMode=mixed`, and the UI audit fixes of #220). A worker image built from
  that tree was activated (template disk copy, pointer switch, Controller image
  by digest). The owner had approved decisions D1-D6 of the worker image
  procedure.
- 2026-12-11: the UI backend became reachable through the existing tunnel behind
  Cloudflare Access (the owner chose Access; #221). All three binaries were
  installed from `1517911` (#222: typed setup-failure detail, tool preflight in
  agentd, checkout optimisation, `-self-test-source`).
- 2026-12-11: intake was opened on the owner's instruction, and the owner
  delegated the first test task's submission to the orchestrator. Every
  platform-side acceptance cell passed (clone with the Controller's token, image
  imported at first boot, agentd receipt, release and verified stop, exact
  platform effects, no UNKNOWN), but the task FAILED at setup inside the worker:
  the image's Git (2.39) lacks `--attr-source`, which is required because the
  pinned tree has a `.gitattributes`, and agentd discarded the error. The
  mid-run Controller restart cell was not observed.
- The fix: #222 surfaces the error and adds the preflight; #223 revises the
  image procedure (Git 2.56.1 built from the signed upstream tarball as its own
  layer, and a mandatory in-image gate); #226 adds the image tools to the
  repository (`tools/provisioning/worker_image_*.py`, including a
  root-filesystem assembler confined to its output directory). The owner
  approved D7-D13 on 2026-12-12.
- 2026-12-12: the image was rebuilt and activated per the procedure: build
  commit `1517911`, 14 layers, in-image gate G0-G7 passed offline including a
  real source checkout; intake was paused first; a mount inspection confirmed
  the old Git files are hidden; new template disk copy, pointer switch,
  Controller image by digest. No rollback; nothing deleted.
- 2026-12-12: on the owner's instruction ("open intake") intake was reopened
  after the rebuild, and the orchestrator's operator session submitted the
  second test task through the gateway on the Controller guest, under the same
  delegation as the first task (the owner had replied "open intake" to the
  orchestrator's offer to open intake and submit one minimal read-only test task
  itself). It SUCCEEDED. All cells were observed and passed, including setup
  inside the worker, the model call on the fixed route, the mandatory mid-run
  Controller restart with durable state intact, validation, release and verified
  stop. Submission to release took about 2 minutes 17 seconds.
- Intake has stayed open since. Who can reach it: the Controller and the MCP
  gateway listen on loopback on the Controller guest; the secure MCP tunnel is
  gone (see Publication); the task console's backend is reachable from outside
  only through the tunnel behind Cloudflare Access (one policy with one
  identity), and the console still has a create-task form. In practice the
  people who can create a task today are clients on the Controller guest that
  hold a task credential, and whoever passes the Access policy (the owner). The
  owner's 2026-12-11 decision that only the scheduler may create tasks in
  service is therefore not yet enforced technically; making the console
  read-only for creation is an open item. The scheduler is not connected.
- Items from the 2026-12-05 list "open before intake is resumed":
  - Token-scope review and template clone question: on 2026-12-08 the operator
    read, read-only, which Proxmox token the Controller uses (its
    privilege-separated token) and its rights: on the worker template a role
    whose only privilege is clone; the worker role on the worker pool and
    storage. The clone question is answered by execution: both test tasks
    (2026-12-11 and 2026-12-12) cloned the template with that token, and the
    worker's start, stop and destroy were done with it. The read-back part is
    closed. The token's scope has NOT been narrowed: the five older stopped
    guests the owner added to the worker pool on 2026-12-05 are still covered
    by the pool permissions, so D40 condition 2 is not fully met (OPEN, see
    Open items).
  - Cluster DNS re-check: done in the preflight immediately before each
    execution (2026-12-11 before intake was opened, 2026-12-12 before the
    second task): the cluster DNS, local-path and metrics deployments carried
    the control-node toleration and were ready, and all system Pods were
    running. Cluster DNS still relies on the live toleration patch until the
    durable addon configuration of #196 is rolled out (OPEN).
- On the owner's instruction, the previous template disks were moved to the
  backup storage pool with hash verification (2026-12-11 and 2026-12-13). Only
  the current disk remains on the template's storage.

Open findings from the successful run:

- (a) State lag: while the worker runs, the API and store show the task PLANNED
  and the attempt CREATED; all state events are written in one burst after
  completion. To be fixed before the scheduler is connected.
- (b) Pull race: the kubelet attempts two image pulls before the first-boot
  import finishes (refused, then "already present").

### Owner decisions in this period (in translation)

| Date | Decision |
| --- | --- |
| 2026-12-11 | "For now no other client": in service only the scheduler (Hermes) may create Controller tasks; the task console is for viewing and diagnosis; test submissions on the guest need the owner's go each time. This answers the long-open question in earlier checkpoints about clients other than Hermes. |
| 2026-12-12 | Publish this repository as it is ("publish directly"), accepting the exposures the audit listed. |
| 2026-12-12 | CI on GitHub-hosted runners only; the self-hosted runner's code stays in the repository. |
| 2026-12-12 | The AGENTS.md rewordings ("change as recommended"). |
| 2026-12-12 | One commit on `main` after the 2026-10-05 adoption carries a non-noreply address and is accepted as public history. AGENTS.md records it as an owner decision of 2026-12-12; this row is the board record of that acceptance. |
| 2026-12-13 | Advance authorization for the orchestrator to change the repository's visibility. |
| 2026-12-13 | Go toolchain: move to the latest supported release (in progress, see Open items). |

### Publication

- Pre-publication audit (2026-12-11): the tip of `main` was clean, but
  pull-request refs and unreachable objects on the hosting service still expose
  the pre-2026-10-05 history, one commit on `main` has a non-noreply address,
  and a self-hosted runner on a public repository would let fork pull requests
  execute code. The owner chose to publish the existing repository and accept
  the first two; removing the third was made a precondition.
- #228 moved CI to GitHub-hosted runners only, after three review rounds and a
  second independent reviewer who found three more blockers (Go missing in the
  Python jobs, a whitespace variant of an always-true condition, a red test).
  Finding recorded: the old trusted-actor gate was a block scalar whose trailing
  newline made the condition always true, so it never restricted anything; as
  far as the run history shows, all earlier runs were the owner's. The first
  hosted run: 13 jobs green, about 6 minutes wall time (36-40 minutes on the
  self-hosted runner).
- Self-hosted runner (supersedes every earlier statement that the runner is in
  service, the baseline 17/18 plans and #214's pending guest deployment, which
  is moot for this repository): the registration was removed from the
  repository (0 runners); the host reset timer and the runner unit are stopped
  and disabled; the runner guest, its baseline snapshot and the code are kept.
  `deploy/runner/` and its tests stay; its workflows are preserved under
  `deploy/runner/workflows/` for private repositories.
- #229 added the pre-publication documents and the tree scanner
  (`tools/publish/verify_tree.py`).
- 2026-12-13: the visibility was changed to public after a read-back of the
  preconditions: hosted CI green on `main`, 0 runners, no `pull_request_target`
  on `main`, tree scan clean except references to unpublished commits.
  Enabled right after and read back: private vulnerability reporting; approval
  required for workflow runs of all external contributors; only GitHub-owned
  actions, pinned by SHA; read-only default token; secret scanning with push
  protection (0 alerts); Dependabot alerts and security updates; the existing
  ruleset on `main` (no deletion, no force-push, required check).
- On the owner's instructions of 2026-12-12 and 2026-12-13, the remote branches
  were reduced to `main` plus the branches of the pull requests open at that
  time; branches of pull requests merged since then are deleted after merge, and
  the branches of #234, #235 and #236 were deleted on 2026-12-13. Local backup
  refs and one verified bundle hold the deleted unmerged tips; the bundle also
  exists on the backup storage pool.
- The secure MCP tunnel that served the retired ChatGPT entry: its identifier is
  in published history. The owner deleted the tunnel and revoked its key on the
  provider side; the tunnel unit on the Controller guest is disabled. This is
  consistent with the 2026-12-11 client decision.

### After publication

- Dependabot raised 12 alerts (UI build and test tooling: vite, vitest,
  source-map-js; and `golang.org/x/net`). Its pull requests fail the
  commit-identity rule by design; maintainers apply the updates in their own
  signed commits. #235 resolved the nine UI alerts and replaced `latest` ranges
  by exact versions. Three medium alerts for `golang.org/x/net` remain; the
  affected packages are not imported. They are expected to be resolved once
  the Go toolchain change below, which also moves `golang.org/x/net` to
  v0.55.0, is merged; Dependabot's #230 for the same bump is still open.
- #236 removed a bytecode file committed by mistake in #234 and added Python
  bytecode to `.gitignore`; the tree scanner passes on `main` again.
- #234 added the Ansible deployment (`deploy/ansible/`, `docs/deploy/README.md`)
  after four review rounds. Safety model: no deletion, no adoption, an identity
  check per run, create-if-absent tokens and roles. It is validated by lint,
  contract tests, local runs and a mock Proxmox API only. A from-scratch test in
  a nested Proxmox VM was approved by the owner on 2026-12-13 and is in
  progress; its result is not part of this checkpoint.
- Hosted CI flakes, each passed on rerun (OPEN): Python group 1 "leaked
  descendants at task exit" with all tasks passing;
  `TestX4NativePreflightAndPollBound`; `TestW3ForkChainQuiescence`.

### Open items

- Go toolchain: the owner decided to move from 1.24.11 to the latest supported
  release together with `golang.org/x/net` v0.55.0. The change is in progress
  and not merged. The deployed binaries and the worker image were built with
  1.24.11 and stay valid; the build guest needs the new toolchain before the
  next build; the worker image procedure's toolchain check and the image hashes
  change at the next rebuild.
- The state lag during a run (finding (a)) and the pull race (finding (b)).
- Scheduler (Hermes) connection: not started. Still required before it:
  per-principal task ownership, lookup by submission key and rate limits in the
  Controller (as recorded in the earlier checkpoint); the state-lag fix; making
  the "only the scheduler may create tasks" decision a technical control (the
  console read-only for creation); the card-to-task mapping design, still a
  draft for owner review; how the scheduler guest reaches the gateway;
  narrowing the Controller token's scope so that it no longer covers the five
  older guests in the worker pool (D40 condition 2).
- G8 from the 2026-12-05 checkpoints: item (1), the tunnel ingress, is closed in
  substance: it was read from the connector's configuration and then confirmed
  by the owner's Access setup (one public hostname to the UI backend's loopback
  port, catch-all 404). Item (2), the credential inventory (who outside the
  guest holds a credential that can create tasks), is still OPEN with the owner.
- The owner's browser check of the localised console (layout and glyphs) and of
  the Access login: OPEN.
- Reviewer route, a recorded deviation from the reviewer policy in AGENTS.md:
  the external reviewer guest's login is revoked. The owner approved fresh
  non-author Claude Opus sessions as the substitute on 2026-12-08 and again when
  the external reviewer became unavailable; reviews since 2026-12-09 were done
  that way. OPEN until the owner signs in again or the policy text is changed.
- Follow-ups not started: the remaining audits (provisioning scripts, test
  suite); the three P2s of #222; the durable cluster DNS addon rollout (#196);
  an immutability guard for the settlement and closure audit events; the
  Dependabot policy (keep, precise exception, or alerts only), an owner
  decision; deletion of old workflow run logs (90-day retention), an owner
  decision.
- AGENTS.md still names local `replay/*` and `pub/*` recovery refs; those refs
  now exist only in the backup bundle, and it does not name the
  `refs/backup-remote/*` refs that now hold the deleted remote tips
  (documentation follow-up).

## Checkpoint: 2026-12-05 (after the redeploy)

Recorded by the orchestrator later on 2026-12-05 from the owner's instructions
in session and from the operator session's reports; not fresh GitHub
verification. It supersedes conflicting current-status statements in earlier
checkpoints, including the earlier 2026-12-05 checkpoint below ("No live change
has been made to the Controller yet", the G6 row and the CI runner bullet),
which retain the history. Review, CI and owner-only gates remain in force.

### Controller redeploy from `main`

- The Controller was redeployed from `main` on 2026-12-05 with deploy commit
  `0332343`, the commit the online rehearsal passed on, following
  `docs/development/controller-redeploy-from-main-plan-20261204.md` through its
  start step.
- The old Controller was stopped for 101 seconds. A backup of the database was
  taken first. Migrations 24 and 25 ran; the database is at schema version 25.
  The plan's migration read-backs held: the 18 migration-24 triggers by name,
  117 triggers in total, and the two hardened migration-23 guards present.
- No row was changed by the redeploy, there was no platform effect and no
  rollback.
- The Controller now listens on loopback only (the owner's containment choice,
  G8 option (a)) and runs with the intake pause switch on.
- The gateway was replaced and started, loopback only. The UI backend and the
  MCP tunnel are stopped.

### Credentialed verifications (supersedes the G6 row)

- After the redeploy the owner delegated the remaining credentialed
  verifications and the provisioning of the recovery-operator credential to
  the orchestrator for this redeploy (owner, in translation: "you do these").
- The operator session did them without printing or exporting any credential
  value: the principal checks, the gateway checks, the restart-recovery check
  and the Kubernetes read all passed. The recovery-operator credential was
  generated on the Controller guest and exists only there.

### Proxmox token check and worker pool

- The token check found that the Controller's restricted token listed no guest
  and that five existing stopped guests in the worker VMID range were outside
  the worker pool and invisible to it.
- Owner decision (in translation: "add to pool"): the five guests were added to
  the worker pool; nothing else about them changed. The repeated token check
  then showed no worker-range VMID invisible to the token.
- Consequence: the token now holds its pool permissions on those five guests
  (three of them templates), although the Controller only acts on workers it
  created and recorded.
- Open: whether the token can clone the worker template, which it cannot see.
  To be checked before the first execution.

### Legacy settlement

- Owner instructions (in translation): "start the settlement", and, for the
  rows whose history cannot be established (two execution rows whose Job may
  never have been created; four capacity rows whose guests were removed by an
  unrecorded actor), "accepted".
- All 18 legacy UNKNOWN rows were settled with the record-only tool in the
  sheet's order (3 releases, 10 executions, 5 capacity claims), each with fresh
  present-state evidence, a dry-run, one submission and a read-back by nonce.
- The 13 legacy PLANNED tasks were closed with reason
  `closed_by_legacy_settlement`. The two task-only legacy PLANNED tasks were
  cancelled through the normal cancellation route.
- Result: no UNKNOWN handle, claim or release row and no PLANNED task remain;
  task states are 19 cancelled, 1 failed, 13 succeeded; no platform effect.
- The D40 condition "the legacy UNKNOWN rows are settled" is met.

### Open before intake is resumed

Each of the following stays open before the intake pause is turned off, the UI
backend and tunnel are reopened, or the scheduler is connected:

- G8 item (1): the owner's check of the tunnel's ingress configuration (the
  operator's local cross-check saw it pointing at a local port with no
  listener).
- G8 item (2): the owner's confirmation of the credential inventory.
- The worker image built from the deploy commit and the template read-back.
  How the image is built is not in the repository; open with the owner.
- The token-scope review, including the template clone question above.
- The cluster DNS re-check before the first execution. Cluster DNS still relies
  on the live toleration; the durable addon configuration of #196 is not rolled
  out.
- The first test task, by the owner.

Follow-ups recorded but not started: the remaining audits (Controller start-up,
provisioning scripts, test suite, UI); an immutability guard for the settlement
and closure audit events; the items the reviews listed as non-blocking.

### CI runner (supersedes the earlier 2026-12-05 bullet)

- The host files of #214 were deployed on 2026-12-05. The guest files stay at
  baseline 17; they need a new baseline, which needs the owner's confirmation.
- A full CI run on `main` then completed with a normal job-and-reset cycle and
  no refusal or alert. No latch or refusal has occurred since the baseline of
  2026-12-02.

### Housekeeping

- On the owner's instruction, the rehearsal's database copies, binary and row
  dumps were deleted from the Controller guest and the host staging directory
  was removed. The small evidence files and the two window backups are kept.

## Checkpoint: 2026-12-05

Recorded by the orchestrator from the owner's replies in the planning session
of 2026-12-05 and from the operator's read-only reports; not fresh GitHub
verification. It supersedes conflicting current-status statements in earlier
checkpoints, which retain the history. Review, CI and owner-only gates remain
in force.

### Controller redeploy: state and gate decisions

- Convergence is complete: steps PR01 to PR13 and the audit fixes #206 to #211
  are on `main`, with the integrated release change #212 (intake pause switch,
  record-only settlement and closure of legacy UNKNOWN rows, migration 25), the
  redeploy plan #213 and its amendment #215 (online rehearsal, corrected
  migration read-back). The plan is
  `docs/development/controller-redeploy-from-main-plan-20261204.md`.
- The online rehearsal of plan section 6a passed on 2026-12-05 for deploy commit
  `0332343` on a read-only copy of the database: only the two migration rows
  differ, no platform connection was attempted, every new-work request was
  refused with `intake_paused`, and the deployed Controller, its database and
  its units were unchanged before and after. The preflight checks passed; the
  credentialed checks were not run.
- No live change has been made to the Controller yet.

Gate decisions for the plan's section 2:

| Gate | Decision | By |
| --- | --- | --- |
| G2 | Option B: migration 25 installs the hardened migration-23 guards; it is part of the deploy commit. The plan names this an owner decision; it was taken under the owner's 2026-11-30 delegation and reported to the owner in session on 2026-12-04. | orchestrator, under the 2026-11-30 delegation |
| G4 | The worker image and template check stay after the settlement and before the first execution; intake stays paused until then, so no worker can start. The plan names the order an owner decision; it was taken under the 2026-11-30 delegation. The owner still has to supply how the image is built. | orchestrator, under the 2026-11-30 delegation; image source open with the owner |
| G5 | The owner approved the window on 2026-12-05 ("agreed, start now") for the live sequence up to "new build running, intake paused, read-backs passed". The orchestrator named its operator session as the only runtime operator for the Controller guest and undertakes that nothing else touches that guest, the gateway, the UI or K3s in the window, with no K3s restart or upgrade; the owner did not name the operator separately. Steps are confirmed by the orchestrator under the 2026-11-30 delegation; the settlement and everything after it need the owner's separate confirmation. | owner; orchestrator |
| G6 | The owner performs the credentialed verifications himself (the authenticated gateway checks and the restart-recovery check of the live sequence, the Kubernetes read P8b and the Proxmox token checks P16). The operator does not use or read any credential; the deploy stops after the read-backs that need none. | owner |
| G8 | Closed only in part, by the owner's choice. (3) Containment option (a): the Controller listens on loopback only from the redeploy on. (2) The owner has NOT confirmed the credential inventory of plan section 7.2: asked whether a holder of a task-write or Session-operator credential exists outside the guest, the owner answered "not sure"; option (a) was chosen for that case. (1) The owner has NOT yet read the tunnel's ingress configuration: the owner chose to close the tunnel and the UI backend as the plan prescribes and to check the ingress before they are reopened, because the operator's read-only cross-check saw it pointing at a local port on which nothing listens. Items (1) and (2) therefore stay open past the start of the redeploy, which departs from the plan's rule that every gate closes first; the orchestrator accepted this for the window because the listener is loopback-only, intake is paused and the tunnel and UI backend stay closed until the owner has done both. | owner; departure accepted by the orchestrator |
| G9 | The live toleration is read back immediately before the start step and again before the first execution; the durable addon configuration of #196 is rolled out later as its own step. The owner was told in session on 2026-12-04 that cluster DNS still relies on the live toleration and that the durable rollout is a later step. | orchestrator; owner informed 2026-12-04 |

G1, G3, G7 and G10 are satisfied as the plan defines them, as reported by the operator's read-only checks on 2026-12-05 (G1 from GitHub's verified state and CI result for the deploy commit at that time); G10 holds only while the conditions of plan section 6a.5 still hold at window time.

### CI runner

- #214 (a held idle guest is recovered through the existing reset path, with a
  bounded count of consecutive recoveries) is merged; its host files are not
  deployed yet and its guest files need a new baseline snapshot, which needs
  the owner's confirmation.

## Checkpoint: 2026-12-02

The decision, merge, review and operational facts below come from the supplied
BOARD1202 task report; they are not fresh live or GitHub verification. This
checkpoint supersedes conflicting current-status statements in earlier dated
checkpoints and numbered board sections, which retain the history. Existing
review, CI, deployment and owner-only gates remain in force.

### Owner decision on the fixed GLM worker route (D41)

Confirmed on 2026-12-02: the worker route stays fixed on the currently
configured GLM model. This records the owner's previously unrecorded
in-session choice of 2026-11-10, “keep the current GLM 5.3 Flash”. Selection
requires explicit, complete configuration; no quota observation is fabricated
for this route, and an attempt's route snapshot is immutable. Controller
convergence step PR06 implements this decision and may merge once this
record is on `main`, subject to the other merge gates.

### Controller convergence and follow-ups (D39/D40)

- Steps PR01–PR04 are merged as #187, #188, #189 and #190; `main` was
  `a7cd2ea` after #190. PR04 carries plan rows PR04 and PR05.
- Review found real defects in the preserved revision. The merged steps and
  the remaining steps deliberately deviate from it: typed kind/apiVersion/namespace
  evidence; a task-status reply that contradicts its receipt is `UNKNOWN`;
  a released attempt cannot be provisioned again; and write-first handle updates.
- Steps PR06–PR13 are carved, fixed after a first review found 21 blocking
  defects across PR06–PR11 and PR13, and restacked. The second review approved
  PR06–PR12; PR13's second review is pending. They merge one at a time.
- `main` will therefore be stricter than the revision running on the
  Controller guest. The guest is redeployed from `main` only after convergence.
  Once replies require the idempotency key, the Controller and MCP gateway
  must be deployed together.

The orchestrator decided these follow-ups, each in its own PR after convergence:

1. An additive guard migration for databases already at schema version 23.
2. Pinning the deployment scope of outstanding executions, starting with a
   startup and configuration fence.
3. Bounding repository verification cost before export.
4. The cancellation-versus-completion winner.
5. Store writers that do not yet wait for competing writers.
6. The record-only reconciliation tool for the 18 legacy `UNKNOWN` rows.

### CI and runner

- #191 merged the 2026-12-01 routing record.
- The CI reliability change is approved and queued for merge: one combined
  self-hosted job per run, bounded re-observation of Worker absence after the
  runner unit reaches a terminal state, and a helper that tolerates unrelated
  processes exiting during the scan. Host and guest deployment and the new
  baseline snapshot are separate live steps; the snapshot needs the owner's go.
- The #186 diagnostic is deployed on the host. Its first evidence, at
  2026-12-01 22:47:53Z, was transport status 2, meaning the guest helper itself
  failed. That cycle recovered by itself on the next tick.
- A new failure appeared twice, at 2026-12-01 12:30Z and 2026-12-02 01:43Z:
  the host refused with “release binding mismatch” and left a pending record.
  Read-back showed the guest still held with the receipt's session and
  generation, and the runner never started. Both occurrences were recovered
  through the documented clear-pending procedure and one live reset each.
- The guest journal of the second occurrence shows the admission monitor
  failing and the admission-failure latch firing between release and read-back.
  Root cause analysis and a fix are in progress.
- The redesigned minimal one-job runner driver uses typed absence, a
  write-ahead journal, no resume and one decision table. It was approved on
  first review and is queued for merge as source only. A live scratch pilot
  remains owner-gated; the earlier driver stays parked.

### Cluster DNS and recovery documentation

- The durable DNS fix, source-controlled addon tolerations for the tainted
  server node, is approved and queued. Its live rollout is a separate step.
- The frozen recovery runbook's config read-back clause is being corrected
  together with its pinned tests.

### Tooling and implementation guest

- Codex CLI and Claude Code were upgraded on the orchestrator guest and one
  other guest on 2026-12-01. The implementation guest's upgrade waits until no
  session is running there.
- The implementation guest now has 40G memory and a 110G root disk.

## Checkpoint: 2026-12-01

Historical snapshot: later source, review and operational status and the
recorded GLM decision are in the [2026-12-02 checkpoint](#checkpoint-2026-12-02).

The merge, operational and review status below comes from the supplied
orchestrator checkpoint report; it is not a fresh live or GitHub verification.
Owner decisions are dated individually below. This checkpoint supersedes
conflicting current-status and routing statements in the earlier dated
checkpoints and numbered historical board sections; those retain the history.

### Owner decisions on authority and implementation (2026-11-30)

- Fable 5.2 at medium effort is the orchestrator for the whole project and may
  decide on the owner's behalf. Routine live operational steps following an
  established or reviewed procedure no longer need per-step owner confirmation:
  record durable intent first, make one submission, read back, stop on anomaly
  and never replay UNKNOWN. The designated runtime operator and task-specific
  deployment gates still apply.
- The owner still confirms irreversible deletions of guests, snapshots,
  backups, branches and worktrees, history rewrites, visibility changes and
  release tags. Credentials and tokens remain owner-only.
- Claude Opus subagents started by the orchestrator implement, each in its
  own worktree with signed commits. The implementation guest's
  `gpt-6.2-sol`/`medium` lane is no longer the default implementer. Each write
  surface still has exactly one writer.

### Reviewer policy (owner decision, 2026-12-01)

codex-b is no longer used for reviews. Every review is a separate non-author
session on `<impl-guest>` using `gpt-6-astra` at `ultra`, fast service tier,
on an exact frozen SHA. One approving review is the gate for documentation
and for code; CI and other acceptance gates remain required. The owner also
allowed many such sessions in parallel, including as implementers for repair
work. Separate worktrees, one writer per surface, signed commit/import
requirements and non-author review still apply. This supersedes the dual-review and
B-only policies, including the two reviews previously required for Controller
convergence. Current instructions are in [AGENTS.md](../AGENTS.md#current-implementation-and-reviewer-policy)
and the [reviewer-profile guide](development/codex-reviewer-profiles.md).

### Merged source and runner state

| PR | Commit | Change / deployment boundary |
| --- | --- | --- |
| #183 | `4d3542b` | Board checkpoint. |
| #184 | `6ddee83` | D40 card-to-task mapping design. |
| #185 | `5d91d6e` | Bytes-only stat parsing in the runner identity helper. Merged source; not yet in the guest baseline. |
| #186 | `5ad422e` | Transport-status diagnostic for an inconclusive Worker probe. Deployed on the host on 2026-12-01; guest baseline unchanged. |

- The idle latch occurred a fourth and fifth time on 2026-11-30, at 01:16Z
  and 21:44Z. Both incidents recovered. The root cause is not yet proven;
  the parsing fix and transport diagnostic do not establish it.
- A new guest baseline incorporating #185 needs the owner's go. The routine
  operational delegation does not close that gate.
- The JIT scratch pilot was parked on 2026-12-01 after six review rounds,
  with nothing run live. Redesign is under way as a separate task.
- BYTECAP-TESTS stopped after 14 rounds. Its branch is kept unmerged.

### Cluster and implementation guest

- Cluster DNS was restored on 2026-11-30 by re-adding the addon toleration
  live. The durable fix is in progress; the live repair does not establish
  that the fix is durable.
- The implementation guest's root disk grew from 60G to 90G and its memory
  to 40G.

### Controller convergence and legacy UNKNOWN rows (D39/D40)

- PR01 (#187) is in CI. PR02–PR04 are approved and queued; PR06–PR13 are
  being carved.
- PR04 carries plan rows PR04+PR05 and deliberate review-fix deviations:
  typed kind/apiVersion/namespace evidence, a released attempt cannot be
  provisioned again, and write-first handle updates.
- The 18 legacy `UNKNOWN` rows have clear present-state evidence but still
  need a record-only reconciliation tool, scheduled after convergence. They
  are not settled by this checkpoint, and UNKNOWN is never permission to
  replay a mutation.
- The running Controller build remains untouched during source convergence.
  Hermes connection gates remain reviewed source, legacy-row settlement and
  checking the scope of the Controller's Proxmox token. Neither queued
  approvals nor this checkpoint establishes deployment or connection readiness.

### Outstanding gates and work

The owner's go for a new guest baseline and owner-only credential/token
decisions remain open. Controller convergence precedes the record-only legacy
reconciliation tool; the durable DNS fix and separate JIT redesign are in
progress. The idle-latch root cause remains unproven. Unresolved acceptance
and owner-only gates from earlier checkpoints remain open unless explicitly
superseded above; routine procedural operations now use the delegated authority.

## Checkpoint: 2026-11-30

Historical snapshot: later authority, routing, source and operational updates
are recorded in the [2026-12-01 checkpoint](#checkpoint-2026-12-01).

Source reference `main` at `999b222`. The live state below comes from the
orchestrator's reported read-only observations. Owner decisions and review
status come from the orchestrator's checkpoint report.

### Controller revival and deployed state (D39/D40)

- The owner-started interactive revival session on `<impl-guest>` cut over the
  Controller service, MCP gateway and UI BFF to its build at about 14:30Z on
  2026-11-10. The running binaries rebuild byte-identically from the lane's
  signed commit `08b2030` (tree `b5fe833`). The commit is absent from GitHub.
  The orchestrator preserved it in a non-published ref and a private archive
  with a SHA-256 manifest.
- The live database moved from schema 16 to 23, with migration 21 unapplied.
  The 18 legacy `UNKNOWN` rows are unchanged. The lane added four test tasks.
  The lane has been idle since 16:35Z on 2026-11-10. Its process ended when
  `<impl-guest>` rebooted on 2026-11-19.
- codex-b approved tree `b5fe833` on 2026-11-10 under the model policy in
  effect that day. The review is informative. Orchestrator import and CI did
  not occur, so the merge gate remains open.
- The read-only observations found previously unrecorded lane changes. The lane
  changed a role and created a Secret in the K3s guest. On the Controller guest
  it created principals, service tokens and a worker master key and installed
  Git. Credential values are omitted.
- K3s CoreDNS, local-path and metrics-server have been Pending since the K3s
  guest's 2026-11-13 upgrade and reboot. Worker template 3900's original disk
  was removed on 2026-11-11. The actor is unidentified, backups remain and
  the lane-derived disk is the only one left on the template.
- Of the 18 legacy `UNKNOWN` rows, five Jobs are terminal Failed without Pods,
  five Jobs are absent and all eight worker VMIDs are absent. The September PVE
  task records no longer exist. The owner decided that settlement can use only
  present-state evidence. Row-by-row settlement remains open, and `UNKNOWN`
  mutations are never replayed.
- Compared with the D40 mapping design, the deployed revival code lacks
  per-principal task ownership, lookup by submission key and rate limits.
  The Hermes connection remains gated on reviewed source, settlement of the
  legacy `UNKNOWN` rows and a check of the Controller's Proxmox token scope.

### Owner decision on source takeover (2026-11-30)

The owner directed the orchestrator to take over the revival lane's source work
and converge `main` to the deployed build in about 13 small PRs. The first,
CTL-PR01, covers R1 worker opt-in and R2b no-redirect HTTP. Each PR requires both
non-author reviews and CI on its exact head. The running build stays untouched
throughout convergence. `main` lacks migrations 20, 22 and 23, so no binary
built from `main` is deployed to the Controller guest before convergence.

### CI and runner

- The third idle latch occurred on 2026-11-26 without a preceding stop. The
  owner confirmed recovery, completed as R7 on 2026-11-29.
- PR #182 merged on 2026-11-29 at `999b222`, reducing CI to six jobs.
- The idle-latch fix restarted as PROCBYTES, scoped to bytes-only parsing of
  `/proc` names. It is in review. BYTECAP-TESTS continues.
- The owner started the JIT one-slot scratch pilot on 2026-11-30. Step 1 is
  offline and in review.

### Reviewer policy (owner decision, 2026-11-30)

Both the separate `<impl-guest>` review and the codex-b review use `gpt-6-astra`
at `ultra`, superseding the 2026-11-18 reviewer model. Implementation stays on
`gpt-6.2-sol` at `medium`. The exact-SHA review requirements and B-only entry
are documented in the [reviewer-profile guide](development/codex-reviewer-profiles.md).

### Owner queue

1. Formally end the old lane and name the Controller runtime operator and live
   verifier.
2. Decide the K3s DNS repair.
3. Decide rotation of credentials the lane read or created.
4. Decide which present-state evidence is sufficient to settle each legacy
   `UNKNOWN` row.
5. Investigate the removal of template 3900's original disk.
6. Decide whether to retire migration 21.
7. Decide the JIT pilot's queue and success targets, hosted-runner policy,
   GitHub App scope and approver.

## Checkpoint: 2026-11-21

Source reference: `main` at `cdefbe3`. The pull request list and operational
updates come from the orchestrator's checkpoint inputs. The imported tree
provides source context and the RUNNERB runbook records the plan and earlier
evidence. Live observations below are orchestrator-reported; the deployment
and recovery evidence is retained on `pve-node`. A01/C-01 remain **OPEN**.

### Merged source, 2026-11-11 to 2026-11-21 (UTC)

| PR | Task | Change |
| --- | --- | --- |
| #172 (`174be1d`) | GOPAR | Set package parallelism to four for the full CI Go test step (`go test -p 4`). The runbook records that the installed witness still logged observation gaps. |
| #173 (`6532a61`) | WSCAN | Reduced witness scan cost by avoiding unnecessary process-stat reads and using a narrow proof for terminal single-threaded processes. |
| #174 (`830468d`) | FORKFLAKE | `test(run-agent)`: the fork-chain fixture waits for every writer before removing the run directory. |
| #175 (`fc42836`) | SCANCEIL | `test(runner)`: gave the synthetic scan-cost ceiling headroom for the CI runner (500 ms). |
| #176 (`8d374f9`) | RUNNERB | Added the [main runner stack deployment runbook](runbooks/runner-main-stack-deploy.md) for the coherent host and guest installation (option B). |
| #178 (`43b8536`) | FALSEBIN | `test(sessionruntime)`: the SSH-material fixture no longer assumes `/bin/false` is a regular file (test-only; no runner change). |
| #179 (`e6530e4`) | STARTLOCK | Gave the runner startup admission check up to five seconds to acquire the lock and required fresh checks after acquisition. The earlier contention latches that led to R1–R4 on 2026-11-15 and 2026-11-16 motivated this change. |
| #177 (`8619c9b`) | WEXE | Added a shared 50 ms witness-scan budget for retrying transient executable-read `EACCES`, with process identity checked across the retry. |
| #180 (`cdefbe3`) | BYTECAP | Bounded the host's read-only admission observations in time (one shared deadline including launch and cleanup), reply size (4096 bytes) and process lifetime. The installed host `host-admission.sh` is still the pre-#180 version. |

The owner closed BYTECAP for source merge on 2026-11-20 after 20 review
rounds. BYTECAP-TESTS remains open for mutation oracles that report a kill when
a fixture breaks, default-format diagnostics that sometimes print raw records,
and the summary count. Deploying #180 requires separate owner confirmation of
each live step.

### Runner operations and CI

- **2026-11-17:** The owner confirmed the staged deployment of the main runner
  stack to the runner guest. The new baseline is `runner-filtered-16`, which
  supersedes `runner-filtered-15`. The host uses `IDLE_SECONDS=30`. This settles
  the earlier queue item on how to deliver the witness change.
- **2026-11-19:** The PVE host rebooted at about 12:19Z. At 15:46Z the resetter
  stopped the idle runner and the Worker-absence probe returned **UNKNOWN**
  once. A later read-only probe found the Worker absent. The resulting admission
  veto left the runner offline for about 37 hours. Why the resetter initiated
  the stop while the runner was clean and idle remains **OPEN**.
- **2026-11-21, R5:** The owner confirmed recovery stages A–D. The operator
  stopped the host timer, retained the veto as evidence, stopped the guest
  witness and ran a dry run, performed one live full reset to
  `runner-filtered-16`, then restarted the host timer. Subsequent cycles were
  reported clean.
- **CI:** The single self-hosted runner resets after each job, taking about
  four minutes. GitHub cancels some queued jobs with “not acquired by Runner
  ... even after multiple attempts”. Each run needs one or two `rerun --failed`
  attempts when the runner is idle. A proposal to reduce the number of jobs
  awaits the owner's decision.
- **Implementation guest:** After the host reboot, `<impl-guest>` lost DNS
  because its container configuration had no nameserver. The owner confirmed
  the DNS change. The guest later filled its root filesystem, and cleanup
  restored space within the owner's 2026-11-11 permission.

### Model policy (owner decision, 2026-11-18)

Implementation on `<impl-guest>` uses `gpt-6.2-sol` at `medium`. The separate
non-author review session on `<impl-guest>` and codex-b both use
`gpt-6.2-astra` at `ultra`. Documentation-only work needs one approving
`<impl-guest>` review. Non-trivial code needs both reviews on the same frozen
SHA. The codex-b entry stays B-only, with no account, model or effort fallback.
Quota exhaustion leaves the review gate pending. The current routing and review
instructions are in [AGENTS.md](../AGENTS.md#current-implementation-and-reviewer-policy)
and the [reviewer-profile guide](development/codex-reviewer-profiles.md).

### Owner queue

The unresolved items from the 2026-11-10 checkpoint carry forward:

1. The restricted token of 2026-11-07 expires about 80 days after that date.
   Hermes no longer receives it. Reuse it for the Controller if its role
   fits, keep it, or revoke it: an owner decision, not urgent.
2. Who verifies a live acceptance of the restored Controller.
3. Whether any client other than Hermes may create Controller tasks in
   service. The orchestrator's reading of D40 is that every task has a card
   and enters through Hermes.

Added in this checkpoint:

4. Deploy #180 to the host, with separate owner confirmation for each step.
5. Address the deferred mutation oracle, default-format diagnostic and summary
   count issues in BYTECAP-TESTS.
6. Decide the CI job-count proposal.
7. Establish the cause of the 2026-11-19 stop while the runner was clean and idle.

## Checkpoint: 2026-11-10, CI accepting runs again after a five-day outage, S0-L partial, plan re-sequenced

Updated by the orchestrator at source `main` `74ae5a3` on `agent/board-20261110`;
the merges, the ruleset finding and the witness section were brought up to
`main` `6fad4fa` at 20:45Z on 2026-11-10, and the merges and the witness
section again to `main` `0d4aed7` on 2026-11-11 (on `agent/board-20261111`).
Facts come from merged pull requests, their review records, GitHub API
read-backs and read-only host read-backs on 2026-11-10 and 2026-11-11 (UTC).
This checkpoint authorizes nothing, grants no publication approval, closes no
V3-ACC row and leaves A01/C-01 **OPEN**. Owner-run live steps are reported
from the owner's own output and the orchestrator's later read-only read-back.
The owner's
replies of 2026-11-10 are in their own
[decision record](design/w12-owner-decisions-20261110.md); the later decisions
of that day on the legacy Controller are in
[a second record](design/controller-revival-owner-decisions-20261110.md) and
[a third](design/controller-kanban-boundary-owner-decision-20261110.md).

### State

- **CI was unavailable from 2026-11-06 to 2026-11-10; the no-merge default
  stays until a run succeeds on the commit in question.** The last successful
  run before the outage is 2026-11-05T01:32Z. From 2026-11-06T00:19Z every run
  the orchestrator inspected ended in `startup_failure` with zero jobs, under a
  placeholder workflow that GitHub names `BuildFailed`; such runs could not be
  rerun. Observations from diagnostic pull request #166 (closed, never merged):
  a push to a branch that no workflow listens to also produced such a run, and
  two added one-step workflows (one self-hosted, one hosted) were never
  registered. Over the same period the API answered branch-protection and
  ruleset reads with a plan-upgrade message. **Inference, not confirmed:** the
  cause was on the account or repository side rather than in `ci.yml` or in the
  choice of runner. GitHub's internal order of evaluation is not visible, so
  this does not exclude every workflow-related cause; a move of jobs to the
  self-hosted runner is simply not an evidenced remedy. The owner reports that
  an account benefit lapsed; the orchestrator cannot read billing.
- **Recovery, as observed:** a manual dispatch of the CI workflow on `main` at
  2026-11-10T05:31:53Z was accepted as a run of the registered workflow with
  real jobs. Nothing in the repository was changed to obtain this. Branch
  protection reads still return the plan-upgrade message, so **`main` has no
  readable server-side protection** and the merge gate is procedural: each
  merge records the successful run on its exact head commit.
- **First run after recovery (`main`, `74ae5a3`):** run 42762705028. The
  hosted jobs succeeded. The self-hosted Go build, vet and test job was cut
  off at 05:35:56Z: the runner's job witness exited on an error in its scan
  of exiting processes, which stops the runner service by design. The host's
  resetter restored the guest by 05:45Z without intervention, and the
  remaining self-hosted jobs (race detector, supported packages under a
  restrictive umask, Python and provisioning contracts) then succeeded. A
  rerun of only the failed job succeeded at 06:38Z, so **the run concluded
  successfully on its second attempt and `74ae5a3` now has a CI result.**
  The interruption was an availability defect of the witness, not a test
  failure. From dispatch to the final result took 67 minutes on the single
  runner, including the interruption and the rerun.
- **Second stop, a stated cause and the ruleset (later on 2026-11-10).** In
  run 42770922983 (#165's head) nine jobs succeeded and the last one, the
  hosted `CI required result`, was not started: its annotation said that the
  job was not started because the account was locked for a billing issue.
  That is the first direct statement of a cause. It fits the outage of
  2026-11-06 as well, which the orchestrator has not shown separately. The
  owner changed the account's plan, and a dispatch at 07:42Z was accepted
  with real jobs. Since then the repository's ruleset is
  readable and enforced: `main` refuses deletion and non-fast-forward updates
  and requires the status check `CI required result`, so a pull request is
  blocked until that job succeeds on its head commit. This supersedes the
  statement above that `main` has no readable server-side protection; the
  procedural gate stays in addition. One loss: the orchestrator reran that
  single unstarted job at 07:37Z while the lock was active, and the refused
  rerun replaced the run's nine recorded successes with a `startup_failure`
  and zero jobs. A partly successful run is not rerun while runs are being
  refused.
- **Owner decision on CI runners (2026-11-10): no GitHub-hosted job remains.**
  `ci.yml` on `main` runs six light jobs on hosted runners (the 2026-10-29
  speed-up); on a private repository each start is billed as a full minute.
  The orchestrator had said it would watch that usage and did not; it cannot
  read billing. The change that routes every job to the self-hosted runner,
  with job ids and names unchanged so that the required check keeps its
  context, was approved by both reviewers on `3496ae6` and merged as #167
  (`022544e`) on 2026-11-10. The sentence above describes `main` before that
  merge. The change claims no measured saving and lengthens each run on the
  single runner.
- **Merged without any CI result (2026-11-07 to 2026-11-09):** #157, #160 and
  #161 (documentation only); #158 and #159 (token ACL checker); #162 (firewall
  window tool and two one-line script changes); #163 (tests). Each was reviewed
  on an exact commit, but a clean merge state during the outage meant that no
  check ran, not that checks passed. Between the last merge with CI
  (`2a36367`) and `74ae5a3` no Go, UI or workflow file changed; the
  non-documentation delta is seven files under `scripts/`,
  `tests/provisioning/` and `tools/provisioning/`. Compensating run on
  2026-11-10, on an exact export of `74ae5a3` on the orchestrator's coding
  guest: `scripts/run-python-contracts.py` passed every shard except two tests
  that need a Git repository, which the export was not; both passed when rerun
  inside a scratch repository holding the same tree. This is not a CI result
  and closes no gate.
- **Merged since the 2026-11-01 checkpoint:** #147 that checkpoint; #148,
  #151, #153, #155 the S0-R rehearsal records; #149, #150, #152 defects the
  rehearsal exposed (identifier forms, the per-effect workload bundle path,
  `ssh.socket` reached through `requires` and `upholds`); #156 the owner's
  decision on the S0-R merge gate; #154 the helper's live subcommands G2 and G3
  as source against fake executables; #157 the DeepSeek harness design
  (**shelved by the owner on 2026-11-08**); #158, #159 the ACL checker accepting
  the installed PVE field shapes; #160 the L1 partial receipt; #161 the plans
  for a read-only `observe` and for the template rebuild; #162 the owner-run
  firewall window tool; #163 tests pinning the A05 target guards.
- **S0-R (R0):** three verifier passes ended in REJECT. On 2026-11-04 the owner
  accepted the residual risk for the G2/G3 **source merge only**
  ([record](provisioning/s0r-owner-risk-acceptance-20261104.md)). S0-R remains
  not verifier-accepted, every open cell is carried forward with its original
  criterion, and that acceptance covers no later live stage.
- **Owner-run steps taken so far, all partial.** Each was a separately
  confirmed single step that collects evidence for a carried cell. None of them
  shows that a prerequisite earlier in the runbook order has passed.
  - **L1 (cell C01):** the owner minted the restricted identity and token on
    2026-11-07. The offline ACL check passed after #158 and #159. The
    [receipt](provisioning/s0l-l1-receipt-20261108.md) is blocked: eight items
    are unknown, and separately it has no verifier sign-off.
  - **A05:** only the refusal probe ran. The partial receipt is #164 (merged,
    `6fad4fa`).
    The installed-helper run and the verifier gate are outstanding.
  - **A33 (named firewall group window on the rehearsal guest):** four owner
    runs, none enforced. Three were refused before any change: the host's
    `iptables` alternative was the legacy backend (the documents had assumed
    nf_tables; the owner switched it and logged the intent), and then the
    nf_tables backend printed nothing for an empty rule set, which the tool
    read as malformed (fixed in #165, approved by both reviewers, merged as
    `d7cdb8d`). The
    fourth run ended **UNKNOWN**: the tool compares the bridge's hardware
    address, which changes when the first port attaches, so its identity check
    failed after the attach; the rollback and the fallback timer use the same
    check and failed the same way.
  - **Residue of the UNKNOWN run, removed on 2026-11-10:** the run left the
    window's `net0` on the rehearsal guest and that guest's firewall port on
    the rehearsal bridge. The owner confirmed the removal and ran one prepared
    block at 05:51Z: intent line, a guard that the configuration was exactly
    the recorded residue, one `pct set --delete net0`, and a read-back that
    reported `RESULT: CLEAN`. The orchestrator's own read-only read-back
    afterwards found no network device and no pending change on the guest, an
    empty bridge whose hardware address is all-zero again with the same
    interface index, the firewall disabled, no group or host firewall file
    and no window unit. This is the state found, not a trace of everything the
    run did. The marker and the evidence directory of the run are retained,
    so the next window uses a new operator directory.
- **Host firewall backend:** the host stays on the nf_tables alternative
  (owner decision of 2026-11-10).
- **The ruleset refused #165 after a successful dispatched run.** On #165's
  head commit `5dd9ca4` the dispatched run 42777206890 succeeded in every job,
  `CI required result` included, and the merge was still refused as against
  the base branch policy. That commit also carries the older check of the
  same name from the refused run 42770922983. The orchestrator closed and
  reopened #165 at 16:12Z to obtain a run of the `pull_request` event
  (42852206634). That run succeeded and the merge was then accepted; #167 and
  #164 were merged the same way. Observed rule, three cases: the ruleset
  accepts the result of a `pull_request` run on the head commit and did not
  accept a dispatched one. GitHub's reason is not established. A pull request
  therefore gets its run by being opened, or closed and reopened; no bypass
  was used.
- **Merged after the recovery:** on 2026-11-10 #165 (`d7cdb8d`), #167
  (`022544e`), #164 (`6fad4fa`) and #168 (`e297ab5`: the bridge identity fix
  with the preflight-only mode, head `af1b06e`, approved by both reviewers);
  on 2026-11-11 #169 (`bf4dd5e`, the first version of this checkpoint) and
  #170 (`0d4aed7`, the witness change below, head `f8f7ef8`). Each was
  merged on a successful `pull_request` run on its exact head commit, one at
  a time. Two of #169's five commits were first returned with changes
  requested; each finding was fixed in the following commit, which was then
  approved, and the head commit was approved.
- **Open pull requests:** #67 only (draft, shelved since 2026-10-15). Not
  yet a pull request: this update of the checkpoint.
- **The runner's job witness cut a running job five times on 2026-11-10
  and again on 2026-11-11.** In the first four the step running the Go tests
  of the job `Go build, vet and test` ended as cancelled, not failed: run
  42762705028 at 05:35Z, run 42862037406 (#167) at 17:22Z, run 42875791663
  (the push run of `022544e`) at 19:09Z and run 42875890675 (#164) at 19:28Z.
  By the step times of the GitHub API the test step was cancelled between
  159 and 171 seconds after it began in all four, about four minutes into
  the job. In each case the host's journal shows the resetter reporting the
  witness as unavailable with a recorded observation gap and treating the
  guest as dirty. That report does not mark the cut by itself: in the fourth
  case it was already present before the job started, and the resetter read
  the witness as inactive or stalled 13 seconds before the step ended as
  cancelled. The witness's own log lines exist
  for the first case only (supplied to the analysis below); for the other
  three the guest's journal was lost with the rollback, so their attribution
  to the same scan error is by likeness, not read. The resetter restored the
  guest each time, and a rerun of only the cancelled job succeeded for the
  dispatched run and the two pull request runs; the push run of `022544e`
  has not been rerun and shows a failure that is not a test failure. Between
  17:22Z and 20:33Z that job was cut in three of five attempts. Why the rate
  rose is not established; the job ran on the self-hosted runner before #167
  as well.
  - **Fifth cut, the first one read from the witness itself.** Run
    42914518248 (#169): the witness stopped at 23:55:51Z, about 168 seconds
    after the test step began, and the step ended as cancelled 12 seconds
    later; the rerun of that job succeeded. From 20:50Z the orchestrator
    kept a private copy of the witness's journal, read from the host without
    entering the guest, so these lines survived the rollback. Over the two
    boots it covers (20:41Z to 00:04Z) the witness logged nine failed scan
    attempts: seven `invalid terminal task listing` and two
    `terminal process identity changed during scan`. After eight of them it
    kept running. The ninth, a listing error, ended it: the journal has that
    one attempt line, the outer handler's repeat of the same error and the
    refusal, all within a millisecond. By the installed source a first failed
    attempt ends the scan only when one second has passed since that scan
    began. So, if the journal kept every line, the witness stopped on a single
    listing error in a scan that was a second old when the failure was
    handled, not on three failures in a row. The installed version raises the
    listing error for an empty task directory or a malformed entry name and
    does not say which; the analysis below counted empty listings and no
    malformed name in its instrumented trial. `main` has retried the empty
    case inside the scan since `f85b952`, and `f8f7ef8` does not change that
    path. This is not a cause shown for the first four cuts.
  - **Sixth cut, same reading.** Run 42931066696 (#170, the witness change's
    own pull request run; the runner executes the installed witness, not the
    one under test): the witness stopped at 01:45:37Z on 2026-11-11, about
    171 seconds after the test step began. The boot from 00:23Z logged six
    failed attempts, four listing and two identity errors, and survived five.
    The sixth has the same three lines as the fifth cut: one listing error,
    its repeat, the refusal. A listing error about 33 seconds earlier was
    survived.
  - **Observation gaps cluster at one point of the test step.** The witness
    records a gap when more than a second lies between the start of one scan
    and the completion of the next; that interval includes the half-second
    pause and scheduling, so a gap is not by itself a scan that took a
    second. Up to 02:19Z on 2026-11-11 the journal covers the test step of
    eight attempts of that job. Each has one burst of 14 to 18 gap warnings
    that begins 134 to 142 seconds after the step began and, where the step
    was not cut, ends by 175 seconds: the push run of `6fad4fa` (18), #168
    (16), the push run of `e297ab5` (18), #169's first attempt (14 before the
    stop at 168 seconds), its second attempt (18), the push run of `bf4dd5e`
    (17), #170's first attempt (14 before the stop at 171 seconds) and its
    second attempt (16). Of the 13 listing errors logged in that time, 11
    fall between 130 and 172 seconds after one of these steps began: the two
    that ended the witness, four earlier ones in the same two attempts, and
    five in three of the six steps that were not cut. Outside the bursts the
    journal shows gap warnings only singly or in pairs. Which tests run at
    that point of the step is not established. The captured boots do not
    cover the first four cuts; their test steps ended 159 to 171 seconds
    after starting (above).
  - **Analysis** (a read-only session on the implementation guest, against
    the installed files supplied by hash): the installed witness is
    `worker_identity.py` as of `3e8cd8c` and `job-witness.sh` as of `1faf05a`,
    older than `main`. Its scan raises on ordinary process teardown (an empty
    or shrinking task listing, a task leader gone from the listing). A scan
    ends the witness when its third attempt fails, or when an attempt fails
    once one second has passed since the scan began, and the runner is bound
    to it. Before #170 `main` retried the empty listing and still stopped on
    the other two observations. The analysis reproduced those with real
    process churn. It studied the first incident only and could not establish
    what ended it.
  - **Source change:** `f8f7ef8` on `agent/wittear-20261110` (base `022544e`)
    retries a change that is demonstrably teardown (every task terminal, pins
    unchanged, no new task, the leader's own record still pinned) inside the
    existing 0.5 s budget and keeps every other refusal; the failed-scan log
    line gains the attempt number and duration. Both non-author reviews
    approve that commit, with one optional remark on how the mutation count
    is worded. It is source only and it does not show that the incidents
    would have been avoided; the lines of the fifth and sixth cut point at
    the listing error, which the retry that `main` already has addresses if
    the listing was empty, not at the observations this commit adds.
    Merged as #170 (`0d4aed7`) on 2026-11-11. Nothing is installed: the
    runner still executes the older files.
  - **Not decided (owner):** how a changed witness reaches the runner. `main`
    is not a drop-in for the installed files, and the fuller W11 behaviour was
    rolled back on 2026-10-27 because it cancelled jobs. Any path ends in a
    new owner-confirmed baseline. Until then the rule stands: wait for the
    reset and a clear latch, rerun only the cancelled job, and never read a
    cancelled step as a test failure.
- **Housekeeping on 2026-11-10:** host root filesystem 90% used, review guest
  root 81%. The owner approved one retirement batch under the criteria of the
  decision record. It removed 101 clean worktrees whose branches were merged,
  with their local branches; the manifest is kept outside the repository. 34
  further entries met the criteria but were left because a process or another
  session was inside them. Remote branches, recovery refs, backups and
  sessions were not touched.

### Legacy Controller: freeze lifted (D39, owner decision of 2026-11-10)

The owner started a Codex CLI session on the implementation guest to restore
the legacy Controller, then asked the orchestrator to assess it, and decided
on three points ([record](design/controller-revival-owner-decisions-20261110.md)):
the freeze is lifted, the implementation guest keeps the root access to the
host that the owner gave it for this work, and the orchestrator decides on
the session's edits to the codex-b entry point and the review lane registry
(both kept).

- **Deployed state, read at about 07:55Z:** unchanged. The Controller service on
  LXC210 is the process started on 2026-10-04, with the same binary. Nothing
  of the revival work is in service.
- **Source state:** an uncommitted candidate on the implementation guest
  (slices R1 to R3); codex-b gave CHANGES_REQUESTED on its tree `573283a`.
  Later slices (result custody, worker authentication, cancellation) are in
  progress or not started. Nothing has been delivered to the orchestrator.
- **What did not change:** the rules for live changes, the ban on replaying
  `UNKNOWN` (the legacy database holds 18 such rows), the ban on destroying
  LXC210, and the merge gate (signed commits imported by the orchestrator,
  two non-author reviews of the exact commit, CI on the exact head).
- **Scheduling boundary:** open when D39 was recorded, decided later the same
  day (D40, next section).
- **Shared capacity:** the lane shares the implementation guest's disk and the
  codex-b quota with the orchestrator's work. That guest's root filesystem
  was 97% used at 16:08Z.

### Kanban schedules, the Controller executes (D40, owner decision of 2026-11-10)

The owner proposed keeping Kanban as the record and control of every task
while Hermes has workers created and removed through the Controller, asked
for a comparison, and agreed to the orchestrator's recommendation
([record](design/controller-kanban-boundary-owner-decision-20261110.md)).

- **Decided:** Hermes Kanban keeps what is to be done, priority, record and
  control. The Controller executes. Hermes instructs it at task level through
  the existing MCP gateway, one Controller task per card attempt. A
  Controller interface that only creates and removes workers is not adopted.
- **Four conditions:** execution state is authoritative in the Controller,
  with the card attempt's identifier as the idempotency key; the scope of the
  Controller's Proxmox token is checked and narrowed if it is too wide;
  Hermes is connected only after R1 to R5 have passed the gate and the 18
  legacy `UNKNOWN` rows are settled; the D38 worker path (`homelab-ops-mcp`,
  `homelab-run-agent`, the enrollment helper, the W12 documents) is frozen
  and preserved, nothing deleted.
- **State:** a direction. Nothing is connected and nothing was deployed. The
  Controller's token scope, the template it clones and its Kubernetes state
  have not been read by the orchestrator.
- **W12:** its remaining owner steps are on hold; the record lists each item
  as on hold, reusable or still needed. Every W12 cell keeps its recorded
  state. The four W12 documents an operator would act on carry an on-hold
  notice.
- **Template 3900 is not rebuilt** while it is unknown which template the
  Controller clones: both paths use the worker range and the template range.
- **Still to be written:** the card-to-task mapping (cancel, retry, several
  attempts, how the Hermes guest reaches the gateway, H-D3 restated), and the
  correction of the documents that describe D38's worker path as selected.

### What this stretch showed

1. Each live window attempt exposed exactly one new difference between the
   tool's fake and the real host (backend, empty output, bridge address), at
   the cost of one owner round trip each. The fakes were written from
   documentation, not from recorded host output.
2. The owner's time is the bottleneck: every live step is an owner paste of a
   command prepared by the orchestrator.
3. The merge gate was only as strong as the hosting plan: when CI stopped, a
   clean merge state hid the absence of checks.

### Re-sequenced plan (order of work; no authorization follows from it)

**Changed by D40 later on 2026-11-10.** P1 item 4 and all of P2 below are on
hold with the D38 worker path; their text is kept as the state in which they
stopped. P0, P1 items 1 to 3 and 5, and P3 stand. The order on the Controller
path, none of it authorized by this list:

1. The revival lane delivers R1 to R5 as patches on an exact base; each passes
   import as a signed commit, both non-author reviews and CI.
2. The lane proposes, row by row, how the 18 legacy `UNKNOWN` rows are settled
   from the platform's own records; the owner confirms any live step.
3. Read-only facts about the deployed Controller: the scope of its Proxmox
   token (checked offline with the ACL checker once the owner exports the
   ACL), the template it clones, and the state of its Kubernetes cluster.
4. The card-to-task mapping design, reviewed, and with it the correction of
   the documents that describe D38's worker path as selected.
5. Only then: the Hermes deployment gates and a connection, each live step
   under the owner's exact confirmation.

**P0, restore the foundation.**

1. CI on `main` first, because seven merges were unverified: done on
   2026-11-10 (above). #165, #167, #164, the bridge fix (#168), the first
   version of this checkpoint (#169) and the witness change (#170) are
   merged, one at a time on the single runner. A merge needs a successful `pull_request` run on its exact head
   commit.
2. Done on 2026-11-10: the owner removed the residue `net0` and the
   read-back is clean (above). The attached-state observations are kept in a
   private directory, and sanitized copies are test input for P1.

**P1, make the owner-run tools right before the next live run (no owner
needed).**

1. Fix the bridge identity check (interface index only) with a failing test
   first and a fake that changes the bridge address on attach. Merged as
   #168.
2. Add a read-only preflight-only mode to the window tool, and derive the
   fake's outputs from sanitized recordings of the real host. Merged in
   the same pull request. Rule from now on: no mutating window until
   a preflight-only pass is clean on the target host.
3. Write the A33 partial receipt for the UNKNOWN run and the backend finding.
4. Prepare one reviewed owner sheet per session instead of single commands:
   preflight-only, window, the read-only L1 unknowns, the helper installation
   for A05, the A31 observation.
5. Diagnose the witness scan failure that cancelled the first job after
   recovery, with a regression test before any fix; a changed witness reaches
   the runner only through a new owner-confirmed baseline. Diagnosed, and a
   source change is approved by both reviewers and merged (`f8f7ef8`, #170,
   above); the path to the runner is in the owner queue.

**P2, the critical path to the first live path (owner-gated; on hold since
D40).** The runbook
order is unchanged and no change to it is proposed: freeze L0 and pin L0b →
R0 (S0-R) → isolated S1 and S2 → S0-L (L1, L1b, L2, L3, L4, L5) → S3-a to
S3-g. Where each stands:

- **L0 and L0b:** open. The W11 item of the L0 gate is met by the owner's
  explicit acceptance of the residual on 2026-11-10, for that gate only. The
  candidate review and CI with a pin sheet and the actual W10 artifact and
  installation evidence (D15) are still required.
- **R0:** not verifier-accepted. Its re-test list is the carried cells; the
  owner-run steps above collect evidence for some of them and close none.
  S1 requires R0, so nothing after R0 starts on the strength of those steps.
- **S1, S2:** not started.
- **S0-L:** L1 partial as above; L2 needs the rebuild, whose version and
  egress inputs the owner gave on 2026-11-10 and whose Go binaries still wait
  for W10.
- **Verifier (D8):** resolved on 2026-11-01 as the Antigravity role, with the
  rule that a stage waits if the role is unavailable. Its availability and
  access grant have stayed open and it has not been exercised for W12. On
  2026-11-10 the owner delegated the naming for S0-L and S3 to the
  orchestrator, which names a non-author reviewer session on the review guest
  (the arrangement the owner designated for S0-R), one verifier per stage,
  named before the stage starts. The wait rule stands: an unavailable verifier
  blocks the stage, and a REJECT is not replaced by another verifier's
  verdict. **This remains the largest schedule risk**, because the S0-R
  verifier rejected three passes and each verified stage needs a sign-off.

Offline work that was to start before D40 and is not started now: the W10
reproducible-build prerequisite plan, the template rebuild command file, and
the read-only `observe` design. The A31 observation uses the host's local
`pvesh` (decision record).

**P3, parked until the owner reopens them (no work is spent here):** the
DeepSeek harness, #67, JIT phase 2, the pre-warmed cache idea, the
quota-handoff proposals, the Kanban "owner refused" finding, publication,
visibility and release tags.

### Owner queue

The eight items of the first version of this queue were answered on
2026-11-10 ([record](design/w12-owner-decisions-20261110.md)). What remains
with the owner:

1. Withdrawn by D40: the next owner sheet (preflight-only, the window, the
   read-only L1 unknowns, the helper installation, the A31 observation). No
   W12 step is asked of the owner while that path is on hold.
2. The restricted token of 2026-11-07 expires about 80 days after that date.
   Hermes no longer receives it. Reuse it for the Controller if its role
   fits, keep it, or revoke it: an owner decision, not urgent.
3. Who verifies a live acceptance of the restored Controller.
4. Whether any client other than Hermes may create Controller tasks in
   service. The orchestrator's reading of D40 is that every task has a card
   and enters through Hermes.
5. The implementation guest's root filesystem is 97% used. Removing finished
   job directories there is a deletion and waits for the owner's approval.
6. How the witness change reaches the runner. Options put to the owner at
   19:35Z: (A) port the narrow retry, with the empty-listing retry, onto the
   installed versions and build a new baseline from that; (B) install the
   coherent runner files of `main`, which include the behaviour rolled back
   on 2026-10-27; (C) change nothing and keep rerunning. The orchestrator
   recommends (A). Every live step needs the owner's exact confirmation.
   Added on 2026-11-11: the two cuts with witness lines read (above) failed on
   the task listing error in a slow scan. The empty-listing retry of `main`
   addresses that error if the listing was empty; both (A) and (B) carry it,
   and the narrow retry of `f8f7ef8` alone would not. Any other scan error in
   a slow scan would still end the witness under either option. No answer yet.

## Checkpoint: 2026-11-01, W12 design approved, source slices PR-C to PR-H merged

Updated by the orchestrator at source `main` `9125f6c` on `agent/board-20261101`.
Facts come from merged pull requests, their review records and fresh CI
read-backs on 2026-10-31 to 2026-11-01 (UTC). **Nothing in this checkpoint is a
live change:** no token was minted, no template was rebuilt, no host or guest
setting was changed, no enrollment ran. This checkpoint grants no publication
approval, closes no V3-ACC row and leaves A01/C-01 **OPEN**.

- **Design and decisions:** #134 the W12 production-custody and host-enrollment
  design (revision with decisions D1-D16); #136 the record of the owner's
  design-level approval of D1-D16 and of the later delegations (D8 and D11
  chosen by the orchestrator, D14 rehearsal guest creation authorized). The
  approval is design-level only: every live or destructive action still needs the
  owner's immediate exact confirmation. #132 and #133 were the previous board
  checkpoint and the routing reconciliation; #135 dropped the rejected stdio
  argument from the Hermes MCP launch templates.
- **Merged source slices (all source-only, nothing installed or run):**
  #137 `homelab-ops-mcp check-config` (value-free local readiness, no serving,
  no network, no writes); #138 the static `homelab-ops-launch` launcher and the
  root file-handling primitives in `internal/execenv`; #139 the launcher in the
  offline recipe and artifact manifest (entries unresolved); #140 the Hermes
  templates switched to the launcher and the single `ops.env` validator;
  #141 the PVE token ACL sheet and the offline `pveum` JSON checker (JSON shapes
  and privilege names are candidates until the owner's read-only I3/I4 run);
  #142 the worker template sshd skeleton and offline sanitation checker;
  #143 and #145 `homelab-worker-tools` (exec, HWT1 frame, install and check for
  the file kinds, the guest subreaper, sshd-activate, worktree and objective);
  #144 the offline `homelab-worker-enroll` store, state machine and digest pin;
  #146 the operator runbook, receipt templates and the gate table
  (`docs/runbooks/w12-*.md`).
- **Review practice:** every code slice was reviewed on an exact commit by a
  separate guest session and by codex-b, with mutation checks; fix rounds
  closed real defects (for example SHA-256 object-format preparation, a
  redirected `core.worktree` certifying the wrong directory, a launcher crash
  with non-blocking stdio, credential grammar drift between helper and guest).
- **Built and approved but not merged (held on purpose):** the helper's live
  subcommands `observe`, `enroll`, `verify`, `destroy-key` (G2, branch
  `agent/enrollg2-20261101`) and `prepare` (G3, branch
  `agent/enrollg3-20261101`, based on G2). Both have two approvals on exact
  commits and use only fake `pct`/`pvesh` executables. The design makes their
  merge depend on S0-R evidence (stdin and EOF forwarding without secret
  logging, the `pct set` task rule, subreapers, secret readback, the SSH service
  activation model), which needs the owner.
- **Operations done at the owner's request (2026-11-01):** the coding agents
  on the two coding guests were upgraded to current releases; the S0-R
  rehearsal guest and its private evidence directory were created under the
  D14 delegation (creation only: it has no network interface, was not started
  and has had nothing run on it).
- **Still open, owner-gated:** the S0-R rehearsal itself (start, network
  interface, primitives, disposal); host or cluster firewall enablement; the
  template 3900 backup and rebuild (D4); minting and using the restricted
  Proxmox token (D2); S0-L and S3; the worker containment procedure (D16,
  accepted residual: none exists); JIT phase 2 (a GitHub App for a scratch
  repository); the Kanban "owner refused" finding; the Actions-billing check.
  The host root filesystem was last read between 88% and 97% use.
- **Known flakes and environment effects:** a heavy CI job is sometimes cancelled
  by the old witness shutdown signal; the rule is to rerun the failed jobs after
  the whole run completes. On the author's host `cmd/homelab-ops-mcp` fails three
  tests and `tests/profiles` one, identically with and without these changes
  (trust-input directory permissions and a missing parser pin).

## Checkpoint: 2026-10-31, CI speed-up A-D, JIT source step, witness source merge

Updated by the orchestrator at source `main` `309c625` on
`agent/board-20261031`. Facts come from merged pull requests, their review
records and fresh CI read-backs on 2026-10-29 to 2026-10-31 (UTC); runtime
figures are the author's measurements and are **not independently reverified
in this documentation update**. This checkpoint grants no publication
approval, closes no V3-ACC row and leaves A01/C-01 **OPEN**.

- **Merged since the rename checkpoint (all source-only unless stated):**
  #124 one-job (JIT) runner registration design and source, phase 1 only
  (nothing installed, no credential created); #125 CI `scope` job (pull requests that touch only allowlisted inert
  documentation, and covered merge pushes, skip the heavy jobs; operator
  documentation under runbooks, provisioning and evals still runs the full suite); #126 history
  range hardening for the secret scan, identity check and scope job (verified
  commit IDs, replacement interpretation disabled, grafts and shallow clones
  refused,
  inherited Git variables cleared, byte-exact physical workspace comparison);
  #127 duplicate umask-022 job removed and the status-only race job moved to a
  hosted runner; #128 the light jobs (UI, secret scan, profile structure) moved
  to hosted runners with read-only tokens; #129 the Python contract tests
  sharded inside the job with a bounded, fail-closed queue that reaps every
  descendant process; #130 the reviewed witness liveness and scan-cost source
  merged as **source only, not installed** (the live runner still runs the
  pre-W11 witness; the touched documents say so); #131 the X9 composed tests no
  longer depend on a one-second wall-clock budget.
- **Measured effect:** the Python contract job went from about 19.9 minutes
  (it had been cancelled three times by its 20-minute timeout) to about 395
  seconds on the real runner. Whole-run time and hosted-minute use are not yet
  measured; the documented estimate is 7-9 hosted minutes for a full suite and
  6-8 for a light suite, and the monthly total may approach the 2,000 minute
  private-repository allowance. **Owner
  action:** check the account's Actions usage and spending limit. The
  orchestrator cannot read billing without an additional token scope, which it
  did not request.
- **Operations done at the owner's request:** the live Hermes was upgraded to
  the latest release, the `<rehearsal-guest>` copy was deleted, the agent CLIs on
  the two coding guests were upgraded, and the intermediate snapshots of the
  runner guest were retired (the retained baseline snapshot and one older
  recovery snapshot are kept).
- **Known flakes and environment effects:** a heavy job is sometimes cancelled
  by the old witness shutdown signal; the rule is to rerun the failed jobs
  after the whole run completes. The X9 tests that failed with
  `outcome_uncertain` under load are fixed by #131 (deterministic
  delay-injection reproduction; a plain CPU-contention run did not reproduce it,
  so no failure-rate claim is made). On the author's host
  `cmd/homelab-ops-mcp` fails three tests and `tests/profiles` one, identically
  with and without these changes (trust-input directory permissions and a
  missing parser pin).
- **Still open, owner-gated:** JIT phase 2 needs the owner to create a GitHub
  App limited to a scratch test repository (the orchestrator creates no
  credential); production cutover is a separate approval. The PR-E idea
  (pre-warmed Go caches in the baseline snapshot) is postponed. The
  quota-handoff rule proposals and open decisions, the Kanban "owner refused"
  finding, and the W12 restricted Proxmox token remain with the owner. The
  host root filesystem was at 97% use when last read.

## Checkpoint: 2026-10-29, project renamed to agent-homelab (owner decision)

Updated by the orchestrator on `agent/rename-20261028`. This checkpoint grants
no publication approval, closes no V3-ACC row and leaves A01/C-01 **OPEN**.

- **Decision:** the owner chose the name **agent-homelab** for the project
  because it no longer depends on a single coding CLI. This supersedes the
  older statement in the 2026-10-21 checkpoint that the `go.mod` module path is
  kept; that checkpoint is retained unchanged as history.
- **What this change does:** the Go module path and every import become
  `github.com/WilliamLi0623/agent-homelab`, and the README and SECURITY titles
  become Agent Homelab. Nothing else changes.
- **Deliberately unchanged** because changing them alters runtime behaviour or
  history: the Proxmox ownership tag value checked on workers, the hash domain
  prefix used for capacity generations, host profile and configuration names,
  the frozen V2 bootstrap stages, the public-hygiene allowlist pair, historical
  records, branch names and absolute worktree paths.
- **Done after the code merge (owner confirmed each step):** the GitHub
  repository was renamed to agent-homelab while the runner was idle after a
  completed reset, the local remote was pointed at the new address, and the
  LICENSE contributor label was changed. A read-back through the API showed the
  runner online and idle after the rename; whether it still accepts jobs is
  confirmed only by the CI of the follow-up pull request. If it does not, the
  runner needs re-registration, which needs new credentials and a separate
  owner approval.
- **Still open:** renaming the local checkout directory is not recommended
  (many worktrees and host scripts hold absolute paths) and is not planned.
- **Merge-gate note:** on the author's host, `cmd/homelab-ops-mcp` and
  `internal/opsmcp` tests fail identically with and without this change
  (trust-input directory permissions under a group-writable umask), and
  `tests/profiles` fails for a missing exact parser pin. These are environment
  effects; hosted CI is the authoritative gate for them.
- **Open branches** that still import the old module path must be rebased and
  have the same module-path replacement applied after this merges.

## Checkpoint: 2026-10-27 (later), W11 B+C live deployment rolled back by owner decision

Updated by the orchestrator at source `main` `9dfe719` on
`agent/board10-20261027`. Facts come from the host intent log and fresh
read-backs on 2026-10-27 (UTC) and are **not independently reverified in this
documentation update**. This checkpoint grants no publication approval and
closes no V3-ACC row. A01/C-01 stays **OPEN**. The checkpoint immediately
below (W11 B+C deployed) is retained unchanged as historical evidence; its
statements about the live runner are superseded by this one.

- **Decision:** after the live findings below, the owner decided to return the
  runner to its pre-W11 behaviour. The orchestrator did so without deleting
  any snapshot: old host scripts (hash-verified against the pre-W11 backup),
  old guest witness and identity files (hash-verified against the pre-W11
  snapshot), the W11 units and drop-ins moved aside in the guest, the managed
  runner service enabled again, a new baseline snapshot taken as the newest, the
  host configuration pointed at it (idle window and busy-tick limit as before
  W11). A verified pending latch (an unconfirmed managed stop with the runner
  confirmed stopped and no Worker) was cleared before the rollback under the
  owner's earlier authorization. W11 receipts and evidence are archived on the
  host; the intermediate and W11 snapshots are retained for the owner to retire.
- **Why:** under real CI (the Go build job: about 3,500 processes, load average
  21-23 on 20 cores) the witness recorded observation gaps. Pre-W11 a gap only
  marked the guest dirty; with W11 the admission monitor fails closed on the
  same gap and stops the runner, canceling the in-flight job. Measured
  contributing causes: the witness scan costs about 80 microseconds per
  process; liveness-file fsync under heavy writeback (sandbox benchmark; real
  CI IO pressure was low); CPU saturation delaying the multi-hop reader; and an
  upstream `--once` race that can assign a queued job in the boundary second
  after a job ends (the job is lost and later canceled). Source mitigations
  (fsync-free liveness files, a cheaper scan, a lower-priority runner service)
  were built and reviewed on side branches but are **not merged and not
  deployed**; whether to merge them as source only is the owner's decision.
- **Status of W11:** the source of PRs #106-#117 stays on `main` but is not
  installed on the runner. Its live acceptance is incomplete and its design has
  an unresolved tension with heavy CI; no claim of closure is made.
- **Still open after the rollback:** on the restored pre-W11 runner a heavy
  Go job was again canceled by a runner shutdown signal (the older witness
  exits under heavy CI and the runner is bound to it); the main-push CI went
  green only after a rerun of the failed job. Rerunning a canceled job after the
  whole run completes is the interim handling; no durable fix is chosen.
- **Open:** the runner-reset STUCK/dirty-busy tolerance problem that W11
  was meant to fix is back (every PR CI plus its main-push CI exceeds the
  original busy tolerance; the temporary larger tolerance is in place). A
  durable alternative (for example ephemeral runner registration, which needs
  new credentials and an owner decision) is not chosen.

## Checkpoint: 2026-10-27, X1-X9 source merged, W11 B+C deployed on the runner

Updated by the orchestrator at source `main` `f7aafb2` on
`agent/board9-20261027`. Merge, review and CI facts are reported from Git,
GitHub and the recorded reviews. The live operation facts are reported from
the host intent log and fresh read-backs made on 2026-10-26/27 (UTC); they are
**not independently reverified in this documentation update**. This checkpoint
grants no publication approval and closes no V3-ACC row. A01/C-01 stays
**OPEN** (W11 is the bounded B+C closure only). Every older checkpoint and
everything below it is retained unchanged as historical evidence.

### Reported merged PRs since #102

#105 `0bb989e` Python contracts job budget; #106 X1 trust-input pins and
identity latch; #107 X3 fenced native SSH run transport; #109 race job budget
and X2 worker slots with journal bootstrap; #110 W11b drain-one-job admission
and explicit baseline bootstrap; #112 X2 allocation; #113 W11c runner
self-update layouts and ownership binding; #114 X4 native run lifecycle; #115
W11 composed timeline; #116 X5 durable result custody and `retain_run`; #117 X9
production composed regression (`f7aafb2`). PRs #108 and #111 were closed as
superseded by #110 and #113. All merges are merge commits.

### W11 B+C live deployment (owner-authorized, UTC 2026-10-26/27)

- Host `runner-reset.sh` and `host-admission.sh` and the guest admission bundle
  (`admission.py`, `job-witness.sh`, `worker_identity.py`, four admission
  units, the runner drop-in, `admission.conf`, identity config with the runner
  UID) were installed from `main` `f7aafb2` after SHA-256 verification.
- The managed runner unit is **disabled for boot**. The witness baseline was
  re-set for the new snapshot with runner and witness stopped. The first
  W11 baseline snapshot was recorded and bootstrapped; the first acceptance job
  was assigned while a spurious admission VETO (job 0) stopped the runner. The
  first-release authority was therefore consumed. By the owner's delegated
  decision the evidence was archived (not deleted), the bootstrap receipts were
  moved aside, and a second W11 baseline snapshot was built with a **diagnostic** monitor
  wrapper, then recorded and bootstrapped. One earlier intermediate snapshot is unused because its witness identity
  config lacked the runner UID; its retirement is the owner's decision.
- Acceptance observed on the second W11 baseline snapshot: three harmless acceptance jobs
  each completed successfully with no cancellation; one generation per job;
  the host reset and released a new generation between them; a deliberately
  queued second job stayed queued and ran in the next generation. Host
  `IDLE_SECONDS`/`DIRTY_BUSY_TICKS` are back to 30/60.
- **Live finding under real CI:** the first real CI job (Go build, vet and
  test) was canceled after the witness recorded an observation gap. Synthetic
  stress in the guest reproduced a scan interval above the 1 s bound; the
  orchestrator's hypothesis (four fsyncs per witness loop on a spinning-disk
  ZFS dataset under writeback) is not yet measured. A source fix (liveness
  files written without fsync, authority files unchanged) is in progress.
- **Open:** the cause of the one spurious VETO at job assignment is not
  established (witness scan interval is about 0.54 s against a 1 s bound under
  idle, IO and CPU stress; it did not recur in three later cycles). A VETO with
  a zero counter is not reset by the host and needs a source fix. NOT-RUN items
  4-7 of the runbook list (witness stall and fault injection, concurrency
  cadence, lost-reply windows, no-sudo/egress canary) remain open, as do
  A4/unmanaged Listener and storage identity.

**We are here:** X1-X9 are merged and W11 B+C is live on the second W11 baseline snapshot.
Next: remove the diagnostic wrapper after the VETO cause is found, fix the
zero-counter VETO recovery, then W12 live stages (new restricted Proxmox token
requires the owner), and W10 manifest entries and Hermes upgrade decision.


## Checkpoint: 2026-10-21, COREGAP source packages W1-W9 merged

Updated by BOARD8 using `BOARD8-TASK.md` at source main `1f72781`,
imported without history as local baseline
`77cc8bec17555623476ddd05b72c383989ea5cbf`. The merge, review, CI, decision
and operational facts below are supplied by the orchestrator, reported as
verified against Git, GitHub and the recorded reviews, with operations
attributed to the owner's authorization and intent log. They are **not
independently reverified in this documentation update**. Dates and times for
the new evidence are UTC, 2026-10-20/21. This checkpoint claims no production
fix, deployment acceptance or release readiness and grants no publication
approval. Every older checkpoint and everything below it is retained unchanged
as historical evidence.

### Reported merged PRs

The current ledger spans **#79–#101**. Entries #79–#86 are carried forward
from the preceding checkpoint; #87–#101 extend that ledger after #86. The
orchestrator reports these as merge commits on source `main`, in first-parent
order, **not squash merges**. The imported baseline does not contain that
history for independent verification here.

- #79 `7250776` — board update
- #80 `8338ce0` — manual reset-acceptance workflow, policy checker and tests
- #81 `75e2a9f` — runbook operator notes
- #82 `d6e3893` — reset-path P1 fixes: protected-guest and mount-point refusal,
  plus witness counter-read revalidation
- #83 `d72af29` — README and documentation refresh
- #84 `f6a7c93` — acceptance-boundary tests
- #85 `a3805a1` — runbook aligned with the #82 fixes
- #86 `ca2c6af` — admission-while-dirty design proposal, documentation only
- #87 `5cb9961` — board: merged reset fixes, live reset status and open items,
  documentation only
- #88 `aa15600` — placeholder cleanup in the board/docs, documentation only
- #89 `ed7c68b` — placeholder cleanup in the board/docs, documentation only
- #90 `099a8f6` — **W8:** Hermes/ops configuration and shared-state contract
  wiring
- #91 `94207bb` — runner: the **STUCK** latch stops the managed service on
  `<runner-guest>` and keeps it stopped until the owner clears the latch
- #92 `bd5b9a0` — placeholder cleanup in the board/docs, documentation only
- #93 `44dd38b` — **W5:** numbered attempts, settlement fence and immutable
  completed-operation receipts
- #94 `91a9aec` — **W4a:** LXC worker lifecycle with journaled clone,
  configuration and boot
- #95 `dd08388` — **W1:** versioned, fully bound run request and native
  observation contract
- #96 `5f3c8dc` — runner status and recovery-contract documentation refresh
- #97 `1b5a4b5` — **W2:** result custody before worker release, with an
  unconditional lease hold
- #98 `570fd97` — **W7:** recovery admission fence using a journal-resident
  generation counter plus lock witness and one logical ops service; startup
  and maintenance fail closed, retained incomplete-transition evidence is
  refused, and fresh protected-guest mutation identities remain fenced behind
  any unresolved/**UNKNOWN** operation. Directory entries are made durable
  before the witness append, and witness capacity is bounded.
- #99 `01ace7e` — **W3:** cancellation and per-run budgets. Deployment-owned
  runtime/file-size budgets are bound into the request hash; cancellation has
  one submission under lost reply/restart. Liveness covers the whole thread
  group behind zombie leaders, child exhaustion is established by the
  authoritative subreaper, and incomplete evidence remains **UNKNOWN**.
- #100 `562a06e` — **W6:** authoritative lifecycle receipt validation.
  Missing, denied, null or partial evidence remains **UNKNOWN**, distinct
  from explicit absence. Original clone/destroy receipts are persisted;
  exact raw-key comparison prevents folded aliases from overriding canonical
  fields, and tags are required exactly where relied on.
- #101 `1f72781` — **W9:** hermetic composed first-run regression, tests and
  a migration note only. It exercises actual stdio dispatch, the real Proxmox
  HTTP adapter against a validating LXC fake and a real run-agent binary.
  Production start, settlement and protected-guest mutation fences are
  asserted closed; composition uses a separate test-only path.

### Reported review and CI evidence

For every code PR in **#93–#101**, the orchestrator reports green hosted CI
on the exact head and independent non-author **APPROVE** verdicts on that
same head from both the `<worker-guest>` reviewer and the fixed `codex-b`
reviewer, each using `gpt-6.1-sol` at **high** reasoning effort, before merge.
Several packages needed **2–4 fix rounds** before both reviewers approved:

- **W7:** the intent-crash window, directory-entry durability and escape from
  **UNKNOWN** through a fresh protected-guest mutation identity.
- **W3:** zombie thread-group leaders, self-replacing detached descendants
  and the proof-first test oracle.
- **W6:** Unicode-folded alias keys.
- **W9:** collect bypassing the journaled path.

Hosted CI also caught the requirement to register every new
`HOMELAB_OPS_MCP_*` input in the provisioning manifests, fixtures and docs.
The [preflight tests](../tests/provisioning/test_preflight.py) check that
contract; the reported local merge gate now includes `tests/provisioning`
and `tests/contracts`. These are attributed review/CI outcomes, not newly
verified receipts or a replacement for the checks required by
[AGENTS.md](../AGENTS.md). Its current implementation/reviewer policy remains
the routing authority; this checkpoint introduces no fallback or routing
change.

### Binding owner decisions and source boundaries

The orchestrator records these owner decisions of **2026-10-20** as now
implemented at **source/fake level**:

- Worker kind is **LXC**; v1 never reuses idle workers.
- A new attempt on the same card is admitted only after the previous attempt
  is **SETTLED**: terminal state confirmed and result in durable custody.
- **UNKNOWN** cannot be escaped through a new key, card, host or worker.
- Recovery generation authority is the **ops journal counter plus one
  logical ops service**.
- **STUCK** stops the runner and keeps it stopped until owner clearance.

All production fences remain **closed**: run start, settlement over the
forced-command path and protected-guest mutations. Source/fake results do
not authorize enabling any of them. Hermes Kanban retains scheduling and
execution ownership through `homelab-ops-mcp` and the forced-command
`homelab-run-agent`; the legacy Controller remains frozen under AGENTS.md.

### Evidence limits and open acceptance

**Nothing in the COREGAP source/fake evidence is live-verified here.** Real
Proxmox compatibility, token visibility, installed-service behaviour,
filesystem power-loss behaviour, a TLS composed run and recovery acceptance
remain unproven. No deployment acceptance follows from the reported merges,
reviews or hosted CI.

The [W9 migration note](migration/w9-composed-regression-2026-10-21.md)
records timestamp-only normalization with all other bytes compared. **Raw
audit-time byte determinism is not claimed:** the production audit writer
has no injectable clock. The TLS composed case was skipped in restricted
environments. The orchestrator reports local sandbox Go test failures in
four SSH/socket-dependent packages, identical on unmodified main, while
hosted CI is green. That baseline comparison remains supplied evidence,
not an independently reverified comparison in this documentation update;
those sandbox restrictions are not counted as product failures or as
passing acceptance.

### Reported operations and owner gates

On **2026-10-21**, after `<worker-guest>` ran out of space, the owner
authorized growing its root volume from **20G to 60G**, recorded in the host
intent log. The Go build cache in the job area was cleared **twice** under
owner authorization; old job directories were not touched. These are
orchestrator-supplied operational facts, not fresh probes or actions by this
documentation writer.

Owner-side open items remain: the deferred **ZFS replacement disk**;
**draft PR #67, shelved**; the decision on **PR #86's admission-while-dirty
options**; public-hygiene **P2 decisions**; and publication, repository
visibility and release tags. The `go.mod` module path is kept. The merged
STUCK stop policy does not close **A01/C-01** or choose the remaining #86
admission option. Publication, credentials, deployment and live mutations
remain subject to the exact owner gates in AGENTS.md; this record authorizes
none of them.

**We are here:** COREGAP **W1–W9 source packages are merged**, including the
W4a lifecycle slice and W9's test-only composition. Production fences remain
closed and operational acceptance remains open. Next:

1. **W10 — reproducible artifacts and Hermes launch prerequisites:**
   owner-gated.
2. **W11 — A01/C-01 admission-while-dirty closure:** awaits the owner's
   decision on the [PR #86 options](design/runner-admission-while-dirty.md).
3. **W12 — owner-run first live path:** owner-gated, with exact target and
   credential authorizations.
4. Then close the applicable **V3-ACC OPEN rows** and the **release gates**;
   source merges and green CI do not establish release readiness.

## Checkpoint: 2026-10-19, live STUCK incident, deployment and step 8 results

Updated by BOARD7B at base `1acb0fb07c4c8306cd1be4d4e1366345b6155c27`
on `agent/board7-20261019`, using `BOARD7B-TASK.md`. The preceding
BOARD7-UPDATE used base `a3805a13255b6ae3d57d713c44348bb78980e825`,
`BOARD7-TASK.md` and the independent previous-board review
`rvboard7-REVIEW.md`, addressing B1–B3 and the applicable non-blocking
corrections. The prior BOARD6 provenance was source main `30e6b90`,
imported without history at
`5af8cf4378d3166d433f0b7e4a860a7bc7640ebb`; those are historical references,
not this update's base. The preceding update checked local first-parent
merge IDs for #79–#85 against its supplied ledger; BOARD7B supplies #86.
Review/CI receipts and live results below are supplied by the orchestrator,
reported as verified against Git, GitHub and read-only probes; they are **not independently reverified here**. Earlier audit, review
and probe attributions are retained from the previous board. This checkpoint
claims no production fix, whole-project deployment acceptance or release
readiness and grants no publication approval. Every older checkpoint is
retained as historical evidence.

### Reported merged PRs

The task records these merge commits in first-parent order on source `main`.
This ledger is not exhaustive: the earlier provenance mentions #72 without
a supplied merge SHA. Topics use supplied descriptions; older entries without
a verifiable topic in this tree retain only the PR number and merge commit.

- #43 `326ebed`
- #47 `2051a68`
- #44 `f103425`
- #48 `b434817`
- #49 `36c68ca`
- #50 `6574f1b` — offline eval scorer
- #52 `5274a9d` — ops-MCP tails docs
- #51 `b131a2c` — public entry docs
- #53 `88e055e` — CI fork guard fail-closed
- #54 `67ddec6` — legacy bootstrap retired with refusal guard
- #57 `1628f8b` — key-injection fence WP-5
- #59 `7d2c35f` — flaky session operator timeout test
- #60 `e33a8b3` — worker installer retired and frozen audit disposition WP-2
- #42 `fe5e2d2` — homelab-run-agent forced-command run agent P3
- #56 `f4f58ad` — offline prerequisite contract and artifact verifier WP-7
- #58 `6b8cff9` — responses-bridge authentication and redirect refusal WP-4
- #61 `4a21bac` — ops-MCP observation of P3 records behind the start fence WP-6
- #55 `a7798bc` — hygiene checker hardened with exact allowlist
- #62 `15bd58c` — portable contributor docs WP-8
- #63 `0f72e42` — ops-MCP requires HTTPS before sending Proxmox credentials (N01)
- #64 `d96cc94` — audit redactions A10/A11/C-11/N03/A15 and legacy claims
- #65 `8465c8f` — fail-closed refusal for frozen cmd/controller and cmd/agentd with owner break-glass (N02)
- #66 `9a8ea37`
- #68 `6197c8e` — WP-10 recovery contract, coverage-only hardening after four independent reviews
- #69 `64b95a2` — BOARD3 checkpoint update
- #70 `879cd4c` — WP-1S trusted-actor CI policy and status-only aggregate
- #71 `f65ff5d` — WP-9 supported race, umask, profile and offline contract gates
- #73 `5e676a9` — CI OpenSSH prerequisite without sudo
- #74 `98f01bf` — runner snapshot reset, job witness and egress source bundle
- #75 `955c1ae` — board update recording runner hardening merges
- #76 `bf808cf` — witness sandbox exposes the runner install directory with
  `ProtectHome=read-only`; bounded shared retry for mid-exit processes
- #77 `0af320f` — witness survives real CI load: whole-scan retry, no per-scan
  subprocess, canonical path check in Python, live-thread executable lookup
  for a zombie thread-group leader with live threads, and exception type/message
  printed before refusal
- #78 `30e6b90` — regression tests for `/proc` iteration errors and the
  zombie-leader case, mutation-harness coverage and runbook wording that states
  the observed evidence
- #79 `7250776` — board update
- #80 `8338ce0` — manual reset-acceptance workflow (`workflow_dispatch`, trust
  gate and markers), policy checker and tests
- #81 `75e2a9f` — runbook operator notes
- #82 `d6e3893` — reset-path P1 fixes: host resetter refuses protected guest
  identifiers and any added mount point; witness counter read revalidates gap,
  counter, generation, observer marker and baseline, treating a changing
  observation as **DIRTY**
- #83 `d72af29` — README and documentation refresh
- #84 `f6a7c93` — acceptance-boundary tests
- #85 `a3805a1` — runbook aligned with the #82 fixes
- #86 `ca2c6af` — admission-while-dirty design proposal, documentation only

The prior task reports independent non-author **APPROVE** of the same head and
green CI for each of PRs #75–#78. BOARD7's supplied evidence separately reports
independent non-author **APPROVE** of the same head and green CI for each of
PRs #79–#85; BOARD7B supplies the same outcomes for #86. These review and
CI outcomes are attributed reports, not fresh receipt verification here.

### Merged source gates and reported CI outcomes

- **MERGED — WP-1S (PR #70):** the checked-in [CI workflow](../.github/workflows/ci.yml)
  gates workers with the repository variable `CI_TRUSTED_ACTORS`, with a policy
  checker and mutation tests. The owner selected **SELF-HOSTED** workers and
  approved the sole GitHub-hosted exception, **CI required result**: a status-only
  aggregate with no checkout, actions, secrets or repository code. The task
  reports that the first real GitHub run, with the variable unset, skipped the
  four workers and failed the aggregate closed. After the owner set the variable
  on 2026-10-16 (value not recorded), workers ran on the self-hosted runner and
  the aggregate passed. These are supplied run outcomes, not fresh probes here.
- **MERGED — WP-9 (PR #71, audit B18/C-09 source coverage):** the task reports
  one **CHANGES_REQUESTED** round for A1, a check name that over-claimed
  Store/Session race coverage, followed by **APPROVE** of exact merged head
  `5bed2db`. The source now names the check **Go race detector (ops, bridge and
  scorer packages)**. It runs the race detector for six supported packages:
  `internal/opsmcp`, `cmd/homelab-ops-mcp`, `internal/responsesbridge`,
  `cmd/responses-bridge`, `internal/evalscore` and `cmd/homelab-eval-score`.
  The same six packages run Go tests under umask `022` and `077`. Gates also
  validate Hermes template structure, run offline two-site preflight tests and
  Python contract jobs. **CI required result** now requires success from all
  eight workers: `go`, `ui`, `secrets`, `race-packages`, `race`, `profiles`,
  `python-contracts` and `umask`. Hermes validation is **structure only, NOT
  installed-resolver acceptance**. The old Store/Session race scope stays
  **deferred/unsupported**; frozen legacy tests are untouched. Review receipts
  and real CI execution are not independently verified in this imported copy.
- **Reported runner prerequisite change (2026-10-16):** the runner guest lacked
  `python3-venv`, causing the two Python jobs to fail once. The task records the
  owner's approval to install the distro package `python3-venv` on that guest;
  the failed jobs were re-run and passed, with no other runner change. This is
  supplied operational evidence, not a locally verified installation or proof
  of runner isolation. This documentation update performs no runner mutation.
- **MERGED — no-sudo workflow (PR #73):** the workflow checks OpenSSH presence
  through fixed trusted paths with newline-safe handling, without sudo or
  package installation. The policy checker rejects `sudo`, `apt`, `dpkg`,
  `snap`, `doas`, `su -c` and `pkexec` spellings. The task records three
  independent review rounds, the last **APPROVE**, and confirmation that the
  step passes on the real runner without sudo. Runner sudo had not yet been
  removed at that checkpoint; its later removal is recorded below.
- **MERGED — runner reset/egress source bundle (PR #74):** host-side snapshot
  reset uses graceful shutdown, no automatic force-stop, a pending latch and
  no replay of UNKNOWN outcomes. The root-owned job witness has durable
  gap/generation state, `Type=notify`, a watchdog and runner `BindsTo`.
  A shared Worker identity scanner checks executable path plus Listener
  parentage instead of process name; unauthenticated lineage is UNKNOWN,
  never absent, while fully terminal zombie groups count as exited. Dirty/busy
  deferral is bounded with a sticky stuck marker. The bundle includes in-guest
  nftables egress and the ordered [runbook](runbooks/runner-reset-egress.md).
  The task reports that the rendered ruleset passed `nft -c` on the PVE host:
  **check only, nothing applied**, not target-guest or packet-filter acceptance.
  Six independent review rounds fixed A1 observation continuity, A2 comm
  spoof, A3 real Worker looking absent, A5 mutation gap and A6 zombie wedge.
  The supplied final review is **APPROVE** of exact imported candidate
  `dc1fe43066e88da8504f45b2c0d308649f9cb0cd` (source label `6ecbc73`), accepting
  the documented A4 residual below. The task reports main CI green on
  `98f01bf`. At that checkpoint none of the bundle had been deployed or
  verified live. Later owner-run evidence is recorded below; **A01/C-01
  stays OPEN.**

### Reported runner hardening and live acceptance results

- **Owner-reported GitHub settings (2026-10-16/17):** the ruleset on main
  requires **CI required result**, with source **GitHub Actions**; fork pull
  request workflows are disabled; one self-hosted runner is registered for
  the repository. These settings are **unverified by the orchestrator beyond
  CI behaviour**; they do not prove required-check enforcement or isolation.
- **Historical read-only runner probe (2026-10-17, before hardening):** the guest was an
  unprivileged LXC container with one root disk on directory storage, no
  snapshots or bind mounts, and a single interface on the main bridge. It
  had no container runtime/socket or tailnet client. The runner was a
  long-lived systemd service; workspace, tool caches and shell history persisted
  between jobs. Its job account had unrestricted passwordless sudo, contrary
  to the hardening checklist. OpenSSH was already installed. No guest firewall
  rules or PVE firewall rule file for the guest were found; egress was
  unrestricted. Container unprivileged mode does not remove job-account sudo.
- **A4 residual — owner decision 2026-10-17: "not now":** unprivileged job
  code can run the unchanged Listener/Worker executables and forge a busy
  signal. The bound turns this into a loud stuck status with admission open;
  it does not authenticate service ancestry. Follow-up design: root-observed
  runner service lineage. A4 remains documented and deferred, not repaired.
- **Owner-performed live hardening:** the owner executed the confirmed steps
  on the hypervisor host, with exact commands prepared by the orchestrator.
  The runner user lost sudo; caches were cleaned; rootfs moved to ZFS with the
  old volume retained. The in-guest nftables egress filter was installed and
  verified. The clean and filtered snapshots culminated in a snapshot
  containing witness v4; this is historical evidence, distinct from the
  subsequent #82 redeploy and new `<runner-snapshot-latest>` below. The
  root-owned witness is installed and enabled; the runner has `BindsTo`
  dependencies on the witness and egress, and is enabled. Runner restarts stay disabled when
  the witness dies.
- **Four defects found only live, fixed in source:** the sandbox hid the
  install directory; exit races lost the executable link; `/proc` getdents
  returned `ENOENT` outside the per-entry handlers, with two readlink
  subprocesses per scan; a zombie thread-group leader with live threads raised
  `ValueError`. The fixes and observed evidence are recorded in the
  [runner reset/egress runbook](runbooks/runner-reset-egress.md). In the real-CI
  stress test of witness v4, main CI on `0af320f` was green, witness
  `NRestarts=0`, with no refusal. One earlier failure was caused only by the
  owner's redeploy interrupting jobs.
- **Fault-injection acceptance (2026-10-19):** the owner ran the script and
  the orchestrator reviewed the read-backs; all outcomes were as expected.
  `SIGKILL` of the witness stopped the runner; the witness restarted with a
  new process and read observation-gap (**DIRTY**). `SIGSTOP` was killed by
  the watchdog (result `watchdog`); the witness restarted **DIRTY** and the
  runner stopped. A 3 s stall followed by `SIGCONT` left the witness running
  and **DIRTY**, with the runner still active: a short stall only marks the
  guest dirty and relies on the host-side reset. Restoring the clean snapshot
  read counter 0, runner sudo denied and the egress table present. **At the
  end of those fault tests, before subsequent live-reset operation, the clean
  snapshot was restored.** These completed fault observations are distinct
  from the later runbook step 8 execution recorded below. The runbook's earlier
  pending-fault/dry-run wording describes its historical checkpoint; it does
  not reopen these results or describe the current live service.
- **Host-side reset — LIVE, owner-reported:** the owner approved enabling
  live reset on 2026-10-19 at **07:10Z**; the exact approval phrase is retained
  by the owner. The shipped service defaults to `--dry-run`; the effective
  owner-configured service now has `ExecStart --live`. The first real reset
  ran at about **07:14Z** and was reported verified OK: the guest was restored
  to the clean snapshot, the runner started and the witness was clean. This
  establishes that observed local reset only; GitHub-online status, per-job
  cleanliness and A01/C-01 acceptance are not established by that reset.
  The timer uses `OnBootSec=1min` and `OnUnitInactiveSec=1min`: after the boot
  trigger, it waits one minute after the previous run completes, rather than
  running once per wall-clock minute. The lock covers idle sampling and
  probes/reset; an overlapping `--status` refusal is expected lock behaviour,
  not evidence of a reset failure.
- **Historical unexplained dirty read:** earlier dry-run/`--status` reads
  reported dirty while in-guest read-backs showed clean. Later reads and
  dry-runs were clean, and the earlier dirty reading was not reproduced.
  Its cause remains unexplained and is a monitoring/investigation item;
  live mode has since been enabled.
- **STUCK incident (2026-10-19):** during PR CI load at about
  **10:37Z–11:42Z**, the guest was judged **DIRTY** after the witness recorded
  an observation gap. Jobs kept it busy, so the host resetter never found a
  30 s idle window. At about **11:42Z** the dirty/busy deferral counter reached
  its limit of **60**, and the resetter latched **STUCK**. Thereafter it
  refused each minute with "ask owner about closing admission"; by design it
  did not automatically stop or reset the guest. The runner kept admitting
  jobs on the dirty guest for roughly **11.5 hours**, until the owner
  intervened. The owner preserved the latch records and journal in a dated
  directory on the host, removed the latch records and ran the redeploy.
  This is the first live occurrence of the known residual "a dirty guest
  keeps admitting jobs" and the concrete motivation for the owner's decision
  on PR #86's admission options. The cause of the observation gap is not
  established.
- **DEPLOYED — #82 fixes (2026-10-19, 23:30Z–23:34Z):** the owner ran the
  redeploy script from main `d6e3893`. Subsequent read-backs established that
  the installed host resetter and guest witness scripts were byte-identical
  by SHA-256 to those on main; the resetter config selects
  `<runner-snapshot-latest>`. The timer was enabled and active in live mode;
  runner, witness and egress services were active; witness counter was **0**;
  no latch records remained. This closes the earlier "merged but not
  deployed" status for #82, following the previously reported safe abort
  while a CI job was running.
- **EXECUTED — runbook step 8 (2026-10-19, 23:36Z–23:59Z):** manual
  workflow runs 1–4 executed on main `ca2c6af`:

  - Run 1, `first`: **success**, with markers written in workspace and tool
    cache. The host journal recorded dirty/idle, then stop-runner, shutdown,
    rollback, start and "reset complete" at **23:39Z**.
  - Run 2, `second`: **success**, with both markers absent and the workspace
    empty. The host reset again at **23:42Z**.
  - Run 3, `failed-first`: **failed as designed**; the host reset at
    **23:46Z**.
  - Run 4, `cancel-first`: **cancelled through the GitHub API**. The
    guest-side worker continued running after cancellation. The resetter
    deferred each minute as dirty and busy; the counter reached **8**, below
    the limit, and it did **not force-stop** the worker. After the worker
    exited, the host reset at **23:58Z**.

  Final read-back: services active, witness counter **0**, runner idle and
  no latch records. The orchestrator verified the host journal and guest
  read-backs with read-only probes and checked GitHub run results; these are
  supplied observations, not fresh probes by this documentation writer.
  The resetter's own message states that GitHub's online state was not
  established. Scope is **one pass of each phase on one runner**; this does
  not prove per-job isolation under adversarial jobs or production readiness,
  lost-contact acceptance or required-check enforcement. **A01/C-01 remains
  OPEN.**
- **Reviewed residuals:** A4 remains deferred under the owner's "not now"
  decision. The runner user still owns its install directory and binaries;
  self-update remains enabled. Rootfs volume identity is not pinned and
  requires manual audit. Admission stays open while the guest is **DIRTY**,
  now observed live in the STUCK incident above; a reset can remain deferred
  while jobs keep the guest busy. These residuals remain open.
- **Infrastructure:** the owner detached the faulty mirror member. The ZFS
  pool used for the runner is now a single disk, with **no redundancy** until
  the owner attaches a replacement.

### Open items and owner gates

- **OPEN — A01/C-01 end-to-end acceptance:** WP-1S is merged, but
  end-to-end acceptance remains **OPEN** despite the reported hardening,
  fault-injection and step 8 results above. No production fix, whole-project
  deployment acceptance or release readiness is claimed. Read back the
  owner-reported ruleset and check source, and obtain authorized real-run evidence that
  **CI required result** enforces merging as a
  **REQUIRED** check, including absent, skipped, failed and cancelled outcomes.
  The reported aggregate passes above do not prove required-check enforcement.
  The [runner/repository hardening checklist](ci-runner-hardening.md) remains
  unverified end to end: ephemeral or reset runners, an isolated guest/account,
  a runner group limited to this repository, fork workflow restrictions and
  outside-collaborator settings. Source policy and the venv installation do not
  establish these controls. **A01/C-01 is NOT closed end to end** until the
  owner steps are verified.
- **MERGED PROPOSAL ONLY — admission while dirty:** PR #86 (`ca2c6af`)
  proposes options in `docs/design/runner-admission-while-dirty.md` to close
  admission while the guest is dirty and address STUCK policy. The supplied
  evidence reports independent **APPROVE** of the same head and green CI for
  this documentation-only proposal. The live STUCK incident above motivates
  the owner decision; no option is adopted, implemented or deployed by this
  checkpoint.
- **Public-hygiene sweep — supplied independent read-only review:** no
  credentials, keys or emails were found and no P0/P1 was reported. P2 policy
  decisions remain with the **owner**: the owner's public GitHub login in the
  Go module path, docs and one test; real guest numeric identifiers and
  snapshot labels in README, AGENTS.md, Hermes examples and the board; and
  historical session/thread identifiers in older docs. This is a reported
  sweep outcome, not proof of arbitrary-secret absence. Sanitizing AGENTS.md,
  rewriting history and visibility changes remain owner gates; this update
  changes only the newest board checkpoint and preserves older sections.
- **OPEN — dependency residual:** the pinned `PyYAML==6.0.3` install has no
  hashes. The task records this as an accepted **class-B residual** inside the
  trusted-actor gate; `--require-hashes` is a possible follow-up, not an
  implemented control or evidence of runner hardening.
- **OPEN — B18/C-09 operational acceptance and C-07/C-08/C-10:** WP-9's
  supported source gates are merged; installed Hermes resolver/launcher
  acceptance and PVE/live acceptance remain **OPEN and unverified**. The
  [frozen audit disposition](migration/frozen-audit-disposition-2026-10-14.md)
  retains legacy known-defect skips, and the [offline prerequisite contract](provisioning/prerequisites.md)
  explicitly leaves C-07 partial. Behavioural and operational acceptance for
  these items is not established by structure validation, synthetic two-site
  fixtures or the reported CI runs; this checkpoint does not close those gates.
- **OPEN — PowerShell behavioural acceptance:** legacy guards and Proxmox tests
  have never been executed in this sandbox because `pwsh` is unavailable.
  Static checks are not behavioural acceptance; those results remain unverified.
- **MERGED — WP-10 source contract; operational acceptance OPEN:** the task
  reports PR #68 merged as `6197c8e` after four independent reviews. This is
  coverage-only hardening. The checked-in [recovery contract](runbooks/noncontroller-recovery.md)
  keeps **all RC-1..RC-7 cells OPEN** and **activation blocked**; no backup,
  restore, guest access, live stop, deployment or second-site acceptance was
  performed in WP-10. These are source-contract limits, not verified live
  evidence. The merge and four review receipts are not independently verified
  in this imported copy.
- **OPEN — publishable ancestry and metadata:** original-history scans have not been done for
  this checkpoint. Original history and commit identity/signature verification
  against the real base are unavailable here; a tree hygiene pass cannot close
  this gate or authorize publication.
- **OPEN — run-start contract:** `ErrUnsupportedRunContract` remains active in
  `ForcedSSH.ValidateStart` in `internal/opsmcp/ssh.go`, so the production ops MCP
  cannot start runs. The [P3 observation contract](../cmd/homelab-ops-mcp/README.md)
  describes the remaining binding and artifact-custody gaps; source observations
  do not establish live execution, authoritative settlement or cleanup approval.
- **OPEN — whole-main audit:** the supplied independent audit2 of main
  `c0f6a8f1f77268e749e3e3b3042f41823e3df02a` returns **NOT_READY**, with no
  new P0/P1 beyond the still-open original A01/C-01 boundary. It follows the
  earlier reported **NOT_READY** verdict on `a7798bc`. Audit2's report was
  read during the earlier board update; neither it nor its probes was supplied
  for this update, and later merges do not establish
  whole-main approval. **N04 (P3)** identifies ambiguous checker-placement
  wording in [the CI guide](ci-runner-hardening.md); this update scopes the
  ordering statement to jobs that invoke the checker. **N05 (P2)** records
  an inherited race on the synchronization-channel field in the frozen
  `cmd/agentd/http_test.go` fixture (`TestHTTPMessagesRejectConcurrentRequest`),
  reproduced by the auditor on target and base. It is recorded only; the
  frozen test is untouched. This is not a newly demonstrated production race
  or an environment dismissal, and no broad legacy race pass is claimed.

**Recorded owner cleanup approval (2026-10-16):** the supplied task records
approval to clean finished implementation/review guest job scratch directories
and the Go build cache, with no evidence reports removed. Cleanup execution
and host state are not verified here; this documentation update performs no cleanup.

**Owner items outstanding:** any publication, repository visibility change
or release tag; optional PyYAML hash pinning; PR #67 (AI review gate), which
needs the owner's GitHub App credentials; the public-hygiene P2 decisions
above; the PR #86 admission-while-dirty / STUCK policy decision;
investigation/monitoring of the historical unexplained dirty read; and a
replacement disk to restore ZFS redundancy. Live-reset activation, the #82
redeploy and the scoped runbook step 8 execution are recorded as completed
above.
Publication, visibility changes and release tags remain owner gates and are
**NOT authorized by this record**. No deployment or live mutation is
authorized by this checkpoint.

### Multi-agent coordination record

On 2026-10-19 the owner reported that codex-a, codex-b and the
implementation/review guest quotas had recovered and **ordered them to be
used**. This records that order; it does not independently verify quota,
host availability, active sessions or launcher configuration. Task assignments
select the writer. The current implementation/reviewer policy in
[AGENTS.md](../AGENTS.md#current-implementation-and-reviewer-policy) remains
the routing authority, including account, model, effort and failure rules;
this checkpoint defines no replacement policy or account fallback. Independent
review must be non-author and in a separate session.

**Documentation reconciliation remains open:** the
[reviewer-profile guide](development/codex-reviewer-profiles.md) calls its
October 8 routing historical and points to this checkpoint, while AGENTS.md
retains the current implementation/reviewer policy. The previous board's
model-specific restatement is superseded by the authority reference above.
The owner/orchestrator must reconcile the conflicting guidance; quota
recovery alone does not authorize restoring an older fallback or demonstrate
updated helper configuration. Claude remains the main planner/orchestrator
and board carrier as recorded. The existing agent-board table is retained
unchanged; its merge-authority note records the supplied 2026-10-14
coordination update without altering older rows.

## Current checkpoint: 2026-10-13, no-Controller scheduler direction (D38)

The owner selected the no-Controller scheme on 2026-10-12/13 and delegated gate O1 to
the dispatcher on 2026-10-13. This records the decision and lane dispositions; it does
not authorize deployment, credentials, guest changes or the remaining owner gates.
The scheduler plan is the dispatcher handoff `scheduler-plan-b-20261013` (working
input, not yet a repository document). WP1 capability evidence is recorded on
`agent/wp1-hermes-kanban-20261012` at `9f4620e0c712ece884d47e34c9ea513cf917da2e`
(`docs/migration/hermes-kanban-capability-2026-10-12.md`).
Its source findings support the design; the installed CLI bootstrap issue remains
unresolved and runtime capability is not claimed here.

| Lane | O1 disposition | Preserved state |
| --- | --- | --- |
| release/replay (`agent/fix-release-replay-20261009`) | Keep through current round r11 and one independent review, then freeze regardless of verdict | Record open findings; Controller-only executor/orchestrator/store work stays unmerged; reusable `internal/capacity` hardening remains available to P2 |
| API/auth (`agent/fix-api-auth-20261009`) | Finish running round cw-api2, then freeze | Reusable MCP reply bounding/redirect refusal remains available to P2; Controller-only remainder stays unmerged |
| Store completion (`agent/fix-store-completion-20261009`) | Finish running round cw-store2, then freeze | Controller SQLite work preserved, not merged |
| P18 failure injection (`agent/fix-p18-defects-20261009`) | Freeze; do not restart | Controller orchestration tests and open findings preserved |
| Attempt-settlement, Controller-auth and R5-A2-f designs | Freeze | Controller design records preserved |
| UI/CI (`agent/fix-ui-ci-scripts-20261009`) | Freeze as-is; functionally closed but final review remains open | Keep CI race-matrix change as reference for the CI owner |
| Migrations 20/21 | Remain source-only on the release branch | Never applied; irrelevant unless the Controller is revived |
| LXC210, VM101 and persistent Sessions 4000+ | Leave untouched; Controller accepts no new tasks | Nothing is destroyed; preserve code and resources |
| Old Plan A and WP2-WP5 | Superseded by the no-Controller plan | WP1 capability document remains input to P1/P1b |

The Hermes scheduler direction assigns task decomposition, harness/resource choice,
instance lifecycle decisions and scheduling to Hermes Kanban and its profiles. The
platform-side runner and Proxmox restrictions enforce allowed actions. Existing
Controller lanes are frozen as above; this decision does not assert that the new
platform is implemented or deployed.

## Current checkpoint: 2026-10-12, codex-a orchestration and review gates

The owner assigned codex-a to orchestrate the homelab engineering lanes formerly coordinated by
Claude. This checkpoint supersedes older orchestrator assignments below. Board carrier:
`agent/codex-a-board-20261011`, created from published `0978f6a` and advanced to
`origin/main` `02c30bc` before this checkpoint.
Only codex-a writes this board. On October 12 the owner explicitly authorized transfer of
implementation to fresh Codex workers. The eight prior Claude CLI writers are stopped with their sessions
and worktrees retained; their write leases are revoked. Release/replay, execution safety and Session
runtime have one fresh Codex writer each; remaining lanes await dispatch. Independent non-author
code review uses the fixed Codex reviewer workflow. The owner authorized ordinary lane
integration, identity-checked pushes, hosted CI and merge commits after independent exact-HEAD
APPROVE. Production changes, credential use and architectural decisions remain owner-only.
Guest `<hermes-guest>`, Hermes, cloudflared and Cloudflare are outside this assignment.

- **Fresh repository evidence:** fetched `origin/main` is `02c30bc`. Board PR #36
  (`8044522`, merge `ee3a530`) and P30 minor documentation PR #37 (`005ddea`, merge `69d1e90`)
  passed independent exact-SHA APPROVE, noreply identity, local signatures, GitHub Verified
  read-back and hosted CI before merge commits. PR CI runs `38197735442` and `38197935888`
  succeeded; post-merge main run `38198148780` also succeeded at `69d1e90`.
  Final checkpoint PR #38 (`d3402c6`, merge `c9d2a6a`) passed independent APPROVE and
  CI `38199702926`; post-merge main CI `38200105759` also succeeded. The PR workflows
  explicitly skipped the two deferred race jobs. Final review checkpoint PR #39 (`a24e7d6`,
  merge `02c30bc`) passed independent APPROVE and CI `38201545298`; exact-main CI
  `38201856441` succeeded with both race jobs skipped. No product-code approval or
  race acceptance follows. Draft PRs #29–32 still contain older lane heads.
- **Risk order:** release/replay, execution safety, Session runtime, API/auth, Store completion,
  P18 defects, UI/CI/scripts. Merge current main into each candidate before its final independent
  review. Shared result-consumer work needs deliberate integration and combined replay tests.
- **Release/replay:** exact immutable `28621d2` fresh review CHANGES_REQUESTED:
  Unicode-equivalent JSON keys falsely acknowledge MESSAGE/CANCEL/DESTROY, and default HTTP 307
  handling submits another DELETE under one CANCEL intent. Five previous round-6 blocker families
  pass their probes; six inherited blockers remain. The unfinished merge is preserved, not an
  approved integration. Round 7 assignment is prepared; redirect fixes also depend on API/auth
  integration. Migration 20 stays source-only.
- **Execution safety:** exact `d32e78e` review CHANGES_REQUESTED: successful commit quiescence,
  descriptor-only descendant proof, non-commit hook effects, successful commit identity and duplicate
  tool-action identity. Existing sole writer assigned native regressions, exhaustive call-site audit,
  exact-history synthetic-secret scan repair and current-main integration.
- **Session runtime:** exact `9eb1290` review CHANGES_REQUESTED: default sshd configuration
  checks do not prove the service's actual executable/configuration/options. Private native probes
  reproduce alternate startup configuration false completion. No live SSH proof is claimed.
- **API/auth:** `11ac90f` cleanly merges current main into `833ffd4`, which repaired the
  previous redirect/refusal findings. The worker stopped on quota after the signed merge;
  a corrected outgoing-range/scope registry permits its fresh independent exact-HEAD review.
  Exact `11ac90f` final review is CHANGES_REQUESTED: refused mutation redirects still permit
  retry, credential-bearing Session reads follow plaintext redirects, MCP accepts incomplete
  success envelopes, and the inherited P18 outage fixture fails its required 502 assertion.
  Ordinary full tests fail; nine race packages and a smaller MCP selection pass, while the broader
  MCP selection times out. Session read policy is assigned to its existing owner; fixes remain
  prepared, not implemented.
- **Store completion:** exact `cc777c9` review CHANGES_REQUESTED: uncertain CANCEL replay,
  raw binding REPLACE, epoch ABA, foreign completion branch, UNKNOWN publication replay.
  Code-only fixes assigned to existing writer; additive migration 21 proposal remains unapproved,
  including VMID-only conflict coverage. Cancellation depends on the release/replay protocol.
- **P18 defects:** exact `16b58e2` final review CHANGES_REQUESTED: two persistence-error
  boundaries trigger unsafe teardown, and a lost handle permits another Job POST after restart.
  Ordinary full tests pass; enabling known-defect tests still fails D1/D3/D5 and D7. D7 is now
  explicitly assigned as a release/replay dependency; the original gate is not waived. Both P1
  cases must be tested on the actual combined tree before approval. Live cells remain open.
- **UI/CI/scripts:** exact `6f7c02d` independent review CHANGES_REQUESTED: intake and
  continuation registries can clobber each other's UNKNOWN key, a later 401/403 can erase an
  unresolved identity, and attempt completion prematurely closes the task event subscription.
  Correction and separate race-CI restoration tasks are prepared and await a free Codex writer.
- **Attempt settlement design:** exact `b41fdce` fresh independent review CHANGES_REQUESTED:
  missing RELEASED handle behavior, generalized absence recovery beyond CANCEL, and a legacy census
  that misses failed-Job candidates. Earlier seven P2 fixes are substantially present. Correct design,
  then obtain independent approval and owner cancellation/settlement/enforcement decisions.
- **Worker routing transfer:** the owner explicitly authorized fresh Codex implementation workers
  on October 12, superseding the Claude-only coding route in D35 for these eight lanes.
  Prior Claude CLI writers are stopped with sessions retained, so no lane has two active writers.
  Release/replay, execution safety and Session runtime repairs are dispatched on their existing
  worktrees; API, Store, P18, UI and design follow as capacity and dependencies permit.
  The release unfinished merge and staged work are preserved for its assigned writer.
  All historical verdicts remain CHANGES_REQUESTED until a fresh independent exact-HEAD review.
  Migration 21, settlement architecture, credentials and production remain separate owner gates.
- **Backlog:** P30 minor source-accuracy corrections are merged through #37; the excluded
  integration document was left unchanged. P18 cell-label/serialization followups are prepared.
  Race CI restoration is prepared but not implemented (PR #11 remains owner-held). Controller HTTP
  authentication has an external implementation brief, route/scope matrix and test-first task
  breakdown; source is not implemented. Local policy questions remain separate from credential and
  production rollout barriers. B5/enrollment, runtime identity matrix and live V3 rows remain gated.

Historical evidence below is retained. Current main and the old `pub/main` anchor have different
roots. A fresh Git comparison finds `c673c00` in current main with the exact `06c57bf` tree:
all 269 reachable commits uniquely match by tree and subject, with identical mapped parent topology.
This establishes content/graph equivalence across the reported re-signing; it does not verify every
historical signature or authorize another rewrite. No old refs are reconnected. Further publication
must validate the current-main base, outgoing identities/signatures and hygiene. This checkpoint
does not claim deployment, account isolation, full race acceptance or V3 completion.

## Current checkpoint: 2026-10-09 16:45 UTC, WP-01B on main, B17 mitigated, reviewer codex-a, D35-D37

- **Main is at or after `2fd73eb`.** PR #23 brought the whole WP-01B line (migration 18, codexctl
  retirement S0-S3, P28 probes, H2 MCP principals) into `main`; #16 closed as merged. Hosted CI on
  `main` pushes: success at `f8418b1` and `2fd73eb`; one failure (`6c13ef8`) was the
  agentd pipe defect below. P29 therefore has hosted push evidence, but is not closed: Go 1.22 is
  untested and the race job is skipped on push (owner deferred; must be restored before final V3
  acceptance).
- **WP-01B state:** T1, T3-T5, T7 implemented and reviewed (codex-b APPROVE through `9f97439`, codex-a
  APPROVE for H2 `db029a3`); migration 18 is not applied to any live database. Still open: T6 R5-A2-f
  (trusted account fingerprint registry; design `r5a2f-account-fingerprint-design-2026-10-09.md`
  written, under review; implementation needs B5 and one owner-run interactive enrollment login)
  and the T8 owner acceptance with the real identity matrix. WP-01C/D/R/E/F stay gated behind T8.
- **B17 mitigated, not closed:** nftables table `codex_b17` on the Controller guest restricts port 18080 to
  loopback and the guest's own address (owner-confirmed, applied and verified 2026-10-09, persistent,
  rollback is `b17-firewall.sh rollback` on the Proxmox host). A 30-minute sample saw no external client.
  The Controller itself still has no request authentication; design
  `controller-request-auth-design-2026-10-09.md` (codex-a APPROVE, design only) is merged; implementation
  and its redeploy gate are not started.
- **D35 coding and review routing (owner):** all coding runs as Claude Code (Sonnet 5.5, effort high) in tmux
  on the development LXC, one sole writer per worktree, tasks and results under `_inputs/<task>/`; Muse
  services are stopped and refuse manual start; independent review runs on codex-a (owner, codex-b weekly
  quota 99% used), each run fresh, with stdin closed (a codex exec run with an open stdin hangs).
- **D36 Hermes (approved, H1-H2 done):** Hermes v0.21.6 for `dev` on `<development-guest>` and for `hermes` on guest `<hermes-guest>`
  (`hermes-ops`, privileged LXC, owner-created), GLM 5.3 Flash, SOUL.md written for both; the MCP gateway
  supports named principals with per-principal tool allowlists and read-only annotations (H2). H3 still
  needs the gateway deployment (runtime gate B8), a Hermes token (owner credential action) and closing
  the terminal-class tools on `<hermes-guest>`; H4 is blocked until `<hermes-guest>` is proven unable to reach the Controller port
  (the firewall now does this: verified).
- **D37 model routing (owner, 2026-10-09):** repo search, test runs and log analysis by subagents use
  DeepSeek V4.1 Flash at `high`; Hermes reasons with GLM 5.3 Flash at `medium`; MiMo is not adopted (2.5 and
  2.6 are 1.8-2.5x slower with no accuracy gain). DeepSeek and Muse share one provider quota window (same
  reset timestamp), GLM does not; so Muse must not take bulk work while DeepSeek subagents run. Bake-off,
  9 + 2 runs of 8 checked prompts: speed per prompt GLM and DeepSeek 36-39 s at medium/high, 60-80 s at max,
  MiMo 68-93 s at any level; accuracy equal after reading the answers (the automatic checks mis-scored the
  Chinese answers to two prompts). Max effort gave no accuracy gain.
- **Full-repository review by codex-a** (read-only, five areas, snapshot of `f8418b1`, outputs under
  `<review-output-dir>/fullrepo-f8418b1/out/`): area 01 found 6 confirmed issues (2 P1: credential-bearing
  redirects allow an https-to-http downgrade, the Responses bridge accepts foreign Host/Origin; 4 P2) fixed
  test-first on `agent/fix-api-auth-20261009` (review queued); areas 02-05 are running in order and wait for
  the 5-hour window when needed. Findings are triaged by the orchestrator; PLAUSIBLE ones are not treated as defects.
- **Defect found through a CI flake:** `internal/agentd/process.go` closed a child's stdout pipe too early, so a
  response written just before the child exited could be lost (read on a closed file); fixed with a
  deterministic regression test on `agent/flake-codexrouting-20261009` (review queued). The other flaky test
  (operator deadline) was already fixed on main; its extra coverage test is in review round 2.
- **In flight (Claude Code workers):** P18 failure-injection matrix on fakes, P30 operator documentation
  accuracy pass. No live infrastructure, no credential, no deletion in any of them.

## Checkpoint: 2026-10-09 05:10 UTC, codexctl retired on the WP-01B branch, PRs merged, B17 measured

- **Merged (merge commits, SHAs kept):** PR #19 (Hermes assessment) and PR #10 (board) into
  `main` (`ac151c3`); PR #18 (P28 residual probes, codex-b APPROVE at `25f48ec`) and PR #17
  (WP-ARCH-SIMPLIFY-01, below) into `agent/wp01b-t6-integration-20261007`, all with green hosted
  CI. PR #16 (that branch to `main`) stays an open draft: T6 trusted identity / R5-A2-f, T8 owner
  acceptance, race and the real identity matrix are not done. PRs #9 and #12-#15 are
  superseded drafts; closing them is the owner's.
- **WP-ARCH-SIMPLIFY-01 S0-S3 DONE as reviewed source evidence:** codex-b APPROVE at `40465cb`
  after five CHANGES_REQUESTED rounds (receipt validation, occurrence markers, bookkeeping
  settlement, trailing JSON, latest-receipt ordering; one procedural P1 about the S3
  authorization record was answered by the decision log). The owner confirmed deleting exactly
  `cmd/codexctl/main.go` and `main_test.go`; the client is retired and the protected REST recovery
  path plus curl runbook replace it. **P4 and G2b are NOT closed by this**: they still need real
  evidence for the Controller, MCP, SQLite and recovery paths, and live consumers of a codexctl
  binary on other machines were not inventoried. Open P3: qualify `effect_absent` in the S0 audit
  document (mutation steps stay UNKNOWN, `VERIFY_*` reopen as PENDING). Revert: `git revert cff8c6e`.
- **B17 measured, remediation not applied:** production Controller `--listen 0.0.0.0:18080`;
  Proxmox firewall disabled; guest `<legacy-ct>` rules accept; guests `<development-guest>` and `<hermes-guest>` reach the port; unauthenticated
  `GET /v1/tasks` from `<development-guest>` returned 29 tasks; write routes unauthenticated in source, not probed on the
  running service. A 30-minute read-only sample (04:06-04:36 UTC, every 2 s) saw zero established
  connections to the port. codex-a review: PARTIALLY_SUPPORTED, remediation order firewall, then
  rebinding, then Controller authentication; deployed binary identity not proven. The exact firewall
  change is pending the owner's immediate confirmation (production Controller).
- **WP-HERMES-01:** guest `<hermes-guest>` `hermes-ops` (privileged LXC, owner-created) runs Hermes v0.21.6 for
  the unprivileged user `hermes`, GLM 5.3 Flash on the shared cch key (owner has only that key), with
  an operator SOUL.md; `<development-guest>` has the development SOUL.md. Behavior test passed (refused direct
  Controller access, refused to bypass a missing gateway tool). `<hermes-guest>` still exposes terminal-class tools:
  closing them is an H3 acceptance item done with H2 (gateway read-only annotations and a Hermes
  principal, touches `internal/mcp`, now unblocked by the merge of #17 into the WP-01B branch).
  SSH keys: `<development-guest>` to `<hermes-guest>` (user `hermes`) and `<development-guest>` to the Proxmox host (root, source-address restricted,
  read-only use) are configured; no other direction is.
- Critical path unchanged: WP-01B acceptance (T6, T8) then WP-01C/D/R/E/F, then P28 T4.

## Checkpoint: 2026-10-09 03:00 UTC, Hermes decisions, Muse paused, B17

- **Owner decisions on WP-HERMES-01:** H-D1 approved and H1 executed: Hermes v0.21.6
  (commit `818c13b`) installed for `dev` in the development LXC, `hermes doctor` without
  blocking issues, model GLM 5.3 Flash on the existing cch endpoint through `key_cmd` (no
  second copy of the key), no Controller/gateway/infrastructure credential on the host.
  H-D2: GLM 5.3 Flash answered all three bake-off prompts correctly and drove one read-only
  Claude Code and one OpenCode delegation correctly; DeepSeek V4.1 Flash shares the
  exhausted cch weekly plan (HTTP 503, reset 11:39 UTC) and stays the fallback; Gemini 3.8
  Flash would need a new credential. H-D3: privileged LXC with the fixed VMID `<hermes-guest>`
  (`hermes-ops`), MCP toolset only; creation script for the PVE host is in the handover
  directory because the development LXC has no PVE credential. H-D4: the ChatGPT MCP tunnel
  retires in H5, after the H4 parallel run. Record: assessment @ `52f3963`.
- **Muse paused (D35 executed):** the two Muse lane services and the shared OpenCode
  backend are stopped, disabled and refuse manual start (drop-in
  `99-paused-d35-20261009.conf`, verified); no OpenCode session was busy or retrying.
- **Lanes:** primary `da96d8d` re-review CHANGES_REQUESTED (two P2: release and attempt
  recovery receipts are returned without full value/consistency validation, 12 negative
  probe cases); Claude Code worker `claude-impl:primary-receipts` repairs it. P28 `25f48ec`
  (approved test-only flake fix, RED reproduced with GOMAXPROCS=1 and -race) is in review;
  the lane registry allows that one existing file (backup kept, decision logged).
- **B17 SEC-CTRL-AUTH (new):** historical records put the production Controller on
  `0.0.0.0:18080` while ordinary `/v1` routes have no request authentication, so any host
  reaching that port could create, dispatch, complete, cancel or retry tasks. Historical
  evidence, not a fresh probe. Next: runtime operator reads the live listen address and
  firewall; then loopback/private binding or Controller request authentication. Hermes H4
  waits until guest `<hermes-guest>` is proven unable to reach the Controller port.

## Checkpoint: 2026-10-09, coder routing change and Hermes track

Recorded by Claude (Opus 5.5) as orchestrator, running inside the development LXC
(guest `<development-guest>`), from Git, review receipts and lane ledgers read at 02:00-02:30 UTC.
Detailed lane assignments and delegated decisions live in the handover plan
(`<handover-dir>/Plan.md`, outside the repository); this board stays the only
status record.

- Remote `main` is still `d6f398b`. Draft PR #16 on the remote is still `f09b6d6`.
- **WP-01B T5 implementation:** local `agent/wp01b-t6-integration-20261007` @
  `9f97439` adds migration 18 and operation-specific durable task expectations
  (9 commits on `f09b6d6`). codex-b APPROVE for `f09b6d6..9f97439` (receipt
  `20261008T142011Z`): build, vet, 30 packages, hygiene and rollback probes pass under
  umask 022. Not pushed; race and hosted CI not run on it; T6 trusted identity /
  R5-A2-f and T8 owner acceptance remain open.
- **WP-ARCH-SIMPLIFY-01 S0-S2** (codexctl retirement preparation, protected REST
  recovery): `agent/codexctl-recovery-prep-20261009` @ `da96d8d` on `9f97439`.
  Review of `018b27e` was CHANGES_REQUESTED; `da96d8d` carries the fixes. Its fresh
  review failed at 00:13 UTC on the codex-b usage limit (no verdict); the orchestrator
  re-requests it at 02:45 UTC. S3 deletion of `cmd/codexctl` stays gated.
- **P28-T2 residual Linux probes:** `agent/p28-linux-probes-20261009` @ `a72f0f8`.
  First queue `2a741ee` accepted after APPROVE; follow-up `12123c4` CHANGES_REQUESTED,
  fixes at `a72f0f8`; its review also hit the usage limit. The lane's request for a
  test-only synchronization fix in `internal/codexsession/manager_test.go` (inherited
  full-suite-only flake, production fence untouched) was approved and assigned.
- **D35 coder routing (owner, 2026-10-09):** Muse reached its weekly limit (provider
  reset time 2026-10-09 11:39 UTC). All coding now runs as Claude Code in tmux inside
  the development LXC; no code is written or tested on Windows. Workers use Sonnet 5.5
  (the D14 native fallback); Opus plans. The reviewer is unchanged (codex-b Sol High,
  fixed `homelab-codex-batch`). The two Muse lane services are stopped; restarting
  Muse on a lane requires the orchestrator to reassign it first, so a lane never has
  two writers.
- **D36 Hermes (PROPOSED, off the critical path):** `WP-HERMES-01`, assessment
  `docs/migration/hermes-interaction-assessment-2026-10-09.md` on branch
  `claude/hermes-codex-homelab-integration-d0d708` @ `97b3f3b`. Hermes is an
  interaction layer through the existing MCP gateway; the Controller keeps all
  authority; no Controller credential in the development LXC; pin v0.21.6. Phases
  H1-H5 wait for owner decisions H-D1 to H-D4. Critical path is unchanged:
  WP-01B acceptance -> WP-01C/D/R/E/F -> P28 T4.
- No push, merge, deployment, live PVE mutation, credential change or deletion was
  performed in this update.

## Checkpoint: 2026-10-08, owner accepted task identity contract direction

The owner confirmed the contract proposal carried by caaf2da in the current
codex-b conversation. The additive migration and durable operation-specific task
expectation direction is approved for implementation, preserving literal
schema-17. This closes the architecture-approval blocker only; implementation,
exact-SHA review, CI, installed-version verification and final acceptance remain.

Current source remains f09b6d6 on draft PR #16, with its six-job CI passing.
No new migration or expectation implementation has been written. WP-01B T5
is PARTIAL: next implement the approved contract, then close T6's trusted
identity / R5-A2-f and T8 acceptance. WP-01C/D/R/E/F follow after WP-01B;
P28 T4 bootstrap and later Session features remain behind G-LIFECYCLE.
This confirmation does not authorize PR merge, deployment, live PVE mutation,
product credential use or destruction of historical UNKNOWN operations.
See the [approved design direction](migration/wp01b-task-identity-contract-proposal-2026-10-08.md).

## Current checkpoint: 2026-10-08, Muse S1 finding reopened and repaired

Owner-authorized codex-b continuation verified Muse's e7aed48..247af73 review
against the selected integration line. One P1 survives at a607675: S1 did not
correlate task type/id/controller principal. Initial regression tests reproduced
the defect before production edits. Earlier APPROVE/green CI missed this condition;
those records below remain historical, not current T5 acceptance.

- Selected repair: `f09b6d6fadd36624c7cddc85489d62e0b9b88b54`,
  `agent/wp01b-t6-integration-20261007`, [PR #16](https://github.com/<owner>/codex-homelab/pull/16), draft/unmerged.
- Explicit task-record metadata and token principal are checked against the
  receipt; Manager correlates known worker type and numeric VMID with persisted
  issuance. Mismatch retains UNKNOWN/receipt, records a deduplicated invariant
  event, and sends no successor/replay. All five observation sites share this check.
- Local Windows build/vet/full tests-count1, focused regressions, Store event
  failure/stale/dedup controls, hygiene and signed noreply identity checks pass.
  Exact-head Gemini Standards and narrow safety-patch Spec review APPROVE;
  [Linux/race CI 37722850621](https://github.com/<owner>/codex-homelab/actions/runs/37722850621)
  completed SUCCESS, all six jobs. Actual race results: Store 686.379s,
  runtime 571.017s, admission 3.034s, account 1.062s, thread 32.366s.
  a607675's green run remains historical and missed this condition.
- **T5 is PARTIAL / operational gate CLOSED:** the accepted numeric task.id
  contract conflicts with actual source-template clone ids and composite
  cross-container move ids. The strict repair refuses these real shapes;
  positive fake tasks do not prove real clone/move compatibility. Operation-specific
  durable expectations need a reviewed specification/schema decision before implementation.
- T6's trusted identity / R5-A2-f and T8 owner acceptance remain open. WP-01C
  stays gated. Config-before-issuance, status-S1, clone recovery and config/start
  atomicity findings are already addressed on this selected line.
- The [repair response](migration/wp01b-muse-review-response-2026-10-08.md)
  is archived from PR #16; see [exact review and verification](migration/wp01b-s1-review-and-verification-2026-10-08.md)
  and the [unaccepted contract proposal](migration/wp01b-task-identity-contract-proposal-2026-10-08.md).
  The board carrier remains `claude/repo-status-audit-da0af8`; its aa6c1ef
  documentation-only CI37723074738 passed all four jobs, separate from source CI.
  No merge, deployment, live PVE mutation or product credential use occurred.

## Current checkpoint: 2026-10-08, WP-01B working lines reconciled

The owner instructed codex-b to resolve the parallel implementations. Codex-b
performs this bounded reconciliation on the existing board carrier; the carrier
remains `claude/repo-status-audit-da0af8`. Older paragraphs below are historical.

- Remote `main` remains `d6f398b155295661993d97ac8b91d4410213433d`.
- **Canonical rollup:** `a6076757d0eb202e2b2088c595577e129451d510`,
  branch `agent/wp01b-t6-integration-20261007`, standalone main-based
  [PR #16](https://github.com/<owner>/codex-homelab/pull/16), draft/unmerged.
  Source/tests/workflow are identical to reviewed checkpoint `f2d37b9`;
  the rollup adds the reconciled documentation and preserves both parent lines.
- **Parallel T5 line:** `247af73` on PR #9 is SUPERSEDED for integration.
  Its commits/reviews are retained; do not merge both implementations or
  duplicate T6. Its focused T5 APPROVE does not close the original revocation
  proof and incomplete-observation blockers, which remain present on that line.
  Its latest CI failed the Store 25-minute race-test timeout.
- **T3-T5:** implemented with original review corrections, one-shot mutation
  transport, exact issuance/receipt lineage and retryable atomic deletion tails.
  Full-range non-author Standards/Spec APPROVE plus exact correction supplements
  cover the selected implementation. Historical slice claims below are not new
  full-WP acceptance or proof that missing original RED logs were recovered.
- **T6:** lock/admission/login fencing and private fresh-Stop authority
  implemented/reviewed. R5-A2-f remains PARTIAL: trusted account fingerprint
  mapping is absent, and production thread identity admission stays closed.
- **T7:** held-VMID allocation, exact reservation prefilters and inventory
  implemented/reviewed, with Linux and hosted race evidence.
- **CI at f2d37b9:** [37715937553](https://github.com/<owner>/codex-homelab/actions/runs/37715937553)
  completed SUCCESS, all six jobs, including Store/session-service race
  partitions and the strict original-name aggregate. Board-only CI is not
  implementation CI. Schema 17 literal SQL remains unchanged.
- **Exact rollup validation:** `a607675` [CI 37719047029](https://github.com/<owner>/codex-homelab/actions/runs/37719047029)
  completed SUCCESS, all six jobs. Independent exact documentation supplement
  returned Standards and Spec/verification-integrity APPROVE. Parent confirmed
  the clean exact HEAD and identical GitHub test merge tree. Board `7960946`
  CI 37719041779 also passed its four documentation-carrier jobs.
- **T8:** source review and the CI checkpoint recorded; owner acceptance and
  the real identity matrix remain open. WP-01C is not released by this update.
- Next: complete trusted identity evidence and owner acceptance. PR #9 and
  supporting slice PRs #12-15 are retained drafts, not another integration path.
  No PR merge, deployment or destructive
  action was performed. See the [line reconciliation](migration/wp01b-line-reconciliation-2026-10-08.md).

### Historical publication/status record (2026-10-05)

Updated 2026-10-05 16:55 +08:00 by Claude (Opus 5.5), orchestrator again after codex-a's
cleanup/publication run (board carrier branch `claude/repo-status-audit-da0af8`, worktree
`.claude/worktrees/worktree-status-review-57e543`).
**Publication done.** After the owner's exact confirmation, codex-a pushed `pub/main`
`06c57bf2ea68b391c9bf4b1dc4198b7bad9f0366` atomically to remote `main` and
`codex-homelab-v3` with full-SHA leases on `2406b584aa8e5f4e8fa8fac43829967e6481f713`
(exit 0, both forced updates). A fresh pre-push bundle of both old remote tips verified.
Independent read-only read-back at 16:54 (`git ls-remote`): remote `main`,
`codex-homelab-v3` and `HEAD` are all `06c57bf`. Earlier: the owner-confirmed 32-ref /
428-commit cleanup passed full graph/content/identity validation, Windows Go
build/vet/test on 16 distinct snapshots and codex-b independent review (APPROVE), then
separately confirmed shared adoption. Hosted CI, Linux/race and runtime acceptance remain
unverified; board/GOV-CI/replay refs are not pushed; the GitHub cache request is not yet
made. Git, code and live evidence win over this file. See the
[cleanup and publication result](migration/history-cleanup-result-2026-10-05.md) and the
historical [worktree audit](migration/worktree-audit-2026-10-05.md).

State vocabulary: READY, ACTIVE, DISPATCHED, REVIEW, BLOCKED, DONE, SUPERSEDED,
ABANDONED. "ACTIVE" only when a live agent or worktree is verifiable.

## 1. Summary

The numbered sections below retain the historical board and its later
annotations. Their old milestones, routing and active-session labels are not
current assignments; the [2026-12-02 checkpoint](#checkpoint-2026-12-02)
controls where it supersedes them. Retained safety invariants still apply.

- **Product.** The V3 task control plane (P0-P30) was built and exercised with
  historical evidence in `docs/migration/`. The V3-ACC record (`4768d1b`, approved after
  three non-author review rounds, merged as `7423de4`) rates 28 of 34 rows HISTORICAL and 6 OPEN
  (P4 `codexctl` gaps, P13c Controller-dispatched Muse, P15b clean failover, P18 failure
  injection, P29 hosted CI, P30 docs); none is freshly PROVEN. No release tag.
- **Current milestone.** P28 interactive Sessions: T1 and T3 DONE, T2 partial, T4
  (persistent Session-LXC bootstrap) stopped behind the lifecycle gate G-LIFECYCLE.
- **Critical path.** G-LIFECYCLE: the R5 design is accepted, amendment A1 has two open
  P1 findings (C6, C8), the WP-01B store implementation is a stopped draft, WP-01C/D
  have not started.
- **Where the work is.** D7's 29 replay branches and 122 replayed commits are now
  sanitized, independently reviewed and adopted locally. The whole cleanup scope is
  32 refs / 428 commits. Remote `main` = `codex-homelab-v3` = local `pub/main` =
  `06c57bf` (published and read back); the board adoption base is `9bffc75`, GOV-CI is
  `45d3083` (fingerprints remapped). Replay adoption preserves separate branch histories; it does not integrate
  every replay tip into this board. No product implementation lease is active (D11
  reset). Next gates: separately confirmed board PR and GOV-CI PR/manual runs, and the
  owner's GitHub cache request.
- **Published tip is healthy.** At `a794de4` (same code as `2406b58`), Windows, Go
  1.27.0, 13:35: `go vet ./...` clean; `go test ./... -count=1` passed 23 packages and
  failed 4 only because `GOTMPDIR` pointed at a path with spaces; those 4
  (`agentd`, `codexrouting`, `muse`, `sessionruntime`) pass when rerun with the default
  temp directory, so 27/27 pass. At the carrier tip `970e667` (14:12) one full run with
  the default temp directory: `go build`, `go vet` clean, 27/27 packages pass. Earlier
  Linux container pass at `2406b58` (Go 1.24.7). UI 25 tests and build pass in codex-b's
  GOV-CI run. Not re-run here: Linux, race.
- **Cleanup result.** All 428 target commits passed identity and approved-value
  checks; 137 blob variants changed, 40 invalidated signatures removed, 72 identity
  fields remapped. Windows checks pass on 16/16 distinct snapshots. codex-b APPROVE
  covers local history cleanup only. B15 is closed for the adopted scope; B14 is
  resolved on the published branches; the GitHub cache/PR #1 cleanup remains. B16 stays closed.
  GOV-CI's earlier implementation APPROVE is handover evidence; hosted runs are
  pending. B11 allow-rules remain owner-only. Replay restored B1 values before this
  cleanup; those values are removed from the adopted target histories.

## 2. Repository reality

### 2.1 History lines

| Line | Where | Tip | Reality |
| --- | --- | --- | --- |
| Published remote | remote `main` = `d2e9c28850d6a651781e4c9df6cfc4930b8c9bca` (published clean history `06c57bf` + merge of PR #2 `89d64fb` + merge of PR #3 `d2e9c28`); remote `codex-homelab-v3` stays `06c57bf` | main tip `d2e9c28` | Both PRs merged by the orchestrator through gh with merge commits on the owner's instruction (22:00), so every adopted commit SHA is preserved (`.gitleaksignore` fingerprints name commit SHAs). Private per handover. GitHub still serves `refs/pull/1/head` (pre-cleanup) until the owner's cache request. |
| Previous published tip | pre-push bundle `publication-main-v3-20261005/remote-before-main-v3.bundle` | `2406b584aa8e5f4e8fa8fac43829967e6481f713` | First rewrite; recovery only, SHA-256 `244ca73a…5136`, `git bundle verify` OK. Never push it again. |
| Board line | `claude/repo-status-audit-da0af8` (this carrier) | adopted `9bffc758e3d82dfb06e0daf8a1150c797b0541ce` + this docs update | Unpushed; 305 commits at adoption, identity verified; descends from sanitized `pub/main`. |
| Pre-rewrite | backup bundle, `refs/old/heads/*` (41 refs) and root `main` | root `729afde` | Preserved for recovery. Never push, merge or base new work on it. Historical design/draft evidence remains available through the reviewed replay map. |

The old published tip `a887103` and its rewritten twin `b96f4e2` (same message, same
date) are the anchor for the replay (D7). The R5 spec exists in two variants on the
pre-rewrite line (B12): 269 lines on the working line, 913 at `69f5982`, 1109 with A1 at
`3cb0343`; the published line has 267.

### 2.2 Worktrees (18:20 recheck: four)

| Worktree | Branch @ tip | Line | Status / action |
| --- | --- | --- | --- |
| root checkout | `main` @ `729afde` | pre-rewrite (V2-era) | Retained; not a write surface. Never use as a base or rewrite it as published main. Preserve quarantined/untracked material. |
| `.claude/worktrees/worktree-status-review-57e543` | `claude/repo-status-audit-da0af8` @ `9abbef9` + this docs update | sanitized board, descends from published `06c57bf` | Clean at 16:52; Claude (orchestrator) owns board and integration. |
| `.worktrees/codex-b-gov-ci-20261005b` | `agent/codex-b-gov-ci-20261005b` @ `45d3083` | sanitized, descends from published `06c57bf` | Clean; GOV-CI-FP remap committed by codex-b and verified by the orchestrator 17:01; hosted CI pending. |
| `.claude/worktrees/wp01a-a2-20261005` | `claude/wp01a-a2-20261005` @ `b4982ce` | sanitized, from board `37e6273` | Created 18:00 by the orchestrator for A2 (author Claude); clean; read-only review target |

Retired worktrees `worktree-check-multi-agent-plan-fbe9bf`,
`codex-homelab-claude` and `muse-v3acc-20261005b` and their four retired local
branches are absent. The shared repository now has 33 local heads: the three
worktree branches, `pub/main` and 29 reviewed `replay/*` refs. All 41 old refs and
origin tracking refs are unchanged. The isolated cleaned clone and all backups
remain available outside the repository.

### 2.3 Desktop sessions

The owner handover reports ten stale or duplicate sessions archived. This app's
available session list shows the successor chat and no competing homelab chat.
That is a visibility check, not an independent archive-history audit. B16 is closed;
no additional session or worktree deletion is authorized here.

### 2.4 Backup

`../codex-homelab-backup-20261005` relative to the repository root (sibling directory):
`all-refs.bundle` (41 branch tips, `git bundle verify` OK at 13:30), one `.patch`,
`.status.txt`, `.untracked.lst` and `.untracked.tar` per formerly dirty tree, the 1.4 GB
`v3-artifacts/`, and two old binaries. The WP-01B store draft exists only here
(`codex-homelab-sol-wp01b-20261005.patch` and `.untracked.tar` over `b505cba`). Restore a
branch with `git fetch <backup>/all-refs.bundle refs/heads/<name>:refs/heads/<name>`.
Never delete or move it without the owner's immediate confirmation. Preserve all
41 `refs/old/heads/*` refs; cleanup approval does not authorize deleting them.

Handover preservation: `replay-handover-20261005-codex-a/` inside that same backup
directory contains the replay clone, replay map/script, cleanup rules and supporting
map. All 538 copied files match source SHA-256 hashes; the copy passes
`git fsck --full --no-reflogs`. The original bundle also passes `git bundle verify`.
These contain sensitive history and remain outside the repository. They are local
recovery artifacts, not the fresh remote-tip bundle required before force-push.
Temporary originals were not changed or deleted. Additional evidence in that same
external directory includes immutable input/output maps, Windows logs, codex-b's
review, `sanitized-32-refs.bundle` and `shared-adoption-20261005/`. The adopted bundle
verifies with SHA-256 `e3b5bfeaee35ab121914cab12d42b6370222459ed9f52fac6992eae07b16ab3e`.
The source GOV-CI fixture and both worktree indexes were backed up before adoption.

## 3. Overall plan and progress

### 3.1 How the plans fit together

After several rounds of correction the plan is four stacked layers; later layers do not
restart earlier ones.

1. **V3 base plan P0-P30** (`deploy/bootstrap/v3/Invoke-V3Migration.ps1 -ShowPlan`) with
   the 2026-10-01 reconciliation overlay
   ([v3-reconciled-execution](superpowers/plans/2026-10-01-v3-reconciled-execution.md)):
   GLM replaces MiMo, VMID ranges, privileged workers, no destroy of VM101/LXC210.
2. **P28 Session control plane T1-T14**
   ([plan](superpowers/plans/2026-09-30-p28-linux-multi-backend-codex-session-control-plane.md),
   [spec](superpowers/specs/2026-09-30-p28-linux-multi-backend-codex-session-control-plane-design.md)).
   "P28 security audit" in layer 1 and "P28 interactive Sessions" here are different
   milestones.
3. **G-LIFECYCLE gate WP-00..WP-05**, inserted on 2026-10-04 in front of T4 because
   production Session rows are inconsistent (a DELETED binding with epoch STARTING).
   Detailed queue: `docs/execution/` on the pre-rewrite line (`9a76af9`).
4. **Governance**: GOV-SEC (hygiene), GOV-CI (hosted CI), GOV-SYNC (D7 replay), and this
   board.

### 3.2 Progress

| Layer | Step | State | Evidence / gap |
| --- | --- | --- | --- |
| V3 | P0-P3, P5-P17 except P13c and P15b (freeze V2, inventory, agentd, CC Hub, K3s, capacity, E2E, publication, Kueue) | HISTORICAL (V3-ACC) | cell references in `docs/migration/v3-acceptance-2026-10-05.md` (`4768d1b`); full matrices not re-proven |
| V3 | P13c Controller-dispatched Muse task; P15b clean OpenAI -> Muse -> GLM failover attempts | OPEN (V3-ACC) | recorded runs cover the Controller path and GLM probes, not a Muse task or a clean failover |
| V3 | G5d2 security gate before destructive reconciliation (`docs/deployment.md`) | OPEN (V3-ACC) | the P28 audit (2026-09-23) ran after the P21 destructive reconciliation (2026-09-22) |
| V3 | P4 Controller API, MCP, SQLite, codexctl | OPEN (V3-ACC) | `codexctl nodes`, `capacity` and `providers` return "Controller endpoint is not implemented" (`cmd/codexctl/main.go:121`, verified by the orchestrator) |
| V3 | P18 failure injection | OPEN (V3-ACC) | provider outage, cancellation and duplicate-effect matrix never run |
| V3 | P19-P27 (Windows bootstrap, readiness, legacy reconcile, `<legacy-ct>`/`<legacy-vm>`, runner, E2E, reboot, scale) | HISTORICAL (V3-ACC) | `docs/migration/p19..p27`; 0/1/3/5 scaling not all proven |
| V3 | P28 secret and isolation audit | HISTORICAL; residual B14 | 2026-09-23 audit; GOV-SEC 2026-10-05 |
| V3 | P29 release CI | PARTIAL: hosted runs green on the GOV-CI PR | PR #3 (`45d3083`) run 37293863209 and manual run 37293871080 passed (Linux Go 1.24.11 build/vet/test 27 packages, UI, gitleaks, hygiene, identity); negative controls rejected (PR #4, closed); workflow not yet on `main`; release still needs the other OPEN rows |
| V3 | P30 operations docs | OPEN (V3-ACC) | `docs/operations.md` exists; final pass after V3-ACC |
| P28 | T1 baseline/spec, T3 Session domain | DONE | plan ledger |
| P28 | T2 Linux feasibility probes | PARTIAL | residual probe gaps in the plan ledger |
| P28 | T4 persistent Session-LXC bootstrap | STOPPED at G-LIFECYCLE | source assembly present, production bootstrap disabled |
| P28 | T5-T14 | BLOCKED | T5, G-LIFECYCLE, B5 |
| G-LC | WP-00A/B/C reviews of deployed source | CONFLICT (B13) | Claude APPROVE vs Codex CHANGES_REQUESTED with failing probes |
| G-LC | WP-01A design R1-R5 | DONE | R5 `69f5982`, acceptance `b99a4df`; adjudication `f622f6e` on the other sub-line (B12) |
| G-LC | WP-01A amendment A1 | SUPERSEDED by A2 for C6, C8 | sanitized `591b948`; review `193c2f0`: C1, C3 closed; C6, C8 open P1. Adopted byte-identical into `claude/wp01a-a2-20261005` as `2f16b03` |
| G-LC | WP-01A amendment A2 | ACCEPTED by the owner (D29, 22:00) at `b248125` | Reviews: codex-b rounds 1-4 CHANGES_REQUESTED (fixed), Antigravity rounds 1-2 CHANGES_REQUESTED (fixed), round 3 APPROVE; Muse had no output. C8 closed; C6 closed as an append-only VMID hold log. A2 probe 0/238 (35 mutation checks), A1 probe 0/272. Evidence is design-level on a reduced fixture; WP-01D must re-run the cases on the real migration and Linux |
| G-LC | WP-01B store transitions | IN PROGRESS: T4b slice 2 APPROVE, CI green | T3a/T3b/T4a REVIEW (e7acbcd, bcb7538 APPROVE); T4b slice 1 (79d1113) APPROVE, slice 2 (d3edc28) APPROVE; CI [37602553161](https://github.com/<owner>/codex-homelab/actions/runs/37602553161) all 4 jobs passed at d3edc28; T4b remainder E5r, E5, E6 and T5-T8 pending |
| G-LC | WP-03 fake App Server, WP-03V | DONE | `babe273`; Linux revalidation `6680442` (non-author review pending) |
| G-LC | WP-04 fake PVE/clock fixtures | PARTIAL | `58c9b93` + 3 staged files in backup; `b4c99c1` SSH fixture |
| G-LC | WP-05 startup preflight, WP-05V | DONE | `4ec39ab`; verification `2804283` |
| G-LC | WP-01C reconciler, WP-01D L1-L6 tests, WP-01R review, WP-01E dry-run, WP-01F deploy | NOT STARTED | after WP-01B |
| Gov | GOV-SEC | PUBLISHED CLEAN HISTORY | All 428 adopted target commits pass approved-value and generic hygiene checks; `main`/`codex-homelab-v3` now `06c57bf`; GitHub cache/PR #1 request pending (owner) |
| Gov | GOV-CI | HOSTED RUNS GREEN; PR #3 open | `45d3083`: PR run 24 commits `origin/main..HEAD`, manual run 292 commits, both no leaks; negative controls: bad identity rejected (run 37293980769), fabricated secret rejected (run 37294261844, 26 commits, 1 leak) |
| Gov | GOV-SYNC (D7) | DONE: local adoption and main/v3 publication | 32 refs / 428 commits verified; codex-b APPROVE; 29 replay refs local only; remote read back at `06c57bf` |

**We are here:** layer 3, WP-01B store transitions. A2 is accepted (D29). T4b slice 1
(E1/E2/E3/E3s) and slice 2 (E4 observation/reconciliation) are verified and approved (`79d1113`, `d3edc28`).
Muse orchestrates. Next: T4b slice 3 (E5r definite JSON-RPC error), slice 4 (E5), slice 5 (E6/startup),
T5 cutover, T6–T8.

### 3.3 What remains, in order

1. DONE: exact local rewrite confirmation, 32-ref / 428-commit validation,
   codex-b independent APPROVE, then separately confirmed shared local adoption.
2. Next: separately confirm main/v3 publication; query exact remote tips, retain a
   fresh verified remote-tip bundle, and use atomic full-SHA leases. Complete
   codex-b's four fingerprint SHA updates before GOV-CI publication, then obtain
   separate board PR and GOV-CI PR/manual-run confirmations. The affected replay
   histories' unchanged test-token scanner finding still needs a bounded resolution.
3. A2 (C6, C8) on the replayed spec, a third exact-SHA review, owner acceptance (D29 on
   the old board). B13 adjudication in parallel; WP-04 adoption.
4. WP-01B (single writer) -> WP-01C -> WP-01D -> WP-01R review -> WP-01E dry-run ->
   WP-01F owner-approved deploy. This closes G-LIFECYCLE.
5. P28 T4/T5 -> T6 (needs B5) -> T7 Session API/UI -> T8/T9 quota UI, manual handoff ->
   T10-T13 -> T14 rollout.
6. V3-ACC and green hosted CI -> P30 docs -> release tag (owner).

## 4. Task board

| ID | Objective | State | Depends on | Next deliverable / acceptance |
| --- | --- | --- | --- | --- |
| GOV-SYNC | D7 replay and cleanup | DONE | - | 32 refs / 428 commits, 429 parent edges, 137 changed blob variants verified; Windows 16/16 snapshots pass; codex-b independent APPROVE; replay refs adopted locally. Published `06c57bf` to `main` and `codex-homelab-v3` (atomic full-SHA leases, verified pre-push bundle, read back 16:54). Replay refs are not published. |
| GOV-CI | Hosted CI | REVIEW: PR #3 open, hosted PR and manual runs green, negative controls rejected | Owner merge of PR #2 then PR #3 | Ranges: PR run gitleaks `origin/main..HEAD` 24 commits, identity 24/24; manual run (`workflow_dispatch` on the PR branch) full history 292 commits; Linux Go 1.24.11 27/27 packages, UI 6 test files. Negative-control PR #4 (fabricated values only) failed exactly at the identity step, then at gitleaks; closed unmerged; its branch `ci/negative-control-20261005` remains on the remote. Open follow-ups: recovery when force-push makes `github.event.before` unavailable; Go 1.22 untested; race not run. The replay test-token finding blocks pushing affected replay or working-line history. |
| V3-ACC | Original V3 acceptance matrices | DONE: `4768d1b` approved (codex-b, 14:38), merged into the carrier as `7423de4` | - | 34 rows: 0 PROVEN, 28 HISTORICAL, 6 OPEN (P4, P13c, P15b, P18, P29, P30) plus the G5d2 ordering gate; release gates ordered before the P30 docs pass. Three review rounds: (1) P13 understated, P15 overstated, P3/P5/P11 unspecific, P25 matrix unsourced, vocabulary; (2) P3/P5 evidence, new G5d ordering finding; (3) APPROVE with two optional wording notes. P4 verified by the orchestrator (`cmd/codexctl/main.go:121`). |
| REV-R2 | Non-author review of this round's rules and hygiene commits | DONE: round 3 APPROVE (codex-b, `552e32c..3ed65fe`, 14:10) | - | Round 1 (`a794de4..0550cf1`, codex-b): three P1s (hygiene output printed matched values; a `git grep` error reported OK; one-character email local parts unmasked), fixed in `4df1fb3`. Round 2 (`0550cf1..552e32c`): those resolved; new P1 (identity check swallowed a failed message read) and a test that inherited global commit signing; also uppercase ULA and staged-snapshot scanning. All fixed with regression cases: `scripts/test-check-scripts.sh` 15/15, also under a broken global signing config. Round 3 approved with two P2 follow-ups (ULA addresses ending in `::`; an address-extractor error read as "none found"), both fixed test-first in the next commit (suite 16/16). |
| WP-01A-A2 | Fix C6 and C8 | DONE: accepted by the owner (D29) | - | `claude/wp01a-a2-20261005` @ `4505d97` (design `b248125`); opened as a PR for merge. Next: WP-01B |
| INT-WL | Adopt the cleaned P28 working line (Session runtime code of deployed twin `f1b90b4`) into the carrier line | REVIEWED for the change set (Antigravity APPROVE, evidence file `_inputs/agy-int-review/evidence.txt`: merge resolution, one exact fingerprint, token fragments); branch pushed, no PR yet | A2 acceptance is independent; PR order #2, #3, A2, this | Branch `claude/integrate-working-line-20261005` @ `1bbd7d3`: merge of `f1b90b4` (50 commits, authors and dates preserved) with AGENTS.md, CLAUDE.md and the spec resolved to the carrier, old `.claude/` policy files and the old collaboration-setup record dropped; test token written as fragments (`697552c`); GOV-CI merged in for the ignore file; one exact gitleaks fingerprint for `29706e7` added (`1bbd7d3`, surface `.github/workflows/**` reassigned from codex-b for this one line, needs a non-author review). Verified on Windows: go build and vet clean, `go test ./... -count=1` 29 packages ok; gitleaks v8.30.1 offline over `06c57bf..HEAD` (98 commits) and full history of HEAD: no leaks; identity 105/105 noreply. Linux, race and hosted CI not run |
| B13-ADJ | Adjudicate WP-00A/B review conflict | READY (needs a verifier with PVE access, B11) | - | Re-run the deterministic probes at the deployed source; verdict per finding |
| WP-01B | Store transitions | IN PROGRESS: T4b slice 2 APPROVE; Muse orchestrating | A2 accepted (done) | Work order: [wp01b-work-order-2026-10-05.md](migration/wp01b-work-order-2026-10-05.md), branch `agent/wp01b-store-20261005` @ `d3edc28`. T1 done, T3a/T3b/T4a reviewed, T4b slice 1 (79d1113) APPROVE, T4b slice 2 (d3edc28) APPROVE. CI [37473684047](https://github.com/<owner>/codex-homelab/actions/runs/37473684047) all green at e7aed48; CI [37602553161](https://github.com/<owner>/codex-homelab/actions/runs/37602553161) at d3edc28. T4b remainder E5r, E5, E6 and T5-T8 pending. |
| WP-01C/D, R, E, F | Reconciler, L1-L6 tests, review, dry-run, deploy | BLOCKED | WP-01B, WP-04 | as in `docs/execution/TASK_QUEUE.md` (pre-rewrite) |
| P28-T2 | Residual Linux probes | READY (partial) | - | Close probe gaps in the plan ledger |
| P28-T4..T14 | Sessions | BLOCKED | G-LIFECYCLE, B5 | `/v1/sessions` stays closed; automatic switching stays disabled |
| GOV-SEC | Publication hygiene | Clean history PUBLISHED; cache request pending | Owner GitHub request | Approved-value and identity checks pass for all 428 target commits; identity re-checked at 16:55 for `2406b58..06c57bf` (263), board `06c57bf..9abbef9` (37), GOV-CI `06c57bf..6dd1375` (23); retained recovery refs excluded |

No release tag is permitted until the applicable acceptance matrix passes.

## 5. Blockers

| ID | Class | Affects | Evidence | Resolution | Owner |
| --- | --- | --- | --- | --- | --- |
| B-D38-RELEASE | preserved Controller lane | release/replay | O1 keeps current r11 plus one independent review, then freezes regardless of verdict. | Finish that review, record open findings, then freeze; retain reusable `internal/capacity` changes for P2. | Dispatcher / reviewer |
| B-D38-API | preserved Controller lane | API/auth | O1 keeps running cw-api2, then freezes; MCP reply bounding/redirect refusal is reusable by P2. | Finish that review, record open findings, preserve Controller-only remainder unmerged. | Dispatcher / reviewer |
| B-D38-STORE | preserved Controller lane | Store completion | O1 keeps running cw-store2, then freezes. | Finish that review, record open findings; preserve unmerged. | Dispatcher / reviewer |
| B-D38-P18 | preserved Controller lane | P18 failure injection | O1 freezes the lane without restarting it. | Preserve branch and review findings; owner may revive. | Dispatcher |
| B-D38-DESIGNS | preserved Controller lane | attempt-settlement, Controller-auth, R5-A2-f | O1 freezes these Controller design records. | Preserve unchanged; owner may revive. | Dispatcher |
| B-D38-UI-CI | preserved Controller lane | UI/CI | O1 freezes the lane as-is; final review is open, and the race-matrix change is reference material. | Preserve unchanged; CI owner may use the reference. | Dispatcher / CI owner |
| **B9** | history divergence | unpublished product work | 29 sanitized replay refs adopted locally with complete mapped-graph/content verification and codex-b APPROVE. | Local replay gate closed; publish only explicitly selected sanitized refs; never reconnect retained old history. | Owner / replay operator |
| **B15** | identity leak | every push | CLOSED for the 428-commit adopted scope: 72 fields remapped; full identity guard passes. Configuration is noreply. Retained recovery refs remain outside scope. | Run identity guard on every exact outgoing range; never use `--all` against the shared repo containing old refs. | Orchestrator |
| **B14** | security residual | published history, D7 | RESOLVED ON PUBLISHED BRANCHES: 137 changed blob variants; original-rule and personal identity checks return zero; codex-b independently APPROVE; `main`/`codex-homelab-v3` read back at `06c57bf`. | Old objects stay reachable on GitHub through `refs/pull/1/head` and caches until the owner's GitHub cache request. Four scanner fingerprints and unchanged replay test token are separate CI follow-ups. | Owner / replay operator |
| B12 | spec divergence | A2, WP-01B/C | R5 spec variants 269/913/1109 lines; two acceptance records (`b99a4df`, `f622f6e`). | Resolved by the D7 replay order (R5 + A1 on top of the working line), then rerun the R5 probes. | Replay operator |
| B13 | review conflict | WP-00A/B, B-03 | Claude APPROVE (`853c864`, `502cc06`) vs Codex `1d4cfb5` CHANGES_REQUESTED with failing probes (stale STOP while guest RUNNING; expired credential writer admitted). | B13-ADJ after D7. | Reviewers |
| B16 | duplicate work | coordination | CLOSED. Retired worktrees/branches are absent; owner handover reports ten sessions archived. No competing visible homelab chat in app listing. | No further cleanup. Only codex-a on this carrier writes the board. | Orchestrator |
| B4 | missing validation | release | Hosted CI is on `main` (merge `d2e9c28`); PR and manual runs were green on the GOV-CI branch. The first push-triggered run on `main` and runs on the integration PRs are pending. | Record the push run; add Linux race and Go 1.22 follow-ups. | Orchestrator |
| B5 | external dependency | P28-T6 | Codex B credential use inside the product needs owner authorization (separate from using the codex-b CLI as a development agent). | Owner approval before any use. | Owner |
| B8 | deployment gate | worker image, Controller redeploy | Provider host and Proxmox host are configuration, not source: set `CODEX_CCH_HOSTS`, `CODEX_CCH_ROUTE_BASE_URL`, and `PROXMOX_HOST` for `deploy/worker/Prepare-AgentRuntime.ps1`. | Set before deploying a build from the sanitized line. | Runtime operator |
| B1 | security | publication | First rewrite published 2026-10-05 morning; second cleanup published 16:50 and read back. Old objects persist in retained backups/refs and on GitHub via `refs/pull/1/head` (`e04359c`) and caches. | Owner requests GitHub cache removal including PR #1 (read-back done). Preserve backups and old refs. | Owner |
| B11 | agent availability | routing | Antigravity headless command execution and the attempted allow-rule change were blocked. Owner handover assigns settings changes to the owner. | Owner adds narrowly scoped allow-rules or uses desktop. No agent edits permissions here; runtime work awaits capability verification. | Owner |

Closed this round: B2, B3 (earlier), B6 (D11 removed the dirty trees, backup holds their
changes), B7 (pre-rewrite `AGENTS.md` and the ChatGPT tree's edits folded into
`AGENTS.md`), B10 (one board; `docs/execution/` is frozen in the bundle), B16 (duplicate cleanup).

Pre-rewrite blockers still open (from `docs/execution/BLOCKERS.md` at `9a76af9`): B-02
lifecycle recovery (= G-LIFECYCLE), B-03 WP-00A/B/C findings, B-05 template credential
evidence incomplete, B-06 15 stale PLANNED legacy tasks could dispatch, B-07 legacy
plane PAUSED, B-09 quarantined `internal/` and `<quarantined-vm>`.

V2 bootstrap defects on old `main` are SUPERSEDED; V2 is frozen (`Freeze-V2.ps1`).

## 6. Decisions

| ID | Decision | State |
| --- | --- | --- |
| D0 | The V3 line is canonical; old `main` was its ancestor. | In force |
| D1 | Publication hygiene: tree sanitized, history rewritten. | Done 2026-10-05 |
| D2 | `main` fast-forwarded to v3 (published line). | Done |
| D3 | This file replaces ad hoc status documents; no `STATUS`/`PLAN`/`TASKS` siblings. | In force |
| D4 | Reserved destructive operations need immediate exact owner confirmation (see `AGENTS.md`). Routine live steps under established or reviewed procedures use the orchestrator's 2026-11-30 delegation, with intent, one submission, read-back, stop on anomaly and no UNKNOWN replay. | Reserved owner gates remain in force; operational delegation recorded in the [2026-12-01 checkpoint](#checkpoint-2026-12-01). |
| D5 | GLM replaces MiMo; Spark `xhigh`; VMID ranges 3000-3899 / 3900-3902 / 3990 / 4000-4999; no VM101/LXC210 destroy; automatic and cross-account switching disabled; Windows is client only. | In force |
| D6 | Infra-touching slices only in a local worktree with PVE access. | In force |
| D7 | Exact owner confirmations covered the isolated 32-ref / 428-commit rewrite and later shared local adoption. Graph, content, identity and 16 Windows snapshots verified; codex-b independent APPROVE. 29 replay refs are now local. Restored B1 values were included. Root main, 41 old refs and all backups retained. | LOCAL DONE; publication and CI gates pending |
| D8 | One writer per write surface. | In force |
| D9, D10 | R5 cherry-pick on the old line; WP-01B lease handoff. | Superseded by D11/D7 |
| D11 | Old agent worktrees and branches removed after a verified backup; leases void; plan re-executed from this board. | Done |
| D12 | Historical board carrier and orchestration: `claude/repo-status-audit-da0af8`; Claude until 15:10, codex-a for cleanup and publication, Claude (Opus 5.5) again from 16:52 on 2026-10-05. | Orchestration superseded by Fable 5.2 at medium effort on 2026-11-30; use the task-assigned carrier, not this historical assignment. |
| D14 | Historical model routing (owner, 22:00, supersedes the 16:52 and 18:20 versions): the Claude planner plans only; WORKERS (implementation, search, test runs, logs) run through `ccr` on GLM 5.3 at maximum reasoning (`--model cch,glm-5.3-flash`, router `reasoning_effort` max); REVIEWERS are Muse Spark (`ccr`) and Antigravity (`gemini-3.8-flash-high`) in parallel until codex-b returns, Muse dropped on an inactivity watchdog if it stays silent; codex-b is used again for reviews as Sol 6.1 at medium effort, no higher. Sonnet 5.5 stays the native fallback. | Project implementation and review routing superseded by the 2026-11-30 and 2026-12-01 decisions; current role routing is in `AGENTS.md`. |
| D16 | Goal (owner, 22:00): complete the plan from the board in dependency order, stopping at the owner gates in `AGENTS.md`. A2 accepted under D29; PRs #2 and #3 merged by the orchestrator through gh. | Goal retained; old D14 routing superseded by the [2026-12-01 checkpoint](#checkpoint-2026-12-01). |
| D38 | No-Controller scheduler scheme: owner decision 2026-10-12/13; O1 delegated to the dispatcher 2026-10-13. Hermes Kanban owns scheduling decisions; `homelab-ops-mcp` and forced-command `homelab-run-agent` are the documented worker action path, with platform restrictions enforcing scope. Legacy Controller LXC210 accepts no new tasks and is preserved. Lane-specific freeze/keep decisions are recorded in the 2026-10-13 checkpoint above. | Decision recorded; implementation and deployment not established. Amended by D39 (the Controller freeze is lifted) and by D40 (the Controller, not `homelab-ops-mcp` and `homelab-run-agent`, is the executor; that worker path is frozen and preserved). Kanban's ownership of scheduling stands |
| D39 | Owner, 2026-11-10: the freeze of the legacy Controller (LXC210) is lifted and a revival lane, started by the owner on the implementation guest, restores it; that guest keeps the root access to the host given for this work; the orchestrator keeps the lane's edits to the codex-b entry point (effort `high`, as the written policy says) and to the review lane registry. LXC210 is still not destroyed, `UNKNOWN` is still never replayed, and source still reaches `main` only through the ordinary gate. The division of scheduling between the Controller and Hermes Kanban was not decided here. [Record](design/controller-revival-owner-decisions-20261110.md). | Scheduling boundary decided by D40. The revival lane's source assignment and earlier status (“nothing deployed”) are superseded by the [2026-11-30 checkpoint](#checkpoint-2026-11-30). Current review routing is in the [2026-12-01 checkpoint](#checkpoint-2026-12-01); convergence status is in the [2026-12-02 checkpoint](#checkpoint-2026-12-02). |
| D40 | Owner, 2026-11-10: Hermes Kanban keeps the record, priority and control of every task; the Controller (LXC210) alone executes (creates and removes workers, starts, cancels and collects runs). Hermes instructs it at task level through the existing MCP gateway, one Controller task per card attempt, the card attempt's identifier as the idempotency key, execution state authoritative in the Controller. Conditions: the Controller's Proxmox token scope is checked and narrowed if too wide; Hermes is connected only after R1 to R5 pass the gate and the legacy `UNKNOWN` rows are settled; the D38 worker path and the W12 documents are frozen and preserved, nothing deleted. A Controller interface that only creates and removes workers is not adopted. [Record](design/controller-kanban-boundary-owner-decision-20261110.md). | Direction decided. Earlier status: “nothing connected or deployed; mapping design not written”. The deployment status is recorded in the [2026-11-30 checkpoint](#checkpoint-2026-11-30); the merged mapping design is recorded in the [2026-12-01 checkpoint](#checkpoint-2026-12-01), and convergence status is in the [2026-12-02 checkpoint](#checkpoint-2026-12-02). The Hermes connection gates and W12 hold remain in force. |
| D41 | Owner, confirmed 2026-12-02: the worker route stays fixed on the currently configured GLM model, recording the previously unrecorded in-session choice of 2026-11-10, “keep the current GLM 5.3 Flash”. Selection requires explicit, complete configuration; no quota observation is fabricated for it; an attempt's route snapshot is immutable. | In force. Controller convergence step PR06 implements this decision and may merge once this record is on `main`, subject to the other merge gates. See the [2026-12-02 checkpoint](#checkpoint-2026-12-02). |
| D15 | The 2026-10-05 consolidated plan's Sign in with ChatGPT plan-usage amendments M1-M7 are assessed, not adopted. They stay optional additions that keep Controller authority, epoch identity pins, the C6/C8 fences, UNKNOWN settlement and single writers; a Plus worker adds no allowance and model availability needs real admission checks. D14 routing is unchanged. | Proposed; owner decision pending |
| D13 | Round-2 multi-agent plan (section 7): work that does not depend on D7 starts now; the critical path waits for D7. | In force (orchestrator, owner request 13:25) |

Full D7/D9-D11 text: [worktree audit record](migration/worktree-audit-2026-10-05.md).

## 7. Multi-agent plan (round 2, 2026-10-05)

### 7.1 Roster

Historical roster for this round. Current orchestration, implementation and
review assignments follow the [2026-12-01 checkpoint](#checkpoint-2026-12-01).

| Agent | Launch | Best at | Lane |
| --- | --- | --- | --- |
| Claude orchestrator (Opus 5.5, main planner) | Claude Code desktop | board, integration, dispatch, verification | board; later A2 author; cannot independently review its own changes |
| codex-a | ChatGPT desktop | cleanup/publication operator (done), exact-SHA reviews | non-author reviewer for A2 and WP-01R |
| Muse Spark (reviewer) | `claude -p` with the `ccr` router environment, task file in `_inputs/<task>/TASK.md`, `watch-muse.sh` inactivity watchdog | non-author reviews in parallel with Antigravity (D14) | read-only; no verdict if it stays silent |
| Claude native subagents | Agent tool, Sonnet 5.5 (`implementer`) | fallback when `ccr` is unavailable | no commits on another agent's surface |
| GLM 5.3 (workers) | `claude -p` with the `ccr` environment and `--model cch,glm-5.3-flash` (reasoning max in the router) | implementation inside one assigned write surface, repo search, test runs, log analysis (D14, 22:00) | one writer per surface; the orchestrator verifies every result; never commits outside its surface |
| codex-b | `$env:CODEX_HOME = "$HOME\.codex-b"` then `codex exec -C <worktree>` | code, CI, Go tests | GOV-CI now; later replay verification, WP-01B/C/D single writer |
| Non-author reviewer | assigned by orchestrator | exact-SHA review | GOV-CI review already completed by codex-a; A2 and WP-01R reviewers must be different from their authors |
| Antigravity | `agy -p` (or desktop) | runtime, Linux/PVE verification | desktop or owner-permitted headless only (B11); later B13-ADJ, WP-03V review, WP-01E dry-run, WP-01F deploy (owner-gated) |
| Muse | `ccr code -p` (Claude Code harness, Muse Spark model) | long-form evidence and docs | V3-ACC now; later P30 docs |

### 7.2 Write surfaces (no overlap)

| Surface | Owner |
| --- | --- |
| `docs/CURRENT_STATE.md`, `AGENTS.md`, `SECURITY.md`, `CLAUDE.md`, `GEMINI.md`, `.github/pull_request_template.md`, `scripts/check-*.sh`, `scripts/test-check-scripts.sh`, `.gitignore`, `.gitattributes`, `docs/migration/agent-dispatch-*.md`, `docs/migration/worktree-audit-*.md`, `docs/migration/history-cleanup-*.md` | codex-a orchestrator |
| `.github/workflows/**` (including `.github/workflows/.gitleaksignore`) | codex-b (GOV-CI / post-rewrite fingerprints) |
| `docs/migration/v3-acceptance-2026-10-05.md` | Muse (V3-ACC) |
| review records returned as task output (not committed) | Antigravity, codex-a |
| replay branches `replay/*` | single replay operator, after D7 |
| P28 design spec | A2 author, after D7 |
| `internal/store/**` | WP-01B single writer, after A2 acceptance |

### 7.3 Sequence

- **Now:** local cleanup, independent codex-b review and shared adoption DONE.
  Update this board; prepare separately gated main/v3 publication. codex-b's
  four fingerprint SHA updates and hosted validation remain next GOV-CI tasks.
- **After separate exact confirmation:** fresh remote-tip query/bundle -> atomic
  main/v3 publication -> separately confirmed board PR and GOV-CI PR/manual runs.
  No external action has been executed in this cleanup/adoption run.
- **Critical path:** verified replay -> A2 (C6, C8) || B13-ADJ -> third exact-SHA
  non-author review -> owner acceptance. codex-a cannot review an A2 it authors.
- **Then:** WP-01B -> WP-01C -> WP-01D (serialized with WP-04) -> WP-01R
  non-author review -> WP-01E dry-run -> WP-01F owner-approved deployment.
- **Then:** P28 T4/T5 onwards; remaining V3-ACC OPEN items and hosted CI before release.

Dispatch prompts: [agent-dispatch-2026-10-05.md](migration/agent-dispatch-2026-10-05.md).

### 7.4 Agent board

Only the orchestrator edits this table; agents report their result and the orchestrator verifies it before updating the row.

Coordination note (2026-10-15, supplied BOARD2-CHECKPOINT task record): merges
since 2026-10-14 were performed by the orchestrator under the owner's standing
merge authority of 2026-10-14, after CI green plus an independent non-author
APPROVE on the exact head. The CI/review receipts are not verified here; this
note grants no publication, visibility-change or release-tag authority.

| Agent | Task | State | Worktree / branch | Last deliverable |
| --- | --- | --- | --- | --- |
| Claude orchestrator | handover | DONE; ownership transferred by owner | former board carrier | input `ec59d6c`; uncleaned replay preserved externally |
| codex-b | REV-A2 rounds 1-6 | PAUSED: rounds 1-4 CHANGES_REQUESTED (fixed); round 5 interrupted by the provider filter; round 6 blocked by the usage limit (resets 23:37); the owner replaced the reviewer for this round | read-only in `.claude/worktrees/wp01a-a2-20261005` | task files `_inputs/codex-b-a2-review{,2..6}/TASK.md`; earlier: GOV-CI-FP `45d3083` |
| codex-b (review runs) | REV-R2; V3-ACC | DONE: REV-R2 round 3 APPROVE 14:10; V3-ACC round 3 APPROVE 14:38 (handover) | read-only/scratch | task board verdicts |
| Muse | V3-ACC | DONE, approved and merged | worktree/branch retired, verified absent | `4768d1b`, merged `7423de4` |
| Muse | A2 supplementary review (parallel to Antigravity, owner request 21:12) | ABANDONED by the inactivity watchdog if no output by 21:41 (two earlier runs: gateway 524 timeouts, then a 30-minute limit); no verdict recorded | read-only | none |
| Antigravity | A2 non-author review (owner-designated); runtime / future B13-ADJ | A2 review DONE: three rounds, APPROVE at `b248125`; runtime work still BLOCKED B11 (headless cannot run commands) | read-only; no runtime lease | `_inputs/agy-a2-review{,2,3}/` (sequences and results); historical WP-03V `6680442` |
| codex-a | GOV-SYNC cleanup, adoption, main/v3 publication | DONE; handed back 16:52 | former board carrier | `9abbef9`; publication `06c57bf` read back by Claude 16:54 |
| Owner-started interactive Codex CLI session on `<impl-guest>` (2026-11-10) | Legacy Controller revival (D39, D40); orchestrator took over source work on 2026-11-30 | IDLE from 2026-11-10 16:35Z; process ended with the 2026-11-19 reboot. Formal closure and runtime operator and verifier assignments are pending. | Private revival source on `<impl-guest>`, base `f7a636a` | Deployed build from signed `08b2030` (tree `b5fe833`), preserved privately. See the [2026-11-30 checkpoint](#checkpoint-2026-11-30). |
| Session on the implementation guest (`gpt-6-astra`, dispatched by the orchestrator, 2026-11-10) | WITTEAR: narrow teardown retry in the runner witness, source only | DONE: patch imported as signed `f8f7ef8`; both non-author reviews APPROVE on that commit; merged as #170 (`0d4aed7`) on 2026-11-11; no deployment | `.worktrees/wittear-20261110` / `agent/wittear-20261110`, base `022544e` | `f8f7ef8` |
| Claude orchestrator (historical) | board, integration; A2 author | Historical assignment; whole-project orchestration superseded on 2026-11-30 | Historical: `worktree-status-review-57e543` / `claude/repo-status-audit-da0af8`; `wp01a-a2-20261005` / `claude/wp01a-a2-20261005` | board PR #2; GOV-CI PR #3; negative controls PR #4; A2 `b4982ce` |
| Fable 5.2, medium effort | whole-project orchestration, board and integration | Assigned by the owner on 2026-11-30; may decide on the owner's behalf within the reserved gates | Task-assigned carrier; no new deployment worktree or live-session observation supplied | [2026-12-02 checkpoint](#checkpoint-2026-12-02) |

Task files for the dispatched runs are in the ignored `.worktrees/_inputs/<task>/TASK.md`.

## 8. Owner actions and results (exact confirmation per gated action)

Completed with evidence attribution:

1. **D7/B14/B15:** the owner separately confirmed the frozen isolated rewrite and
   shared adoption. All 32 refs / 428 commits validated; codex-b independently
   APPROVE. Adopted local tips: publication `06c57bf`, board base `9bffc75`,
   GOV-CI `6dd1375`; 29 replay refs imported. Exact full SHAs and evidence hashes
   are in the [cleanup result](migration/history-cleanup-result-2026-10-05.md).
2. **B16:** closed per handover and local absence checks. No new session, branch,
   worktree or backup deletion performed.
3. **GOV-CI:** prior codex-a implementation APPROVE at 15:00 is handover evidence.
   Current local cleanup review is a separate APPROVE. Four old fingerprint SHAs
   have an exact external remap; the repository ignore file remains unchanged.
4. **B11:** previous allow-rule change blocked; owner adds it or uses desktop.

Next, separate immediate exact confirmation gates:

- **Publication:** completed 16:50; remote `main` and `codex-homelab-v3` read back at
  `06c57bf2ea68b391c9bf4b1dc4198b7bad9f0366` (16:54). Evidence in the
  [cleanup and publication result](migration/history-cleanup-result-2026-10-05.md).
- **Board PR / GOV-CI:** PR #2 (board) and PR #3 (GOV-CI) were merged at 22:00 by the
  orchestrator through gh, on the owner's instruction, with merge commits (not squash) so
  commit SHAs and `.gitleaksignore` fingerprints stay valid. Hosted PR and manual runs were
  green and the negative controls rejected (PR #4 closed, branch deleted). Standing push
  authorization (owner, 18:20) stands, identity check before every push. The replay fixture
  scanner finding is handled on the integration branch (token fragments plus one exact
  fingerprint, reviewed by Antigravity).
- **GitHub cache:** owner submits the cleanup request including PR #1 references
  after verified publication. Force-push alone cannot prove cache removal.
- Unchanged: B5 product credential use, release tag and runtime deployment gates.

Historical [cleanup preparation](migration/history-cleanup-preparation-2026-10-05.md)
remains available; the cleanup result is the current local evidence record.
