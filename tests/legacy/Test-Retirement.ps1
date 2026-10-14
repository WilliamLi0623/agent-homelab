# Standalone behavioral acceptance: PowerShell 7.3+ on Linux, no Pester or guests.
# Run: pwsh -NoProfile -File tests/legacy/Test-Retirement.ps1
# Exact source copies run in fresh processes with synthetic state and command
# spies. This suite is PENDING until actually run in that environment.
param([string]$ChildSpec)

Set-StrictMode -Version Latest
$ErrorActionPreference = 'Stop'
$retirement = 'Legacy V2 bootstrap is retired and frozen and refuses to run.'

function Snapshot([string]$Root) {
  # Include empty directories as well as file hashes.
  return (@(Get-ChildItem -LiteralPath $Root -Recurse -Force | Sort-Object FullName | ForEach-Object {
    $relative = [IO.Path]::GetRelativePath($Root, $_.FullName)
    if ($_.PSIsContainer) { "directory:$relative" }
    else { "file:${relative}:$((Get-FileHash -LiteralPath $_.FullName).Hash)" }
  }) -join "`n")
}

if ($ChildSpec) {
  $case = Get-Content -LiteralPath $ChildSpec -Raw | ConvertFrom-Json -AsHashtable
  Set-Location -LiteralPath $case.Root
  # Snapshot after PowerShell startup, before any target code or command spies.
  [IO.File]::WriteAllText($env:WP2_SNAPSHOT, (Snapshot $case.Root))
  # Aliases take precedence over functions; remove them only in this child.
  foreach ($name in @('ssh', 'ssh.exe', 'scp', 'scp.exe', 'pct', 'qm', 'go', 'go.exe',
      'build', 'git', 'git.exe', 'bash', 'sh', 'cmd', 'cmd.exe', 'pwsh', 'powershell',
      'powershell.exe', 'Start-Process', 'Invoke-Command', 'Invoke-Expression',
      'Invoke-WebRequest', 'Invoke-RestMethod', 'Start-Service', 'Stop-Service',
      'New-Item', 'Copy-Item', 'Move-Item', 'Remove-Item', 'Set-Content', 'Add-Content',
      'Out-File', 'Get-Content', 'Resolve-Path', 'Read-Host', 'Import-Module')) {
    Microsoft.PowerShell.Management\Remove-Item -LiteralPath "Alias:$name" -Force -ErrorAction SilentlyContinue
    Set-Item -LiteralPath "Function:global:$name" -Value {
      # Record attempts before failing; never execute or log received arguments.
      [IO.File]::AppendAllText($env:WP2_CALL_LOG, "mock-command-called`n")
      throw 'mock refused a command or filesystem access'
    }
  }
  $ErrorActionPreference = $case.Preference
  $parameters = $case.Parameters
  try {
    if ($case.DotSource) { . $case.Target @parameters }
    else { & $case.Target @parameters }
  } catch {
    if ($_.Exception.Message -ceq $retirement) {
      [Console]::Out.WriteLine('retirement-refused')
      exit 23
    }
    if ($_.Exception.Message -like 'This command is a V3 phase manifest.*') {
      [Console]::Out.WriteLine('manifest-refused')
      exit 24
    }
    [Console]::Error.WriteLine('unexpected failure category')
    exit 25
  }
  # The manifest uses exit 0 with -ShowPlan; reaching here is not a refusal.
  exit 0
}

if (!$IsLinux -or $PSVersionTable.PSVersion -lt [version]'7.3') {
  throw 'PENDING: run this suite with PowerShell 7.3+ on Linux'
}
$repo = [IO.Path]::GetFullPath((Join-Path $PSScriptRoot '../..'))
$pwsh = (Get-Process -Id $PID).Path
$suite = Join-Path ([IO.Path]::GetTempPath()) ('wp2-retirement-' + [guid]::NewGuid().ToString('N'))
$privateMode = [IO.UnixFileMode]::UserRead -bor [IO.UnixFileMode]::UserWrite -bor [IO.UnixFileMode]::UserExecute
$null = [IO.Directory]::CreateDirectory($suite, $privateMode)
$manifest = 'deploy/bootstrap/v3/Invoke-V3Migration.ps1'
$installer = 'deploy/worker/Prepare-AgentRuntime.ps1'
$script:caseCount = 0

function Assert([bool]$Condition, [string]$Category) {
  if (!$Condition) { throw "FAIL: $Category" }
}

function Run-Case([string]$Entry, [string]$State, [string]$Preference,
    [hashtable]$Parameters = @{}, [bool]$DotSource = $false, [string]$Expected = 'retired') {
  $script:caseCount++
  $root = Join-Path $suite ([string]$script:caseCount)
  $tree = Join-Path $root 'tree'
  $null = New-Item -ItemType Directory -Path $tree
  foreach ($relative in $script:entries) {
    $source = Join-Path $repo $relative
    $copy = Join-Path $tree $relative
    $null = New-Item -ItemType Directory -Force -Path (Split-Path -Parent $copy)
    Copy-Item -LiteralPath $source -Destination $copy
    Assert ((Get-FileHash -LiteralPath $source).Hash -ceq (Get-FileHash -LiteralPath $copy).Hash) 'exact script copy'
  }
  $bootstrap = Join-Path $tree 'deploy/bootstrap'
  $private = Join-Path $bootstrap 'private'
  $temp = Join-Path $tree 'temp'
  $homeDir = Join-Path $tree 'home'
  $bin = Join-Path $tree 'empty-bin'
  $null = New-Item -ItemType Directory -Path $private, $temp, $homeDir, $bin
  Set-Content -LiteralPath (Join-Path $bootstrap 'config.yaml') -Value @(
    'proxmox_alias: pve-node', "private_dir: $private", 'recovery_dir: synthetic-recovery')
  foreach ($name in @('webcodex.env', 'cloudflared.token', 'codex-auth.json')) {
    Set-Content -LiteralPath (Join-Path $private $name) -Value 'synthetic-secret-not-for-authentication'
  }
  if ($State -ne 'empty') {
    # Stale success must not grant authority, whether or not a freeze marker exists.
    Set-Content -LiteralPath (Join-Path $bootstrap 'state.json') -Value '{"readiness_gate":"success","ready_for_destruction":true,"independence_test":"success"}'
  }
  if ($State -eq 'frozen-ready') {
    Set-Content -LiteralPath (Join-Path $bootstrap 'v3-plan-freeze.json') -Value '{"PLAN_VERSION":"v3-final","OLD_PLAN_SUPERSEDED":true}'
  }
  if ($Entry -eq $installer -and $Parameters.ContainsKey('Apply')) {
    $Parameters.RepoRoot = $tree
    $Parameters.ProxmoxHost = 'pve-node'
    $Parameters.GoExe = 'go'
  }
  if ($Entry -eq 'deploy/bootstrap/Freeze-V2.ps1') { $Parameters.RuntimeRoot = $bootstrap }
  if ($Entry -eq 'deploy/bootstrap/stages/18-independence-child.ps1') { $Parameters.BootstrapRoot = $bootstrap }
  $spec = Join-Path $root 'case.json'
  @{
    Root = $tree; Target = (Join-Path $tree $Entry); Parameters = $Parameters
    Preference = $Preference; DotSource = $DotSource
  } | ConvertTo-Json -Depth 6 | Set-Content -LiteralPath $spec
  $snapshotFile = Join-Path $root 'before.txt'
  $calls = Join-Path $root 'calls.txt'
  $start = [Diagnostics.ProcessStartInfo]::new()
  $start.FileName = $pwsh
  $start.UseShellExecute = $false
  $start.RedirectStandardOutput = $true
  $start.RedirectStandardError = $true
  foreach ($argument in @('-NoLogo', '-NoProfile', '-NonInteractive', '-File', $PSCommandPath, '-ChildSpec', $spec)) {
    $start.ArgumentList.Add($argument)
  }
  # No inherited auth/profile/config. PATH has no native commands, and the child
  # mocks both Windows-style and Unix-style command names before target execution.
  $start.Environment.Clear()
  $start.Environment['PATH'] = $bin
  $start.Environment['HOME'] = $homeDir
  $start.Environment['XDG_CONFIG_HOME'] = $homeDir
  $start.Environment['APPDATA'] = $homeDir
  $start.Environment['TMPDIR'] = $temp
  $start.Environment['TEMP'] = $temp
  $start.Environment['TMP'] = $temp
  $start.Environment['PROXMOX_HOST'] = 'pve-node'
  $start.Environment['SYNTHETIC_BYPASS'] = '1'
  $start.Environment['WP2_CALL_LOG'] = $calls
  $start.Environment['WP2_SNAPSHOT'] = $snapshotFile
  $start.Environment['DOTNET_EnableDiagnostics'] = '0'
  # Keep runtime startup artifacts outside the tree whose effects are asserted.
  $start.Environment['PSModuleAnalysisCachePath'] = (Join-Path $root 'module-cache')
  $process = [Diagnostics.Process]::Start($start)
  $stdout = $process.StandardOutput.ReadToEndAsync()
  $stderr = $process.StandardError.ReadToEndAsync()
  try {
    if (!$process.WaitForExit(30000)) {
      $process.Kill($true)
      $process.WaitForExit()
      throw 'FAIL: child deadline exceeded'
    }
    $output = $stdout.GetAwaiter().GetResult()
    $errors = $stderr.GetAwaiter().GetResult()
    Assert (!(Test-Path -LiteralPath $calls)) 'zero commands, secret reads or staging attempts'
    Assert (Test-Path -LiteralPath $snapshotFile) 'child initialized before target execution'
    Assert ((Snapshot $tree) -ceq [IO.File]::ReadAllText($snapshotFile)) 'no files or directories created, removed or changed'
    Assert ([string]::IsNullOrWhiteSpace($errors)) 'no unexpected child diagnostics'
    switch ($Expected) {
      'retired' { Assert ($process.ExitCode -eq 23 -and $output.Trim() -ceq 'retirement-refused') 'exact unconditional retirement refusal' }
      'manifest' { Assert ($process.ExitCode -eq 24 -and $output.Trim() -ceq 'manifest-refused') 'manifest refuses execution' }
      'plan' { Assert ($process.ExitCode -eq 0 -and $output -match '(?m)^PLAN_VERSION=v3-final\r?$' -and $output -match '(?m)^P30=') 'inert archival ShowPlan output' }
    }
  } finally { $process.Dispose() }
}

try {
  # Discover every bootstrap .ps1, including future direct entries. Only the exact
  # audited manifest may print a plan. The worker installer is mandatory too.
  $script:entries = @(Get-ChildItem -LiteralPath (Join-Path $repo 'deploy/bootstrap') -Recurse -File |
    Where-Object { $_.Extension -ieq '.ps1' } |
    ForEach-Object { [IO.Path]::GetRelativePath($repo, $_.FullName) }) + @($installer)
  foreach ($required in @('deploy/bootstrap/Common.ps1', 'deploy/bootstrap/Assert-LegacyRetired.ps1',
      'deploy/bootstrap/rebuild.ps1', 'deploy/bootstrap/Freeze-V2.ps1', $manifest, $installer)) {
    Assert ($required -cin $script:entries -and (Test-Path -LiteralPath (Join-Path $repo $required) -PathType Leaf)) 'required entry point present'
  }
  foreach ($entry in $script:entries) {
    foreach ($state in @('empty', 'ready', 'frozen-ready')) {
      if ($entry -eq $manifest) {
        Run-Case $entry $state 'Stop' @{} $false 'manifest'
        Run-Case $entry $state 'Stop' @{ ShowPlan = $true } $false 'plan'
        continue
      }
      foreach ($preference in @('Stop', 'Continue', 'SilentlyContinue', 'Ignore')) {
        Run-Case $entry $state $preference
      }
      if ($entry -eq 'deploy/bootstrap/Common.ps1' -or $entry -eq 'deploy/bootstrap/Assert-LegacyRetired.ps1') {
        Run-Case $entry $state 'Continue' @{} $true
      }
      if ($entry -eq 'deploy/bootstrap/rebuild.ps1') {
        Run-Case $entry $state 'Continue' @{ FromStage = 20; ToStage = 80; AllowDestruction = $true }
      }
      if ($entry -eq $installer) {
        # Protected guests, both worker boundaries, all templates, key source,
        # persistent Session boundaries and invalid IDs all refuse identically.
        foreach ($id in @(101, 210, 3000, 3899, 3900, 3901, 3902, 3990, 4000, 4999, -1)) {
          Run-Case $entry $state 'Continue' @{ Apply = $true; TemplateVMID = $id }
        }
      }
    }
  }
  Write-Output "PASS: $script:caseCount synthetic retirement cases; no live infrastructure exercised"
} finally {
  Remove-Item -LiteralPath $suite -Recurse -Force
}
