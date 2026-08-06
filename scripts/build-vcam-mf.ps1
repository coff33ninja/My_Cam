# scripts/build-vcam-mf.ps1 -- build the Media Foundation virtual camera custom
# media source (vcam-mf/mycamsource.dll) with MSVC.
#
# Requires Visual Studio 2022 (Community is fine) with the Desktop C++
# workload and a Windows 11 SDK (10.0.26100.0 verified). MFCreateVirtualCamera
# itself needs Windows 11 22000+, but this DLL compiles on Windows 10 too.
#
# Outputs vcam-mf\build\mycamsource.dll (the COM server that FrameServer
# CoCreates as the virtual camera's custom media source) and
# vcam-mf\build\vcam-register.exe (MFCreateVirtualCamera device
# register/remove/check helper used by the installer).
# Register per-user (no admin):  DllRegisterServer (see verify-vcam-mf.ps1)
# Unregister:                    DllUnregisterServer

param(
    [switch]$Debug
)

$ErrorActionPreference = 'Stop'

$root = Split-Path $PSScriptRoot -Parent
$dir  = Join-Path $root 'vcam-mf'
$out  = Join-Path $dir 'build'
$vs = & "${env:ProgramFiles(x86)}\Microsoft Visual Studio\Installer\vswhere.exe" -latest -products * -requires Microsoft.VisualStudio.Component.VC.Tools.x86.x64 -property installationPath 2>$null
$vcvars = if ($vs) { Join-Path $vs 'VC\Auxiliary\Build\vcvars64.bat' } else { $null }

if (-not $vcvars -or -not (Test-Path $vcvars)) { throw "vcvars64.bat not found (install VS2022 Desktop C++ workload)" }

# /MT = static CRT so the DLL is self-contained inside FrameServer's process.
$crt = if ($Debug) { '/MTd /Od /Zi' } else { '/MT /O1' }
$define = '/DUNICODE /D_UNICODE /DWINVER=0x0A00 /D_WIN32_WINNT=0x0A00 /D_WIN32=1 /D_WINDOWS=1 /D_CRT_SECURE_NO_DEPRECATE /D_CRT_NONSTDC_NO_DEPRECATE'

function Invoke-Vc($cmdline) {
    $inner = "`"$vcvars`" && $cmdline"
    & cmd /c $inner 2>&1 | ForEach-Object { Write-Host $_ }
    if ($LASTEXITCODE -ne 0) { throw "command failed (exit $LASTEXITCODE): $cmdline" }
}

# FrameServer keeps the custom media source DLL mapped while the virtual camera
# device is registered, so a rebuild after a verify run (device left registered)
# hits LNK1104. Detect that, restart FrameServer elevated (UAC prompt), and
# retry once. FrameServer is the only process that loads this DLL.
function Invoke-VcRetryFrameServer($cmdline) {
    $inner = "`"$vcvars`" && $cmdline"
    $out = & cmd /c $inner 2>&1
    $out | ForEach-Object { Write-Host $_ }
    if ($LASTEXITCODE -eq 0) { return }
    if (($out -join "`n") -notmatch 'LNK1104') { throw "command failed (exit $LASTEXITCODE): $cmdline" }

    Write-Host '  output DLL is locked (FrameServer has it mapped) - restarting FrameServer (UAC prompt) and retrying...'
    $elev = "Restart-Service FrameServer -Force -ErrorAction SilentlyContinue; Start-Service FrameServer -ErrorAction SilentlyContinue; exit 0"
    $svc = Start-Process powershell -Verb RunAs -ArgumentList '-NoProfile','-Command',$elev -PassThru -Wait
    Start-Sleep -Seconds 3
    $out = & cmd /c $inner 2>&1
    $out | ForEach-Object { Write-Host $_ }
    if ($LASTEXITCODE -ne 0) { throw "command failed after FrameServer restart (exit $LASTEXITCODE): $cmdline" }
}

New-Item -ItemType Directory -Path $out -Force | Out-Null
Write-Host 'Building mycamsource.dll...'
Push-Location $dir
try {
    # mfsensorgroup.lib provides MFCreateVirtualCamera + sensor profile APIs;
    # mfuuid.lib provides the MF GUIDs/IIDs; mfplat.lib the core MF functions.
    $link = "/link /DEF:mycamsource.def mfplat.lib mfsensorgroup.lib mfuuid.lib ole32.lib oleaut32.lib advapi32.lib user32.lib"
    Invoke-VcRetryFrameServer "cl /nologo /LD $crt $define mycamsource.cpp /Fe:build\mycamsource.dll $link"
} finally { Pop-Location }

Write-Host 'Building vcam-register.exe...'
Push-Location $dir
try {
    Invoke-Vc "cl /nologo /EHsc $crt $define tests\vcam-register.cpp /Fo:build\vcam-register.obj /Fe:build\vcam-register.exe /link mfsensorgroup.lib mfplat.lib mf.lib mfuuid.lib ole32.lib oleaut32.lib advapi32.lib"
} finally { Pop-Location }

Write-Host "Built: $out\mycamsource.dll"
Write-Host "Built: $out\vcam-register.exe"
Write-Host 'Register/unregister:  see scripts\verify-vcam-mf.ps1'
