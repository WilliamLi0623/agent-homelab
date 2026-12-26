# Local Codex Session UI

> **Status: frozen experimental Session UI runbook.** See the
> [D38 architecture](../architecture.md) and [current state](../CURRENT_STATE.md).
> The readiness statements below belong to the historical host checkpoint;
> they are not fresh probes or current deployment acceptance.

This is a separate, local-only App Server client at `http://127.0.0.1:8765/codex.html`.
It does not change native Codex Desktop, global `config.toml`, the Controller task UI,
or the P25/P26 worker path. Stopping the process is the rollback; it writes no
global Codex configuration.

> **Experimental:** Live authenticated App Server use has not passed on this host.
> Do not use this runbook for production until the readiness blocker below is resolved.

## Current readiness

The Go/UI behavior is covered by mocks, but the service has not passed an
authenticated live session on this Windows host. App Server startup using the
current user `CODEX_HOME` failed during SQLite initialization. Do not point the
service at a different home or copy credentials as a workaround until that
failure is understood. The normal OpenAI/Luna route is implemented. Automatic
quota fallback remains disabled in production because effective subagent
provider/model/effort has not been proven. If quota is exhausted, session
creation fails closed; this UI does not enable GLM subagent routing.

## Build and launch (PowerShell)

Run from the repository root. Use a new output directory so the existing `ui/dist`
or any other build artifact is not overwritten:

```powershell
$uiDist = Join-Path $env:TEMP ('codex-session-ui-' + [guid]::NewGuid().ToString('N'))
npm --prefix ui run build -- --outDir $uiDist
if ($LASTEXITCODE -ne 0) { throw 'UI build failed' }

$env:CODEX_SESSION_UI_LISTEN = '127.0.0.1:8765'
$env:CODEX_SESSION_UI_STATIC_DIR = $uiDist
$env:CODEX_HOME = 'EXISTING_CODEX_HOME'
$env:CODEX_ROUTING_CONTROLLER_URL = 'https://CONTROLLER_HOST'
$env:CODEX_ROUTING_STATE_FILE = 'ROUTING_STATE_FILE'
# Inject CODEX_ROUTING_STATE_TOKEN from the existing secret manager/environment
# without putting its value in command history or a project file.
go run ./cmd/codex-session-ui
```

Replace `EXISTING_CODEX_HOME` with an authorized Codex home that completes App
Server initialization, `CONTROLLER_HOST` with the host for the existing
routing-state API, and `ROUTING_STATE_FILE` with a private writable path. The
current user home has not passed App Server initialization.

`CODEX_EXECUTABLE` is optional when `codex` is already on `PATH`. The Controller
URL must identify the existing routing-state API. Keep the state file in a
user-private directory. Do not expose port 8765 through a tunnel, LAN bind, or
reverse proxy.

Open `http://127.0.0.1:8765/codex.html` in a browser on the same machine. The
first GET establishes a process-local HttpOnly/SameSite=Strict cookie. The
cookie becomes invalid when the service exits; no API key or local auth token
is entered into the page.

## What the page does

- **Location.** `#session=<id>` opens one session and `#view=new` the
  new-session form, so a reload returns to the same place. An id that the
  service does not know is reported; no other session is opened instead.
- **Streams.** The page follows the open session and up to three others in which
  a turn is running. The service allows one event stream per session: a second
  tab shows "Not live" and tries again after 2, 4, 8 and 16 seconds, then every
  30 seconds. Only this read is ever repeated by itself. While nobody reads a
  session's stream, the service keeps its turn events and approval requests and
  drops live text that no longer fits; the page says so, and the saved conversation
  has the full text when the turn has ended. Each new stream first reports the last
  completed turn, the running turn and the approval requests that wait, so another
  tab can answer them or interrupt the turn.
- **Saved conversation.** A read returns the newest part without gaps: at most 20
  turns, 4,000 items with tool calls counted, 200 messages and 512 KiB of text, and
  32 KiB of one message. The page says so when something was left out. A sent message
  that is older than this part is not shown.
- **Sending.** Answers 400, 401, 403, 404 and 413 mean that nothing was sent, and
  the text returns to the box. Any other failure leaves the outcome unknown:
  sending is locked until the conversation was reloaded and you confirm that you
  checked it. A turn that was already running when a stream was opened may belong
  to another tab, so it does not settle such a message; sending is locked again when
  that turn ends. After a failed turn start the service refuses every later turn of
  that session; start a new session then.
- **Approvals.** One request at a time stands above the message box. Buttons
  ignore a press in the first 600 ms. Allowing a request that names no command,
  or any file change, takes two presses. An answer that got no reply can only be
  repeated, not changed. After a 503 from the service the request still waits for
  an answer. After a 502 the answer may have arrived; the service never sends a
  second one, and a repeat gets a 409. After a 409 do not assume that the answer
  was applied.
  Every command card offers Decline, which lets the turn go on, even when the App
  Server does not list that answer; the other answers appear only when it does. A
  command that asks for additional permissions or for access to a network host,
  and a file change that asks for a write grant for the whole session, get no
  card: the service rejects them and the page says so. To be told of such permissions the service declares
  the `experimentalApi` capability to the App Server.
- **Reload.** For recovery in the same tab, `sessionStorage` holds the id of the
  running turn and, per pending request, its id, its kind and the offered
  decisions. It holds no command, directory, reason, file path, conversation
  text or draft. A restored request therefore comes back without its details, until
  the event stream is open again and reports it in full. Drafts are lost on a reload.
- **Route status.** The page shows the quota reading and the kind of route. It
  names no model for the next session, because the service picks it.
- **Restart of the service.** The service lists the threads of `CODEX_HOME` and
  takes back those that carry its own marker and a route it knows. A thread without
  a turn is not listed by the App Server and does not come back. If a listed session
  cannot be read or resumed, or this takes more than a minute, the service does not
  start.

## Stop and rollback

Press `Ctrl+C` in the terminal running `go run`. The HTTP server shuts down and
the App Server child is closed. Native Codex Desktop and unrelated processes
are not stopped. No config rollback is needed. The newly generated UI build
directory can be retained or removed later by its owner; the launch procedure
does not delete it.

The local UI is separate from native Desktop. It selects a route only when
creating a new UI session; it does not make Desktop quota-aware, and it never
switches the provider of an existing thread.
