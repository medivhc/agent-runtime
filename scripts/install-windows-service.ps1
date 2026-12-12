<#
.SYNOPSIS
  Install agent-runtime as a Windows service with sc.exe.

.DESCRIPTION
  This is the explicit "sc.exe" path required by W-40. The built-in
  `agent-runtime service install` command uses the same SCM API and is the
  recommended option; this script is for operators who standardise on sc.exe.

.EXAMPLE
  .\scripts\install-windows-service.ps1 -Config C:\agent-runtime\config.json
#>
[CmdletBinding()]
param(
    [string]$Name = "agent-runtime",
    [Parameter(Mandatory = $true)][string]$Config,
    [string]$ExePath = (Join-Path $PSScriptRoot "..\agent-runtime.exe")
)

$ErrorActionPreference = "Stop"

$exe = (Resolve-Path -LiteralPath $ExePath).Path
$cfg = (Resolve-Path -LiteralPath $Config).Path

# sc.exe requires the space after each "key=".
$binPath = '"{0}" service run --name {1} --config "{2}"' -f $exe, $Name, $cfg

& sc.exe query $Name *> $null
if ($LASTEXITCODE -eq 0) {
    throw "Service '$Name' already exists. Remove it with: sc.exe delete $Name"
}

& sc.exe create $Name binPath= $binPath start= auto DisplayName= "agent-runtime"
if ($LASTEXITCODE -ne 0) {
    throw "sc.exe create failed with exit code $LASTEXITCODE"
}

& sc.exe description $Name "Personal agent execution engine (loopback HTTP API)." *> $null
& sc.exe start $Name

Write-Host "Installed service '$Name'."
Write-Host "  binary: $exe"
Write-Host "  config: $cfg"
Write-Host "Check status with: sc.exe query $Name"
