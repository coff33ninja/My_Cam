# scripts/test-pc-capabilities.ps1 -- measure whether THIS PC's live conversion
# pipeline can sustain the negotiated source qualities, or whether the PC itself
# is the frame-rate bottleneck.
#
# Background: the companion decodes every negotiated source (up to 8K) and
# downscales it to the fixed 1280x720 vcam ring + MJPEG preview on the fly
# (internal/receiver/decode.go). On a weak PC that conversion itself can cap
# fps; on a strong one (e.g. the R7 2700X home PC) it has ample headroom. This
# script reproduces the exact ffmpeg pipeline the companion runs -- decode,
# scale to 720p, MJPEG encode, all concurrent -- with a synthetic H.264 source
# per quality, and reports the sustained fps each one achieves. If a quality
# scores < ~30 fps, that quality would stutter on this PC regardless of the
# phone.
#
# It also prints the host's hardware (CPU, cores, RAM, GPU, disk, network
# adapters) so results can be compared across machines.
#
# Usage:  powershell -ExecutionPolicy Bypass -File scripts\test-pc-capabilities.ps1
#         powershell -ExecutionPolicy Bypass -File scripts\test-pc-capabilities.ps1 -Qualities 1080p,4K
#         powershell -ExecutionPolicy Bypass -File scripts\test-pc-capabilities.ps1 -Qualities 8K -Seconds 5
#
# Requires ffmpeg on PATH (the same binary mycam.exe shells out to).
# Work files (synthetic sources) are written to $env:TEMP\mycam-capbench and
# removed afterwards unless -KeepFiles is given.

param(
    # Which source qualities to bench, comma/space separated. Default all:
    # '240p,360p,480p,720p,1080p,2K,4K,8K'.
    [string]$Qualities = '240p,360p,480p,720p,1080p,2K,4K,8K',

    # Seconds of synthetic source per quality (default 10; longer = steadier avg).
    [int]$Seconds = 10,

    # Keep the generated test sources instead of deleting them.
    [switch]$KeepFiles,

    # Don't clean up ffmpeg temp files if a run fails (debugging).
    [switch]$Debug,

    # Skip the system-specs printout (saves a few seconds of WMI queries).
    [switch]$SkipSpecs
)

$ErrorActionPreference = 'Stop'

if (-not (Get-Command ffmpeg -ErrorAction SilentlyContinue)) {
    throw "ffmpeg not found on PATH (mycam.exe needs it at runtime too)"
}

$sizes = @{
    '240p'  = '426x240'
    '360p'  = '640x360'
    '480p'  = '854x480'
    '720p'  = '1280x720'
    '1080p' = '1920x1080'
    '2K'    = '2560x1440'
    '4K'    = '3840x2160'
    '8K'    = '7680x4320'
}
$fpsTarget = 30

$work = Join-Path $env:TEMP 'mycam-capbench'
New-Item -ItemType Directory -Path $work -Force | Out-Null

# Synthetic H.264 source at a given quality, matching how the phone encodes:
# H.264, yuv420p, zerolatency, closed GOP. Deterministic test pattern so the
# decode cost is reproducible.
function New-Source {
    param([string]$Size, [string]$Path, [int]$Secs)
    if (-not (Test-Path $Path)) {
        $srcSpec = "testsrc2=size=${Size}:rate=${fpsTarget}"
        & ffmpeg -y -hide_banner -loglevel error -f lavfi `
            -i $srcSpec `
            -c:v libx264 -preset veryfast -tune zerolatency -g $fpsTarget `
            -pix_fmt yuv420p -t $Secs $Path
        if ($LASTEXITCODE -ne 0) { throw "ffmpeg source generation failed for $Size (exit $LASTEXITCODE)" }
    }
}

# Measure sustained fps through the companion's exact chained pipeline:
#   ffmpeg1: H.264 -> scale to 1280x720 (lanczos) -> rawvideo YUY2 on stdout
#   ffmpeg2: rawvideo -> MJPEG q:v 3 -> file
# Both run concurrently (as in decode.go), so CPU contention is real. Frames
# output = JPEG SOI markers in ffmpeg2's result.
function Test-Pipeline {
    param([string]$Label, [string]$Size, [string]$Src, [string]$MpegOut)
    $vf = 'scale=1280:720:force_original_aspect_ratio=decrease:flags=lanczos,pad=1280:720:(ow-iw)/2:(oh-ih)/2,fps=30'
    $cmd = "ffmpeg -hide_banner -loglevel error -probesize 32 -analyzeduration 0 " +
           "-f h264 -i `"$Src`" -map 0:v:0 -vf `"$vf`" -c:v rawvideo -pix_fmt yuyv422 -f rawvideo pipe:1 | " +
           "ffmpeg -hide_banner -loglevel error -f rawvideo -pix_fmt yuyv422 -video_size 1280x720 " +
           "-framerate 30 -i pipe:0 -c:v mjpeg -q:v 3 -f mjpeg -y `"$MpegOut`""
    $sw = [System.Diagnostics.Stopwatch]::StartNew()
    cmd /c $cmd
    if ($LASTEXITCODE -ne 0) { throw "ffmpeg chained pipeline failed for $Size (exit $LASTEXITCODE)" }
    $sw.Stop()
    $bytes = [System.IO.File]::ReadAllBytes($MpegOut)
    $frames = 0
    for ($i = 0; $i -lt $bytes.Length - 1; $i++) {
        if ($bytes[$i] -eq 0xFF -and $bytes[$i + 1] -eq 0xD8) { $frames++ }
    }
    [pscustomobject]@{
        Quality = $Label
        Frames  = $frames
        Secs    = [math]::Round($sw.Elapsed.TotalSeconds, 2)
        FPS     = if ($sw.Elapsed.TotalSeconds -gt 0) { [math]::Round($frames / $sw.Elapsed.TotalSeconds, 1) } else { 0 }
    }
}

# Print host hardware summary (CPU, RAM, GPU, disk, network) so bench results
# are comparable across machines. Swallows individual WMI failures -- a missing
# adapter or GPU should not abort the bench.
function Show-SystemSpecs {
    Write-Host '=== Host specs ===' -ForegroundColor Cyan
    try {
        $cs   = Get-CimInstance Win32_ComputerSystem
        $cpu  = Get-CimInstance Win32_Processor
        $os   = Get-CimInstance Win32_OperatingSystem
        Write-Host ("Host:        {0}" -f $env:COMPUTERNAME)
        Write-Host ("OS:          {0} ({1})" -f $os.Caption, $os.Version)
        Write-Host ("CPU:         {0}" -f $cpu.Name.Trim())
        $phys = $cpu.NumberOfCores; $log = $cpu.NumberOfLogicalProcessors
        Write-Host ("Cores:       {0} physical / {1} logical" -f $phys, $log)
        $ramGB = [math]::Round($cs.TotalPhysicalMemory / 1GB, 1)
        $freeGB = [math]::Round($os.FreePhysicalMemory / 1MB, 1)
        Write-Host ("RAM:         {0} GB total / {1} GB free" -f $ramGB, $freeGB)
    } catch {
        Write-Host ("CPU/RAM/OS:  unavailable ({0})" -f $_.Exception.Message) -ForegroundColor Yellow
    }
    try {
        $gpu = @(Get-CimInstance Win32_VideoController | ForEach-Object { $_.Name })
        Write-Host ("GPU:         {0}" -f ($(if ($gpu.Count) { $gpu -join '; ' } else { 'none reported' })))
    } catch {
        Write-Host "GPU:         unavailable" -ForegroundColor Yellow
    }
    try {
        $disks = @(Get-CimInstance Win32_LogicalDisk -Filter "DriveType=3" | ForEach-Object {
            "{0} {1} GB free / {2} GB" -f $_.DeviceID, [math]::Round($_.FreeSpace / 1GB, 0), [math]::Round($_.Size / 1GB, 0)
        })
        Write-Host ("Disk:        {0}" -f $(if ($disks.Count) { $disks -join '; ' } else { 'none reported' }))
    } catch {
        Write-Host "Disk:        unavailable" -ForegroundColor Yellow
    }
    try {
        $nets = @(Get-NetAdapter | Where-Object Status -eq 'Up' | ForEach-Object {
            $speed = if ($_.LinkSpeed) { $_.LinkSpeed } else { '?' }
            "{0} ({1}) {2}" -f $_.Name, $_.InterfaceDescription, $speed
        })
        Write-Host ("Network:     {0}" -f $(if ($nets.Count) { $nets -join '; ' } else { 'no up adapter' }))
    } catch {
        Write-Host "Network:     unavailable" -ForegroundColor Yellow
    }
    Write-Host ''
}

Write-Host "PC capability bench: $([System.Environment]::ProcessorCount) logical CPUs on $env:COMPUTERNAME" -ForegroundColor Cyan
Write-Host "Companion pipeline target: >= $fpsTarget fps (anything below = this PC would stutter at that quality)" -ForegroundColor Cyan
Write-Host ''
if (-not $SkipSpecs) { Show-SystemSpecs }

$rows = @()
foreach ($q in ($Qualities -split '[,\s]+' | Where-Object { $_ })) {
    if (-not $sizes.ContainsKey($q)) {
        Write-Warning "Unknown quality '$q' (valid: $($sizes.Keys -join ', ')); skipping"
        continue
    }
    $size = $sizes[$q]
    $src = Join-Path $work "src_${q}_${Seconds}s.h264"
    $out = Join-Path $work "chain_$q.mjpeg"
    Write-Host "Benchmarking $q ($size)... " -NoNewline
    try {
        New-Source $size $src $Seconds
        $r = Test-Pipeline $q $size $src $out
        $ok = if ($r.FPS -ge $fpsTarget) { 'PASS' } else { 'FAIL' }
        Write-Host "$($r.FPS) fps ($($r.Frames) frames / $($r.Secs)s) [$ok]" -ForegroundColor ($(if ($ok -eq 'PASS') { 'Green' } else { 'Red' }))
        $rows += $r | Select-Object Quality, FPS, Frames, Secs, @{n='Result';e={$ok}}
    } catch {
        Write-Host "ERROR: $_" -ForegroundColor Red
        if (-not $Debug) { Remove-Item $src, $out -ErrorAction SilentlyContinue }
    }
}

Write-Host ''
Write-Host 'Summary:' -ForegroundColor Cyan
$rows | Format-Table -AutoSize

if (-not $KeepFiles -and -not $Debug) {
    Remove-Item $work -Recurse -Force -ErrorAction SilentlyContinue
}

$fails = @($rows | Where-Object { $_.Result -eq 'FAIL' })
if ($fails.Count -gt 0) {
    Write-Host "This PC can NOT sustain $($fails.Quality -join ', ') at $fpsTarget fps through the companion pipeline." -ForegroundColor Red
    exit 1
}
Write-Host "This PC sustains all tested qualities at >= $fpsTarget fps through the companion pipeline." -ForegroundColor Green
exit 0
