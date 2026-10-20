# V3 acceptance reconciliation — 2026-10-05 (V3-ACC)

Lane: Muse (V3-ACC), branch `agent/muse-v3acc-20261005b`, base `131bd4a`.
Write surface: this file only. Docs-only reconciliation: no runtime, lease, DB,
or production contact. No agent holds a lease (board D11 reset,
`docs/CURRENT_STATE.md` §1).

## Method and verdict vocabulary (per task brief)

- **PROVEN** — fresh, reproducible reference observed in this tree during this
  session (file content read, command output seen, object resolved).
- **HISTORICAL** — recorded evidence in this tree, not re-run in this session;
  stands as record, re-validate before any live release claim.
- **OPEN** — not demonstrated in this tree, criterion unmet, or blocked.

Every claim below was checked against this tree. Nothing is claimed that was
not found here.

## Inputs verified, and what could NOT be verified

1. Phase contract: `deploy/bootstrap/v3/Invoke-V3Migration.ps1 -ShowPlan`
   output observed fresh this session (P0–P30 titles, `PLAN_VERSION=v3-final`).
   Criterion strings below are those titles.
2. Staged gates: `docs/deployment.md` read fresh (5 staging gates, worker
   runtime gate, storage checkpoint, MCP gateway section).
3. Overlay: `docs/superpowers/plans/2026-10-01-v3-reconciled-execution.md`
   read fresh (acceptance boundaries table, 7-item remaining-execution list).
   Its own header notes its 2026-10-01/02 counts are superseded by
   `docs/CURRENT_STATE.md`; current state below is cited to the board.
4. Migration evidence: every `docs/migration/p*.md` / `v3-*.md` file in this
   tree was read fresh (see §5 for the inventory). Standalone files for
   P0–P5, P11, P12, P16, P18, P23/P24 and P30 do **not** exist in this tree;
   those phases are evidenced only inside other documents or code.
5. The earlier draft at `../_inputs/muse-v3acc/docs/migration/` was read and
   spot-checked. Three of its load-bearing claims could NOT be verified in
   this tree and are not reused:
   - Its "canonical audit source" `docs/execution/AUDIT_REPORT.md` (and
     `docs/execution/GATES.md`): `docs/execution/` does not exist in this
     tree (verified by directory listing). Any draft cell whose only
     reference is that directory is marked OPEN or re-grounded below.
   - Its lease statement ("Antigravity holds `legacy-plane-audit` /
     `<control-guest>` / `session-pool`"): contradicts the board (D11 reset, no
     leases). Corrected above; the draft's executor/interface framing is
     dropped.
   - Task/commit SHAs it cites from live runs (e.g. P13 `8e01efa6…`, P25
     `0bbfabc6…`, P14 `c269ea6…`): spot-checked with `git cat-file -t` —
     these objects are **not resolvable** in this tree (exit 128). They
     remain doc-cited record only, not verifiable references here. The P29
     snapshot `55fb69834e08cc80fe85b383d90d6d72c7bb6151` **does** resolve
     (verified fresh).
6. Go gates were **not** re-run in this session (toolchain needs interactive
   approval in this environment). Suite/board test claims are therefore
   HISTORICAL here even where the board records a fresh pass.

## 1. V3 phases P0–P30

| ID | Criterion (phase contract, one line) | Status | Reference (file + section, or commit) |
| --- | --- | --- | --- |
| P0 | Freeze the superseded V2 bootstrap | HISTORICAL | `docs/migration/v3-inventory-2026-09-19.md` §Guests (V2 allowlist already destroyed pre-V3); `deploy/bootstrap/Freeze-V2.ps1` present in tree (content not reviewed this session) |
| P1 | Inventory Proxmox, recovery inputs, Git, and bootstrap state | HISTORICAL | `docs/migration/v3-inventory-2026-09-19.md` (guest table, storage, recovery assets observed, not re-observed) |
| P2 | Preserve committed Git history and record intentional exclusions | HISTORICAL | `docs/migration/v3-git-preservation-2026-09-19.md` (refs `main 729afde`, v3 `7a4cf28`, clean trees at inspection; exclusions listed) |
| P3 | Replace V2 architecture documents and bootstrap target | HISTORICAL | Architecture replacement content read fresh in `docs/architecture.md` (Persistent roles: Controller/router/broker/capacity separation; Task path Controller→publication; Invariants: `dedicated-lxc` default, Capacity-Manager-only VMID mutation, secret-free workers, UNKNOWN non-replay). Bootstrap-target replacement: the V3 runtime capsule `C:\WebCodexBootstrap` carries the V3 freeze marker with `rebuild.ps1` hash matching the V3 source guard (`docs/migration/v3-inventory-2026-09-19.md` §Windows bootstrap), and its scripts were synchronized to the checked-in `deploy/bootstrap` V3 sources with matching SHA-256 before the P19 PASS (`docs/migration/p19-windows-bootstrap-2026-09-21.md` §Current gate status) — the V2 entrypoint stays frozen as an independent recovery path only (`docs/deployment.md` staging preamble) |
| P4 | Implement Controller API, MCP, SQLite state, and codexctl | OPEN | Gap verified fresh: `cmd/codexctl/main.go:122` returns `command %q is unsupported: Controller endpoint is not implemented` (grep, this session); `docs/migration/p13-readiness-2026-09-20.md` §Current evidence (scheduler/background loop incomplete, no live external E2E at that checkpoint) |
| P5 | Implement codex-agentd with Codex App Server primitives | HISTORICAL | Substantive coverage read fresh (not just filenames): `internal/agentd/client_test.go` `TestClientInitializesThenStartsThreadAndTurn` (initialize/initialized/thread-start/turn-start wire messages, thread ID, streamed events) + `TestClientResumesThreadAndInterruptsTurn`; `internal/agentd/process_test.go` stdio spawn, secret non-inheritance, App Server stdio protocol; `internal/agentd/service_test.go` `TestServiceCreatesAndPersistsThreadForAttempt` (thread persisted to SQLite, `codex.event` forwarded), `TestServiceResumesPersistedThreadForFollowUp` (`thread/resume` only, no new `thread/start`), `TestServiceInterruptsTurnOnPersistedThread`; `cmd/agentd/session_test.go` `TestSessionFollowUpResumesSameThread` (start→resume→turn→collect on one thread). Boundary noted: the p13 direct-Job proof expressly excludes the agentd wrapper (`docs/migration/p13-readiness-2026-09-20.md:130`); agentd-path live proof rests on the Controller-dispatched GLM runs (P13a/P15a rows). Suite pass recorded in `docs/CURRENT_STATE.md` §1, not re-run here (§Method.6) |
| P6 | Discover and validate CC Hub model profiles without exposing secrets | HISTORICAL | `docs/migration/p6-cc-hub-discovery-2026-09-19.md` (authenticated `/v1/models` HTTP 200; IDs `muse-spark-1.3-contributor`, `mimo-v2.5`, `glm-5.3-flash`; no credential recorded) |
| P7 | Run provider compatibility gates | HISTORICAL | `docs/migration/p7-provider-compatibility-2026-09-19.md` + `p7-provider-compatibility-2026-09-20.md` recheck (GLM Chat Completions HTTP 200 + tool call; Responses/Messages routes rejected for GLM). Residuals recorded in-tree: OpenAI-direct regression and Controller-dispatched Muse unproven (`docs/migration/p26-responses-provider-probe-2026-09-22.md` §Codex CLI probes) |
| P8 | Create privileged `<k3s-control-guest>` and install pinned K3s | HISTORICAL | `docs/migration/p8-p10-k3s-lxc-2026-09-19.md` §P8 (K3s `v1.37.0+k3s1`, installer SHA256 `ed01f89f…`, control-plane `Ready` + taint recorded). Currency not rechecked; no live cluster access this session |
| P9 | Run three disposable privileged K3s-agent lifecycle cycles | HISTORICAL | `docs/migration/p8-p10-k3s-lxc-2026-09-19.md` §P9 (`<worker-b>`/`<worker-c>`/`<worker-d>` cycles, lifecycle rule, `--purge` destroy recorded) |
| P10 | Build the secret-free dynamic worker template | HISTORICAL | `docs/migration/p8-p10-k3s-lxc-2026-09-19.md` §P10 (zero-byte env, no token/key markers found; P11 must inject join config at claim time) |
| P11 | Implement narrow Proxmox capacity management for VMIDs 3000-3899 | HISTORICAL | Implementation + test coverage verified fresh by listing: `internal/capacity/` (`identity.go`, `manager.go`, `metadata.go`, `proxmox.go`, `release_lifecycle.go` with matching `*_test.go` for each). Narrow permission evidence recorded: `CodexWorkerController` role with `SDN.Use` scoped to `/sdn/zones/localnetwork`, clone waits on UPID (`docs/migration/p13-readiness-2026-09-20.md` §2026-09-20 Controller E2E update); `VerifyIdentity` exact-VMID/hostname/metadata check, `release_progress` ledger, quiescent `REMOVE_NODE` ordering (same doc §Release lifecycle checkpoint). Residuals recorded: four historical UNKNOWN claims (`<worker-a>`/`<worker-i>`/`<worker-j>`/`<worker-k>`, `docs/migration/p27-scale-out-preflight-2026-09-23.md` §Initial preflight) plus VMID `<worker-c>` UNKNOWN fail-closed (`p27-scale-out-preflight` §Live proof) |
| P12 | Implement K3s executor | HISTORICAL | `internal/executor/k3s/` present in tree; deterministic REST Job adapter with HTTP-fake coverage recorded (`docs/migration/p13-readiness-2026-09-20.md` §Current evidence); live direct-Job proof in P13 row |
| P13a | Controller-dispatched validation + local commit (GLM path) | HISTORICAL | `docs/migration/p13-readiness-2026-09-20.md` §2026-09-21 deterministic-branch recheck: clean recheck task `task-1d85d589ca16248d03b660dcd6262704` completed with `muse.response → muse.tool_call → muse.tool_result → muse.response → muse.completed`, commit `f2b10068…` cited (object NOT resolvable here, §Method.5), completion `PASSED` on the generated deterministic branch, `task.SUCCEEDED` |
| P13b | Direct K3s → Codex → local commit (non-Controller path) | HISTORICAL | Same doc §2026-09-20 direct evidence (Job `codex-p13-e2e-20260920-r15`, commit `8e01efa6…` cited — object NOT resolvable here, §Method.5); proves the plain path only, not the Controller dispatch path |
| P13c | Controller-dispatched Muse profile validation + commit | OPEN | Same doc §§2026-09-21 profile routing / Muse adapter: explicit Muse Controller Job produced no terminal tool call (validation failed, target file absent); adapter + CCH manual continuation staged but real tool round trip plus downstream validation/commit/events unproven at that checkpoint |
| P14 | Validate publication and Git unknown-outcome reconciliation | HISTORICAL | `docs/migration/p14-publication-2026-09-20.md` (unit boundary + 2026-09-21 live E2E: disposable repo, branch push at `c269ea6…` cited / object NOT resolvable here, PR create + cancel→UNKNOWN→reuse; live test gated behind `p14live` tag) |
| P15a | Provider routing configuration + GLM wire probes (partial evidence) | HISTORICAL | `docs/migration/p15-provider-routing-2026-09-20.md` (order OpenAI→Muse, GLM `wire_api=chat-completions`; K3s Job `glm-p16-wire-probe-20260920` PASS; live GLM Chat tool-loop + coding-agent User-Agent proof, agentd SHA `b88eb21e…` cited). Configuration and probe evidence only |
| P15b | Clean OpenAI → Muse → GLM failover attempts (acceptance) | OPEN | Same doc: explicit Muse Controller Job produced no terminal tool call; Muse direct adapter blocked on CCH availability (`§§2026-09-21 live profile-routing checkpoint`, `Muse direct Responses routing update`). Note: the doc's later `§2026-09-21 GLM bounded worker evidence` does record a bounded GLM run with `ValidationState=PASSED`, commit `a6bfab01…` cited, and `task.SUCCEEDED` — that is single-profile GLM task evidence, not a clean cross-provider failover attempt (no OpenAI→Muse→GLM exhaustion-driven switch is recorded). No successful clean failover attempt is recorded |
| P16 | Validate GLM-5.3 Flash worker tasks | HISTORICAL (bounded loop only) | `docs/migration/p15-provider-routing-2026-09-20.md` §GLM bounded worker evidence (commit `a6bfab01…` cited); `docs/migration/p22-p25-runtime-2026-09-22.md` §P25 (task `task-7185d49699130f48288904235d0bb4e1`, commit `0bbfabc6…` cited / object NOT resolvable here). Open-ended coding reliability explicitly not claimed (P25 §Remaining gates) |
| P17 | Add Kueue after plain K3s E2E | HISTORICAL | `deploy/kueue/codex-queues.yaml` present in tree (fresh listing); `docs/migration/p17-kueue-2026-09-21.md` (Kueue v0.19.5 applied; Workload `job-task-832106566092fb867685069f7ac0acf3-5a0f4b5c9b9af0d6-b4e9f` ADMITTED=True; release DONE/COMPLETED). Live manager state not rechecked |
| P18 | Run failure injection | OPEN | No dedicated evidence file in tree (§Method.4); only incidental matrix-open statements (`docs/migration/p27-scale-out-preflight-2026-09-23.md:130`; `docs/migration/p27-codex-host-routing-2026-09-23.md` gate table). Provider-outage / cancellation / duplicate-effect matrix not run |
| P19 | Re-verify independent Windows bootstrap | HISTORICAL | `docs/migration/p19-windows-bootstrap-2026-09-21.md` (PASS recorded: `stop_ok/ssh_ok/inventory_ok/restart_ok=true`, `independence_test=success`). Not re-run |
| P20 | Compute migration readiness from actual evidence | HISTORICAL | `docs/migration/p20-readiness-2026-09-22.md` (`readiness_gate=success`, `READY_FOR_DESTRUCTION=true` recorded; one-time gate) |
| P21 | Reconcile legacy resources only if readiness is true | HISTORICAL | `docs/migration/p21-legacy-reconciliation-2026-09-22.md` (`<legacy-vm>` + `<legacy-ct>` destroyed under explicit authorization recorded; stage exit 0; protected guests intact) |
| P22 | Build final `<control-guest>` control plane | HISTORICAL | `docs/migration/p22-p25-runtime-2026-09-22.md` §P22 (Controller service on `:18080`, `/v1/health` + `/v1/ready` 200, artifact `517749d7…` cited). Current control-plane state not rechecked |
| P23 | Build final `<runner-guest>` special execution path | HISTORICAL (build recorded; executor deferred by decision) | `docs/migration/p22-p25-runtime-2026-09-22.md` §P23 (Codex CLI `0.155.0`, artifact `660e159a…` cited, `vm-special` class); deferral decision in `docs/migration/p26-recovery-2026-09-22.md` §Confirmed `<runner-guest>` architecture decision (diagnostic/recovery guest, not the task queue) |
| P24 | Restrict Windows runner | HISTORICAL | `docs/migration/p22-p25-runtime-2026-09-22.md` §P24 (`allowed_roots` → `C:\WebCodexWorkspace` recorded; no restart performed in that gate) |
| P25 | Run isolated production-style E2E | HISTORICAL (bounded GLM loop; matrices below open) | `docs/migration/p22-p25-runtime-2026-09-22.md` §P25 (task `task-7185d49699130f48288904235d0bb4e1` SUCCEEDED/COMPLETED/PASSED; Kueue ADMITTED+FINISHED; release COMPLETED). Unmet cells per the actual sources: open-ended coding reliability + provider `/responses` (P25 §Remaining gates); worker-image bootstrap independence — per-node import required, registry/template path pending (same §Remaining gates); OpenAI direct regression + Muse Responses/tool-use + broader P25 failure-injection matrix (`docs/migration/p27-scale-out-preflight-2026-09-23.md` §Updated GLM image proof). "A/B/C/D" appears in no in-tree source (verified by grep); the draft's `requireRoute` refusal claim traces only to absent `docs/execution/` — unverified here |
| P26 | Verify reboot recovery | HISTORICAL | `docs/migration/p26-recovery-2026-09-22.md` (idle reboot PASS, task-list SHA preserved) + §2026-09-23 active restart (same Job/handle completed post-restart, validation PASSED, commits `6829bd72…`/`77733d75…` cited; UNKNOWN reconciled to DONE/COMPLETED). Earlier `ImagePullBackOff` probe + VMID `<worker-h>` cleanup in `p26-reasoning-and-3010-cleanup-2026-09-22.md`. Broader outage/cancel/duplicate matrix open (see P18) |
| P27 | Verify scale-out and scale-in | HISTORICAL (2-task concurrency; 0/1/3/5 matrix not fully proven) | `docs/migration/p27-scale-out-preflight-2026-09-23.md` §Live proof (tasks `task-8cc1e130…`/`task-040cdc91…` on VMIDs `<worker-b>`/`<worker-d>` overlapping Running, both SUCCEEDED + DONE/COMPLETED; clone race fix `0d135ce` cited) + updated-image proof (task `task-7f827972…`, image `agentd-glm-chat-ua-b88eb21e`). `docs/deployment.md` §Worker runtime gate: verified for `<base-template>` path only; templates `<fixed-template>`/`<glm-template>` unproven (read fresh) |
| P28 | Run secret and isolation audit | HISTORICAL (heuristic scan + 2 probes; standard-scanner gap stated in doc) | `docs/migration/p28-secret-isolation-audit-2026-09-23.md` (129-commit heuristic scan, no confirmed live credential; no `gitleaks`/`trufflehog`/`detect-secrets`/`git-secrets` installed — doc's own caveat; two cross-task isolation probes SUCCEEDED/PASSED, commits `8d3ccea0…`/`2a828543…` cited; release reconciled DONE/COMPLETED). Residual B14 per `docs/CURRENT_STATE.md` §5 (tree fixed this round; history residual open). P28 session-bootstrap/helper notes (`p28-session-bootstrap-2026-10-01.md`, `p28-helper-integration-2026-10-03.md`) are later-slice evidence, not this audit |
| P29 | Run release CI | OPEN | `docs/migration/p29-release-ci-2026-09-23.md` records Linux checks at snapshot `55fb698` (object verified present, §Method.5) but stale relative to tip; `.github/workflows/` absent (verified fresh); hosted CI never ran (`docs/CURRENT_STATE.md` §§1, 3.2). GOV-CI dispatched separately (board §4) |
| P30 | Publish V3 operations documentation | OPEN (doc exists; final pass pending) | `docs/operations.md` exists, 169 lines (verified fresh; content not reviewed this session); final pass after V3-ACC per `docs/CURRENT_STATE.md` §3.2 |

## 2. Staged gates in `docs/deployment.md` (read fresh)

| Gate | Criterion (one line) | Status | Reference |
| --- | --- | --- | --- |
| G1 | Freeze V2, inventory, preserve Git, publish V3 source | HISTORICAL | §1 + P0–P3 rows; publication scope; remote state recorded in overlay (§3, "Publication checkpoint" of `p28-session-bootstrap-2026-10-01.md`: `origin/codex-homelab-v3` at `331d587…` cited, 144 commits ahead, no push — not rechecked) |
| G2a | agentd, discovery, provider compat (GLM path; Muse residuals) | HISTORICAL | §2 + P5–P7 rows (provider residuals enumerated in P7) |
| G2b | Complete Controller API surface incl. codexctl (no "not implemented") | OPEN | P4 row: `cmd/codexctl/main.go:122` "not implemented" verified fresh |
| G3 | Privileged `<k3s-control-guest>`, ≥3 disposable lifecycle cycles | HISTORICAL | §3 + P8–P9 rows |
| G4 | Secret-free template, narrow identity, K3s executor, commit/publication flows | HISTORICAL | §4 + P10–P14 rows |
| G5a | Kueue only after plain K3s E2E | HISTORICAL | §5 + P17 row (admission + completion recorded) |
| G5b | Failover gate before destructive reconcile | OPEN | §5 + P15b row (no successful clean failover attempt recorded) |
| G5c | Recovery gate before destructive reconcile | HISTORICAL | §5 + P26 row (idle + active-restart recovery recorded; broader matrix in P18) |
| G5d1 | Security audit evidence (heuristic scan + isolation probes) | HISTORICAL | §5 + P28 row (129-commit heuristic scan, two cross-task probes SUCCEEDED/PASSED; standard-scanner gap + B14 history residual stated) |
| G5d2 | Security-gate-before-destructive-reconcile ordering (deployment §5) | OPEN | `docs/deployment.md:9` requires the ordering, but the P28 audit is dated 2026-09-23 (`p28-secret-isolation-audit-2026-09-23.md`) while the P21 destructive reconciliation is dated 2026-09-22 (`p21-legacy-reconciliation-2026-09-22.md`): the recorded destructive reconcile preceded the recorded audit, so the ordering is unmet in the evidence |
| G5e | Release CI gate before destructive reconcile | OPEN | §5 + P29 row (hosted CI never ran) |
| GW | Worker runtime gate: `<base-template>` + GLM Chat adapter image | HISTORICAL (tested path only) | `docs/deployment.md` §Worker runtime gate, read fresh (image `localhost/codex-worker:agentd-glm-chat-ua-b88eb21e`; doc states `<fixed-template>`/`<glm-template>` unproven and P25 matrix unclosed) |

## 3. Acceptance boundaries (overlay §Acceptance boundaries for the current slice)

Later-session-slice gates, mapped to in-tree evidence. None is a V3 P-cell.

| Gate | Status | Reference |
| --- | --- | --- |
| Diagnostic restart and SSH pin persistence | HISTORICAL | `docs/migration/p28-session-bootstrap-2026-10-01.md` §§Diagnostic reboot, Approved clone-only sanitation (reboot intent, unchanged keys/pin/workspace, backup SHA `5ee1e906…` cited) |
| Codex A source baseline (identity report recorded) | HISTORICAL | Same doc §Diagnostic reboot (`<diagnostic-worker>` `type=chatgpt`/`planType=plus` reported; no credential transfer) |
| Codex A acceptance (entitlement / stable-identity proof) | OPEN | Same doc's own bound (not entitlement proof); Task5 not passed |
| Sanitized `account/read` client helper | HISTORICAL (source slice) | Same doc §Sanitized App Server account/read client (unit-tested; not identity acceptance — doc's own bound) |
| Durable software orchestration | HISTORICAL (source/test only) | Same doc §§Reviewed durable bootstrap source slice → Controller bootstrap composition (mock/Linux suites recorded; production bootstrap disabled — doc's own bound) |
| Production bootstrap and READY | OPEN | Same doc (bootstrap disabled, `SESSION_BOOTSTRAP_ENABLED` unset; Task5 not passed); board §3.2 (T4 STOPPED at G-LIFECYCLE) |
| Authenticated Session history and restart | OPEN | Same doc (account null, empty history; no authenticated turn) |
| GitHub publication | OPEN | Same doc §Publication checkpoint (not performed); board §4 GOV-SYNC BLOCKED on owner (D7) |

## 4. Remaining-execution list (overlay §Remaining execution sequence)

| Item | Subject | Status |
| --- | --- | --- |
| 1 | Restricted-console/pinned-SSH driver review + validation; bootstrap stays disabled | OPEN (source slices recorded in `p28-session-bootstrap-2026-10-01.md`; production driver/READY open) |
| 2 | Per-runtime App Server lifetime, device-auth flow, Codex A provisioning, identity gates | OPEN (protocol client source recorded; no live login/turn) |
| 3 | Session lifecycle API + Web UI after driver/identity gates | OPEN (board §4: P28-T4..T14 BLOCKED on G-LIFECYCLE) |
| 4 | Manual backend-epoch handoff, delegation, cancellation/restart semantics | OPEN (automatic switching disabled per board D5) |
| 5 | Linux Session Codex CLI update gate (0.160.0 staged, 0.155.0 pinned) | OPEN (staged only; `p28-session-bootstrap-2026-10-01.md` §Linux Session Codex CLI update gate) |
| 6 | Reconcile V3 acceptance matrices from repository evidence | HISTORICAL (this file, V3-ACC deliverable; third review pending) |
| 7 | Cumulative secret audit + authorized push + release tag after matrix passes | OPEN (board §§4–5: GOV-SYNC D7, B15, GOV-CI BLOCKED on owner; release rule §6 below) |

## 5. Evidence-note inventory (`docs/migration/` in this tree)

Present and read: `v3-git-preservation-`, `v3-inventory-`, `p6-`, `p7-` (×2),
`p8-p10-`, `p13-`, `p14-`, `p15-`, `p17-`, `p19-`, `p20-`, `p21-`,
`p22-p25-runtime-`, `p26-recovery-`, `p26-reasoning-and-3010-cleanup-`,
`p26-responses-provider-probe-`, `p27-codex-host-routing-`,
`p27-dual-interface-`, `p27-scale-out-preflight-`, `p28-helper-integration-`,
`p28-secret-isolation-audit-`, `p28-session-bootstrap-2026-10-01.md`,
`p29-release-ci-2026-09-23.md`, plus `agent-dispatch-2026-10-05.md` and
`worktree-audit-2026-10-05.md`. No standalone notes exist for P0–P5, P11, P12,
P16, P18, P23/P24 or P30; those cells rest on the files above and on code
presence. Live-task/commit SHAs cited inside these notes are doc record, not
tree-resolvable objects here (§Method.5).

## 6. Summary counts (34 P-rows: P0–P12, P13a/b/c, P14, P15a/b, P16–P30)

- PROVEN: 0. This session re-ran no live gate (docs-only lane; toolchain
  approval unavailable). Fresh observations made here (plan output, codexctl
  gap grep, missing workflows dir, unresolvable cited objects, hygiene pass,
  in-tree grep for the P25 matrix label) ground the OPEN cells but no
  acceptance cell is freshly reproduced.
- HISTORICAL: 28 (every P-row except the 6 OPEN below).
- OPEN: 6 (P4, P13c, P15b, P18, P29, P30), plus one OPEN gate row
  (G5d2: security-gate-before-destructive-reconcile ordering unmet in the
  dated evidence), plus open residuals inside HISTORICAL cells
  (P7 OpenAI-direct regression; P16 open-ended coding reliability;
  P25 open-ended coding + provider `/responses` + worker-image
  independence; P27 0/1/3/5 scale matrix + `<fixed-template>`/`<glm-template>` images; P11 five
  UNKNOWN claims `<worker-a>`/`<worker-c>`/`<worker-i>`/`<worker-j>`/`<worker-k>`; P28 standard-scanner gap + B14
  history residual).

## 7. OPEN items ordered by how much they block a release

Release-blocking acceptance gates first; the P30 documentation pass last.

1. **P29 release CI** — hosted CI has never run; local evidence stale; no
   workflow in tree. Blocks any release tag (with GOV-CI, board §4).
2. **P18 failure injection** — provider-outage / cancellation /
   duplicate-effect matrix never run. Required before destructive
   reconciliation (deployment §5) and any release claim.
3. **P4 Controller/codexctl gap** — some `codexctl` commands return
   "Controller endpoint is not implemented" (verified fresh). The control
   surface is incomplete regardless of historical backend evidence.
4. **P15b clean failover acceptance** — no successful clean OpenAI → Muse →
   GLM failover attempt recorded; doc's own remaining gate unmet.
5. **P13c Controller-dispatched Muse** — no validated Muse-profile run with
   persisted commit; tool round trip plus downstream evidence unproven.
6. **G5d2 security/ordering gate** — the recorded destructive reconcile
   (P21, 2026-09-22) preceded the recorded security audit (P28,
   2026-09-23); deployment §5 ordering unmet in the evidence.
7. **Residuals inside HISTORICAL cells (release-relevant acceptance gates):**
   P25 open-ended coding reliability, provider `/responses`, worker-image
   bootstrap independence; P27 0/1/3/5 scale matrix (only 2-task proven)
   and templates `<fixed-template>`/`<glm-template>`; P7 OpenAI-direct regression; P16 open-ended
   coding reliability; P11 five unreconciled UNKNOWN capacity claims
   (`<worker-a>`/`<worker-c>`/`<worker-i>`/`<worker-j>`/`<worker-k>`); P28 cumulative standard secret scan of
   pushed ranges (B14 history decision, owner).
8. **Slice gates (§3–§4, all OPEN behind D7/G-LIFECYCLE, owner):**
   production bootstrap/READY, authenticated history/restart, publication.
9. **P30 operations docs final pass** — `docs/operations.md` exists but the
   board gates its final pass on V3-ACC completion. Documentation only;
   ordered last.

Release rule (board §4): no release tag until the applicable acceptance
matrix passes; P29 + P18 + P15b + P13c + G5d2 + the §7.7 residuals must
move from HISTORICAL/OPEN to PROVEN with hosted CI green before any
release.
