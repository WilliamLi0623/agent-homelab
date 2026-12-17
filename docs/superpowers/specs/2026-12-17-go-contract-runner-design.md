# Go Contract Runner Design (`internal/contractrunner` + `cmd/contract-runner`)

## Overview

Replace the Python contract orchestrator (`scripts/run-python-contracts.py`, 439 lines) and its Python containment test suite (`tests/ci/test_python_contracts.py`, 946 lines) with a native Go package (`internal/contractrunner`) and thin CLI (`cmd/contract-runner`).

## Goals

1. **Retire the Python orchestrator and hash-pinning boilerplate**: remove `scripts/run-python-contracts.py`, `tests/ci/test_python_contracts.py`, `PYTHON_CONTRACTS_SHA256`, and the ~250 lines of Python launcher mutation glue in `tests/ci/mutation_sweep.py`.
2. **Preserve fail-closed inventory and Linux containment invariants**:
   - Exact module inventory discovery across `tests/{ci,provisioning,profiles,contracts}/**/test*.py` (no omitted, duplicate, empty, or nested unassigned modules).
   - Exact group coverage (`ValidateGroups`) and deterministic `--part K/N` sub-module slicing.
   - Linux `PR_SET_CHILD_SUBREAPER`, direct-child `/proc/<self>/task/*/children` scanning (no recursive PID-graph joins), `pidfd_open` + `(ppid, starttime)` recheck before every `pidfd_send_signal`, `SIGTERM -> 500ms grace -> SIGKILL`, `Wait4(-1, WNOHANG)` until `ECHILD`, bounded cleanup deadline (`10s`) and pass limit (`256`).
3. **Eliminate `multiprocessing.resource_tracker` exit flakes without weakening leak detection**:
   - On clean task completion (no cancellation, no timeout), run a bounded `250ms` reap-only settle window (`Wait4(-1, WNOHANG)` without sending any signals) before flagging `leaked = true`.
   - Any descendant that exits on its own within `250ms` (such as CPython's `multiprocessing.resource_tracker` closing on EOF) is reaped cleanly without false failure; any genuinely leaked process remains alive past `250ms`, triggers `leaked = true`, is forcibly terminated and reaped, and fails the run with exit code `1`.
4. **Rebalance `Offline Contracts (3/6)`**: drop `3: 2` from `CIShardParts` so `test_runner_hardening` runs as a single 4-worker pool instead of two competing `Pool(4)` instances on a 4-vCPU runner (retaining `CIShardParts = {4: 3, 7: 2}` and `ProvisioningShardParts = {1: 3}`).

## Architecture

- **`internal/contractrunner/inventory.go`**: static shard/group definitions, `ParsePart`, `ValidatePartition`, `ValidateGroups`, `ContractTasks`, and the embedded stdlib Python `unittest` harness (`UnittestShardScript`) that preserves `InventoryResult` exact-execution verification without shipping a separate `.py` helper script.
- **`internal/contractrunner/reaper_linux.go` & `reaper_stub.go`**: build-tagged Linux `PR_SET_CHILD_SUBREAPER` + `pidfd` containment using `golang.org/x/sys/unix` (already in `go.mod`; zero new dependencies). Non-Linux platforms compile cleanly and fail closed on `RunTasks`.
- **`internal/contractrunner/runner.go`**: bounded `MaxProcesses = 6` slot scheduler, private per-task `TMPDIR`/`TMP`/`TEMP`, stripped `GIT_*` + `GIT_CONFIG_NOSYSTEM=1` + `GIT_CONFIG_GLOBAL=/dev/null` + `HOMELAB_CI_SHARD=1` + `PYTHONDONTWRITEBYTECODE=1` + `umask 022`, 35-minute per-task watchdog, signal cancellation, `results.json` report, and `::group::` failure log output.
- **`cmd/contract-runner/main.go`**: CLI supporting `-python`, `-root`, `-group`, `-ci-shard`, `-provisioning-shard`, `-suite`, and `-part`.

## Verification

- `go test -race ./internal/contractrunner ./cmd/contract-runner` (covering partition/group validation, `--part K/N` exhaustiveness, slot bounds, private temp isolation, spawn failures, signal cancellation, detached/double-forked/continuous-forker reaping, bystander PID-reuse safety, clean settle reaping, and fail-closed cleanup deadline/pass limits).
- `bash scripts/check-ci-runner-policy.sh` and full 18-job `Verify` CI passing green.
