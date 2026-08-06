# scripts/verify-vcam-mf.ps1 -- reproducible end-to-end verification of the
# Media Foundation virtual camera backend (Phase 2c).
#
# What it does:
#   1. Builds the source DLL (vcam-mf\build\mycamsource.dll) if needed (or
#      always with -Build). Registers its CLSID machine-wide (HKLM) via an
#      elevated regsvr32 (UAC prompt). The FrameServer pipeline runs as a
#      service account (NT AUTHORITY\LocalService) that only sees machine-wide
#      COM classes, so HKCU-only registration is NOT enough for the device.
#   2. Registers + activates the virtual camera device through
#      MFCreateVirtualCamera/IMFVirtualCamera::Start (System lifetime,
#      CurrentUser access), then verifies it is enumerable via
#      MFEnumDeviceSources. The camera persists after this process exits so it
#      can be opened in real apps (Teams, browser webcam pickers).
#   3. Builds the ring producer tmp\ringwriter.exe and the in-process harness
#      vcam-mf\tests\mf-smoketest.cpp.
#   4. Starts the ring producer, waits for the ring to be live, then runs the
#      harness, which activates the source by CLSID, installs an allocator,
#      starts it, and pulls 12 samples, verifying full 1280x720 YUY2 frames
#      carrying real ring content.
#   5. Stops the producer and reports PASS/FAIL.
#
# Notes:
#   * The Windows Camera Frame Server service (FrameServer) must be running.
#     On camera-less machines it is Stopped/Manual; start it once as admin:
#       Start-Service FrameServer
#     (IMFVirtualCamera::Start fails with ERROR_PATH_NOT_FOUND otherwise.)
#   * The harness exits 0 only if every check passes: media source activation,
#     the IMFMediaSourceEx/IMFGetService/IKsControl/IMFSampleAllocatorControl
#     contract, stream attributes (PINNAME_VIDEO_CAPTURE, frameserver shared),
#     the presentation descriptor (single selected stream, YUY2 1280x720@30),
#     sample delivery (12/12, 1843200 bytes each), and real ring content.
#
# The device is left registered by default so the user can verify in a real
# app. Pass -RemoveDevice to unregister it after the run.
#
# Usage:  powershell -ExecutionPolicy Bypass -File scripts\verify-vcam-mf.ps1 [-Build] [-KeepProducer] [-RemoveDevice]

param(
    # Always rebuild the source DLL even if it is already present.
    [switch]$Build,

    # Leave the ring producer running after the test finishes.
    [switch]$KeepProducer,

    # Remove the virtual camera device (IMFVirtualCamera::Remove) after the run.
    [switch]$RemoveDevice
)

$ErrorActionPreference = 'Stop'

$root     = Split-Path $PSScriptRoot -Parent
$dir      = Join-Path $root 'vcam-mf'
$out      = Join-Path $dir 'build'
$dll      = Join-Path $out 'mycamsource.dll'
$exe      = Join-Path $out 'mf-smoketest.exe'
$register = Join-Path $out 'vcam-register.exe'
$writer   = Join-Path $root 'tmp\ringwriter.exe'
$vs = & "${env:ProgramFiles(x86)}\Microsoft Visual Studio\Installer\vswhere.exe" -latest -products * -requires Microsoft.VisualStudio.Component.VC.Tools.x86.x64 -property installationPath 2>$null
$vcvars   = if ($vs) { Join-Path $vs 'VC\Auxiliary\Build\vcvars64.bat' } else { $null }
$clsidKey = 'HKLM:\SOFTWARE\Classes\CLSID\{ED86EA1F-7950-407B-8C14-1FE40FD3A7C6}'

if (-not $vcvars -or -not (Test-Path $vcvars)) { throw "vcvars64.bat not found (install VS2022 Desktop C++ workload)" }

function Invoke-Vc([string]$cmdline) {
    $inner = "`"$vcvars`" && $cmdline"
    & cmd /c $inner 2>&1 | ForEach-Object { Write-Host $_ }
    if ($LASTEXITCODE -ne 0) { throw "command failed (exit $LASTEXITCODE): $cmdline" }
}

# 1. Source DLL.
if ($Build -or -not (Test-Path $dll)) {
    Write-Host "== Building MF source DLL =="
    & (Join-Path $PSScriptRoot 'build-vcam-mf.ps1') -ErrorAction Stop
} else {
    Write-Host "== Source DLL present: $dll (use -Build to rebuild) =="
}

# 2. Register the source CLSID machine-wide (HKLM) -- required for the
#    FrameServer service account. Elevated (UAC prompt may appear).
Write-Host "== Registering source CLSID (HKLM, elevated) =="
$cmd = "& regsvr32 /s '$dll'; exit `$LASTEXITCODE"
$regsvc = Start-Process powershell -Verb RunAs -ArgumentList '-NoProfile','-Command',$cmd -PassThru -Wait
if ($regsvc.ExitCode -ne 0) { throw "elevated regsvr32 failed (exit $($regsvc.ExitCode))" }
if (-not (Test-Path $clsidKey)) { throw "HKLM CLSID key missing after regsvr32 (declined UAC?): $clsidKey" }
Write-Host "  ok: HKLM CLSID present"

# 3a. Ring producer (Go).
Write-Host "== Building ring producer =="
Push-Location $root
try {
    & go build -o $writer ./tmp/ringwriter
    if ($LASTEXITCODE -ne 0) { throw "go build tmp\ringwriter failed (exit $LASTEXITCODE)" }
} finally { Pop-Location }

# 3b. In-process harness + device registration helper.
Write-Host "== Building MF harness and register helper =="
Push-Location $dir
try {
    Invoke-Vc "cl /nologo /EHsc /O1 /MT /Fo`"$out\mf-smoketest.obj`" /Fe`"$exe`" tests\mf-smoketest.cpp /link mfplat.lib mfuuid.lib ole32.lib oleaut32.lib"
    Invoke-Vc "cl /nologo /EHsc /O1 /MT /Fo`"$out\vcam-register.obj`" /Fe`"$register`" tests\vcam-register.cpp /link mfsensorgroup.lib mfplat.lib mf.lib mfuuid.lib ole32.lib oleaut32.lib advapi32.lib"
} finally { Pop-Location }

# 4. Register + activate the virtual camera device (idempotent: re-opens the
#    existing camera with the same parameters). System lifetime persists it.
Write-Host "== Registering virtual camera device =="
$regOut = & $register 2>&1 | ForEach-Object { "$_" }
$regCode = $LASTEXITCODE
$regOut | ForEach-Object { Write-Host $_ }
if ($regCode -ne 0) { throw "vcam-register failed (exit $regCode)" }

# 5. Run the in-process frame-flow harness against a live ring.
Write-Host "== Running frame-flow harness =="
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

# 6. Optional cleanup of the device.
if ($RemoveDevice) {
    Write-Host "== Removing virtual camera device =="
    $rmOut = & $register -remove 2>&1 | ForEach-Object { "$_" }
    $rmOut | ForEach-Object { Write-Host $_ }
} else {
    Write-Host ""
    Write-Host "Virtual camera left registered: MyCam Camera"
    Write-Host "Verify in a real app (Teams / browser webcam picker). Use -RemoveDevice to unregister."
}
