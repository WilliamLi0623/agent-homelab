# Legacy V2 bootstrap: retired and frozen

Every legacy entry point under this directory refuses to run. Each one
dot-sources `Assert-LegacyRetired.ps1` as its first executable statement
(after the `param()` block where PowerShell requires one); that file throws
unconditionally, takes no parameters and reads no state, so no switch
(`-AllowDestruction`) or retained readiness flag (`ready_for_destruction`)
can bypass it. The original bodies are preserved below the guard lines as
archival source only. `scripts/check-legacy-guard.sh` enforces the guard and
is covered by `scripts/test-check-scripts.sh`.

Guarded (16): `rebuild.ps1`, `Freeze-V2.ps1` (writes state and the freeze
marker), and every `stages/*.ps1` file. Stage-by-stage decision: no stage
qualifies as a read-only check that could keep working. `00-preflight` and
`15-preserve-git` still write `state.json` and logs via `Set-Stage` /
`Write-StageLog`; `10-snapshot`, `19-readiness-gate` and `80-verify` run
remote commands over SSH and write snapshots, readiness reports and state;
`18-independence-test` spawns a detached child process and deletes the
result file; `18-independence-child` stops and restarts guest services;
`20-destroy`, `30-create-control`, `40-create-runner`,
`50-configure-control`, `60-configure-runner`, `70-connect-webcodex` and
`75-restrict-windows-runner` create, destroy, configure or restrict guests.

Unguarded by design (never a legacy entry point): `Common.ps1` is a
function library (dot-sourcing it only defines functions and local paths),
and `v3/Invoke-V3Migration.ps1` is the V3 phase manifest, which prints the
plan with `-ShowPlan` and otherwise throws without touching guests, state
or the network. `deploy/bootstrap/v3/` contains only that manifest; it was
listed, not modified.
