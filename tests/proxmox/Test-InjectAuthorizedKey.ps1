# Standalone behavioral tests: PowerShell 7 on Linux with bash; no Pester, root,
# SSH service, real public key, block device or hypervisor required.
Set-StrictMode -Version Latest
$ErrorActionPreference = 'Stop'
if (!$IsLinux) { throw 'pending verification: this synthetic symlink suite requires Linux' }
$null = Get-Command bash -CommandType Application -ErrorAction Stop
$pwsh = (Get-Process -Id $PID).Path
$source = Join-Path $PSScriptRoot '../../deploy/proxmox/Inject-AuthorizedKey.ps1'
$suite = Join-Path ([IO.Path]::GetTempPath()) ('wp5-keyinject-' + [guid]::NewGuid().ToString('N'))
$null = New-Item -ItemType Directory -Path $suite

function Assert([bool]$Condition, [string]$Category) {
  if (!$Condition) { throw "FAIL: $Category" }
}

# Each subprocess runs an unmodified script copy, with fail-closed command mocks.
# No command received from the script is ever evaluated on the host shell except
# the explicitly recognized guest-agent call in the synthetic VM success case.
$driver = @'
param([string]$CaseRoot)
Set-StrictMode -Version Latest
$ErrorActionPreference = 'Stop'
$case = Get-Content -LiteralPath (Join-Path $CaseRoot 'case.json') -Raw | ConvertFrom-Json -AsHashtable
Set-Location -LiteralPath $CaseRoot
$env:WP5_CASE = $CaseRoot
$env:BASH_ENV = Join-Path $CaseRoot 'mock-shell.sh'
function ssh.exe {
  $body = @($input) -join "`n"
  $command = [string]$args[-1]
  Add-Content -LiteralPath (Join-Path $CaseRoot 'calls.txt') -Value $command
  $global:LASTEXITCODE = 0
  if ($command -match '^pct status ([0-9]+)$') { return 'status: stopped' }
  if ($command -match '^pct config ([0-9]+)$') {
    if ([int]$Matches[1] -eq 3900) { return 'template: 1' }
    return 'template: 0'
  }
  if ($case.DenyMutation) { throw 'mock refused mutation' }
  if ($command -eq 'qm config 3000') { return 'name: synthetic-vm' }
  if ($command -match '^qm guest exec 3000 --synchronous 1 --pass-stdin 1 -- bash -s(?: -- .*)?$') {
    $body | & bash --noprofile --norc -c $command
    if ($LASTEXITCODE -ne 0) { throw 'mock guest failed' }
    return
  }
  # These host operations are logged but never executed, even in the success case.
  if ($command -match "^(install -d |umask 077; cat > |printf %s |rm -f -- )") { return }
  throw 'unexpected mock SSH command'
}
function scp.exe { throw 'unexpected mock scp command' }
function Start-Sleep { throw 'unexpected guest start' }
$parameters = $case.Parameters
try {
  & (Join-Path $CaseRoot 'Inject-AuthorizedKey.ps1') @parameters
  exit 0
} catch {
  # Only the parent asserts this error; never print attacker-controlled values.
  Set-Content -LiteralPath (Join-Path $CaseRoot 'error.txt') -Value $_.Exception.Message
  exit 1
}
'@

$mockShell = @'
set -eu
qm() {
  [ "$#" -eq 14 ] || return 91
  [ "$1 $2 $3 $4 $5 $6 $7 $8 $9 ${10} ${11}" = 'guest exec 3000 --synchronous 1 --pass-stdin 1 -- bash -s --' ] || return 92
  shift 11
  printf '%s\n' "$1" > "$WP5_CASE/received-user.txt"
  bash -s -- "$@"
}
getent() {
  [ "$#" -eq 2 ] && [ "$1" = passwd ] || return 93
  printf '%s\n' "$2" > "$WP5_CASE/lookup-user.txt"
  printf '%s:x:1000:1000:synthetic:%s/guest/home:/bin/sh\n' "$2" "$WP5_CASE"
}
install() {
  [ "$#" -eq 8 ] && [ "$8" = "$WP5_CASE/guest/home/.ssh" ] || return 94
  command mkdir -p -- "$8"
}
chown() { [ "$#" -eq 2 ] && [ "$2" = "$WP5_CASE/guest/home/.ssh/authorized_keys" ]; }
chmod() { [ "$#" -eq 2 ] && [ "$1" = 600 ] && [ "$2" = "$WP5_CASE/guest/home/.ssh/authorized_keys" ]; }
stat() {
  [ "$#" -eq 3 ] && [ "$1" = -c ] && [ "$2" = '%a' ] && [ "$3" = "$WP5_CASE/guest/home/.ssh/authorized_keys" ] || return 95
  printf '600\n'
}
'@

function New-Case([string]$Name, [string]$User = 'webcodex') {
  $root = Join-Path $suite $Name
  $null = New-Item -ItemType Directory -Path $root
  Copy-Item -LiteralPath $source -Destination (Join-Path $root 'Inject-AuthorizedKey.ps1')
  Assert ((Get-FileHash -LiteralPath $source).Hash -eq (Get-FileHash -LiteralPath (Join-Path $root 'Inject-AuthorizedKey.ps1')).Hash) 'exact script copy'
  Set-Content -LiteralPath (Join-Path $root 'driver.ps1') -Value $driver
  Set-Content -LiteralPath (Join-Path $root 'mock-shell.sh') -Value $mockShell
  $keyFile = Join-Path $root 'synthetic.pub'
  $encoded = [Convert]::ToBase64String([Text.Encoding]::UTF8.GetBytes('synthetic-public-key-not-for-authentication'))
  Set-Content -LiteralPath $keyFile -Value ('ssh-ed25519 ' + $encoded + ' synthetic $(touch shell-marker)')
  $null = New-Item -ItemType Directory -Path (Join-Path $root 'host/retained'), (Join-Path $root 'guest/home/.ssh')
  Set-Content -LiteralPath (Join-Path $root 'host/retained/backup') -Value 'retained-backup'
  Set-Content -LiteralPath (Join-Path $root 'guest/home/.ssh/authorized_keys') -Value 'existing-synthetic-key'
  return @{
    Root = $root
    DenyMutation = $true
    Parameters = @{ ProxmoxAlias = 'pve-node'; PublicKeyFile = $keyFile; VmId = @(3000); VmUser = $User }
  }
}

function Run-Case([hashtable]$Case) {
  $root = $Case.Root
  $Case | ConvertTo-Json -Depth 6 | Set-Content -LiteralPath (Join-Path $root 'case.json')
  & $pwsh -NoProfile -File (Join-Path $root 'driver.ps1') $root *> (Join-Path $root 'output.txt')
  $code = $LASTEXITCODE
  Assert (!(Test-Path -LiteralPath (Join-Path $root 'shell-marker'))) 'shell marker never executes'
  Assert ((Get-Content -LiteralPath (Join-Path $root 'host/retained/backup') -Raw).Trim() -eq 'retained-backup') 'retained backup unchanged'
  return $code
}

function Assert-Refused([hashtable]$Case, [string]$Reason, [bool]$NoContact) {
  Assert ((Run-Case $Case) -ne 0) 'preflight rejects selection'
  $errorFile = Join-Path $Case.Root 'error.txt'
  Assert (Test-Path -LiteralPath $errorFile) 'preflight error exists'
  Assert ((Get-Content -LiteralPath $errorFile -Raw).Contains($Reason)) 'expected preflight error category'
  $callsFile = Join-Path $Case.Root 'calls.txt'
  if ($NoContact) {
    Assert (!(Test-Path -LiteralPath $callsFile)) 'invalid username has no target contact'
  } else {
    $calls = @(Get-Content -LiteralPath $callsFile)
    Assert ($calls.Count -gt 0) 'template discovery uses fake target'
    foreach ($call in $calls) {
      Assert ($call -match '^pct (status|config) [0-9]+$') 'no backup, staging, chmod, nbd, mount or guest write attempted'
    }
  }
  Assert ((Get-Content -LiteralPath (Join-Path $Case.Root 'guest/home/.ssh/authorized_keys') -Raw).Trim() -eq 'existing-synthetic-key') 'guest key unchanged on refusal'
}

try {
  $invalid = @('', '-root', '0root', 'Root', 'user name', 'user.name', 'user/name', 'user:name', 'user;touch shell-marker',
    '$(touch shell-marker)', '`touch shell-marker`', 'user&touch shell-marker', 'user|touch shell-marker',
    'user>shell-marker', "user'", 'user"', "user`n", "user`r`nnext", ('a' * 33), 'usér')
  for ($i = 0; $i -lt $invalid.Count; $i++) {
    $case = New-Case "invalid-$i" $invalid[$i]
    Assert-Refused $case 'unsupported VM username' $true
  }
  $case = New-Case 'invalid-preview' '$(touch shell-marker)'
  $case.Parameters.WhatIf = $true
  Assert-Refused $case 'unsupported VM username' $true

  # Refuse raw-template mode regardless of symlinks at authorized_keys or any
  # guest path ancestor, or at the local public key and its parent directories.
  foreach ($linkAt in @('none', 'image', 'root', 'ssh', 'authorized_keys', 'public-key', 'public-parent', 'public-grandparent')) {
    $case = New-Case "raw-$linkAt"
    $case.Parameters.Remove('VmId')
    $case.Parameters.LxcId = @(3900)
    $case.Parameters.StartStopped = $true
    $root = $case.Root
    $null = New-Item -ItemType Directory -Path (Join-Path $root 'target/root/.ssh')
    Set-Content -LiteralPath (Join-Path $root 'target/root/.ssh/authorized_keys') -Value 'outside-image-sentinel'
    $sentinel = Join-Path $root 'target/root/.ssh/authorized_keys'
    $image = Join-Path $root 'image'
    if ($linkAt -eq 'image') {
      $null = New-Item -ItemType SymbolicLink -Path $image -Target (Join-Path $root 'target')
    } else {
      $null = New-Item -ItemType Directory -Path $image
      if ($linkAt -eq 'root') {
        $null = New-Item -ItemType SymbolicLink -Path (Join-Path $image 'root') -Target (Join-Path $root 'target/root')
      } else {
        $null = New-Item -ItemType Directory -Path (Join-Path $image 'root')
        if ($linkAt -eq 'ssh') {
          $null = New-Item -ItemType SymbolicLink -Path (Join-Path $image 'root/.ssh') -Target (Join-Path $root 'target/root/.ssh')
        } else {
          $null = New-Item -ItemType Directory -Path (Join-Path $image 'root/.ssh')
          if ($linkAt -eq 'authorized_keys') {
            $null = New-Item -ItemType SymbolicLink -Path (Join-Path $image 'root/.ssh/authorized_keys') -Target $sentinel
          }
        }
      }
    }
    if ($linkAt -like 'public-*') {
      $null = New-Item -ItemType Directory -Path (Join-Path $root 'key-source/parent')
      Copy-Item -LiteralPath $case.Parameters.PublicKeyFile -Destination (Join-Path $root 'key-source/parent/synthetic.pub')
      switch ($linkAt) {
        'public-key' {
          $case.Parameters.PublicKeyFile = Join-Path $root 'linked.pub'
          $null = New-Item -ItemType SymbolicLink -Path $case.Parameters.PublicKeyFile -Target (Join-Path $root 'key-source/parent/synthetic.pub')
        }
        'public-parent' {
          $null = New-Item -ItemType SymbolicLink -Path (Join-Path $root 'linked-parent') -Target (Join-Path $root 'key-source/parent')
          $case.Parameters.PublicKeyFile = Join-Path $root 'linked-parent/synthetic.pub'
        }
        'public-grandparent' {
          $null = New-Item -ItemType SymbolicLink -Path (Join-Path $root 'linked-grandparent') -Target (Join-Path $root 'key-source')
          $case.Parameters.PublicKeyFile = Join-Path $root 'linked-grandparent/parent/synthetic.pub'
        }
      }
    }
    Assert-Refused $case 'raw-image injection is disabled' $false
    Assert ((Get-Content -LiteralPath $sentinel -Raw).Trim() -eq 'outside-image-sentinel') 'symlink destination unchanged'
  }
  foreach ($mode in @('without-start', 'preview', 'mixed-batch')) {
    $case = New-Case "raw-$mode"
    $case.Parameters.LxcId = @(3900)
    if ($mode -eq 'preview') { $case.Parameters.WhatIf = $true }
    if ($mode -eq 'mixed-batch') { $case.Parameters.LxcId = @(3001, 3900); $case.Parameters.StartStopped = $true }
    Assert-Refused $case 'raw-image injection is disabled' $false
  }

  foreach ($user in @('webcodex', 'test-user_2', '_worker', ('a' * 32))) {
    $case = New-Case ('safe-' + $user) $user
    $case.DenyMutation = $false
    Assert ((Run-Case $case) -eq 0) 'supported VM injection reaches fake guest'
    foreach ($record in @('received-user.txt', 'lookup-user.txt')) {
      Assert ((Get-Content -LiteralPath (Join-Path $case.Root $record) -Raw).TrimEnd([char[]]"`r`n") -ceq $user) 'username arrives as one literal argument'
    }
    $keys = @(Get-Content -LiteralPath (Join-Path $case.Root 'guest/home/.ssh/authorized_keys'))
    Assert ($keys.Count -eq 2 -and $keys[0] -eq 'existing-synthetic-key') 'existing key preserved'
    Assert ($keys[1] -ceq (Get-Content -LiteralPath $case.Parameters.PublicKeyFile)) 'synthetic public key remains literal data'
  }
  Write-Output 'PASS: key-injection preflight and positional guest data (synthetic mocks only)'
} finally {
  Remove-Item -LiteralPath $suite -Recurse -Force
}
