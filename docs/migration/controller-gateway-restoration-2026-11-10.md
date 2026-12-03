# Controller restoration: gateway task authority

The production MCP gateway sends every task tool through the Controller HTTP API.
It opens no Controller SQLite file and keeps no second continuation ledger. The
Controller applies its request scopes, task validation, operation admission and
cancellation state machine. The in-memory legacy constructors remain available to
archival tests; the executable uses the API-only production constructor.

Required deployment settings are `MCP_GATEWAY_CONTROLLER_URL`, a distinct
`MCP_GATEWAY_CONTROLLER_TOKEN`, and the existing incoming `MCP_GATEWAY_TOKEN` or
principal configuration. The Controller service principal needs `read`,
`task-write`, `task-cancel`, `attempt-write`, `turn` and `dispatch`. It receives no
`complete` or special operator privilege. Incoming gateway credentials and named
principal hashes must not reuse the Controller service credential.

The old database flag/environment setting is deprecated and ignored by the
production handler. The supplied gateway unit also makes the Controller data
directory inaccessible to its service. Deployment must verify this namespace
boundary on the actual running unit. Endpoint transport requires HTTPS outside loopback. All
requests refuse redirects and have bounded time and response bytes. Responses
must contain one unambiguous JSON object and the expected task/attempt identity.
Errors expose no upstream body, credential or redirect Location.

`continue_task` forwards the caller's original idempotency key to the single
Controller ledger. The gateway performs no automatic POST retry. A continuation
with an unknown result remains unknown. HTTP 202 cancellation is exposed as
pending, so accepting the request is not presented as confirmed termination.

Message timestamps come from the Controller. Task event payloads remain excluded
from MCP results. These source properties do not establish live lifecycle or
deployment acceptance; the restored service still requires end-to-end tests.
