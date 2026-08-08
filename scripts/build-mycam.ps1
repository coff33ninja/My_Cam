# scripts/build-mycam.ps1 -- build the My_Cam PC companion Go binary into bin\.
#
# Requires Go 1.26+ (see scripts\install-tools.ps1). ffmpeg must be on PATH at
# runtime, not build time.
#
# Outputs bin\mycam.exe (the release binary).
# Run it from an elevated terminal: it creates the Global\MyCamVcam shared ring,
# which requires SeCreateGlobalPrivilege.

param(
    [switch]$Debug
)

$ErrorActionPreference = 'Stop'

$root = Split-Path $PSScriptRoot -Parent
$out  = Join-Path $root 'bin'

if (-not (Get-Command go -ErrorAction SilentlyContinue)) {
    throw "go not found on PATH (install via scripts\install-tools.ps1)"
}

New-Item -ItemType Directory -Path $out -Force | Out-Null

# Embed the Windows application manifest (requireAdministrator + PerMonitorV2
# DPI) into the binary. go-winres reads cmd\mycam\winres\winres.json and emits
# cmd\mycam\rsrc_windows_amd64.syso, which `go build` links automatically.
# The version is pinned and the tool installed once into a project-local
# .tools\bin, so builds are reproducible and the tool is not re-compiled on
# every invocation (go run ...@latest did exactly that).
$winresVer = 'v0.3.3'
$toolsBin = Join-Path $root '.tools\bin'
$winres = Join-Path $toolsBin 'go-winres.exe'
if (-not (Test-Path $winres)) {
    Write-Host "Installing go-winres $winresVer -> .tools\bin (one-time)..."
    New-Item -ItemType Directory -Path $toolsBin -Force | Out-Null
    $env:GOBIN = $toolsBin
    & go install github.com/tc-hib/go-winres@$winresVer
    if ($LASTEXITCODE -ne 0) { throw "go install go-winres@$winresVer failed (exit $LASTEXITCODE)" }
}
$mycamDir = Join-Path $root 'cmd\mycam'
Push-Location $mycamDir
try {
    & $winres make
    if ($LASTEXITCODE -ne 0) { throw "go-winres failed (exit $LASTEXITCODE)" }
} finally { Pop-Location }

$flags = if ($Debug) { '-gcflags=all=-N -l' } else { '-trimpath' }
Push-Location $root
try {
    & go build $flags.Split(' ') -o (Join-Path $out 'mycam.exe') ./cmd/mycam
    if ($LASTEXITCODE -ne 0) { throw "go build failed (exit $LASTEXITCODE)" }
} finally { Pop-Location }

$exe = Join-Path $out 'mycam.exe'
if (-not (Test-Path $exe)) { throw "expected binary not found: $exe" }
$mb = [math]::Round((Get-Item $exe).Length / 1MB, 1)
Write-Host "Built: $exe ($mb MB)"
Write-Host 'Run it from an elevated terminal:  cd bin; .\mycam.exe'
