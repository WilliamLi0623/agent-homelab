# P28 readiness follow-up — re-review request

Follow-up to the ChatGPT review of `a02541b` recorded in `docs/agents/reviews/2026-10-04-p28-readiness-a02541b-chatgpt.md` (CHANGES_REQUESTED, P1 + P2). The local orchestrator mailbox (`tools/agent-orchestrator/`, `.agent-runtime/`) did not exist when this was written, so this committed record is the handoff.

```text
TASK: P28 Task 4 readiness — restore durable image-backup readback (RE_REVIEW_REQUEST)
ROLE: Claude primary implementation
BRANCH: claude/p28-task4-live-acceptance
BASE: a02541b9127848b8fc96c1c28c0aadf4757f5fe7
COMMIT: 1fb8251357ee89f8bb7350a6cad3cd95c6fb86bb
SUMMARY: VerifyReady skips only stages whose observation requires the released link_down fence (isolation, guest identity, host pin, image sanitation) through an explicit bootstrapStageObservedOnlyWhileFenced list. The Controller-local image backup readback is observed again, so a missing or changed backup prevents technical READY (P1). The VerifyReady comment and design line 172 state the same contract (P2).
FILES_CHANGED: internal/sessionruntime/bootstrap.go; internal/sessionruntime/bootstrap_test.go; internal/sessionruntime/manager_bootstrap_test.go; docs/superpowers/specs/2026-09-30-p28-linux-multi-backend-codex-session-control-plane-design.md
TESTS_RUN: new TestBootstrapVerifyReadyRejectsUnavailableDurableBackup (failed first, then passed); Windows go test ./internal/sessionruntime -count=1; GOOS=linux go vet ./internal/sessionruntime; gofmt on changed files (LF-normalized); git diff --check; Linux sessionruntime test binary in <control-guest> as the deploy gate; live stop/resume of g9
TEST_RESULTS: all PASS. Deployed with ChatGPT's approved DHCP fix integrated on top (f37c513, cherry-picked from 879e9ac). Binary SHA256 5439299055885acd414d79855eb156ea91a6f6dfe850b6d2ce22f51f145132dd matches the 0fbd45f bundle. g9 (VMID <session-acceptance-guest-a>) stop → STOPPED → resume → READY in 17 s with the restored backup readback.
KNOWN_ISSUES: Post-release readiness does not re-check image sanitation (its observation is console-bound to the fence); transport's strict pinned SSH covers host pin and client identity. A non-Claude session stopped/resumed g9 at 03:45Z without coordination (non-destructive). Antigravity verification of the integrated SHA is pending.
REVIEW_REQUEST: Review commit 1fb8251 against a02541b. Focus on correctness, security, concurrency/state issues, backward compatibility, error handling, and missing tests. Separate blocking issues from optional improvements.
```
