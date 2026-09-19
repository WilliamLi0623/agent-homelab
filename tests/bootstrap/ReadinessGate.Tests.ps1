$bootstrapRoot = Join-Path $PSScriptRoot "..\..\deploy\bootstrap"
. (Join-Path $bootstrapRoot "Common.ps1")

Describe "Get-PrivateDirectory" {
  It "uses the bootstrap private directory when the runtime config omits private_dir" {
    $config = @{}

    Get-PrivateDirectory $config | Should Be (Join-Path $script:BootstrapRoot "private")
  }

  It "uses a configured private directory when supplied" {
    $config = @{ private_dir = "C:\\CustomPrivate" }

    Get-PrivateDirectory $config | Should Be "C:\\CustomPrivate"
  }
}

Describe "Get-CredentialRecoveryAssets" {
  It "lists only the credentials consumed by the rebuild stages" {
    Get-CredentialRecoveryAssets | Should Be @(
      "webcodex.env",
      "cloudflared.token",
      "codex-auth.json"
    )
  }
}

Describe "rebuild stage guard" {
  It "requires AllowDestruction only for stage 20" {
    $scriptText = Get-Content (Join-Path $bootstrapRoot "rebuild.ps1") -Raw

    $scriptText | Should Match 'if\(\$s\.N -eq 20 -and !\$AllowDestruction\)'
  }
}

Describe "Get-RunnerSshArguments" {
  It "uses the configured Proxmox jump host with bounded strict SSH" {
    $config = @{ proxmox_alias = "<pve-ssh-alias>" }

    (Get-RunnerSshArguments $config) -join " " | Should Be "-o BatchMode=yes -o ConnectTimeout=10 -o StrictHostKeyChecking=yes -J <pve-ssh-alias>"
  }
}
