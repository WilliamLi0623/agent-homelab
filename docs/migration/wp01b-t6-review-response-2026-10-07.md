# WP-01B T6 review response, 2026-10-07

Target reviewed: b63724d087db67ee4ff3619fddf7ba686e7f208b.
Muse 1.3 through OpenCode/CCH reviewed bounded complete login sources and
startup/lock sources; no tools or tests were executed by the reviewer.
This is not whole-range T8 approval.

## Confirmed and repaired locally

- Pinned epoch replacement was admitted by BeginSessionRuntimeReplacement.
  New real-schema test with a bound provider thread failed with replacement
  succeeding. The Store now checks the latest linked epoch, no intent/thread/
  stray/fence, and all foreign-write flags in the REPLACING transaction;
  Manager also refuses before Stop or any successor mutation. Focused tests
  pass; the rejected transaction leaves neither state change nor intent.
- Network-held Delete already failed at the literal issuance trigger before
  sending destroy. Its error was untyped SQLite failure, however. A preflight
  now returns ErrSessionBootstrapConflict, mapped to HTTP 409
  bootstrap_unresolved. The trigger remains the atomic defense. Regression
  failed with the SQLite error before the typed preflight and passes afterward.

## Reviewer opinions checked against actual sources

- Login-source scoped verdict APPROVE. The empty LoginID concern is already
  checked by production AppServerClient.StartDeviceCodeLogin before returning
  a challenge. An arbitrary test adapter is not evidence of that production
  path failing; no duplicate service validation was added.
- A successful login with failed fence persistence must remain unusable. The
  current FAILED status reflects failed completion of the overall operation;
  the durable fence remains. Separating credential success from cleanup status
  is a future product/API choice, not grounds for relaxing the fence.
- pre_open_abort cannot replace clean_end in the literal clearance table:
  accepted reasons are constrained by schema17. No literal SQL was changed.
  A failure before any child is opened legitimately has no remaining sender.
- Optional service registries support isolated unit fixtures. Production
  Controller explicitly injects the same single registry into all services.
- Startup review initially assumed checkpoints have a revision column and
  quarantine must prohibit conservative UNKNOWN projection. Those claims
  were withdrawn after one bounded clarification with schema/table discipline,
  startup transactions, projection, event deduplication and guard sources.
- Linux lock holds the database inode as well as canonical sidecar; hardlink
  alias bypass and non-Linux no-op concerns were withdrawn. Unsupported hosts
  refuse lock acquisition. Trusted directory ownership remains the deployment
  contract, not a reason to substitute a no-op lock.

## Evidence and open gates

Fresh Windows `go test ./... -count=1` passed after these corrections:
store 54.125s, runtime 33.734s. Build, vet, diff and hygiene checks passed.
Linux ordinary tests passed on the prior integration checkpoint through
PR16 run 37639680628; its race job was still running when inspected.
The new correction needs its own exact-SHA Linux/race result after push.
E5 authority, fenced_stop clearance, trusted identity mapping and whole-range
non-author/owner T8 acceptance remain open. No live infrastructure was used.

## Thread-service review follow-up

Muse's bounded thread-source review requested changes. Local inspection found
the old zero-result path actually cleared an ambiguous intent; both service
and legacy tuple-only Store clearance regressions failed before the fix.
The service now preserves UNKNOWN/intent for zero results, counts every
returned thread without timestamp/source/model prefiltering, and visits pages
until the cursor ends or the bounded scan is incomplete. A single result must
match workspace/provider/model/effort; success and Resume check the same pin.
Legacy ClearSessionEpochThreadIntent now refuses IDs-only clearance. Real
E5/E5r remains with the full lifecycle evidence API.

Tests cover unfenced zero, unmatched older extra thread, wrong start effort
and cleanup retention. Fresh full Windows test passed after these changes:
store 52.912s, runtime 31.903s, thread 1.057s; build and vet passed.

The suggestion to release a failed-cleanup lease by TTL is rejected: time
cannot prove sender death. Production wiring shares the exact registry and
thread HTTP classification already maps identity failure separately from
runtime errors. The guest epoch has its own CODEX_HOME; an upper timestamp
filter must not hide stray threads. No deployment or identity gate was enabled.
The guest adapter's source-filtered ListThreads still requires a dedicated
unfiltered Session observation call; the general interactive UI listing keeps
its existing contract. Lifecycle service cutover remains open pending the
trusted identity and genuine sender authority integrations.

T5 head 919052c now has all four hosted CI checks passing in run 37637853471,
including race store 1237.585s and runtime 820.043s. This is evidence for T5,
not for the subsequent T6 corrections.
