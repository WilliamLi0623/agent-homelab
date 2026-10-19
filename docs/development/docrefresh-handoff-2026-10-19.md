# DOCREFRESH handoff — 2026-10-19

TASK: DOCREFRESH / ROLE: sole implementation writer
BRANCH: `agent/docrefresh-20261019`
BASE: `72507766b1c5c32f55bc5a844d9473e3f0b5017f`
COMMIT: `57672d243b062d9e4e7ad2a2645b499d8f383072`

SUMMARY: refreshed the public source overview, D38 boundaries, contributor checks,
CI status and evaluation guidance; added frozen-status banners without changing
legacy bodies. This receipt is a separate documentation commit following the
immutable content commit above. Delivery hashes are reported to the orchestrator;
the orchestrator owns the board update. No push, merge, deployment or live probe.

## Claim and evidence table

Evidence paths below refer to the exact base tree unless explicitly identified as
supplied task status. `ok` means consistent with source or correctly attributed
status, not live acceptance. Historical bodies are preserved as evidence, not
recertified as current behavior.

| File | Old claim or omission | Verdict | Evidence and disposition |
| --- | --- | --- | --- |
| [README](../../README.md) | D38 components exist, with starts and settlement fenced. | ok | `cmd/homelab-ops-mcp`, `internal/opsmcp/ssh.go`, `cmd/homelab-run-agent`, `cmd/homelab-eval-score`, `internal/evalscore`; retain source/deployment distinction and make native tail incompatibility explicit. |
| [README](../../README.md) | No source merge gate, contributor entry or inventory for preflight/recovery/bridge/CI. | stale | `AGENTS.md`, `CONTRIBUTING.md`, `go.mod`, command/package directories, `tools/provisioning/preflight.py`, `tests/contracts`, `.github/workflows/ci.yml`; add concise source map and exact merge gate. |
| [README](../../README.md), [CI guide](../ci-runner-hardening.md) | Runner source status alone omits owner hardening; board says dry-run only. | unverifiable | Board's newest checkpoint supplies sudo/egress/witness/fault-injection reports. DOCREFRESH-TASK.md supplies October 19 live enablement and step 8 NOT executed. Attribute both; explicitly disclose that the task supersedes the older board statement. No new operational verification. |
| [Architecture](../architecture.md) | D38 overview only describes a design target, with no current implementation/fence map. | stale | `internal/opsmcp/ssh.go`, ops command README, preflight, scorer and recovery contract; add current source boundaries and preserve the complete legacy snapshot body. |
| [CI guide](../ci-runner-hardening.md) | Sudo removal is still a future action; all live results are absent. | stale | Board's latest owner-performed hardening section; replace the future-only instruction with attributed reports and retain independent verification as open. |
| [CI guide](../ci-runner-hardening.md) | Trusted actor/rerun gate, hosted aggregate, eight workers, bounded race/umask/profile/Python checks. | ok | `.github/workflows/ci.yml`, `scripts/check-ci-runner-policy.py`, `tests/ci`, `tests/requirements.txt`; actual source selectors/pins/commands retained. Store/Session race scope remains deferred; profile checks remain structure only. |
| [CI guide](../ci-runner-hardening.md) | Required-check settings and runner isolation have no end-to-end acceptance. | ok | Board's A01/C-01 open item; `deploy/runner/homelab-runner-reset.service` defaults to dry-run. Preserve absent/skipped/failed/cancelled enforcement and reset acceptance gaps, A4 and the unexplained dirty reading. |
| [Bootstrap](bootstrap.md) | No Python contract reproduction or protected-temp ancestry guidance. | stale | Workflow Python jobs, `tests/requirements.txt`, `tests/profiles/validate_templates.py`, `internal/codexsession/ssh_process.go`, `internal/sessionruntime/ssh_material.go`; add exact checks and temp-path requirement. |
| [Reviewer profiles](codex-reviewer-profiles.md) | October 8 Muse-primary policy is labelled current. | stale | Board's October 19 coordination section reports recovered quotas and separate Astra implementation/Sol review. Add only a short historical banner; preserve the complete old policy body and deployment-local caveats. No launcher invocation or configuration verification. |
| [Eval README](../evals/noncontroller-scheduler/README.md) | Dataset-only task; proposed percentages/lenient prose are presented as scoring instructions. | stale | `cmd/homelab-eval-score/main.go`, `internal/evalscore`, `SCORING.md`; distinguish implemented strict whole-case scoring from the original proposal and use the actual result schema. Dataset counts verified: routing 66, decomposition 15, anomaly 15, injection 21. No model evaluation performed. |
| [Hermes integration](../integrations/hermes.md) | D38 introduction lacks current template/start-fence and installed-resolver gates. | stale | `deploy/hermes/README.md`, profile templates, ops README, preflight contract and board; link current contracts and preserve the entire superseded Controller section. |
| [Deployment](../deployment.md) | V3 provisioning stages read as the current setup. | stale | Board D38, default startup refusals in `cmd/controller/main.go` and `cmd/agentd/main.go`, frozen disposition and `deploy/bootstrap/Assert-LegacyRetired.ps1`; banner only. |
| [Operations](../operations.md) | Controller REST/MCP/UI is the authoritative current task interface. | stale | Board D38 and ops source; banner only, pointing to current architecture/ops contract. |
| [Recovery](../recovery.md) | Controller recovery appears current. | stale | `docs/runbooks/noncontroller-recovery.md` keeps activation blocked and RC-1..RC-7 open; banner only. |
| [Security](../security.md) | Controller/Session protection snapshot appears current. | stale | `SECURITY.md`, `AGENTS.md`, board D38 and CI guide; banner only, without recertifying legacy controls. |
| [Threat model](../threat-model.md) | K3s/Controller controls appear current. | stale | Board D38 and current architecture; banner only. |
| [ChatGPT integration](../integrations/chatgpt-mcp-app.md) | Tunnel/gateway setup appears usable for new deployments. | stale | Board D38 and frozen lane dispositions; banner only. No claim of live tunnel retirement. |
| [Task UI integration](../integrations/self-hosted-ui.md) | Controller BFF setup appears current. | stale | Board's frozen Controller UI/CI lane; banner only. |
| [Session operator](../runbooks/session-runtime-operator.md) | Controller Session procedure appears current. | stale | Board's frozen Session lane and protected 4000–4999 range; banner only. |
| [Session UI](../runbooks/codex-session-ui.md) | Historical host-specific readiness appears current. | unverifiable | Board's frozen Session line; old host probe not repeated. Banner only; retain all historical readiness text. |
| [Prerequisites](../provisioning/prerequisites.md), [recovery contract](../runbooks/noncontroller-recovery.md), [scorer contract](../evals/noncontroller-scheduler/SCORING.md) | Offline consistency, activation blocks and strict scorer limits. | ok | Corresponding preflight/scorer source and contract tests; already current, left unchanged. |
| [Signing](git-signing.md), [release checklist](../release-checklist.md) | Local signing differs from GitHub Verified; exact-SHA review, history/artifact/installation and owner gates remain required. | ok | `AGENTS.md`, `CONTRIBUTING.md` and latest board open gates; left unchanged. |

FILES_CHANGED: the 16 content files named above, plus this delivery receipt.
No changes to the board, runner-reset runbook, code, scripts, workflows, configs,
tests or dated evidence bodies. Ten frozen documents and the architecture/Hermes
legacy sections were compared to the base and are byte-for-byte unchanged after
removing only the new banners.

## Validation

ENVIRONMENT: Linux/amd64, Go 1.24.11, Python 3.12.3, Bash 5.2.21, Git 2.43.0,
OpenSSH keygen available. Direct Python checks use a disposable venv with the repository
pin `PyYAML==6.0.3`; no dependency file changed. Caches, logs and throwaway checker
are outside the tracked tree. Shell regression tests run in this real Git worktree
and create their own synthetic repositories. Source code is identical to the base.

TESTS_RUN / TEST_RESULTS:

| Command from the repository root | Final exit | Result |
| --- | --- | --- |
| `go build ./...` | 0 | PASS |
| `go vet ./...` | 0 | PASS |
| `go test ./... -count=1` | 0 | PASS with protected temporary ancestry; first attempt described below. `GOFLAGS=-mod=readonly`; `TMPDIR`, `GOTMPDIR`, `GOCACHE` point outside tracked source. |
| `bash scripts/check-public-hygiene.sh` | 0 | PASS before each delivery commit. |
| `bash scripts/check-public-hygiene.sh --cached` | 0 | PASS on each exact staged snapshot. |
| `git diff --check` and `git diff --cached --check` | 0 | PASS |
| `bash scripts/test-check-scripts.sh` | 0 | PASS in the real Git worktree, including policy regressions and broader mutation sweep. |
| `<test-venv>/bin/python -m unittest discover -s tests/ci` | 0 | 173 tests, OK; first attempt described below. |
| `<test-venv>/bin/python -m unittest discover -s tests/profiles` | 0 | 7 tests, OK. |
| `<test-venv>/bin/python -m unittest discover -s tests/provisioning` | 0 | 25 tests, OK. |
| `<test-venv>/bin/python -m unittest discover -s tests/contracts` | 0 | 25 tests, OK. |
| `<test-venv>/bin/python tests/profiles/validate_templates.py` | 0 | Six templates and two synthetic artifact sets, structure only. |
| `python3 <validation-root>/check-relative-links.py` | 0 | All changed documents, including preserved bodies: 154 relative targets and Markdown heading anchors resolve. Throwaway checker remains outside the repository. |
| Frozen-body comparisons against the exact base | 0 | Ten full document bodies plus both retained legacy sections unchanged. |
| `git verify-commit HEAD` after each commit | 0 | Local GPG signatures verified; no GitHub Verified claim. |

The 16 content files were hashed before signing, and the signed content tree
matched frozen tree `ad5bfc0174358d682483b7452b01fd4987fd40e1`. Final receipt checks
cover its staged bytes; the receipt changes no executable/test input. Test logs and
the link checker are retained in the task's external validation directory; no test
artifacts are committed.

The first `go test ./... -count=1` attempt exited 1: the chosen temporary path had
group-writable ancestors, and frozen Controller/SSH material fixtures refused it.
The repeated command uses a private temp directory with protected ancestry; the
original failure is retained rather than claimed as a product defect or hidden.

The first CI contract run also exited 1 (173 tests, one error): a fixture
AF_UNIX socket path exceeded the platform limit under the long initial temp root.
It was repeated under the short protected temp root. Both setup errors and their
rerun results are retained; no code, system permissions or tests were changed.

No UI files changed; UI install/test/build were not run. No PowerShell behavioral
acceptance, live credentials, model evaluation, guest access, or deployment checks.
`CODEX_AGENTD_REAL`, `P18_KNOWN_DEFECTS`, `CODEX_P28_ARTIFACT_ROOT` and
`P28_CODEX0160_ARTIFACT_ROOT` were unset. The ordinary Go test command does not
inventory skipped test names; frozen known-defect skips and opt-in live gates
remain open. A source-suite pass is not those tests' acceptance.

KNOWN_ISSUES: A01/C-01, branch-protection enforcement, runner isolation, live reset
step 8, run-start/settlement/artifact-custody, installed Hermes, RC-1..RC-7,
publication ancestry and release readiness remain open. The task/board live-mode
status discrepancy needs the orchestrator's board reconciliation, not an edit by
this writer. No readiness or independent non-author approval is claimed.

REVIEW_REQUEST: independent non-author review of the exact content commit above
and this receipt's delivery commit; orchestrator to verify hashes and update its
board. Commits are locally signed and verified; GitHub Verified is untested because
nothing was pushed. Stop after reporting delivery hashes.
