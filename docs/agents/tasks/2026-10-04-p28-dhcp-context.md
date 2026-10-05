# P28 DHCP settle context — implementation handoff

This isolated fix preserves cancellation classification and bounds the complete read-only DHCP settle operation. It does not deploy, retry installation, or alter the readiness architecture.

```text
TASK: P28 DHCP settle cancellation and deadline propagation
ROLE: ChatGPT/Codex secondary developer
BRANCH: fix/p28-dhcp-settle-context-20261004
BASE: a02541b9127848b8fc96c1c28c0aadf4757f5fe7
COMMIT: use the exact SHA accompanying this record in the handoff
SUMMARY: Bound probes by the settle context, preserve typed causes, and avoid pre-canceled console requests.
FILES_CHANGED: internal/sessionruntime/bootstrap_address_ssh_config.go; internal/sessionruntime/bootstrap_address_context_test.go; this record
TESTS_RUN: Windows focused/full Go tests and vet; Linux/amd64 focused binary in Windows-hosted WSL; formatting and diff checks
TEST_RESULTS: PASS after four new regressions first failed against the base
KNOWN_ISSUES: Source-only; no LXC verification/deployment; readiness review is separate; context bounds depend on the probe honoring cancellation
REVIEW_REQUEST: Independently review BASE..COMMIT; human/primary owner chooses integration, Antigravity verifies the integrated SHA.
```

## Evidence

Four new tests first failed with exit 1 because the base lost cancellation identity, passed the parent deadline to a slow probe, invoked a probe for an already-canceled request, and lost cancellation in the SSH resolver. After the fix:

- Windows `go test ./internal/sessionruntime -run 'Address|Settle|Resolve' -count=1`: PASS.
- Windows `go test ./... -count=1`: PASS for all packages; Linux-only cases may skip.
- Windows `go vet ./...`: exit 0.
- `gofmt` applied only to the two owned Go files; `git diff --check`: exit 0 (CRLF warning only).
- Linux/amd64, CGO-disabled test binary in Windows-hosted WSL: all selected Address/Settle/Resolve tests ran and PASS, including console/SSH resolver fixtures. This is Linux deterministic verification, not an SSH/live LXC gate.

The retained binary is at `C:\Users\<user>\AppData\Local\Temp\p28-dhcp-context-1c542ef4cb1648e58ae1afd5a3bb9e47\sessionruntime.test`. The first WSL attempt failed before tests because PowerShell split dotted flags; quoting whole arguments fixed the invocation. Neither failure was concealed, and no production resources were touched.

The retry classifier is unchanged: only the answered/no-lease pending marker retries. All probes receive a derived settle timeout that is no longer than the parent timeout; cancellation and timeout return the address sentinel plus the context cause. Probe errors pass through the resolver, preserving typed diagnostics for the existing class-only bootstrap logger. A canceled result cannot be accepted as a successful observation.
