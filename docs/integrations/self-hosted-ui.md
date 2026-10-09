# Self-hosted task UI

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
`Last-Event-ID` and the query string, and refuses the wildcard listen addresses
`0.0.0.0`, `::` and `*` (a specific non-wildcard address is accepted, so keep it
on a private interface; `validatePrivateAddress`, `cmd/task-ui-bff/main.go:88-98`).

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
static file server. Only `/ui/api` requires the BFF bearer token; static files
are served to any `GET` or `HEAD` without authentication
(`cmd/task-ui-bff/main.go:102-109`), so put them behind the same private proxy.

## BFF configuration

The service reads these environment variables (command-line flags take
precedence):

```text
TASK_UI_LISTEN=127.0.0.1:8081
TASK_UI_CONTROLLER_URL=http://127.0.0.1:18080
TASK_UI_AUTH_TOKEN=<operator token>
TASK_UI_CONTROLLER_TOKEN=<optional bearer sent to the Controller>
TASK_UI_STATIC_DIR=/var/lib/codex-task-ui
```

The flags are `--listen`, `--controller`, `--operator-token`, `--controller-token`
and `--static-dir` (`cmd/task-ui-bff/main.go:30-34`). `TASK_UI_CONTROLLER_URL`
must be an `http` or `https` URL. `TASK_UI_CONTROLLER_TOKEN` is sent as
`Authorization: Bearer ...` on every upstream request, but ordinary Controller
routes do not check it today (finding B17; [security](../security.md)), so it adds
no protection until Controller request authentication is implemented.

`TASK_UI_AUTH_TOKEN` is required. The browser must not receive this token. A
private reverse proxy or an authenticated operator gateway should inject the
BFF `Authorization: Bearer ...` header for an authorized request. The static
UI itself uses same-origin `/ui/api` requests and never embeds a secret.

The systemd unit (`deploy/systemd/codex-task-ui-bff.service`) runs as `codex-ui`
with `EnvironmentFile=-/etc/codex/task-ui-bff.env`, applies process hardening,
and explicitly unsets unrelated infrastructure/provider secrets. The unit itself
sets no listen address: loopback comes from the BFF default `127.0.0.1:8081`.
It is ordered after `codex-controller-v3.service`, which this repository does not
define.

## Live updates and safety

The UI subscribes to the Controller event stream through the BFF. After a
disconnect it reopens the stream with the last seen event ID as an `?after=`
cursor (it does not rely on the browser's `Last-Event-ID`), drops an event whose
ID equals the previous one, backs off from 250 ms doubling to 5 s, and closes on
a terminal event (`ui/src/api/events.ts:28-74`). Event history remains
authoritative in the Controller store.

Continuation requests send a durable idempotency key generated per submit
(`ui/src/App.tsx:12-14`, `ui/src/components/TaskDetail.tsx:99-110`) and the UI
does not resubmit on its own. The returned continuation state is shown as text;
this pass did not find UI code that renders an `UNKNOWN` delivery specially, so
an ambiguous outcome must be read back through the task events and reconciled by
the operator, never retried with a new key merely because a response was lost.
Destructive or infrastructure-changing controls remain guarded by the Controller
and are not implemented by the BFF. Cancelling from the UI records `CANCELLED`;
the Controller code read for this pass does not stop a running worker on cancel.

## Rollback

To roll back this interface, stop and disable the new static UI/BFF deployment
and leave the existing Controller, MCP gateway, OpenAI route, and V3 worker
path unchanged. No task or provider state is stored by the UI layer.
