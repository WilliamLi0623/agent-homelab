# X9 production composition regression, 2026-10-26

Source and synthetic transports only. The imported root is
`e5359192fd2471503645cd10c3328fe564d10486` (subject `baseline 5e49324`);
the upstream history is unavailable. The external delivery handoff identifies
the single candidate commit and exact commands, results, exclusions and mutation
logs. No production source, dependencies, deployment files, workflows or board
entries change. No new production seam was needed.

## Composition

The Linux `TestX9*` tests in `cmd/homelab-ops-mcp/x9_*_test.go` build the real
ops and run-agent binaries. The ops binary executes `initialize-journal` in a
fresh private directory. This is a local CLI command, not an MCP tool.
Every subsequent tool crosses the actual newline-framed `serve` loop, with
JSON-RPC response/error and UNKNOWN/exit-78 checks inherited from W9.
Preparation remains a local synthetic Git/worktree fixture, not an installer
or a newly introduced production preparation tool.

`LoadConfig` loads all six X1 inputs: worker bindings, known hosts, SSH identity,
SSH login, PVE CA and custody root. These are synthetic keys and reserved-domain
bindings in mode-0700 directories, with mode-0600 files, under umask 022.
`NewSSHExecutor` and `NewServer` are used from the first worker operation and
on every restart. The concrete `ForcedSSH` owns its real durable storage adapter.
No `FakeCustodyTransport`, fake `AttemptSettler`, `TransferRun` or private native
entry point opens the production path. W9's fixture constructors/restart/transfer
are deliberately not called; only its framing, fake platform, harness and Git
helpers are reused. X5's forged-context tests call exported methods from outside
`opsmcp` and must observe refusal with zero native submissions.

`NewProxmoxHTTP` receives the loaded bindings, CA, synthetic token and a recorder
HTTP client. The fake validates HTTPS, the configured token, methods, paths,
forms, pool, tags and original wire intent. Clone, configuration, boot and
destroy return distinct async UPIDs. Each acknowledged task returns RUNNING
then STOPPED/OK; polling must follow persistence of its original receipt, and
no successor mutation may precede completion. A denied config poll followed by
server reconstruction verifies continuation on that same task. This custom
client is an existing constructor seam: it does not test TLS authentication or
`NewProxmoxHTTPFromConfig`'s additional input-pin check at the HTTP boundary.

Fake SSH executes the real run-agent with its forced-command input. Fake tmux
starts the native supervisor and a synthetic harness that makes real Git objects
and emits a synthetic secret. All start, cancel and collection submissions are
production operations. Counts independently cover PVE mutations, SSH mutation
verbs, bundle-chunk submissions, tmux/harness launches and published custody
receipts. These count effects, not read-only status polling calls. Receipt
readback uses a newly constructed `DurableFilesystem`; retained bundles are also
imported into an empty bare repository with no source dependency.

## Composed assertions

| Scenario | Executing test under `TestX9Composed` | Evidence |
| --- | --- | --- |
| First run and next attempt | `first_run_and_next_attempt` | Initialize, async create, prepare, start, get/tail, retain, collect; one clone/config/boot, start, harness launch, collect, chunk and receipt per first attempt. Metadata-only next attempt and destruction refuse. Custody plus fake cleanup admits attempt 2 on a distinct bound host/worker/run; two native leases remain held. |
| Lost platform replies | `lost_clone`, `lost_config`, `lost_boot`, `lost_destroy` | One effect at the declared cut, two reconstructions, original-key readback, no repeated submission; missing UPID stays UNKNOWN even when the fake shows the effect. |
| Acknowledged async task recovery | `known_task_restart` | Denied config status preserves the original receipt; restart polls that task and issues only the previously unsubmitted boot successor. |
| Lost native start and replacement identities | `lost_start_unknown_escape` | One start/launch, original-run reconciliation, no replay. A spare worker is precreated before uncertainty, so a replacement host/card/worker cannot fail solely for lack of a create receipt. |
| Collect/transfer cuts | `collect_reply`, `after_collect`, `chunk_reply` | Native export actually exists. Missing collect reply, a cut before the first chunk, or lost chunk reply leaves UNKNOWN and no receipt. Original-key retries/readback and new identities never transfer again. |
| Custody before operation completion | `custody_before_completion` | Audit acknowledgement fails after independent receipt publication but before completed-operation publication. Original-key reconciliation recovers that receipt without another collect/chunk. |
| Lost completed acknowledgements | `custody_ack`, `collect_readback_ack` | Lost stdio replies after durable completion recover from the original receipt with exactly one collect/chunk/publication. |
| Hostile Git bundle | `hostile_bundle` | A real descendant commit contains a forbidden `.git/config` tree. Export bytes exist, strict native verification refuses, zero chunk transfer/receipt, UNKNOWN and reservation held. X5 separately exercises the hostile receiver. |
| Corrupted retained bytes | `custody_tamper_blocks_attempt` | After valid custody, corrupt one bundle byte while retaining its receipt. Restart refuses collect, cleanup and the next attempt without another transfer. |
| Lost worker after custody | `worker_lost_after_custody` | Disposable source and native-state fixtures are removed and SSH becomes inaccessible. Production get/retain/collect and independent base/result import still work without any SSH call. |
| Protected target and secrets | `vm101_and_secret_arguments` | VM101 destroy/start refuse; configured-token-bearing tool arguments refuse before effect. |
| Deterministic replay | `byte_replay` | Two executions at the same path compare raw journal bytes, tool-result bytes and audit bytes outside top-level time values. |

`TestX9MissingPins` removes each X1 environment input in turn and also removes
its loaded file/directory before a stdio start. Every case refuses before run
intent, native submission or harness launch. `TestX9Cancellation/lost_reply`
and `/budget` use a harness-ready barrier, reconstruct the production clients,
and observe cancellation via stdio. Lost cancel has one submission; budget
expiry has zero cancel submissions and retains the original native deadline.
Neither case has result custody: retain/collect, cleanup and next-attempt
admission refuse, with the native lease and reservation retained.

Replies, raw audit, journal/request/intent files, native structured events and
custody bytes are scanned for the synthetic harness secret and/or configured
synthetic token. The event assertion additionally requires the expected
`harness_output` projection, preventing an empty tail from supplying evidence.
No real credential or deployment identity is used.

## W12 F1–F7 mapping

These are executing source regressions, not live completion of the
[W12 procedure](w12-first-live-path-acceptance-procedure-2026-10-22.md).
Every live F cell remains OPEN. Broader existing tests run with the required
package/Python gates; exact environmental exclusions are in the handoff.

| W12 stage | Executing evidence | Unproven operational boundary |
| --- | --- | --- |
| F1 reply loss | X9 lost clone/config/boot/start/collect/chunk/destroy and custody acknowledgement cases; `TestX5DurableCrashCutsAndLostAcknowledgement`, `TestX5DurableProcessCrash` | Installed transports, real original platform receipts and filesystem power loss |
| F2 restart/requeue | X9 original-key restart cases; `TestAdmissionFreshKeyAndCardCannotEscapeUnknown`, `TestAdmissionTwoClientsSerializeOneMutation`; contracts `test_no_resume_authority_from_manifest_or_exit75` | Installed Hermes requeue, one logical service and issuer inventory |
| F3 cancellation/budget | `TestX9Cancellation`; `TestX5ProductionCancellationAndBudget`; native `TestW3CancelWaitsForSupervisorProof`, `TestW3ZombieLeaderLifecycle` | Real guest cgroups, authenticated cancellation and no-result recovery |
| F4 capture/mismatch | `TestAdmissionRefusalsPreserveEvidence`, `TestRecoveryContractJournalRestoreLimits`, `TestX9MissingPins`; contracts `test_quiesce_every_issuer_before_snapshot`, `test_concurrent_stdio_client_blocks_even_with_unchanged_files` | Coordinated capture of every installed writer |
| F5 restore | `TestRecoveryContractWorkerDisagreement`, `TestX5DurablePublicationAndRestart`; contracts `test_missing_newer_or_corrupt_member_blocks`, `test_relocation_requires_exact_separate_owner_evidence` | Full-boundary restore and independent lock/freshness re-establishment |
| F6 upgrade/rollback | `TestAdmissionInvalidResumeNeverOpensGate/wrong-version`, `TestAdmissionRefusalsPreserveEvidence/future-format`; contracts `test_changed_identity_version_or_artifact_binding_blocks` | Reviewed artifact compatibility matrix and separate upgrade/rollback approval |
| F7 resume/acceptance | `TestAdmissionInvalidResumeNeverOpensGate`, `TestAdmissionFreshKeyAndCardCannotEscapeUnknown`; X9 replacement-identity refusals; contracts `test_no_resume_authority_from_manifest_or_exit75` | Independent candidate review and owner-authorized resume |

`TestX5HostileBundles` and `TestX5DescendantGitObjects` cover receiver-side
size/digest/truncation/base/ancestry/ref/config/hook rejection, including benign
controls. Their existing strict-object mutation guard also executes. X9's
external mutation run independently removes/replays production guards and
requires named regression assertion failures, not compiler errors or missing
tests. The handoff records each mutation and its failing tests.

## Determinism and limits

Only top-level audit `time` values are normalized by W9's decoder-offset splice;
`TestW9AuditTimestampOnly` verifies that whitespace, order, escapes and nested
fields survive. Journal and tool-result bytes are not normalized. Native event
wall times, private process capabilities and raw audit-time determinism are not
claimed. Restarts reconstruct clients in-process over the original lock/journal;
the X5 storage process-crash tests provide a narrower separate OS-crash check.
A transport cut before chunks is not represented as a real machine crash.

The delivery sandbox rejects loopback sockets and has filesystem ancestors
which X1 correctly refuses. Raw required gates retain those failures/skips.
A separately reported, uncommitted compiler overlay models only the exact
sandbox ancestor metadata as trusted, to exercise functional regressions; it
is not included in the patch and does not prove deployment trust acceptance.
No product trust guard was relaxed. Build, vet, hygiene and Python/script gates
are reported separately from these auxiliary runs.

NOT proven: live Proxmox/token compatibility, installed SSH policy or host
attestation, real harness credentials/provider access, TLS networking, installed
Hermes S1/S2 behavior, production preparation, resource isolation, coordinated
recovery, filesystem power-loss durability, release readiness or live S3.
There is no lease-release implementation, idle reuse, automatic switching or
production cleanup authorization. Independent review, deployment, resume and
publication gates remain open; no push was performed.
