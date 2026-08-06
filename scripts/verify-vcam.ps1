# scripts/verify-vcam.ps1 -- reproducible end-to-end verification of the
# DirectShow virtual camera filter (Phase 2a).
#
# What it does:
#   1. Builds the filter DLL (mycamfilter.ax) if needed (or always with -Build).
#   2. Registers it per-user (HKCU, no admin).
#   3. Builds the ring producer tmp\ringwriter.exe and the frame-flow harness
#      vcam-filter\tests\smoketest.cpp.
#   4. Starts the ring producer, waits for the ring to be live, then runs the
#      harness, which builds a filter->renderer graph and counts delivered
#      samples for 3 seconds, verifying that real ring content flows.
#   5. Stops the producer and reports PASS/FAIL.
#
# The harness exits 0 only if every check passes: filter creation, pin and
# media-type capabilities (YUY2 1280x720@30 sample=1843200), connection to a
# NullRenderer, a running graph, >=75 frames in 3s, and non-black pixels
# (i.e. actual ring content, not the black watchdog fallback).
#
# Usage:  powershell -ExecutionPolicy Bypass -File scripts\verify-vcam.ps1 [-Build] [-KeepProducer]

param(
    # Always rebuild the filter DLL even if it is already present.
    [switch]$Build,

    # Leave the ring producer running after the test finishes.
    [switch]$KeepProducer
)

$ErrorActionPreference = 'Stop'

$root   = Split-Path $PSScriptRoot -Parent
$dir    = Join-Path $root 'vcam-filter'
$base   = Join-Path $dir 'baseclasses'
$out    = Join-Path $dir 'build'
$ax     = Join-Path $out 'mycamfilter.ax'
$strm   = Join-Path $dir 'strmbase.lib'
$exe    = Join-Path $out 'smoketest.exe'
$writer = Join-Path $root 'tmp\ringwriter.exe'
$vs = & "${env:ProgramFiles(x86)}\Microsoft Visual Studio\Installer\vswhere.exe" -latest -products * -requires Microsoft.VisualStudio.Component.VC.Tools.x86.x64 -property installationPath 2>$null
$vcvars = if ($vs) { Join-Path $vs 'VC\Auxiliary\Build\vcvars64.bat' } else { $null }

if (-not $vcvars -or -not (Test-Path $vcvars)) { throw "vcvars64.bat not found (install VS2022 Desktop C++ workload)" }

function Invoke-Vc([string]$cmdline) {
    $inner = "`"$vcvars`" && $cmdline"
    & cmd /c $inner 2>&1 | ForEach-Object { Write-Host $_ }
    if ($LASTEXITCODE -ne 0) { throw "command failed (exit $LASTEXITCODE): $cmdline" }
}

# 1. Filter DLL.
if ($Build -or -not (Test-Path $ax)) {
    Write-Host "== Building filter =="
    & (Join-Path $PSScriptRoot 'build-vcam.ps1') -ErrorAction Stop
} else {
    Write-Host "== Filter present: $ax (use -Build to rebuild) =="
}

# 2. Register per-user.
Write-Host "== Registering filter =="
& cmd /c "regsvr32 /s `"$ax`"" | Out-Null
if ($LASTEXITCODE -ne 0) { throw "regsvr32 failed (exit $LASTEXITCODE): $ax" }

# Elevated processes cannot activate per-user (HKCU) COM classes, and the
# ring producer below needs SeCreateGlobalPrivilege (requires elevation).
# When running as admin, mirror the per-user registration into HKLM so the
# elevated smoke test can CoCreateInstance the filter.
$admin = ([Security.Principal.WindowsPrincipal][Security.Principal.WindowsIdentity]::GetCurrent()).IsInRole([Security.Principal.WindowsBuiltInRole]::Administrator)
if ($admin) {
    Write-Host "== Mirroring registration to HKLM (elevated run) =="
    $clsid  = '{6E0A3B2C-8D41-4F7A-9C5B-1E2F3A4B5C6D}'
    $dll    = (Get-ItemProperty -Path "Registry::HKEY_CLASSES_ROOT\CLSID\$clsid\InprocServer32" -Name '(default)').'(default)'
    $thread = (Get-ItemProperty -Path "Registry::HKEY_CLASSES_ROOT\CLSID\$clsid\InprocServer32" -Name 'ThreadingModel').ThreadingModel
    $hkBase = "Registry::HKEY_LOCAL_MACHINE\SOFTWARE\Classes\CLSID\$clsid"
    New-Item -Path $hkBase -Force | Out-Null
    New-Item -Path "$hkBase\InprocServer32" -Force | Out-Null
    Set-ItemProperty -Path "$hkBase\InprocServer32" -Name '(default)' -Value $dll
    Set-ItemProperty -Path "$hkBase\InprocServer32" -Name 'ThreadingModel' -Value $thread
    Set-ItemProperty -Path $hkBase -Name 'FriendlyName' -Value 'MyCam Camera'
    $inst = "Registry::HKEY_LOCAL_MACHINE\SOFTWARE\Classes\CLSID\{860BB310-5D01-11D0-BD3B-00A0C911CE86}\Instance\$clsid"
    New-Item -Path $inst -Force | Out-Null
    Set-ItemProperty -Path $inst -Name 'CLSID' -Value $clsid
    Set-ItemProperty -Path $inst -Name 'FriendlyName' -Value 'MyCam Camera'
}

# 3a. Ring producer (Go).
Write-Host "== Building ring producer =="
Push-Location $root
try {
    & go build -o $writer ./tmp/ringwriter
    if ($LASTEXITCODE -ne 0) { throw "go build tmp\ringwriter failed (exit $LASTEXITCODE)" }
} finally { Pop-Location }

# 3b. Frame-flow harness.
Write-Host "== Building smoke test harness =="
Push-Location $dir
try {
    $defines = '/DUNICODE /D_UNICODE /DWINVER=0x0A00 /D_WIN32_WINNT=0x0A00 /D_WIN32=1 /D_WINDOWS=1 /D_CRT_SECURE_NO_DEPRECATE /D_CRT_NONSTDC_NO_DEPRECATE'
    Invoke-Vc "cl /nologo /EHsc /O1 /MT $defines /I`"$base`" /Fo`"$out\smoketest.obj`" /Fe`"$exe`" tests\smoketest.cpp /link /SUBSYSTEM:CONSOLE strmiids.lib ole32.lib oleaut32.lib winmm.lib user32.lib `"$strm`""
} finally { Pop-Location }

# 4. Run: start producer, wait for the ring, run harness, stop producer.
Write-Host "== Running verification =="
$proc = $null
try {
    Get-Process -Name ringwriter -ErrorAction SilentlyContinue | Stop-Process -Force
    $proc = Start-Process -FilePath $writer -WindowStyle Hidden -PassThru
    Start-Sleep -Seconds 2   # let the ring mapping come up and a few frames commit

    $output = & $exe 2>&1 | ForEach-Object { "$_" }
    $code = $LASTEXITCODE
    $output | ForEach-Object { Write-Host $_ }

    Write-Host ""
    if ($code -eq 0) { Write-Host "== VERIFY PASS ==" }
    else { Write-Host "== VERIFY FAIL (exit $code) =="; exit 1 }
} finally {
    if (-not $KeepProducer) {
        if ($proc -and -not $proc.HasExited) { Stop-Process -Id $proc.Id -Force -ErrorAction SilentlyContinue }
        Get-Process -Name ringwriter -ErrorAction SilentlyContinue | Stop-Process -Force
    }
}
