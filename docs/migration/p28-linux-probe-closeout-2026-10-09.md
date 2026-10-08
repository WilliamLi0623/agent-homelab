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
- `internal/sessionthread/p28_linux_probe_test.go` (3 tests): VerifyThread
  on a pin-mismatched resume returns `ErrThreadUnknown` without changing
  the ACTIVE binding; StartThread after a lost response plus two further
  observations bind once with exactly one `thread/start`; Reconcile with
  no recorded intent returns `ErrEpochState` without touching the epoch.

Result: `go test ./internal/codexsession/ ./internal/sessionaccount/
./internal/sessionthread/ -count=1` — all 3 packages ok (11 of 12 new
tests passed first; the 12th caught a wrong test-side assertion about
killed-process exit status, corrected to assert wait-returned/Done-closed).

## 3. Bounded native Linux process probe (no authenticated inference)

Script: `scripts/probes/p28-linux-appserver-handshake.py`. It spawns the
native CLI binary directly with a scrubbed environment, a fresh temporary
CODEX_HOME, and an isolated HOME; sends only `initialize`, `initialized`,
non-refreshing `account/read`, and `thread/list`; then closes stdin, reaps
the child, and removes both temp homes. It records booleans/counts/exit
codes only — never identifiers or values.

Fresh result (Codex CLI 0.161.0):

```json
{
  "initialize_ok": true,
  "codex_home_isolated": true,
  "account_outcome": "logged-out-null",
  "thread_list_outcome": "result-object",
  "thread_count": 0,
  "child_exit": 0,
  "child_reaped": true,
  "temp_home_removed": true
}
```

Exit 0, no stray `app-server` process remained. This proves the installed
CLI starts over stdio with stdio held open, reports the temp home back,
shows a null (logged-out) account and an empty thread list in a
credential-free home, and exits cleanly on stdin EOF.

Isolation finding (fail-closed guard, now in the script): this host's
`codex`/`codex-a` shims force HOME and override CODEX_HOME to a product
profile home — a first run through the shim reached a product home (only
read-only `initialize`/`account/read`/`thread/list` were sent; no login,
thread, turn, or credential access occurred, and only presence-shapes were
observed). The committed script therefore invokes the native binary
directly and aborts unless the `initialize` result's reported home equals
the temporary home. Credential-free isolation on this host requires
bypassing the shims; bare `codex` must not be assumed isolated.

## 4. Source/fake/native distinctions and limits

- Source: no production Go file changed; new `_test.go` files and one
  probe script plus this report are the entire change set.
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
