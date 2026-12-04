# Minimal evidence-typed scratch runner driver

This is the offline JIT2 design. `runner_jit_minimal.py` is a new driver;
the existing JIT implementation, guest helper, units, production resetter,
workflow and selectors remain byte-identical. Do not install or invoke the
old driver as a way to run this design. Live adapter qualification is a
separate, open gate. The executable core runs against a single-operation
transport port; this change supplies synthetic transports, not a PVE/GitHub
deployment adapter. See the [owner sheet](../runbooks/runner-jit-minimal-pilot.md).

## Boundary and budget

Budget: at most **700 physical lines** in the new module, including comments
and whitespace; tests and this explanation are outside that budget. The
budget covers evidence parsing, policy, journaling and orchestration together.
Do not hide recovery in adapters. Removed: automatic bootstrap reset, resume,
orphan/name adoption, idle retirement, token refresh, retry of mutations,
generation files and migration, broad readiness recovery, live shell/HTTP
wrappers, timer/service installation, production configuration and dispatch
scheduling. An adapter performs exactly one requested remote operation; it
cannot silently refresh credentials, follow redirects, poll, or reconcile.

The owner supplies a certified, registration-free scratch boot. The driver
does not create or reset that pre-existing guest on entry. Reset authority is
acquired only during this invocation through attributable registration,
launch, dispatch and exit receipts. The slot, repository and App installation
are exclusive to this pilot. All jobs use `self-hosted` and `jit-scratch`;
there is no hosted fallback. A certificate pins the private repository and
production deny identities, guest, boot, rootfs, local storage configuration,
snapshot name/time/marker, Listener, launch configuration and effective egress.
Deployment values stay outside source and reports.

## Evidence algebra

Transport returns a `Reply` containing this request's nonce, HTTP-equivalent
status, bounded JSON bytes and a literal complete flag. It retains endpoint
identity by returning directly to the initiating `Request`. A noncomplete
reply, wrong nonce, oversized bytes, duplicate keys, nonfinite numbers,
invalid JSON, unexpected status or exception cannot mean absence. The parser
is the sole code allowed to inspect transport fields or decoded reply fields.

The closed immutable `Observation` sum uses a finite `Kind` tag and a sealed
constructor. Variants distinguish malformed, unknown, denied, conflict,
missing-ID, proved absence, scope, token, offline/idle, online/idle, busy,
clean/local-running/local-exited, acknowledgement, rollback task and restored
boot. Associated values are typed receipts or in-memory secrets. JSON cannot
construct an observation, and `None` is never an absence sentinel.

Only two parser arms can construct ABSENT:

1. HTTP 200, complete listing, exact nonnegative integer `total_count == 0`
   and exactly `runners == []`. Every populated listing is conflict; every
   inconsistent, null-containing or malformed listing is malformed. No
   filtering or pagination default can turn entries into an empty result.
2. An exact-ID GET produced MISSING, and the next separately journaled read
   confirms the exact private repository. The original missing receipt is
   bound to this generation, runner ID and request. A token-endpoint 404 is
   DENIED, never MISSING. A scope failure is never ABSENT.

Successful registration binds its positive immutable ID and exact generated
name to this request, and judges status/busy in that same reply. No subsequent
lookup can confer ownership. Delivery, launch and reset carry this immutable
identity. Guest replies expose concrete pinned target fields, original boot,
generation, unit state, Worker and witness observations; no `safe=true` or
`owned=true` certificate is accepted. Rollback returns a target-bound task;
its separate terminal receipt must name the same task and snapshot. A clean
boot alone is not restoration proof.

## One policy and one call gate

`decide(phase, observation)` is total over the finite phase and observation
sets, with all unspecified cells HALT. The straight-line path is:

```text
clean -> token -> scope -> empty name listing -> clean -> register
-> exact ID -> clean -> deliver -> delivery readback
-> exact ID -> delivered clean -> start -> online ID -> actual Listener
-> online ID -> clean Listener -> release exact approved job
-> exit -> offline/absent ID -> fresh exit -> shutdown -> stopped
-> certified target -> rollback -> original task terminal OK
-> stopped target -> boot -> fresh clean restored boot
-> offline/absent ID -> fresh clean local check -> DELETE if present -> exact ID absence
-> revoke installation token -> idle
```

Every mutation's owner confirmation comes **before** its fresh prerequisite
reads. Approval is bound to action, certificate, generation, immutable runner
ID and task when known. No callback performs remote work. A real terminal
adapter must flush queued input, generate a fresh challenge and time it out.
Delivery requires a receiver handshake on the same transport before any
config bytes; the supplied port contract requires it but source tests cannot
qualify a real `pct` receiver. Secrets are memory-only and excluded from
object representations and journal records.

Only qualification and job-exit observations may WAIT, with a finite poll
budget. Every poll passes through the same journal gate. Busy or malformed
remote evidence before dispatch halts before local state is considered.
After approval of the exact gated job, running evidence permits waiting for
its exit. There is no dispatch authorization after an earlier conflicting
observation. This does not claim atomic GitHub assignment or gate release.

The interpreter never branches on raw response presence, status, busy, IDs or
dictionary equality. The parser returns one observation, the decision
function selects one transition, and the interpreter stores typed receipts.
AST tests inventory raw-field access, parser construction and the sole
transport call, and exhaust every phase/variant pair. These are architectural
guards alongside end-to-end fault tests, not a claim of a Python sandbox.

## Journal and crash argument

The slot has one pre-created append-only journal, opened without following
symlinks and locked for the whole invocation. Its parent is protected; the
file is a single-link regular file owned by the operator, mode 0600. Creation
is explicit and exclusive, followed by file and directory fsync. Missing,
unreadable, malformed, truncated, foreign or non-idle records refuse entry.
There is no automatic initialization and no HALT-clear command.

Each remote read appends and fsyncs OBSERVING; each remote mutation appends and
fsyncs ACTING. Result receipts remain non-idle. The next operation cannot run
until its own preceding write succeeds. A write failure poisons the journal
object and stops the interpreter; it does not attempt another remote call.
HALT is absorbing in memory and on disk. A failed HALT write leaves the
already durable OBSERVING/ACTING (or a torn tail), both non-resumable.

Append avoids a replace/rename window. Partial writes, append failure and
file fsync failure leave either the prior non-idle record or a malformed
tail. If the first intent fails before changing an idle journal, no remote
operation occurred. If final idle persistence fails after all confirmations,
the remote state is already reconciled; either idle or non-idle is safe.
The only writer of idle after initialization is the successful final policy
transition following restoration, exact-ID absence and token revocation.
The journal validates the entire phase/receipt chain, including generation,
runner, rollback task and boot continuity, before accepting a terminal idle
record. The initial boot is fingerprinted and immutable. Each generation
retains its exact run:attempt:job and head; a completed job cannot recur.
Only the next job/head varies between successful invocations.
The journal retains each generation's sanitized receipts. A new invocation
starts the next generation only; it never resumes the preceding one.

The model assumes honest local fsync and exclusive protected-file custody;
it does not prove storage survival under physical power loss or resist a
privileged actor rewriting history. Loss of the journal requires manual
reconciliation, not creation of a replacement to bypass it.

## Review findings excluded by construction

ONE and round 1 are identical inputs. Every blocking entry is mapped below.

| Finding | Excluding mechanism |
| --- | --- |
| R1.1 ambiguous POST / same-name adoption | Unknown is terminal; only the successful registration response attributes an ID; later independent ID check cannot adopt. |
| R1.2 recipient verification after disclosure | Approval precedes fresh boot/launch checks; same receiver verifies identity before reading payload; live handshake remains a gate. |
| R1.3 storage drift / attachments | Full pinned target equality at every local observation; exact storage/snapshot pins and empty attachments, including the final rollback check. |
| R1.4 stopped means restored | Separate original target-bound rollback task and terminal result; distinct clean boot is additional evidence. |
| R1.5 stale exit / name absence / forced stop | Fresh exit after shutdown approval; exact-ID absence; no idle stop, orphan cleanup or forced stop. |
| R1.6 unreadable local evidence / incomplete journal | Explicit initialization, strict complete journal parsing and no non-idle resume; no suppressed directory glob. |
| R1.7 active egress unit | Current boot's effective ruleset pin; owner checks positive baselines and matched IPv4/IPv6 drop counters. |
| R1.8 Python PID / failed start / early assignment | Pinned Listener evidence and online/idle ID, exact held-job identity; non-idle evidence halts irreversibly. |
| R1.9 production dependency overwrite | No installer or production imports; disjoint future install identity required in owner sheet. |
| R1.10 queued approval / refresh invalidates checks | Fresh action/identity challenge contract; all preconditions after approval; no implicit refresh. |
| R1.11 fixture-only regression failures | Valid full-cycle control, bytes-to-actuator fault injection, independent remote model and behavioral mutation controls. |
| R1.12 grouped operations / incomplete owner sheet | One target per confirmation, exact readback and stop/reconciliation rules; no live execution until adapters are reviewed. |
| R2.1 token 404 becomes runner absence | Operation-specific parser; missing exact ID and scope confirmation are distinct journaled requests. |
| R2.2 contradictory persisted generation | No persisted intermediate state grants authority; idle schema and sequence validation. |
| R2.3 unstarted online orphan reset | No orphan path or restart work; prelaunch online evidence is terminal. |
| R2.4 final snapshot time mismatch | Final target evidence must equal every pin, including snapshot configuration time. |
| R2.5 tests miss actual decisions | Call assertions and positive controls paired with each injected refusal; mutation checks exercise decisions. |
| R2.6 serialized admission called burst | Real three-eligible-job burst remains BLOCKED; sequential cycles do not count. |
| R3.1 stale pre-token approval | Fresh clean observation follows token approval. |
| R3.2 online/busy refusal retryable | No retryable persisted state; HALT before any later call. |
| R4.1 busy/online registration response ignored | Registration itself produces the runner variant and is judged immediately. |
| R5.1 busy discarded behind local uncertainty | Remote observation is judged first; busy has no WAIT/advance cell before dispatch. |
| R6.1 null as absence | Sealed ABSENT has exactly two provenance-checked construction arms. |
| R6.2 plural list bypasses policy | Conflict/malformed variants enter the total policy and halt; no exception-to-READY path. |
| R6.3 failed HALT write revives READY | Durable non-idle intent precedes the read; failed persistence stops all calls and restart. |

## Evidence limits

Offline tests prove the implemented port protocol and model invariants under
synthetic replies and write faults. They do not prove installed Listener
behavior, real systemd/PVE task formats, App scope, receiver custody, physical
restore, effective egress, assignment atomicity, power-loss durability, queue
improvement or twenty live cycles. The live adapter is deliberately absent:
normalizing several remote commands into one alleged observation would violate
this design. A future adapter must expose each command to this same call gate,
or supply a separately reviewed single-endpoint authenticated observation.
