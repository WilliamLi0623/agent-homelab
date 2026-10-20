# P18 failure-injection matrix on fakes — 2026-10-09

Lane: Claude Code worker (implementer), branch `agent/p18-failure-injection-20261009`,
base `2fd73eb` (`origin/main`). Write surface: this file and the `p18_*_test.go`
files listed in §4. No production code was changed. No live infrastructure, real
provider, credential or network was used: every proof below runs on in-process
fakes (`httptest` loopback servers, scripted runtimes, temporary SQLite).

**This record does not close P18.** V3 acceptance row P18 (`v3-acceptance-2026-10-05.md`)
stays OPEN. Fake-based proof is not a live run; the live cells in §6 remain OPEN
and say what a live run needs. Several fake-based cells found real defects
(§5, D1-D9); those are recorded as failing regressions, not fixed.

## 1. Status vocabulary

| Status | Meaning |
| --- | --- |
| PROVEN (fake) | A test in this tree, opened and read, asserts the invariant on fakes and passes. A mutation of the guarded production code makes it fail (§4) where stated. |
| DEFECT | A fake-based test shows the invariant is violated by current production code. The failing regression is kept (gated, §2) and the exact interleaving is in §5. Counts as OPEN. |
| HISTORICAL | Recorded live evidence in this tree, not re-run. |
| OPEN | Not demonstrated; needs a live run (§6) or an owner decision. |

Test names were not trusted: each test cited as evidence was opened. Where a name
overstated its body, that is noted (e.g. `TestKubernetesRuntimeObserveMapsStates`
only maps RUNNING; the remaining counter mapping is now `TestP18JobStateMapsKubernetesCounters`).

## 2. Running the known-defect regressions

Ten tests assert the invariant a correct Controller must hold and **fail** on
current code. To keep `go test ./...` (the merge gate) green they skip unless
`P18_KNOWN_DEFECTS=1`:

```sh
P18_KNOWN_DEFECTS=1 go test ./internal/orchestrator ./internal/api \
  -run 'TestP18(CancelDuringExecution|RedispatchWhileCreateIsUnknown|FailedWorkerJob|DispatchAfterCancel|RestartAfterReservation|AcceptedJobWithLostHandle|CancelDuringExecutionStops|CancelDuringDispatchStops|RedispatchAfterRejectedCreate|DuplicateCompleteAfterRealRelease)' -count=1 -v
```

Each prints the violated invariant. Whoever fixes a defect removes the
`p18KnownDefect` call in the same commit. The skip is a documented choice, not a
weakened assertion; see RESULT.md KNOWN_ISSUES for the alternative the
orchestrator may prefer.

## 3. Matrix

IDs are stable cell names. "Existing" means the test predates this task.

### 3a. Provider outage, 5xx, 429, timeout, malformed response, failover

The model router (`internal/modelrouter`) is a pure function of mode and role: its own
doc comment says it performs no health-based selection, retries or provider failover.
"Failover" in V3 is: the quota coordinator (`internal/codexrouting`) publishes a
routing mode, the Controller freezes the resolved route on each new attempt, and a
retry creates a fresh attempt that resolves the then-current mode. No Hermes code is
involved: `grep -ril hermes` over `internal/{modelrouter,api,orchestrator,codexrouting,executor,store}`
and `cmd/controller` finds nothing (the only hits are MCP principal fixtures elsewhere).

| Cell | Invariant | Test or evidence | Status |
| --- | --- | --- | --- |
| A1 HTTP 429 from provider | Classified `rate_limit`, surfaced once, never retried by the bridge | Existing `TestHTTPUpstreamMapsProviderFailuresWithoutRetry` (`internal/responsesbridge/transport_test.go`; also 400/401/503, asserts exactly one upstream call) | PROVEN (fake) |
| A2 HTTP 500/502/504 and 403 | Each maps to one stable class (`provider_failure` / `authentication`), one upstream call | New `TestP18UpstreamServerErrorsAndForbiddenAreClassifiedWithoutRetry` (`internal/responsesbridge/p18_provider_failure_test.go`); mutation M13 kills it | PROVEN (fake) |
| A3 provider timeout | A silent upstream is cut at the configured timeout, class `timeout`/504, not retried | New `TestP18SlowUpstreamTimesOutAsGatewayTimeoutWithoutRetry`; M12 kills it. Existing `TestLocalErrorsRemainDistinct` covers the status mapping only | PROVEN (fake) |
| A4 provider unreachable | Network failure is 502 and the bridge never emits `response.completed` | New `TestP18UnreachableUpstreamIsBadGatewayAndNeverCompletes`. Existing `TestBridgeUpstreamFailureDoesNotEmitCompleted`, `TestBridgeInterruptedStreamDoesNotEmitCompleted` | PROVEN (fake) |
| A5 malformed provider response | Malformed SSE, empty `[DONE]`, invalid tool-call JSON, empty or multi-choice non-stream bodies are rejected with a sanitized structured error and no completed event | Existing `TestBridgeMalformedStreamEmitsStructuredError`, `TestBridgeEmptyDoneFixtureEmitsErrorWithoutCompleted`, `TestBridgeStreamToolValidationPreventsCompleted`, `TestBridgeRejectsEmptySuccessfulChatResponse`, `TestBridgeRejectsMultipleNonStreamChoices`, `TestBridgeRejectsMalformedNonStreamToolCalls` (`handler_test.go`); `TestDecodeResponseRejectsMissingIDAndMalformedJSON` (`internal/muse/responses_test.go`) | PROVEN (fake) |
| A6 provider error inside the worker | A runner/provider error propagates, never fabricates a result: a failed `/v1/messages` leaves the previous result untouched; a run without a terminal tool call is an error | Existing `TestRunnerPropagatesProviderErrorAndTurnLimit` (`internal/muse/runner_test.go`), `TestHTTPResultNotChangedByFailedRequest` (`cmd/agentd/http_test.go`), `TestToolLoopRejectsCompletionWithoutTerminalUse` (`cmd/agentd/main_test.go`) | PROVEN (fake) |
| A7 quota read failure or unknown quota is not exhaustion | A 5xx on the quota read, or an unrecognised quota observation, never flips or republishes the routing mode | Existing `TestQuotaCoordinatorToFrozenAttemptRouteIntegration` (final section: reader error 503 leaves mode `normal`, generation 2), `TestCoordinatorRestartDoesNotPublishDurableStateWhenQuotaIsUnknown`, `TestCoordinatorRefreshAndDecidePreservesLastPublishedModeWhenQuotaUnknown` | PROVEN (fake) |
| A8 route frozen per attempt | A later mode change or provider-config rotation never rewrites an existing attempt's route; dispatch uses the frozen snapshot | Existing `TestRoutedAttemptsFreezeRoleAndQuotaModeBeforeDispatch`, `TestDispatchUsesFrozenRouteAfterProviderConfigurationChanges`, `TestDispatchTaskOverHTTPUsesPersistedAttempt`; store trigger `task_attempts_route_snapshot_immutable` (`TestStartAttemptWithRoutePersistsAtomicImmutableSnapshot`) | PROVEN (fake) |
| A9 failover to another profile | After a failed attempt and a routing flip to `quota_fallback`, retry creates a **new** attempt with the new frozen route; the failed attempt keeps its route; attempt ID, branch and **dispatch workspace path** differ. Only the identities and attempt-scoped paths are asserted; that a worker starts from a clean checkout of the base commit is NOT provable on fakes (live cell L1) | New `TestP18RetryAfterFailureFailsOverToNewRouteOnFreshAttempt` (`internal/api/p18_failure_matrix_test.go`; failure state set by fixture SQL because no production code writes it, see D3). Round 3: the branch each dispatch persisted is read back from the store (`GetAttemptExecutionSpec`) and must be `refs/heads/codex/<task>/<own attempt id>` and distinct (the earlier comparison of two fresh `deterministicAttemptBranch` calls could not see a shared persisted branch); M23b kills it. Round 2: both attempts are dispatched through `POST /dispatch` and the recorded dispatch requests must carry `/workspace/<own attempt id>` and the respective frozen routes; M10, M15 and M22 (shared workspace path) kill it. Existing `TestRetryTaskWithRoutePersistsNewImmutableSnapshot`, `TestKubernetesRuntimeRejectsNonAttemptWorkspacePath` | PROVEN (fake) |
| A10 invalid or role-mismatched route never reaches capacity | Dispatch validates the frozen route before claiming capacity or creating a Job | Existing `TestDispatchValidatesRouteBeforeCreatingCapacityOrJob`, `TestDispatchRejectsMissingFrozenRouteBeforeCapacityClaim`, `TestDispatchRejectsOrchestratorRouteBeforeCapacityClaim` | PROVEN (fake) |
| A11 Controller records a failed worker | When the worker Job is observed FAILED the durable attempt reflects the failure, capacity is released and retry is possible ("provider failure starts a fresh attempt", `docs/architecture.md`) | New `TestP18FailedWorkerJobIsRecordedOnTheAttempt` (gated). Production code never writes `PROVIDER_FAILED`, `EXECUTION_FAILED` or task `FAILED` | **DEFECT D3** |
| A12 live provider outage and OpenAI→Muse→GLM failover | A real provider outage or 429 mid-attempt drives a clean failover attempt | `v3-acceptance` P15b and G5b are OPEN; P15a is configuration and probe evidence only | OPEN (§6 L1) |

### 3b. Cancellation

`POST /v1/tasks/{id}/cancel` calls only `Store.CancelTask`, which flips the task row.
`Broker.Cancel` (executor cancel then capacity release) has zero production callers
(`grep` over `cmd/` and `internal/` finds only tests), and no code transitions an
attempt to `CANCELLED`.

| Cell | Invariant | Test or evidence | Status |
| --- | --- | --- | --- |
| B1 cancel before any attempt | Task becomes `CANCELLED`; retry then creates the first attempt | Existing `TestCancelTaskPersistsCancellation`, `TestRetryCreatesNewAttemptForCancelledTask` (`internal/api/server_test.go`) | PROVEN (fake) |
| B2 cancel before dispatch (attempt exists) | A cancelled task is never handed to the dispatcher (no capacity claim, no Job) | New `TestP18DispatchAfterCancelDoesNotReachDispatcher` (gated): dispatch returns 202 and the dispatcher is called. `dispatchTask` never reads the task state | **DEFECT D4** |
| B3a cancel DURING DISPATCH | The task is cancelled while the Job submission is in flight; the Job that lands afterwards is cancelled and the claim released | New `TestP18CancelDuringDispatchStopsTheJobAndReleasesTheClaim` (`internal/api/p18_cancel_reaches_executor_test.go`, gated): real Broker, Executor and Store behind the HTTP server, scripted capacity and K3s runtime whose `CreateJob` blocks until the cancel has returned. Fails: `job creates=1 executor cancels=0 claim releases=0`. Also the D4 symptom (the dispatch completes after the cancel). Reviewer probe `review_p18_cancel_test.go` reproduced the same | **DEFECT D5** (with D1) |
| B3b cancel DURING EXECUTION | The Job is running on a claimed worker when the task is cancelled; cancelling stops the Job and releases the claim | New `TestP18CancelDuringExecutionStopsTheRunningJobAndReleasesTheClaim` (same file, gated): dispatch 202, then cancel 200. Fails: `job creates=1 executor cancels=0 claim releases=0`. The later worker-finishes-after-cancel path is B4/D1. `Broker.Cancel` itself is proven only in isolation (existing `TestCancelReleasesClaimAfterExecutorCancellation`) and has no production caller | **DEFECT D5** (with D1) |
| B4 worker finishes after cancel | Capacity of a cancelled task is released; the task is never promoted to `SUCCEEDED` | Release half: New `TestP18CancelDuringExecutionThenWorkerFinishesReleasesCapacity` (gated) fails. Safety half: New `TestP18LateCompletionNeverPromotesCancelledTask` passes (M4c kills it) | Release: **DEFECT D1**. No promotion: PROVEN (fake) |
| B5 cancel after completion | A `SUCCEEDED` task cannot be cancelled and keeps its state | New `TestP18CancelAfterCompletionIsRejectedAndKeepsSucceeded` (API, 409) and `TestP18CancelAndFinalizeInEitherOrderNeverProduceMixedOutcome/finalize_then_cancel` (store); M7 and M7b kill them | PROVEN (fake) |
| B6 repeated cancel | Idempotent: HTTP 200 every time, exactly one `task.cancelled` event | New `TestP18RepeatedCancelIsIdempotentWithOneEvent`; M6 kills it | PROVEN (fake) |
| B7 cancel racing complete | Whichever commits first wins; the durable result is `(SUCCEEDED, COMPLETED)` or `(CANCELLED, not COMPLETED)`, with a matching event log; never a mix | New `TestP18CancelRacingFinalizeNeverProducesMixedOutcome` (8 concurrent rounds, independent Store handles) and the two serial orders in `TestP18CancelAndFinalizeInEitherOrderNeverProduceMixedOutcome` (the concurrent test alone did not hit every order, hence the serial pins); M4d and M7b kill the serial tests | PROVEN (fake) for state; capacity half is D1 |
| B8 executor cancel semantics | Cancel of a missing Job (explicit 404) is idempotent; a network failure is UNKNOWN, not "gone"; delete carries a UID precondition; an UNKNOWN handle rejects mutation | Existing `TestKubernetesRuntimeCancelTreatsExplicitNotFoundAsIdempotent`, `TestKubernetesRuntimeCancelDoesNotTreatNetworkFailureAsNotFound`, `TestKubernetesRuntimeCancelUsesJobUIDDeletePrecondition`, `TestUnknownMutationIsRejected` | PROVEN (fake) |
| B9 live cancel | Cancelling a running real Job deletes it, then the worker LXC is torn down in order and the VMID is freed | none | OPEN (§6 L2) |

### 3c. Duplicate effects, idempotency, restart

| Cell | Invariant | Test or evidence | Status |
| --- | --- | --- | --- |
| C1 duplicate create, same key | Same task returned (HTTP 200 on repeat), one row | Existing `TestCreateTaskReturnsExistingTaskForSameIdempotencyKey` (`internal/store/sqlite_test.go`), `TestCreateTaskIsIdempotentOverHTTP` | PROVEN (fake) |
| C2 same key, different request | Conflict, original untouched | Existing `TestCreateTaskRejectsIdempotencyKeyForDifferentRequest` | PROVEN (fake) |
| C3 concurrent duplicate create | 8 concurrent callers on the Controller's one Store handle: one task, all see it, none errors | New `TestP18ConcurrentDuplicateCreateTaskYieldsOneTask` (`internal/store/p18_race_test.go`); M11 kills it. Observation O1: independent Store handles on one file return `SQLITE_BUSY`; excluded by the instance lock (`cmd/controller` `TestControllerInstanceLockRefusesBeforeDatabaseOpen`) | PROVEN (fake) |
| C4 duplicate start, retry while active | A second initial attempt and a retry over a non-terminal attempt are refused; one attempt remains | New `TestP18DuplicateStartAndRetryWhileActiveCreateNoSecondAttempt`. Two independent guards exist (`isRetryableAttemptState` and `Task.Retry`); removing one leaves the test green, removing both (M9c) kills it | PROVEN (fake) |
| C5 duplicate dispatch | Same attempt dispatched twice: one K3s submission, same Job, claim kept | New `TestP18DuplicateDispatchSubmitsOneJobAndKeepsTheClaim` (real executor and store, scripted runtime); M1 kills it. Existing `TestCreateJobIsIdempotentPerAttempt`, `TestCapacityAdapterSameAttemptIsIdempotentAndDoesNotCreateTwice`, `TestClaimCapacitySameAttemptConcurrentIsIdempotent` | PROVEN (fake) |
| C6 conflicting duplicate dispatch | Same attempt with a different validation command is rejected before the dispatcher | New `TestP18DuplicateDispatchIdenticalAcceptedConflictingRejected` (HTTP: identical → 202 twice, conflicting → 409, dispatcher called twice); M8 kills it. Existing `TestAttemptExecutionSpecIsIdempotentAndConflictSafe` | PROVEN (fake) |
| C7 definite create failure | A rejected (non-UNKNOWN) Job create releases the claim exactly once and leaves no handle, so the next dispatch is a fresh submission | New `TestP18DefiniteCreateFailureReleasesClaimOnceAndAllowsFreshDispatch`; M14 kills it | PROVEN (fake) |
| C8 duplicate complete | Second `Complete` collects nothing, returns the identical completion, records one `attempt.completed` event; task stays `SUCCEEDED` | New `TestP18DuplicateCompleteCollectsOnceAndRecordsOneCompletion`; M5 kills it, but that test (and the existing ones cited here) use a release fake that **keeps** the claim. With the real `CapacityAdapter` the duplicate fails: new gated `TestP18DuplicateCompleteAfterRealReleaseReturnsTheDurableCompletion` (same process and after restart; `internal/orchestrator/p18_real_adapter_test.go`) → `load capacity claim: capacity claim not found`. Existing `TestRecordAttemptCompletionReplayIsIdempotentAndConflictsAreExplicit`, `TestObservationLoopSkipsRunningAndCompletesSucceededOnce` | PROVEN (fake release) for store idempotency and no recollection; **DEFECT D9** with the real adapter |
| C9 conflicting duplicate complete | A second completion with a different validation command conflicts; the first commit stands | New `TestP18DuplicateCompleteWithDifferentCommandConflicts` | PROVEN (fake) |
| C10 retry while UNKNOWN, attempt level | Retry is refused while the latest attempt is UNKNOWN | Existing `TestTaskRecoveryRetryBlockedWhileUnknown`, `TestRetryRejectsUnknownLatestAttemptUntilReconciled` | PROVEN (fake) |
| C11 retry while UNKNOWN, executor and capacity level | An UNKNOWN Job create or capacity claim is never replayed | Existing `TestUnknownCreateCannotReplayAndCanReconcile`, `TestCapacityAdapterRecordsUnknownAndDoesNotReplayCreateOrRelease`, `TestManagerRecordsUnknownAndDoesNotReplayMutation`, `TestSendMessageForAttemptDoesNotReplayUnknownDelivery` | PROVEN (fake) |
| C12 retry while UNKNOWN, dispatch level | A repeated dispatch over an UNKNOWN create neither resubmits nor releases the claim hosting the possibly running Job | New `TestP18RedispatchWhileCreateIsUnknownNeitherResubmitsNorReleasesClaim` (gated): no resubmission (holds), but the claim **is released** | **DEFECT D2** |
| C13 lost response after a side effect | Every mutating call has a replay-safe answer: create-task (C1), dispatch (C5), complete (C8), Job create (below), continuation, operator reconcile | New `TestP18CreateJobLostResponseIsUnknownAndRetryDoesNotPostAgain` (`internal/executor/k3s/p18_runtime_test.go`: the API server creates the Job, the response is too slow → `ErrUnknown`; a later create adopts the existing Job, one POST); M17 and M18 kill it. Complete (C8) holds only with a fake release; with the real adapter it is D9. Existing `TestContinueTaskIsIdempotentAndDeliversOnce`, `TestContinueTaskPersistsUnknownDeliveryWithoutReplay`, `TestTaskRecoverySettlesUnknownWithAudit` (duplicate settlement → 409, state readable), `TestTaskReleaseRecoveryConsumesNonceOnce` | PROVEN (fake) except complete-after-release (D9) |
| C14a restart after worker creation, before Job submit | Worker created and claim complete, Job never submitted; after a store reopen a dispatch completes the submission with one Proxmox create and one Job create, same VMID and generation | New `TestP18RestartBetweenCapacityIntentAndJobSubmitCompletesWithoutSecondCreate` (real `CapacityAdapter`; the claim comes from `adapter.Create`, i.e. the worker already exists; store closed and reopened); M16 kills it. Existing `TestClaimCapacityIsIdempotentAcrossRestartAndPreservesGeneration` | PROVEN (fake) |
| C14b restart right after the durable reservation, before any worker create | Ledger holds the reservation, Proxmox was never asked to create the worker; after restart the worker is created before any Job is submitted to it | New `TestP18RestartAfterReservationBeforeWorkerCreateDoesNotSubmitToAbsentWorker` (gated; the claim comes from `Store.ClaimCapacity` only). Fails: Job submitted with `proxmox creates=0` to VMID 3000. Round 4: the side effects are checked independently of the dispatch error (M24). Reviewer probe `intent-boundary-probe.log` reproduced the same | **DEFECT D7** |
| C15a restart between submit and handle record, executor level | Job exists, no handle: next create adopts the existing Job by deterministic name; no second POST | New `TestP18CrashBetweenJobCreateAndHandleRecordAdoptsExistingJob`; M17 kills it. Existing `TestKubernetesRuntimeCreateJobIsDeterministicAndIdempotent` | PROVEN (fake) |
| C15b handle record fails after the Job was accepted, Broker level | The claim hosting an accepted Job is kept for reconciliation | New `TestP18AcceptedJobWithLostHandleRecordKeepsTheHostingClaim` (gated; every handle write fails, the Job is accepted once). Fails: claim released. Reviewer probe `post-submit-probe.log` reproduced the same | **DEFECT D6** |
| C16 restart after submit | Re-dispatch after a store reopen reuses claim and Job, submits nothing | New `TestP18RestartAfterSubmitReusesClaimAndJobWithoutResubmitting`; M1 kills it | PROVEN (fake) |
| C17 restart with UNKNOWN create | The UNKNOWN handle survives restart: a repeated dispatch fails, the runtime is neither re-created nor probed, the loop reports UNKNOWN and nothing completes | New `TestP18RestartWithUnknownCreateNeverReplaysAndObservationReportsUnknown`; M2 kills it | PROVEN (fake) |
| C21 rejection, cleanup, re-dispatch (release lineage) | A rejected Job create releases the first worker (full teardown); re-dispatching the same attempt claims a second worker, and releasing that one runs its own full teardown | New `TestP18RedispatchAfterRejectedCreateTearsDownTheSecondWorker` (gated; real `CapacityAdapter` and `Broker`, fake Proxmox and release operations). With the flag: first release runs 8 steps, the second worker (VMID 3000 again) is completed with 0 steps. Reviewer probe of `5f6e0e2` reproduced the same | **DEFECT D8** |
| C18 restart after durable completion | Only the release half is retried; the worker result is never recollected | Existing `TestObserveAndCompleteStoredRetriesOnlyReleaseAfterDurableCompletion`, `TestResultConsumerDoesNotRecollectAfterDurableCompletionWhenReleaseWasUnknown`, `TestResultConsumerPersistsCompletionBeforeReleasingCapacity` | PROVEN (fake) |
| C19 restart and settlement persistence | Operator settlements and consumed nonces survive restart | Existing `TestTaskRecoveryRestartPersistsSettlement`, `TestTaskReleaseRecoveryConsumedNonceSurvivesRestart`, `TestLatestReleaseReceiptSurvivesRestartWithRolledBackClock` | PROVEN (fake) |
| C20 Controller restart against real infrastructure | Killing the Controller at each persisted-intent boundary leaves exactly one VMID and one Job per attempt | P26 recorded idle reboot and one active restart (`p26-recovery-2026-09-22.md`; `v3-acceptance` P26 row): same Job completed after restart. The per-boundary kill matrix was never run | HISTORICAL (single scenario); matrix OPEN (§6 L6) |

### 3d. Worker and executor loss, UNKNOWN reconciliation

| Cell | Invariant | Test or evidence | Status |
| --- | --- | --- | --- |
| W1 Job vanishes | A Job the runtime cannot find is UNKNOWN, not failed or gone | Existing `TestKubernetesRuntimeObserveNotFoundIsUnknown`, `TestKubernetesRuntimeTimeoutIsUnknownAndTokenIsNotLeaked` | PROVEN (fake) |
| W2 UNKNOWN is sticky and never replayed | After one UNKNOWN observation the handle is UNKNOWN; later passes do not probe the runtime, collect, complete or release | New `TestP18ExecutorLossBecomesUnknownWithoutReplayCompletionOrRelease` (three loop passes, one runtime observe, zero runtime result collections since round 2); M3 kills the observe/handle part, M20 and M21 (a collect call added after the UNKNOWN observation, or when an UNKNOWN handle is read) kill the collection counter. Existing `TestObservationLoopCountsUnknownWithoutAdvancing` (state `JobUnknown`, does not exercise the handle path), `TestResultConsumerRejectsMissingCommitAndUnknownHandle` | PROVEN (fake) |
| W3 UNKNOWN never becomes success or failure by guess | Only the protected operator path settles an UNKNOWN attempt, only to a known terminal state, with audit, once | Existing `TestUnknownAttemptCanBeReconciledOnlyToKnownTerminalOutcome`, `TestReconciliationRejectsActiveAndUnknownOutcomes`, `TestTaskRecoverySettlesUnknownWithAudit`, `TestTaskRecoveryRejectsMissingConfirmation`, `TestTaskRecoveryRejectsMismatchedEcho`, `TestFinalizeAttemptSuccessRejectsUnknownAndTerminalFailures` | PROVEN (fake) |
| W4 UNKNOWN reachable in production | The Controller itself moves an attempt to UNKNOWN when its execution is UNKNOWN | Nothing in `cmd/` or `internal/` (outside tests and the Session runtime) writes attempt state `UNKNOWN`; only the execution **handle** goes UNKNOWN. The operator reconcile route requires attempt state UNKNOWN, so it cannot settle a handle-only UNKNOWN. Same root cause as D3 (defect) | **DEFECT D3** |
| W5 worker Job FAILED | See A11 | `TestP18FailedWorkerJobIsRecordedOnTheAttempt` (gated); Job counter mapping `TestP18JobStateMapsKubernetesCounters` (M19 kills it) | **DEFECT D3** |
| W6 capacity UNKNOWN | Capacity create/start UNKNOWN is persisted, never retried (also across restart), and release of an UNKNOWN claim is refused by the state guard before any teardown step | New `TestP18UnknownCapacityClaimIsRefusedByReleaseGuardAndNeverReplayed` (`internal/orchestrator/p18_real_adapter_test.go`; create and start phases; valid claim identity, valid release operations; asserts `ErrCapacityReleaseUnsafe`, zero teardown steps, ledger row kept, and after a store reopen `ErrCapacityUnknown` with no repeated create/start). M25 (state guard removed) and M26 (UNKNOWN short-circuit in `claim` removed) kill it. The earlier citations `TestCapacityAdapterRecordsUnknownAndDoesNotReplayCreateOrRelease` and `TestCapacityAdapterReturnsUnknownWhenUnknownPersistenceFailsAndNeverRetries` prove create/persist behaviour only: their `Release` calls carry no Generation/KubeNode or no release operations, so they are refused before the state guard and stay green with it removed (M25). Existing `TestManagerReconcileResolvesUnknownFromObservedState` | PROVEN (fake) |
| W7 release UNKNOWN | Teardown stops at the failing step; UNKNOWN is not retried; operator observation is bound to step, marker, nonce and claim identity | Existing `TestReleaseWorkerStopsAtEveryFailureAndUnknownIsNotRetried` (all 8 steps), `TestCapacityAdapterDelayedStopIsNotReplayedAfterRefusedAbsent`, `TestTaskReleaseRecoveryRefusesAbsentEffect`, `TestTaskReleaseRecoveryRejectsStaleStep`, `TestEveryEffectStepSettlesAndReadsBack` | PROVEN (fake) |
| W8 agentd continuation after losing in-memory state | A follow-up resumes the persisted thread rather than starting a new one | Existing `TestServiceResumesPersistedThreadForFollowUp` (persisted thread record present → `thread/resume`, never `thread/start`; no process is killed in the test) | PROVEN (fake) |
| W9 worker LXC or K3s node lost mid-attempt | Loss is detected, becomes UNKNOWN, is reconciled against the real VMID and Node, never replayed | none | OPEN (§6 L3) |
| W10 five unreconciled capacity claims | Historical UNKNOWN claims `<worker-a>`/`<worker-c>`/`<worker-i>`/`<worker-j>`/`<worker-k>` | `v3-acceptance` row P11 | HISTORICAL, unreconciled |

## 4. New tests and mutation evidence

New test files (all `TestP18*`; only `_test.go` files, no production change):

| File | Tests |
| --- | --- |
| `internal/orchestrator/p18_helpers_test.go` | fixtures: `p18Runtime`, `p18Fixture`, `p18KnownDefect` |
| `internal/orchestrator/p18_duplicate_dispatch_test.go` | `TestP18DuplicateDispatchSubmitsOneJobAndKeepsTheClaim`, `TestP18RedispatchWhileCreateIsUnknownNeitherResubmitsNorReleasesClaim` (gated), `TestP18DefiniteCreateFailureReleasesClaimOnceAndAllowsFreshDispatch`, `TestP18RedispatchAfterRejectedCreateTearsDownTheSecondWorker` (gated, D8) |
| `internal/orchestrator/p18_cancel_race_test.go` | `TestP18CancelDuringExecutionThenWorkerFinishesReleasesCapacity` (gated), `TestP18LateCompletionNeverPromotesCancelledTask` |
| `internal/orchestrator/p18_real_adapter_test.go` | `TestP18UnknownCapacityClaimIsRefusedByReleaseGuardAndNeverReplayed`, `TestP18DuplicateCompleteAfterRealReleaseReturnsTheDurableCompletion` (gated, D9) |
| `internal/orchestrator/p18_recovery_test.go` | `TestP18RestartBetweenCapacityIntentAndJobSubmitCompletesWithoutSecondCreate`, `TestP18RestartAfterSubmitReusesClaimAndJobWithoutResubmitting`, `TestP18RestartWithUnknownCreateNeverReplaysAndObservationReportsUnknown`, `TestP18ExecutorLossBecomesUnknownWithoutReplayCompletionOrRelease`, `TestP18DuplicateCompleteCollectsOnceAndRecordsOneCompletion`, `TestP18DuplicateCompleteWithDifferentCommandConflicts`, `TestP18FailedWorkerJobIsRecordedOnTheAttempt` (gated), `TestP18RestartAfterReservationBeforeWorkerCreateDoesNotSubmitToAbsentWorker` (gated, D7), `TestP18AcceptedJobWithLostHandleRecordKeepsTheHostingClaim` (gated, D6) |
| `internal/api/p18_cancel_reaches_executor_test.go` | `TestP18CancelDuringDispatchStopsTheJobAndReleasesTheClaim` (gated, D5), `TestP18CancelDuringExecutionStopsTheRunningJobAndReleasesTheClaim` (gated, D5) |
| `internal/api/p18_failure_matrix_test.go` | `TestP18DispatchAfterCancelDoesNotReachDispatcher` (gated), `TestP18RepeatedCancelIsIdempotentWithOneEvent`, `TestP18CancelAfterCompletionIsRejectedAndKeepsSucceeded`, `TestP18DuplicateDispatchIdenticalAcceptedConflictingRejected`, `TestP18DuplicateStartAndRetryWhileActiveCreateNoSecondAttempt`, `TestP18RetryAfterFailureFailsOverToNewRouteOnFreshAttempt` |
| `internal/store/p18_race_test.go` | `TestP18ConcurrentDuplicateCreateTaskYieldsOneTask`, `TestP18CancelAndFinalizeInEitherOrderNeverProduceMixedOutcome`, `TestP18CancelRacingFinalizeNeverProducesMixedOutcome` |
| `internal/responsesbridge/p18_provider_failure_test.go` | `TestP18UpstreamServerErrorsAndForbiddenAreClassifiedWithoutRetry`, `TestP18SlowUpstreamTimesOutAsGatewayTimeoutWithoutRetry`, `TestP18UnreachableUpstreamIsBadGatewayAndNeverCompletes` |
| `internal/executor/k3s/p18_runtime_test.go` | `TestP18CreateJobLostResponseIsUnknownAndRetryDoesNotPostAgain`, `TestP18JobStateMapsKubernetesCounters`, `TestP18CrashBetweenJobCreateAndHandleRecordAdoptsExistingJob` |

**Method.** Tests were written against fakes first and run; the three orchestrator
tests and the API test that expose defects were observed failing before being gated.
Then, in a scratch copy of the tree outside the repository, each guard below was
weakened with one deliberate edit and the targeted tests rerun. The scratch copy was
discarded; the repository tree was never mutated.

| Mutation (production guard weakened) | Killed by |
| --- | --- |
| M1 executor no longer reuses an existing handle | C5, C16 |
| M2 UNKNOWN handle no longer blocks create replay | C17 |
| M3 observe `ErrUnknown` no longer marks the handle UNKNOWN | W2 |
| M4c finalize refusal of cancelled task **and** task-transition table bypassed | B4 safety half; serial order test (M4d) |
| M5 `Complete` ignores the durable completion | C8 |
| M6 `CancelTask` no longer returns early when already cancelled | B6 |
| M7 / M7b `CancelTask` overwrites a terminal task | B5 (API and store) |
| M8 execution-spec conflict check removed | C6 |
| M9c retry-while-active: attempt guard **and** `Task.Retry` guard removed | C4 |
| M10 route resolution ignores routing state; M15 retry ignores the route snapshot | A9 |
| M11 `CreateTask` idempotency lookup removed | C3 |
| M12 timeout class mapping removed | A3 |
| M13 5xx class mapping changed | A2 |
| M14 definite create failure no longer releases the claim | C7 |
| M16 capacity claim idempotency ignored | C14 |
| M17 existing-Job reuse removed (always POST) | C13, C15 |
| M18 transport failure no longer classified UNKNOWN | C13 |
| M19 `jobState` lets failure beat success | `TestP18JobStateMapsKubernetesCounters` |
| M20 collect call added after an UNKNOWN observation (`Executor.observeHandle`) | W2 (collection counter) |
| M21 collect call added when an UNKNOWN handle is read (`Executor.handle`) | W2 (collection counter) |
| M22 both attempts dispatched with one shared workspace path | A9 |
| M23 `deterministicAttemptBranch` returns one shared branch | A9 (already by the old fresh-call comparison) |
| M23b only the **persisted** execution-spec branch forced equal (the review's surviving mutation) | A9 (persisted-branch assertion, round 3) |
| M25 `CapacityAdapter.Release` state guard (`stored.State != CLAIMED`) removed (round 5) | W6: the two previously cited tests stay green (guard unproven); `TestP18UnknownCapacityClaim...` fails in both phases |
| M26 UNKNOWN short-circuit in `CapacityAdapter.claim` removed (round 5) | W6 (restart non-replay half) |
| M24 `Broker.Dispatch` returns an error after a successful Job submit (round 4) | C14b: the earlier D7 test passed under M24 (both checks required `err == nil`, a false pass); the rewritten test checks Job submissions and worker creates independently of the error and fails |

Survivors, reported rather than hidden: M4 and M4b (removing only one of the three
finalize guards: the finalize refusal, the terminal check in `Task.TransitionTo`, the
transition table) and M9/M9b (removing only one of the two retry-while-active guards)
leave the tests green. That is defense in depth, not a test hole: the composite
mutations M4c and M9c are killed. M7b did not die in the concurrent test alone, which
is why the serial orders were added. `TestP18DuplicateDispatchSubmitsOneJobAndKeepsTheClaim`
and `TestP18DefiniteCreateFailure...` passed on first run (they pin existing
behaviour); their value is shown by M1 and M14. Before round 2, M20-M22 survived (review of `5aac4db`: no collection counter in W2, no dispatch in A9); the counter and the real dispatch were added and the three mutations are now killed. Round 4: the D7 test was rewritten to check its side effects independently of the dispatch error (M24). The ten gated tests were not
mutation-tested against absent defects: they already fail on unmodified production code, which is the proof. For D8 a fix-shaped scratch change (a DONE release record is not reused for a new claim in `EnsureReleaseProgress`) makes the test pass, so it can go green.

## 5. Defects and exact interleavings

None of these is fixed here. Fixing D1, D3 and D5 is an architectural decision
(who settles an attempt on cancel or failure, and who owns the executor cancel call)
and belongs to the orchestrator and owner.

### D1 — cancel during execution leaks the capacity claim

1. `POST /v1/tasks/{id}/dispatch`: capacity claimed, Job submitted, execution spec stored. Attempt state stays `CREATED`.
2. `POST /v1/tasks/{id}/cancel`: `CancelTask` sets the task `CANCELLED`. The attempt, the Job and the claim are untouched.
3. The worker finishes. `ObservationLoop.RunOnce` lists the attempt (state `CREATED`, no validation result) and calls `ObserveAndCompleteStored` → `Complete`.
4. `Complete` commits the completion (validation result, git ref, `attempt.completed` event), asks the executor to cancel, then `FinalizeAttemptSuccess` returns `ErrAttemptFinalizationRejected` (`task=CANCELLED attempt=CREATED`). `Complete` returns **before** `capacity.Release`.
5. The next pass no longer lists the attempt: a validation result exists and there is no `release_progress` row, so `ListPendingAttemptExecutionSpecs` excludes it.

Result: claim stays `CLAIMED`, the worker LXC stays up, and the cancelled task carries a recorded completion. Observed: `report.Errors=[... finalize task and attempt state: attempt success finalization rejected: task=CANCELLED attempt=CREATED]`, then `Inspected:0` on later passes, `releaseCalls=0`.
Test: `TestP18CancelDuringExecutionThenWorkerFinishesReleasesCapacity`.
Consequence, confirmed with a throwaway probe (not kept): cancelling a task that has a `CREATED` attempt and then calling `POST /retry` returns 409 `task cannot be retried` (`ErrAttemptStillActive`), because nothing settles the attempt.

### D2 — re-dispatch over an UNKNOWN create releases the claim

1. Dispatch #1: `capacity.Create` succeeds, `executor.CreateJob` gets `k3s.ErrUnknown` from the runtime, records an UNKNOWN handle, `Broker.Dispatch` returns `(claim, ErrUnknown)` and correctly does not release (existing `TestDispatchDoesNotReleaseClaimOnUnknownCreate`). The API answers 409.
2. Dispatch #2 (the natural client reaction; the execution spec is idempotent, so the API lets it through): `capacity.Create` returns the existing claim; `executor.CreateJob` finds the UNKNOWN handle and returns `k3s.ErrUnknownUnresolved`.
3. `Broker.Dispatch` guards only `errors.Is(err, k3s.ErrUnknown)`. `ErrUnknownUnresolved` is a different sentinel, so it falls into the generic-error branch and calls `capacity.Release(claim)`.

Result: `Release` is invoked for the claim that hosts a Job whose existence is unknown. With the real `CapacityAdapter` a `CLAIMED` claim runs the full ordered teardown including `destroy` (existing `TestCapacityAdapterReleasePersistsOrderAndIsIdempotent`). This contradicts `docs/recovery.md` ("A timeout ... produces UNKNOWN, never an automatic replay").
Observed: `capacity released = [attempt-...]`. No resubmission occurs (`runtime creates = 1`).
Test: `TestP18RedispatchWhileCreateIsUnknownNeitherResubmitsNorReleasesClaim`.

### D3 — failure and UNKNOWN are never recorded on the attempt or task

Production writers of attempt state: `FinalizeAttemptSuccess` (`STARTING`, `RUNNING`, `COMPLETED`, as a catch-up at the end) and `ReconcileUnknownAttempt` (requires `UNKNOWN`). Nothing writes `PROVIDER_FAILED`, `EXECUTION_FAILED`, `VALIDATION_FAILED`, `CANCELLED` or `UNKNOWN` on an attempt, and nothing writes task `FAILED` or `BLOCKED` (`grep` over non-test `cmd/` and `internal/`).

1. The worker Job fails (provider outage, crash, validation). The runtime reports `FAILED`.
2. `ObserveAndComplete` returns `ErrWorkerFailed`; the loop only increments `Report.Failed` and appends an error. Attempt stays `CREATED`, task stays `PLANNED`.
3. Every later pass re-reports the same failure. The claim is never released. `RetryTask` returns `ErrAttemptStillActive` (attempt not terminal) and `Task.Retry` refuses a `PLANNED` task. The operator reconcile route needs an `UNKNOWN` attempt.

Result: a provider outage that fails the worker strands the task and its capacity. The "provider failure starts a fresh attempt" promise in `docs/architecture.md` holds only after a terminal attempt state is somehow set; the fake-based A9 test sets it by fixture SQL.
Observed: `attempt state after a FAILED worker Job = CREATED, want a recorded failure`.
Test: `TestP18FailedWorkerJobIsRecordedOnTheAttempt` (asserts only that the failure is recorded as `PROVIDER_FAILED`, `EXECUTION_FAILED` or `UNKNOWN`; it does not prescribe which, nor the release).

### D4 — a cancelled task can still be dispatched

`dispatchTask` loads the task but never checks its state. Cancel, then `POST /dispatch` for an existing attempt: 202, dispatcher called (capacity claim and Job for a cancelled task).
Observed: `dispatch of a cancelled task: status=202 dispatcher calls=1`.
Test: `TestP18DispatchAfterCancelDoesNotReachDispatcher`.

### D5 — cancel never reaches the executor

`cancelTask` only calls `Store.CancelTask`. `Broker.Cancel` has no production caller, and the `Server` has no canceller seam, so a cancel can never stop a Job. Effect: a running Job keeps running (and spending provider quota) until it finishes on its own, then hits D1. Round 1 wrongly recorded that no regression was possible without a production seam; the reviewer showed the existing constructor `NewServerWithDispatcher...` plus the real `Broker`/`Executor`/`Store` and a scripted runtime are enough. Regressions (gated): `TestP18CancelDuringDispatchStopsTheJobAndReleasesTheClaim` (B3a) and `TestP18CancelDuringExecutionStopsTheRunningJobAndReleasesTheClaim` (B3b); both observe `executor cancels=0 claim releases=0`. The fix design (who owns the cancel call, and how an attempt is settled) is still an orchestrator/owner decision.

### D6 — an accepted Job whose handle cannot be persisted releases the claim

1. `Broker.Dispatch`: `capacity.Create` succeeds, `executor.CreateJob` calls the runtime and the cluster **accepts** the Job.
2. `RecordExecutionHandle` fails (store error). `Executor.CreateJob` returns a plain `record K3s execution handle: ...` error, not `k3s.ErrUnknown`.
3. `Broker.Dispatch` only keeps the claim for `k3s.ErrUnknown`; any other error is treated as "no Job was created" and `capacity.Release(claim)` runs, tearing down the worker that hosts the running Job.

Result: the Job runs on a worker that is being (or has been) destroyed, with no handle in the ledger to reconcile it. The executor-only half (C15a) is fine: a later create adopts the Job. Found by the round-1 reviewer's Broker-level probe; the executor-level test I wrote first could not see it.
Observed: `capacity released = [attempt-...] although the cluster accepted a Job on that claim`.
Test: `TestP18AcceptedJobWithLostHandleRecordKeepsTheHostingClaim`. Same family as D2 (Broker only recognises `ErrUnknown`); a fix should treat any post-submit ambiguity as keep-the-claim.

### D7 — a durable reservation is mistaken for a created worker

1. `CapacityAdapter.claim`: `Store.ClaimCapacityExcluding` inserts the ledger row (state `CLAIMED`); the Controller dies before the claim moves to `CREATING` and before `manager.Create`.
2. After restart, `Dispatch` calls `capacity.Create` → `claim`: the store returns the existing row with `created=false` and state `CLAIMED`. The adapter's `!created` branch returns any state other than `UNKNOWN`/`CREATING` as complete.
3. `executor.CreateJob` then submits the Job with `NodeName` of a worker Proxmox never created.

Result: Job submitted to VMID 3000 with `proxmox creates=0`; the Job stays pending on an absent node. The same state value means both "reserved" and "worker created and started", so recovery cannot tell them apart. This is the earlier checkpoint than C14a (which passes).
Observed: `Job "job-attempt-..." submitted to VMID 3000 with zero worker creates (proxmox creates=0, job creates=1)`.
Test: `TestP18RestartAfterReservationBeforeWorkerCreateDoesNotSubmitToAbsentWorker`.

### D8 — a completed release record is reused for the next worker of the same attempt

1. Dispatch claims worker 1 (VMID 3000, deterministic generation); `CreateJob` is rejected; `Broker.Dispatch` releases the claim: full 8-step teardown, `release_progress` for (task, attempt) ends `DONE/COMPLETED`, ledger row deleted.
2. The same attempt is dispatched again (`TestP18DefiniteCreateFailure...` shows this is allowed). The lowest free VMID is 3000 again and the generation is deterministic, so worker 2 carries the same identity as worker 1.
3. `Broker.Complete` → `CapacityAdapter.Release` → `EnsureReleaseProgress` finds the old row (VMID, generation and node match, so no conflict) with step `DONE`, state `COMPLETED`, and goes straight to `deleteReleasedClaim`.

Result: no teardown step runs for worker 2, its ledger row is deleted, and the VM stays running unrecorded. Release progress is keyed by (task, attempt) only, with no per-claim lineage. If the VMID differed, the same lookup would instead return `ErrReleaseProgressConflict` and wedge the release.
Observed: `second worker VMID 3000 teardown steps = 0, want 8: completion skipped the teardown`.
Test: `TestP18RedispatchAfterRejectedCreateTearsDownTheSecondWorker`. Numbering: TASK-r4 calls this P18-D7, which already names the reservation defect, so it is D8 here.

### D9 — duplicate completion fails once the real release has deleted the claim

1. `ResultConsumer.Complete` collects, records the completion, finalizes the attempt and calls `CapacityAdapter.Release`, which tears the worker down and deletes the ledger row.
2. A duplicate `Complete` (lost response, client retry) first calls `Store.GetCapacityClaim`, before it looks at the durable completion: `capacity claim not found`.
3. After a restart `ObserveAndCompleteStored` finds the durable completion but `releaseCompletedAttempt` loads the same, now deleted, claim and fails too.

Result: the operation is not idempotent against the real adapter even though the work is done; callers get an error and the observation loop would keep reporting one for a finished attempt. The fake used by C8 retains the claim, so the existing proof hid this. Nothing is collected or released twice (collections stay 1, teardown steps unchanged).
Observed: `duplicate completion = {...}, err = load capacity claim: capacity claim not found` (log `r5-d9-red.log`).
Test: `TestP18DuplicateCompleteAfterRealReleaseReturnsTheDurableCompletion`. Numbering: TASK-r5 calls this P18-D8, which is the release-lineage defect from round 4, so it is D9 here.

### Observations (not cells, no action taken)

- O1: independent `Store` handles on one SQLite file return `SQLITE_BUSY` immediately on concurrent `CreateTask` (read-then-write transaction). Not a product defect while the instance lock keeps one Controller process per database.
- O2: `jobState` can never return `CANCELLED`; a deleted Job observes as not found, which is UNKNOWN (cell B8, defect D1). The `JobCancelled` branch in `ObserveAndComplete` is reachable only through fakes.
- O3: dispatch never advances attempt or task state (`DISPATCHED`/`RUNNING` are only reached by the end-of-run catch-up in `FinalizeAttemptSuccess`), so the event stream shows no `attempt.RUNNING` while a worker runs.
- O4: `gofmt -l` on the base tree lists `internal/mcp/controller_client.go`, which is not part of this change and was not touched.

## 6. Live cells that stay OPEN

A live run needs, for every item: PVE access from a local worktree (decision D6, never from the cloud); one designated runtime operator for the target (AGENTS.md "Live infrastructure changes"); a verifier (usually Antigravity) that records `VERIFY_TARGET / ENVIRONMENT / TESTS_PERFORMED / RESULT` against the exact reviewed SHA with artifact hashes; and an **owner-authorized disposable target**: a worker VMID in 3000-3899 that the owner names in an immediate, exact confirmation. Never VM101, LXC210, templates 3900-3902/3990 or persistent Sessions 4000-4999. Record intent first, make one submission, read the result back, reconcile UNKNOWN before any retry.

| ID | What the live run must show | Additionally needs |
| --- | --- | --- |
| L1 | A real provider outage or 429 during an attempt produces a recorded failed attempt, and the retry fails over OpenAI → Muse → GLM on a fresh attempt with a clean workspace (closes the live half of A11/A12, P15b, G5b) | Provider credentials through the existing secret references only; a controlled way to make one provider unavailable that does not touch the others; **D3 fixed first**, otherwise the run cannot end in a retryable state |
| L2 | Cancelling a running real Job deletes it and tears the worker down in order (cordon, drain, node removal, verify, stop, destroy), freeing the VMID, with no completion recorded afterwards | **D1, D4, D5 resolved first** |
| L3 | Killing the worker LXC or its K3s node mid-attempt yields UNKNOWN, reconciled against the real VMID and Node by the operator, never replayed | Disposable worker; operator reconcile contract from `docs/operations.md` |
| L4 | K3s API outage or restart during dispatch and observation yields UNKNOWN handles that reconcile against real Jobs | A K3s control-plane interruption window agreed with the owner |
| L5 | Proxmox API timeout on clone, start, stop or destroy yields UNKNOWN claims reconciled against real guests; also reconcile the five historical UNKNOWN claims (P11) | Owner confirmation per guest; destructive-action rules apply |
| L6 | Controller killed at each persisted-intent boundary (after claim, after Job POST, after handle record, after completion, mid-release) leaves one VMID and one Job per attempt (extends the single P26 active-restart scenario) | A harness that kills the Controller at a named boundary |
| L7 | Duplicate dispatch and duplicate complete against the live Controller return the same Job and the same completion | None beyond the above |

Until L1-L7 are run and verified, P18 stays OPEN in `docs/CURRENT_STATE.md` and
`v3-acceptance-2026-10-05.md`. The orchestrator owns those edits; this lane did not
touch either file.

## 7. Verification of this record

Commands, environment and results are in RESULT.md (`_inputs/claude-p18-20261009/`).
Nothing in this document claims a live pass.
