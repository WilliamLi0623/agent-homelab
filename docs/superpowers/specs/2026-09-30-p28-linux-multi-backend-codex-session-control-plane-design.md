# P28 Linux multi-backend Codex session control plane

> **REFERENCE_ONLY — design authority (2026-10-04 audit).** This spec remains the authority for Session identity/epoch/safety contracts. It is not an execution plan: status, sequencing and ownership live in the project board, [docs/CURRENT_STATE.md](../../CURRENT_STATE.md).

**Status:** approved replacement design baseline from the user's P28 plan.
**Scope:** Linux/Proxmox homelab; Windows is a browser client only.
**Supersedes:** P27 Windows-local quota-routed Session UI as the final deployment target.
**Preserves:** P25/P26 Controller, K3s, worker isolation, UNKNOWN/idempotency semantics, task UI/MCP boundaries.

## Goal

Provide a private Web UI for persistent interactive coding Sessions. Each logical Session can move between backend epochs without changing or cross-resuming a provider-specific Codex thread. The first backend identities are `codex-a`, `codex-b`, and `spark-glm`.

The final flow is:

```text
Windows browser → Tailnet/private access → fixed Linux Web UI and Controller
    → persistent logical Session → backend epoch → session runtime LXC
    → Codex A/B or Spark orchestrator
    → for Spark, Controller-owned GLM worker tasks in isolated worker LXCs
```

The Controller remains the only capacity manager and task/worker authority. Spark receives only a narrow Controller API for delegated work. The Web UI does not call Proxmox or Kubernetes directly.

## Product behavior

The UI offers Codex A, Codex B, and Spark+GLM. A Session pins each backend and identity to a separate epoch. A provider/account switch creates a new epoch for the same logical Session; it never changes the provider or identity of an existing Codex thread.

Implement manual switching first. A controlled switch drains the source epoch, checkpoints authoritative workspace/runtime state, persists a semantic handoff, freezes the source thread, starts the target epoch, and resumes the same logical Session/workspace. Automatic failover and failback may be added only after the manual handoff and runtime acceptance gates pass. They remain feature-gated and disabled by default until then.

Codex A and B have independent identities and quota observations. Codex A must not automatically fall back to Codex B, nor may B automatically fall back to A. Cross-account automatic routing requires explicit authorization independent of credential availability.

Quota is deterministic Controller-side software; Spark never polls quota. Unknown, unavailable, stale, malformed, or contradictory observations never trigger failover or recovery. Never convert missing values to zero or full availability.

## Superseded P27 assumptions

- Windows is a browser/client only. Do not change Windows `CODEX_HOME`, Desktop configuration, global `config.toml`, or App Server services for the production implementation.
- The Windows P27 Session UI remains a development/test harness. Preserve its implementation and evidence; do not delete it.
- A logical Session can contain multiple backend epochs. Each epoch uses exactly one backend/account identity.
- Quota may eventually trigger a controlled handoff; it never mutates an existing thread.
- P28 routing is per Session/epoch. The P27 global `quota_fallback`/`routing-state` publication is not a P28 dependency.
- Spark is an orchestrator, not a short-lived P25 worker or second scheduler.

## Architecture and component ownership

```text
Windows browser
    │ Tailnet/private HTTPS
    ▼
Fixed Linux control host
  ├── existing Controller: durable tasks, Sessions, capacity, routing policy,
  │   reconciliation, worker dispatch and events
  ├── Web UI BFF: authenticated, allow-listed API; no credentials in browser
  ├── quota monitor: deterministic A/B observations and policy inputs
  └── handoff coordinator: serialized epoch transitions
          │
          ├── persistent Session runtime LXC: Codex A or B epoch
          ├── persistent Session runtime LXC: Spark orchestrator epoch
          │        └── narrow Controller API → existing task/attempt path
          │                               → short-lived GLM worker LXC(s)
          └── workspace/session state independent of runtime VMID
```

The fixed Linux host may reuse LXC210, which already hosts the Controller and task UI BFF, but deployment placement must be verified before rollout. The browser talks only to the authenticated BFF/API. It never receives OpenAI/Codex auth, CC Hub keys, Proxmox credentials, Kubernetes credentials, or GitHub credentials.

The existing `internal/codexsession` transport, thread lifecycle, history, approvals, event multiplexing, process lifecycle, and sanitization are reuse candidates. Reuse only after Linux compatibility probes. Keep the existing task UI and `/v1/tasks` lifecycle separate from the new Session domain.

## Hard invariants

1. The Controller alone allocates/releases dynamic runtime capacity.
2. An App Server thread is pinned to one backend epoch and one identity.
3. Never resume a Codex thread under a different account/provider.
4. Never automatically replay an ambiguous state-changing operation.
5. A timeout after uncertain provisioning, dispatch, or handoff produces `UNKNOWN`.
6. Exactly one model turn may be active per backend epoch.
7. At most one epoch may be active per logical Session; enforce this durably.
8. Quota uncertainty never changes route.
9. Automatic failover stays disabled until manual handoff passes E2E.
10. Codex B is not an automatic fallback for A, or vice versa, without explicit authorization.
11. Spark is not a scheduler, task database, or capacity manager.
12. Persistent Session LXCs do not use short-lived worker cleanup semantics.
13. P25/P26 task execution, release, reconciliation, and task UI/MCP ownership remain unchanged.

## Session data model

Create a distinct Session domain. Do not force interactive Sessions into the existing `task_attempts → codex_threads` lifecycle. Inspect the current migration head and assign the next migration number; never hardcode a guessed migration version.

Required logical entities:

```text
sessions
session_epochs
session_runtime_bindings
session_handoffs
session_events
quota_observations
session_routing_policies
session_transition_requests
delegated_session_tasks
```

`sessions` stores logical identity, title, repository/workspace, lifecycle state, preferred backend, automatic-failover setting, and timestamps. Suggested states are `CREATED`, `PROVISIONING`, `READY`, `ACTIVE`, `DRAINING`, `SWITCHING`, `STOPPED`, `ERROR`, `UNKNOWN`, `DELETING`, and `DELETED`.

`session_epochs` stores Session ID, sequence, backend, identity ID, runtime binding, provider thread ID, state, start/end times, and inbound/outbound handoff IDs. Backends are `codex-a`, `codex-b`, and `spark-glm`. Suggested epoch states are `STARTING`, `ACTIVE`, `DRAIN_REQUESTED`, `DRAINING`, `HANDOFF_GENERATING`, `HANDOFF_READY`, `STOPPED`, `FAILED`, and `UNKNOWN`.

`quota_observations` stores normalized values only: identity, observation time/source/freshness, optional 5-hour and weekly remaining percentages, optional reset times, ordinary-usage eligibility, and status (`HEALTHY`, `WARN`, `DRAIN`, `EXHAUSTED`, `UNKNOWN`, or `STALE`). Missing values remain null/unknown. Do not persist raw secret-bearing telemetry payloads.

`session_handoffs` stores authoritative workspace/runtime facts and semantic continuation separately: source/target epoch, workspace commit/dirty status, Git status, validation, bounded machine snapshot, semantic handoff text/JSON, state, and timestamp. Handoff storage must not become a second unbounded transcript database.

Persist mappings from Session epoch to delegated child task, attempt, and execution handle. Keep the Controller's existing attempt/capacity invariants intact.

## Credential and identity boundary

Do not bake live account credentials into a generic LXC template. The template may contain Codex CLI, Git, build tools, `session-agent`, App Server launcher, and system packages. Identities remain external to the template:

```text
codex-a
codex-b
spark
glm
```

Phase 1 must prove a safe supported way to provision A/B auth into multiple Linux runtime instances and verify each effective identity. A UI profile label is not proof of authentication identity. Use an identity adapter that can prepare, verify, and revoke a runtime binding. Never print credentials, commit credential snapshots, or store credentials in SQLite/browser state/logs.

For Codex CLI 0.155.0, do not provision concurrent runtimes by copying the same `auth.json`: the tagged implementation serializes refreshes only inside one `AuthManager` process, while file-backed saves truncate/write the file without a cross-process lock. A Session runtime should obtain its own ChatGPT OAuth login/session (the pinned CLI exposes `codex login --device-auth`) unless a separate broker provides tested rotation serialization. The authenticated identity must still match the selected Codex A/B account. Any temporary device authorization code is a short-lived secret: do not persist it, log it, or put it in browser storage.

Do not use Codex B's identity without its owner's explicit authorization. Test safe login/refresh concurrency before allowing multiple simultaneous runtime LXCs to share an account.

## Quota monitor and routing policy

One deterministic monitor owns A/B reads, normalization, freshness, persistence, and policy evaluation. Initial reconciliation interval is 60 seconds unless Linux feasibility evidence supports a safer source-driven schedule. App Server notifications may act as hints; retain periodic reconciliation.

The monitor adapter must hide provider-specific response fields. A normalized snapshot has nullable 5-hour/weekly values, nullable resets/eligibility, identity, observation time, and freshness. Null means unknown.

Initial policy:

```text
Codex A Session → Codex A primary; Spark+GLM fallback
Codex B Session → Codex B primary; Spark+GLM fallback
Codex A ↔ Codex B automatic switching → prohibited by default
```

Warning threshold: 5-hour below 20% or weekly below 10%. Drain request threshold: 5-hour below 10% or weekly below 5%. Thresholds must be configuration, not scattered handler constants. Reaching a threshold requests a drain; it does not immediately switch or interrupt an active turn.

Initial failback requires 5-hour remaining at least 25%, weekly remaining at least 10%, definitive normal eligibility, and healthy telemetry for at least five minutes. Require hysteresis and prevent flapping.

If a supported quota source cannot be obtained safely, keep quota display explicit as stale/unavailable and keep automatic failover/failback disabled. Manual switching may still proceed.

## Controlled backend handoff

Implement manual switching first. Automatic failover/failback must call the same state machine.

```text
ACTIVE → DRAIN_REQUESTED → DRAINING → HANDOFF_READY
      → SWITCHING → target epoch STARTING → target ACTIVE
```

On a switch request, reject new turns for the source epoch but let an active coding turn finish by default. Capture Git HEAD/status, dirty state, changed files, validation, pending delegated task IDs, runtime/session metadata, and other authoritative machine state from the Controller/session agent. Do not ask the model to invent those facts.

If the source is still available, ask it to produce a bounded semantic handoff. Persist machine facts and semantic continuation separately before starting the target. The target receives the Session objective, machine snapshot, semantic handoff, bounded recent context, and the same logical workspace. Freeze the source epoch after handoff and never reopen its thread under another identity/provider.

If the source cannot generate a handoff, build a deterministic emergency handoff from Controller state, workspace state, visible history, sanitized recent events, validation, and delegated-task status. Preserve UNKNOWN if target startup outcome is ambiguous; do not create a second target epoch for the same transition generation.

## Verified Codex artifact upload and installation

### Trusted installer-helper prerequisite

The artifact receiver is Controller software and must not be assumed present in a cloned image. Add a separate generation-bound `helper_verified` checkpoint after `network_enabled` and before `artifact_verified`. Append a new migration; preserve existing checkpoints exactly without manufacturing helper evidence. A historical downstream INTENT/UNKNOWN cannot acquire permission to replay its side effect before the missing prerequisite is positively verified. Production migration remains separately gated.

Before helper transfer, read a bounded (32 MiB maximum) snapshot from an explicitly SHA256-pinned, root/Controller-owned executable cache. Reject unsafe ancestors, symlinks, writable files, changed identity/mode/size/content, empty input and cancellation. Bind the evidence to runtime binding ID, Session, epoch, VMID, generation and helper bytes; do not bind mutable runtime status. The pin is public build provenance, not a credential or model-selected executable.

Use the same strict pinned SSH identity for a fixed bootstrap receiver. Only validated digests and bounded sizes may parameterize it; Session text, arbitrary paths and shell fragments remain forbidden. Install under an absent `/opt/codex-bootstrap-helper/<generation-digest>/` directory, keep incomplete state after any interruption, and verify exact size/hash and flush before making the helper executable and publishing an exclusive `/usr/local/libexec/codex-artifact-install` symlink. Never overwrite an existing directory/file/launcher, clean partial state, or automatically retry. The observer only verifies the exact expected ownership, modes, symlink, size and bytes and never repairs them.

Keep helper installation separate from Codex archive installation so an ambiguous helper outcome is reconciled read-only through its own persisted INTENT/UNKNOWN. Verify every completed checkpoint again before technical readiness: every checkpoint must be COMPLETE, and every stage whose observation remains valid on a released guest (the Controller-local image backup, network release, helper, artifact and transport) must match a fresh read-only observation. Stages whose observation itself requires the pre-release link_down fence (isolation, guest identity, host pin, image sanitation) are proven historically by their COMPLETE checkpoint; never restore the fence or reapply them to satisfy readiness. This prerequisite does not establish account identity, authenticated model readiness or API release; it does not modify templates or adopt historical diagnostic guests.

Install the already verified Codex CLI bundle only after the owned generation has passed guest identity, strict host-key pinning, and network-release prerequisites. The Controller claims the generation-bound `artifact_verified` INTENT before starting any upload. It must run `verifyBootstrapArtifactBundle` against the root-private artifact cache immediately before transfer; a failed or stale verification prevents the side effect.

Use the existing Linux-only `internal/codexsession` pinned-SSH configuration and its dedicated identity, known-hosts file, and generation-specific host-key alias. Preserve `BatchMode`, strict host-key checking, identities-only, disabled agent/forwarding/password authentication, bounded connection timeouts, and literal-IP target validation. Do not add SCP fallback, trust-on-first-use, host-key discovery during upload, or relaxed SSH options. Add a separate artifact-transfer adapter; the existing App Server stdio transport remains unchanged.

The adapter creates one deterministic tar stream from the verified 44-file manifest. It accepts only manifest paths and modes, regular files, and the verified size/hash limits; it rejects symlinks, extra entries, path traversal, unsupported types, and any file whose identity, size, mode, or SHA256 changes between verification and streaming. Cap the complete archive at 512 MiB and each file at the verifier's configured limit. Do not include credentials, account state, prompts, or workspace content, and do not log archive bytes.

Send that stream in one invocation over the same pinned SSH identity to a fixed, narrowly scoped guest receiver/installer helper. Do not interpolate Session IDs, epoch IDs, VMIDs, user paths, or other untrusted values into a shell command. The only install selector is a lowercase digest derived by the Controller from the immutable generation binding and verified artifact manifest. The receiver accepts one bounded archive on stdin, independently validates the manifest, paths, modes, sizes, and hashes, and writes into a fresh, absent staging directory on the same filesystem as the final versioned install root. It never follows archive links and never overwrites an existing path. After complete validation and flush, it atomically renames the staging directory to the digest-addressed final directory. A pre-existing staging/final target is a conflict, not permission to clean or replace it.

Install the complete CLI bundle and resources under a generation/version-scoped directory such as `/opt/codex/<generation-artifact-digest>/`; preserve the bundle's relative layout. The existing App Server launcher expects `/usr/local/bin/codex`. Create that entry only when it is absent and after validating that the resolved executable is within the verified versioned directory. If the path already exists, do not replace it: read-only observation may accept it only when it resolves to the exact expected executable and the complete installed bundle verifies. Any other existing target is an explicit conflict requiring a new generation or operator resolution. Never mutate a running installation in place.

This is a single-shot operation. Do not automatically retry any transfer, including after connection loss, timeout, process exit, or lost acknowledgement. A partial transfer, uncertain remote promotion, or failed completion checkpoint remains `UNKNOWN`; it never authorizes another write. Preserve partial staging state for diagnosis. The generation-bound `Observe` path is strictly read-only: it checks the fixed generation target, exact file set, types, modes, sizes, hashes, executable resolution, and installed CLI version. It returns verified completion only for an exact match; absent, partial, extra, changed, or conflicting state remains unresolved and cannot be repaired in place. Resolve an irrecoverable partial installation by provisioning a replacement generation, not by mutating or deleting the uncertain target.

Persist only a non-secret SHA256 evidence digest binding the generation/runtime identity, Codex version-specific target layout, pinned manifest digest, and successful installed-state observation. The root installer and observer must not execute the just-installed CLI merely to print its version: the observed homelab bundle hashes are reproducible source evidence, not an independent vendor signature. Confirm the executable's reported version later during isolated runtime acceptance. Keep `artifact_verified` separate from `transport_verified`: the latter still requires a fresh strict pinned-SSH App Server initialize/initialized probe. App Server availability, account identity/authentication, and model-turn readiness remain separate gates; artifact verification proves none of them.

Required deterministic tests cover strict SSH command construction, exact manifest streaming, path/mode preservation, Unicode-safe filesystem paths, changed-file detection between verification and streaming, extra/symlink/traversal rejection, archive and per-file size limits, remote target-exists rejection, corrupted/missing/extra installed files, atomic promotion only after full verification, interrupted input, lost acknowledgement, no automatic retry, and read-only `INTENT`/`UNKNOWN` reconciliation. Opt-in live acceptance uses a newly provisioned disposable generation and records no secret-bearing output.

Non-goals: this transfer layer is not a controller, scheduler, task database, second capacity manager, PVE bootstrap service, account-provisioning mechanism, or SSH/App Server replacement. It does not edit the Codex App Server protocol, Session UI, Controller routes, quota policy, templates, existing guests, or credentials as part of this design.

## Persistent Session-LXC lifecycle and workspace

Session LXCs are not bounded workers. Introduce a separate `interactive-session-lxc` capacity class and do a read-only Proxmox inventory before selecting a VMID range/template. Do not collide with templates 3900–3902 or the existing dynamic worker pool 3000–3899. Do not assume those ranges can be repurposed.

Session states cover allocation, creation, start, readiness, active use, stop, resume, recovery, UNKNOWN, and deletion. Stopping releases runtime resources but preserves Session/workspace state. Logical Session IDs never depend on VMID. Runtime replacement must reattach/recover the same workspace and logical Session.

Separate compute runtime from authoritative workspace/session state. Do not make an LXC root filesystem the only copy of important work. Initially persistent LXC storage may back the workspace, behind an interface that can later attach a dedicated dataset.

Keep delegated GLM workers on the existing short-lived isolated worker lifecycle.

## Session and epoch lifecycle and recovery (WP-01A revision R5 — PROPOSED, pending independent re-review and Astra/human acceptance per D29)

Revision R5 answers the independent review of R4 `8a36c70f` (`docs/agents/reviews/2026-10-04-wp01a-r4-codex.md`, three P1): R5-1 the R4 host fence ordered a reboot after the issuance write, not after the last possible submission, so S3 is disabled, settlement is S0 (definite response) or S1, and E5 gains sender revocation (admission slot, instance lock); R5-2 issuance identity is all-or-none and cleared only against an insert-only settlement ledger, enforced by literal triggers for bindings and replacement rows; R5-3 a multi-request operation advances by atomic handoff, `create` completes only through a settled `config`, and recovery never issues a request. Markers "R5-n" below.

Revision R4 answered the independent review of R3 `ecce59c8` (`docs/agents/reviews/2026-10-04-wp01a-r3-codex.md`): R4-1 S2 is disabled (old-task correlation is unsafe); R4-2 quarantine is sticky through ordinary schema-17 writes, with one authorized clearance; R4-3 the thread pin is provider + model + effort; R4-4 every non-UPID mutation (the Clone config PUT) has its own issuance. Markers "R4-n" below.

This section is the lifecycle contract for WP-01B/C/D. It preserves D1–D14 and hard invariants 1–13. It was checked against base `84fee001` (schema 16 live). "MUST" marks a requirement on WP-01B–D. New choices are recorded as PROPOSED decisions D30–D34 in `docs/execution/DECISIONS.md`. Revision R1 answers the six P1 findings of `docs/agents/reviews/2026-10-04-wp01a-independent.md`; each fix is marked "review finding N". Revision R2 answers the independent re-review of R1 `047b3f8c` (relayed by the supervisor 2026-10-04) (P0-1: no time-based recovery; P1-1; P1-2; P2-1; P2-2).

### Starting point (repository facts at `84fee001`)

- `sessions.state` is written only at creation (`PROVISIONING`, `internal/api/session_runtime_operator.go:188`). No code ever changes it, which is why both production Sessions are stuck PROVISIONING (L1). The cause is a missing transition, not a race.
- `session_epochs.state` is written at creation (`STARTING`, `session_runtime_operator.go:211`) and otherwise only by the S4 functions in `internal/store/session_epoch_threads.go`, which are disabled in production. Nothing reacts to a binding reaching READY, FAILED or DELETED (L2, L3).
- `session_runtime_bindings` already has a CAS transition table (`validSessionRuntimeTransition`, `internal/store/session_runtime.go:686`), a durable `pending_operation` (`pendingOperationForState`, `:315`) and observation-based recovery (`Manager.Reconcile`, `internal/sessionruntime/manager.go:1051`). Revision R1 changes only its recovery evidence and adds one lost-runtime edge (D34).
- `session_runtime_bindings.epoch_id` is UNIQUE (`internal/store/sqlite.go:153`). An epoch has at most one binding row in its lifetime and a DELETED binding is never reused, so a new runtime after Delete needs a new epoch.
- D7 exclusion is an in-process map (`Manager.operations`, `manager.go:111`). It is neither durable nor shared between Controller processes.
- Guest login state is held in memory only (`internal/sessionaccount/service.go:91`). The login result lives in the guest CODEX_HOME.
- Guest CODEX_HOME is `/root/.codex-p28/<digest(binding, session, epoch, generation)>` on the guest rootfs (`internal/sessionruntime/bootstrap_address_ssh_config.go:47-51`). Replace moves only the `pool` workspace volume (D4).
- At most one ACTIVE epoch per Session is enforced by `session_epochs_one_active_per_session` (`sqlite.go:152`). A bound thread and its pin are immutable (`session_epochs_thread_immutable`, migration 16).
- `Manager.Reconcile` (`manager.go:1051-1167`) handles exactly: `pending_operation='replace'` (any state, via `advanceReplacement(reconcile=true)`); UNKNOWN/`allocate` → ALLOCATING; UNKNOWN with `create`, `start`, `stop`, `delete`. It refuses every other combination, including READY/STOPPED with an empty `pending_operation` (`:1072`). Its `start`/`stop` cases decide from `Observe` (current guest status, `proxmox.go:607`) without calling `ActiveTasks`; only the Stop-of-stuck-start path (`manager.go:887-895`) and one replacement path (`:741`) check `ActiveTasks`. `Observe` returns `RuntimeMissing` only after the global `nextid` check proves the VMID free (`proxmox.go:640-645`).
- Admission is split: `Manager.beginOperation` (`manager.go:118`), a per-epoch mutex in the thread service (`sessionthread/service.go:113`), and the login map in the account service (`sessionaccount/service.go:152`), whose login keeps running after the HTTP request returns (`:201-218`). None of them sees the others.
- A `thread/start` that times out is only removed from the client's pending map (`codexsession/protocol.go:179`); nothing stops the guest App Server from completing it later.
- `session_events.id` is the only uniqueness on events (`sqlite.go:155`). `session_epochs` has no `updated_at`.

### Layering and ownership

There are three machines in layers. A lower layer never reads an upper layer's state to decide its own *transitions*. The one deliberate exception is *admission* (D31): the first write of a binding operation that can destroy a guest (Replace, Delete) checks the epoch's intent and thread in the same transaction, and the epoch intent write checks the binding. This is fencing, not transition logic.

1. **Binding** (runtime machine). Owner: `sessionruntime.Manager`, the only component that calls mutating Proxmox APIs. Changes in this revision: the recovery-evidence rules (below) and one new observation-only transition for a definitively missing guest (D34).
2. **Epoch** (provider-thread machine). Owners: the thread service (`internal/sessionthread`, WP-32) for E1–E3, and the lifecycle reconciler (WP-01C) for E3-at-restart, E4, E5 and E6.
3. **Session** (logical projection). Owner: the lifecycle reconciler only. `sessions.state` is a deterministic projection of the current epoch and its binding (D30). No API handler, adapter or UI writes it.

The **current epoch** of a Session is the epoch with the highest `sequence`. Today every Session has exactly one epoch (sequence 1). Handoff epochs are out of scope; the DRAIN_\*, HANDOFF_\* and SWITCHING states stay unreachable until a handoff WP designs them.

### State sets in scope

- Binding: `ALLOCATING CREATING STARTING READY STOPPING STOPPED RESUMING REPLACING UNKNOWN FAILED DELETING DELETED` (unchanged set; D34 adds READY→FAILED and STOPPED→FAILED, only through the lost-runtime function).
- Epoch, reachable: `STARTING ACTIVE UNKNOWN FAILED`; terminal: `FAILED`. `STOPPED` is terminal but only reachable through E7, which is reserved. `DRAIN_REQUESTED DRAINING HANDOFF_GENERATING HANDOFF_READY` are reserved: the store MUST refuse transitions into them.
- Session, reachable: `PROVISIONING READY ACTIVE STOPPED UNKNOWN ERROR DELETING DELETED`; terminal: `DELETED`. `CREATED DRAINING SWITCHING` are reserved and refused.

While an epoch is STARTING, a derived (not stored) sub-state gives the "known reason" that L2 requires:

| Sub-state | Predicate on rows |
| --- | --- |
| `awaiting_runtime` | no binding, or binding neither READY nor terminal |
| `awaiting_thread_start` | binding READY and `thread_start_intent_at IS NULL` |
| `thread_start_in_flight` | binding READY, intent set, thread empty. Legal only while the thread service holds the epoch's admission slot; after a restart it becomes UNKNOWN (E3) |

While an epoch is UNKNOWN with zero observed threads and no stop fence, its reason is `awaiting_stop_fence` (see E5).

### Epoch transitions

Every guard below is evaluated inside one write transaction that revalidates the complete decision tuple (see "Write discipline"), not only the epoch row.

| # | From → To | Performer | Guard |
| --- | --- | --- | --- |
| E1 | STARTING → STARTING with intent | thread service (`RecordSessionEpochThreadIntent`) | binding READY with `pending_operation=''`; no intent; no thread. Records `thread_start_intent_at` and `thread_start_generation` (= binding generation). Durable before `thread/start` is sent. |
| E2 | STARTING → ACTIVE (D14) | thread service (`ActivateSessionEpochThread`) | intent set; thread empty; no stray thread recorded; the returned thread's CWD and pin match; binding READY, `pending_operation=''`, `pending_op_id IS NULL`, `foreign_write=0`, and generation = `thread_start_generation` in the same transaction (MUST be added: the store does not check the binding today); unique-ACTIVE index |
| E3 | STARTING → UNKNOWN | thread service on an ambiguous `thread/start` (timeout, transport loss, no response); reconciler at startup when intent is set and thread empty | intent set; thread empty. Same transaction projects the Session to UNKNOWN (R3-4) |
| E3s | STARTING → UNKNOWN, stray recorded (R3-B3) | thread service when `thread/start` **succeeded** but the returned thread fails the CWD or pin check | intent set; thread empty. Records `thread_start_stray_thread_id` = the returned ID (never NULL afterwards) and projects the Session to UNKNOWN in the same transaction. Terminal for automation: only an operator action (reserved, not in WP-01) leaves it. |
| E4 | UNKNOWN → ACTIVE | reconciler after observing exactly one thread in the epoch's CODEX_HOME | intent set; thread empty; `thread_start_stray_thread_id IS NULL`; the observed thread passes the CWD and pin checks; binding READY, `pending_operation=''`, `pending_op_id IS NULL`, `foreign_write=0`, same generation |
| E5 | UNKNOWN → STARTING, intent cleared | reconciler after a completed observation finds zero threads **and a stop fence exists** | intent set; thread empty; `thread_start_stray_thread_id IS NULL`; binding READY, `pending_operation=''`, `foreign_write=0`, same binding id and generation as `thread_start_generation`; `binding.stopped_revision > thread_start_binding_revision` (revision order, not clock order, R3-ABA); the observation started after that stop committed and succeeded; the `thread/start` sender was revoked before that stop (R5-1, "Sender revocation" below) |
| E5r | STARTING → STARTING, intent cleared | thread service only | the App Server returned a definite JSON-RPC error for this `thread/start` (the request completed without a thread). Not available after a timeout, a restart, or a success response (a success with a wrong thread is E3s, never E5r). |
| E6 | STARTING / UNKNOWN / ACTIVE → FAILED | reconciler | binding `FAILED` or `DELETED`; sets `ended_at`. Never contacts the guest. |
| E7 | ACTIVE → STOPPED | reserved for an explicit "end epoch" or handoff; not reachable in WP-01 | — |

No other epoch transition is legal. In particular:

- UNKNOWN never becomes FAILED or STARTING because time has passed.
- ACTIVE is never re-entered with a different thread (enforced by the migration 16 trigger).
- Binding STOPPING, STOPPED, RESUMING, UNKNOWN and REPLACING never change the epoch. The thread survives Stop because CODEX_HOME stays on the rootfs.

**Stop fence (review finding 1).** A successful `thread/list` with zero results proves only that no thread existed at observation time. An outstanding `thread/start` can still complete later, because a client timeout does not cancel it on the guest. The only completion fence available without a new App Server feature is a guest stop: stopping the container ends every process in it, including any App Server holding the request. WP-01B therefore adds `session_runtime_bindings.stopped_at` (set by the store in the same transaction as every transition into STOPPED, never otherwise) and `session_epochs.thread_start_generation` (set by E1). Both are additive columns in a new schema version. A guest stop is recorded as STOPPED only on settlement evidence S ("Settlement evidence" below), so `stopped_at` really follows the end of every process that existed before it. `stopped_at` holds the time, and `stopped_revision` the binding revision, of the most recent entry into STOPPED; E5 compares revisions, never clock values (R3-ABA). Neither is ever cleared or reset when the binding leaves STOPPED (RESUMING, READY), so E5 can read it while the binding is READY. Without the fence the epoch stays UNKNOWN (`awaiting_stop_fence`); the operator path is Stop, then Resume, then reconcile. `sessionthread/service.go:282-286`, which clears the intent on zero matches, MUST be changed to this rule (input for WP-00C/WP-32).

**Sender revocation (R5-1).** A guest stop ends every process in the guest, so it fences a `thread/start` already written to the guest. It does not fence one not yet written: a sender suspended after E1 that later dials the resumed guest would create a thread after E5 cleared the intent (the epoch analogue of the R4 review's late-submission trace). E5 is therefore sound only if the sender was revoked before the Stop's first write. In-process, the admission slot does this: the thread service holds it from before E1 until its `thread/start` call has returned, and Stop needs the slot. The call MUST write its request at most once on its connection, never reconnect, and fail a buffered request on connection loss instead of resending it. Bytes a dead or returned sender left in a socket belong to the stopped guest's connection and cannot reach the resumed guest. Across a restart, the instance lock ("Operation admission") does this: a process that holds it proves that every earlier Controller process, and every sender in it, has exited. A deployment that does not hold the lock never applies E5; the epoch stays UNKNOWN (`awaiting_stop_fence`).

**Observation rule for E4/E5** (D3, D14): the epoch's CODEX_HOME is unique to `(binding, session, epoch, generation)`, so every thread that `thread/list` returns from it belongs to this epoch.

The list is **not** filtered by CWD, effort or model (R3-B3: the deployed `service.go:264` CWD filter turns a known wrong-CWD thread into "zero matches"). Every returned thread counts; CWD/pin are checked only on the single candidate before E4.

**Pin check (R4-3).** "Pin matches" in E2, E3s, E4 and this rule means exact equality of the triple **(provider, model, effort)** recorded at E1 with the thread's reported triple, plus exact CWD equality. A missing or empty reported effort, or an effort that differs (including a default substituted by the App Server), is a mismatch, never a wildcard. `sessionthread.Service.VerifyThread` (`service.go:303`) MUST apply the same equality on the same triple; it may not use a weaker check than activation. The D12 resume policy (same identity/provider only) remains a separate release gate and is not satisfied by this check.

- `thread_start_stray_thread_id` set → no state write in any case, whatever the list returns (including zero: a stray thread that the list does not show is a list defect or a deletion, never proof of absence); event `epoch.thread_stray` (deduplicated). The intent is never cleared and `thread/start` is never sent again for this epoch.
- 1 thread that fails the CWD or pin check → treated as a stray: E3s-equivalent write by the reconciler (records the ID; epoch stays UNKNOWN), event `epoch.thread_stray`.
- 0 threads and stop fence → E5.
- 0 threads, no stop fence → no state write; event `epoch.thread_start_unfenced` (deduplicated, see "Events").
- 1 thread → E4 with that thread ID. This is safe without a fence: D14 permits one thread per epoch, and a late second creation cannot happen because no second `thread/start` was ever sent.
- 2 or more → the epoch stays UNKNOWN, event `epoch.thread_ambiguous` (deduplicated), and an operator decides. The reconciler never picks one.
- Observation failure (guest unreachable, App Server error, timeout, list incomplete) → no write.

### Session projection (D30)

`project(current epoch E, its binding B, Session S)`:

| B.state | E.state | S.state |
| --- | --- | --- |
| ALLOCATING, CREATING, STARTING, RESUMING, REPLACING | STARTING, ACTIVE | PROVISIONING |
| ALLOCATING, CREATING, STARTING, RESUMING, REPLACING | UNKNOWN | UNKNOWN |
| READY | STARTING | READY |
| READY | ACTIVE | ACTIVE |
| READY | UNKNOWN | UNKNOWN |
| STOPPING, STOPPED | STARTING, ACTIVE | STOPPED |
| STOPPING, STOPPED | UNKNOWN | UNKNOWN |
| UNKNOWN | any | UNKNOWN |
| FAILED | FAILED | ERROR |
| DELETING | any | DELETING |
| DELETED | FAILED | `DELETED` if `S.workspace_volume_id IS NULL`, otherwise `ERROR` (workspace record without a runtime) |
| no binding row | STARTING | PROVISIONING |

The reconciler applies E6 before projecting, so FAILED/DELETED bindings with a non-terminal epoch are resolved first.

A (B, E) pair missing from this table (for example B READY with E FAILED) is an **invariant violation**. The reconciler writes no state, inserts one deduplicated `session.invariant_violation` event, and fails closed.

### Write discipline (review finding 2)

Every reconciler decision is a pure function of a **decision tuple** read in one snapshot:

- Session: `id, state, revision`, and `workspace_volume_id IS NULL` (workspace writes at `store/sessions.go:102` and `session_runtime.go:304` do not change `updated_at`; schema 17 bumps `revision` on them, and nullness is still compared explicitly);
- current epoch also: `revision, thread_start_binding_revision, thread_start_stray_thread_id`;
- current epoch: `id, sequence, state, provider_thread_id, thread_start_intent_at, thread_start_generation`, and that no epoch with a higher `sequence` exists;
- binding: `id, generation, vmid, state, revision, pending_operation, pending_op_id, pending_task_upid, foreign_write, stopped_revision`, or its absence;
- open replacement row, if any: `runtime_binding_id, target_generation, state, revision, phase, phase_op_id, target_vmid, phase_task_upid` (R3-1: phase updates at `store/session_runtime.go:536` do not touch the binding, so the replacement row is its own dependency; R5-2: the table's key is `(runtime_binding_id, target_generation)` (migration 14) and it has no `id` column).

`updated_at` is **not** a version (R3-ABA). A frozen or coarse clock repeats it, and the deployed code also changes rows without changing it. Schema 17 adds `revision INTEGER NOT NULL DEFAULT 0` to `sessions`, `session_epochs`, `session_runtime_bindings` and `session_runtime_replacements`. Every write by a schema-17 store sets `revision = OLD.revision + 1` and never names `foreign_write` (R4-2: an ordinary write leaves the quarantine flag as it is; only the authorized clearance changes it). A trigger catches any writer that does not (see "Rollback and mixed-writer safety"). Revisions only grow, so A→B→A on values still differs in revision.

Each write runs in one `BEGIN IMMEDIATE` transaction that re-reads the whole tuple and compares it with the snapshot. Any difference aborts the transaction with no write and no event; the next pass recomputes from fresh rows. Never retry the old decision. SQLite's single-writer lock makes this serializable across `*store.Store` instances on one file.

An external observation (PVE status, `ActiveTasks`, `thread/list`) is bound to the tuple read *before* the observation started. It is valid only if the tuple is unchanged at commit. So a Stop that moves the binding to STOPPING between snapshot and commit invalidates a projection to ACTIVE, and a `thread/list` taken before a Resume cannot be committed after it.

`Manager` and the thread service keep their own CAS store functions, and their CAS predicates use `revision`, not `updated_at`. Every binding write bumps the binding revision, including `pending_operation`, UPID and workspace changes; every replacement-phase write bumps the replacement revision.

### Events (review finding 6)

`session_events.id` becomes a deterministic key: `hex(sha256(enc(event_type, session_id, epoch_id, fingerprint...)))`. Here `enc` writes each field and each fingerprint element, in a fixed order, as an 8-byte big-endian length followed by its UTF-8 bytes (never plain concatenation), inserted with `INSERT ... ON CONFLICT(id) DO NOTHING`. The existing primary key gives uniqueness; no schema change is needed.

- **Transition events** (`session.state_projected`, `epoch.state_changed`, `runtime.lost`): fingerprint = the row id plus the prior `revision`, the prior state and the new state (R3: revision, not `updated_at`, so a frozen clock cannot collide two transitions). They are inserted in the same transaction as the state write. A losing concurrent writer's tuple check fails and rolls back its event too. Epoch transitions emit events in the same transaction as well (the original design covered only the Session).
- **Observation events** (`epoch.thread_ambiguous`, `epoch.thread_start_unfenced`, `runtime.reconcile_unresolved`, `session.invariant_violation`): fingerprint = the decision tuple plus the canonical observed facts (sorted thread IDs, observed guest state and active-task flag, or the violating (B, E) pair). An unchanged observation over unchanged rows reproduces the same id and inserts nothing. A changed fact or any row change yields one new event: that is the recurrence rule.
- `created_at` is not part of the fingerprint. A legitimately repeated transition (READY→STOPPED→READY→STOPPED) has a different prior `revision` each time, even under a frozen clock, so each STOPPED transition gets its own id. Only a retry of the same CAS (same prior values) is suppressed.

### Durable intent and UNKNOWN for each external step

| External step | Durable intent before the call | Ambiguous outcome | Resolution (observation only) |
| --- | --- | --- | --- |
| PVE clone/create/start/stop/destroy, `move_volume` | binding `pending_operation` and replacement phase (existing) | binding UNKNOWN | `Manager.Reconcile` under the settlement rule below |
| Bootstrap stages | `session_bootstrap_checkpoints` INTENT (existing, D6) | checkpoint UNKNOWN | re-observation (existing). A checkpoint left INTENT by a crash is treated as UNKNOWN; a claimed stage is never re-run. The `network_enabled` stage also holds the guest's `destroy` until it is COMPLETE (R5-A1, C6). |
| Guest device login | none for the login itself (D9: nothing secret is persisted); a non-secret tuple-exact `login_fence_*` on the epoch before the first external effect (R5-A1, C8) | pending login lost on restart; a cleanup that failed or ended without a definite result leaves the fence set | `account/read` on the guest is the only truth. A set fence is cleared only by a definite end, a fenced Stop in the same process lifetime, or an operator, never by a restart. A new login is a new operator action. Login never changes epoch or Session state. |
| `thread/start` | `thread_start_intent_at`, generation and pin (E1) | epoch UNKNOWN (E3) | `thread/list` in the epoch's CODEX_HOME, E4 or fenced E5. While intent is set, a second `thread/start` is never sent (D14). |

### Settlement evidence for binding recovery (review finding 4; R2 P0-1)

A guest status read shows the state now, not that an issued request has finished. Elapsed time proves nothing either: a client timeout does not bound when `pveproxy` dispatches a request it has already received, and Proxmox has no request deadline or idempotency key on mutating endpoints. So **no binding operation is ever resolved from elapsed time, from an empty active-task list, or from a guest status alone.** `Manager.Reconcile` resolves a pending operation only on **settlement evidence** S, which proves that the one request the Controller sent can no longer take effect:

**Operation identity (R3-1, R5-2).** Every external PVE request has an **issuance record**. It is written before the request is sent, either in the same UPDATE as the step's first state write or as the second UPDATE of a handoff transaction ("Issuance chains" below). It is cleared only by its settlement:

- binding operations: `pending_op_id` (128-bit random, hex), `pending_op_kind` (the request: `clone`, `config`, `start`, `stop` or `destroy`; not always equal to `pending_operation`, because `create` sends `clone` then `config`), `pending_op_vmid`, `pending_op_issued_at` (Controller clock; audit only, never evidence, R5-1) and `pending_op_issued_revision` (the binding revision of that write). The UPID joins the record once recorded;
- replacement phases: `phase_op_id`, `phase_op_kind` (`clone`, `config`, `move`, `attach` or `destroy`), `phase_target_vmid`, `phase_op_issued_at`, `phase_op_issued_revision`, and `phase_task_upid`, on the replacement row keyed by `(runtime_binding_id, target_generation)`. A phase that sends requests (`clone_requested`, `move_requested`, `destroy_requested`) holds one issuance at a time.

Settlement correlates only against the issuance record, never against `updated_at` or the current `revision`. The startup UNKNOWN conversion, a workspace update and a retry leave it unchanged. The R4 trigger enforced this only when OLD and NEW op ids were both non-NULL. The R4 review cleared only `pending_op_id` and `pending_operation` with a revision bump, and the trigger accepted it, leaving kind and UPID with no settlement. Schema 17 therefore enforces three rules in the database, for bindings and replacement rows alike (literal triggers under "Schema changes"):

- **all-or-none:** on every INSERT and UPDATE, the five issuance fields and the UPID are all NULL; or the five are all set, with `pending_operation <> ''` (binding) or with the row in INTENT and in a request phase (replacement);
- **immutable while open:** while an issuance is open, none of its fields changes, and neither do `pending_operation`, `generation` or `vmid` (binding) or `phase` or `state` (replacement). A recorded UPID never changes, and one issuance is never replaced by another in one UPDATE;
- **settled clearance:** an open issuance is cleared only when an insert-only ledger row (`session_op_settlements`, below) matches all of these: its op id, table, row key and generation, kind, VMID, issued revision, the UPID (`IS`, so both are NULL for S0), and the row's **current** `revision`. The row must also not be quarantined. A binding row with an open issuance cannot be deleted; replacement rows can never be deleted (migration 14).

**SQL vs. same transaction (R4 review clarification).** A trigger can check that a matching row exists, but it cannot see transaction boundaries. Inserting the ledger row and clearing the issuance in one transaction is a store requirement (MUST), tested in Go. Because the match includes the row's current `revision`, a ledger row committed earlier still authorizes the clearance only if no write touched the row in between, which for that row has the same effect as one transaction. A ledger row committed without its clearance (a defect) can never be replaced (`op_id` is its primary key), so that operation stays open and UNKNOWN: fail closed. The quarantine clearance has the same split ("Rollback and mixed-writer safety").

**Issuance chains (R4-4, R5-3).** Every mutating PVE request is its own issuance, whether or not it returns a UPID. `Create` (`sessionruntime/proxmox.go`: clone, then `configureNetworkAndWorkspace`) sends the clone POST (returns a UPID) and, after `waitTask`, a config `PUT /lxc/{vmid}/config` (`onboot`, `cmode`, `net*`, `mp0`). The clone UPID proves only the clone and never settles the PUT. R4 let clone settlement and `config` issuance run in separate transactions. The R4 review found that a crash between them restarts with the clone settled, no `config` stage recorded, and a `create` that clone evidence alone could resolve to READY. Contract:

1. **Atomic handoff.** In-process, settling one request of a chain and issuing the next is one transaction: insert the ledger row, clear the settled issuance (UPDATE 1), write the next issuance (UPDATE 2), commit, and only then send. A crash before the commit leaves the previous issuance open with its UPID, and the ledger row rolls back with it. The R4 gap is never durable in-process.
2. **Durable substages of `create`** (derived, not stored): `clone_open` (open issuance `clone`); `config_open` (open issuance `config`); `config_unissued` (`pending_operation='create'`, no open issuance, no `config` ledger row for this binding and generation in either table, and the clone settled `succeeded`, shown either by a `clone` ledger row for this binding and generation or by the COMPLETE replacement row that cloned this generation; R5-A1 C1/C2); `config_settled_replaced` (R5-A1 C1: a replaced generation whose replacement-keyed `config` is settled and linked to this binding, VMID and generation); and `create_unresolved` (any other `create` with no open issuance, such as a failed clone, a `config` settled while `create` was kept, or a legacy row). The binding is CREATING (in-process) or UNKNOWN (after a restart) in all four. So admission refuses everything except reads and `Manager.Reconcile`, and the Session projects PROVISIONING or UNKNOWN.
3. **Completion.** `create` leaves CREATING for STARTING (in-process, with the `start` issuance written as UPDATE 2 of the same transaction), or leaves UNKNOWN for READY/STOPPED (recovery). Either happens only in the UPDATE that settles the `config` issuance as `succeeded`: S0 on a 2xx, or S1 if PVE returned a UPID that was recorded. Clone evidence alone never completes `create`. Trigger `srb_create_needs_config` enforces this for every schema-17 writer.
4. **Rejection.** A 4xx to the PUT settles `config` as `rejected` (S0). In the same UPDATE the binding moves to FAILED (an existing CREATING/UNKNOWN→FAILED edge), because the guest exists but is not configured. E6 then fails the epoch, and the Session projects ERROR. There is no retry; Delete (D5, human gate) is the cleanup. A 5xx, timeout or transport error is ambiguous: the binding stays UNKNOWN in `config_open` ("Unavailable recovery" below).
5. **Recovery never issues.** `Manager.Reconcile` may settle an issuance (S1) and apply the resulting state, but it never writes a new issuance and never sends a request. A crash at the exact R4 gap (clone task ended, handoff not committed) restarts in `clone_open` with the UPID. Recovery settles the clone (S1); if it succeeded, recovery leaves `config_unissued`, otherwise `create_unresolved`. In either case: binding UNKNOWN, one `runtime.reconcile_unresolved` with reason `create_config_unissued`, Session UNKNOWN, zero PUTs, never READY.
6. **Continuation is a requested operation, not recovery.** An explicitly requested operation, for example the existing Replace-retry path through `provisionCloned` (`manager.go:799-802`), may continue `config_unissued` (never `create_unresolved`) only when the row has `foreign_write = 0`, no open issuance, a succeeded clone as defined in item 2, and no ledger row of kind `config` for this binding and generation. Every schema-17 PUT has a durable issuance that can only be cleared with a ledger row. These conditions therefore prove that no config PUT was ever sent onto a clone that exists, so the first send is not a replay. WP-01B defines admission for such a continuation. Until then, `config_unissued` waits for an operator.
7. **Replacement equivalents.** A request phase holds a chain of one or more issuances. WP-01B MUST enumerate them from `manager.go`; for example, `move_requested` is `move` and, on the `moveNeedsAttach` path (`manager.go:722`), `attach`, a config PUT. Within a phase the chain advances by atomic handoff. The phase advances, or the row completes, only in the UPDATE that settles the phase's final issuance as `succeeded`. Trigger `srr_phase_needs_settlement` checks "an open issuance settled as `succeeded`"; that it is the *final* one is the store's duty, covered by tests. A recovery that settles a non-final issuance leaves the phase unchanged with no open issuance. A recovery that settles the final one advances the phase and issues nothing. Either way the binding stays UNKNOWN until a requested continuation (the same never-sent proof, on the replacement row and kind) or an operator acts. After completion the new generation is CREATING with no binding issuance. It leaves `create` only through the replacement's settled `config`, linked to this binding, VMID and generation exactly as "Amendment R5-A1", C1 specifies (R5 said "its own `config` issuance (item 3)", which the replacement chain never provides).
8. **Unenumerated mutations.** A mutation that cannot be given its own issuance is not sent; the operation fails closed before it.

Reading the config back and finding the target values is **not** settlement, for the same reason a guest status read is not: a buffered PUT or another writer can still change it later. The read-back stays a post-settlement identity check only. Whether the installed PVE answers this PUT synchronously or with a task was not tested, and no runtime experiment is authorized here. The contract fails closed either way: if the PUT returns a UPID, the UPID is recorded and S1 applies.

**Settlement ledger (R3-1, R5-2).** Table `session_op_settlements` replaces R3's `session_settled_tasks`. Every settlement inserts exactly one row in its settlement transaction: `op_id` (primary key, so each issuance settles once), the row key and generation, kind, VMID, issued revision, `evidence` (`S0` or `S1`), `upid` (UNIQUE, non-NULL exactly for S1), `outcome` (`succeeded`, `failed` or `rejected`) and `settled_revision`. A UPID that is already present cannot be inserted again, so that transaction aborts: a UPID is evidence for at most one issuance, ever. Rows are never updated or deleted.

S is S0 or S1; nothing else (R5-1).

- **S0, definite response (R5-1; resolves the R4 review's I16 vs. synchronous-response note).** The sender received, on its own call, a complete and decodable HTTP response to that exact request. A 2xx to a request that runs synchronously settles it as `succeeded`. A 4xx to any request settles it as `rejected` (R4-4 contract: completed without effect). A 2xx carrying a UPID is not settlement; it records the UPID for S1. A 5xx, a timeout, a transport error or an undecodable body is ambiguous. A response proves that the request was processed. It proves that no later copy can act only because no later copy exists: WP-01B MUST send each mutating request exactly once, on its own connection, with no transport retry, reconnect or redirect, and a test makes the fake PVE count arrivals per issuance. S0 exists only in the sending process; a response lost to a crash is ambiguous.
- **S1, correlated task end.** The Controller records the UPID durably (`pending_task_upid` or `phase_task_upid`) in its own transaction immediately after `postTask` returns, before `waitTask`; that write CAS-checks `pending_op_id`/`phase_op_id` and leaves the issuance fields unchanged. `GET /nodes/{node}/tasks/{upid}/status` must report `stopped` with an exit status, **and** the task's `type`, `id` (VMID) and `user` must equal the issuance record's kind, VMID and the Controller token. A mismatch is an invariant violation (no write, event), never settlement. The UPID came from the response to the only copy of the request, so its task's end is final for that request.
- **S2, history correlation: DISABLED (R4-1).** R3's history query (type, VMID, token, start ≥ `issued_at − skew_max`, UPID unconsumed) is withdrawn. Its argument (a) was false: an earlier operation A settled by **S3** never learned its UPID, so A's task stays unconsumed in history. Falsification trace (R3 review): A `stop` issued; A's task starts at t=10, ends at t=11; A's response is lost; A settles through a reboot (S3) at t=12 without consuming its UPID; B `stop` is issued at t=13 and is still buffered; with `skew_max = 5` the window starts at t=8, and A's ended task is the sole matching unconsumed candidate. S2 would settle B on A's task, and B's buffered request could still act later. Type, VMID, token, start time and an exclusive token cannot distinguish A's task from B's, because nothing B sent is carried in the task. No other correlation key exists today (PVE tasks have no client-supplied request id). So S2 is removed: the code has no history-correlation path, no configuration enables one, and a lost response leaves the operation UNKNOWN (R5-1: S3 is disabled too). Re-introduction needs a separate design that names a key carried from the request into the task record and proves exclusion of every earlier task, including tasks of operations settled by S3, with a falsification trace like the one above; no runtime experiment is authorized here.
- **S3, host fence: DISABLED (R5-1).** R4 settled when the node boot time was later than `issued_at + skew_max`. That orders the reboot after the issuance *write*, not after the last possible *submission*. Falsification trace (R4 review P1-1): the issuance commits at t0. The sending goroutine is suspended (scheduler stall, cgroup freeze, VM pause) for longer than `skew_max`. The node reboots at t1. The sender resumes, dials the new boot and submits at t2 > t1. The response is lost, and the Controller restarts. Because t1 > t0 + `skew_max`, R4 settles, yet the request sent at t2 can still act. No timestamp or clock bound can order a reboot after a submission that has not happened yet. A sound fence needs two things. (a) **Sender revocation:** a point after which nothing can submit the request. (b) **A fence after that point:** a change of the target node's boot, observed causally after (a), with proof that nothing carries the request across it. Candidate primitives exist, but none is proved here. For (a), the instance lock ("Operation admission") plus an instance id in the issuance. For (b), an `uptime` regression relative to an observation recorded after (a); this needs no clock comparison, but it holds only if all three of these are true: the API reads `uptime` live per request; the Controller's API endpoint is the target node itself (a `pveproxy` on another node survives the target's reboot and can forward a buffered request afterwards); and the guest is not HA-managed (PVE HA keeps the requested state in the cluster filesystem across a reboot). None of these was verified; no source or runtime access was authorized. So S3 is disabled: no code path settles from a reboot, a boot time, `uptime` or `issued_at`. The Controller never triggers a reboot. Re-introducing it (S3′) needs a separate design that proves (a) and (b) on the installed version and uses this trace as its falsification test.
- **S4, operator restart fence: DISABLED (R3-2).** R2's claim that restarting `pveproxy`/`pvedaemon` drops every queued request is withdrawn. Upstream Proxmox source (`PVE/Service/pvedaemon.pm`, `PVE/Daemon.pm`; cited in the R2 Codex review) supports a restart that keeps old workers and their sockets alive (`leave_children_open_on_reload`), and a task already forked keeps running regardless. A human attestation records that a restart happened, not that the request can no longer act. No fence API, no `fenced_at` column. S4 can be re-introduced only by a separate design that names a stop/drain boundary covering (i) requests buffered in pveproxy, (ii) retained or reloaded daemon workers and (iii) tasks already forked, and that is verified on the installed package version by a lease-holding operator. No such experiment is authorized by this design.

With S, the outcome is decided by the settled request's own result (the S0 response, or the S1 task exit status), plus the existing identity and readiness observations of the guest. The settlement transaction re-reads the full decision tuple, including the issuance record and, for a phase, the replacement row's `runtime_binding_id, target_generation, revision, phase, phase_op_id, target_vmid, phase_task_upid`; any difference aborts. It then inserts the ledger row, clears every issuance field and the UPID together, and writes the resolved state.

**Unavailable recovery (R5-1).** With S2, S3 and S4 disabled, an operation whose outcome is ambiguous has **no automatic settlement in WP-01**. Ambiguous means no complete response and no recorded UPID; this covers every ambiguous config PUT and every POST whose response was lost. The safe behaviour:

- the binding stays UNKNOWN, with `pending_operation`, the issuance and the phase intact;
- the lifecycle reconciler inserts a deduplicated `runtime.reconcile_unresolved` and projects the Session to UNKNOWN (R3-4);
- admission refuses every operation on that epoch except reads;
- nothing is retried or replayed.

There are only two ways out. One is S1 becoming observable, which needs a UPID recorded before the crash. The other is a reserved, human-gated operator settlement in a later WP that meets the S3′ obligations. A node reboot, a daemon restart, an attestation and elapsed time are not ways out. This is a deliberate availability cost.

| Pending | Resolves to | Evidence required |
| --- | --- | --- |
| `allocate` (UNKNOWN) | ALLOCATING | none external: no clone was ever requested (existing) |
| `create`, `clone` settled | same `create`, next substage | in-process: atomic handoff to `config`; recovery: `config_unissued`, stays UNKNOWN (R5-3) |
| `create`, `config` settled `succeeded` | STARTING (in-process) / READY or STOPPED (recovery) | S on the `config` issuance; identity verified; workspace volume read (existing checks) |
| `create`, `config` rejected (S0 4xx) | FAILED | the S0 response; no retry |
| `create`, `config_unissued` or `create_unresolved` (for example clone task failed) | stays UNKNOWN | never re-clone, never PUT from recovery (existing; R5-3); operator, or a requested continuation (R5-3 item 6) |
| `start` | READY | S; running; identity and readiness |
| `start` | STOPPED | S1 with the task ended in error, or S0 `rejected`; stopped; identity |
| `stop` | STOPPED (sets `stopped_at`, `stopped_revision`) | S; stopped; identity |
| `stop` | READY | S1 with the task ended in error, or S0 `rejected`; running; readiness |
| `delete` | DELETED | S; `RuntimeMissing` (nextid-proven) |
| `replace`, phase `reserved`/`target_reserved` | per `advanceReplacement` | none external (no clone requested yet) |
| `replace`, `clone_requested` / `move_requested` / `destroy_requested` | next issuance in the phase, next phase, or complete | S on that phase's issuance (`phase_op_id`, kind, target VMID, UPID) as `succeeded`, CAS on the replacement row's `revision` and `phase_op_id`; the phase advances only on its final issuance; recovery issues nothing (R5-3); `destroy_requested` also needs the old VMID `RuntimeMissing` |
| anything else, or no S | stays UNKNOWN | event; operator |

A guest status that already equals the target (for example running after a pending `start`) is still not S: if something else started the guest, our buffered request could act later. The Stop-of-stuck-start path (`manager.go:887-895`) and the replacement check (`:741`) MUST also require S instead of "no active task".

### Reconciler contract (WP-01C)

- **Inputs:** durable rows (`sessions`, `session_epochs`, `session_runtime_bindings`, `session_runtime_binding_history`, `session_runtime_replacements`) plus read-only observation: PVE guest status, `ActiveTasks` and the `nextid` absence proof for the binding's VMID, and `thread/list` for E4/E5 only.
- **Outputs:** only the write-discipline transactions for E3 (startup case), E4, E5, E6, the Session projection, and deduplicated `session_events`. It MUST NOT call a mutating PVE API, `thread/start`, `turn/*`, login, or the binding transition functions. Binding recovery stays with `Manager.Reconcile`, which the reconciler may invoke as a caller (it takes the admission slot like any operation).
- **Order within one Session:**
  1. If the binding has `pending_operation != ''` or an open replacement phase, call `Manager.Reconcile` (subject to the settlement rule). Re-read the tuple. If the operation is still pending (R3-4), **do not return**: skip steps 2 and 3 and go to step 4, the **pending projection**. The fence (`pending_operation`, issuance record, phase, UPID) is kept untouched.
  2. If the binding is READY or STOPPED with an empty `pending_operation`, `foreign_write=0`, and `Observe` returns `RuntimeMissing`, call `Manager.ReconcileLost` (D34), re-read the tuple, and continue with step 3 in the same pass (R5, R4 review note: R4 said "stop this pass", which contradicted L3-d's three changes in one pass; L3-d stands). Steps 1 and 2 are exclusive: `ReconcileLost` never runs while any operation or replacement phase is pending.
  3. Apply the epoch rules (E4/E5/E6, stray rule). Never while step 1 left an operation pending.
  4. Apply the Session projection.

**Pending projection (R3-4).** While a binding operation is pending, the only reconciler write is the Session projection, and it is the table's row for the binding's current state: binding UNKNOWN (startup-converted or unresolved) → Session UNKNOWN; binding in an in-process state held by a live admission slot (CREATING, STARTING, STOPPING, RESUMING, REPLACING, DELETING) → the in-flight row. The epoch is not written (binding UNKNOWN never changes the epoch, E-rules above); its state is consistent because the projection maps (B UNKNOWN, any E) to Session UNKNOWN, and because E2, E4 and E5 all require `pending_operation=''` and `pending_op_id IS NULL`, so no activation, no intent clear and no `thread/start` (whose admission needs B READY with nothing pending) can happen while the fence is held. The Session is therefore never left ACTIVE/READY over an UNKNOWN binding (I1, L4-g2). The projection write uses the write discipline, including the issuance record in the tuple, so it cannot commit across a settlement.

**Thread-service UNKNOWN projection (R3-4).** E3 and E3s write the epoch and the Session projection (Session → UNKNOWN) and both events in one transaction. The deployed `MarkSessionEpochThreadUnknown` writes the epoch only; WP-01B MUST extend it.
- **Idempotency (L6):** a pass over an already-projected database performs zero writes and inserts zero `session_events`. Two concurrent reconcilers produce exactly the writes and events of one, by the write discipline and deterministic event ids.
- **Triggers:** Controller start (sweep every Session that is not DELETED); after every binding transition committed by `Manager`; after every thread-service call; and periodically. The interval is configuration; correctness does not depend on it.
- **Startup (L4):** before opening the database for writing, take the instance lock (R5-1; refuse to start if it is held); then, before admitting API requests, (a) apply E3 to every STARTING epoch with intent set and thread empty; (b) move every binding whose `pending_operation != ''` and that is not already UNKNOWN to UNKNOWN by CAS, keeping `pending_operation` and the full issuance record unchanged (only `state`, `revision`, `updated_at` change; each in-flight state → UNKNOWN is already allowed by `validSessionRuntimeTransition`), and project its Session to UNKNOWN in the same transaction (R3-4); (c) treat bootstrap checkpoints in INTENT as UNKNOWN; (d) run the mixed-writer preflight ("Rollback and mixed-writer safety") and refuse to start on failure. These are database writes only. Resolution then follows the settlement table; anything without S stays UNKNOWN, and admission refuses every operation that would need it resolved.

### Lost runtime (review finding 5, D34)

The original L3-d left a READY binding whose guest is definitively gone with no owner, because `Manager.Reconcile` refuses READY with an empty pending operation. Owner: a new observation-only `Manager.ReconcileLost(session, epoch)`.

- Guard, re-checked in one transaction: binding READY or STOPPED, `pending_operation=''`, `pending_op_id IS NULL`, `foreign_write=0`, and `id, generation, vmid, revision` equal to the values read before observing.
- Evidence: `Observe` returns `RuntimeMissing` (nextid-proven global absence, `proxmox.go:640`); the binding has no `pending_task_upid` and no open replacement row; no task for the VMID is active. R2 clears `pending_operation` only on settlement evidence S. An empty pending operation therefore means that every request the Controller sent for this binding has settled, and none can recreate or start the guest later. A 403/404/500 alone is not evidence. The observation is bound to the binding tuple (write discipline).
- Write: binding → FAILED (new READY→FAILED and STOPPED→FAILED edges, reachable only through this function), plus a `runtime.lost` event. No PVE call; nothing is replayed or re-cloned. FAILED keeps the VMID reserved. If the generation's `network_enabled` checkpoint is INTENT or UNKNOWN, the event says so and the VMID stays held after any later Delete attempt (R5-A2, C6).
- Then E6 sets the epoch FAILED, and the projection gives Session ERROR. `workspace_volume_id` is kept: the `pool` volume may outlive the guest, and only an operator Delete (which discards it, D5) or a manual check may clear it. Binding history is unchanged, because no deletion happened through the Controller. A second pass sees FAILED/FAILED/ERROR and writes nothing.

### Operation admission (D7, D31; review finding 3)

One lifecycle operation per epoch, across all three services. WP-01B adds one in-process **admission registry** keyed by `(session_id, epoch_id)`, injected into `Manager`, the thread service and the account service. It replaces `Manager.beginOperation`, the thread service's per-epoch mutex and the login map's role as the exclusion guard. A slot is held until the operation's last external effect ends; for a device login that is the detached `await` goroutine, not the HTTP request. The registry never waits; a busy slot gives 409.

The registry is not durable. Across restarts and the D31 single-process boundary, the durable cross-table fences below are the source of truth.

**Instance lock (R5-1, D31).** The Controller takes an exclusive, non-blocking `flock` on a fixed lock file beside its database before it opens the database for writing. It holds the lock for its whole life on a close-on-exec descriptor, never unlocks it, and refuses to start if the lock is held. The kernel releases the lock only when the holder's last descriptor closes, which for this process means exit. A holder therefore proves that every earlier Controller process on this database has exited, with all its goroutines, which makes D31's single-process boundary checkable. E5's sender revocation relies on it across restarts. It is not a PVE settlement fence: a request that a dead process already handed to the kernel can still arrive (S3 above).

Each durable fence runs inside the operation's first write transaction:

- E1 (intent) requires binding READY and `pending_operation=''`.
- The Stop, Replace and Delete first writes (binding → STOPPING / REPLACING / DELETING) require that the epoch is not `thread_start_in_flight` (state STARTING with intent set and thread empty). An UNKNOWN epoch does not block them; startup E3 turns every in-flight epoch into UNKNOWN. Replace additionally requires no intent and no thread (D32), checked in the same transaction as the REPLACING CAS and before any PVE call.
- Login has no durable record of the login itself. While it runs it is fenced by the registry. R5-A1 (C8) adds the non-secret `login_fence_*` tuple on the epoch, written in the admission transaction before the first external effect. A restart ends the in-process login (L4-c) but not a set fence, and a login process on a stopped guest dies with the guest only when the Controller-side sender is also revoked (R5-A1, C8).

| Operation | Admitted when (current epoch E, binding B), plus a free slot | Otherwise |
| --- | --- | --- |
| Login start | B READY, `pending_operation=''`; E STARTING with no intent, no thread and no stray (R5-A2, C8); no login fence on E (R5-A1, C8) | 409 (`login_identity_pinned` for a pinned epoch) |
| Account read | B READY, `pending_operation=''`; E STARTING or ACTIVE; no login fence on E (R5-A1, C8). A read never changes credentials | 409 |
| Thread start | B READY; E STARTING; no intent; no login fence; feature gate on (off until G-LIFECYCLE, D23) | 409 |
| Thread reconcile | E UNKNOWN; B READY; no login fence | 409 |
| Stop | binding rules as today; E not terminal; E not `thread_start_in_flight` | 409 |
| Resume | B STOPPED; E not terminal | 409 |
| Replace (D4) | B READY or STOPPED, and E has no intent and no thread (D32), and no login fence, checked atomically with the REPLACING CAS | 409, no PVE call |
| Delete (D5) | B STOPPED or FAILED (existing); E not `thread_start_in_flight`; no login fence; the `network_enabled` checkpoint of the binding and generation absent or COMPLETE (R5-A1, C6, C8; the database also refuses the DELETED write, R5-A2) | 409 |
| `Manager.Reconcile` / `ReconcileLost` | slot free | 409 |
| Lifecycle reconciler epoch/Session writes | always; takes no slot and writes only by the write discipline | — |

Stop with an UNKNOWN epoch (intent set, no thread) *is* admitted: it is the fence path for E5. What it must not race is a live in-process `thread/start`, which holds the slot.

### Replace and the rootfs CODEX_HOME (D32)

Replace creates a new generation, which means a new CODEX_HOME path on a new rootfs, and D4 destroys the old rootfs with its login and thread history. This also conflicts with the rule above: "Do not make an LXC root filesystem the only copy of important work". Without changing D4 or the CODEX_HOME location, the consequences are:

- Replace is refused for an epoch with a recorded intent or a bound thread. Otherwise the D8 thread would be orphaned and a second `thread/start` for the same epoch would become possible, violating D14.
- Replace of a STARTING epoch without intent is allowed. The guest login is lost and must be repeated; it is observed through `account/read`, never assumed.
- A runtime lost after a thread exists is recovered by ending that epoch (E6 after Delete or `ReconcileLost`, or the future E7) and creating a new epoch on a new binding. The new epoch gets a new thread. The old thread is never resumed (D8, hard invariant 3).
- Moving CODEX_HOME onto the workspace volume would change the accepted architecture, because credentials would then live on the durable `pool` dataset that Replace moves. D32 lists it as an open option for a human decision; this design does not adopt it.

### Schema changes for WP-01B (R2 P1-2, item 9; revised R3, R5)

One new migration (schema 17), additive only. It runs in one transaction with the existing migration runner. New columns are nullable with no backfill, except the `revision`/`foreign_write` counters, which take constant defaults:

```sql
-- sessions and epochs: versions and foreign-writer detection (R3-ABA, R3-3)
ALTER TABLE sessions       ADD COLUMN revision INTEGER NOT NULL DEFAULT 0;
ALTER TABLE session_epochs ADD COLUMN revision INTEGER NOT NULL DEFAULT 0;
ALTER TABLE sessions       ADD COLUMN foreign_write INTEGER NOT NULL DEFAULT 0;
ALTER TABLE session_epochs ADD COLUMN foreign_write INTEGER NOT NULL DEFAULT 0;
-- epoch thread start
ALTER TABLE session_epochs ADD COLUMN thread_start_generation TEXT;            -- binding generation at E1
ALTER TABLE session_epochs ADD COLUMN thread_start_binding_revision INTEGER;   -- binding revision at E1
ALTER TABLE session_epochs ADD COLUMN thread_start_stray_thread_id TEXT;       -- E3s; never cleared by automation
CREATE TABLE session_schema_guard (id INTEGER PRIMARY KEY CHECK (id = 1), min_writer_schema INTEGER NOT NULL);
INSERT INTO session_schema_guard VALUES (1, 17);
CREATE UNIQUE INDEX session_epochs_one_nonterminal_per_session
  ON session_epochs(session_id) WHERE state NOT IN ('FAILED', 'STOPPED');
-- bindings and replacement rows: the literal set below
```

No `fenced_at` column (S4 disabled, R3-2), no boot-time column (S3 disabled, R5-1). `session_settled_tasks` (R3) is replaced by `session_op_settlements` (R5-2). The proposed amendment R5-A1 (below, not yet accepted) adds `session_runtime_bindings.tail_op_id`, three `session_epochs.login_fence_*` columns, the table `session_login_fence_clearances` and the triggers in its own literal set; it replaces `srb_create_needs_config`.

Triggers. `sessions` and `session_epochs` get the same `foreign_mark`, `foreign_insert` and `quarantine_sticky` triggers as bindings, keyed by `id`, with `row_generation = ''` in the clearance. They carry no issuance. For bindings and replacement rows, the block between the two marker comments is the literal migration text. The R5 probe (`docs/agents/tasks/2026-10-04-wp01a-r5-claude.md`) extracts it from this file and executes it verbatim against in-memory tables. R4's replacement set referred to an `id` column that the table does not have. Here every replacement trigger uses the real key.

```sql
-- BEGIN R5 LITERAL SCHEMA-17 ISSUANCE SET
-- bindings: version, quarantine flag, stop fence, issuance record (R3-1, R3-3, R4-2, R5-2)
ALTER TABLE session_runtime_bindings ADD COLUMN revision INTEGER NOT NULL DEFAULT 0;
ALTER TABLE session_runtime_bindings ADD COLUMN foreign_write INTEGER NOT NULL DEFAULT 0;
ALTER TABLE session_runtime_bindings ADD COLUMN stopped_at TEXT;               -- most recent entry into STOPPED; never cleared
ALTER TABLE session_runtime_bindings ADD COLUMN stopped_revision INTEGER;      -- binding revision of that entry; never cleared
ALTER TABLE session_runtime_bindings ADD COLUMN pending_op_id TEXT;
ALTER TABLE session_runtime_bindings ADD COLUMN pending_op_kind TEXT;
ALTER TABLE session_runtime_bindings ADD COLUMN pending_op_vmid INTEGER;
ALTER TABLE session_runtime_bindings ADD COLUMN pending_op_issued_at TEXT;
ALTER TABLE session_runtime_bindings ADD COLUMN pending_op_issued_revision INTEGER;
ALTER TABLE session_runtime_bindings ADD COLUMN pending_task_upid TEXT;
-- replacement rows, keyed by (runtime_binding_id, target_generation); the table has no id column
ALTER TABLE session_runtime_replacements ADD COLUMN revision INTEGER NOT NULL DEFAULT 0;
ALTER TABLE session_runtime_replacements ADD COLUMN foreign_write INTEGER NOT NULL DEFAULT 0;
ALTER TABLE session_runtime_replacements ADD COLUMN phase_op_id TEXT;
ALTER TABLE session_runtime_replacements ADD COLUMN phase_op_kind TEXT;
ALTER TABLE session_runtime_replacements ADD COLUMN phase_target_vmid INTEGER;
ALTER TABLE session_runtime_replacements ADD COLUMN phase_op_issued_at TEXT;
ALTER TABLE session_runtime_replacements ADD COLUMN phase_op_issued_revision INTEGER;
ALTER TABLE session_runtime_replacements ADD COLUMN phase_task_upid TEXT;
-- settlement ledger (R5-2; replaces session_settled_tasks): one row per settled issuance, insert-only
CREATE TABLE session_op_settlements (
  op_id TEXT PRIMARY KEY,
  table_name TEXT NOT NULL CHECK (table_name IN ('session_runtime_bindings', 'session_runtime_replacements')),
  row_id TEXT NOT NULL, row_generation TEXT NOT NULL,
  kind TEXT NOT NULL, vmid INTEGER NOT NULL, issued_revision INTEGER NOT NULL,
  evidence TEXT NOT NULL CHECK (evidence IN ('S0', 'S1')),
  upid TEXT UNIQUE, node TEXT,
  outcome TEXT NOT NULL,
  settled_revision INTEGER NOT NULL, settled_at TEXT NOT NULL,
  CHECK ((evidence = 'S1') = (upid IS NOT NULL)),
  CHECK ((evidence = 'S0' AND outcome IN ('succeeded', 'rejected'))
      OR (evidence = 'S1' AND outcome IN ('succeeded', 'failed'))));
CREATE TRIGGER sos_insert_only_update BEFORE UPDATE ON session_op_settlements
  BEGIN SELECT RAISE(ABORT, 'schema17: settlement ledger is insert-only'); END;
CREATE TRIGGER sos_insert_only_delete BEFORE DELETE ON session_op_settlements
  BEGIN SELECT RAISE(ABORT, 'schema17: settlement ledger is insert-only'); END;
-- A replacing INSERT deletes the conflicting ledger row without running the
-- DELETE trigger (recursive_triggers OFF), silently consuming a settled UPID
-- twice. Refuse any insert whose op_id or non-NULL UPID already exists, before
-- the replace-delete can run. The REPLACE itself then aborts; the store-level
-- rule is unchanged: settlement code uses ordinary INSERT only.
CREATE TRIGGER sos_insert_conflict_refused BEFORE INSERT ON session_op_settlements
  WHEN EXISTS (SELECT 1 FROM session_op_settlements s
        WHERE s.op_id = NEW.op_id
           OR (NEW.upid IS NOT NULL AND s.upid = NEW.upid))
  BEGIN SELECT RAISE(ABORT, 'schema17: settled issuance or task cannot be replaced'); END;
-- R4-2: quarantine is sticky; the only clearance is a matching row here (row_generation '' except for replacement rows)
CREATE TABLE session_quarantine_clearances (
  table_name TEXT NOT NULL, row_id TEXT NOT NULL, row_generation TEXT NOT NULL DEFAULT '',
  cleared_revision INTEGER NOT NULL,
  operator TEXT NOT NULL, reason TEXT NOT NULL, cleared_at TEXT NOT NULL,
  PRIMARY KEY (table_name, row_id, row_generation, cleared_revision));
-- bindings: a writer that does not advance revision is a pre-17 writer
CREATE TRIGGER srb_foreign_open_op BEFORE UPDATE ON session_runtime_bindings
  WHEN NEW.revision = OLD.revision AND OLD.pending_op_id IS NOT NULL
  BEGIN SELECT RAISE(ABORT, 'schema17: open operation; pre-17 writer refused'); END;
CREATE TRIGGER srb_foreign_mark AFTER UPDATE ON session_runtime_bindings
  WHEN NEW.revision = OLD.revision
  BEGIN UPDATE session_runtime_bindings SET revision = OLD.revision + 1, foreign_write = 1 WHERE id = NEW.id; END;
CREATE TRIGGER srb_foreign_insert AFTER INSERT ON session_runtime_bindings
  WHEN NEW.revision = 0
  BEGIN UPDATE session_runtime_bindings SET revision = 1, foreign_write = 1 WHERE id = NEW.id; END;
CREATE TRIGGER srb_quarantine_sticky BEFORE UPDATE ON session_runtime_bindings
  WHEN OLD.foreign_write = 1 AND NEW.foreign_write IS NOT 1
   AND NOT EXISTS (SELECT 1 FROM session_quarantine_clearances c
        WHERE c.table_name = 'session_runtime_bindings' AND c.row_id = OLD.id AND c.row_generation = ''
          AND c.cleared_revision = OLD.revision)
  BEGIN SELECT RAISE(ABORT, 'schema17: quarantine is sticky'); END;
-- bindings: issuance is all-or-none (R5-2)
CREATE TRIGGER srb_issuance_shape_insert BEFORE INSERT ON session_runtime_bindings
  WHEN NOT ((NEW.pending_op_id IS NULL AND NEW.pending_op_kind IS NULL AND NEW.pending_op_vmid IS NULL
             AND NEW.pending_op_issued_at IS NULL AND NEW.pending_op_issued_revision IS NULL
             AND NEW.pending_task_upid IS NULL)
         OR (NEW.pending_op_id IS NOT NULL AND NEW.pending_op_kind IS NOT NULL AND NEW.pending_op_vmid IS NOT NULL
             AND NEW.pending_op_issued_at IS NOT NULL AND NEW.pending_op_issued_revision IS NOT NULL
             AND NEW.pending_operation <> ''))
  BEGIN SELECT RAISE(ABORT, 'schema17: issuance is all-or-none'); END;
CREATE TRIGGER srb_issuance_shape_update BEFORE UPDATE ON session_runtime_bindings
  WHEN NOT ((NEW.pending_op_id IS NULL AND NEW.pending_op_kind IS NULL AND NEW.pending_op_vmid IS NULL
             AND NEW.pending_op_issued_at IS NULL AND NEW.pending_op_issued_revision IS NULL
             AND NEW.pending_task_upid IS NULL)
         OR (NEW.pending_op_id IS NOT NULL AND NEW.pending_op_kind IS NOT NULL AND NEW.pending_op_vmid IS NOT NULL
             AND NEW.pending_op_issued_at IS NOT NULL AND NEW.pending_op_issued_revision IS NOT NULL
             AND NEW.pending_operation <> ''))
  BEGIN SELECT RAISE(ABORT, 'schema17: issuance is all-or-none'); END;
-- bindings: an open issuance and its context are immutable; a recorded UPID is set once
CREATE TRIGGER srb_issuance_immutable BEFORE UPDATE ON session_runtime_bindings
  WHEN OLD.pending_op_id IS NOT NULL AND NEW.pending_op_id IS NOT NULL
   AND (NEW.pending_op_id IS NOT OLD.pending_op_id OR NEW.pending_op_kind IS NOT OLD.pending_op_kind
        OR NEW.pending_op_vmid IS NOT OLD.pending_op_vmid OR NEW.pending_op_issued_at IS NOT OLD.pending_op_issued_at
        OR NEW.pending_op_issued_revision IS NOT OLD.pending_op_issued_revision
        OR NEW.pending_operation IS NOT OLD.pending_operation OR NEW.generation IS NOT OLD.generation
        OR NEW.vmid IS NOT OLD.vmid
        OR (OLD.pending_task_upid IS NOT NULL AND NEW.pending_task_upid IS NOT OLD.pending_task_upid))
  BEGIN SELECT RAISE(ABORT, 'schema17: issuance record is immutable'); END;
-- bindings: an open issuance is cleared only against its settlement row at the current revision, never when quarantined
CREATE TRIGGER srb_issuance_settled BEFORE UPDATE ON session_runtime_bindings
  WHEN OLD.pending_op_id IS NOT NULL AND NEW.pending_op_id IS NULL
   AND (OLD.foreign_write <> 0 OR NOT EXISTS (SELECT 1 FROM session_op_settlements s
        WHERE s.op_id = OLD.pending_op_id AND s.table_name = 'session_runtime_bindings'
          AND s.row_id = OLD.id AND s.row_generation = OLD.generation
          AND s.kind = OLD.pending_op_kind AND s.vmid = OLD.pending_op_vmid
          AND s.issued_revision = OLD.pending_op_issued_revision AND s.settled_revision = OLD.revision
          AND s.upid IS OLD.pending_task_upid))
  BEGIN SELECT RAISE(ABORT, 'schema17: issuance cleared without matching settlement'); END;
CREATE TRIGGER srb_issuance_no_delete BEFORE DELETE ON session_runtime_bindings
  WHEN OLD.pending_op_id IS NOT NULL
  BEGIN SELECT RAISE(ABORT, 'schema17: open issuance cannot be deleted'); END;
-- bindings: create completes only in the write that settles its config as succeeded (R5-3)
CREATE TRIGGER srb_create_needs_config BEFORE UPDATE ON session_runtime_bindings
  WHEN NEW.revision <> OLD.revision AND OLD.pending_operation = 'create'
   AND NEW.pending_operation <> 'create' AND NEW.state <> 'FAILED'
   AND NOT (OLD.pending_op_kind IS 'config' AND NEW.pending_op_id IS NULL
        AND EXISTS (SELECT 1 FROM session_op_settlements s
                    WHERE s.op_id = OLD.pending_op_id AND s.outcome = 'succeeded'))
  BEGIN SELECT RAISE(ABORT, 'schema17: create completes only through a settled config'); END;
-- replacement rows: pre-17 writer detection and sticky quarantine
CREATE TRIGGER srr_foreign_open_op BEFORE UPDATE ON session_runtime_replacements
  WHEN NEW.revision = OLD.revision AND OLD.phase_op_id IS NOT NULL
  BEGIN SELECT RAISE(ABORT, 'schema17: open operation; pre-17 writer refused'); END;
CREATE TRIGGER srr_foreign_mark AFTER UPDATE ON session_runtime_replacements
  WHEN NEW.revision = OLD.revision
  BEGIN UPDATE session_runtime_replacements SET revision = OLD.revision + 1, foreign_write = 1
        WHERE runtime_binding_id = NEW.runtime_binding_id AND target_generation = NEW.target_generation; END;
CREATE TRIGGER srr_foreign_insert AFTER INSERT ON session_runtime_replacements
  WHEN NEW.revision = 0
  BEGIN UPDATE session_runtime_replacements SET revision = 1, foreign_write = 1
        WHERE runtime_binding_id = NEW.runtime_binding_id AND target_generation = NEW.target_generation; END;
CREATE TRIGGER srr_quarantine_sticky BEFORE UPDATE ON session_runtime_replacements
  WHEN OLD.foreign_write = 1 AND NEW.foreign_write IS NOT 1
   AND NOT EXISTS (SELECT 1 FROM session_quarantine_clearances c
        WHERE c.table_name = 'session_runtime_replacements' AND c.row_id = OLD.runtime_binding_id
          AND c.row_generation = OLD.target_generation AND c.cleared_revision = OLD.revision)
  BEGIN SELECT RAISE(ABORT, 'schema17: quarantine is sticky'); END;
-- replacement rows: phase issuance is all-or-none and only in an INTENT row in a request phase
CREATE TRIGGER srr_issuance_shape_insert BEFORE INSERT ON session_runtime_replacements
  WHEN NOT ((NEW.phase_op_id IS NULL AND NEW.phase_op_kind IS NULL AND NEW.phase_target_vmid IS NULL
             AND NEW.phase_op_issued_at IS NULL AND NEW.phase_op_issued_revision IS NULL
             AND NEW.phase_task_upid IS NULL)
         OR (NEW.phase_op_id IS NOT NULL AND NEW.phase_op_kind IS NOT NULL AND NEW.phase_target_vmid IS NOT NULL
             AND NEW.phase_op_issued_at IS NOT NULL AND NEW.phase_op_issued_revision IS NOT NULL
             AND NEW.state = 'INTENT' AND NEW.phase IN ('clone_requested', 'move_requested', 'destroy_requested')))
  BEGIN SELECT RAISE(ABORT, 'schema17: issuance is all-or-none'); END;
CREATE TRIGGER srr_issuance_shape_update BEFORE UPDATE ON session_runtime_replacements
  WHEN NOT ((NEW.phase_op_id IS NULL AND NEW.phase_op_kind IS NULL AND NEW.phase_target_vmid IS NULL
             AND NEW.phase_op_issued_at IS NULL AND NEW.phase_op_issued_revision IS NULL
             AND NEW.phase_task_upid IS NULL)
         OR (NEW.phase_op_id IS NOT NULL AND NEW.phase_op_kind IS NOT NULL AND NEW.phase_target_vmid IS NOT NULL
             AND NEW.phase_op_issued_at IS NOT NULL AND NEW.phase_op_issued_revision IS NOT NULL
             AND NEW.state = 'INTENT' AND NEW.phase IN ('clone_requested', 'move_requested', 'destroy_requested')))
  BEGIN SELECT RAISE(ABORT, 'schema17: issuance is all-or-none'); END;
CREATE TRIGGER srr_issuance_immutable BEFORE UPDATE ON session_runtime_replacements
  WHEN OLD.phase_op_id IS NOT NULL AND NEW.phase_op_id IS NOT NULL
   AND (NEW.phase_op_id IS NOT OLD.phase_op_id OR NEW.phase_op_kind IS NOT OLD.phase_op_kind
        OR NEW.phase_target_vmid IS NOT OLD.phase_target_vmid OR NEW.phase_op_issued_at IS NOT OLD.phase_op_issued_at
        OR NEW.phase_op_issued_revision IS NOT OLD.phase_op_issued_revision
        OR NEW.phase IS NOT OLD.phase OR NEW.state IS NOT OLD.state
        OR (OLD.phase_task_upid IS NOT NULL AND NEW.phase_task_upid IS NOT OLD.phase_task_upid))
  BEGIN SELECT RAISE(ABORT, 'schema17: issuance record is immutable'); END;
CREATE TRIGGER srr_issuance_settled BEFORE UPDATE ON session_runtime_replacements
  WHEN OLD.phase_op_id IS NOT NULL AND NEW.phase_op_id IS NULL
   AND (OLD.foreign_write <> 0 OR NOT EXISTS (SELECT 1 FROM session_op_settlements s
        WHERE s.op_id = OLD.phase_op_id AND s.table_name = 'session_runtime_replacements'
          AND s.row_id = OLD.runtime_binding_id AND s.row_generation = OLD.target_generation
          AND s.kind = OLD.phase_op_kind AND s.vmid = OLD.phase_target_vmid
          AND s.issued_revision = OLD.phase_op_issued_revision AND s.settled_revision = OLD.revision
          AND s.upid IS OLD.phase_task_upid))
  BEGIN SELECT RAISE(ABORT, 'schema17: issuance cleared without matching settlement'); END;
-- replacement rows: leaving a request phase, or completing, needs an issuance settled as succeeded in the same write (R5-3)
CREATE TRIGGER srr_phase_needs_settlement BEFORE UPDATE ON session_runtime_replacements
  WHEN NEW.revision <> OLD.revision
   AND OLD.phase IN ('clone_requested', 'move_requested', 'destroy_requested')
   AND (NEW.phase IS NOT OLD.phase OR NEW.state IS NOT OLD.state)
   AND NOT (OLD.phase_op_id IS NOT NULL AND NEW.phase_op_id IS NULL
        AND EXISTS (SELECT 1 FROM session_op_settlements s
                    WHERE s.op_id = OLD.phase_op_id AND s.outcome = 'succeeded'))
  BEGIN SELECT RAISE(ABORT, 'schema17: replacement phase advances only through a settled request'); END;
-- END R5 LITERAL SCHEMA-17 ISSUANCE SET
```

Pre-17 writers are not subject to `srb_create_needs_config` or `srr_phase_needs_settlement`, because they do not advance `revision`. Their writes are marked `foreign_write = 1` instead and are quarantined. They can never touch an open schema-17 issuance (`*_foreign_open_op`). Replacement rows were already undeletable (migration 14), and a COMPLETE replacement row was already immutable (migration 15).

The schema-17 store inserts with `revision = 1`, and every update sets `revision = OLD.revision + 1` and leaves `foreign_write` untouched (R4-2). SQLite's default `recursive_triggers = OFF` keeps the AFTER trigger's own UPDATE from firing it again. A pre-17 binary knows none of this, but the triggers live in the database file, so they fire for it too: it cannot touch a binding or replacement with an open schema-17 operation (the write aborts and the old binary's operation fails), and any other write it makes is marked `foreign_write = 1` and still advances `revision`, so CAS and event ids stay sound.

I3 is enforced by the partial unique index, not by an application CAS. Before creating it, the migration checks for violating rows and aborts with no partial change if any exist. Production has one epoch per Session, so the check passes there.

Semantics of NULL for existing rows, all conservative:

- `stopped_at` / `stopped_revision` NULL: no stop fence, so E5 is unavailable until the next settled stop.
- `thread_start_generation` or `thread_start_binding_revision` NULL with an intent set: treated as a generation mismatch, so E2, E4 and E5 refuse and the epoch stays UNKNOWN. Production has no intents.
- `pending_op_id` NULL with `pending_operation != ''` (a row written before schema 17, or by a foreign writer): the operation has no issuance record and no settlement is available (R5-1), so the binding stays UNKNOWN for an operator. Exceptions: `allocate`, which sent nothing; a schema-17 `create` in `config_unissued` (R5-3) or `config_settled_replaced` (R5-A1, C1); and a `settled_tail(op)` row (R5-A1, C3: `tail_op_id` names the settled ledger row of the current generation and VMID), none of which is a legacy row. Production has no pending operations.
- `pending_task_upid` / `phase_task_upid` NULL with an issuance record: S1 is unavailable. Unless the sending process observed S0, the binding stays UNKNOWN (S2 and S3 disabled, R4-1, R5-1).

### Amendment R5-A1 (sufficiency of the C1, C3, C6 and C8 supplements; C2 ordering)

**Status.** PROPOSED amendment, not accepted. The independent review `001eb15` (`docs/agents/reviews/2026-10-05-wp01a-r5-c1-c8-codex.md`) accepted the standards axis and requested changes on four spec findings: the supplements proposed in `docs/agents/reviews/2026-10-05-wp01a-r5-c1-c8-claude.md` for C1, C3, C6 and C8 are insufficient. This amendment replaces those four supplements. It does not adopt them verbatim, does not reopen the D29 acceptance of the rest of R5, and starts no full R5 redesign. C2 is only a transaction-order clarification. Everything below the literal set is design text for WP-01B/C/D; nothing is implemented or executed against a runtime. Before WP-01B finalizes any path that touches these contracts, a non-author reviewer must review the exact SHA of this amendment and its probe (`docs/agents/verification/2026-10-05-wp01a-r5-a1-probe.py.txt`).

**C1: a replaced generation leaves `create` only through exactly linked evidence.** R5 item 3 and trigger `srb_create_needs_config` require a settled `config` on the binding. A replaced generation has none on the binding: its `config` PUT is the last request of the replacement's `clone_requested` chain and settles on the replacement row (R5 line 358). The earlier supplement accepted any COMPLETE replacement row plus any `config` ledger row of that generation. Counterexample (review supplement, executed on the reduced schema): a ledger row for VMID 4021 admitted STARTING for the binding with VMID 4022. Contract:

1. **Linkage tuple.** The write is allowed only when all of these name the same binding id `I`, generation `G` and VMID `V`: the binding row (`id = I`, `generation = G`, `vmid = V`, `foreign_write = 0`); the replacement row (`runtime_binding_id = I`, `target_generation = G`, `target_vmid = V`, `state = COMPLETE`, `phase_op_id IS NULL`, `foreign_write = 0`); and a ledger row (`table_name = 'session_runtime_replacements'`, `row_id = I`, `row_generation = G`, `kind = 'config'`, `outcome = 'succeeded'`, `vmid = V`). A ledger row for another VMID, generation or kind, or a replacement row that is INTENT, quarantined or still holds an issuance, never qualifies.
2. **Consumed at most once.** The binding has no binding-keyed ledger row for `G`. Every `start` issuance on the binding either is open (`pending_op_id` non-NULL) or has a binding-keyed ledger row, so absence of both proves that no `start` was ever sent for `G`. The transition is exactly CREATING/UNKNOWN to STARTING with `pending_operation = 'start'` and `(id, generation, vmid)` unchanged. After it, UPDATE 2 opens the `start` issuance, so the replacement's ledger row can never authorize a second completion of `G`.
3. **Full-tuple CAS (store MUST).** The completing write is one transaction that re-reads and compares: the binding (`id, generation, vmid, revision, state, pending_operation = 'create', pending_op_id IS NULL, foreign_write = 0`), the replacement row (key, `target_vmid`, `state`, `revision`) and the ledger row's `op_id`; then UPDATE 1 (the transition above, no issuance), UPDATE 2 (the `start` issuance) and commit. Any difference aborts with no write. The trigger below is defence in depth and does not replace the CAS.
4. **Substage.** Add the derived substage `config_settled_replaced`: the binding is CREATING (in-process) or UNKNOWN (after a restart), has no issuance, and the whole linkage tuple of item 1 plus item 2 holds. Admission refuses everything except reads and `Manager.Reconcile`. Recovery is observation-only and issues nothing; it never reaches READY. Only a requested continuation (the Replace-retry through `provisionCloned`) may complete it, and only through the write of item 3.
5. **`config_unissued` for a replaced generation** now means: the replacement row is COMPLETE and **no** `config` ledger row exists for `(I, G)` in either table. Items 2 and 6 of "Issuance chains" read this way. Any other `create` with no open issuance is `create_unresolved`.
6. Rejected alternative: issuing a second `config` for the replaced generation. It repeats a settled PUT and contradicts item 6.

**C2: transaction order of the create completion (clarification only).** R5 item 3 already requires that `create` leaves CREATING in the write that settles `config` as `succeeded`. The ordering that makes this satisfiable is: (1) the 2xx response is held in memory; (2) every gate on STARTING runs against that held response and the observed guest (workspace volume readback, Session workspace record, `VerifyIdentity`, `VerifyIsolated`); (3) one transaction commits the ledger row, UPDATE 1 (clear the `config` issuance and write STARTING with `pending_operation = 'start'` in the same UPDATE) and UPDATE 2 (the `start` issuance). A gate that fails writes no ledger row: the binding goes UNKNOWN with `config` still open (`config_open`), which costs operator work after a successful PUT and is fail closed. A write that clears `config` as `succeeded` but keeps `create` (neither STARTING nor FAILED) is a store defect: no later write can complete the row (executed, reduced schema). It is `create_unresolved`, never `config_unissued`, because a binding-keyed `config` ledger row exists. The predicate of item 2 of "Issuance chains" therefore also requires that no `config` ledger row of either table exists for `(I, G)`.

**C3: a settled tail needs a lineage marker, not the newest ledger row.** After a request settles, bootstrap, readiness, Observe or `finishDiscard` may still run (`manager.go:322-340, 943-962, 1016`). The row is then `pending_operation = op` with no issuance, the shape R5 line 701 calls legacy. The earlier `settled_tail` predicate trusted the newest ledger row. Counterexample (review supplement): a tail finished, a writer re-admitted `start` on another VMID with no issuance, and the old ledger row still matched. Contract:

1. **Marker.** Bindings gain `tail_op_id TEXT` (non-secret, nullable). It may be set only by the UPDATE that clears the issuance it names (`NEW.tail_op_id = OLD.pending_op_id`, trigger `srb_tail_origin`; never on INSERT). While set it must satisfy `pending_operation <> ''`, no open issuance, and a `succeeded` ledger row with that `op_id` for this table, this row, **this generation and this VMID**, settled at a lower revision (`srb_tail_match`). It is frozen: the marker, `pending_operation`, `generation` and `vmid` cannot change while it is set (`srb_tail_frozen`). Any write that ends the tail (`pending_operation = ''`) or opens an issuance must clear it, because the shape rule rejects a marker beside an issuance or an empty operation. A write that drops the marker and keeps the operation leaves a legacy-shaped row: fail closed.
2. **Predicate.** `settled_tail(op)` holds only when the row has `pending_operation = op`, no issuance, `foreign_write = 0`, a non-NULL `tail_op_id`, and the named ledger row is `succeeded` for this table, row, generation and VMID with `kind` equal to the final kind of `op` (`start` gives `start`, `stop` gives `stop`, `delete` gives `destroy`). `create` has no settled tail: its settling write leaves CREATING (C2), or the row is `config_settled_replaced` (C1). The query is in the literal set comment and in the probe.
3. **Recovery of a settled tail** is observation-only (Observe, `VerifyIdentity`, `Bootstrap.Reconcile`, readiness, `finishDiscard`) and issues nothing. It is an exception to line 701 next to `allocate`, `config_unissued` and `config_settled_replaced`. A row with no marker (a re-admission, an ABA sequence, a pre-17 write, a legacy row) is legacy and stays UNKNOWN for an operator.
4. **Enforceable, not trust.** The DB refuses a forged marker, a marker for another VMID or generation, a marker beside an empty operation, and any rewrite of a marker. The admission contract (an operation is admitted only with its issuance, or as a handoff whose UPDATE 2 writes it) stays a writer duty, and the marker makes its violation fail closed instead of matching an old ledger row.
5. **Replacement rows** need no marker. Their lineage is the key `(runtime_binding_id, target_generation)`, and migration 15 already forbids a phase from regressing; `srr_phase_needs_settlement` forbids leaving a request phase without a settled issuance. A replacement tail is: a request phase, no open issuance, and a ledger row of that phase's final kind for the key with `vmid` equal to `target_vmid` (or to `vmid` for `destroy_requested`). The probe pins the regression refusal.

**C6: what the issuance rule covers, and the network-enable PUT.** The deployed non-GET PVE call sites in `internal/sessionruntime` at `589eb23` are exactly fourteen (inventory pinned by the probe): six lifecycle requests (`proxmox.go` clone 139, config 194, `move_volume` 335, attach 411, destroy 589, start/stop 600), the network-enable PUT (`bootstrap_network_stage.go:47`) and seven console-open POSTs. A new call site fails the static allowlist test until it is classified.

1. **Scope.** "Every mutating PVE request has an issuance" (I18) means the six lifecycle requests. The seven console-open POSTs (`termproxy_console.go:161` and six `bootstrap_*console*.go`) change no guest or PVE configuration: each creates a terminal proxy task whose port and ticket exist only in the response to the sender. A copy delivered after its sender is gone gives no one a usable console, and no Controller state depends on it. They are never sent while any binding or replacement issuance is open, never retried, and need no issuance.
2. **The network-enable PUT is a D6 checkpoint stage with extra fencing; it is not a lifecycle issuance and not settlement of one.** The PUT sets `link_down=0` on the `net*` keys of one owned guest. It already carries PVE's `digest` of the snapshot read in the same Apply (`bootstrap_network.go`, a compare-and-set form). Contract: the PUT is sent only with a 40-hex `digest` from a snapshot read after the checkpoint reached INTENT, once, on its own connection, with no retry, reconnect or redirect (R5 S0 rules apply). That is a contract, not an assumption about the transport.
3. **Causal argument for late delivery.** The PUT may reach PVE at any time after it was written, including after the Controller died (this is not excluded; `digest` enforcement on the installed PVE was not verified and no experiment is authorized). Let the guest at VMID `v` be `g`. Cases at delivery time: (a) `v` is still `g`: the PUT writes the release `g`'s own snapshot already described, which is idempotent; it only moves `link_down` from 1 to 0, and no request in WP-01 sets it back to 1 within a generation. Nothing the Controller decided depends on `link_down = 1` after the checkpoint reached INTENT: the four fence-bound stages (isolation, guest_identity, host_pin, image_sanitized) are claimed before `network_enabled` can be claimed (store predecessor rule), are never re-run (D6), and the coordinator claims and applies stages one at a time, in order, applying a stage only when it newly claimed it (`bootstrap.go:60-135`, pinned by the probe). Late delivery therefore invalidates no completed or future operation. (b) `v` hosts no guest: PVE rejects it. (c) `v` hosts another guest `h`: the PUT would rewrite `h`'s `net*` keys. This is the only harmful case. It requires that `g`'s guest was destroyed while the PUT might still be in flight. **Hold:** a `destroy` issuance for `g`'s guest (binding Delete, or the replacement `destroy_requested` phase for the source generation) cannot be opened while the `network_enabled` checkpoint of that binding and generation exists and is not COMPLETE (triggers `srb_destroy_net_hold`, `srr_destroy_net_hold`). An absent checkpoint means no PUT was ever claimed. COMPLETE means the single permitted copy has taken effect (Observe saw `link_down=0` on every `net*` key of the owned guest, and nothing else sets it), so no copy can arrive later. An INTENT or UNKNOWN checkpoint holds; Observe showing `link_down=1` never releases it (a buffered copy can still arrive). Stop stays admitted. If `digest` is enforced, case (c) is also refused by PVE, but nothing relies on that until a lease-holding operator verifies it.
4. **Boundaries preserved.** The checkpoint stays INTENT/UNKNOWN per D6 and is resolved only by re-observation. Observing `link_down=0` is delivery evidence for this stage only. It is not settlement, and no binding or replacement issuance may be settled from it (R5 line 379 stands). A 4xx to the PUT is a definite non-delivery but leaves the checkpoint UNKNOWN (no distinct durable record exists); the hold then needs the reserved operator action. This is a deliberate availability cost, like R5-1.

**C8: unresolved login cleanup needs a durable, tuple-exact fence.** R5 gives login no durable record and fences it only by the in-process registry, whose slot ends with the detached `await` goroutine even when `CancelDeviceCodeLogin` or `Close` failed. The deployed service admits a second login then (WP00B reproduction `opens=2`, recorded, not re-run). The earlier supplement cleared poisoning on `stopped_revision` alone and left the restart question open. A greater `stopped_revision` proves the guest stopped; it does not prove that the Controller-side sender (the SSH child and its client) can no longer submit, and a delayed submission after Resume would reach the new guest. Contract (D9 forbids persisting secrets; this marker holds none):

1. **Fence.** `session_epochs` gains `login_fence_generation`, `login_fence_vmid` and `login_fence_binding_revision` (all NULL, or all set). It is written before the first external effect of a login (before the App Server child is opened), in the admission transaction: binding READY with `pending_operation = ''`, no issuance and `foreign_write = 0`, epoch STARTING or ACTIVE, and the three values equal to the binding's current `generation`, `vmid` and `revision` (`se_login_fence_set`). It is frozen while set (`se_login_fence_frozen`). The same-transaction re-check is a store duty; SQL checks the tuple at the write.
2. **Admission.** While a fence is set: login start, account read, thread start and thread reconcile return 409; Stop and Resume are admitted; Replace and Delete are refused at admission and their `destroy` issuance cannot be opened (`srb_destroy_login_hold`, `srr_destroy_login_hold`), because a surviving sender could address a reused VMID (same reason as C6).
3. **Clearance, three ways, each by one transaction that inserts a row in `session_login_fence_clearances` for exactly the fence tuple and the epoch's current `revision` and sets the fence NULL (`se_login_fence_clear`).** (a) `clean_end`, by the owning in-process goroutine only when the end was definite: success, or a definite cancel (a JSON-RPC response) **and** `Close` returned nil (the child was reaped). A failure before the child was opened (resolve, open) wrote no request and clears the same way. An error after the child was opened without a definite JSON-RPC rejection is unresolved. SQL requires the binding still to carry the fence's generation and VMID. (b) `fenced_stop`, only in the same process lifetime that set the fence: the sender was revoked before the Stop's first write (the registry flag `login_sender_confirmed_dead`, set only when `Close` returned nil; the slot guarantees the Stop is admitted after `await` ended) **and** SQL sees the binding STOPPED, `pending_operation = ''`, no issuance, `foreign_write = 0`, same generation and VMID, and `stopped_revision` greater than the fence's binding revision. A Stop before the login has a smaller `stopped_revision` and does not qualify. (c) `operator`: reserved, human-gated, later WP, no automated caller.
4. **Restart.** A fence survives a restart and is never cleared automatically. The instance lock proves that Controller goroutines exited, not that SSH children exited (acceptance record caveat), so it is not sender revocation. After a restart with a fence set the epoch cannot log in, read the account, start a thread or reconcile one until an operator clears it; Stop and Resume remain admitted. This is rare (it needs a failed cleanup) and fail closed.
5. **Residual.** A late-delivered `StartDeviceCodeLogin` from a surviving sender returns its device code only to that sender, so nobody can authorize it; a late `Cancel` can only end a login. Neither lets the Controller act on credential state, because every operation that reads or depends on it is refused while the fence is set. `Close` returning nil must mean the child was reaped; a WP-01B test with a fake transport pins it. No guest runtime behaviour was tested.
6. Acceptance: the retained WP00B fixture (`docs/agents/verification/2026-10-05-wp00b-unresolved-login-regression.md`, staged in the recovery-evidence worktree) must show `opens` stays 1 after a failed cleanup, plus rows R5-A1-j to R5-A1-m below; removing the fence must fail them.

**Literal amendment set.** It runs after the R5 literal set in the probe. In the migration, fold the `srb_create_needs_config` replacement into the R5 block and keep the rest as written. The folded migration must pass the R5 probe and the A1 probe together (WP-01D R5-2a, on the real schema).

```sql
-- BEGIN R5-A1 LITERAL AMENDMENT SET
ALTER TABLE session_runtime_bindings ADD COLUMN tail_op_id TEXT;
ALTER TABLE session_epochs ADD COLUMN login_fence_generation TEXT;
ALTER TABLE session_epochs ADD COLUMN login_fence_vmid INTEGER;
ALTER TABLE session_epochs ADD COLUMN login_fence_binding_revision INTEGER;
CREATE TABLE session_login_fence_clearances (
  epoch_id TEXT NOT NULL, generation TEXT NOT NULL, vmid INTEGER NOT NULL,
  binding_revision INTEGER NOT NULL, cleared_epoch_revision INTEGER NOT NULL,
  reason TEXT NOT NULL CHECK (reason IN ('clean_end', 'fenced_stop', 'operator')),
  actor TEXT NOT NULL, cleared_at TEXT NOT NULL,
  PRIMARY KEY (epoch_id, generation, vmid, binding_revision, cleared_epoch_revision));
CREATE TRIGGER slfc_insert_only_update BEFORE UPDATE ON session_login_fence_clearances
  BEGIN SELECT RAISE(ABORT, 'schema17: login fence clearances are insert-only'); END;
CREATE TRIGGER slfc_insert_only_delete BEFORE DELETE ON session_login_fence_clearances
  BEGIN SELECT RAISE(ABORT, 'schema17: login fence clearances are insert-only'); END;
-- C1: a replaced generation leaves create only through exactly linked evidence
DROP TRIGGER srb_create_needs_config;
CREATE TRIGGER srb_create_needs_config BEFORE UPDATE ON session_runtime_bindings
  WHEN NEW.revision <> OLD.revision AND OLD.pending_operation = 'create'
   AND NEW.pending_operation <> 'create' AND NEW.state <> 'FAILED'
   AND NOT (OLD.pending_op_kind IS 'config' AND NEW.pending_op_id IS NULL
        AND EXISTS (SELECT 1 FROM session_op_settlements s
                    WHERE s.op_id = OLD.pending_op_id AND s.outcome = 'succeeded'))
   AND NOT (OLD.pending_op_id IS NULL AND NEW.pending_op_id IS NULL
        AND OLD.foreign_write = 0
        AND OLD.state IN ('CREATING', 'UNKNOWN') AND NEW.state = 'STARTING' AND NEW.pending_operation = 'start'
        AND NEW.generation IS OLD.generation AND NEW.vmid IS OLD.vmid
        AND NOT EXISTS (SELECT 1 FROM session_op_settlements b
                        WHERE b.table_name = 'session_runtime_bindings' AND b.row_id = OLD.id
                          AND b.row_generation = OLD.generation)
        AND EXISTS (SELECT 1 FROM session_runtime_replacements r
                    JOIN session_op_settlements s
                      ON s.table_name = 'session_runtime_replacements'
                     AND s.row_id = r.runtime_binding_id AND s.row_generation = r.target_generation
                    WHERE r.runtime_binding_id = OLD.id AND r.target_generation = OLD.generation
                      AND r.state = 'COMPLETE' AND r.foreign_write = 0 AND r.phase_op_id IS NULL
                      AND r.target_vmid = OLD.vmid
                      AND s.kind = 'config' AND s.outcome = 'succeeded' AND s.vmid = OLD.vmid))
  BEGIN SELECT RAISE(ABORT, 'schema17: create completes only through a settled config'); END;
-- C3: settled-tail lineage marker
CREATE TRIGGER srb_tail_insert_none BEFORE INSERT ON session_runtime_bindings
  WHEN NEW.tail_op_id IS NOT NULL
  BEGIN SELECT RAISE(ABORT, 'schema17: a tail marker is never inserted'); END;
CREATE TRIGGER srb_tail_origin BEFORE UPDATE ON session_runtime_bindings
  WHEN NEW.tail_op_id IS NOT NULL AND NEW.tail_op_id IS NOT OLD.tail_op_id
   AND NOT (OLD.pending_op_id IS NOT NULL AND NEW.pending_op_id IS NULL AND NEW.tail_op_id = OLD.pending_op_id)
  BEGIN SELECT RAISE(ABORT, 'schema17: a tail marker names only the issuance this write settles'); END;
CREATE TRIGGER srb_tail_match BEFORE UPDATE ON session_runtime_bindings
  WHEN NEW.tail_op_id IS NOT NULL
   AND NOT (NEW.pending_operation <> '' AND NEW.pending_op_id IS NULL
        AND EXISTS (SELECT 1 FROM session_op_settlements s
                    WHERE s.op_id = NEW.tail_op_id AND s.table_name = 'session_runtime_bindings'
                      AND s.row_id = NEW.id AND s.row_generation = NEW.generation
                      AND s.vmid = NEW.vmid AND s.outcome = 'succeeded'
                      AND s.settled_revision < NEW.revision))
  BEGIN SELECT RAISE(ABORT, 'schema17: a tail marker needs the settled ledger row of the current tuple'); END;
CREATE TRIGGER srb_tail_frozen BEFORE UPDATE ON session_runtime_bindings
  WHEN OLD.tail_op_id IS NOT NULL AND NEW.tail_op_id IS NOT NULL
   AND (NEW.tail_op_id IS NOT OLD.tail_op_id OR NEW.pending_operation IS NOT OLD.pending_operation
        OR NEW.generation IS NOT OLD.generation OR NEW.vmid IS NOT OLD.vmid)
  BEGIN SELECT RAISE(ABORT, 'schema17: a tail marker and its tuple are immutable'); END;
-- settled_tail(op), the recovery predicate (a query, shown here so the probe runs the same text):
-- SELECT 1 FROM session_runtime_bindings b JOIN session_op_settlements s ON s.op_id = b.tail_op_id
--  WHERE b.id = ?1 AND b.pending_operation = ?2 AND b.pending_op_id IS NULL AND b.foreign_write = 0
--    AND s.table_name = 'session_runtime_bindings' AND s.row_id = b.id AND s.row_generation = b.generation
--    AND s.vmid = b.vmid AND s.outcome = 'succeeded'
--    AND s.kind = CASE b.pending_operation WHEN 'start' THEN 'start' WHEN 'stop' THEN 'stop' WHEN 'delete' THEN 'destroy' END
-- C6: a destroy is held while the network release of that guest may still be in flight
CREATE TRIGGER srb_destroy_net_hold BEFORE UPDATE ON session_runtime_bindings
  WHEN OLD.pending_op_id IS NULL AND NEW.pending_op_id IS NOT NULL AND NEW.pending_op_kind = 'destroy'
   AND EXISTS (SELECT 1 FROM session_bootstrap_checkpoints c
               WHERE c.runtime_binding_id = NEW.id AND c.generation = NEW.generation
                 AND c.stage = 'network_enabled' AND c.status <> 'COMPLETE')
  BEGIN SELECT RAISE(ABORT, 'schema17: destroy is held while the network release is unresolved'); END;
CREATE TRIGGER srr_destroy_net_hold BEFORE UPDATE ON session_runtime_replacements
  WHEN OLD.phase_op_id IS NULL AND NEW.phase_op_id IS NOT NULL AND NEW.phase_op_kind = 'destroy'
   AND EXISTS (SELECT 1 FROM session_bootstrap_checkpoints c
               WHERE c.runtime_binding_id = NEW.runtime_binding_id AND c.generation = NEW.source_generation
                 AND c.stage = 'network_enabled' AND c.status <> 'COMPLETE')
  BEGIN SELECT RAISE(ABORT, 'schema17: destroy is held while the network release is unresolved'); END;
-- C8: durable, tuple-exact login fence
CREATE TRIGGER se_login_fence_shape_insert BEFORE INSERT ON session_epochs
  WHEN NOT (NEW.login_fence_generation IS NULL AND NEW.login_fence_vmid IS NULL AND NEW.login_fence_binding_revision IS NULL)
  BEGIN SELECT RAISE(ABORT, 'schema17: a login fence is never inserted'); END;
CREATE TRIGGER se_login_fence_shape_update BEFORE UPDATE ON session_epochs
  WHEN NOT ((NEW.login_fence_generation IS NULL AND NEW.login_fence_vmid IS NULL AND NEW.login_fence_binding_revision IS NULL)
         OR (NEW.login_fence_generation IS NOT NULL AND NEW.login_fence_vmid IS NOT NULL
             AND NEW.login_fence_binding_revision IS NOT NULL))
  BEGIN SELECT RAISE(ABORT, 'schema17: login fence is all-or-none'); END;
CREATE TRIGGER se_login_fence_set BEFORE UPDATE ON session_epochs
  WHEN OLD.login_fence_generation IS NULL AND NEW.login_fence_generation IS NOT NULL
   AND NOT (NEW.state IN ('STARTING', 'ACTIVE')
        AND EXISTS (SELECT 1 FROM session_runtime_bindings b
                    WHERE b.epoch_id = NEW.id AND b.generation = NEW.login_fence_generation
                      AND b.vmid = NEW.login_fence_vmid AND b.revision = NEW.login_fence_binding_revision
                      AND b.state = 'READY' AND b.pending_operation = '' AND b.pending_op_id IS NULL
                      AND b.foreign_write = 0))
  BEGIN SELECT RAISE(ABORT, 'schema17: a login fence is set only against the READY binding tuple'); END;
CREATE TRIGGER se_login_fence_frozen BEFORE UPDATE ON session_epochs
  WHEN OLD.login_fence_generation IS NOT NULL AND NEW.login_fence_generation IS NOT NULL
   AND (NEW.login_fence_generation IS NOT OLD.login_fence_generation
        OR NEW.login_fence_vmid IS NOT OLD.login_fence_vmid
        OR NEW.login_fence_binding_revision IS NOT OLD.login_fence_binding_revision)
  BEGIN SELECT RAISE(ABORT, 'schema17: a login fence is immutable'); END;
CREATE TRIGGER se_login_fence_clear BEFORE UPDATE ON session_epochs
  WHEN OLD.login_fence_generation IS NOT NULL AND NEW.login_fence_generation IS NULL
   AND NOT EXISTS (SELECT 1 FROM session_login_fence_clearances c
        WHERE c.epoch_id = OLD.id AND c.generation = OLD.login_fence_generation
          AND c.vmid = OLD.login_fence_vmid AND c.binding_revision = OLD.login_fence_binding_revision
          AND c.cleared_epoch_revision = OLD.revision
          AND (c.reason = 'operator'
            OR (c.reason = 'clean_end'
                AND EXISTS (SELECT 1 FROM session_runtime_bindings b
                            WHERE b.epoch_id = OLD.id AND b.generation = c.generation AND b.vmid = c.vmid
                              AND b.foreign_write = 0))
            OR (c.reason = 'fenced_stop'
                AND EXISTS (SELECT 1 FROM session_runtime_bindings b
                            WHERE b.epoch_id = OLD.id AND b.generation = c.generation AND b.vmid = c.vmid
                              AND b.state = 'STOPPED' AND b.pending_operation = '' AND b.pending_op_id IS NULL
                              AND b.foreign_write = 0 AND b.stopped_revision > c.binding_revision))))
  BEGIN SELECT RAISE(ABORT, 'schema17: a login fence clears only with a matching clearance'); END;
CREATE TRIGGER srb_destroy_login_hold BEFORE UPDATE ON session_runtime_bindings
  WHEN OLD.pending_op_id IS NULL AND NEW.pending_op_id IS NOT NULL AND NEW.pending_op_kind = 'destroy'
   AND EXISTS (SELECT 1 FROM session_epochs e
               WHERE e.id = NEW.epoch_id AND e.login_fence_generation = NEW.generation)
  BEGIN SELECT RAISE(ABORT, 'schema17: destroy is held while a login fence is set'); END;
CREATE TRIGGER srr_destroy_login_hold BEFORE UPDATE ON session_runtime_replacements
  WHEN OLD.phase_op_id IS NULL AND NEW.phase_op_id IS NOT NULL AND NEW.phase_op_kind = 'destroy'
   AND EXISTS (SELECT 1 FROM session_epochs e
               WHERE e.id = NEW.epoch_id AND e.login_fence_generation = NEW.source_generation)
  BEGIN SELECT RAISE(ABORT, 'schema17: destroy is held while a login fence is set'); END;
-- END R5-A1 LITERAL AMENDMENT SET
```

Invariants added by R5-A1:

- **I22 (R5-A1, C1)** A replaced generation leaves `create` only in a write that names one binding id, generation and VMID in the binding, the COMPLETE unquarantined replacement row and the `succeeded` `config` ledger row, with no binding-keyed ledger row for that generation.
- **I23 (R5-A1, C3)** A settled tail is recognised only through `tail_op_id` naming a `succeeded` ledger row of the row's current generation and VMID; no marker, no tail.
- **I24 (R5-A1, C6, C8)** A `destroy` issuance is never opened for a guest whose `network_enabled` checkpoint exists and is not COMPLETE, or whose generation carries a login fence.
- **I25 (R5-A1, C8)** A login fence is written before the first external effect of a login, against the READY binding tuple; it clears only through a matching clearance (definite clean end, a fenced Stop in the same process lifetime, or an operator) and never across a restart automatically.

### Amendment R5-A2 (C6 and C8 after the independent review of R5-A1)

**Status.** PROPOSED amendment, not accepted. The independent review of R5-A1 (`docs/agents/reviews/2026-10-05-wp01a-r5-a1-codex.md`, review commit `193c2f0` of amendment `591b948`) closed C1 and C3 at the design level and kept C6 and C8 open as P1. This amendment answers those two findings only. It keeps C1, C3, the C2 clarification and every R5-A1 literal except the one trigger it replaces (`se_login_fence_set`), and it starts no redesign. It is design text and a probe (`docs/agents/verification/2026-10-05-wp01a-r5-a2-probe.py.txt`); nothing is implemented or run against a runtime. A non-author reviewer must review the exact SHA before WP-01B relies on it. Line references to deployed code are to `f1b90b4`, the cleaned twin of the deployed `589eb23`.

**C6: the hold is on the VMID, not on the `destroy` request.** R5-A1 held a Controller-issued `destroy` while the guest's `network_enabled` checkpoint is INTENT or UNKNOWN. The review showed that the harm in case (c) of R5-A1 C6 item 3 needs only that the VMID is *released* and then *reserved again* while the PUT may still be in flight. A destroy is only one way to reach that. `ReconcileLost` (D34) reaches FAILED without any request, and an operator Delete of that FAILED binding, or a replacement whose source guest vanished, then releases the VMID without sending `destroy`. Facts at `f1b90b4`: the Controller reserves a VMID through the partial unique index `ON CONFLICT(vmid) WHERE vmid IS NOT NULL AND state != 'DELETED'` and the INTENT replacement targets (`internal/store/session_runtime.go:84-88, 128-129`). A FAILED binding therefore keeps its VMID. The VMID is released at exactly two writes: a binding becoming DELETED (history row, `:284`) and a completed replacement that moves the binding to the target generation and VMID (history row for the source, `:588`). A row of the history table records every released (binding, generation, VMID) triple. Contract:

1. **A hold is an append-only fact, not a view over replaceable rows.** Reviews of `b4982ce`, `c255a7c` and `709fbd3` each found a new way to make a *derived* hold disappear: `INSERT OR REPLACE` of a binding, a replacement row or a checkpoint through a unique key (`id`, `epoch_id`, `(session_id, id)`, the partial VMID and one-INTENT indexes, the implicit `rowid`) deletes the row without firing a delete trigger while `recursive_triggers = OFF`, and ordinary guards on one key left the next key open. Guarding every key of every source row is open-ended, so the hold no longer depends on those rows. When a `network_enabled` checkpoint is written at INTENT or UNKNOWN, a trigger appends one row `(runtime_binding_id, generation, seq, vmid)` to `session_net_holds` (`seq` is 1 for the first hold of a generation and grows when a later unresolved checkpoint appears after an earlier release), taking the VMID from the binding's own row of that generation (a checkpoint with no such binding row is refused). The log tables are `WITHOUT ROWID` with the primary key `(runtime_binding_id, generation, seq)` as their only key, so there is no implicit `rowid` and no other unique index for a REPLACE to conflict on; an INSERT that collides with that key is refused, and rows are never updated or deleted. The *held VMIDs* are the logged holds that have no row in `session_net_hold_releases`. Whatever later happens to the binding, history, replacement or checkpoint rows (deleted, replaced, re-keyed, overwritten), the VMID stays held, and the binding row of a held generation cannot change identity or VMID. Fails closed.
2. **The only release is an observation.** A release row is inserted only when the same `(binding, generation)` has a `network_enabled` checkpoint that is COMPLETE, and in practice by the trigger on the in-place status update to COMPLETE (R5 evidence rule: re-observation of the owned guest, D6, a store duty). A checkpoint that is deleted or replaced, instead of updated, never releases anything: the VMID stays held until the reserved operator action (R5-A1 C6 item 4). Release rows are immutable.
3. **What a held VMID forbids.** (a) A binding write that leaves its current `(I, G, v)` (into DELETED, to another generation or VMID) and the deletion of a binding row while `(I, G)` has an unreleased hold (`srb_release_net_hold`, `srb_delete_net_hold`). (b) A binding insert with a held `vmid`, a binding VMID change to a held one, leaving DELETED for a held one (`srb_reactivate_net_hold`, review P2), and a replacement `target_vmid` insert or change to a held one (`srb_reserve_net_hold_insert`, `srb_reserve_net_hold_update`, `srr_reserve_net_hold_insert`, `srr_reserve_net_hold_update`). A hold never blocks its own `(I, G)`. The binding row of a held generation is frozen: its `id`, `generation` and `vmid` may not change, an update of any row onto a held VMID by another identity is a reservation, and a binding row (insert or update, including through REPLACE) that names a held `(I, G)` with another VMID is refused (`srb_release_net_hold`, `srb_reserve_net_hold_update`, `srb_held_vmid_frozen_*`; review round 4, two P1). A hold row must agree with every mapping of its `(binding, generation)`: it names an existing binding, history or replacement mapping with that VMID, and it contradicts none of them (binding row, history row, replacement source or target, earlier log entries), so a contradictory mapping makes the checkpoint write abort instead of leaving the real VMID unprotected (`snh_names_mapping_insert`, review round 5); a release is written once (`snhr_no_replace_insert`). The allocator (`AllocateSessionRuntimeBinding`, `ReserveSessionRuntimeBinding`, `reserveReplacementTarget`) MUST add `SELECT vmid FROM session_vmid_net_holds` to its reserved set, so it skips a held VMID instead of hitting a trigger. (c) Holds that predate schema 17 are written by a backfill statement of migration 17, before the triggers exist, from the unresolved checkpoints joined to the binding row, the history rows and the replacement source and target generations, and the migration aborts if an unresolved `network_enabled` checkpoint remains without a hold afterwards (for example a target generation with no `target_vmid`; an operator resolves it first); WP-01E MUST list every held VMID of the production copy, with the stage status, before any dry-run write. The probe's systematic attack set (A2-C6.20-.40) runs every REPLACE and DELETE path of the four source tables, including `rowid`, and requires that the VMID is still held and still cannot be reserved afterwards. Not covered by this contract: a writer that forges COMPLETE without observation (store duty), tampering with the log tables' schema, and the pre-existing overwrite of a COMPLETE checkpoint by `UPDATE OR REPLACE` of another row onto its key (review round 3 and 4, P2). Its consequence is bounded here: the overwriting unresolved checkpoint opens a new hold with the next `seq`, because a release only closes the hold row it names. A2 itself refuses reopening a COMPLETE `network_enabled` checkpoint in place (`snc_complete_never_reopens`, Antigravity review round 2: the reopen could find no binding row to take a VMID from after a Delete or a generation switch); WP-01B should still add the general immutability trigger for COMPLETE rows against REPLACE of another row onto their key.
4. **`ReconcileLost` stays observation-only and is admitted as R5 specifies.** It may move a READY or STOPPED binding with a missing guest to FAILED with an unresolved checkpoint, because FAILED releases nothing. Its `runtime.lost` event carries `network_release_unresolved = true` in that case. E6 and the Session projection (ERROR) follow as before. Delete of that binding stays refused at admission (R5-A1 Delete row) and in the database (item 2). The guest is gone, so re-observation can never reach COMPLETE. The VMID stays held until the reserved operator action of R5-A1 C6 item 4, which must record its evidence. This costs at most one VMID of 1000 per occurrence and is fail closed.
5. **Why this closes case (c).** A late PUT addressed to `v` can modify another guest only if a guest other than `g` holds `v` at delivery. The Controller creates guests only at VMIDs it has reserved (the nextid preflight refuses an occupied VMID, `manager.go:229`). By items 2 and 3, `v` is neither released nor reserved again while the PUT may be in flight. The R5-A1 `destroy` hold (`srb_destroy_net_hold`, `srr_destroy_net_hold`) stays as an earlier refusal on the request path.
6. **Residual, outside the Controller.** A human or another tool creating a guest by hand at a held VMID in the Session range 4000–4999 is not prevented by the Controller. D5 reserves that range for Sessions; the WP-01E inventory and the `runtime.lost` event name the held VMIDs. If PVE enforces the PUT's `digest`, that case is refused as well, but nothing relies on it (R5-A1).

**C8: a login never runs once the epoch's thread identity can be pinned.** R5-A1 admitted login start for an ACTIVE epoch and fenced only concurrent cleanup. The product contract (hard invariant 3, "Product behavior") says an account switch creates a new epoch and never changes an existing thread's identity. A completed device login writes the new account's credentials into the epoch's CODEX_HOME before the Controller can read which account it was, so a check after the login is too late: the bound thread would already run with the changed credentials. Deployed `StartLogin` (`internal/sessionaccount/service.go:152`) checks only the in-memory login map. Contract:

1. **Admission.** Login start is admitted only for an epoch that is STARTING with no thread intent (`thread_start_intent_at IS NULL`), no thread (`provider_thread_id IS NULL`) and no stray (`thread_start_stray_thread_id IS NULL`), plus the R5-A1 binding conditions and no login fence. ACTIVE and UNKNOWN epochs, and a STARTING epoch with an intent, get 409 with reason `login_identity_pinned`. Account read stays a read: it is admitted for STARTING and ACTIVE epochs without a login fence and never changes credentials.
2. **Database enforcement.** `se_login_fence_set` (R5-A1) is replaced by a version that also requires the epoch to be STARTING with no intent, thread or stray. Every login sets the fence before its first external effect (R5-A1 C8 item 1), so a login cannot start on a pinned epoch even if a writer skips the admission check. A new trigger `se_login_fence_pins` refuses, while a fence is set, any epoch write that records an intent, a thread or a stray, or enters ACTIVE or UNKNOWN. E6 (to FAILED) stays possible: a lost runtime must still end the epoch. Login and E1 both write the epoch row under `BEGIN IMMEDIATE` with the revision CAS, so whichever commits first excludes the other in both orders.
3. **Identity at the pin (E1).** The thread service MUST read `account/read` in the epoch's CODEX_HOME after the last login ended and before E1, and refuse E1 unless the reported account is authenticated and matches the epoch's `identity_id` through the identity registry's non-secret account fingerprint. A mismatch or an unverifiable result writes no intent and inserts a deduplicated `epoch.identity_mismatch` event. No email, token or fingerprint input is stored in the event. From E1 on, the epoch's identity cannot change through the Controller (items 1 and 2), and a turn never runs on a thread whose epoch failed this check. How `identity_id` maps to a fingerprint is part of T2/T5; until it exists, E1 stays refused, which matches the D23 gate (thread start off until G-LIFECYCLE).
4. **Restart and replay.** The predicate reads only durable columns (state, intent, thread, stray, fence), so a restart cannot re-admit a login on a pinned epoch, and a replayed login request after a restart is refused the same way. The R5-A1 fence and its restart rule are unchanged.
5. **What is given up.** An ACTIVE epoch whose guest credentials expire, or that needs another account, cannot log in again. It continues only through a new epoch (handoff WP, reserved) or an operator action. A future "same-identity re-auth" needs its own design that proves the account before any credential reaches the epoch's CODEX_HOME (for example a login into a separate staging home and an atomic swap after the fingerprint check), with its own review. Not in WP-01.

**Literal amendment set.** It runs after the R5 and R5-A1 literal sets. The probe extracts it from this file.

```sql
-- BEGIN R5-A2 LITERAL AMENDMENT SET
-- C6: a VMID whose network release may still be in flight is held in an append-only log
CREATE TABLE session_net_holds (
  runtime_binding_id TEXT NOT NULL, generation TEXT NOT NULL, seq INTEGER NOT NULL CHECK (seq >= 1),
  vmid INTEGER NOT NULL CHECK (vmid BETWEEN 4000 AND 4999), created_at TEXT NOT NULL DEFAULT '',
  PRIMARY KEY (runtime_binding_id, generation, seq)) WITHOUT ROWID;
CREATE TABLE session_net_hold_releases (
  runtime_binding_id TEXT NOT NULL, generation TEXT NOT NULL, seq INTEGER NOT NULL, released_at TEXT NOT NULL DEFAULT '',
  PRIMARY KEY (runtime_binding_id, generation, seq)) WITHOUT ROWID;
-- backfill of holds that predate schema 17 (runs once, before the triggers below)
INSERT INTO session_net_holds (runtime_binding_id, generation, seq, vmid)
  SELECT b.id, b.generation, 1, b.vmid FROM session_runtime_bindings b
    JOIN session_bootstrap_checkpoints c ON c.runtime_binding_id = b.id AND c.generation = b.generation
   WHERE c.stage = 'network_enabled' AND c.status <> 'COMPLETE' AND b.vmid IS NOT NULL
  UNION SELECT h.runtime_binding_id, h.generation, 1, h.vmid FROM session_runtime_binding_history h
    JOIN session_bootstrap_checkpoints c ON c.runtime_binding_id = h.runtime_binding_id AND c.generation = h.generation
   WHERE c.stage = 'network_enabled' AND c.status <> 'COMPLETE'
  UNION SELECT r.runtime_binding_id, r.source_generation, 1, r.vmid FROM session_runtime_replacements r
    JOIN session_bootstrap_checkpoints c ON c.runtime_binding_id = r.runtime_binding_id AND c.generation = r.source_generation
   WHERE c.stage = 'network_enabled' AND c.status <> 'COMPLETE'
  UNION SELECT r.runtime_binding_id, r.target_generation, 1, r.target_vmid FROM session_runtime_replacements r
    JOIN session_bootstrap_checkpoints c ON c.runtime_binding_id = r.runtime_binding_id AND c.generation = r.target_generation
   WHERE c.stage = 'network_enabled' AND c.status <> 'COMPLETE' AND r.target_vmid IS NOT NULL;
-- preflight: an unresolved network checkpoint that no mapping could turn into a hold aborts the migration (an operator resolves it first)
CREATE TEMP TABLE session_net_hold_backfill_check (unmapped INTEGER NOT NULL CHECK (unmapped = 0));
INSERT INTO session_net_hold_backfill_check
  SELECT count(*) FROM session_bootstrap_checkpoints c
   WHERE c.stage = 'network_enabled' AND c.status <> 'COMPLETE'
     AND NOT EXISTS (SELECT 1 FROM session_net_holds h WHERE h.runtime_binding_id = c.runtime_binding_id AND h.generation = c.generation);
DROP TABLE session_net_hold_backfill_check;
CREATE VIEW session_vmid_net_holds AS
  SELECT h.vmid AS vmid, h.runtime_binding_id AS runtime_binding_id, h.generation AS generation, h.seq AS seq
    FROM session_net_holds h
   WHERE NOT EXISTS (SELECT 1 FROM session_net_hold_releases r
                      WHERE r.runtime_binding_id = h.runtime_binding_id AND r.generation = h.generation AND r.seq = h.seq);
CREATE TRIGGER snh_no_replace_insert BEFORE INSERT ON session_net_holds
  WHEN EXISTS (SELECT 1 FROM session_net_holds h WHERE h.runtime_binding_id = NEW.runtime_binding_id
                AND h.generation = NEW.generation AND h.seq = NEW.seq)
  BEGIN SELECT RAISE(ABORT, 'schema17: a hold is written once, never replaced'); END;
CREATE TRIGGER snh_names_mapping_insert BEFORE INSERT ON session_net_holds
  WHEN EXISTS (SELECT 1 FROM session_net_holds h WHERE h.runtime_binding_id = NEW.runtime_binding_id
                AND h.generation = NEW.generation AND h.vmid <> NEW.vmid)
    OR EXISTS (SELECT 1 FROM session_runtime_bindings b WHERE b.id = NEW.runtime_binding_id AND b.generation = NEW.generation AND b.vmid IS NOT NEW.vmid)
    OR EXISTS (SELECT 1 FROM session_runtime_binding_history y WHERE y.runtime_binding_id = NEW.runtime_binding_id AND y.generation = NEW.generation AND y.vmid <> NEW.vmid)
    OR EXISTS (SELECT 1 FROM session_runtime_replacements r WHERE r.runtime_binding_id = NEW.runtime_binding_id
                AND ((r.source_generation = NEW.generation AND r.vmid <> NEW.vmid)
                  OR (r.target_generation = NEW.generation AND r.target_vmid IS NOT NULL AND r.target_vmid <> NEW.vmid)))
    OR NOT (EXISTS (SELECT 1 FROM session_runtime_bindings b WHERE b.id = NEW.runtime_binding_id AND b.generation = NEW.generation AND b.vmid = NEW.vmid)
         OR EXISTS (SELECT 1 FROM session_runtime_binding_history y WHERE y.runtime_binding_id = NEW.runtime_binding_id AND y.generation = NEW.generation AND y.vmid = NEW.vmid)
         OR EXISTS (SELECT 1 FROM session_runtime_replacements r WHERE r.runtime_binding_id = NEW.runtime_binding_id
                     AND ((r.source_generation = NEW.generation AND r.vmid = NEW.vmid) OR (r.target_generation = NEW.generation AND r.target_vmid = NEW.vmid))))
  BEGIN SELECT RAISE(ABORT, 'schema17: a hold names an existing binding, history or replacement mapping'); END;
CREATE TRIGGER snh_immutable_update BEFORE UPDATE ON session_net_holds
  BEGIN SELECT RAISE(ABORT, 'schema17: holds are append-only'); END;
CREATE TRIGGER snh_immutable_delete BEFORE DELETE ON session_net_holds
  BEGIN SELECT RAISE(ABORT, 'schema17: holds are append-only'); END;
CREATE TRIGGER snhr_needs_complete BEFORE INSERT ON session_net_hold_releases
  WHEN NOT EXISTS (SELECT 1 FROM session_net_holds h
                    JOIN session_bootstrap_checkpoints c ON c.runtime_binding_id = h.runtime_binding_id AND c.generation = h.generation
                   WHERE h.runtime_binding_id = NEW.runtime_binding_id AND h.generation = NEW.generation AND h.seq = NEW.seq
                     AND c.stage = 'network_enabled' AND c.status = 'COMPLETE')
  BEGIN SELECT RAISE(ABORT, 'schema17: a hold is released only by a COMPLETE network checkpoint'); END;
CREATE TRIGGER snhr_no_replace_insert BEFORE INSERT ON session_net_hold_releases
  WHEN EXISTS (SELECT 1 FROM session_net_hold_releases r WHERE r.runtime_binding_id = NEW.runtime_binding_id
                AND r.generation = NEW.generation AND r.seq = NEW.seq)
  BEGIN SELECT RAISE(ABORT, 'schema17: a release is written once, never replaced'); END;
CREATE TRIGGER snhr_immutable_update BEFORE UPDATE ON session_net_hold_releases
  BEGIN SELECT RAISE(ABORT, 'schema17: hold releases are append-only'); END;
CREATE TRIGGER snhr_immutable_delete BEFORE DELETE ON session_net_hold_releases
  BEGIN SELECT RAISE(ABORT, 'schema17: hold releases are append-only'); END;
CREATE TRIGGER snc_hold_needs_binding_insert BEFORE INSERT ON session_bootstrap_checkpoints
  WHEN NEW.stage = 'network_enabled' AND NEW.status <> 'COMPLETE'
   AND NOT EXISTS (SELECT 1 FROM session_runtime_bindings b
                    WHERE b.id = NEW.runtime_binding_id AND b.generation = NEW.generation AND b.vmid IS NOT NULL)
  BEGIN SELECT RAISE(ABORT, 'schema17: a network checkpoint needs its binding generation and VMID'); END;
CREATE TRIGGER snc_hold_needs_binding_update BEFORE UPDATE ON session_bootstrap_checkpoints
  WHEN NEW.stage = 'network_enabled' AND NEW.status <> 'COMPLETE'
   AND NOT (OLD.stage = 'network_enabled' AND OLD.runtime_binding_id IS NEW.runtime_binding_id AND OLD.generation IS NEW.generation)
   AND NOT EXISTS (SELECT 1 FROM session_runtime_bindings b
                    WHERE b.id = NEW.runtime_binding_id AND b.generation = NEW.generation AND b.vmid IS NOT NULL)
  BEGIN SELECT RAISE(ABORT, 'schema17: a network checkpoint needs its binding generation and VMID'); END;
CREATE TRIGGER snc_hold_open_insert AFTER INSERT ON session_bootstrap_checkpoints
  WHEN NEW.stage = 'network_enabled' AND NEW.status <> 'COMPLETE'
  BEGIN
    INSERT INTO session_net_holds (runtime_binding_id, generation, seq, vmid)
      SELECT b.id, b.generation,
             COALESCE((SELECT max(h.seq) FROM session_net_holds h WHERE h.runtime_binding_id = b.id AND h.generation = b.generation), 0) + 1,
             b.vmid
        FROM session_runtime_bindings b
       WHERE b.id = NEW.runtime_binding_id AND b.generation = NEW.generation
         AND NOT EXISTS (SELECT 1 FROM session_vmid_net_holds v WHERE v.runtime_binding_id = b.id AND v.generation = b.generation);
  END;
CREATE TRIGGER snc_hold_open_update AFTER UPDATE ON session_bootstrap_checkpoints
  WHEN NEW.stage = 'network_enabled' AND NEW.status <> 'COMPLETE'
   AND NOT EXISTS (SELECT 1 FROM session_vmid_net_holds v
                    WHERE v.runtime_binding_id = NEW.runtime_binding_id AND v.generation = NEW.generation)
  BEGIN
    INSERT INTO session_net_holds (runtime_binding_id, generation, seq, vmid)
      SELECT b.id, b.generation,
             COALESCE((SELECT max(h.seq) FROM session_net_holds h WHERE h.runtime_binding_id = b.id AND h.generation = b.generation), 0) + 1,
             b.vmid
        FROM session_runtime_bindings b
       WHERE b.id = NEW.runtime_binding_id AND b.generation = NEW.generation
         AND NOT EXISTS (SELECT 1 FROM session_vmid_net_holds v WHERE v.runtime_binding_id = b.id AND v.generation = b.generation);
  END;
CREATE TRIGGER snc_complete_never_reopens BEFORE UPDATE ON session_bootstrap_checkpoints
  WHEN OLD.stage = 'network_enabled' AND OLD.status = 'COMPLETE' AND NEW.status <> 'COMPLETE'
  BEGIN SELECT RAISE(ABORT, 'schema17: a COMPLETE network checkpoint is never reopened'); END;
CREATE TRIGGER snc_hold_release AFTER UPDATE ON session_bootstrap_checkpoints
  WHEN OLD.stage = 'network_enabled' AND OLD.status <> 'COMPLETE' AND NEW.stage = 'network_enabled' AND NEW.status = 'COMPLETE'
   AND NEW.runtime_binding_id IS OLD.runtime_binding_id AND NEW.generation IS OLD.generation
  BEGIN
    INSERT INTO session_net_hold_releases (runtime_binding_id, generation, seq)
      SELECT h.runtime_binding_id, h.generation, h.seq FROM session_net_holds h
       WHERE h.runtime_binding_id = NEW.runtime_binding_id AND h.generation = NEW.generation
         AND NOT EXISTS (SELECT 1 FROM session_net_hold_releases r
                          WHERE r.runtime_binding_id = h.runtime_binding_id AND r.generation = h.generation AND r.seq = h.seq);
  END;
CREATE TRIGGER srb_release_net_hold BEFORE UPDATE ON session_runtime_bindings
  WHEN ((NEW.state = 'DELETED' AND OLD.state IS NOT 'DELETED')
        OR NEW.id IS NOT OLD.id OR NEW.generation IS NOT OLD.generation OR NEW.vmid IS NOT OLD.vmid)
   AND EXISTS (SELECT 1 FROM session_vmid_net_holds h WHERE h.runtime_binding_id = OLD.id AND h.generation IS OLD.generation)
  BEGIN SELECT RAISE(ABORT, 'schema17: the VMID is held while the network release is unresolved'); END;
CREATE TRIGGER srb_delete_net_hold BEFORE DELETE ON session_runtime_bindings
  WHEN EXISTS (SELECT 1 FROM session_vmid_net_holds h WHERE h.runtime_binding_id = OLD.id AND h.generation IS OLD.generation)
  BEGIN SELECT RAISE(ABORT, 'schema17: the VMID is held while the network release is unresolved'); END;
CREATE TRIGGER srb_reserve_net_hold_insert BEFORE INSERT ON session_runtime_bindings
  WHEN NEW.vmid IS NOT NULL AND NEW.vmid IN (SELECT vmid FROM session_vmid_net_holds)
  BEGIN SELECT RAISE(ABORT, 'schema17: a held VMID cannot be reserved'); END;
CREATE TRIGGER srb_reserve_net_hold_update BEFORE UPDATE ON session_runtime_bindings
  WHEN NEW.vmid IS NOT NULL
   AND EXISTS (SELECT 1 FROM session_vmid_net_holds h WHERE h.vmid = NEW.vmid
                AND NOT (h.runtime_binding_id = NEW.id AND h.generation IS NEW.generation))
  BEGIN SELECT RAISE(ABORT, 'schema17: a held VMID cannot be reserved'); END;
CREATE TRIGGER srb_held_vmid_frozen_insert BEFORE INSERT ON session_runtime_bindings
  WHEN EXISTS (SELECT 1 FROM session_net_holds h WHERE h.runtime_binding_id = NEW.id AND h.generation IS NEW.generation AND h.vmid IS NOT NEW.vmid)
  BEGIN SELECT RAISE(ABORT, 'schema17: a held generation keeps its VMID'); END;
CREATE TRIGGER srb_held_vmid_frozen_update BEFORE UPDATE ON session_runtime_bindings
  WHEN EXISTS (SELECT 1 FROM session_net_holds h WHERE h.runtime_binding_id = NEW.id AND h.generation IS NEW.generation AND h.vmid IS NOT NEW.vmid)
  BEGIN SELECT RAISE(ABORT, 'schema17: a held generation keeps its VMID'); END;
CREATE TRIGGER srb_reactivate_net_hold BEFORE UPDATE ON session_runtime_bindings
  WHEN OLD.state = 'DELETED' AND NEW.state IS NOT 'DELETED' AND NEW.vmid IS NOT NULL
   AND NEW.vmid IN (SELECT vmid FROM session_vmid_net_holds)
  BEGIN SELECT RAISE(ABORT, 'schema17: a held VMID cannot be reserved'); END;
CREATE TRIGGER srr_reserve_net_hold_insert BEFORE INSERT ON session_runtime_replacements
  WHEN NEW.target_vmid IS NOT NULL
   AND EXISTS (SELECT 1 FROM session_vmid_net_holds h WHERE h.vmid = NEW.target_vmid
                AND NOT (h.runtime_binding_id = NEW.runtime_binding_id AND h.generation = NEW.target_generation))
  BEGIN SELECT RAISE(ABORT, 'schema17: a held VMID cannot be reserved'); END;
CREATE TRIGGER srr_reserve_net_hold_update BEFORE UPDATE ON session_runtime_replacements
  WHEN NEW.target_vmid IS NOT NULL AND NEW.target_vmid IS NOT OLD.target_vmid
   AND EXISTS (SELECT 1 FROM session_vmid_net_holds h WHERE h.vmid = NEW.target_vmid
                AND NOT (h.runtime_binding_id = NEW.runtime_binding_id AND h.generation = NEW.target_generation))
  BEGIN SELECT RAISE(ABORT, 'schema17: a held VMID cannot be reserved'); END;
-- C8: a login runs only on a STARTING epoch with no intent, thread or stray
DROP TRIGGER se_login_fence_set;
CREATE TRIGGER se_login_fence_set BEFORE UPDATE ON session_epochs
  WHEN OLD.login_fence_generation IS NULL AND NEW.login_fence_generation IS NOT NULL
   AND NOT (NEW.state = 'STARTING' AND NEW.thread_start_intent_at IS NULL
        AND NEW.provider_thread_id IS NULL AND NEW.thread_start_stray_thread_id IS NULL
        AND EXISTS (SELECT 1 FROM session_runtime_bindings b
                    WHERE b.epoch_id = NEW.id AND b.generation = NEW.login_fence_generation
                      AND b.vmid = NEW.login_fence_vmid AND b.revision = NEW.login_fence_binding_revision
                      AND b.state = 'READY' AND b.pending_operation = '' AND b.pending_op_id IS NULL
                      AND b.foreign_write = 0))
  BEGIN SELECT RAISE(ABORT, 'schema17: a login fence is set only against the READY binding tuple of an unpinned STARTING epoch'); END;
CREATE TRIGGER se_login_fence_pins BEFORE UPDATE ON session_epochs
  WHEN NEW.login_fence_generation IS NOT NULL
   AND ((NEW.thread_start_intent_at IS NOT NULL AND OLD.thread_start_intent_at IS NULL)
        OR (NEW.provider_thread_id IS NOT NULL AND OLD.provider_thread_id IS NULL)
        OR (NEW.thread_start_stray_thread_id IS NOT NULL AND OLD.thread_start_stray_thread_id IS NULL)
        OR (NEW.state IN ('ACTIVE', 'UNKNOWN') AND NEW.state IS NOT OLD.state))
  BEGIN SELECT RAISE(ABORT, 'schema17: no thread intent, thread or activation while a login fence is set'); END;
-- END R5-A2 LITERAL AMENDMENT SET
```

Invariants added by R5-A2:

- **I26 (R5-A2, C6)** A VMID with a logged, unreleased network hold is neither released (binding to DELETED, to another generation or VMID, row deletion) nor reserved again (binding insert, VMID change, reactivation from DELETED, replacement target), whatever happens to the binding, history, replacement and checkpoint rows that it was derived from (delete, REPLACE through any unique key including `rowid`, re-key, overwrite). Holds and releases are append-only; a release needs a COMPLETE `network_enabled` checkpoint of the same binding and generation. Not covered, outside the database: a writer that sets the checkpoint to COMPLETE without observation (store duty).
- **I27 (R5-A2, C8)** A login fence is set only on a STARTING epoch with no thread intent, thread or stray; while it is set, no intent, thread or stray is recorded and the epoch does not enter ACTIVE or UNKNOWN; E1 requires a verified match of the guest account with the epoch identity.

### Rollback and mixed-writer safety (R3-3)

Additive columns do not make rollback safe. A schema-16 binary ignores the issuance record and UPID. It could clear `pending_operation`, admit a new request B and resolve B with its own time- or status-based recovery; a schema-17 binary could later settle B with A's UPID. Three rules close this.

1. **Rollback only at a proved quiescent boundary.** Rolling back to a binary whose schema is below `session_schema_guard.min_writer_schema` is allowed only after `controller schema-rollback-preflight` (a read-only command in the schema-17 binary) passes with the Controller stopped. It requires: no binding with `pending_operation != ''`, any non-NULL issuance field or a UPID; no open replacement row; no binding, epoch or Session in UNKNOWN; no epoch with intent set and thread empty, and none with a stray thread; old-binary thread routes disabled (D29 runtime gate, because the deployed WP-00C thread code clears intents on zero matches). The command prints the exact rows that fail. Rollback past a failed preflight is forbidden, and rollback remains a human-gated runtime action. The quiescent boundary is what makes the old recovery code harmless: it has nothing pending to resolve.
2. **The database refuses an old writer on an open operation** (triggers `srb_foreign_open_op`, `srr_foreign_open_op`). Even if rule 1 is skipped, a pre-17 writer can never clear or overwrite a schema-17 open operation, so it can never keep UPID A on a row while admitting B.
3. **Fail-closed roll-forward, sticky quarantine (R4-2).** `foreign_write = 1` *is* the quarantine; there is no separate in-memory list that a restart could lose. At startup, after migrations and **before any startup write** (the UNKNOWN conversion, E3 at startup, projections, reconciler passes), the schema-17 binary runs the read-only mixed-writer inspection: it lists every row with `foreign_write = 1`, emits one deduplicated `runtime.foreign_write_quarantined` per row and `revision`, and only then proceeds. Ordering is a defence in depth; correctness does not depend on it, because no schema-17 write can clear the flag. A quarantined binding (or a binding whose Session, epoch or open replacement row is quarantined) is excluded from S0/S1 settlement (its issuance fields and UPID are not trusted; for the row itself `*_issuance_settled` refuses the clearance, R5-2), `ReconcileLost`, E2, E4 and E5; it is projected UNKNOWN if it carries a pending operation; admission refuses every operation on it except reads. Ordinary schema-17 writes on it are still allowed (startup conversion, projection, events) and keep the flag, because they never name `foreign_write` and trigger `srb_quarantine_sticky` aborts any write that sets it to anything but 1.

   **The only clearance** is one transaction that inserts a `session_quarantine_clearances` row for exactly that table, row key (`row_generation` is the target generation for a replacement row, `''` otherwise) and current `revision` (operator identity and reason required) and, in the same transaction, updates the row with `foreign_write = 0` and `revision = OLD.revision + 1`. A clearance for an older revision does not match, so a pre-17 write after the review re-quarantines and invalidates it. As with settlement, SQL checks the match at the current revision, not the transaction; same-transaction is a store requirement, and an earlier clearance row authorizes only while no write intervenes (R5-2). The clearance command is an operator action reserved for a later WP (not in WP-01, no automated caller); no settlement clears quarantine (R3's "S3 followed by a schema-17 write" is withdrawn; S3 itself is disabled, R5-1). A pre-17 binary does not know the table or the column, so it cannot clear the flag; it can only set it, through the triggers. Behaviour proved on a standalone in-memory SQLite 3.49.1 (`recursive_triggers = 0`; no runtime database or file), recorded in `docs/agents/tasks/2026-10-04-wp01a-r4-claude.md`: a pre-17 writer setting then clearing `pending_operation` with `pending_op_id` NULL leaves `foreign_write = 1`, `revision` +2; a schema-17 UPDATE that sets `foreign_write = 0` aborts; one that omits it keeps 1; a stale-revision clearance aborts; a current-revision clearance in the same transaction succeeds; a pre-17 write on an open schema-17 op aborts; a pre-17 INSERT is marked. That evidence covers the R4 set. R5 adds `row_generation` to the clearance key. The R5 probe repeats these cases on the literal R5 set (F1–F6 for bindings, E21–E24 for replacement rows), but the R5 session could **not execute** it (see the R5 record).

   The `min_writer_schema` guard protects only binaries that read it, that is schema 17 and later. A pre-17 binary does not know the guard and opens the file anyway; it is constrained only by the triggers above and by rule 1. A database whose `min_writer_schema` exceeds the binary's schema is refused at open: the newer-schema guard that the WP-00C review asked for (P3), which protects every binary from schema 17 on.

Rule 2 cannot protect a schema-17 row against a binary older than migration 17 that runs before migration 17 exists in the file; that is the ordinary forward path and has nothing to protect. Rules 1–3 together are the rollback contract; additive columns are not.

### Invariants as testable predicates

- **I1** For every Session S not DELETED: after a pass, `S.state = project(current epoch, binding, S)`, or an `invariant_violation` event exists for S's current tuple.
- **I2** After a pass, no epoch in STARTING, ACTIVE or UNKNOWN has a FAILED or DELETED binding.
- **I3** At most one ACTIVE epoch per Session (existing index) and at most one non-terminal epoch per Session. The second part is new: WP-01B enforces it with the partial unique index in schema 17.
- **I4** Epoch ACTIVE ⇒ `provider_thread_id != ''`, intent set and pin set. Epoch UNKNOWN ⇒ intent set and thread empty.
- **I5** For each epoch, the fake App Server records at most one successful `thread/start` across any sequence of crashes, restarts, timeouts, late completions and reconciler passes; and after an intent is recorded, no second `thread/start` is sent unless the intent was cleared by E5 (fenced) or E5r.
- **I6** The reconciler never calls a mutating PVE API or `thread/start`; the fakes record zero such calls from it.
- **I7** A reconciler pass over its own output, or over unchanged rows and unchanged observations, changes zero rows and inserts zero events.
- **I8** Session DELETED ⇒ every epoch terminal, binding DELETED or absent, and `workspace_volume_id IS NULL`.
- **I9** A binding never clears `pending_operation` or advances a replacement phase without settlement evidence S (S0 or S1, R5-1). The fake PVE may deliver a buffered request at any later fake time, and that delivery never contradicts a resolution made before it.
- **I10** No two operations hold one epoch's admission slot at once, across Manager, thread and account services.
- **I11 (R3-1, R5-2)** Each issuance has at most one row in `session_op_settlements`, and each UPID appears there at most once; every settlement inserts its row in the settlement transaction; issuance fields never change while their operation is open; a settlement commits only if the binding (and, for a phase, the replacement row) `revision`, `op_id`, kind, target VMID and UPID equal the snapshot.
- **I12 (R3-2, R3-4, R5-1)** No code path settles from a daemon restart, an attestation, a node reboot, a boot time, `uptime` or `issued_at`. While `pending_operation != ''` or a phase is open, the Session state is the table's projection of the current binding state (UNKNOWN for a binding in UNKNOWN), and zero E2/E4/E5 writes and zero `thread/start` calls occur for that epoch.
- **I13 (R3-3, R4-2)** A pre-17 write to a row with an open schema-17 operation aborts; any other pre-17 write leaves `foreign_write = 1` and a larger `revision`; a schema-17 binary never uses a `foreign_write = 1` row as settlement or lost-runtime evidence; once `foreign_write = 1`, it stays 1 across every write except a clearance transaction whose `session_quarantine_clearances` row matches the table, row id and pre-clearance `revision`.
- **I14 (R3-B3)** Once `thread_start_stray_thread_id` is set, the epoch's intent is never cleared and no further `thread/start` is sent, whatever `thread/list` returns.
- **I15 (R3-ABA)** Every committed write strictly increases its row's `revision`, independent of the clock; transition event ids differ for any two distinct committed transitions.
- **I16 (R4-1, R5-1)** No settlement reads PVE task history; every settlement is S0 (a complete response observed by the sending process) or S1 (the end of a task whose UPID was recorded from the Controller's own response); each mutating request is sent exactly once (the fake PVE counts at most one arrival per issuance).
- **I17 (R4-3)** E2, E4 and `VerifyThread` accept a thread only if CWD and (provider, model, effort) equal the E1 pin exactly; a missing effort is a mismatch.
- **I18 (R4-4, scope per R5-A1 C6)** Every lifecycle PVE request (`clone`, `config`, `start`, `stop`, `move`, `attach`, `destroy`), with or without a UPID, has its own issuance record written before it is sent; a UPID settles only the issuance it was recorded for. The network-enable PUT is a D6 checkpoint stage with the fencing of R5-A1 C6, and the seven console-open POSTs need no issuance.
- **I19 (R5-2)** In the database, for bindings and replacement rows: issuance fields are all NULL or all set; an open issuance, its UPID once recorded, and its context (`pending_operation`, `generation`, `vmid`; `phase`, `state`) never change; an open issuance is cleared only with a matching settlement row at the row's current revision and never on a quarantined row; the ledger is insert-only.
- **I20 (R5-3)** `create` leaves CREATING/UNKNOWN for any state but FAILED only in the write that settles its `config` issuance as `succeeded`; a replacement row leaves a request phase or completes only in the write that settles an open issuance as `succeeded`; recovery writes no issuance and sends no request; at every crash point the durable state is one of `clone_open`, `config_open`, `config_unissued`, `create_unresolved` (or the replacement equivalents), never a READY binding without a settled `config`.
- **I21 (R5-1)** E5 commits only if the epoch's `thread/start` sender was revoked before the Stop's first write (the admission slot in-process; the instance lock across restarts); a second Controller process cannot start while the lock is held.

### Deterministic test matrix (WP-01D, using the WP-03 fake App Server and WP-04 fake PVE and clock)

| ID | Case | Setup | Action | Expected |
| --- | --- | --- | --- | --- |
| L1-a | stale PROVISIONING, binding READY | S PROVISIONING, E STARTING, B READY | pass | S READY; E unchanged (`awaiting_thread_start`); 1 event; I6 |
| L1-b | binding still creating | B CREATING, pending `create`, operation held in-process | pass | no write; S PROVISIONING |
| L1-c | binding FAILED | B FAILED | pass | E FAILED with `ended_at`; S ERROR; exactly 2 events |
| L1-d | no binding row | E STARTING, no B | pass | no write; S PROVISIONING (`awaiting_runtime`) |
| L2-a | STARTING, no intent, B READY | — | pass twice | E unchanged, reason `awaiting_thread_start`; zero `thread/start` |
| L2-b | intent set, start succeeds | fake returns thread T | thread start, then pass | E ACTIVE with T in one transaction; S ACTIVE |
| L2-c | binding READY→STOPPED while E STARTING | — | pass; Resume; pass; Stop; pass | E unchanged; S STOPPED, READY, STOPPED; the two STOPPED projections have distinct event ids (two events) |
| L3-a | binding DELETED, history row present, workspace NULL | production-shaped (4003) | pass | E FAILED; S DELETED; I8; exactly 2 events |
| L3-b | binding DELETED, workspace not NULL | — | pass | E FAILED; S ERROR with event |
| L3-c | binding DELETED, E ACTIVE with thread T | — | pass | E FAILED; zero App Server calls; T never resumed |
| L3-d | binding READY, empty pending, no UPID, no open replacement; fake PVE: nextid proves VMID free, no active task | — | pass; pass | first pass: `ReconcileLost` → B FAILED, E FAILED, S ERROR, `workspace_volume_id` kept, history unchanged, exactly 3 events (`runtime.lost`, epoch, Session); second pass: zero writes, zero events; zero PVE mutations |
| L3-e | binding READY, fake PVE status 403 but VMID still occupied | — | pass | no write; no `runtime.lost` |
| L3-f | `ReconcileLost` races Resume/generation change | B READY observed missing; binding `revision` changes before commit (fake clock frozen) | pass | tuple check fails; no write |
| L4-a | crash after intent, before `thread/start` was sent | intent set; fake saw 0 calls | restart, pass, pass | E3 → UNKNOWN; 0 threads, no fence → E stays UNKNOWN, one `epoch.thread_start_unfenced` event (second pass: none); then Stop, Resume, pass → E5 STARTING; zero `thread/start` from the reconciler |
| L4-b | crash after `thread/start` succeeded, before activation commit | fake created T | restart, pass | UNKNOWN → 1 thread observed → ACTIVE(T); I5 holds (1 call) |
| L4-c | crash during login | login pending in memory | restart | slot gone; `account/read` decides; S and E unchanged. R5-A1 (C8): a login fence written before the first external effect stays set after the restart unless the in-process login had cleared it with a definite end; see R5-A1-j to R5-A1-m |
| L4-d | crash with binding pending `start` | B STARTING, pending `start` | restart, pass | startup B → UNKNOWN; lifecycle pass does not project past it; `Manager.Reconcile` resolves B only with settlement evidence S; the next pass projects |
| L4-e | restart at every step | snapshot each intermediate row state of L2-b | new Store on the same file, pass | same final state as the run without a crash, or UNKNOWN awaiting a fence; never two `thread/start` |
| L4-f | queued Start after crash (finding 4) | B pending `start`; fake guest `stopped`; ActiveTasks true | restart, pass ×2, Resume attempt | B stays UNKNOWN with pending `start`; no STOPPED write; `runtime.reconcile_unresolved` once; Resume 409; zero PVE Start calls |
| L4-g | buffered Start, no task, time elapses (R2 trace 1) | B pending `start`, no UPID; fake holds the POST undispatched; ActiveTasks false; history empty | advance fake clock far past any timeout; pass ×2; Delete attempt; fake dispatches the POST | B stays UNKNOWN; one event, then zero writes; Delete 409; the late start contradicts no recorded state |
| L4-g2 | buffered Stop, guest running (R2 trace 2) | B pending `stop`, no UPID; guest running | as L4-g | B stays UNKNOWN (never READY); S UNKNOWN; the late stop contradicts nothing |
| L4-g3 | correlated resolution (S1) | pending `start`, UPID recorded; fake task ends OK; guest running | pass, pass | READY; second pass zero writes and events |
| L4-g4 | history correlation is not evidence (R4-1, replaces R3 S2 row) | pending `stop` with issuance record, no UPID; history has exactly one ended, unconsumed `vzstop` by the Controller token for the issuance VMID at or after `issued_at` | pass ×2 | B stays UNKNOWN; zero writes after the first event; zero task-history queries by the reconciler; never settles automatically (R5-1) |
| L4-g5 | reboot is not settlement (R5-1; replaces the R4 S3 row) | as L4-g; then the fake node reboots (`uptime` resets, boot time > `issued_at + skew_max`; requests buffered before it are discarded) | pass ×2 | B stays UNKNOWN; one event, then zero writes; no settlement code reads boot time, `uptime` or `issued_at` |
| L4-g6 | late submission past a reboot (R4 review P1-1) | issuance committed at fake t0; the fake sender is suspended before it dials; clock advanced far past `skew_max`; fake node reboots; the sender resumes, dials the new boot, the request is accepted and its response dropped; the Controller restarts (the new process takes the instance lock) | pass ×2; then the fake applies the request | B stays UNKNOWN with issuance intact; zero settlement writes; zero PVE calls from recovery; the late effect contradicts no recorded state. Mutation check: restoring the R4 S3 rule makes this test fail |
| L4-g7 | cancellation is not settlement | the request is written; the caller's context is cancelled; the fake holds the request and dispatches it later | operation returns; pass ×2 | B UNKNOWN; nothing settles from cancellation, timeout or elapsed time; the fake counts exactly one arrival for the issuance |
| L4-g8 | exactly-once send | the fake closes the connection after reading the request, before responding | operation | no retry, reconnect or redirect; one arrival; B UNKNOWN |
| L4-h | queued Stop / clone / move / destroy | each pending op and replacement phase, prior-state status, no S | restart, pass | no resolution, no phase advance, no PVE mutation; resolves only with S |
| L4-i | bootstrap checkpoint INTENT at crash | — | restart, pass | checkpoint treated UNKNOWN; stage not re-run |
| L5-a | `thread/start` times out | fake creates the thread late | thread start, then retry | E UNKNOWN; retry refused (intent set); no second start |
| L5-a2 | timeout, zero list, late completion (finding 1) | fake delays creation past the timeout and past one `thread/list` returning 0 | timeout; pass; thread-start attempt; release late completion; pass | after first pass E UNKNOWN (no fence); second `thread/start` refused, fake records 1 call; final pass → E4 ACTIVE(late T); exactly one thread |
| L5-a3 | timeout, stop fence, zero list | as L5-a2 but Stop (fake kills the pending request), Resume | pass | E5 STARTING; a later thread start is admitted; fake records the first call never completed |
| L5-a4 | definite JSON-RPC error | fake returns an error response | thread start | E5r: intent cleared in the service; E STARTING |
| L5-b | UNKNOWN, two threads observed | fake lists 2 | pass ×3 | E stays UNKNOWN; exactly one `epoch.thread_ambiguous`; a third thread appearing → exactly one more |
| L5-c | UNKNOWN, guest unreachable | fake error | pass twice | no write; S UNKNOWN; the same result on retry |
| L5-d | binding UNKNOWN | B UNKNOWN | pass | E unchanged; S UNKNOWN; no PVE mutation |
| L6-a | double pass | each fixture above | pass, pass | second pass: zero writes, zero events (I7) |
| L6-b | concurrent reconcilers | two Store instances on one file, barrier start, every fixture including L5-b and L6-e | pass ‖ pass | exactly one transition per row and one event per transition or distinct observation; assert exact event counts |
| L6-c | reconciler races the thread service | E STARTING, intent set; E2 races E3 | concurrent | exactly one outcome, ACTIVE(T) directly or via UNKNOWN; never two threads |
| L6-d | Replace admission | E with intent, and E with thread | Replace | 409; zero PVE calls (D32) |
| L6-e | invariant violation | B READY, E FAILED | pass twice | no state write; exactly one `invariant_violation` event in total |
| L6-f | stale dependency (finding 2) | snapshot S READY / E STARTING / B READY; inject between snapshot and commit, one at a time: B → STOPPING; B `pending_operation` set; E intent set; E → UNKNOWN; workspace nulled; new epoch inserted | pass | commit aborts; zero writes, zero events; the next pass computes from the new rows |
| L6-g | stale observation | `thread/list` taken, then Stop + Resume before commit (fake clock frozen) | pass | E4/E5 commit aborts (binding `revision` changed) |
| L6-h | thread-start vs Stop (finding 3) | thread service holds slot mid-`thread/start` | Stop | 409; zero PVE Stop |
| L6-i | thread-start vs Replace | intent committed; Replace's REPLACING CAS in another Store | Replace | 409 from the atomic fence; zero PVE calls |
| L6-j | login vs Replace / Stop | login started; HTTP request returned; `await` still running | Replace; Stop | 409 until `await` ends; then admitted |
| R3-1a | startup conversion keeps the issuance record | pending `start` issued at T0 with UPID U recorded; restart converts B to UNKNOWN at T1 (bumps `revision`/`updated_at`); U ends OK | restart, pass | S1 settles on U; `pending_op_issued_at` still T0 and issuance unchanged by the conversion |
| R3-1b | consumed task is not evidence | op A settled by S1 on UPID U; op B (same kind, same VMID) issued with UPID U recorded again by a faulty store path | pass | settlement insert of U aborts (`UNIQUE(upid)` in `session_op_settlements`, R5-2); B stays UNKNOWN; one `session.invariant_violation` |
| R3-1c | S2 falsification trace (R4-1) | A `stop`: task t=10–11, response lost, A settled by S3 at t=12 (UPID never recorded or consumed); B `stop` issued t=13, POST held buffered; `skew_max`=5 | pass ×2; then fake dispatches B | B stays UNKNOWN on both passes; zero writes; the code has no history-correlation path, so A's task is never read as B's evidence; B's late stop contradicts no recorded state |
| R3-1d | phase update vs settlement | replacement in `clone_requested` with `phase_op_id` P1; snapshot taken; replacement advances to `move_requested` (P2) in another Store before commit; binding row untouched | pass | settlement commit aborts on replacement `revision`/`phase_op_id`; zero writes |
| R3-1e | S1 UPID type mismatch | pending `stop`, recorded UPID whose status reports type `vzstart` | pass | no write; one `session.invariant_violation` |
| R3-1f | issuance immutability | open op; store code path attempts to rewrite `pending_op_issued_at` or `phase_target_vmid` | write | trigger aborts; row unchanged |
| R3-2a | daemon restart is not settlement | as L4-g; fake PVE restarts pveproxy/pvedaemon but retains a worker holding the buffered request | pass; release the request | B stays UNKNOWN; no fence API exists (route 404); late effect contradicts nothing |
| R3-3a | rollback preflight refuses non-quiescent DB | each of: pending op, open replacement, UNKNOWN row, intent without thread, stray thread | `schema-rollback-preflight` | non-zero exit listing the exact rows; quiescent DB → pass |
| R3-3b | pre-17 writer on open op | schema-17 DB with open op A + UPID; raw schema-16 store code clears `pending_operation` | write | aborted by trigger; A, UPID unchanged |
| R3-3c | pre-17 writer admits B after quiescent rollback | quiescent DB; schema-16 code admits `start` (sets `pending_operation`, no issuance) | roll forward, startup | row `foreign_write=1`, `revision` advanced; quarantined; projected UNKNOWN; S1 refused; one `runtime.foreign_write_quarantined` |
| R3-3d | newer-schema guard | DB with `min_writer_schema` 18 | open with schema-17 binary | refused at open; no write |
| R3-4a | unresolved pending projects UNKNOWN | S ACTIVE, E ACTIVE(T), B pending `stop`, no S | restart, pass ×2 | startup: B UNKNOWN and S UNKNOWN in one transaction; E unchanged; pending, issuance, UPID intact; second pass zero writes, zero events; zero E2/E4/E5 and zero App Server calls |
| R3-4b | thread-service ambiguity projects | E STARTING with intent; `thread/start` times out | thread start | E UNKNOWN and S UNKNOWN in one transaction, 2 events |
| R3-B3a | success with wrong CWD | fake returns thread X with CWD `/root` | thread start; pass ×3 (fake `thread/list` returns X, then [], then [Y]) | E3s: E UNKNOWN, stray = X, S UNKNOWN; every pass: no state write, intent kept, `epoch.thread_stray` once per distinct observation; thread-start attempt 409; fake records exactly 1 `thread/start` |
| R3-B3b | wrong-CWD thread observed after timeout | `thread/start` times out; later `thread/list` returns one thread with wrong CWD | pass ×2 | reconciler records stray, E stays UNKNOWN; second pass zero writes |
| R3-B3c | stop fence does not clear a stray | R3-B3a, then Stop, Resume (fence exists), list returns [] | pass | no E5; intent kept |
| R3-ABA | frozen clock | fake clock frozen for the whole test; READY→STOPPED→READY→STOPPED; E1 then Stop/Resume | pass after each | each transition has a distinct event id (prior `revision` differs); E5 decides by `stopped_revision > thread_start_binding_revision`, never by equal timestamps; a CAS snapshot taken before an A→B→A change aborts |
| R4-2a | pre-17 clear of legacy pending (R3 review P1-2) | schema-17 DB; pre-17 code sets then clears `pending_operation` with `pending_op_id` NULL; then the schema-17 store makes ordinary writes (startup conversion, projection, a state CAS) | write ×2, restart, pass ×2 | row `foreign_write = 1` after the old writes and after every schema-17 write; one `runtime.foreign_write_quarantined` per revision; S0/S1 settlement, `ReconcileLost`, E2/E4/E5 refused; admission 409 |
| R4-2b | schema-17 write cannot clear | quarantined row; store path writes `foreign_write = 0` | write | trigger aborts; row unchanged |
| R4-2c | only authorized clearance | quarantined row at revision r; clearance row for r−1; then one for r in the same transaction as the update | clear ×2 | first aborts; second sets 0 and r+1; a later pre-17 write re-quarantines |
| R4-2d | inspect before rewrite | quarantined row with pending op; restart | startup | inspection event is inserted before the UNKNOWN conversion's write; conversion keeps `foreign_write = 1` |
| R4-3a | pin includes effort | fake `thread/start` returns the right CWD, provider and model, but effort missing; separately effort `low` vs pinned `high` | thread start; pass; `VerifyThread` | E3s (stray recorded), never E2; E4 refused; `VerifyThread` returns mismatch for both |
| R4-4a | clone UPID does not settle config PUT | `create`: clone UPID U ends OK, S1 settles the clone and the same transaction issues `config` (R5-3); PUT times out; fake later applies or drops it | pass ×2 | binding UNKNOWN with `config` issuance open; U consumed by the clone only; read-back equal to target is not settlement; no automatic settlement (R5-1) |
| R4-4b | config PUT 4xx | as R4-4a, PUT returns 400 | create | `config` settled `rejected` (S0) and binding FAILED in one write; E FAILED; S ERROR; no retry (R5-3) |
| R5-1a | instance lock | a second Controller process starts while the first holds the lock | start | refused before the database is opened for writing; zero writes |
| R5-1b | E5 sender revocation across a restart | E1 committed; the thread service is suspended before it writes `thread/start`; the process is killed; the new process (holding the lock) runs startup E3, then Stop, Resume, pass | pass | E5 STARTING; the fake records no `thread/start` from the dead instance; with the lock fake reporting "not held", E5 is refused and E stays UNKNOWN |
| R5-2a | literal issuance triggers on the real migration | every case of the R5 probe (A1–A4, B1–B16, N0–N7, Q0–Q2, F1–F6, C1–C6, G0–G6, J1–J2, E1–E24 in `docs/agents/tasks/2026-10-04-wp01a-r5-claude.md`) | as listed | the probe's expected outcome for every case, on the real schema-17 migration (not the reduced probe tables) |
| R5-3a | crash at the exact clone/config gap (R4 review P1-3) | fault injection after the clone's ledger row and its clear, before COMMIT (probe G1) | restart, pass ×2 | clone issuance and UPID intact, ledger empty; first pass: S1 settles the clone → `config_unissued`, B UNKNOWN, S UNKNOWN, one `runtime.reconcile_unresolved` (`create_config_unissued`); second pass zero writes; zero PUT; never READY |
| R5-3b | crash after the handoff commit, before the PUT | `config_open`; fake saw zero PUTs | restart, pass ×2 | B UNKNOWN with `config` open; zero PUT from recovery; no settlement |
| R5-3c | config 2xx | in-process `create` | create | one transaction settles `config` (S0) and writes STARTING with the `start` issuance; READY only after S1 on `start` |
| R5-3d | resolve `create` from clone evidence | a store path settles the clone and writes STARTING or READY | write | trigger aborts (probe C3, G4, G5); row unchanged |
| R5-3e | replacement chain | crash after settling a non-final in-phase issuance (`move` on the `moveNeedsAttach` path) before `attach` is issued; separately a phase advance or completion without a settled issuance | restart, pass; write | phase unchanged, no open issuance, B UNKNOWN, zero PVE mutation from recovery; the advance or completion aborts (probe E6–E10, E14) |
| R5-3f | requested continuation | `config_unissued` with no `config` ledger row; an explicitly requested continuation | continue | exactly one new `config` issuance and one PUT; with a `config` ledger row present, refused |
| R5-A1-a | C1 linked completion | replaced generation: replacement COMPLETE, replacement-keyed `config` ledger row, binding CREATING (then UNKNOWN after a restart) | requested continuation (Replace-retry) | recovery stays `config_settled_replaced`, issues nothing; the continuation commits the full-tuple CAS, UPDATE 1 and the `start` issuance in one transaction; probe A1-C1.1–.2 and A1-C2.10 on the real schema |
| R5-A1-b | C1 identity mismatch | each of: ledger VMID, replacement `target_vmid`, ledger generation, ledger kind or outcome differs from the binding; replacement INTENT; a ledger row for VMID 4021 with a binding on 4022 | completing write | aborts, row unchanged (probe A1-C1.3–.9, .13–.16) |
| R5-A1-c | C1 quarantine and consumption | quarantined binding; quarantined replacement row; binding-keyed ledger row already present; defective re-entry to `create` after the `start` settled | completing write | aborts every time (probe A1-C1.10–.12, .17–.20); a CAS race (binding or replacement revision moved between read and commit) aborts in Go |
| R5-A1-d | C2 gate order | fake 2xx to the `config` PUT; each of workspace readback, `VerifyIdentity`, `VerifyIsolated` fails in turn; separately a store path settles `config` and keeps `create` | create | no ledger row, binding UNKNOWN in `config_open`, zero further PUT; the defect row is `create_unresolved`, never `config_unissued` (probe A1-C2.2–.9) |
| R5-A1-e | C3 settled tail | crash after a `start`/`stop`/`delete` settled and before the tail finished; separately the review's ABA (tail ended, `start` re-admitted on another or the same VMID with no issuance) | restart, pass ×2 | the tail is recovered observation-only with zero PVE mutation; the ABA row is legacy and stays UNKNOWN (probe A1-C3.1–.7, .14–.19) |
| R5-A1-f | C3 marker forgery | forged marker, marker for another VMID or generation, marker beside an empty operation or an open issuance, a pre-17 write on a tail | write | aborts, or the row is quarantined and not a tail (probe A1-C3.6, .8–.13, .18) |
| R5-A1-g | C6 inventory | the product tree | static test | every non-GET call of `request`, `requestTask` and `postTask` in `internal/sessionruntime` is on the allowlist (six lifecycle, one network-enable PUT, seven console opens); a new call site fails until classified (probe A1-C6.12 pins `589eb23`) |
| R5-A1-h | C6 late network PUT | fake PVE buffers the network-enable PUT after the Controller dies; the checkpoint stays INTENT; Delete and Replace admission; the fake then delivers it to the same VMID and, in a variant, to a reused VMID | Delete; Replace; deliver | destroy is held (no `destroy` issuance opens, probe A1-C6.2–.3, .8); the PUT never reaches another guest; Stop admitted; once Observe sees `link_down=0` on every `net*` key the checkpoint is COMPLETE and the hold lifts; `link_down=1` never lifts it; the PUT carries a 40-hex `digest` and is sent once (probe A1-C6.13) |
| R5-A1-i | C6 scope | a console-open POST issued while a binding issuance is open | operation | refused before sending; none retried; no issuance row written for it |
| R5-A1-j | C8 failed cleanup | `CancelDeviceCodeLogin` errors, then `Close` errors; `await` ends | second `StartLogin`; account read; thread start | 409 each; `opens` stays 1 (retained WP00B fixture); the fence is set; removing the fence makes this fail (mutation check) |
| R5-A1-k | C8 restart | fence set; the Controller restarts (new process, instance lock held) | login, account read, thread start, thread reconcile; Stop; Resume | the first four 409; Stop and Resume admitted; the fence is still set after Stop and Resume; nothing clears it automatically |
| R5-A1-l | C8 fenced Stop | login ended with `Close` nil, fence set in this process lifetime; separately `Close` error; separately a Stop that settled before the login | Stop, then the clearance | the first clears (`stopped_revision` greater than the fence's binding revision, tuple equal, sender confirmed dead before the Stop's first write); the other two do not (probe A1-C8.17–.22) |
| R5-A1-m | C8 destroy hold | fence set | Replace; Delete | refused at admission and the `destroy` issuance cannot open (probe A1-C8.26–.31); Stop admitted |
| R5-A2-a | C6 lost runtime with the PUT in flight (review counterexample) | binding READY, `network_enabled` INTENT, fake PVE buffers the PUT; an external actor removes the guest; nextid proves the VMID free | reconciler pass; operator Delete; allocate and Replace for another Session; then the fake delivers the PUT | `ReconcileLost` → B FAILED with `network_release_unresolved`, E FAILED, S ERROR; Delete 409 and the DELETED write aborts; the allocator skips the VMID and the reservation triggers refuse it; no Controller guest holds the VMID at delivery (probe A2-C6.1–.6) |
| R5-A2-b | C6 hold predating schema 17 | a pre-17 DELETED binding (history row) and a replaced source generation, each with an INTENT or UNKNOWN `network_enabled` checkpoint | allocate; WP-01E inventory | every legacy VMID (binding, history, replacement source and target) is backfilled into the hold log, skipped by the allocator and listed (probe A2-C6.60-.69) |
| R5-A2-c | C6 replacement switch | source generation unresolved; separately only the target generation unresolved | complete the replacement | a switch away from an unresolved generation aborts; the switch onto the binding's own held VMID is allowed (a hold never blocks its own binding and generation) (probe A2-C6.6e, .7) |
| R5-A2-g | C6 every REPLACE and DELETE path (reviews of `b4982ce`, `c255a7c`, `709fbd3`) | a held binding, history, replacement and checkpoint row | delete, `INSERT OR REPLACE` and `UPDATE OR REPLACE` through `id`, `epoch_id`, the partial indexes, the unique keys and `rowid` of each of the four tables | the hold row is untouched; the VMID stays held and cannot be reserved (probe A2-C6.20-.40) |
| R5-A2-h | C6 legacy holds and release | pre-17 rows with unresolved checkpoints; the in-place COMPLETE update | migration backfill; release | every legacy VMID is held; COMPLETE with evidence is the only release, a forged release row is refused (probe A2-C6.41-.50) |
| R5-A2-d | C8 pinned epoch | E ACTIVE with a thread; separately E STARTING with intent; separately E UNKNOWN; separately a stray recorded | `StartLogin`; restart, then `StartLogin` | 409 `login_identity_pinned`; no App Server child opened (`opens` stays 0); the fence write aborts in the database (probe A2-C8.2–.5) |
| R5-A2-e | C8 race of login and E1 | E STARTING, no intent | login and thread start in both commit orders | exactly one commits; login first → the intent write aborts; E1 first → the fence write aborts (probe A2-C8.6–.9) |
| R5-A2-f | C8 identity at E1 | guest logged in to another account than the epoch identity; separately `account/read` fails | thread start | no intent, no `thread/start`, one `epoch.identity_mismatch` event without account data |
| L6-k | crash between state write and event | fault injection after the state UPDATE, before COMMIT | restart, pass | neither row nor event persisted; pass writes both exactly once |

Every test runs on Windows and Linux with the fake clock, without real Proxmox or a real App Server.

### Production DB-copy dry-run expectation (WP-01E)

Input: a `sqlite3 .backup` copy of the live LXC210 database (schema 16), taken by the runtime lease holder. Dry-run mode means the reconciler computes and prints its planned transactions (tuple, writes, event ids) without committing them, using read-only PVE observation (status, `ActiveTasks`, nextid). No App Server call is needed because neither epoch has an intent. The schema-17 columns come with WP-01B. On a schema-16 copy the dry-run reads them as NULL, which changes no outcome below. It also confirms that no binding has a pending operation, so no settlement evidence is needed.

These rows are **expected coverage, not an executed dry-run**. R5 changes no outcome here: neither binding has a pending operation, so S0/S1, the ledger and the handoff are not exercised. Expected rows, per supervisor read-only observation on 2026-10-04: binding 4002 READY and 4003 DELETED, both with empty `pending_operation`; both Sessions PROVISIONING; both epochs STARTING with no intent and no thread; `p28-accept-1.workspace_volume_id = pool:subvol-4002-disk-0`; `p28-accept-2.workspace_volume_id IS NULL`.

| Session | Binding as observed | Planned writes | Not written |
| --- | --- | --- | --- |
| `p28-accept-1` | 4002 READY; PVE: present, running, no active task | `sessions.state` PROVISIONING→READY; one `session.state_projected` event | epoch stays STARTING (`awaiting_thread_start`); binding and workspace untouched; no `ReconcileLost`; no login or thread call |
| `p28-accept-2` | 4003 DELETED; history row with vmid 4003; PVE: absent | epoch STARTING→FAILED (`ended_at` set, reason `runtime_deleted`) with one `epoch.state_changed` event; Session PROVISIONING→`DELETED` with one `session.state_projected` event | binding and history untouched; nothing sent to PVE |

Pass criteria:

- Exactly three state changes (one for `p28-accept-1`, two for `p28-accept-2`) and exactly three events, all with deterministic ids.
- A second dry-run over the applied copy plans zero writes and zero events.
- `PRAGMA integrity_check` returns ok, and the reconciler does not change the schema version.

Any divergence aborts the apply and is reported, with no improvised rollback or repair. Divergence means: 4002 absent or with an active task, 4003 present, a non-empty `pending_operation`, an epoch with an intent, or a `workspace_volume_id` differing from the values above. Applying the writes in production is WP-01F, under the D29 preconditions.

## Spark orchestrator and Controller API

Spark is a persistent backend epoch, not a P25 worker. It receives only narrow Controller operations:

```text
create_child_task
get_child_task
list_child_tasks
wait_child_task
cancel_child_task
```

Every state-changing request includes Session ID, epoch ID, and idempotency key. Spark cannot allocate VMIDs, call Proxmox/K3s directly, write the task database, or reconcile UNKNOWN outcomes. The Controller creates GLM child tasks through the existing task/attempt/worker path and persists their mapping to the orchestrating epoch.

Prove in order: one GLM child with result continuation; three dependent GLM child calls; parallel independent children. Then test child failure, cancellation, ambiguous dispatch, Controller restart, and duplicate-side-effect prevention. Do not enable automatic Session fallback to Spark before these gates pass.

## Session API and Web UI

Add a dedicated Session API instead of overloading `/v1/tasks`. The API covers Session create/list/read, start/stop/delete, turns/interrupt, manual switch, epoch/handoff history, events/SSE, and read-only quota. All writes use authorization, bounded inputs, idempotency, and explicit UNKNOWN handling.

The fixed Linux Web UI uses an authenticated BFF and private/Tailnet access. Preserve the existing task console as a separate surface. Show Session, active backend/epoch, runtime/LXC state, repository/workspace, turn state, auto-failover setting, and handoff history. Show A/B quota values, reset times, observation time, freshness, and unavailable state. Display epoch transitions explicitly; never imply that switching resumes the same provider thread.

Provide manual controls for authorized targets: Codex A, Codex B, or Spark+GLM. Hide unauthorized choices. Show drain, handoff, start, complete, failed, and UNKNOWN transition states. The browser never calls Controller/Proxmox/Kubernetes/provider endpoints directly.

## Rollout gates and feature flags

Keep independent flags:

```text
session_ui_enabled
codex_b_enabled
spark_orchestration_enabled
quota_monitor_enabled
automatic_failover_enabled
automatic_failback_enabled
cross_account_failover_enabled
```

Initial defaults keep all automatic routing and cross-account behavior off. Roll out in this order:

```text
manual Codex A → manual authorized Codex B → Session API/runtime and
authenticated Linux Web UI → quota display → manual Spark → manual handoff
→ automatic A/B-primary to Spark
→ automatic failback → optional authorized cross-account policy
```

Disable automation without disabling manual Sessions. Existing P25/P26 tasks must remain independently operational.

## Failure and acceptance matrix

Test Session create/resume, A/B identity separation, stop/restart/runtime replacement, workspace continuity, quota freshness/unknown/outage, manual handoff, emergency handoff, target failure, Spark-to-GLM sequential and parallel delegation, child failure/cancellation, Controller restart, LXC loss, App Server EOF/malformed response, stream disconnect, duplicate turns/switches/child dispatch, UNKNOWN recovery, credential redaction, and unchanged task UI/P25/P26 behavior.

No test may equate mock/schema evidence with real account identity, quota source, provider turn, or production acceptance. Report live and deterministic evidence separately. Do not claim completion until the Linux end-to-end flow and required isolation/failure tests pass.

## Production migration boundary

Functional Session work and production Controller rollout remain separate. The 2026-09-29 evidence records a production/source migration mismatch: production database schema v5 versus source migration v6, plus route configuration/secret references not found in the inspected production unit/environment. Before any production upgrade, test the exact migration on a copy of the database, verify integrity and rollback, reconcile the current GLM path and route configuration, locate authorized secret sources, back up, stage, health-test, deploy, verify P25/P26 and Session behavior, and rehearse rollback.

Do not restart/update production Controller, delete VMs/LXCs/claims, or clean artifacts to advance P28 before their explicit safety gates.

## Implementation sequence

Follow the 14 ordered Tasks in `docs/superpowers/plans/2026-09-30-p28-linux-multi-backend-codex-session-control-plane.md`: baseline/spec; Linux probes; Session schema; persistent capacity; Codex A; Codex B; authenticated Session API/Linux Web UI; quota monitor; manual handoff; Spark→GLM; automatic failover; failback; optional cross-account routing; production migration.

Each task records tests, runtime evidence, unresolved gates, and review findings in the P28 execution ledger. Automatic phases cannot precede the manual handoff and orchestration gates.
