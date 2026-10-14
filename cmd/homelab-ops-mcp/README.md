# homelab-ops-mcp

## Run tail replies

Successful `tail_run` replies contain only `run_id`, `events`, `event_count`
and `truncated`. `events` contains structured status records from a closed
schema, with these fields:

| Field | Accepted values |
| --- | --- |
| `type` | `status`, `progress`, `exit` |
| `run_id` | A valid identifier matching the requested run |
| `attempt` | A positive integer |
| `state` | `running`, `done`, `failed`, `canceled`, `unknown` |
| `exit_status` | Optional integer from -1 through 255 |
| `byte_count`, `line_count` | Non-negative integers describing the raw log on the worker |
| `timestamp` | A valid UTC timestamp in `YYYY-MM-DDTHH:MM:SS[.fraction]Z` form, with 1–9 fractional digits when present |
| `outcome_uncertain`, `truncated` | Booleans |

Unknown fields are discarded. Records with duplicate keys, missing required
fields, malformed known fields, trailing content or more than 4096 bytes are
discarded. Legacy agents that return only raw log lines yield an empty event
list. Raw worker logs are never returned to the caller and stay on the worker;
the reply does not depend on redacting credentials from a raw text stream.

`lines` defaults to 50, must be positive and is capped at 200. The reply retains
the last requested number of accepted events; `event_count` is their count.
`truncated` is true if any accepted event reports truncation or accepted events
were dropped to meet that limit. Records totaling more than 65536 bytes cause
an outcome-uncertain error. These observations never settle a journal operation.

The contract is implemented in `internal/opsmcp/status_events.go` and
`internal/opsmcp/server.go`.
