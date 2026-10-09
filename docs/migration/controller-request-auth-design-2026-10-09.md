# Controller request authentication with named service principals: design (2026-10-09)

Work package: B17 SEC-CTRL-AUTH, remediation 3. Author: Claude (Sonnet 5.5), implementer, on the
orchestrator's task. Base: `origin/main` `f8418b1`.
State: **PROPOSED DESIGN. No production code, no deployment, no push.** Every statement about the
code was read from the tree at `f8418b1`; nothing was run against the live Controller. The live
listen address, the firewall rules and the deployed binary are the runtime operator's facts, taken
from `docs/CURRENT_STATE.md` and the task statement, not re-probed here.

Reserved words in this document: "principal route" means a route that a named principal may call;
"special route" means a route that already has its own single-purpose token (recovery, Session
operator, routing state). Addresses use documentation values only.

## 0. Why, and what the code does today

The firewall applied on 2026-10-09 limits the Controller port to loopback and the guest's own
address. That is a mitigation: anything that reaches the port from an allowed address can still
create, dispatch, cancel or retry tasks. The remediation order from the B17 review is firewall,
then rebinding, then request authentication; this document is the third step.

Verified in source at `f8418b1`:

- `internal/api/server.go:244-263` registers 20 fixed routes. Only the last three
  (`reconcile`, `release/reconcile`, `recovery`) are wrapped (`taskRecoveryOnly`). The other 17,
  including `dispatch` and `complete`, run no authentication.
- `POST /internal/v1/routing-state` (only when a routing-state token is configured) uses
  `authorizedRoutingStateRequest`. Session runtime operator routes (7 + 4 account + 3 thread, only
  when `CODEX_SESSION_OPERATOR_TOKEN` is set and the services exist) use `operatorOnly`. The three
  token checks reject each other's token at start (`EnableTaskRecoveryOperator`,
  `EnableSessionRuntimeOperator`).
- `cmd/controller/main.go:29` defaults to `127.0.0.1:8080`; production passes its own `--listen`.
  `http.ListenAndServe` is used with no server timeouts.
- `cmd/task-ui-bff/main.go:186` sends `Authorization: Bearer $TASK_UI_CONTROLLER_TOKEN` when set;
  `internal/mcp/controller_client.go:137` does the same with `MCP_GATEWAY_CONTROLLER_TOKEN`. The
  Controller ignores both headers.
- The BFF allowlist (`allowlistedControllerPath`) reaches: task list/create/get, attempts GET and
  POST, messages GET/POST, events, events/stream, turns, cancel, retry. It never reaches dispatch
  or complete.
- **The MCP gateway opens the Controller's SQLite file itself** (`cmd/mcp-gateway/main.go:136`).
  `submit_task`, `get_task`, `list_tasks`, `send_message`, `cancel_task` and `get_task_events` call
  `store.*` directly (`internal/mcp/server.go`). Only `start_attempt`, `retry_task`,
  `dispatch_task` and `continue_task` go through `ControllerClient` to HTTP (`StartAttempt`,
  `RetryTask`, `Dispatch`, `SendMessageForAttempt` to `/turns`). Consequence stated plainly: Controller
  request authentication protects the HTTP surface only. It does not protect task state from the
  gateway's direct database access, and the Controller's own checks on `POST /v1/tasks` (worker
  role marker, route snapshot) are not applied to the gateway's `submit_task`. See open question
  Q11; this design does not change it.
- `POST /v1/tasks/{id}/attempts/{attemptID}/complete` has no caller in the repository (the
  observation loop calls the completer in-process; a repository-wide `grep` over Go, shell, docs and UI finds only the
  route registration and tests). It remains reachable by anyone who can reach the port.

## 1. Goals and non-goals

Goals

1. Every route that is not intentionally public requires a credential that names the caller and
   carries an explicit scope set; unknown, missing, malformed or blank credentials are refused
   before any side effect.
2. Callers are told apart in the audit log by principal name (BFF, gateway, operator), so a
   misbehaving or compromised caller can be identified and revoked alone.
3. Least privilege per caller: the BFF cannot dispatch, the gateway cannot read through the
   Controller or create tasks over HTTP, an operator principal cannot complete an attempt unless
   it was issued that scope.
4. A rollout that cannot break the BFF, the gateway or operators by surprise: observe first,
   enforce second, with an expiring exemption escape.
5. The same file format and validation as `internal/mcp/principals.go`, so there is one mental
   model and one set of operator mistakes.

Non-goals

- **No second controller.** The check lives inside the Controller's own HTTP server. Protocol
  adapters (BFF, gateway) stay allowlisted proxies that hold a credential; they never schedule
  Proxmox/K3s work or decide capacity.
- **Recovery, Session operator and routing-state scopes stay separate and non-interchangeable.**
  They keep their single dedicated tokens and checks. They are not expressible in the principals
  file (their names are not valid scopes), a principal token never authorizes them, and their
  tokens never authorize a principal route. No change to their behavior in any mode.
- No per-human identity, SSO, mTLS or request signing. A principal is a service or an operator
  role. TLS is out of scope (residual risk R2).
- No rate limiting or account lockout (a non-interactive 256-bit secret does not need one; the
  denied-audit line is rate-limited so a flood cannot fill the log, section 4).
- No change to the gateway's direct database access (Q11), the Session API, or `/v1/sessions`
  gating. No new route, tool or Hermes access path.
- No server timeouts or request-size changes in this work (adjacent finding A2).

Alternatives considered

| Option | Result |
| --- | --- |
| Network placement only (today's firewall) | Kept as defense in depth; does not name callers, does not stop a compromised allowed host |
| One shared Controller token | Cheap, but no per-caller revocation, no scopes, BFF and gateway indistinguishable |
| mTLS | Strongest identity, but certificate lifecycle for a handful of callers on one LAN is more machinery than a hashed bearer file; revisit with TLS (R2) |
| **Named principals, hashed tokens, route scopes** | Chosen: reuses reviewed gateway code shape, no new infrastructure |

## 2. Principal model

### 2.1 File

`CODEX_CONTROLLER_PRINCIPALS_FILE` names a private JSON file. Shape (same as the gateway file with
`tools` renamed `scopes`):

```json
[
  {"name": "task-ui-bff", "token_sha256": "<64 hex>", "scopes": ["read", "task-write", "task-cancel", "attempt-write", "turn"]},
  {"name": "mcp-gateway", "token_sha256": "<64 hex>", "scopes": ["attempt-write", "dispatch", "turn"]},
  {"name": "owner-cli",   "token_sha256": "<64 hex>", "scopes": ["read", "task-write", "task-cancel", "attempt-write", "turn", "dispatch"]}
]
```

Validation, each case refused at Controller start with an error that never echoes a hash, token or
path (copied from `LoadPrincipalsFile`/`parsePrincipals`, with the Controller differences marked):

- Open with `O_RDONLY|O_NONBLOCK|O_NOFOLLOW|O_NOCTTY` (unix build tag; the non-unix variant as in
  `principals_open_other.go`), then `fstat` the opened descriptor: regular file, mode
  `&^ 0640 == 0` (so 0644, 0660, setuid, setgid, sticky are refused), size at most 64 KiB.
- Strict JSON: exactly one list, unknown fields rejected, at least one entry.
- `name` matches `^[A-Za-z0-9._-]{1,64}$`, unique. Reserved and refused: `anonymous`, `default`,
  `routing-state`, `session-operator`, `task-recovery` (labels used by the audit log).
- `token_sha256` is exactly 64 hex characters (either case), unique across entries, and not the
  SHA-256 of an empty or whitespace-only string (the same `blankTokenHashes` set: empty, plus every
  one- and two-character `unicode.IsSpace` string).
- **Controller addition:** no `token_sha256` may equal the SHA-256 of the routing-state token, the
  Session operator token or the recovery token. This is checked in `EnableRequestAuth` and again by
  each `Enable*Operator` method, so the order in which `main.go` enables them does not matter.
  There is no shared "default" token on the Controller: every credential is a named principal.
- `scopes` is non-empty, unique, and every entry is in the known scope list (2.2). No wildcard.

Implementation shape: a new package `internal/controllerauth` holding a copy of the loader and the
blank-hash set, with a parity test that feeds both loaders the same malformed fixtures. A shared
`internal/principalfile` package used by both is cleaner but edits `internal/mcp`, which
`WP-ARCH-SIMPLIFY-01` also touches; recommend copy now, extract after both lanes merge (Q12).

### 2.2 Scopes, derived from the route table

Walking `internal/api/server.go:244-266` and the Enable methods:

| Route (35 in total with all optional services enabled) | Class | Scope |
| --- | --- | --- |
| `GET /v1/health`, `GET /v1/ready` | public | none; constant body, no data (Q4) |
| `GET /v1/status` | principal | `read` |
| `GET /v1/tasks`, `GET /v1/tasks/{id}`, `.../attempts`, `.../messages`, `.../events`, `.../events/stream` | principal | `read` |
| `POST /v1/tasks`, `POST /v1/tasks/{id}/messages` | principal | `task-write` |
| `POST /v1/tasks/{id}/cancel` | principal | `task-cancel` |
| `POST /v1/tasks/{id}/attempts`, `POST /v1/tasks/{id}/retry` | principal | `attempt-write` (append an attempt row; no capacity effect) |
| `POST /v1/tasks/{id}/turns` | principal | `turn` (injects text into a live attempt) |
| `POST /v1/tasks/{id}/dispatch` | principal | `dispatch` (claims capacity, starts Proxmox/K3s work) |
| `POST /v1/tasks/{id}/attempts/{attemptID}/complete` | principal | `complete` (result consumption and release; no standing holder, Q5) |
| `POST .../attempts/{attemptID}/reconcile`, `POST .../release/reconcile`, `GET .../recovery` | special | recovery operator token, unchanged |
| `POST /internal/v1/routing-state` | special | routing-state token, unchanged |
| 14 `/internal/v1/session-runtimes...` routes | special | Session operator token, unchanged |

Seven scopes: `read`, `task-write`, `task-cancel`, `attempt-write`, `turn`, `dispatch`, `complete`.
Scopes do not imply each other (holding `dispatch` does not grant `read`). `cancel` has its own
scope so a monitoring caller can be given `read` plus `task-cancel` without creating work; if the
owner prefers fewer scopes it can merge into `attempt-write` without touching the mechanism.

### 2.3 Which existing caller needs which scope

| Caller | Credential | Needs | Evidence |
| --- | --- | --- | --- |
| Web UI BFF | principal `task-ui-bff` (`TASK_UI_CONTROLLER_TOKEN`, already sent) | `read`, `task-write`, `task-cancel`, `attempt-write`, `turn` | `allowlistedControllerPath` |
| MCP gateway | principal `mcp-gateway` (`MCP_GATEWAY_CONTROLLER_TOKEN`, already sent) | `attempt-write`, `dispatch`, `turn` only | the four `ControllerClient` calls; its reads and creates use the database |
| Operators using curl for ordinary routes | principal `owner-cli`, token in a private header file (as the recovery runbook does) | all except `complete` | `docs/operations.md` examples: create, read, events, messages, cancel, retry, attempts, dispatch, turns |
| Routing agent, Session UI (routing-state publishers) | routing-state token, separate route | none | `POST /internal/v1/routing-state` only; no change |
| Operators doing recovery | recovery token | none | separate routes; no change |
| Session operator tooling | Session operator token | none | separate routes; no change |
| Hermes | never a Controller credential | none | reaches only the gateway; Controller-side audit shows `mcp-gateway` for every gateway client (Q10) |
| Health checks | none | none | `health`, `ready` public |

Result: the BFF and the gateway need no code change to send credentials; both already do.

### 2.4 Mechanism

- One registration helper replaces direct `mux.HandleFunc` calls, including those in the three
  `Enable*Operator` methods: `route(pattern, authClass, scope, handler)`. `mux` becomes a small
  unexported wrapper type whose only registration method requires a class, so a route cannot be
  added without choosing `public`, `principal(scope)`, `routing-state`, `session-operator` or
  `task-recovery`. The wrapper records `{pattern, class, scope}` and exposes `Routes()`.
- Existing special wrappers (`taskRecoveryOnly`, `operatorOnly`, `setRoutingState`'s inline check)
  keep their behavior exactly; they are only registered through the same helper.
- A new `Server.EnableRequestAuth(auth *controllerauth.Authenticator, mode Mode, exempt Exemptions)`
  in the style of `EnableTaskRecoveryOperator`: rejects a second call, stores the authenticator.
  The principal wrapper reads it at request time, so routes registered earlier are covered and a
  `nil` authenticator means "off" (every existing test and constructor keeps working unchanged).
- Authentication of a principal route: parse the `Authorization` header (4.1), SHA-256 the token,
  compare against every principal hash with `subtle.ConstantTimeCompare` without early exit (the
  gateway's loop), then check the matched principal's scope set against the route's scope.

## 3. Compatibility and rollout

### 3.1 Modes and configuration

| Variable | Meaning |
| --- | --- |
| `CODEX_CONTROLLER_PRINCIPALS_FILE` | path of the principals file |
| `CODEX_CONTROLLER_AUTH_MODE` | `off`, `audit` or `enforce` |
| `CODEX_CONTROLLER_AUTH_EXEMPT_ROUTES` | comma-separated exact route patterns, `enforce` only |
| `CODEX_CONTROLLER_AUTH_EXEMPT_UNTIL` | RFC 3339 instant; required with exemptions |

- `off`: today's behavior; no principal route is checked.
- `audit` (log-only): every principal route is evaluated and the decision is logged as
  `would-unauthorized` / `would-forbidden` / `allowed`, and the request is always served.
  Used to prove that every legitimate caller holds a working credential with the right scopes
  before anything can break.
- `enforce`: refuse as in section 5.
- File set and mode unset means `enforce` (setting a principals file is itself a decision to
  authenticate). Mode `audit` or `enforce` without a loadable file, mode `off` with a file, an
  unknown mode, or any invalid entry: the Controller **refuses to start**. It never falls back to
  open. This matches how a configured but unusable operator token is already a deployment error
  (`cmd/controller/main.go:174-203`).
- Modes only affect principal routes. Special routes and public routes behave identically in all
  modes.

### 3.2 Exemptions that expire

For a caller that cannot be converted in time, `enforce` may leave named routes open:

- each pattern must be an exact `principal`-class route from the table; `public` needs none and
  `special` routes can never be exempted (start refuses);
- `_UNTIL` is required, must be in the future at start and at most 30 days after start (Q3);
- the deadline is checked on every request against the clock, so exemption ends without a restart;
  after it, the route simply requires a credential;
- start logs the exempt patterns and the deadline; every exempt request is audited
  `outcome=exempt principal=anonymous`, which shows who still depends on it (a presented valid
  credential is still named); a presented invalid credential on an exempt route is served as
  exempt, because exempt means open.

### 3.3 When nothing is configured (decision and trade-off)

Decision, in two releases:

1. **Release 1 (this work):** unconfigured means `off`, with a `WARNING controller request
   authentication is off` line at every start. Upgrading changes nothing for BFF, gateway or
   operators, and no unit test or harness that builds a bare `Server` changes behavior.
   Trade-off: an operator who never reads the log stays exposed; the firewall remains the only
   control until the owner configures a file. This is the same state as today, so the release adds
   capability without adding a new outage mode.
2. **Release 2 (after cutover, on a date the owner sets, Q3):** unconfigured refuses to start;
   running open then requires `CODEX_CONTROLLER_AUTH_MODE=off` together with an explicit
   `CODEX_CONTROLLER_AUTH_ALLOW_OPEN_UNTIL`, with the same 30-day cap. Trade-off: a restart on a
   machine that lost its environment file fails loudly instead of silently opening the port. That
   is the correct failure direction for a service that can start Proxmox work, and it is only
   safe to ship once every deployment has a file.

Rejected: failing closed in release 1. It would break the live BFF and gateway at the moment of
upgrade, before anyone could create their tokens, and would turn the security fix into the outage.

### 3.4 Rollout steps

Each live step follows the project's runtime-change rule (target identity, recorded intent, one
submission, read back). Each Controller restart (steps 1, 3 and 5) and each BFF or gateway
restart is an owner-confirmed production action (B8 deployment gate) and interrupts open
connections, including event streams; clients reconnect, and an interrupted mutation is read
back, never replayed. Schedule the restarts for a quiet window and do not restart while a
`dispatch` or `complete` is in flight.

1. Merge and review the code; deploy it with no configuration (mode off). Verify the warning line.
2. Owner generates three tokens (7.1), writes the hash file (mode 0640, owned by the Controller's
   group), places the raw tokens only in the BFF env file, the gateway env file and the operator's
   private header file.
3. Restart the Controller with the file and `CODEX_CONTROLLER_AUTH_MODE=audit`; restart BFF and
   gateway if their token variables changed. Exercise each caller once (list tasks in the UI, one
   gateway `start_attempt`, one operator `GET /v1/tasks`).
4. Observe for an owner-chosen window (suggest at least seven days or one full task cycle). Acceptance
   to proceed: no `would-unauthorized` or `would-forbidden` line for a known caller; every
   `principal=anonymous` source is identified or retired.
5. Restart with `enforce`. Run the negative probes from the test matrix against the live port
   (no credential gives 401; a BFF token on `dispatch` gives 403; a recovery token on `GET /v1/tasks`
   gives 401). Keep exemptions empty if step 4 was clean.
6. Rollback at any point: set mode `audit` (or `off` in release 1) and restart. No data or schema
   changes exist, so rollback loses nothing.

Operator-side change: the PowerShell and curl examples in `docs/operations.md` that call ordinary
routes without a header gain the private header file pattern already used for recovery.

### 3.5 BFF error mapping

`proxyController` passes the Controller's status through (`cmd/task-ui-bff/main.go:195-198`), and
the UI turns any 401/403 into "This console is not authorized" (`ui/src/api/controller.ts:19-27`).
A rotated or mis-scoped BFF credential would therefore look like an expired browser login. The BFF
change: map upstream 401 and 403 to `502 Controller rejected the service credential`, and log the
upstream status. Small, tested, and the only code change outside the Controller.

## 4. Audit record

One line per decision on a principal or special route, written with the standard `log` package
(journald), before the handler runs so a hanging handler is still on record:

```text
controller auth principal=task-ui-bff route="POST /v1/tasks/{id}/dispatch" outcome=forbidden mode=enforce
controller auth principal=anonymous route="GET /v1/tasks" outcome=would-unauthorized mode=audit remote=192.0.2.10
```

- `principal`: the matched principal's `name`; `anonymous` when none matched; the fixed labels
  `routing-state`, `session-operator`, `task-recovery` for the special routes (new lines there;
  behavior unchanged).
- `route`: the registered **pattern** from the route table, quoted with `%q`. Never the request
  path (it contains task and attempt identifiers), never the query string, headers or body, and
  never client-controlled text, so there is no log injection.
- `outcome`: `allowed`, `unauthorized`, `forbidden`, `exempt`, `would-unauthorized`,
  `would-forbidden`.
- `remote`: host part of `RemoteAddr` only, never `X-Forwarded-For`, and only on outcomes where
  the principal is unknown or the request is refused. It is what lets audit mode find the caller
  that was not converted (Q8).
- Denied outcomes (`unauthorized`, `forbidden`, `would-*`) are rate-limited to 20 lines per second
  with a periodic `suppressed=N` summary; `allowed` is not limited.
- The writer is an injected `*log.Logger` so tests capture it. Credential values, hashes, the
  principals file path and request arguments are never passed to it.

## 5. Failure behavior

5.1 Credential parsing (principal routes)

- Exactly one `Authorization` header line (`Header.Values` length 1); two lines is a refusal, not
  "use the first".
- Scheme `Bearer`, case-insensitive, one space, then a token matching `^[A-Za-z0-9._~+/=-]+$`
  (RFC 6750 b64token) of at least 32 characters. A shorter, empty, whitespace-only (including
  Unicode spaces such as U+00A0 and U+3000), embedded-space, control-character, `Basic`, or
  query-string token is refused before hashing. The 32-character minimum is a length floor, not an
  entropy guarantee: a long predictable string passes it. It only stops short hand-chosen tokens
  from being usable (the file holds hashes and cannot show token length). Strength comes from
  mandatory random generation (7.1), which no runtime check can verify.
- Tokens in query strings or cookies are never read.

5.2 Responses

- Unauthenticated (every case in 5.1 plus unknown token): `401`, body exactly
  `{"error":"unauthorized"}\n`, header `WWW-Authenticate: Bearer`, `Cache-Control: no-store`.
  Identical bytes for missing, malformed, blank and unknown credentials.
- Authenticated but the scope is missing: `403`, body exactly `{"error":"forbidden"}\n`. This
  reveals only to a holder of a valid credential which routes it may not call, which the holder
  could learn by trying; it makes a mis-scoped caller diagnosable in minutes (a rotated or wrong
  token is 401, a scope error is 403).
- Unmatched paths and wrong methods keep the standard `404`/`405` from the mux. Route shapes are in
  a public repository, so they are not a secret.
- Special routes keep their current answers (401 body `unauthorized`; recovery 503 when
  unconfigured).

5.3 Ordering and side effects

The wrapper runs before the handler: no body read, no `MaxBytesReader` decode, no store call, no
dispatcher call. Go sends `100 Continue` only when a handler reads the body, so a refused request
with `Expect: 100-continue` never invites the body. A test uses spies on the dispatcher, completer,
message sender and release reconciler plus before/after row counts on a real store.

5.4 Timing

The presented token is hashed once, then compared with every principal hash through
`subtle.ConstantTimeCompare` over fixed-length digests, visiting all entries with no early exit
(the gateway's `bearerAuthenticator` loop), so neither token length nor match position shows in
timing. The missing-header path is cheaper by design; nothing secret differs there. The existing
special-token comparisons (`authorizedRoutingStateRequest`) compare raw tokens and
`ConstantTimeCompare` returns early on a length mismatch; hashing both sides there is a two-line
hardening listed as optional item O1, not required by this design.

5.5 Misconfiguration

Blank credential configuration is refused at both ends: the hash set rejects the digest of
nothing/whitespace at load, and the runtime refuses an empty presented token before any hash is
computed. A caller whose environment variable is empty sends no header and gets 401 (and appears
as `principal=anonymous` in audit mode). The `echo "$T" | sha256sum` trap (hashes the newline)
produces a well-formed hash that never matches; it shows up as `would-unauthorized` in audit mode,
which is a reason that mode exists.

## 6. Test matrix

All tests are Go tests in the packages named in section 8, using the existing fakes (dispatcher,
completer, release reconciler, message sender spies) and a real temporary store. RED first for each
group, per `AGENTS.md`.

### 6.1 Route coverage (the guard against unscoped routes)

| Test | Fails when |
| --- | --- |
| Golden route table: build a `Server` with every optional service enabled (routing-state token, Session runtime, account, thread, recovery) and compare `Routes()` to a literal expected list of `{pattern, class, scope}` | any route is added, removed or reclassified without editing the list |
| Registration guard: the unexported mux wrapper has no method without a class; a source test (go/ast over `internal/api/*.go`, non-test) fails on any `.mux.HandleFunc`/`.mux.Handle` outside `routes.go` | someone bypasses the helper |
| Scope validity: every `principal` route has a scope from the known list; every scope in the list is used by at least one route; `special` routes have no scope | typo or dead scope |
| Scope matrix, generated from `Routes()`: for each of the 7 scopes a principal that holds only that scope; call every principal route with a stub handler; allowed iff the route's scope equals the principal's | a route answers the wrong scope |

### 6.2 Credential cases (enforce mode, every principal route, table-driven from `Routes()`)

| Case | Expected | Also asserted |
| --- | --- | --- |
| No `Authorization` header | 401, exact body and `WWW-Authenticate` | handler spy 0 calls; store rows unchanged |
| Two `Authorization` lines (valid + garbage) | 401 | same |
| `Basic <valid token>`, token in query string, token with embedded space, tab or control character | 401 | same |
| Empty token, `Bearer ` only, whitespace-only (ASCII and U+00A0, U+2003, U+3000) | 401 | blank refused before any hash (comparison counter stays 0) |
| Token shorter than 32 characters | 401 | counter 0 |
| Unknown 64-hex-looking token; the hash itself used as the token | 401 | byte-identical body to the missing case |
| Valid principal, route outside its scopes | 403 `forbidden` | handler 0 calls; rows unchanged |
| Valid principal, route in scope | handler reached | audit `allowed`, principal name correct |
| Recovery, Session operator, routing-state token on a principal route | 401 | cross-use closed |
| A principal token on a recovery, Session operator and routing-state route | 401 | cross-use closed both ways |
| Rotated credentials, see 6.4 | | |
| Timing structure: the compare function visits every principal for every attempt (counting wrapper, as in the gateway test); no early exit on first match or on length | | |
| `HEAD` on a `GET` route and `Expect: 100-continue` with a refused request | 401, body never read | |

### 6.3 Loader and configuration

Missing file; wrong mode 0644/0660/04640; directory; FIFO with no writer (open must not block);
symlink; over 64 KiB; two JSON values; unknown field; empty list; bad name; reserved names;
duplicate name; duplicate hash; blank-token hash (empty, `\n`, `\r\n`); hash equal to the
routing-state, Session operator or recovery token (in both enable orders); non-hex, short and
upper-case hash; empty, duplicate, unknown and wildcard scopes; and parity with the gateway loader
on the shared fixtures. No error string contains a hash, token or path. `main.go` cases: file
without mode gives enforce; mode without file, `off` with file, unknown mode, exemptions in `audit`
or `off`, exemption of a special route, missing/past/over-30-day `_UNTIL`: all refuse to start.

### 6.4 Rotation and revocation

New `Server` built from a file with old and new entries for one caller: both work; from a file with
only the new entry: old gives 401 and new works; revoked entry removed: 401 for every route it
held; two principals sharing a hash: refused at load. Exemption: served before the injected
deadline and 401 immediately after it with no restart; exempt request audited as `exempt`.

### 6.5 Audit and streaming

Audit lines contain the principal name and route pattern and none of: token, hash, header, query,
body, task or attempt identifier, file path. A client-supplied path with newline and quote
characters cannot appear in a line. Denied-line rate limit emits a `suppressed=N` summary.
`events/stream` keeps `Flusher` support through the wrapper (the wrapper does not wrap the
`ResponseWriter` for the decision-time log), and an open stream is unaffected by a later file
change (R3).

### 6.6 Callers (no live service)

BFF: Controller 401 and 403 become 502 and the browser body does not say "not authorized".
BFF and gateway client tests assert the `Authorization` header is sent when the token variable is
set (existing behavior, pinned). Release gate remains the AGENTS.md merge gate; the Linux-only
loader bits (`O_NONBLOCK`, FIFO) run on Linux.

## 7. Token lifecycle and rotation

7.1 Issue

- **Mandatory:** generate every token from at least 32 bytes of a cryptographic random source, hex
  or base64url encoded (at least 43 characters; the runtime floor of 32 characters is only a
  length check, see 5.1). Never derive a token from a passphrase, a name, a date or any
  human-chosen text, even a long one. Generate it on the machine that will hold it, with no shell echo into history, e.g.
  `umask 077; head -c 32 /dev/urandom | od -An -tx1 | tr -d ' \n' > token-file`.
- Hash the exact bytes: `sha256sum < token-file | cut -d' ' -f1`. Do not use `echo "$T" |
  sha256sum` (adds a newline; the hash will never match, see 5.5).
- Put the hash and name in the principals file; put the raw token only where the caller reads it
  (BFF env file, gateway env file, operator header file). Neither the raw token nor the hash goes
  in the repository, a chat, a ticket or a command line argument. One credential per principal;
  never share a token between two principals.

7.2 Rotate (credential overlap, restart-based in v1)

The overlap is in the credentials, not in the processes: while both entries are in the file, the
Controller accepts the old and the new token, and a caller can switch at its own pace. It is not
an uninterrupted service. Every Controller restart and every caller restart closes open
connections, including `events/stream`. In-flight requests can fail and clients must reconnect.
A restart during an in-flight `dispatch` or `complete` leaves the outcome for the caller
unknown; the caller must read the task back and must not replay the mutation (UNKNOWN rule).
Rotation therefore needs two Controller restarts (steps 1 and 4) and one restart of the caller
(step 2), and is scheduled in a quiet window by the runtime operator, as in 3.4.

1. Add a second entry for the same caller with the next generation in the name, for example
   `task-ui-bff.g2`, same scopes, new hash. Restart the Controller (or reload, 7.4). The old
   token keeps working.
2. Change the caller's token variable and restart the caller (the old process may keep using the
   old token until then).
3. Watch the audit: only `task-ui-bff.g2` appears for that caller for at least one caller cycle.
4. Remove the old entry; restart the Controller. Confirm the old token now gets 401 (probe once).

7.3 Revoke and compromise

Remove the entry and restart the Controller; a restart also drops open connections, including
streams. Then review audit lines for that principal name across the exposure window, rotate any
principal that shared a host with the leaked secret, and note that tasks created by a leaked
principal are indistinguishable from legitimate ones except by audit time and principal. Recovery,
Session operator and routing-state tokens rotate through their existing environment variables and
are not part of this file.

7.4 Reload and expiry (not in v1)

v1 reads the file only at start, like the gateway. A SIGHUP reload with atomic swap, validate-first
and keep-old-on-error is a small later addition (Q7); until then rotation and revocation cost a
Controller restart, which is a production action under the project rules and also the reason
open streams (`events/stream`, one poll loop per connection) continue across a rotation until the
client disconnects (R3). An optional per-principal `not_after` field would force rotation, at the
price of an outage when someone forgets; recommended against for v1, cadence recorded in the
runbook instead (owner sets it, Q7).

## 8. Files, effort and owner questions

### 8.1 Files that would change

New (all with tests):

- `internal/controllerauth/principals.go`, `principals_open_unix.go`, `principals_open_other.go`,
  `authenticator.go` (header parsing, hash compare), `scopes.go`, `audit.go`, `*_test.go`
- `internal/api/routes.go` (route wrapper type, auth classes, `Routes()`, principal middleware,
  modes, exemptions), `internal/api/route_table_test.go`, `internal/api/request_auth_test.go`
- `docs/runbooks/controller-request-auth.md` (issue, rotate, revoke, rollout probes)

Changed:

- `internal/api/server.go` (registration through `route`; `EnableRequestAuth`; cross-token checks
  in `EnableTaskRecoveryOperator`)
- `internal/api/session_runtime_operator.go`, `session_account_operator.go`,
  `session_thread_operator.go` (registration through `route`, class `session-operator`; cross-token
  check against principal hashes)
- `cmd/controller/main.go`, `cmd/controller/main_test.go` (environment, modes, exemptions,
  start-time warning, refusal cases)
- `cmd/task-ui-bff/main.go` and its test (401/403 mapped to 502)
- `docs/operations.md` (header-file pattern for ordinary routes), `docs/deployment.md`,
  `docs/security.md`, `docs/integrations/self-hosted-ui.md` (variable names, scopes),
  `docs/integrations/hermes.md` (one line: no Controller credential for Hermes)

Not changed: `internal/mcp/*` (until the optional extraction, Q12), `cmd/mcp-gateway`,
routing agent, Session UI, store, orchestrator. There is no Controller unit file in
`deploy/systemd`; the live environment file belongs to the runtime operator.

### 8.2 Effort estimate

| Part | Days |
| --- | --- |
| `internal/controllerauth` loader, authenticator, audit, tests (RED first) | 1.0 |
| `internal/api` route wrapper refactor, golden table, scope matrix, credential tests | 1.5 |
| `cmd/controller` modes, exemptions, refusal tests | 0.5 |
| BFF mapping and tests | 0.25 |
| Docs and runbook | 0.5 |
| Review rounds and gate runs | 0.5 to 1.0 |
| **Implementation total** | **about 4 to 4.75 days of one worker** |
| Rollout (owner and runtime operator), excluding the observation window | 0.5 day |

The `internal/api/server.go` edit is the conflict-prone part: it touches the route table that other
lanes read. One writer, one branch, started from the then-current `origin/main`.

### 8.3 Residual risks and adjacent findings

- R1 `read` includes event streams and message bodies; any principal holding it can read task
  content. Scopes limit actions, not data sets.
- R2 Bearer tokens cross the network in clear on plain HTTP. With the Controller bound to loopback
  or a private address and the firewall, exposure is a local sniffer on that segment. TLS or
  loopback-only is a separate decision (Q9).
- R3 Open `events/stream` connections are authenticated once, at connect; a rotation or removal
  takes effect for them only when they end or the Controller restarts.
- R4 Direct database access (the gateway today, anything with file permissions) bypasses this
  design entirely (Q11).
- R5 Audit mode serves everything; it must not be left on as a steady state (the runbook sets a
  maximum window).
- A1 `complete` has no caller in the repository and is the most dangerous unauthenticated write
  after `dispatch` (Q5).
- A2 `cmd/controller` serves with `http.ListenAndServe`, so there are no header, read, write or
  idle timeouts: a slow client can hold connections before authentication runs. Add
  `ReadHeaderTimeout` and friends in a separate, small change (the BFF already sets them; the
  streaming route needs `WriteTimeout` 0).
- O1 Optional hardening: hash both sides in `authorizedRoutingStateRequest` so length does not show
  in timing.

### 8.4 Questions for the owner (not answerable from the repository)

| # | Question | Recommended default |
| --- | --- | --- |
| Q1 | Is the 2026-10-09 firewall rule persistent across guest and host restarts, and is the deployed binary the one built from this tree? (only the runtime operator can read it) | Treat as unproven until the operator confirms |
| Q2 | Are there callers beyond the BFF, the gateway and curl operators (scheduled jobs, scripts on other machines, a ChatGPT-side client)? | Audit mode will list them; confirm before enforce |
| Q3 | Date for release 2 (unconfigured refuses to start), and the cap on exemption windows | 30 days after the first successful enforce; 30-day cap |
| Q4 | Keep `health` and `ready` public and put `status` behind `read`? | Yes |
| Q5 | `complete` has no HTTP caller: keep with no standing holder, move to the recovery token, or retire the route (an API decision)? | Keep behind its own scope with no holder until decided |
| Q6 | One shared `owner-cli` principal, or one per operator and device? | One per device, so revocation is surgical |
| Q7 | Rotation cadence, restart versus SIGHUP reload, optional `not_after`? | Restart in v1, reload later, no `not_after`, rotate on suspicion or host change and at least yearly |
| Q8 | May audit lines carry the remote host for unauthenticated and refused requests? | Yes, host only, same retention as the rest of the journal |
| Q9 | Where do the BFF and gateway run relative to the Controller (the docs show loopback for both), and is cleartext on the operators' segment acceptable, or should the Controller bind loopback only with operators using a tunnel? | Loopback bind for BFF and gateway, private address only for operators, TLS later |
| Q10 | Does Controller-side audit need to tell Hermes from other gateway clients? (Today the gateway shares one Controller credential, so it cannot; the gateway's own audit can.) | No; use the gateway audit |
| Q11 | The gateway writes task state straight to SQLite (`submit_task`, `send_message`, `cancel_task`), bypassing Controller validation and this authentication. Accept, or route those through the Controller? (Architecture decision; the "Controller owns execution" invariant argues for routing.) | Raise as its own work package; not part of this design |
| Q12 | Copy the principals loader now and extract a shared package after the gateway lane merges, or touch `internal/mcp` now? | Copy now, parity test, extract later |
| Q13 | Approve the 7-scope split, or merge `task-cancel` into `attempt-write`? | Keep seven |

## Evidence and method

- Source read at `f8418b1` (clean worktree): `internal/api/server.go`,
  `session_runtime_operator.go`, `session_account_operator.go`, `session_thread_operator.go`,
  `cmd/controller/main.go`, `cmd/task-ui-bff/main.go`, `internal/mcp/{principals.go,
  principals_open_unix.go,controller_client.go,server.go,transport.go}`, `cmd/mcp-gateway/main.go`,
  `cmd/codex-routing-agent/main.go`, `cmd/codex-session-ui/main.go`, `docs/operations.md`,
  `docs/deployment.md`, `docs/CURRENT_STATE.md`, and sections 3 and 9 of
  `hermes-interaction-assessment-2026-10-09.md`.
- Route list: `grep -n HandleFunc internal/api/*.go` (non-test); the 35 count is 20 fixed + 1
  routing-state + 7 runtime + 4 account + 3 thread.
- Not done: no probe of the running Controller, no test or build, no change to any Go file.
  Statements about live behavior are taken from `docs/CURRENT_STATE.md` and are historical or
  operator-reported evidence.
