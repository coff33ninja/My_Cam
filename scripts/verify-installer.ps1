# scripts/verify-installer.ps1 -- reproducible end-to-end verification of the
# Inno Setup installer (scripts/build-installer.ps1 -> bin\MyCamSetup.exe).
#
# What it does:
#   1. Builds the installer + all shipped artifacts (unless -SkipBuild) and the
#      DirectShow enumeration helper ds-check.exe.
#   2. Silent-installs bin\MyCamSetup.exe (elevated -- UAC prompt).
#   3. Verifies, against the live system:
#      - the four shipped files exist under Program Files\MyCam;
#      - the machine-wide (HKLM) DirectShow mirror written by the [Code]
#        section: CLSID FriendlyName, InprocServer32 = {app}\mycamfilter.ax,
#        ThreadingModel=Both, and the Instance key under the video-input-device
#        category;
#      - the per-user (HKCU) DirectShow registration written by the elevated
#        regsvr32 [Run] step;
#      - the MF source CLSID (HKLM) points at {app}\mycamsource.dll;
#      - FrameServer + FrameServerMonitor are running;
#      - the MF virtual camera is enumerable (vcam-register -check);
#      - the DirectShow capture device enumerates OBS-style (ds-check.exe:
#        CLSID_SystemDeviceEnum over CLSID_VideoInputDeviceCategory,
#        IAMStreamConfig pin present).
#   4. Reports PASS/FAIL and uninstalls by default (pass -KeepInstalled to
#      leave the install in place).
#
# Usage:  powershell -ExecutionPolicy Bypass -File scripts\verify-installer.ps1 [-SkipBuild] [-KeepInstalled]
# Requires Inno Setup 6 + MSVC (see scripts\install-tools.ps1) and an elevated
# context for the UAC prompts.

param(
    # Reuse the existing bin\MyCamSetup.exe instead of rebuilding it.
    [switch]$SkipBuild,

    # Leave the installed app in place instead of uninstalling at the end.
    [switch]$KeepInstalled
)

$ErrorActionPreference = 'Stop'

$root    = Split-Path $PSScriptRoot -Parent
$setupExe = Join-Path $root 'bin\MyCamSetup.exe'
$appDir  = Join-Path $env:ProgramFiles 'MyCam'
$dsCheck = Join-Path $root 'vcam-filter\build\ds-check.exe'

$dsClsid = '{6E0A3B2C-8D41-4F7A-9C5B-1E2F3A4B5C6D}'
$dsCat   = '{860BB310-5D01-11D0-BD3B-00A0C911CE86}'
$mfClsid = '{ED86EA1F-7950-407B-8C14-1FE40FD3A7C6}'

$failures = 0
function Fail([string]$msg) { Write-Host "  FAIL: $msg"; $script:failures++ }

# 1. Build.
if (-not $SkipBuild) {
    Write-Host '== Building installer (artifacts + Inno compile) =='
    & (Join-Path $PSScriptRoot 'build-installer.ps1') -ErrorAction Stop
} elseif (-not (Test-Path $setupExe)) {
    throw "installer missing: $setupExe (run without -SkipBuild)"
}
if (-not (Test-Path $dsCheck)) {
    Write-Host '== Building ds-check.exe (DirectShow enumeration helper) =='
    # -SkipFilter: the filter .ax is built by the installer build above (or
    # already present with -SkipBuild); only the enumeration helper is needed
    # here, and the .ax may be locked by a DirectShow consumer process.
    & (Join-Path $PSScriptRoot 'build-vcam.ps1') -SkipFilter -ErrorAction Stop
}
if (-not (Test-Path $dsCheck)) { throw "ds-check.exe missing: $dsCheck" }

# 2. Install (elevated).
Write-Host "== Installing $setupExe (elevated, UAC prompt) =="
$p = Start-Process -FilePath $setupExe -ArgumentList '/VERYSILENT','/NORESTART','/SUPPRESSMSGBOXES' -Verb RunAs -PassThru -Wait
if ($p.ExitCode -ne 0) { throw "installer failed (exit $($p.ExitCode))" }
Write-Host '  ok: installed'

# 3. Verify.
Write-Host '== Verifying shipped files =='
foreach ($f in 'mycam.exe','mycamfilter.ax','mycamsource.dll','vcam-register.exe') {
    if (Test-Path (Join-Path $appDir $f)) { Write-Host "  ok: $f" }
    else { Fail "$f missing under $appDir" }
}

Write-Host '== Verifying DirectShow HKLM mirror ([Code] section) =='
$dsKey = "HKLM:\SOFTWARE\Classes\CLSID\$dsClsid"
if (Test-Path $dsKey) {
    if ((Get-ItemProperty $dsKey).FriendlyName -eq 'MyCam Camera') { Write-Host '  ok: CLSID FriendlyName' }
    else { Fail 'HKLM CLSID FriendlyName' }
    $isp = Get-ItemProperty "$dsKey\InprocServer32"
    if ($isp.'(default)' -eq (Join-Path $appDir 'mycamfilter.ax')) { Write-Host '  ok: InprocServer32 = {app}\mycamfilter.ax' }
    else { Fail "HKLM InprocServer32 = $($isp.'(default)')" }
    if ($isp.ThreadingModel -eq 'Both') { Write-Host '  ok: ThreadingModel = Both' }
    else { Fail 'HKLM ThreadingModel' }
} else { Fail 'HKLM CLSID key missing' }

$instKey = "HKLM:\SOFTWARE\Classes\CLSID\$dsCat\Instance\$dsClsid"
if (Test-Path $instKey) { Write-Host '  ok: HKLM Instance key (video input device category)' }
else { Fail "HKLM Instance key missing: $instKey" }

Write-Host '== Verifying per-user DirectShow registration (elevated regsvr32) =='
$hkcuKey = "HKCU:\Software\Classes\CLSID\$dsClsid"
if (Test-Path $hkcuKey) {
    if ((Get-ItemProperty "$hkcuKey\InprocServer32").'(default)' -eq (Join-Path $appDir 'mycamfilter.ax')) { Write-Host '  ok: HKCU InprocServer32 = {app}\mycamfilter.ax' }
    else { Fail 'HKCU InprocServer32 path' }
} else { Fail 'HKCU CLSID key missing' }

Write-Host '== Verifying MF source CLSID (HKLM) =='
$mfKey = "HKLM:\SOFTWARE\Classes\CLSID\$mfClsid\InprocServer32"
if (Test-Path $mfKey) {
    if ((Get-ItemProperty $mfKey).'(default)' -eq (Join-Path $appDir 'mycamsource.dll')) { Write-Host '  ok: MF InprocServer32 = {app}\mycamsource.dll' }
    else { Fail "MF InprocServer32 = $((Get-ItemProperty $mfKey).'(default)')" }
} else { Fail 'MF HKLM CLSID key missing' }

Write-Host '== Verifying Camera Frame Server services =='
foreach ($svc in 'FrameServer','FrameServerMonitor') {
    $st = (Get-Service $svc).Status
    if ($st -eq 'Running') { Write-Host "  ok: $svc Running" }
    else { Fail "$svc not running ($st)" }
}

Write-Host '== Verifying MF virtual camera enumeration =='
$regExe = Join-Path $appDir 'vcam-register.exe'
$out = & $regExe -check 2>&1 | ForEach-Object { "$_" }
$out | ForEach-Object { Write-Host $_ }
if ($LASTEXITCODE -ne 0) { Fail 'MF virtual camera not enumerable' }

Write-Host '== Verifying DirectShow enumeration (OBS-style) =='
$out = & $dsCheck 2>&1 | ForEach-Object { "$_" }
$out | ForEach-Object { Write-Host $_ }
if ($LASTEXITCODE -ne 0) { Fail 'DirectShow capture device check failed' }

# 4. Result + optional uninstall.
Write-Host ''
if ($failures -eq 0) { Write-Host '== VERIFY PASS ==' }
else { Write-Host "== VERIFY FAIL ($failures check(s) failed) ==" }

if (-not $KeepInstalled) {
    Write-Host '== Uninstalling (elevated, UAC prompt) =='
    $un = Join-Path $appDir 'unins000.exe'
    if (Test-Path $un) {
        $p = Start-Process -FilePath $un -ArgumentList '/VERYSILENT','/SUPPRESSMSGBOXES','/NORESTART' -Verb RunAs -PassThru -Wait
        if ($p.ExitCode -ne 0) { Fail "uninstaller failed (exit $($p.ExitCode))" }
        else { Write-Host '  ok: uninstalled' }
    } else { Fail 'uninstaller not found' }
} else {
    Write-Host "Install left in place: $appDir"
}

if ($failures -eq 0) { exit 0 } else { exit 1 }
