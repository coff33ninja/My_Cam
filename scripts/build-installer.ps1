# scripts/build-installer.ps1 -- build the MyCam Windows installer into bin\.
#
# Builds the three artifacts (DirectShow filter, MF source + device helper, Go
# companion) unless -SkipBuild, then compiles installer\installer.iss with Inno
# Setup's ISCC.exe.
#
# Requires: scripts\install-tools.ps1 (VS2022, Go) and Inno Setup 6
#   (winget install JRSoftware.InnoSetup).
#
# Output: bin\MyCamSetup.exe -- elevated installer that deploys to Program
# Files\MyCam, registers both virtual-camera backends machine-wide, creates the
# MF virtual camera device, and creates Start Menu + optional desktop shortcuts.

param(
    [switch]$SkipBuild
)

$ErrorActionPreference = 'Stop'

$root = Split-Path $PSScriptRoot -Parent
$iss  = Join-Path $root 'installer\installer.iss'

# --- 1. Build artifacts (unless told to reuse existing outputs) -----------------
if (-not $SkipBuild) {
    Write-Host '== Building DirectShow filter =='
    & (Join-Path $root 'scripts\build-vcam.ps1')
    Write-Host '== Building Media Foundation source + device helper =='
    & (Join-Path $root 'scripts\build-vcam-mf.ps1')
    Write-Host '== Building Go PC companion =='
    & (Join-Path $root 'scripts\build-mycam.ps1')
}

# --- 2. Sanity-check the artifacts the installer ships --------------------------
$need = @(
    (Join-Path $root 'bin\mycam.exe'),
    (Join-Path $root 'vcam-filter\build\mycamfilter.ax'),
    (Join-Path $root 'vcam-mf\build\mycamsource.dll'),
    (Join-Path $root 'vcam-mf\build\vcam-register.exe')
)
foreach ($f in $need) {
    if (-not (Test-Path $f)) { throw "missing artifact for installer: $f (run without -SkipBuild)" }
}

# --- 3. Locate ISCC.exe -----------------------------------------------------------
$iscc = Get-Command ISCC.exe -ErrorAction SilentlyContinue
$isccPath = if ($iscc) { $iscc.Source } else { $null }
if (-not $isccPath) {
    $candidates = @(
        (Join-Path ${env:ProgramFiles(x86)} 'Inno Setup 6\ISCC.exe'),
        (Join-Path $env:LOCALAPPDATA 'Programs\Inno Setup 6\ISCC.exe')
    )
    $isccPath = $candidates | Where-Object { Test-Path $_ } | Select-Object -First 1
}
if (-not $isccPath) {
    throw 'Inno Setup not found (winget install JRSoftware.InnoSetup), and ISCC.exe not on PATH.'
}

# --- 4. Compile --------------------------------------------------------------------
Write-Host "Compiling installer with: $isccPath"
& $isccPath $iss
if ($LASTEXITCODE -ne 0) { throw "ISCC failed (exit $LASTEXITCODE)" }

$setup = Join-Path $root 'bin\MyCamSetup.exe'
if (-not (Test-Path $setup)) { throw "expected installer not found: $setup" }
$mb = [math]::Round((Get-Item $setup).Length / 1MB, 1)
Write-Host "Built: $setup ($mb MB)"
Write-Host 'Run it (elevated) to install:  .\bin\MyCamSetup.exe'
