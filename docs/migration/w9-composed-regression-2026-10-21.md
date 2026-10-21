# W9 composed first-run regression, 2026-10-21

TASK: W9, source and fakes only, slice 1. ROLE: implementation/test author.
BASE: imported root `836d4d0583bce96752bf98b090ffb1630f88734e`, whose subject
is `baseline 562a06e`. Original source ancestry is unavailable. The delivery
handoff names the immutable candidate. No independent review or live acceptance
is claimed. Production start, settlement and VM101 fences remain closed.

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

`collect_run` remains read-only. The separate test-only custody step invokes
native collect, opens the immutable bundle, and uses the existing W2 fake
`resultcustody.Filesystem` for durable transfer and independent import checks.
The subsequent stdio collect reads that custody and records settlement. The
happy path removes the test's source worktree **and native worker state**, then
imports and inspects both base and result objects from independent custody.
Historical keyed readback and worker cleanup still work without the source.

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
| Lost config/tag reply | clone/config/boot once | 0/0/0 | 0 | 0 | Exact config readback allows only previously unissued boot |
| Lost boot reply | clone/config/boot once | 0/0/0 | 0 | 0 | Original UPID missing: UNKNOWN retained |
| Lost start reply | clone/config/boot/destroy once | 1/0/1 | 1 | 1 | Restart reads original run; no second start |
| Lost cancel reply | clone/config/boot once | 1/1/0 | 1 | 0 | Native cancellation/quiescence readback; no custody, cleanup refused |
| Lost stdio collect reply | clone/config/boot once | 1/0/1 | 1 | 1 | Durable completion readback; no repeated native collect or transfer |
| Crash after native collect, before transfer | clone/config/boot once | 1/0/1 | 1 | 0 | Cleanup refused, reservation retained |
| Interrupted transfer before custody receipt | clone/config/boot once | 1/0/1 | 1 | 1 | Incomplete durable key refuses replay and cleanup |
| Lost custody acknowledgment | clone/config/boot once | 1/0/1 | 1 | 1 | Restart reads existing receipt without another transfer |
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
decision trace bytes and scorer JSONL bytes. The capture sink also compares
byte-identical audit JSON after replacing **only the wall-clock `time` field**
with a fixed fixture time. It retains and checks raw audit bytes separately for
synthetic-secret leakage. No run identity, result, key, status or journal field
is normalized.

Literal raw production audit-byte equality is **not established**: the existing
logger deliberately uses `time.Now`. This slice adds no production clock hook.
Canonical audit capture proves deterministic decisions, not deterministic wall
clocks, native event times or private process capabilities.

The observed lost-start/original-key reconciliation produces an A01-shaped
`planner_anomaly` result. The test builds and invokes `homelab-eval-score` with
this JSONL and the repository datasets. It requires A01 to pass with no malformed
input errors; the CLI correctly exits 1 for the remaining unrun cases. This is
format/observation capture acceptance, **not** a model evaluation pass, a claim
about the disk-resize scenario, or evidence for all 117 cases. Gold labels never
reach the fake harness, which receives only its synthetic objective. The verbose
log contains the accepted JSONL row.

## Commands and verification

Linux amd64, Go 1.24.11; module cache supplied offline. Commands run from the
repository root with:

```sh
export GOFLAGS=-mod=readonly GOPROXY=off GOSUMDB=off GOTOOLCHAIN=local
export GOMODCACHE=/home/dev/jobs/.gomod GOCACHE=/home/dev/jobs/.gocache
export TMPDIR=/home/dev/jobs/.tmp-w9composed GOTMPDIR=/home/dev/jobs/.tmp-w9composed
```

Before adding the test-only composition, the test-first specification expected
production stdio start to succeed. This command exited 1 with the actual typed
`unsupported_run_contract` reason, demonstrating the existing fence:

```sh
go test ./cmd/homelab-ops-mcp -run '^TestW9ComposedProductionFence$' -count=1
```

The final suite replaces that intentionally failing expectation with explicit
refusal assertions and a separate positive fake composition. Validation commands:

```sh
gofmt -w cmd/homelab-ops-mcp/w9_composed_test.go cmd/homelab-ops-mcp/w9_native_test.go cmd/homelab-ops-mcp/w9_platform_test.go
go test ./cmd/homelab-ops-mcp -run '^TestW9Composed$' -count=1 -v
go test -race ./cmd/homelab-ops-mcp -run '^TestW9Composed$' -count=1 -v
go test -race ./cmd/homelab-run-agent -count=1
(umask 022; go test ./cmd/homelab-ops-mcp -run '^TestW9Composed$' -count=1 -v)
(umask 077; go test ./cmd/homelab-ops-mcp -run '^TestW9Composed$' -count=1 -v)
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

Fresh results on this candidate:

| Check | Exit | Result |
| --- | --- | --- |
| Composed ordinary/race/umask 022/umask 077 | 0 each | 13 subcases pass; TLS loopback subcase explicitly skips |
| Native runner race | 0 | Package passes, 380.802 s; composed subprocess itself uses ordinary build |
| Build and vet | 0 each | All packages compile; vet passes |
| Full Go suite, candidate and exact baseline | 1 each | 20 packages pass; identical 20 observed failing tests in 15 packages: 14 blocked-loopback tests and 6 SSH trust-path precondition failures |
| Python provisioning/contracts/profiles | 0 each | 25 / 27 / 19 tests; PyYAML 6.0.3 present |
| Repository script checks | 0 | Includes all 9,114 CI policy mutations rejected |
| Diff and public hygiene, including staged snapshot | 0 | Exact four-file scope; no production or dependency changes |

The delivery handoff and adjacent logs record final exit codes, umask/race runs,
exact baseline comparison and sandbox skips. The baseline was copied before
edits with tracked bytes/modes and Git metadata preserved, and tested under the
same offline environment. Loopback and SSH ancestry restrictions that reproduce
on that baseline are environment limitations; a panic can prevent later tests
in its package from executing. No outside-sandbox rerun is available.

One local unsigned delivery commit is authorized for this import. The original
`.git` is mounted read-only; staging there fails creating `index.lock`. Delivery
uses a writable metadata copy and this same source worktree, retaining the exact
baseline parent. The original repository HEAD is unchanged. No original-history
identity check, signature/GitHub verification, push, live service, installed
Hermes, PVE, account isolation, recovery deployment or release acceptance is
performed. All operational gates remain open. CI command proposals are in the
external handoff; `.github/workflows` is unchanged.
