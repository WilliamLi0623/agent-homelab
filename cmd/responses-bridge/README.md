# Standalone Responses bridge

Provide these environment variables through your local secret/configuration manager
before starting `go run ./cmd/responses-bridge`:

| Variable | Purpose |
| --- | --- |
| `RESPONSES_BRIDGE_CLIENT_SECRET` | Required local caller bearer secret, separate from the upstream API key. Use a randomly generated value with at least 32 bytes of entropy, encoded as visible ASCII without spaces (maximum 4096 characters). |
| `CCH_CHAT_URL` | HTTPS Chat Completions base URL, such as `https://example.invalid/v1`, or the full `/chat/completions` endpoint. Userinfo, query strings and fragments are refused. |
| `CCH_API_KEY` | Upstream provider credential, sent only to the configured upstream. |
| `CCH_USER_AGENT` | Configured coding-agent user agent in `codex_cli_rs/<version> (<OS> <version>; <architecture>) <terminal>` form. |

The local secret has no command-line flag. Do not put secret values in command
arguments, URLs, logs or source files. Restart the bridge and update callers when
rotating the local secret.

The default listener is `127.0.0.1:17842`. `-listen` permits only `127.0.0.1` or
`[::1]` with a fixed numeric port from 1 through 65535. Callers must use that exact
Host, including the port; `localhost`, forwarded host headers and other loopback
addresses do not act as aliases.

All endpoints, including `GET /healthz`, require a single
`Authorization: Bearer <local-client-secret>` header. The provider key does not
authenticate a local caller. `POST /v1/responses` also requires a single
`Content-Type: application/json` header (parameters such as `charset=utf-8` are
accepted). Supply the local bearer header from the caller's environment. Existing
callers and health checks must add authentication.

This endpoint is for authenticated CLI clients. Requests carrying any `Origin`
header, including same-origin, empty and `null` origins, are rejected. CORS is not
enabled. Omitting Origin does not bypass bearer authentication. These checks run
before reading the operation body or admitting an upstream stream.

For a local development upstream only, `-allow-loopback-http` permits HTTP to a
literal loopback IP address. DNS names, including `localhost`, do not qualify.
Normal upstreams require HTTPS. The local listener itself remains HTTP on loopback.

The bridge refuses all upstream redirects and returns a bounded 502
`upstream_redirect_refused` error. It never sends a second request to a redirect
target, even when an injected HTTP client normally follows redirects. Transport
errors and refused redirects do not establish whether a provider processed the
POST; the bridge does not retry it. Failure responses and stream logs contain local
categories and generated request IDs rather than raw request/provider diagnostics.

The upstream `finish_reason` decides how a reply ends. `length` and
`content_filter` give a text reply the status `incomplete` and
`incomplete_details.reason` `max_output_tokens` or `content_filter`; a stream ends
with `response.incomplete`. Tool calls in such a reply are not passed on: the
request fails instead. An unknown `finish_reason`, or an error frame inside the
upstream stream, is also a failure. A missing `finish_reason` counts as a normal end.

Streaming responses retain cancellation and body-close cleanup.
