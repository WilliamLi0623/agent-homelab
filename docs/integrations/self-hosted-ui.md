# Self-hosted task UI

> **Live read-only console baseline (2026-12-19):** On the maintainer homelab, `codex-task-ui-bff` runs with `TASK_UI_READ_ONLY=true` (`403 read_only_mode` on mutating routes) behind Cloudflare Access, serving `ui/dist` with zero third-party UI runtime dependencies and strict CSP (`style-src 'self'`). Current features (PRs #274, #281) include multi-repo/state/search filtering, `#task=` hash deep-linking, 5-locale UI (`en`, `zh-CN`, `zh-TW`, `ja`, `ko`), keyboard navigation, desktop split-pane (both described under [The task console](#the-task-console)), file-collapsible diff with file-jump chips and Expand/Collapse All, published PR links, read-only `RetryHandoffCard` (suppressed on `UNKNOWN`), single `/diff` fetch and zero SSE on terminal tasks, and `Permissions-Policy` / `Cross-Origin-Opener-Policy` / `Cache-Control` response headers.

> **Status: frozen Controller UI integration.** Superseded by the
> [D40 architecture](../architecture.md) and [current state](../CURRENT_STATE.md).
> The retained UI/BFF instructions authorize no Controller submissions.
> Exception: the [Cloudflare Access mode](#cloudflare-access-mode) section
> (owner decision 2026-12-11) describes the current browser access design.

The self-hosted operator interface is a static React application served behind
a private HTTPS or Tailscale reverse proxy. The browser talks only to the UI
backend-for-frontend (BFF); the BFF talks to the existing Controller.

```text
browser
  -> private HTTPS/Tailscale proxy
  -> static UI
  -> task-ui-bff 127.0.0.1:8081
  -> Controller /v1
```

The BFF is a narrow, allowlisted proxy. It does not become a scheduler, task
database, model router, or replacement for the Controller. Under `/ui/api` it
forwards exactly these Controller routes (`cmd/task-ui-bff/main.go:134-165`):

| Method and BFF path | Controller route |
| --- | --- |
| `GET`, `POST /tasks` | `/v1/tasks` |
| `GET /tasks/{id}` | `/v1/tasks/{id}` |
| `GET /tasks/{id}/attempts` | `/v1/tasks/{id}/attempts` |
| `GET`, `POST /tasks/{id}/messages` | `/v1/tasks/{id}/messages` |
| `GET /tasks/{id}/events`, `GET /tasks/{id}/events/stream` | `/v1/tasks/{id}/events`, `.../events/stream` |
| `POST /tasks/{id}/attempts`, `/turns`, `/cancel`, `/retry` | same path under `/v1/tasks/{id}` |

Dispatch, completion, recovery and every `/internal/v1` route are not
forwarded. The BFF limits request bodies to 1 MiB, replaces an upstream
non-2xx body with a generic message (the status code is kept), forwards
`Last-Event-ID` and the query string, and refuses every spelling of a wildcard
listen address: an empty host, `0.0.0.0`, `::`, `*` and any other form that
parses to an unspecified address
(a specific non-wildcard address is accepted, so keep it on a private
interface; `validatePrivateAddress` in `cmd/task-ui-bff/main.go`).

## Build and local development

From `ui/` (the same commands the repository gate uses, with a lock file in
`ui/package-lock.json`):

```text
npm ci --no-audit --no-fund
npm test -- --run
npm run build
npm run dev
```

`npm run dev` starts Vite on port 4173. It proxies `/ui/api` to
`http://127.0.0.1:8081` (this BFF) and `/api` to `http://127.0.0.1:8765` (the
separate Codex Session UI, `cmd/codex-session-ui`; `ui/vite.config.ts:8-19`).
The build writes two pages to `ui/dist`: `index.html` (task console) and
`codex.html` (Codex Sessions).
Production deployment can set `TASK_UI_STATIC_DIR` (or `--static-dir`) so the BFF
serves the generated `ui/dist` directory as static files, or use another private
static file server. Only `/ui/api` requires authentication (the BFF bearer
token, or a verified Cloudflare Access token in Access mode); static files are
served to any `GET` or `HEAD` without authentication, so put them behind the
same private proxy or Access application.

## BFF configuration

The service reads these environment variables (command-line flags take
precedence):

```text
TASK_UI_LISTEN=127.0.0.1:8081
TASK_UI_CONTROLLER_URL=http://127.0.0.1:18080
TASK_UI_AUTH_TOKEN=<operator token>
TASK_UI_CONTROLLER_TOKEN=<optional bearer sent to the Controller>
TASK_UI_STATIC_DIR=/var/lib/codex-task-ui
# Optional, see "Cloudflare Access mode" below:
TASK_UI_PUBLIC_ORIGIN=https://console.example.invalid
TASK_UI_ACCESS_TEAM_DOMAIN=<team-domain>
TASK_UI_ACCESS_AUD=<64-hex application audience tag>
TASK_UI_ACCESS_ALLOWED_EMAILS=<optional comma-separated e-mail allowlist>
TASK_UI_ACCESS_ALLOW_SERVICE_TOKENS=<unset, or 1>
```

The flags are `--listen`, `--controller`, `--operator-token`, `--controller-token`
and `--static-dir` (`cmd/task-ui-bff/main.go:30-34`). `TASK_UI_CONTROLLER_URL`
must be an `http` or `https` URL. `TASK_UI_CONTROLLER_TOKEN` is sent as
`Authorization: Bearer ...` on every upstream request, but ordinary Controller
routes do not check it today (finding B17; [security](../security.md)), so it adds
no protection until Controller request authentication is implemented.

`TASK_UI_AUTH_TOKEN` is required. The browser must not receive this token, and
it cannot send it: the static UI uses same-origin `/ui/api` requests, embeds no
secret and has no token input (no non-test file under `ui/src` reads a token).
The bearer token is for non-browser clients on the BFF's loopback port. Do not
make a proxy inject it for browser traffic (audit finding F1): every client
that reaches that proxy would act as the operator. Browsers authenticate
through Cloudflare Access mode instead.

### Cross-site request checks

A request authorized by Access, and a bearer request that carries a browser
marker (`Origin` or `Sec-Fetch-Site`), must have a same-site shape or it is
refused with `403 {"error":"cross_site_request_refused"}`:

- a state-changing method (`POST` and anything other than `GET`/`HEAD`/`OPTIONS`)
  needs `Origin` exactly equal to `TASK_UI_PUBLIC_ORIGIN`, `Sec-Fetch-Site`
  absent or `same-origin`, and `Content-Type: application/json` (parameters such
  as `charset` allowed). This blocks the `text/plain` "simple request" a
  third-party page could send without a CORS preflight;
- a `GET` (including the event stream) needs `Sec-Fetch-Site` absent,
  `same-origin` or `none`, and any `Origin` it carries must equal
  `TASK_UI_PUBLIC_ORIGIN`.

A bearer client without browser markers (for example `curl` on the loopback
port) is unaffected. The BFF sends no CORS headers at all and never reflects
`Origin`.

## Cloudflare Access mode

Owner decision 2026-12-11 (F1, option B): the browser authenticates with
Cloudflare Access in front of the tunnel hostname, and the BFF verifies the
token Access issues. Below, `<team-domain>` is the Access team domain shown in
Zero Trust settings: your team name followed by Cloudflare's `cloudflareaccess`
dot `com` suffix (spelled out here because the repository's hygiene check admits
only example host names). Access mode is on when both `TASK_UI_ACCESS_TEAM_DOMAIN`
and `TASK_UI_ACCESS_AUD` are set; setting only one refuses start-up.

| Variable | Value |
| --- | --- |
| `TASK_UI_ACCESS_TEAM_DOMAIN` | the Access team domain `<team-domain>` (an `https://` prefix is accepted; no other scheme, path, user, port, query or further subdomain) |
| `TASK_UI_ACCESS_AUD` | the application's Application Audience (AUD) tag, 64 hexadecimal characters |
| `TASK_UI_PUBLIC_ORIGIN` | the console's exact public origin, for example `https://console.example.invalid`; required in Access mode |
| `TASK_UI_ACCESS_ALLOWED_EMAILS` | optional comma-separated e-mail allowlist enforced by the BFF in addition to the Access policy; compared case-insensitively |
| `TASK_UI_ACCESS_ALLOW_SERVICE_TOKENS` | optional; `1` accepts Access service tokens. Refused at start-up together with an allowlist; default refuses them |

None of these values is a secret; they are deployment configuration and belong
in the BFF's environment file, never in the repository.

### What the BFF checks

Following Cloudflare's Zero Trust documentation (Identity, Authorization
cookie: "Validate JWTs" and "Application token", read 2026-12-11), a `/ui/api` request without the bearer token is authorized when it carries
exactly one `Cf-Access-Jwt-Assertion` header holding a token that:

- is a compact JWS of at most 8 KiB with `alg` exactly `RS256` and a `kid`; a
  `jku`, `x5u`, `jwk`, `x5c`, `x5t` or `crit` header is refused;
- verifies against the key with that `kid` from
  `https://<team-domain>/cdn-cgi/access/certs` (its `keys` member, JWKS);
- has `iss` equal to `https://<team-domain>`, `aud` containing the
  configured tag, `type` equal to `app`, an `exp` in the future and `iat`/`nbf`
  (when present) not in the future, each with at most 60 s clock leeway;
- names a user (`email` present, no `common_name`), on the allowlist when one is
  set. A service token (`common_name`, no `email`) is refused unless
  `TASK_UI_ACCESS_ALLOW_SERVICE_TOKENS=1` and no allowlist is set.

The `CF_Authorization` cookie is never read. The header is added by Cloudflare's
edge to each request it lets through; a cookie is ambient browser state that a
browser also attaches to requests another site causes, so accepting it would
reopen the cross-site problem. Every failed check gives the same
`401 {"error":"access_session_required"}`; the console shows "Your Cloudflare
Access session expired. Reload the page." for it and for a redirect from the
edge (`ui/src/api/controller.ts`).

Signing keys are cached in memory. An unknown `kid` (key rotation) causes a
refresh, but at most one certificate fetch per 30 s however many invented kids
arrive; concurrent requests wait for the fetch in flight. Keys are refreshed
hourly; if a refresh fails the last good keys stay in use for at most 24 h, then
the BFF fails closed. Before keys have ever loaded it fails closed (401). The
fetch uses its own client: TLS 1.2 or newer, 10 s timeout, 64 KiB response cap,
no redirects, RSA keys of 2048 to 8192 bits only. Structural and claim checks
run before any key lookup, so malformed tokens never trigger a fetch.

The BFF forwards no `Cf-Access-*` header, cookie, `Origin` or client
`Authorization` header to the Controller; the Controller sees only the BFF's own
`TASK_UI_CONTROLLER_TOKEN`. Each authenticated state-changing request is logged
once with the method, the quoted route and the verified e-mail (or service-token
name, or "operator bearer token"); token and cookie values are never logged.

### Deploy

1. In Cloudflare Zero Trust, create a self-hosted Access application for the
   console hostname (for example `console.example.invalid`) with a policy that
   allows only the operators. Keep the tunnel route for that hostname pointing
   at the BFF's loopback listener.
2. From the application's overview copy the Application Audience (AUD) tag, and
   note the team domain (`<team-domain>`).
3. Add to `/etc/codex/task-ui-bff.env`: `TASK_UI_ACCESS_TEAM_DOMAIN`,
   `TASK_UI_ACCESS_AUD`, `TASK_UI_PUBLIC_ORIGIN` (the console's https origin) and,
   optionally, `TASK_UI_ACCESS_ALLOWED_EMAILS`. Keep the listener on loopback.
4. Restart: `systemctl restart codex-task-ui-bff`. A configuration error stops
   start-up with a message naming the variable (`journalctl -u codex-task-ui-bff`).
   The unit's outbound network access must reach the team domain over HTTPS.

### Verify without printing tokens

- Open the console in a browser: Access asks for a login, then the task list
  loads. Creating a task logs one line naming your e-mail and the route.
- Without a session, `curl -s -o /dev/null -w '%{http_code}\n'
  https://console.example.invalid/ui/api/tasks` returns the edge's redirect or
  block, not `200`.
- On the host, `curl -s -o /dev/null -w '%{http_code}\n'
  http://127.0.0.1:8081/ui/api/tasks` returns `401`. Do not paste a token from
  the browser into a command line or log.

### Roll back

Remove `TASK_UI_ACCESS_TEAM_DOMAIN` and `TASK_UI_ACCESS_AUD` (and the allowlist
and service-token variables) from the environment file and restart. The BFF is
then bearer-only again; the browser console stops working through the tunnel
(every API call is `401`), which is safe. Keep the Access application in front
of the hostname or remove the tunnel route.

### What Access mode does not protect

- Anyone who can reach the BFF's listener directly bypasses the edge. Keep it
  on loopback (the default `127.0.0.1:8081`) behind the tunnel; a bearer client
  on the host, and any local process that can read the environment file, is
  not subject to Access.
- The bearer token remains valid alongside Access tokens.
- The BFF trusts Cloudflare's signing keys for the team domain. Whoever can
  administer the Access application or the Cloudflare account can admit users.
- An expired Access session makes the event stream reconnect in the background
  (an `EventSource` cannot report the edge's redirect); the next API call shows
  the session message.
- The Controller's own routes still have no per-user authentication (B17).

The systemd unit (`deploy/systemd/codex-task-ui-bff.service`) runs as `codex-ui`
with `EnvironmentFile=-/etc/codex/task-ui-bff.env`, applies process hardening,
and explicitly unsets unrelated infrastructure/provider secrets. The unit itself
sets no listen address: loopback comes from the BFF default `127.0.0.1:8081`.
It is ordered after `codex-controller-v3.service`, which this repository does not
define.

## The task console

The page has a list and one task. From 64em (1024 px at the default text size)
they stand side by side; below that the page shows one of them, and the
browser's Back returns from a task to the list. The URL hash holds the whole
location, so a link can be shared:

| Key | Meaning |
| --- | --- |
| `task` | the open task; an ID the console cannot read is reported, never replaced by another task |
| `repo`, `state`, `q` | the filters; `state` is `attention`, `active` or `done` |
| `view=new` | the new-task form; ignored unless the console is writable |

**Groups.** Needs attention holds `FAILED` and `BLOCKED` tasks and any task with
an attempt in `UNKNOWN`. A failed or blocked task counts as Finished once a task
with its derived `-retry-N` idempotency key exists in the same repository.
Failures created more than 7 days ago are folded, not removed. The rules are in
`ui/src/tasks/triage.ts`.

**What the list cannot know.** `GET /tasks` has no attempt state or failure
code. The console therefore reads `GET /tasks/{id}/attempts` for the newest 12
failed or blocked and the newest 12 running tasks, two at a time, and a running
task again after a minute at the earliest. The line under the group says how many
running tasks were checked: an unchecked one may have an unknown attempt.

**Polling.** The list is read every 15 s and when the tab becomes visible, not
while it is hidden. `/status` (mode, intake pause, toolchains) is retried with
the list until it answers, then read once a minute. Until it has answered
`read_only: false` the console shows no control that changes anything. A failed
read keeps the data on screen and says how old it is; an expired Access session
is reported within one poll, with a button that reloads the page.

**Keyboard.** `/` searches; `j` and `k` move through the list, as do the arrow
keys, Home and End while focus is in it; Esc clears the search. The
single-character keys can be switched off under "About this console". That
setting is kept in the browser's local storage. Drafts are not stored: a
page load discards them.

**Creating a task.** The result appears above the submit button. After a lost
reply the console says that the task may exist; submitting the same text again
reuses its idempotency key, and changed text is a new request.

## Live updates and safety

The UI subscribes to the Controller event stream through the BFF. After a
disconnect it reopens the stream with the last seen event ID as an `?after=`
cursor (it does not rely on the browser's `Last-Event-ID`), drops an event whose
ID equals the previous one, and backs off from 250 ms doubling to 5 s
(`ui/src/api/events.ts`). A terminal event alone does not close the stream,
because the history of a retried task holds the terminal events of its earlier
attempts. The Controller ends the stream of a terminal task, and the page closes
it when a read of the task shows that the task has ended
(`ui/src/components/useTaskDetail.ts`). A connection that ends right after a
terminal event is not reopened by itself: the task is read again, and the stream
is opened again only if that read shows an active task. Event history remains
authoritative in the Controller store.

Continuation requests send an idempotency key generated per submit
(`ui/src/components/continuationStore.ts`) and the UI does not resubmit on its
own. After an uncertain reply it keeps the text and its key in memory and offers
to check the same instruction, which repeats the identical request. The form
stays locked until the Controller's answer settles the request, and only while
the attempt of that request is the latest one: once a later attempt exists the
request is set aside with its own check button, and the form writes to the latest
attempt. A page load discards all of it.

Task events cannot show whether a continuation was delivered. `GET .../events`
and the event stream carry only an event ID, type and time
(`internal/api/server.go:134-138`); a continuation writes one
`task.continuation_requested` event when it is requested, and its later
`DELIVERED`, `REJECTED` or `UNKNOWN` state is updated in the continuation record
without any event (`internal/store/continuations.go:98,148-175`). `GET
.../messages` lists the follow-up text but not its state
(`internal/api/server.go:144-149`). There is no `GET` route for continuations.
The one readback that exists is to repeat `POST .../turns` with the exact
original `attempt_id`, `body` and `idempotency_key`: a stored request returns its
existing record and state (`202`) without calling the worker again, and a
different `body` under the same key is a `409`
(`internal/store/continuations.go:56-73,148-154`,
`internal/api/server.go:796-798`). That needs the original key, which the UI
retains only until the page is reloaded; after that, use a client that logged it. Never use a new key to "retry": it
appends another message and sends again.

There is no continuation settlement view or route. The attempt and release
recovery routes settle attempts and release steps only. An `UNKNOWN`
continuation therefore stays `UNKNOWN` and is escalated to the owner; nothing in
the API or UI marks it resolved.
Destructive or infrastructure-changing controls are not forwarded by the BFF.
This allowlist does not add authentication to the Controller's ordinary routes;
B17 remains open. Cancelling from the UI records `CANCELLED`;
the Controller code read for this pass does not stop a running worker on cancel.

## Rollback

To roll back this interface, stop and disable the new static UI/BFF deployment
and leave the existing Controller, MCP gateway, OpenAI route, and V3 worker
path unchanged. No task or provider state is stored by the UI layer.
