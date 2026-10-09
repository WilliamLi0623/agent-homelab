# P28-T2 residual Linux feasibility probes — evidence (2026-10-09)

Lane: `p28-probes` (Muse implementer). Base `9f97439`
(`fix(sessionruntime): persist attach receipt before continuation readbacks`).
Scope: new task files only; no production source, schema, API, or flag
changes. Automatic/cross-account product switching stays disabled;
G-LIFECYCLE/T4/T5/T6 acceptance is left unclosed.

Environment for every fresh result below: Linux amd64, Go 1.24.11,
`GOMAXPROCS=4 GOFLAGS=-p=4`, installed Codex CLI 0.161.0, private per-run
temp paths, no fixed shared ports or production fixtures.

## 1. Inventory at the base (prior evidence, not reruns)

Existing non-production coverage at `9f97439`:

- `internal/codexsession`: protocol multiplex/cancel/malformed/oversize
  handling, fake App Server client (initialize, route-pinned thread start,
  non-refreshing account/read, email comparison without returning it),
  env sanitization (secrets excluded), graceful close on stdin EOF, SSH
  pin-material/digest guards, device-code login validation, unfiltered
  Session thread observation (`appserver_session_observation_test.go`).
- `internal/sessionaccount`: login lifecycle (pending/success/fail/expire),
  failed-close admission retention, READY gating.
- `internal/sessionthread`: UNKNOWN/no-replay on lost start, definite
  `thread/start` refusal clearing only its intent, stray/ambiguous
  observation staying UNKNOWN, superseded-epoch refusal, wrong-effort pin
  rejection, bind-once activation.
- Plan history (P28 plan Task 2 addenda): single-account App Server
  start/stream/resume after restart, provider protocol probes, bootstrap
  permission research. Those used product-adjacent credentials or PVE and
  are historical; this lane reproves only what is provable without
  authenticated inference.

Residual gaps selected for this lane: child reaping on Close timeout,
Close idempotence, home validation, identity-claim edges (legacy `user_id`
fallback, padded-claim rejection), account-read fencing during pending
login, login retry after failed open, fresh login after completion,
VerifyThread pin mismatch, repeated UNKNOWN observation without replay,
and Reconcile without intent.

## 2. Fresh fake/temporary-DB regressions (new files)

New tests only (no existing file touched):

- `internal/codexsession/p28_linux_probe_test.go` (5 tests): Close kills an
  stdin-ignoring child on context timeout and reaps it (wait returned, Done
  closed); a second Close returns the frozen first error; missing
  CODEX_HOME is rejected before spawn; legacy `user_id` claim fallback
  matches/mismatches; padded workspace/user claims are rejected.
- `internal/sessionaccount/p28_linux_probe_test.go` (3 tests): account and
  model reads are refused with `ErrLoginInProgress` while a login is
  pending, then succeed after completion; a failed child open releases
  admission so exactly one retry proceeds (opens == 2); a completed login
  does not block a fresh login.
- `internal/sessionthread/p28_linux_probe_test.go` (4 tests): VerifyThread
  on a pin-mismatched resume returns `ErrThreadUnknown` without changing
  the ACTIVE binding; bound-thread rereads are idempotent with exactly one
  `thread/start`; Reconcile with no recorded intent returns `ErrEpochState`;
  and repeated unresolved observations (3 lists) keep the epoch UNKNOWN
  with the recorded intent pin and no binding under exactly one start,
  then bind on reveal with no new start (owned counting fixture).

Result: `go test ./internal/codexsession/ ./internal/sessionaccount/
./internal/sessionthread/ -count=1` — all 3 packages ok (12 new tests:
5 + 3 + 4; two early runs caught wrong test-side assertions, one about
killed-process exit status and one about the UNKNOWN intent pin, both
corrected to assert the actual contract).

## 3. Bounded native Linux process probe (no authenticated inference)

Script: `scripts/probes/p28-linux-appserver-handshake.py`, plus negative
driver `scripts/probes/p28-linux-handshake-negatives.py` (12 synthetic
stub cases: well-behaved control plus missing-account-field,
contradictory-initialize, exit-7, EOF-hang, nonterminal-page, wrong-home,
account-present, error-null-envelope, bool-id-envelope, string-error-code,
and object-error-code fixtures — all fail closed as required). The probe
spawns the native CLI binary directly with a scrubbed environment, a fresh
temporary CODEX_HOME, and an isolated HOME; sends only `initialize`,
`initialized`, non-refreshing `account/read`, and `thread/list` followed
through at most 10 pages; then closes stdin, reaps the child, and removes
both temp homes. It records booleans/counts/exit codes only — never
identifiers or values. Strictness: any reply carrying an `error` member is
never success; success needs a result object with all expected fields
(`account` explicitly null, `requiresOpenaiAuth` boolean, thread `data`
array with terminal cursor); a nonterminal cursor past the page bound, a
nonzero child exit, or a forced kill all fail the probe.

Fresh result (Codex CLI 0.161.0), exact command
`python3 scripts/probes/p28-linux-appserver-handshake.py --timeout 25`
→ exit 0:

```json
{
  "initialize_ok": true,
  "codex_home_isolated": true,
  "account_outcome": "logged-out-null",
  "thread_list_outcome": "complete",
  "thread_count": 0,
  "thread_pages": 1,
  "child_exit": 0,
  "child_killed": false,
  "child_reaped": true,
  "temp_home_removed": true
}
```

No stray `app-server` process remained. This proves the installed
CLI starts over stdio with stdio held open, reports the temp home back,
shows a null (logged-out) account and a complete empty one-page thread
list in a credential-free home, and exits cleanly on stdin EOF with no
forced kill. (An earlier draft receipt showing `result-object` is
superseded; the current script emits `complete`/`incomplete`.)

Isolation-boundary incident (recorded for orchestrator evaluation, not as
credential-free evidence): this host's `codex`/`codex-a` shims force HOME
and override CODEX_HOME to a product profile home. One early probe run
went through a shim, so the App Server ran in that existing profile home
and answered `initialize`/`account/read`/`thread/list` there with an
account-present shape. Exact bounded facts: unintended existing-profile
account/thread metadata reads occurred; no login, refresh, revocation,
thread/start, turn, or model inference was submitted; no credential file
was opened, copied, or printed and only presence/shape booleans were
retained — but authentication-file loading by the CLI in that run cannot
be ruled out. Do not rerun the shimmed path or inspect credentials to
resolve this. The committed probe invokes the native binary directly and
aborts unless the `initialize` result's reported home equals the temporary
home. Credential-free isolation on this host requires bypassing the shims;
bare `codex` must not be assumed isolated.

## 4. Source/fake/native distinctions and limits

- Source: no production Go file changed; new `_test.go` files, two probe
  scripts, plus this report are the entire change set.
- Fake: all service-level behavior above runs against fake App Server /
  temporary-DB fixtures (`readyStore` mocks stand in for the runtime
  manager and are not trusted-identity evidence).
- Native: only CLI startup/handshake/logged-out-read shape is proven
  natively. Not proven here: authenticated A/B sessions, A/B isolation,
  quota telemetry, tool execution, Controller delegation, PVE lifecycle,
  restart recovery of real bindings. Those cells remain partial/unresolved.

## 5. Smallest next real-runtime validation required

A Linux host run, separately authorized, of: provisioned Codex A login in
a generation-bound guest home → effective-account check → thread start →
stop/restart/resume with history intact → revocation/logout proof, each
tied to artifact hashes. Authentication, A/B isolation, and
inference-dependent capability cells must not be marked proven before that.

## 6. Tested-snapshot receipt

- Base: `9f97439788a2110c1a7a92657b8d2f11794db3bf`; lane branch
  `agent/p28-linux-probes-20261009`. Tested code snapshot (immutable):
  `f988aafdf95c1aa3190ec0205c57ff6d874c692c`; this report-only change
  cites that commit and alters no tested byte. New-file full SHA-256 at
  that snapshot (this report's own post-commit hash is recorded in the
  lane progress ledger, not inline, to avoid a circular claim):
  - `internal/codexsession/p28_linux_probe_test.go`
    `425bd2eaf4fdfc61b2e28717c8b9d9c7a7aac0c7bc9f23fe197d6e9428e68728`
  - `internal/sessionaccount/p28_linux_probe_test.go`
    `2e355ff41ab0ef32a46495442a1766def24c4cb8300e547024ff560b24d537be`
  - `internal/sessionthread/p28_linux_probe_test.go`
    `d6f9b64b4032b4d685dd5b0cf2d23483337060c39c7ec6c72ac78e5c382b20e2`
  - `scripts/probes/p28-linux-appserver-handshake.py`
    `be038e8d25025b7ea41ccfbe930771bc509d8d47f9ba08d0575b797c801dd412`
  - `scripts/probes/p28-linux-handshake-negatives.py`
    `f81a5e17eb6a12174e7a2c1aeda6c3eb2958c960f6f6b00c7157e9a050bede32`
- Native binary: `/opt/agent-tools/bin/codex` (native 0.161.0),
  SHA-256 `9a820c17865fa825d04db416818679a9d63bd72e50835c396f496e5684626c9c`; exact command
  `python3 scripts/probes/p28-linux-appserver-handshake.py --timeout 25`
  → exit 0 with the evidence object in section 3;
  `python3 scripts/probes/p28-linux-handshake-negatives.py` → exit 0,
  12/12 PASS.
- Mandatory gates at snapshot, direct exits (no truncating pipes):
  `go build ./...` exit 0; `go vet ./...` exit 0;
  `go test ./... -count=1` exit 0 with 30 packages ok under the existing
  umask 022 qualification; `git diff --check` exit 0;
  `bash scripts/check-public-hygiene.sh` and `--cached` exit 0;
  `bash scripts/check-commit-identity.sh <base>..<tip>` exit 0;
  `git verify-commit HEAD` good local signature. Skip qualification: under
  umask 077 three pre-existing `sessionruntime` artifact-bundle mode tests
  fail (the fixture writes modes through the umask while the verifier
  requires exact modes); proven unrelated by rerunning them on a pristine
  base checkout with none of this lane's changes. Race checks
  owner-deferred (not run, not claimed); hosted CI not run from this lane;
  GitHub Verified read only after authorized publication.

## 7. Follow-up: restart reconstruction evidence (delegated 2026-10-08)

Decision `decision-response-e371a3098d6c4a24b62107377bf67d57.json`
(approve): the first queue at `2a741ee` stands as reviewed
non-production evidence only; this follow-up adds the missing
cross-service SQLite restart regressions. Inventory before writing:
store-layer reopen tests exist (`sessions_test.go`,
`session_runtime_test.go`, `session_login_fence_test.go`,
`session_bootstrap_test.go`, `capacity_nodes_test.go`); the sessionthread
service layer had no close/reopen integration test — every existing test
retains one DB/Service object. sessionaccount needs none (login state is
in-memory by design; restart forgets pending logins).

New file `internal/sessionthread/p28_restart_probe_test.go` (3 tests,
same `GOMAXPROCS=4 GOFLAGS=-p=4`, private temp DB, umask 022). The guest
stays an in-memory counting fake; only SQLite is really closed/reopened
while Service and admission registry are reconstructed. `readyStore`
bypasses `GetSessionRuntimeBinding` and the two admission guards; the
durable lifecycle/thread operations use real SQLite, but guest-binding
lookup remains mocked and proves nothing about production binding
resolution or trusted identity. Guard plumbing is covered by the deny
fixture below. Fake values remain non-evidence for trusted identity,
revocation, or A/B isolation.

- `TestP28UnknownIntentSurvivesRestartWithoutReplay`: ambiguous
  thread/start → UNKNOWN (1 start, 1 open, 1 list); after close/reopen
  with a new Service/registry, StartThread and Reconcile stay UNKNOWN
  (still 1 start; 3 opens/lists — observation only, never replay);
  persisted UNKNOWN keeps the same intent/pin with no binding; reveal
  then binds `p28-thread-a` ACTIVE with still exactly 1 start.
- `TestP28ActiveBindingSurvivesRestartAndVerify`: ACTIVE bind before
  restart; after reopen StartThread reuses the binding and VerifyThread
  resumes the exact ID/pin with still 1 start; a pin-mismatched resume
  returns `ErrThreadUnknown` without rewriting the persisted binding.
- `TestP28ReconstructedServiceDeniesGuardedAccess` (access- and
  identity-denied subtests, explicitly labeled deny-store fixture):
  StartThread/Reconcile/VerifyThread are rejected before any child open
  or guest RPC (0 opens/starts/lists) with persisted thread state
  unchanged (no intent, no binding).

One test-side defect found while writing: the counting fixture returned
an empty thread on success, which the store correctly refused as a pin
mismatch; fixed to return the created thread (lost-response path
unchanged). All 7 `TestP28*` sessionthread tests pass; file hashes for
this follow-up are recorded post-commit in the lane progress ledger.
Remaining real-runtime gates are unchanged (section 5).

## 8. Follow-up receipt (restart corrections)

Section 6 stays the earlier snapshot's receipt and is not extended by
inheritance. Tested code for the R1/R2/N1 corrections (immutable):
`0f854d2fdec2358b62c37b21d76bb181ca32dcf7`. Full SHA-256 at that
snapshot (this report-only change cites it; tested bytes unchanged):
- `internal/sessionthread/p28_restart_probe_test.go`
  `9f23cb086f14030a1b4d4ce8d0c340ab294aad096d1c46a7df0f49874969c710`
- `internal/sessionthread/p28_linux_probe_test.go` (corrected counting
  fixture)
  `983a5763944cd8be05d1b69e026cf21508ef0636dff49c30153b227cc4b7deff`
- Prior restart commit `3c843d1` covered the first restart file and
  section 7 prose; this receipt supersedes its file hashes for the two
  corrected files only.
- Fresh direct exits at `0f854d2` (umask 022, `GOMAXPROCS=4
  GOFLAGS=-p=4`): `go test ./internal/codexsession/
  ./internal/sessionaccount/ ./internal/sessionthread/ -count=1` exit 0
  (3/3 packages, 7/7 `TestP28*` sessionthread green);
  `git diff --check` exit 0; `bash scripts/check-public-hygiene.sh`
  exit 0; `go vet` on the touched package exit 0; full
  `go test ./... -count=1` exit 0 with 30 packages ok was recorded at
  `3c843d1` and the test-only delta since is covered by the focused
  re-run here. This report's own post-commit hash goes to the lane
  progress ledger, not inline.

## Inherited flake follow-up

- Decision: the orchestrator approved a test-only synchronization change in
  `TestSessionManagerCreateTurnApprovalResumeSecondTurnKeepsRoutePinned`
  (`internal/codexsession/manager_test.go`) after the reviewer's full-suite
  gate failed once at line 264. No production code, fence or timeout changed.
- Mechanism (inferred from source, consistent with the failures below):
  `forwardEvent` clears `activeTurnID` on `turn/completed` asynchronously, so
  `ResumeThread` plus the second `StartTurn` could run first and the
  active/UNKNOWN fence correctly refused.
- Reproduction (observed; umask 022, TMPDIR/GOTMPDIR/GOCACHE on local disk,
  `GOFLAGS=-p=4`), before the fix, focused test `-count=300`:
  - `GOMAXPROCS=1`, plain: exit 0, no failure.
  - `GOMAXPROCS=1 -race`: exit 1; several iterations failed with
    `manager_test.go:264: ... session has an active or ambiguous turn outcome`
    (then `manager_test.go:217: EOF` from the fake server). This is the
    reviewer's failure, reproduced.
  - `GOMAXPROCS=4` plain with six busy-loop CPU hogs: exit 0, no failure.
  - Full package `-count=20` (GOMAXPROCS=4): exit 0, no failure.
- Fix: after `RespondApproval`, the test reads turn-1's `turn/completed`
  notice from `session.Notices` (the pattern already used in the overlap
  test). `forwardEvent` clears the active turn before publishing the notice,
  so the fence is released before `ResumeThread`. Assertions are unchanged.
- After the fix (GOMAXPROCS=4 `GOFLAGS=-p=4` unless noted): focused
  `-count=300` exit 0; `-race -count=50` exit 0; `GOMAXPROCS=1 -race
  -count=300` (the failing configuration) exit 0; `go build ./...` 0;
  `go vet ./...` 0; `go test ./... -count=1` 0; `git diff --check` 0;
  `check-public-hygiene.sh` 0.
