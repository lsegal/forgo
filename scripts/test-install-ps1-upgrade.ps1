# Exercises install/install.ps1 from this checkout the way `forgo upgrade`
# runs it on Windows: over an existing install whose forgo.exe is still
# running (#93). Installs the latest published release, so it needs at least
# one release to exist.
#
# Usage (Windows): pwsh scripts/test-install-ps1-upgrade.ps1 <work dir>
param(
    [Parameter(Mandatory = $true)][string]$WorkDir
)

$ErrorActionPreference = "Stop"

$installer = Join-Path $PSScriptRoot "..\install\install.ps1"
$installDir = Join-Path $WorkDir "forgo-upgrade-test"
$forgo = Join-Path $installDir "bin\forgo.exe"
$env:FORGO_INSTALL_DIR = $installDir
if (-not $env:FORGO_REPO) { $env:FORGO_REPO = "lsegal/forgo" }

function Invoke-Installer {
    # Same host and flags runUpgrade uses (src/cmd/go/internal/upgrade).
    # Send its output to the host so it isn't captured as this function's
    # return value.
    & powershell -NoProfile -ExecutionPolicy Bypass -File $installer -Version latest | Out-Host
    return $LASTEXITCODE
}

function Assert-ForgoRuns([string]$What) {
    & $forgo version | Out-Host
    if ($LASTEXITCODE -ne 0) { throw "$What`: forgo version failed" }
}

function Get-OldDirs {
    return @(Get-ChildItem -LiteralPath $WorkDir -Directory -Filter "forgo-upgrade-test.old-*")
}

if (Test-Path $installDir) { Remove-Item -Recurse -Force $installDir }
foreach ($d in Get-OldDirs) { Remove-Item -Recurse -Force $d.FullName }

Write-Host "== fresh install"
if ((Invoke-Installer) -ne 0) { throw "fresh install failed" }
Assert-ForgoRuns "fresh install"

Write-Host "== upgrade while forgo.exe is running"
# `forgo run` keeps forgo.exe running for as long as the program it built,
# and its working directory inside the install keeps the directory busy too.
$prog = Join-Path $WorkDir "forgo-upgrade-sleeper"
New-Item -ItemType Directory -Force $prog | Out-Null
$marker = Join-Path $prog "started"
Remove-Item -Force $marker -ErrorAction SilentlyContinue
$markerGo = $marker.Replace('\', '/')
@"
package main

import (
	"os"
	"time"
)

func main() {
	os.WriteFile("$markerGo", nil, 0o644)
	time.Sleep(10 * time.Minute)
}
"@ | Set-Content -Path (Join-Path $prog "main.go")
$env:GOROOT = $installDir
$env:GOTOOLCHAIN = "local"
$env:GO111MODULE = "off"
$running = Start-Process -FilePath $forgo -ArgumentList @("run", (Join-Path $prog "main.go")) -WorkingDirectory (Join-Path $installDir "bin") -PassThru -NoNewWindow
$deadline = (Get-Date).AddMinutes(5)
while (-not (Test-Path $marker)) {
    if ($running.HasExited) { throw "forgo run exited early with $($running.ExitCode)" }
    if ((Get-Date) -gt $deadline) { throw "forgo run did not start the program in time" }
    Start-Sleep -Seconds 1
}
try {
    if ((Invoke-Installer) -ne 0) { throw "upgrade over a running forgo.exe failed" }
    if ($running.HasExited) { throw "upgrade disturbed the running forgo.exe" }
    Assert-ForgoRuns "upgrade"
} finally {
    # Kill the program forgo run started, then forgo.exe itself.
    Get-CimInstance Win32_Process -Filter "ParentProcessId = $($running.Id)" | ForEach-Object { Stop-Process -Id $_.ProcessId -Force -ErrorAction SilentlyContinue }
    Stop-Process -Id $running.Id -Force -ErrorAction SilentlyContinue
    $running.WaitForExit()
}

Write-Host "== failed swap restores the previous install"
# A file held open without delete sharing can be neither renamed nor moved,
# so the swap fails partway and must roll back.
$versionFile = Join-Path $installDir "FORGO_VERSION"
$before = @(Get-ChildItem -LiteralPath $installDir -Recurse -File).Count
$lock = [System.IO.File]::Open($versionFile, "Open", "Read", "None")
try {
    if ((Invoke-Installer) -eq 0) { throw "install succeeded despite a locked file" }
} finally {
    $lock.Close()
}
$after = @(Get-ChildItem -LiteralPath $installDir -Recurse -File).Count
if ($after -ne $before) { throw "rollback left $after files, expected $before" }
Assert-ForgoRuns "rollback"

Write-Host "== reinstall cleans up renamed-aside installs"
if ((Invoke-Installer) -ne 0) { throw "reinstall failed" }
Assert-ForgoRuns "reinstall"
$left = Get-OldDirs
if ($left.Count -ne 0) { throw "renamed-aside installs left behind: $($left.FullName -join ', ')" }

Write-Host "ok"
