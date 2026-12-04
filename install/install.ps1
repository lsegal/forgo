# Installs forgo (https://github.com/lsegal/forgo) on Windows.
#
# Usage:
#   irm https://github.com/lsegal/forgo/releases/latest/download/install.ps1 | iex
#   & ([scriptblock]::Create((irm https://github.com/lsegal/forgo/releases/latest/download/install.ps1))) -Version v0.2.0
#
# Env vars:
#   FORGO_REPO         "owner/repo" to install from (default: lsegal/forgo)
#   FORGO_INSTALL_DIR  install directory (default: $HOME\.forgo)
param(
    [string]$Version = "latest"
)

$ErrorActionPreference = "Stop"

$Repo = if ($env:FORGO_REPO) { $env:FORGO_REPO } else { "lsegal/forgo" }
$InstallDir = if ($env:FORGO_INSTALL_DIR) { $env:FORGO_INSTALL_DIR } else { Join-Path $HOME ".forgo" }
# Normalize to an absolute path without a trailing separator, since sibling
# staging and backup directories are named by appending to it.
$InstallDir = $ExecutionContext.SessionState.Path.GetUnresolvedProviderPathFromPSPath($InstallDir).TrimEnd('\', '/')
$InstallParent = Split-Path $InstallDir -Parent
$InstallLeaf = Split-Path $InstallDir -Leaf

function New-SiblingPath([string]$Kind) {
    # Short random suffix: these sit next to $InstallDir on the same volume,
    # so moves into and out of them are renames, and the names stay short so
    # deep GOROOT paths don't run into MAX_PATH under Windows PowerShell.
    return "$InstallDir.$Kind-" + [System.Guid]::NewGuid().ToString("N").Substring(0, 8)
}

function Get-RelativePath([string]$Root, [string]$Path) {
    return $Path.Substring($Root.Length).TrimStart('\', '/')
}

function Move-FileCreatingParent([string]$Source, [string]$Destination) {
    $parent = Split-Path $Destination -Parent
    if (-not (Test-Path -LiteralPath $parent)) {
        New-Item -ItemType Directory -Force $parent | Out-Null
    }
    [System.IO.File]::Move($Source, $Destination)
}

# Swaps a whole install file by file. Used when the install directory itself
# can't be renamed, which is the normal case during `forgo upgrade`: the
# running forgo.exe (and possibly a shell's working directory) keeps the
# directory busy. Windows can't delete or overwrite a running executable, but
# it can rename/move one, so each old file is moved aside into $Backup and each
# new file moved into place. On any failure the moves are undone, so the
# previous install is restored.
function Install-ForgoFiles([string]$New, [string]$Target, [string]$Backup) {
    $movedAside = New-Object System.Collections.Generic.List[string]
    $placed = New-Object System.Collections.Generic.List[string]
    # Use the provider's spelling of each root so relative paths line up with
    # the FullName values Get-ChildItem returns.
    $Target = (Get-Item -LiteralPath $Target -Force).FullName.TrimEnd('\', '/')
    $New = (Get-Item -LiteralPath $New -Force).FullName.TrimEnd('\', '/')
    try {
        New-Item -ItemType Directory -Force $Backup | Out-Null
        foreach ($file in @(Get-ChildItem -LiteralPath $Target -Recurse -File -Force)) {
            $rel = Get-RelativePath $Target $file.FullName
            Move-FileCreatingParent $file.FullName (Join-Path $Backup $rel)
            $movedAside.Add($rel)
        }
        foreach ($file in @(Get-ChildItem -LiteralPath $New -Recurse -File -Force)) {
            $rel = Get-RelativePath $New $file.FullName
            Move-FileCreatingParent $file.FullName (Join-Path $Target $rel)
            $placed.Add($rel)
        }
    } catch {
        $err = $_
        foreach ($rel in $placed) {
            Remove-Item -LiteralPath (Join-Path $Target $rel) -Force -ErrorAction SilentlyContinue
        }
        foreach ($rel in $movedAside) {
            try {
                Move-FileCreatingParent (Join-Path $Backup $rel) (Join-Path $Target $rel)
            } catch {
                Write-Host "warning: could not restore $rel from $Backup"
            }
        }
        throw $err
    }

    # Drop directories the old install had but the new one doesn't, deepest
    # first. Ones still in use (e.g. someone's working directory) stay.
    $dirs = @(Get-ChildItem -LiteralPath $Target -Recurse -Directory -Force | Sort-Object { $_.FullName.Length } -Descending)
    foreach ($dir in $dirs) {
        if (-not (Get-ChildItem -LiteralPath $dir.FullName -Force | Select-Object -First 1)) {
            Remove-Item -LiteralPath $dir.FullName -Force -ErrorAction SilentlyContinue
        }
    }
}

# Puts the extracted install $New at $Target. A fresh install just moves it
# into place. An existing install is renamed aside first rather than deleted
# (the running forgo.exe can't be deleted, but it can be renamed), and is
# renamed back if the new install can't be moved into place.
function Install-ForgoDir([string]$New, [string]$Target) {
    if (-not (Test-Path -LiteralPath $Target)) {
        [System.IO.Directory]::Move($New, $Target)
        return
    }

    $backup = New-SiblingPath "old"
    $renamed = $false
    try {
        [System.IO.Directory]::Move($Target, $backup)
        $renamed = $true
    } catch {
        # Something inside is in use; fall back to swapping file by file.
    }

    if ($renamed) {
        try {
            [System.IO.Directory]::Move($New, $Target)
        } catch {
            $err = $_
            try {
                [System.IO.Directory]::Move($backup, $Target)
            } catch {
                Write-Host "warning: could not move the previous install back from $backup to $Target"
            }
            throw $err
        }
    } else {
        Install-ForgoFiles $New $Target $backup
    }
}

# Best-effort removal of renamed-aside installs, including ones left by
# earlier upgrades. Files still locked (the forgo.exe running this upgrade)
# are left for the next install or upgrade to remove.
function Remove-OldForgoDirs {
    foreach ($dir in @(Get-ChildItem -LiteralPath $InstallParent -Directory -Force -Filter "$InstallLeaf.old-*" -ErrorAction SilentlyContinue)) {
        Remove-Item -LiteralPath $dir.FullName -Recurse -Force -ErrorAction SilentlyContinue
    }
}

$goos = "windows"
# $env:PROCESSOR_ARCHITEW6432 is set instead of PROCESSOR_ARCHITECTURE when running a
# 32-bit process (e.g. 32-bit PowerShell) under WOW64 on 64-bit Windows.
$archRaw = if ($env:PROCESSOR_ARCHITEW6432) { $env:PROCESSOR_ARCHITEW6432 } else { $env:PROCESSOR_ARCHITECTURE }
switch ($archRaw) {
    "AMD64" { $goarch = "amd64" }
    "ARM64" { $goarch = "arm64" }
    default {
        Write-Error "unsupported architecture: $archRaw"
        exit 1
    }
}

$asset = "forgo-$goos-$goarch.zip"

if ($Version -eq "latest") {
    $url = "https://github.com/$Repo/releases/latest/download/$asset"
} else {
    $tag = if ($Version.StartsWith("v")) { $Version } else { "v$Version" }
    $url = "https://github.com/$Repo/releases/download/$tag/$asset"
}

Write-Host "Installing forgo ($Version) for $goos/$goarch..."
Write-Host "  from: $url"
Write-Host "  to:   $InstallDir"

$tmpZip = Join-Path ([System.IO.Path]::GetTempPath()) ("forgo-install-" + [System.Guid]::NewGuid() + ".zip")
# Extract next to the install directory so moving it into place is a rename on
# the same volume, never a cross-volume copy.
New-Item -ItemType Directory -Force $InstallParent | Out-Null
$tmpExtract = New-SiblingPath "new"

try {
    # GitHub occasionally serves a transient error (e.g. 503) for a release
    # that's still propagating, so retry a few times with backoff before
    # giving up.
    $maxAttempts = 5
    $downloaded = $false
    for ($attempt = 1; $attempt -le $maxAttempts; $attempt++) {
        try {
            $ProgressPreference = "SilentlyContinue" # large-file downloads are much faster without the progress UI
            Invoke-WebRequest -Uri $url -OutFile $tmpZip -UseBasicParsing
            $downloaded = $true
            break
        } catch {
            if ($attempt -eq $maxAttempts) {
                Write-Error "failed to download $url after $maxAttempts attempts`nCheck that '$Version' is a real forgo release for $goos/$goarch."
                exit 1
            }
            Write-Host "warning: download attempt $attempt/$maxAttempts failed, retrying..."
            Start-Sleep -Seconds ($attempt * 2)
        }
    }
    if (-not $downloaded) { exit 1 }

    if (-not (Test-Path $tmpZip) -or (Get-Item $tmpZip).Length -eq 0) {
        Write-Error "download of $url produced an empty file; try again"
        exit 1
    }

    New-Item -ItemType Directory -Force $tmpExtract | Out-Null
    try {
        Expand-Archive -Path $tmpZip -DestinationPath $tmpExtract -Force
    } catch {
        Write-Error "downloaded file wasn't a valid zip (got $((Get-Item $tmpZip).Length) bytes) -- the download may have been interrupted; try again"
        exit 1
    }

    $inner = Get-ChildItem $tmpExtract | Select-Object -First 1
    if (-not $inner) {
        Write-Error "downloaded archive was empty"
        exit 1
    }

    try {
        Install-ForgoDir $inner.FullName $InstallDir
    } catch {
        Write-Error "failed to move the new install into $InstallDir; the previous install was left in place: $_"
        exit 1
    }
    Remove-OldForgoDirs
} finally {
    Remove-Item -Force $tmpZip -ErrorAction SilentlyContinue
    Remove-Item -Recurse -Force $tmpExtract -ErrorAction SilentlyContinue
}

$installedVersion = "(unknown)"
$versionFile = Join-Path $InstallDir "FORGO_VERSION"
if (Test-Path $versionFile) { $installedVersion = (Get-Content $versionFile -Raw).Trim() }

$binDir = Join-Path $InstallDir "bin"

# Persist GOROOT for the current user.
[Environment]::SetEnvironmentVariable("GOROOT", $InstallDir, "User")

# Persist PATH for the current user, without duplicating the entry on reinstall.
$userPath = [Environment]::GetEnvironmentVariable("PATH", "User")
if (-not $userPath) { $userPath = "" }
$pathEntries = $userPath.Split(';') | Where-Object { $_ -and ($_ -ne $binDir) }
$newUserPath = (@($binDir) + $pathEntries) -join ';'
[Environment]::SetEnvironmentVariable("PATH", $newUserPath, "User")

# Reflect the change in the current session too.
$env:GOROOT = $InstallDir
$env:PATH = "$binDir;$env:PATH"

Write-Host ""
Write-Host "forgo $installedVersion installed to $InstallDir"
Write-Host ""
Write-Host "GOROOT and PATH have been set permanently for your user account."
Write-Host "Open a new terminal to pick them up there, or use this one now -- it's already updated."
Write-Host ""
Write-Host "Then verify with:"
Write-Host "  forgo version"
