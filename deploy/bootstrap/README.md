# Legacy V2 bootstrap: retired and frozen

Every legacy entry point under this directory begins with the identical literal
statement:

```powershell
throw "Legacy V2 bootstrap is retired and frozen and refuses to run."
```

Refusal is inline and does not depend on loading `Assert-LegacyRetired.ps1`
or on the inherited error preference. It reads no parameters or state, so no switch
(`-AllowDestruction`) or retained readiness flag (`ready_for_destruction`)
can bypass it. The original bodies are preserved byte for byte below the guard
inside block comments (`<#` and `#>` on their own lines), including the earlier
uninvoked script-block wrappers in `rebuild.ps1`, `Freeze-V2.ps1` and
`18-independence-child.ps1`. Commenting the entire archive prevents declarations
such as a later `trap` from intercepting the first throw, and keeps parameter
defaults and all other archived code inert. The compatibility entry
`Assert-LegacyRetired.ps1` also starts with
the same throw, but no legacy script relies on it.

`scripts/check-legacy-guard.sh` requires this exact first executable line. It
accepts one leading UTF-8 BOM, ASCII source, CRLF, blank lines and ordinary
full-line comments. Before the throw it rejects attributes, parameter blocks,
block comments and strings. After the throw it accepts only comments, with
standalone block-comment delimiters and no nesting. This deliberately uses the
comment-only archival format: even uninvoked script blocks must be commented,
so the checker does not need to parse PowerShell expressions or strings to prove
that no top-level code can handle or override the guard. It rejects `#requires`
directives throughout the file, including the archive, and rejects bare CRs,
NULs and misplaced BOMs. `scripts/test-check-scripts.sh` covers these rules,
including both later-trap review probes, without executing PowerShell.

Guarded (18, including the compatibility entry): `Common.ps1`,
`Assert-LegacyRetired.ps1`, `rebuild.ps1`, `Freeze-V2.ps1` (writes state and the
freeze marker), and every `stages/*.ps1` file. `Common.ps1` creates logs and
snapshot directories at load time and exports mutation helpers such as
`Save-StateAtomic`, `Set-Stage` and `Invoke-Proxmox`; it is not read-only and
now refuses before any of those effects. Stage-by-stage decision: no stage
qualifies as a read-only check that could keep working. `00-preflight` and
`15-preserve-git` still write `state.json` and logs via `Set-Stage` /
`Write-StageLog`; `10-snapshot`, `19-readiness-gate` and `80-verify` run
remote commands over SSH and write snapshots, readiness reports and state;
`18-independence-test` spawns a detached child process and deletes the
result file; `18-independence-child` stops and restarts guest services;
`20-destroy`, `30-create-control`, `40-create-runner`,
`50-configure-control`, `60-configure-runner`, `70-connect-webcodex` and
`75-restrict-windows-runner` create, destroy, configure or restrict guests.

The only unguarded exception is `v3/Invoke-V3Migration.ps1`, the V3 phase
manifest, which prints the plan with `-ShowPlan` and otherwise throws without
touching guests, state or the network. `deploy/bootstrap/v3/` contains only that manifest; it was
listed, not modified. The checker exempts that exact file, not the V3 directory.
