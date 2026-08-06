# scripts/install-tools.ps1 -- provision the build/verify toolchain for My_Cam.
#
# Installs (idempotent -- already-present tools are skipped):
#   * Visual Studio 2022 Build Tools  -- Desktop C++ workload (VC toolset v143)
#     + Windows 11 SDK (10.0.26100.0). Needed by scripts\build-vcam.ps1 and
#     scripts\build-vcam-mf.ps1 (DirectShow / Media Foundation backends).
#   * Go 1.26+  -- needed by scripts\verify-vcam*.ps1 (ring producer) and
#     `go build ./cmd/mycam`.
#   * ffmpeg  -- the decode pipeline's sole external binary; must be on PATH.
#   * Inno Setup 6  -- compiles the Windows installer (scripts\build-installer.ps1).
#
# Requires an elevated shell (the VS workload and machine-wide registration
# paths need admin) and winget (Windows 10 1809+ / Windows 11).
#
# Usage:  powershell -ExecutionPolicy Bypass -File scripts\install-tools.ps1
# Flags:  -SkipVs / -SkipGo / -SkipFfmpeg / -SkipInno to skip any one tool.
#
# After this completes, run scripts\build-vcam.ps1 and scripts\build-vcam-mf.ps1
# (then scripts\verify-vcam*.ps1) as described in README.md.

param(
    [switch]$SkipVs,
    [switch]$SkipGo,
    [switch]$SkipFfmpeg,
    [switch]$SkipInno
)

$ErrorActionPreference = 'Stop'

# Check we're elevated: the VS Build Tools workload install and the machine-wide
# MF registration later both need an admin token.
$isAdmin = ([Security.Principal.WindowsPrincipal][Security.Principal.WindowsIdentity]::GetCurrent()).IsInRole([Security.Principal.WindowsBuiltInRole]::Administrator)
if (-not $isAdmin) {
    Write-Host 'ERROR: install-tools.ps1 must run elevated (the VS workload install needs admin).' -ForegroundColor Red
    exit 1
}

if (-not (Get-Command winget -ErrorAction SilentlyContinue)) {
    Write-Host 'ERROR: winget not found. Install App Installer (Windows 10 1809+/11) and re-run.' -ForegroundColor Red
    exit 1
}

function Test-VsHasVcTools {
    $vswhere = Join-Path ${env:ProgramFiles(x86)} 'Microsoft Visual Studio\Installer\vswhere.exe'
    if (-not (Test-Path $vswhere)) { return $false }
    $path = & $vswhere -latest -products * -requires Microsoft.VisualStudio.Workload.VCTools -property installationPath 2>$null
    if (-not $path) { return $false }
    $vcvars = Join-Path $path 'VC\Auxiliary\Build\vcvars64.bat'
    $sdk = Get-ChildItem 'C:\Program Files (x86)\Windows Kits\10\Include' -Directory -ErrorAction SilentlyContinue |
        Where-Object { $_.Name -match '^10\.0\.' } |
        Sort-Object { [version]$_.Name } -Descending | Select-Object -First 1
    Write-Host "  VS2022 Build Tools found: $path"
    Write-Host "  Windows SDK include: $($sdk.Name)"
    return (Test-Path $vcvars)
}

function Test-Go {
    $cmd = Get-Command go -ErrorAction SilentlyContinue
    if (-not $cmd) { return $false }
    $v = go version
    Write-Host "  go found: $v"
    return $true
}

function Test-Ffmpeg {
    $cmd = Get-Command ffmpeg -ErrorAction SilentlyContinue
    if ($cmd) { Write-Host "  ffmpeg found: $($cmd.Source)"; return $true }
    # Gyan.FFmpeg registers the bin dir on PATH after a new session; check the
    # known install location too so a fresh install isn't re-run pointlessly.
    $known = Get-ChildItem "$env:LOCALAPPDATA\Microsoft\WinGet\Links" -Filter 'ffmpeg.exe' -ErrorAction SilentlyContinue
    if ($known) { Write-Host "  ffmpeg found (winget link, PATH update pending): $($known.FullName)"; return $true }
    return $false
}

function Test-InnoSetup {
    $cmd = Get-Command ISCC.exe -ErrorAction SilentlyContinue
    if ($cmd) { Write-Host "  Inno Setup found: $($cmd.Source)"; return $true }
    $paths = @(
        (Join-Path ${env:ProgramFiles(x86)} 'Inno Setup 6\ISCC.exe'),
        (Join-Path $env:LOCALAPPDATA 'Programs\Inno Setup 6\ISCC.exe')
    )
    $hit = $paths | Where-Object { Test-Path $_ } | Select-Object -First 1
    if ($hit) { Write-Host "  Inno Setup found: $hit"; return $true }
    return $false
}

$failures = @()

# --- 1. Visual Studio 2022 Build Tools + Desktop C++ workload + Windows 11 SDK ---
if ($SkipVs) {
    Write-Host '== Skipping Visual Studio Build Tools (-SkipVs) =='
} elseif (Test-VsHasVcTools) {
    Write-Host '== Visual Studio Build Tools already installed =='
} else {
    Write-Host '== Installing Visual Studio 2022 Build Tools (Desktop C++ + Windows 11 SDK 10.0.26100) =='
    Write-Host '  This downloads several GB and takes a while; a reboot may be requested.'
    $args = '--wait --quiet --norestart --add Microsoft.VisualStudio.Workload.VCTools --add Microsoft.VisualStudio.Component.Windows11SDK.26100 --includeRecommended'
    & winget install --id Microsoft.VisualStudio.2022.BuildTools --accept-source-agreements --accept-package-agreements --override $args
    if ($LASTEXITCODE -ne 0) {
        $failures += "winget install Microsoft.VisualStudio.2022.BuildTools (exit $LASTEXITCODE)"
    } elseif (-not (Test-VsHasVcTools)) {
        $failures += 'VS2022 Build Tools installed but VC tools / SDK still not detectable'
    }
}

# --- 2. Go -----------------------------------------------------------------------
if ($SkipGo) {
    Write-Host '== Skipping Go (-SkipGo) =='
} elseif (Test-Go) {
    Write-Host '== Go already installed =='
} else {
    Write-Host '== Installing Go (latest) =='
    & winget install --id GoLang.Go --accept-source-agreements --accept-package-agreements
    if ($LASTEXITCODE -ne 0) { $failures += "winget install GoLang.Go (exit $LASTEXITCODE)" }
}

# --- 3. ffmpeg --------------------------------------------------------------------
if ($SkipFfmpeg) {
    Write-Host '== Skipping ffmpeg (-SkipFfmpeg) =='
} elseif (Test-Ffmpeg) {
    Write-Host '== ffmpeg already installed =='
} else {
    Write-Host '== Installing ffmpeg =='
    & winget install --id Gyan.FFmpeg --accept-source-agreements --accept-package-agreements
    if ($LASTEXITCODE -ne 0) { $failures += "winget install Gyan.FFmpeg (exit $LASTEXITCODE)" }
}

# --- 4. Inno Setup (compiles the Windows installer) -------------------------------
if ($SkipInno) {
    Write-Host '== Skipping Inno Setup (-SkipInno) =='
} elseif (Test-InnoSetup) {
    Write-Host '== Inno Setup already installed =='
} else {
    Write-Host '== Installing Inno Setup 6 =='
    & winget install --id JRSoftware.InnoSetup --accept-source-agreements --accept-package-agreements
    if ($LASTEXITCODE -ne 0) { $failures += "winget install JRSoftware.InnoSetup (exit $LASTEXITCODE)" }
}

Write-Host ''
if ($failures.Count -gt 0) {
    Write-Host '== INSTALL-TOOLS FAILED ==' -ForegroundColor Red
    $failures | ForEach-Object { Write-Host "  - $_" -ForegroundColor Red }
    exit 1
}

Write-Host '== INSTALL-TOOLS OK ==' -ForegroundColor Green
Write-Host 'Next:'
Write-Host '  powershell -File scripts\build-vcam.ps1'
Write-Host '  powershell -File scripts\build-vcam-mf.ps1'
Write-Host 'If ffmpeg was just installed, open a NEW shell so it is on PATH, then run the verify scripts.'
