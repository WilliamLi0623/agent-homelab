# Controller revival: HTTP request authentication

This slice starts from imported commit `ec5fd02c884cb3f7f8b0dd6faaffb2ec7f78b40d`,
tree `d0e1b8ac9f35da71ba8b20fbf6774295ca97c76e`. The import's subject does not
establish upstream provenance. This document records source behavior only;
it is not deployment, runtime acceptance or an independent review.

The owner's Controller restoration direction narrows the proposed
[2026-10-09 design](controller-request-auth-design-2026-10-09.md) to enforcement.
The production environment constructor requires `CODEX_CONTROLLER_PRINCIPALS_FILE`.
`CODEX_CONTROLLER_AUTH_MODE` may be absent (enforce) or exactly `enforce`.
`off`, `audit`, unknown modes, nonempty `CODEX_CONTROLLER_AUTH_EXEMPT_ROUTES`,
`CODEX_CONTROLLER_AUTH_EXEMPT_UNTIL` and `CODEX_CONTROLLER_AUTH_ALLOW_OPEN_UNTIL`
are rejected. There is no anonymous production fallback.

Validation occurs before lifetime-lock acquisition, SQLite opening and Session
startup preparation. Both the configured and unavailable-dispatcher server paths
install authentication before returning a handler. Invalid principal configuration,
collisions with special tokens, malformed raw routing-state/Session/recovery tokens, and reuse
between special tokens fail before those side effects. Other environment and
Session-service validation retains its existing ordering outside this slice.

The existing in-memory API constructors and explicit `newHandlerWithDispatcher`
assembly seam remain configurable for unit tests. Call `EnableRequestAuth` before
serving. The environment-driven executable always installs it. The existing
retirement guard in `main` is unchanged by this slice.

The principals file is a nonempty JSON array with exactly `name`, `token_sha256`
and `scopes` for each entry. The SHA-256 field accepts either hex case. Unknown,
duplicate and case-folded field names, null fields, duplicate/reserved principal
names, duplicate digests, common blank-token digests, duplicate or unknown scopes
are refused. The loader opens Unix files with no-follow/nonblocking/no-controlling-
terminal flags, checks the opened descriptor is regular and at most mode 0640,
and caps reads at 64 KiB. Non-Unix builds refuse principal-file loading rather
than weaken the open guarantees. Errors never include input paths, tokens,
digests or file-supplied values.

Each token must be generated from at least 32 cryptographically random bytes and
stored only in deployment configuration. The runtime accepts exactly one Bearer
header with one space and at least 32 ASCII b64token characters; padding `=`
characters are allowed only at the end, after at least one nonpadding character. This length check
is not an entropy guarantee. Query/cookie tokens, duplicate headers, malformed
schemes and whitespace are refused. Every credential digest is compared on each
well-formed attempt; no match causes an early loop exit.

| Scope | Ordinary HTTP routes |
| --- | --- |
| `read` | status, task list/get, attempts, messages, events and streams |
| `task-write` | create task, append message |
| `task-cancel` | cancel task |
| `attempt-write` | start attempt, retry task |
| `turn` | send a continuation to an attempt |
| `dispatch` | dispatch task |
| `complete` | consume completion and release |

Scopes never imply each other. Health and readiness remain public. Recovery,
routing-state and Session-operator routes keep their existing dedicated checks
and response behavior. Principal credentials and those tokens cannot be reused
in either direction; Session/recovery enablement order is covered. Routing-state
configuration is constructor-only. There is no ordinary principal grant for a
special route. Unauthenticated ordinary requests return uniform 401 JSON and a
Bearer challenge; an authenticated caller missing the route scope receives 403.
Both responses set `Cache-Control: no-store`, before reading a request body or
calling store/execution dependencies. ServeMux retains standard unmatched-path,
method and canonical-path handling.

All routes pass an explicit classification and scope registration helper. Invalid
classification/scope panics during construction, before an unguarded handler can
be installed. A literal 35-route table and source AST guard catch bypasses and
unreviewed route additions. An authenticator installed after constructor-time
registration still covers all ordinary routes.

The principal decision log records only validated names, registered route
patterns and outcomes, with a remote host on refusals. Denied decisions are capped
at 20 lines per second; a suppressed-count summary is emitted on the next decision
after the window. Logging never wraps the response writer, preserving streaming.
Special-route logging remains unchanged. Audit-only rollout, temporary exemptions,
BFF upstream-error remapping and new special-route audit records from the broader
proposal are deliberately outside this enforcement slice.

Rotation/revocation loads a new file on restart; overlapping distinct principal
names can carry old/new hashes. Existing open streams keep their connection-time
authorization until closed. Restart interrupts streams and requests; clients must
read back unknown mutation outcomes before any retry.

This auth slice covered the HTTP boundary. At that historical stage, the gateway's
direct SQLite access remained an independent bypass of Controller HTTP validation.
The combined source now uses the
[HTTP-only production gateway backend](controller-gateway-restoration-2026-11-10.md).
Verification of the deployed gateway's isolation remains separate and pending.
This auth slice does not change transport encryption, existing special-token
header parsing, server timeouts, production credentials or infrastructure. Callers
using ordinary routes must provide appropriately scoped service tokens; BFF and gateway already
have outbound Controller-token settings, but live caller configuration is separate
runtime work.
