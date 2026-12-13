# W9 composed first-run regression, 2026-10-21

TASK: W9 fix, source and fakes only. ROLE: implementation/test author.
BASE: imported root `0675b288b3970dfb3507b096a8f62f352458c56b`, whose subject
is `baseline caa72a4`. This corrects B1/R1 and the amended R2 requirement in
`W9FIX-TASK.md`, using both supplied independent review reports. Original source
ancestry is unavailable. The external delivery handoff names the immutable
candidate. No independent review of this fix or live acceptance is claimed.
Production start, settlement and VM101 fences remain closed.

## Composition and evidence

Three Linux-only test files under `cmd/homelab-ops-mcp` exercise the actual
newline-framed `serve` loop and its `stdioBackend` dispatch. Scenarios never call
`Server.CallTool`, `Server.StartRun` or `stdioBackend.dispatch` directly. Each
request checks JSON-RPC framing, tool error text, and exit-78 semantics for
UNKNOWN. Restart reconstructs the server, native observation client and custody
storage over the same journal, lock, pins and external fake platform state.
These are in-process server restarts, not OS crash/restart acceptance for an
installed stdio service.

The composition uses the real `ProxmoxHTTP` adapter, an HTTP handler serving LXC
inventory/config/status/task/pool responses, and real local Git objects. The
handler validates methods, paths, keys, forms, enrolled host bindings and original
UPID fields, and checks the journal's wire intent at each effect. The full matrix
uses `httptest.ResponseRecorder` through a local RoundTripper, requiring no
socket. A separate happy path uses a TLS `httptest.Server`; it explicitly skips
when loopback sockets are unavailable. Neither mode resolves a deployment host.

Preparation is a **test-only fixture step**, after the running worker receipt:
it creates a clean branched local repository, exact base and objective digest.
There is no production preparation tool/installer implied. The test builds the
real `homelab-run-agent` binary and executes it via a fake SSH script. Fake tmux
executes Start's actual command and environment, including the native supervisor.
A fake `codex` executable writes a real result commit and emits a synthetic
secret. Cancellation uses asynchronous tmux and an explicit harness-ready file
barrier, then the native cancellation receipt and quiescence observation. It
never fabricates or edits native `run.json` records.

Only an adapter in `_test.go` supplies settlement to `FakeCustodyTransport`.
Production `ForcedSSH` is separately tested: start refuses before intent/SSH;
even a genuine native terminal result does not authorize production get/collect
settlement or cancellation. VM101 start refuses with the same typed contract
reason and zero launch. No production constructor, tool, environment input,
manifest, module file, workflow, deployment or frozen Controller/Session code
changes.

`collect_run` remains read-only. The separate test-only custody step now calls
existing `Server.TransferRun` (absent from the public tool table). That entry
checks admission and persists the original collect operation before
`FakeCustodyTransport` invokes native collect. The native adapter reads the
journal at submission and asserts the operation's key, kind, card, attempt,
run ID and UNKNOWN state. It then opens the immutable bundle and uses the
existing W2 `resultcustody.Filesystem` for durable transfer and independent
import checks. Only verified custody permits settlement; subsequent stdio
collect reads the completed operation. The happy path removes the test's source
worktree **and native worker state**, then imports and inspects both base and
result objects from independent custody. Historical keyed readback and worker
cleanup still work without the source.

The native reply-loss cut executes the real runner's collect command successfully,
then discards its output at the submission boundary before decoding a receipt.
The `before_transfer` cut fails opening the exported bundle before storage is
called. Both reconstruct the server over the same journal and try the original
transfer helper again: UNKNOWN is retained, and no native submission is repeated.
Original-key stdio reconciliation stays UNKNOWN without independent custody;
fresh collect keys/cards, replacement starts/creates, and cleanup all refuse.
Neither case fabricates a receipt from the worker-local bundle. Interrupted
storage also retains UNKNOWN. A lost storage acknowledgment settles only after
original-key reconciliation reads the independently retained receipt.

## Case matrix

All numbers below count submissions, including those whose reply is lost.
SSH counts are mutation verbs (start/cancel/collect); read-only status/tail
submissions are separately recorded by the fake SSH script. Harness and tmux
launches are counted independently. No model, provider or real credential runs.

| Case | PVE mutations | SSH start/cancel/collect | Harness launches | Custody transfers | Required result |
| --- | --- | --- | --- | --- | --- |
| Production start and VM101 refusals | clone/config/boot once | 0/0/0 | 0 | 0 | Exact unsupported contract, no run intent |
| Production settlement refusal after test-only native execution | clone/config/boot once | 1/0/0 | 1 | 0 | Native terminal data cannot open production settlement |
| Happy path, then second settled attempt | clone/config/boot/destroy twice | 2/0/2 | 2 | 2 | Independent result/base objects; distinct new run and worker |
| Lost clone reply | clone once | 0/0/0 | 0 | 0 | Original UPID missing: UNKNOWN retained |
| Lost config/tag reply (X3 correction) | clone/config once | 0/0/0 | 0 | 0 | Original reply missing: UNKNOWN retained; visible config does not prove synchronous completion |
| Lost boot reply | clone/config/boot once | 0/0/0 | 0 | 0 | Original UPID missing: UNKNOWN retained |
| Lost start reply | clone/config/boot/destroy once | 1/0/1 | 1 | 1 | Restart reads original run; no second start |
| Lost cancel reply | clone/config/boot once | 1/1/0 | 1 | 0 | Native cancellation/quiescence readback; no custody, cleanup refused |
| Successful journaled collect intent | clone/config/boot once | 1/0/1 | 1 | 1 | Intent exists before native submission; completed original operation retained |
| Lost native collect reply | clone/config/boot once | 1/0/1 | 1 | 0 | Restart and original-key readback retain UNKNOWN; retry/fresh identities do not resubmit or release |
| Lost stdio collect reply | clone/config/boot once | 1/0/1 | 1 | 1 | Durable completion readback; no repeated native collect or transfer |
| Cut after native collect, before transfer | clone/config/boot once | 1/0/1 | 1 | 0 | Resume after restart retains UNKNOWN and reservation; exactly one collect, no transfer or cleanup |
| Interrupted transfer before custody receipt | clone/config/boot once | 1/0/1 | 1 | 1 | Journaled UNKNOWN and incomplete storage retain reservation; no replay or cleanup |
| Lost custody acknowledgment | clone/config/boot once | 1/0/1 | 1 | 1 | Transfer retry refuses; original-key reconciliation reads existing receipt without another transfer |
| Protected target/invalid arguments | none | 0/0/0 | 0 | 0 | Refusal before effect; no synthetic secret in audit |

UNKNOWN cases also try a fresh attempt key, replacement card and new host/worker;
all refuse without another effect. Completed terminal metadata alone refuses a
second attempt and destroy. After custody plus cleanup, the next attempt succeeds.
For this second allocation the fake platform models a separately existing valid
LXC on the old numeric ID, ensuring selection of a fresh ID/host; this inventory
fixture is not an extra scheduler mutation or live host-generation attestation.
Native canceled runs have no collectable finished result in this source contract;
the cancellation scenario intentionally leaves their reservation unsettled.

## Determinism and scoring boundary

Two independent executions at the same test-owned path use identical inputs and
fixed Git commit dates. They compare **unmodified durable journal bytes**,
decision trace bytes and scorer JSONL bytes. Under the explicit W9-fix amendment,
the audit comparison replaces only each top-level `time` JSON value with a fixed
fixture timestamp. Decoder offsets splice that value into the original byte
stream: field order, whitespace, escaping, every other value and framing remain
unchanged. `TestW9AuditTimestampOnly` checks this with noncanonical formatting,
an escaped value and a nested `time` field. The composed replay then asserts
that **every audit byte outside those timestamp values is identical**, alongside
exact journal equality. Raw audit bytes are retained for synthetic-secret checks.
No run identity, result, key, status or journal field is normalized.

**OPEN follow-up: raw-time audit determinism is NOT claimed.** No existing
injectable clock is available to the production composed audit path:
`internal/opsmcp/server.go:1309` captures `time.Now()` for `CallTool`, and
`server.go:1285` does so for invalid-tool refusal. `internal/opsmcp/audit.go:21`
constructs the logger with only a writer; `audit.go:26`'s `NullAudit` discards the
stream rather than controlling time. Although `AuditLogger.Write` accepts the
start time directly (`audit.go:31`), actual stdio dispatch supplies it internally;
there is no Server clock option. `audit.go:36` serializes that supplied timestamp.
This test-only slice adds no production clock seam. Timestamp-normalized equality
is the amended comparison, not a pass of literal raw audit-byte determinism,
native event-time determinism or private process-capability determinism.

The observed lost-start/original-key reconciliation produces an A01-shaped
`planner_anomaly` result. The test builds and invokes `homelab-eval-score` with
this JSONL and the repository datasets. It requires A01 to pass with no malformed
input errors; the CLI correctly exits 1 for the remaining unrun cases. This is
format/observation capture acceptance, **not** a model evaluation pass, a claim
about the disk-resize scenario, or evidence for all 117 cases. Gold labels never
reach the fake harness, which receives only its synthetic objective. The verbose
log contains the accepted JSONL row.

## Commands and verification

Linux amd64, Go 1.24.11, PyYAML 6.0.3; module cache supplied offline. Commands
run from the repository root with:

```sh
export GOFLAGS=-mod=readonly GOPROXY=off GOSUMDB=off GOTOOLCHAIN=local
export GOMODCACHE=/home/<user>/jobs/.gomod GOCACHE=/home/<user>/jobs/.gocache
export TMPDIR=/home/<user>/jobs/.tmp-w9fix GOTMPDIR=/home/<user>/jobs/.tmp-w9fix
export PYTHONDONTWRITEBYTECODE=1
```

Fresh test-first evidence for this fix is retained externally as
`red-regressions.diff`, `red-collect.log` and `red-audit.log`. Before changing the
transfer helper, the new probes exited 1 with missing durable intent and
`SSH collect submissions=2 want=1` in both native reply-loss and before-transfer
restart cases. Before changing the audit sink, its regression exited 1 because
map re-encoding changed bytes outside the timestamp. Commands:

```sh
go test ./cmd/homelab-ops-mcp -run '^TestW9Composed/(collect_intent|native_.*_cut)$' -count=1 -v
go test ./cmd/homelab-ops-mcp -run '^TestW9AuditTimestampOnly$' -count=1 -v
```

The original W9 author's earlier production-fence RED run is historical reported
evidence only; its original log was not supplied here. The current suite still
asserts production refusal and a separate positive fake composition.

Final validation commands (exit codes and logs in the external handoff):

```sh
gofmt -w cmd/homelab-ops-mcp/w9_composed_test.go cmd/homelab-ops-mcp/w9_native_test.go
go test ./cmd/homelab-ops-mcp -run '^TestW9' -count=5 -v
go test -race ./cmd/homelab-ops-mcp -run '^TestW9' -count=1 -v
(umask 022; go test ./cmd/homelab-ops-mcp -run '^TestW9' -count=1 -v)
(umask 077; go test ./cmd/homelab-ops-mcp -run '^TestW9' -count=1 -v)
go build ./...
go vet ./...
go test ./... -count=1
python3 -m unittest discover -s tests/provisioning
python3 -m unittest discover -s tests/contracts
python3 -m unittest discover -s tests/profiles
bash scripts/test-check-scripts.sh
git diff --check
bash scripts/check-public-hygiene.sh
bash scripts/check-public-hygiene.sh --cached
```

The delivery handoff records final results, exact baseline comparison and sandbox
skips. Baseline source bytes and modes are copied from the imported root, with
Git metadata retained for nested Go builds. Loopback and SSH trust-path failures
that reproduce on that baseline are environment limitations; a listener panic can
prevent later tests in its package from executing. No outside-sandbox rerun is
available. The W9 TLS subcase explicitly skips on forbidden loopback listeners;
the recorder matrix still runs. The focused race command instruments the
composition process, while its built runner subprocess uses an ordinary build.
It does not establish native-subprocess race coverage.

One local unsigned delivery commit is authorized for this import. Original-base
identity checks, signature/GitHub verification, external-worktree checks, push,
live services, installed Hermes, PVE, account isolation, recovery deployment and
release acceptance are not performed. Independent review of the new candidate
remains pending. All operational gates remain open. CI command proposals are in
the external handoff; `.github/workflows` is unchanged.
