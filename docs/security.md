# V3 security model

> **Status: frozen legacy security snapshot.** Superseded for current work by
> [SECURITY.md](../SECURITY.md), [AGENTS.md](../AGENTS.md), the
> [D38 architecture](architecture.md) and [CI hardening gates](ci-runner-hardening.md).
> The body below describes the preserved Controller/Session line; it does not
> establish security acceptance of the no-Controller path.

Current CI policy and the unverified owner prerequisites are documented in
[Self-hosted CI runner prerequisites](ci-runner-hardening.md). On 2026-11-10
the owner withdrew all earlier hosted exceptions: every job now uses a
self-hosted runner, including **CI required result**. Its pinned inline script
runs no repository code and requires both **CI scope and light checks** and
**Hermes profile structure and UI** to succeed. Heavy jobs may skip only after
a successful `full=false` scope decision.
The aggregate shares the workers' runner and cannot report while it is offline
or held. An absent or queued required result is not a pass and must block
merging; required-check enforcement remains **UNVERIFIED**. Workflow text
remains PR-controlled, so
this is not an external security boundary. Runner-group restrictions, outside-
collaborator approval, disabled fork workflows, runner isolation and required-
check enforcement remain unverified owner steps. A01/C-01 remains open end to end.

> **Frozen legacy guide:** The remainder of this document describes the preserved
> Controller/K3s security model. Those documents, services and bootstrap scripts
> are frozen archival material, **not the supported installation**, and **must not
> be used for new setups**. The selected design uses Hermes Kanban for planning
> and scheduling, `homelab-ops-mcp` for worker operations and the forced-command
> `homelab-run-agent` for execution. See the [public overview](../README.md),
> [architecture](architecture.md) and [Hermes templates](../deploy/hermes/README.md)
> for source status and open gates. The repository is a work in progress, not yet
> a turnkey reproducible install; its replication plan is being designed. This
> historical guide does not establish security or deployment acceptance for the
> no-Controller path. The legacy Controller accepts no new tasks.

The dynamic-worker Proxmox identity (`PROXMOX_TOKEN`) is meant to be limited to
dynamic VMIDs 3000–3899, and the Controller's capacity manager allocates only in
that range (`cmd/controller/config.go:17-18,109`, `cmd/controller/main.go:113`);
`internal/api/server.go:599` also rejects release reconciliation VMIDs outside it.
When the Session runtime is configured the Controller additionally holds a
distinct `SESSION_PROXMOX_TOKEN` (required, and it must differ from
`PROXMOX_TOKEN`: `cmd/controller/config.go:64-72`) that `cmd/controller/main.go:123-127,208-213`
gives to the Session Proxmox runtime, which manages persistent Session guests in
4000–4999 (`internal/store/session_runtime.go:13-14`,
`internal/sessionruntime/manager.go:189`). The Proxmox-side privileges of both
tokens, and what either can or cannot modify (protected LXCs, host network, host
storage), are deployment facts that source code cannot prove and this document
does not verify. Static migration uses separately protected administration
credentials.

The CC Hub key host, key path, and dashboard URL belong only in private runtime
configuration. The intended handling is a root-owned `0600` source file, and the
dashboard is not assumed to be the API Base URL. Bootstrap is meant to create a
scoped Kubernetes Secret when a CC Hub ModelProfile needs it. The policy is that
keys, OpenAI authentication, GitHub tokens, Proxmox credentials, and private SSH
keys stay out of Git, worker templates, images, logs, and task worktrees. These
are deployment and policy statements, not checked here:
`bash scripts/check-public-hygiene.sh` is a partial guard for tracked Git content
that complements manual review and gitleaks; success does not prove comprehensive
enforcement or absence of secrets. File modes, template and image contents were
not verified by this pass.

The checker decodes JSON member names and auth values, including JSON serialized
inside strings and Go interpreted source strings. Each enclosing string is decoded
once before inspecting its members, so literal backslashes are not treated as extra
member-name escapes. Go comments, raw literals and interpreted literals are separate
lexical regions; comment and raw-string contents remain subject to auth checks.
JSON/YAML quoting and comments cannot lend a stray quote to a later literal, and
malformed interpreted quotation recovers at physical newlines or invalid token
boundaries. Auth inspection allows eight enclosing string layers, at most
1,048,576 characters per encoded string and 8,388,608 decoded characters per file;
exceeding these limits is rejected with a source-line diagnostic. It does not evaluate source
expressions or discover arbitrary base64/other encoded secrets.

Key-path checks cover backups, absolute Unix key-file paths, and Windows drive and
UNC paths, including service profiles and custom roots. Windows separators and case
are normalized; macOS home-root casing is recognized. Single-, double- and
backtick-quoted paths retain spaces and escaped quotes; unquoted paths are also
checked for sensitive leaf names after spaces. The checker has no lexical notion
of a "public key file": `authorized_keys`-style paths and `known_hosts` paths are
checked like other credential paths, without evaluating shell words or expressions.
An allowlist inside the checker suppresses exact triples of finding category,
repository-relative path and stripped physical-line content. Its ten entries use
three categories: `private home key or credential path` for the eight known
synthetic public-key sites in `deploy/proxmox/Inject-AuthorizedKey.ps1` and
`tests/proxmox/Test-InjectAuthorizedKey.ps1`; `non-example URL authority` for the
JSON Schema dialect identifier in `artifacts/manifest.schema.json`; and
`non-example hostname` for one Go selector expression in
`internal/responsesbridge/handler_test.go`. This is exact text matching, with no
lexical understanding of public-key filenames, schema identifiers or Go selectors.
Only leading and trailing whitespace is ignored. Each entry must occur exactly
once in its file in the scanned snapshot; duplicated lines exempt neither occurrence.
Other files, modified lines and neighboring lines receive no site exception.
Only the entry's category is suppressed; every other category on the same line
remains checked. The allowlist has a hard cap of sixteen entries and is reviewed
with the checker. Adding a site requires editing that allowlist and its tests;
the test suite rejects stale, duplicate or dangling entries. Working-tree and
`--cached` scans apply the same rule to their respective snapshots. The suite
checks the eight existing source sites and uses synthetic main-branch files for
the two incoming sites only on the pinned pre-merge snapshot. After integration,
all ten entries must be live in the actual source snapshots.
Existing exact public-key/certificate exceptions remain, as does the standard OS
guest TLS filename used by the fixed archive protocol in
`internal/sessionruntime/bootstrap_archive_console.go`; its
backups and alternate locations are rejected. These are text classifications, not
filesystem lookups or proof of native filesystem behavior.

URL authorities receive one percent-decoding pass. Repeated percent encoding, bare
encoded addresses and HTML entities are not generally normalized. The bare-hostname
check remains a suffix heuristic: arbitrary names outside URLs and recognized host
settings still need manual review. BOM-marked UTF-16/32 files are rejected; convert
text to UTF-8. Tunnel examples accept simple YAML mappings/sequences and
flow collections (including JSON), with every tunnel value equal to `<tunnel-id>`.
Unsupported YAML syntax, including explicit or multiline keys, anchors, aliases,
merge keys, tags and block scalars, is rejected rather than left unchecked.
Only same-line private IP fixtures in Go test files may use
`// hygiene:allow-synthetic: <reason of at least 8 characters>` in an actual Go
line comment; strings and block comments do not activate it, and it exempts no
credential, path, email or hostname category.

Every task has a clean worktree and attempt-specific `CODEX_HOME`. Windows is
limited to `C:\WebCodexWorkspace`; it is administration and recovery, not
heavy execution. (Policy statement, not checked against code.)

The K3s adapter binds every live operation to the durable task and attempt
identity. It checks Job labels before observation, messaging, result retrieval,
and cancellation; it also checks Pod labels and Job ownership before proxying a
message or result request (`internal/executor/k3s/kubernetes_runtime.go:427-477`; the callers are `Observe`, `SendMessage`, `Cancel` and `CollectResult` at lines 334-394).
During release, the Controller deletes the exact attempt Job and its Pods,
waits until both are absent, and only then removes the worker Node
(`internal/executor/k3s/node_lifecycle.go:107`,
`internal/orchestrator/release_operations.go:55-83`). The Controller polls
Proxmox for a bounded interval after Stop (30 seconds, 250 ms steps by default)
so status propagation does not turn a transient observation into an unsafe
replay (`internal/orchestrator/release_operations.go:102-141`). A timeout or
identity mismatch remains fail-closed and requires explicit reconciliation.

## Controller request authentication (finding B17)

Ordinary Controller routes have **no request authentication**: health, ready,
status, task create/list/read, messages, turns, events and the event stream,
attempts, dispatch, complete, cancel and retry
(`internal/api/server.go:244-260`). Anyone who can reach the Controller port
can read tasks and start work. The `Authorization` header that the MCP gateway
and the UI BFF send when `MCP_GATEWAY_CONTROLLER_TOKEN` or
`TASK_UI_CONTROLLER_TOKEN` is set is **not checked** by these routes.

Only these routes check a bearer token, each with its own credential
(`internal/api/server.go:261-265`):

| Routes | Credential | Behavior when unconfigured |
| --- | --- | --- |
| task and release recovery (`.../reconcile`, `.../release/reconcile`, `.../recovery`) | `CODEX_TASK_RECOVERY_OPERATOR_TOKEN` | `503` fail-closed |
| `/internal/v1/session-runtimes/...` | `CODEX_SESSION_OPERATOR_TOKEN` | routes absent |
| `POST /internal/v1/routing-state` | `CODEX_ROUTING_STATE_TOKEN` (at least 32 characters) | route absent |

Current mitigation: network placement, plus a host firewall on the Controller
guest that restricts port 18080 (applied 2026-10-09 per the orchestrator's
task record). The rules, their persistence across reboot and the deployed
binary identity are not reproduced in this repository and were not verified by
the documentation pass; treat them as reported, not proven.

The rule the firewall is meant to implement, stated as policy and not as a
description of what is currently configured: the Controller port admits
loopback and the Controller guest's own address only, plus any host the owner
explicitly adds (for example a BFF host or an operator workstation; the MCP
gateway opens the Controller SQLite file directly, so it runs where that file is
readable and writable; the unit's `ReadWritePaths` is `/var/lib/codex-controller`). The Hermes operator guest is never one of them. Hermes reaches the
MCP gateway port only; because ordinary Controller routes have no request
authentication, any Hermes path to the Controller port would bypass the
gateway's named principal and tool allowlist (see
[Hermes](integrations/hermes.md)).

The design for named Controller service principals, scopes, rollout modes and
audit is `docs/migration/controller-request-auth-design-2026-10-09.md`. It is
design only; nothing in it is implemented, and the design lists open owner
questions (including that the MCP gateway's direct SQLite writes bypass any
Controller HTTP authentication).

## ChatGPT MCP app boundary

The optional ChatGPT interface uses the private MCP gateway and Secure MCP
Tunnel. The gateway has its own bearer token (`MCP_GATEWAY_TOKEN`), optionally
named per-client principals with tool allowlists
(`MCP_GATEWAY_PRINCIPALS_FILE`, see [Hermes](integrations/hermes.md)), and must
not receive Proxmox, Kubernetes, CCH, GitHub, or OpenAI credentials as tool
arguments. The gateway unit unsets only `PROXMOX_TOKEN`, `KUBERNETES_TOKEN`,
`CCH_API_KEY` and `CODEX_MODEL_SECRET_KEY` for the process
(`deploy/systemd/codex-mcp-gateway.service`, `UnsetEnvironment`); it does not
unset `SESSION_PROXMOX_TOKEN`, `GITHUB_TOKEN` or any OpenAI variable (the BFF unit
unsets `GITHUB_TOKEN`). Keep those out of the gateway's environment file; that is
a deployment rule, not something the unit enforces.

The gateway is **not** read-only in general. It opens the Controller SQLite
file directly, so `submit_task`, `send_message` and `cancel_task` write the
store without the Controller HTTP layer, and `start_attempt` and `retry_task`
do too unless `MCP_GATEWAY_CONTROLLER_URL` is set (`internal/mcp/server.go:213-392`).
Without that URL only `dispatch_task` and `continue_task` fail closed, and attempts
created that way carry no frozen route, so a later dispatch returns `409`. With it,
dispatch, continuation, `start_attempt` and `retry_task` are forwarded to the
existing Controller HTTP API; the adapter may not open a second K3s/Proxmox
execution path or silently fall back to append-only `send_message`. The
forwarded requests carry `Authorization: Bearer $MCP_GATEWAY_CONTROLLER_TOKEN`
when set, but see the B17 section: ordinary Controller routes do not verify it.
