# scripts/build-vcam.ps1 -- build the DirectShow virtual camera filter with MSVC.
#
# Requires Visual Studio 2022 (Community is fine) with the Desktop C++
# workload and a Windows 10/11 SDK (10.0.26100.0 verified).
#
# Outputs vcam-filter\build\mycamfilter.ax (the registerable filter DLL).
# Register per-user (no admin):  regsvr32 vcam-filter\build\mycamfilter.ax
# Unregister:                    regsvr32 /u vcam-filter\build\mycamfilter.ax

param(
    [switch]$Debug
)

$ErrorActionPreference = 'Stop'

$root = Split-Path $PSScriptRoot -Parent
$dir = Join-Path $root 'vcam-filter'
$base = Join-Path $dir 'baseclasses'
$out = Join-Path $dir 'build'
$vs = & "${env:ProgramFiles(x86)}\Microsoft Visual Studio\Installer\vswhere.exe" -latest -products * -requires Microsoft.VisualStudio.Component.VC.Tools.x86.x64 -property installationPath 2>$null
$vcvars = if ($vs) { Join-Path $vs 'VC\Auxiliary\Build\vcvars64.bat' } else { $null }

if (-not $vcvars -or -not (Test-Path $vcvars)) { throw "vcvars64.bat not found (install VS2022 Desktop C++ workload)" }
if (-not (Test-Path $base)) { throw "base classes not found: $base" }

# Common compiler flags. /MT = static CRT so the DLL is self-contained inside
# consumer processes (OBS loads it into its own process).
$crt = if ($Debug) { '/MTd /Od /Zi' } else { '/MT /O1' }
$define = '/DUNICODE /D_UNICODE /DWINVER=0x0A00 /D_WIN32_WINNT=0x0A00 /D_WIN32=1 /D_WINDOWS=1 /D_CRT_SECURE_NO_DEPRECATE /D_CRT_NONSTDC_NO_DEPRECATE'

function Invoke-Vc($cmdline) {
    $inner = "`"$vcvars`" && $cmdline"
    & cmd /c $inner 2>&1 | ForEach-Object { Write-Host $_ }
    if ($LASTEXITCODE -ne 0) { throw "command failed (exit $LASTEXITCODE): $cmdline" }
}

# 1. Build the DirectShow base classes once into strmbase.lib (vendored source).
$strmbase = Join-Path $dir 'strmbase.lib'
if (-not (Test-Path $strmbase)) {
    Write-Host 'Building strmbase.lib (DirectShow base classes)...'
    Push-Location $dir
    try {
        Invoke-Vc "cl /nologo /c $crt $define /Ibaseclasses baseclasses\*.cpp && lib /nologo /out:strmbase.lib *.obj"
    } finally { Pop-Location }
} else {
    Write-Host "Using existing $strmbase"
}

# 2. Build the filter DLL.
New-Item -ItemType Directory -Path $out -Force | Out-Null
Write-Host 'Building mycamfilter.ax...'
Push-Location $dir
try {
    $link = "/link /DEF:mycamfilter.def strmbase.lib strmiids.lib ole32.lib oleaut32.lib user32.lib gdi32.lib advapi32.lib winmm.lib"
    Invoke-Vc "cl /nologo /LD $crt $define /Ibaseclasses mycamfilter.cpp /Fe:build\mycamfilter.ax $link"
} finally { Pop-Location }

Write-Host "Built: $out\mycamfilter.ax"
Write-Host 'Register per-user:  regsvr32  build\mycamfilter.ax'
Write-Host 'Unregister:         regsvr32 /u build\mycamfilter.ax'
