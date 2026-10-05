# Current state (canonical)

Verified 2026-10-05. Git history was rewritten the same day (see B1), so every SHA recorded before that date, including those in older notes and PRs, no longer exists. This is the single
status/task/blocker/decision board. Older plans and migration notes are historical
evidence; when they disagree with this file, re-verify against Git and code, then fix
this file. Keep it short; put evidence in `docs/migration/`.

State vocabulary: READY, ACTIVE, REVIEW, BLOCKED, DONE, SUPERSEDED, ABANDONED.
"ACTIVE" is used only when a live agent/worktree is verifiable.

## 1. Repository reality

| Ref | HEAD | Reality |
| --- | --- | --- |
| `origin/codex-homelab-v3` | rewritten 2026-10-05 | **Canonical line.** Same commit as `main`. Contains all V3 code (`cmd/`, `internal/`, `ui/`) and every migration note. |
| `origin/main` (default branch) | rewritten 2026-10-05 | Fast-forwarded to v3 on the owner's instruction, then rewritten with it. Identical to v3. |
| `claude/wizardly-cray-leii5b` | v3 + governance commit | Orchestrator branch; carries only this file and two pointer edits. |

No open PRs or issues exist. There is no `.github/` directory, so there is no hosted CI.
The repository is **public**.

Fresh verification (cloud container, Go 1.24.7, `ssh-keygen` installed):
`go build ./...`, `go vet ./...` and `go test ./... -count=1` pass for all 27 packages.
Without `ssh-keygen`, `internal/sessionruntime` fails (environment, not code).
Not re-verified here: UI (`ui/`), Linux/PVE runs, any live infrastructure.

Not visible from the cloud session: local Windows worktrees (the progress notes name
`...\work\codex-homelab\.worktrees\codex-homelab-v3`), their dirty/untracked files, and
any running local agent. See B6.

## 2. Task board (P28 Linux multi-backend Codex Session control plane)

Source of detail: `docs/superpowers/plans/2026-09-30-p28-linux-multi-backend-codex-session-control-plane.md`
and `docs/migration/p28-*`. Owners are unverified unless stated.

| ID | Objective | State | Depends on | Next deliverable / acceptance |
| --- | --- | --- | --- | --- |
| P28-T1 | Baseline and Session spec | DONE | - | - |
| P28-T2 | Linux feasibility probes | READY (partial) | - | Close residual probe gaps listed in the plan ledger. |
| P28-T3 | Persist logical Session domain | DONE | - | - |
| P28-T4 | Persistent Session-LXC capacity and bootstrap | READY | - | Generation-bound per-runtime App Server lifetime plus authenticated no-store device-auth operator flow; production bootstrap configuration review. Last commit 2026-10-03, no live agent verified. |
| P28-T5 | Codex A in a Linux Session | BLOCKED | T4 | Independent per-runtime device auth, identity check against the LXC3006 baseline, one authenticated turn, history/restart continuity. |
| P28-T6 | Isolate Codex B | BLOCKED | T5, B5 | Needs owner authorization for any B credential use. |
| P28-T7 | Session API and authenticated Web UI | BLOCKED | T4, T5 | `/v1/sessions` stays closed until driver and identity gates pass. |
| P28-T8..T13 | Quota UI, handoff, Spark-to-GLM, drain, failback, cross-account | BLOCKED | T7 | Sequential per plan; T13 optional; automatic switching stays disabled. |
| P28-T14 | Production Controller rollout | BLOCKED | T4..T10 | Migration 13 is already deployed; bootstrap remains disabled/unconfigured. |
| V3-ACC | Original V3 acceptance matrices (0/1/3/5 scaling, outage/cancel/UNKNOWN, tokens) | READY | - | Evidence-only reconciliation report in `docs/migration/`; no rebuilding of completed services. |
| GOV-SEC | Publication hygiene for the public repo | DONE (residual risk in B1) | D1 | Tree and history cleaned, guard script in place. |
| GOV-CI | Hosted CI (Go vet/test with `ssh-keygen`, UI test/build, secret scan) | READY | - | Workflow green on a PR. `docs/migration/p29-release-ci-2026-09-23.md` records that none exists. |

No release tag is permitted until the applicable acceptance matrix passes.

## 3. Blockers

| ID | Class | Affects | Evidence | Resolution | Owner |
| --- | --- | --- | --- | --- | --- |
| B1 | security | publication, GOV-SEC | The repo was public and exposed the owner's private LAN subnet, a PVE node name embedding a personal name and city, a Windows user name, a private tunnel hostname, a campus-mirror location hint, the provider domain, and a personal email in every commit's author metadata. **Resolved on the owner's instruction (2026-10-05):** all history was rewritten (values replaced by placeholders, author emails mapped to the GitHub noreply address) and force-pushed to `main`, `codex-homelab-v3` and the orchestrator branch. Verified over every commit: zero residual values, zero personal emails, zero non-test private IPs. **Residual risk:** the old commits stay reachable by SHA and through the closed PR refs on GitHub until GitHub purges them, and anyone who cloned earlier still has them. The repository was made private on 2026-10-05. Asking GitHub Support to purge cached objects was deferred by the owner. | Owner: optionally request GitHub Support removal of the old objects. | Repository owner |
| B2 | stale documentation | all agents | Reconciled plan says "no push occurred", "144 commits ahead / 286 files", baseline `1888bf1`; actual: pushed, 252 commits / 392 files at the time (pre-rewrite SHA no longer exists). | Superseded by section 1; pointer added to the plan. | Orchestrator (done) |
| B3 | architecture decision | default branch, README | `main` was a V2 ancestor of v3 and the public default branch. | **Resolved 2026-10-05:** fast-forwarded to v3 (D2). | Orchestrator (done) |
| B4 | missing validation | release | No `.github/`; checks run by hand on PVE. | GOV-CI. | Codex agent (WP3) |
| B5 | external dependency | P28-T6 | Codex B credential use needs owner authorization. | Owner approval before any use. | Repository owner |
| B6 | agent ownership / visibility | worktree audit | The cloud session cannot see local worktrees; progress notes mention preserved tracked UI modifications and untracked artifacts on the Windows host. **Owner is working on it (2026-10-05).** | Local agent runs `git worktree list --porcelain` plus `git status --short` per worktree, commits or records anything unique, and reports. | Repository owner / local agent |
| B7 | agent ownership conflict | governance | `AGENTS.md` existed only on the owner's machine. **Resolved 2026-10-05:** the owner asked for a new one to be written; `AGENTS.md` now exists, distilled from `SECURITY.md`, this board and the reconciled plan. The owner's own instructions still take precedence. | Owner reviews and edits as needed. | Orchestrator (done) |
| B8 | deployment gate | worker image, Controller redeploy | The provider domain is no longer in source. `agentd` decides Muse Spark manual continuation from `CODEX_CCH_HOSTS` (comma-separated real hostnames), and the Controller now requires `CODEX_CCH_ROUTE_BASE_URL` instead of a built-in default. Running binaries are unaffected; a rebuilt worker image or Controller will lose manual continuation or fail to start route configuration until these are set. | Set both variables in the worker Job environment and the Controller env files before deploying any build from this history. | Local Claude/Codex agent |

False/obsolete blockers: V2 bootstrap defects on `main` (for example `Write-Utf8` is
referenced in stage 75 but never defined; stage 80 SSHes without the Proxmox jump host)
are SUPERSEDED. V2 is frozen and cannot run (`deploy/bootstrap/Freeze-V2.ps1`); do not
spend effort fixing it.

## 4. Decisions

| ID | Decision | Rationale | Rejected | State |
| --- | --- | --- | --- | --- |
| D0 | `codex-homelab-v3` is the canonical development line. | 252 commits and all evidence live there; `main` is its ancestor. | Treating `main` as current. | In force |
| D1 | Publication hygiene: tree sanitized by PR, then history rewrite on the owner's confirmation. The rewrite is verified locally; pushing it is pending the owner's permission for the force-push. | Complete removal needs a rewrite. | Leaving history as is. | Verified, **push pending** |
| D2 | `main` is fast-forwarded to v3. | Owner instruction 2026-10-05; `main` was a strict ancestor, so no history was lost. Re-fast-forward after the sanitization PR lands on v3. | Keeping a stale default branch. | Done; follow-up pending PR merge |
| D3 | This file replaces ad hoc status documents; do not add `STATUS`/`PLAN`/`TASKS` siblings. | One source of truth. | Parallel management docs. | In force |
| D4 | Destructive operations (guest deletion, template conversion, history rewrite, credential use) need immediate exact owner confirmation. Carried over from the reconciled plan. | Preserves the existing safety constraint. | Blanket pre-authorization. | In force |
| D5 | Earlier user decisions stay: GLM replaces MiMo; Spark `xhigh`; VMID ranges 3000-3899 / 3900-3902 / 3990 / 4000-4999; no VM101/LXC210 destroy; automatic and cross-account switching disabled; Windows is client only. | See reconciled plan. | Restoring MiMo, reusing the V2 allowlist. | In force |
| D6 | Agents do not implement infra-touching slices (P28-T4/T5) blind from the cloud; those need the local worktree and PVE access. | Avoids duplicate work and unreviewed live mutation. | Cloud agents patching `internal/sessionruntime`. | In force |

## 5. Ownership and agent board

Shared state board; agents update only their own row at meaningful checkpoints
(not a diary).

| Agent | Work package | Worktree / branch | State | Last commit | Next action |
| --- | --- | --- | --- | --- | --- |
| Orchestrator (cloud session) | Governance, integration, WP routing | `claude/wizardly-cray-leii5b` (cloud clone) | ACTIVE | this commit | Publish PR; route WPs below. |
| Claude Code (local) | WP1 | unassigned; create `.worktrees/p28-t4` from `codex-homelab-v3` | READY | - | Pick up WP1. |
| Muse Spark | WP2, WP5 | unassigned; docs-only branch | READY | - | Pick up WP2/WP5. |
| Second Codex | WP3 | unassigned; `.github/**` only | READY | - | Pick up WP3. |
| Antigravity | WP4 | read-only review | READY | - | Review at WP1/WP2 boundaries. |

Agent reachability: none of the agents above could be contacted from the cloud session
that wrote this (no desktop control, no peer sessions). Rows are READY, not ACTIVE.

### Work packages (non-overlapping write surfaces)

| WP | Owner | Objective | Owns (write) | Acceptance |
| --- | --- | --- | --- | --- |
| WP1 | Claude Code | P28-T4 next slice: generation-bound per-runtime App Server lifetime and authenticated no-store device-auth operator flow. | `internal/sessionruntime/**`, `internal/codexsession/**`, Session wiring in `cmd/controller/**` | TDD regressions; `go vet` and `go test ./...` green; Linux/PVE run of touched packages; one-time code never logged or persisted; `/v1/sessions` still closed; WP4 review before merge. |
| WP2 | Muse Spark | Publication-hygiene audit: list every internal IP, node name, private domain and personal identifier in tree and history; propose a placeholder scheme and a tip-sanitizing patch. No history rewrite. | `docs/**` on its own branch | Reproducible scan command with zero tip hits after patch; history findings listed for the owner (D1). |
| WP3 | Second Codex | Hosted CI: Go build/vet/test (install `openssh-client`), UI test/build, secret scan. | `.github/**` only | Workflow green on a PR; no change to source or docs. |
| WP4 | Antigravity | Adversarial review of WP1 (identity, token handling, restart/UNKNOWN semantics) and of WP2's sanitization scheme. | none | Written findings; blockers fixed before merge. |
| WP5 | Muse Spark | V3-ACC evidence reconciliation: map each original acceptance cell to recorded evidence, mark PROVEN / HISTORICAL / OPEN. | `docs/migration/v3-acceptance-<date>.md` | No claim without a commit/test/doc reference. |

### Operating rules for all agents

Continue autonomously through every non-destructive step needed to meet the acceptance
criteria. Stop only for: an architectural decision, credentials or secrets, a
destructive or irreversible action (D4), production impact outside authorization, a
write surface owned by another row, or a genuine block. Review happens at integration
boundaries, not per commit. Never run `git clean`, `reset --hard` or force-push in a
worktree you do not own. When done: run the checks, commit, record the hash in your
row, leave the worktree clean.

## 6. Critical path

1. Owner resolves D1/D2 (decisions, no engineering needed) and B6 (local worktree audit).
2. WP1 closes P28-T4, then WP4 review. Parallel: WP2, WP3, WP5.
3. P28-T5 (Codex A authenticated turn and identity), then T7 (Session API/UI), then T9
   (manual handoff), then T14 rollout.
4. Release tag only after V3-ACC and hosted CI are green.
