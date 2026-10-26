# X5 production custody wiring

Source and fake transports only. No live access, deployment, source deletion,
credential use, publication or operational acceptance is authorized by this note.
The imported baseline is `8022c41caba4a986e5765c4e1db414b190ae5ac4`
(subject `baseline 01598fb`), not the unavailable upstream history.

## Fence changes and interface

X5 opens the production ForcedSSH start, native run projection, cancellation
observation and custody paths only when all six X1 inputs remain pinned. Start
also requires the original completed X2 creation for the same card/attempt,
worker/host/fingerprint and current RUNNING worker. Direct library starts have
no creation authority. Missing pins retain `ErrUnsupportedRunContract` and zero
launch. Terminal records require quiescence and zero live processes; settlement
additionally requires the independent durable receipt and verified bundle bytes.

The only new MCP tool is `retain_run(run_id, card_id, idempotency_key)`. It uses
the original `card:attempt:N:collect` key and existing journal-v3 `collect_run`
operation, so no new identity can escape an uncertain transfer. Only the runner
profile includes the tool. Planner/scheduler keep read-only custody access;
VM101 and the shared default tool list remain empty. `collect_run` and
`reconcile_run` never submit a transfer. `Server.TransferRun` remains fake-only.
No environment variable, manifest format, module or dependency pin changes.

Before native collect, the journal records intent and the production adapter
fsyncs a `.retain` marker. Collect is submitted once; chunks are exact windows
of at most 32 KiB, with a 64 MiB aggregate limit, a 30-second per-call and whole
chunk-transfer deadline, and a 60-second retention deadline. The native export
includes its base objects. The storage adapter verifies digest/size, safe branch
refs, complete base/result commits, descendant ancestry and strict object integrity
in a fresh bare repository without checkout, hooks, templates, network or alternates.

The disjoint X1 custody root has mode 0700; files have mode 0600. Key directories
are SHA-256-derived, bundle names are content-derived, and all member IO uses
pinned directory descriptors with no symlink following. Root identity is checked
on every operation. A root-directory flock serializes independent writers.
Exclusive staging, file fsync, atomic no-replace rename and directory fsync precede
publication; the receipt publishes last. Incomplete keys reserve their full
64 MiB allowance against a fixed 1 GiB root quota (16 attempted keys), including
failed transfers. There is no automatic pruning or reclamation. Deployment must
also supply an appropriate private durable filesystem and disk/resource limits.
Neither source tests nor fsync fault injection proves actual power-loss durability.

Native worktree leases remain unconditionally held. No lease-release command,
automatic destroy, worker reuse, VM101 lane, switching, recovery bypass or new
scheduler is introduced. Existing guarded worker cleanup and W5's fresh-worker
rule still apply before attempt 2. A test using the fake platform's destroy path
does not authorize a real destroy or establish cleanup acceptance.

## X5 review correction

The X5 fix closes the direct-library entry points: every exported `ForcedSSH`
operation, including observations, validation and custody checks, returns
`ErrUnsupportedRunContract` without native submission. `NewServer` is the
production entry. It invokes private start/cancel/retention methods with its
actual operation and lock state after durable intent; no request, run ID or
caller-provided context value is accepted as authorization. Nested server calls
use a private concrete context wrapper for the held lock, not `Context.Value`.
The private observation adapter cannot submit start, cancel or retention.

`TestX5ForgedContextRealRunner` reconstructs the review's two bypasses using the
real run-agent and fake SSH. `TestX5ExportedProductionMethodsRefuse` tests every
exported operation from an external package with forged requests, run IDs and
contexts; `TestX5ForgedContextCannotClaimServerLock` covers journal admission.
The existing X5 composition tests still exercise the authorized server path.

The config/hook cases in `TestX5HostileBundles` now descend from the recorded
base. `TestX5DescendantGitObjects` independently imports valid-ancestry bundles
containing `.git/config` or `.git/hooks/pre-commit`, plus a benign control.
`TestX5StrictObjectMutationGuard` removes strict Git object checking in a compiler
overlay and requires all four hostile cases to fail while the benign case passes.
The unrelated-history negative remains separate. F1–F7 remain source
coverage only; this correction grants no deployment or live acceptance.

## Operator hold procedure

On lost collect reply, missing/short/corrupt chunk, interrupted transfer, missing
receipt or failed write/sync, stop dependent work and preserve the original
identity. Keep the journal/witness, request pin, `.start`, `.cancel`, `.collect`,
`.collection`, `.retain`, native records/leases/source and complete independent
custody root, including pending files. Do not remove a marker, replay transfer,
invent a new key/card, initialize a journal or overwrite a receipt.

Read the original `reconcile_run(card_id, idempotency_key=...:collect)` operation.
A complete independent receipt can settle a lost acknowledgement even when the
worker is inaccessible. If the original receipt is absent or invalid, the outcome
stays UNKNOWN; partial bytes never grant release. Native collect reply loss has
no descriptor-readback verb and remains blocked. Any repair/import/cleanup needs
a separately reviewed owner-authorized procedure; X5 provides none.

For a cancelled or budget-expired run, reconcile the original cancel identity
when one was submitted. Require the W3 request-bound receipt, authoritative
cancelled state, quiescence and zero live processes. A successful cancellation is
not result custody. `retain_run`/`collect_run` returns `ErrResultUnavailable` for
a terminal cancelled or pre-launch-failed run without a collectable result,
after recording its terminal evidence. Keep the reservation and native lease;
new create/start calls remain globally blocked. An ambiguous launch stays UNKNOWN
instead. Preserve evidence and request an owner-reviewed recovery decision.
Do not synthesize an empty result, change terminal state, release a lease or
destroy a worker to make admission succeed.

## W12 failure matrix

These are source-test mappings, not completion of live F1-F7. The original
[W12 procedure](w12-first-live-path-acceptance-procedure-2026-10-22.md) remains
the owner-run operational contract; all live cells remain OPEN.

| W12 stage | Source regression evidence | Remaining live gate |
| --- | --- | --- |
| F1 lost replies | `TestX5ProductionTransferCuts` (collect, chunk, after-collect, acknowledgement); `TestX4NativeLostStartRestartAndBundle`; `TestX5DurableCrashCutsAndLostAcknowledgement`; W9 clone/config/boot/destroy cuts | Real pinned SSH, installed storage and original platform receipt readback |
| F2 restart/requeue | `TestX5ProductionTransferCuts`, `TestX5ProductionCustody`, `TestX5DurablePublicationAndRestart`, `TestX5ProductionNextAttempt`; W7 admission tests | One installed logical service, issuer inventory and generation continuity |
| F3 cancellation/budget | `TestX5ProductionCancellationAndBudget`, `TestX4NativeExitThreeNeverRelaunches`, W3 descendant/quiescence tests | Guest cgroups, authenticated cancel, no-result operator recovery |
| F4 coordinated capture/mismatch | `TestRecoveryContractJournalRestoreLimits`, W7 admission/witness tests; `TestX5EveryPinRequired`, `TestX5DurableSymlinkAndReplacement` | Coordinated native capture and proof every writer stopped |
| F5 restore | `TestRecoveryContractWorkerDisagreement`, `tests/contracts/test_recovery_manifest.py`, custody restart/byte verification tests | Full-boundary restoration and original lock freshness; no restore mechanism added |
| F6 upgrade/rollback | Existing recovery manifest format/artifact mismatch tests; native strict schema tests | Reviewed compatibility matrix and separate upgrade/rollback authorization |
| F7 resume/acceptance | W7 UNKNOWN/stale-generation refusal tests and `TestX5ProductionTransferCuts` fresh-identity refusals | Independent exact-SHA review and owner-authorized resume; no operational acceptance claimed |

`TestX5HostileBundles` covers bad digest, truncation, absent base, oversize,
non-descendant result, unsafe/extra refs and `.git` config/hook objects.
`TestX5DurableConcurrentWriters` checks one transfer effect, and
`TestX5DurableDiskFullAndQuota` checks partial-write refusal and quota holds.
Synthetic harness output is checked against replies, audit, journal and retained
custody in `TestX5ProductionCustody`; profile tests enforce the exact tool lists.

The task sandbox has untrusted filesystem ancestors and prohibits loopback
listeners. Unmodified-baseline failures are recorded separately in the delivery
handoff. The auxiliary validation overlay models trusted ancestors only and is
not part of this change: its passes are functional evidence, not proof that X1
trust succeeds in this sandbox. Raw gates, skipped checks and exact exit codes
belong to the handoff. Signing, GitHub verification, independent review, installed
authentication, resource isolation and live acceptance remain unverified.
