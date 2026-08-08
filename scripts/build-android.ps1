# scripts/build-android.ps1 -- build the Android app with the project Gradle
# wrapper and optionally install it to a connected device.
#
# Self-provisions when missing (set -SkipProvision to disable all downloads):
#   * Gradle wrapper (gradlew, gradlew.bat, gradle/wrapper/gradle-wrapper.jar)
#     -- re-fetched from the pinned Gradle tag if absent from the checkout.
#   * JDK 21 -- probed from PATH/JAVA_HOME/common install dirs; otherwise
#     downloaded (Adoptium Temurin) into a project-local <root>\.jdk folder.
#   * Gradle 8.10.2 distribution -- downloaded by the wrapper on first run.
#
# Requires:
#   Android SDK 35 (android\local.properties sdk.dir, or $env:ANDROID_HOME)
#   -Install additionally needs a device/emulator connected via adb
#     (USB debugging enabled and authorized)
#
# Outputs android\app\build\outputs\apk\debug\app-debug.apk (~50 MB), and if a
# bin\ folder exists (e.g. after scripts\build-mycam.ps1) also copies it there.
#
# Flags:
#   -Install        build + `adb install -r` + launch MainActivity on the first device
#   -Clean          `gradlew clean` before assembling
#   -Release        assemble release instead of debug (unsigned; not installable
#                   until signed)
#   -SkipProvision  never download anything; fail instead if a tool is missing

param(
    [switch]$Install,
    [switch]$Clean,
    [switch]$Release,
    [switch]$SkipProvision
)

$ErrorActionPreference = 'Stop'

$root = Split-Path $PSScriptRoot -Parent
$androidDir = Join-Path $root 'android'
$wrapperDir = Join-Path $androidDir 'gradle\wrapper'
$wrapper = Join-Path $androidDir 'gradlew.bat'
$jdkDir = Join-Path $root '.jdk'
$gradleVersion = '8.10.2'

function Invoke-Download($url, $dest) {
    Write-Host "Downloading $url"
    $tmp = "$dest.download"
    Invoke-WebRequest -Uri $url -OutFile $tmp -UseBasicParsing
    Move-Item -LiteralPath $tmp -Destination $dest -Force
}

# --- bootstrap the Gradle wrapper (commit falls behind? re-fetch from the tag) ---
function Ensure-Wrapper {
    if ((Test-Path $wrapper) -and (Test-Path (Join-Path $wrapperDir 'gradle-wrapper.jar'))) {
        return
    }
    if ($SkipProvision) { throw "Gradle wrapper missing: $wrapper (run without -SkipProvision to auto-fetch)" }
    Write-Host 'Gradle wrapper missing -- fetching from Gradle v8.10.2 tag...'
    New-Item -ItemType Directory -Path $wrapperDir -Force | Out-Null
    $base = "https://raw.githubusercontent.com/gradle/gradle/v$gradleVersion"
    Invoke-Download "$base/gradle/wrapper/gradle-wrapper.jar" (Join-Path $wrapperDir 'gradle-wrapper.jar')
    Invoke-Download "$base/gradlew.bat" $wrapper
    Invoke-Download "$base/gradlew" (Join-Path $androidDir 'gradlew')
    # wrapper only needs the properties file pointing at the pinned distribution
    @"
distributionBase=GRADLE_USER_HOME
distributionPath=wrapper/dists
distributionUrl=https\://services.gradle.org/distributions/gradle-$gradleVersion-bin.zip
networkTimeout=10000
validateDistributionUrl=true
zipStoreBase=GRADLE_USER_HOME
zipStorePath=wrapper/dists
"@ | Set-Content -LiteralPath (Join-Path $wrapperDir 'gradle-wrapper.properties') -Encoding ascii
    Write-Host "Wrapper bootstrap done."
}

# --- resolve or provision a JDK (17/21 for AGP 8.7.x) -------------------------
function Find-Java {
    $cmd = Get-Command java -ErrorAction SilentlyContinue
    if ($cmd) { return $cmd.Source }
    if ($env:JAVA_HOME) {
        $p = Join-Path $env:JAVA_HOME 'bin\java.exe'
        if (Test-Path $p) { return $p }
    }
    $candidates = @(
        "$env:ProgramFiles\Eclipse Adoptium",
        "$env:ProgramFiles\Microsoft\jdk-21*",
        "$env:ProgramFiles\Java",
        "$env:LOCALAPPDATA\Programs\Eclipse Adoptium"
    )
    foreach ($c in $candidates) {
        if (-not $c) { continue }
        $hit = Get-ChildItem $c -Filter 'jdk-*' -Directory -ErrorAction SilentlyContinue |
            Sort-Object Name -Descending | Select-Object -First 1
        if ($hit) {
            $p = Join-Path $hit.FullName 'bin\java.exe'
            if (Test-Path $p) { return $p }
        }
    }
    $local = Get-ChildItem $jdkDir -Recurse -Filter 'java.exe' -ErrorAction SilentlyContinue |
        Select-Object -First 1
    if ($local) { return $local.FullName }
    return $null
}

function Ensure-Java {
    $java = Find-Java
    if ($java) { return $java }
    if ($SkipProvision) { throw 'java not found (JDK 17/21 required). Run without -SkipProvision to auto-download, or set JAVA_HOME.' }
    Write-Host 'No JDK found -- downloading Temurin 21 into .jdk (project-local)...'
    $zip = Join-Path $jdkDir 'temurin21.zip'
    New-Item -ItemType Directory -Path $jdkDir -Force | Out-Null
    Invoke-Download 'https://api.adoptium.net/v3/binary/latest/21/ga/windows/x64/jdk/hotspot/normal/eclipse' $zip
    Expand-Archive -LiteralPath $zip -DestinationPath $jdkDir -Force
    Remove-Item -LiteralPath $zip -Force
    $java = Get-ChildItem $jdkDir -Recurse -Filter 'java.exe' | Select-Object -First 1
    if (-not $java) { throw 'JDK downloaded but java.exe not found under .jdk' }
    return $java.FullName
}

# --- locate the Android SDK ---------------------------------------------------
$sdk = $null
$props = Join-Path $androidDir 'local.properties'
if (Test-Path $props) {
    $m = Select-String -Path $props -Pattern '^sdk\.dir=(.+)$' | Select-Object -First 1
    if ($m) {
        # local.properties escapes the path as E\:\\path\\to\\sdk -> unescape to E:\path\to\sdk
        $sdk = $m.Matches[0].Groups[1].Value.Trim('"').Replace('\:', ':').Replace('\\', '\')
    }
}
if (-not $sdk) { $sdk = $env:ANDROID_HOME }
if (-not $sdk) { $sdk = $env:ANDROID_SDK_ROOT }
if (-not $sdk -or -not (Test-Path $sdk)) {
    throw "Android SDK not found. Set sdk.dir in android\local.properties or ANDROID_HOME."
}

# --- provision wrapper + JDK, put JDK first on PATH for the build --------------
Ensure-Wrapper

$javaPath = Ensure-Java
$javaBin = Split-Path $javaPath -Parent
$env:PATH = "$javaBin;$env:PATH"
$ver = cmd /c "`"$javaPath`" -version 2>&1" | Select-Object -First 1
Write-Host "Java: $javaPath ($ver)"

# --- preflight the SDK so Gradle fails with a clear message, not a cryptic one.
# AGP 8.7.3 (libs.versions.toml) needs platform android-35 (compileSdk) and a
# build-tools. sdkmanager can provision both when present.
function Ensure-SdkComponent([string]$component, [string]$dir) {
    if (Test-Path $dir) { return $true }
    if ($SkipProvision) { return $false }
    $sdkman = Join-Path $sdk 'cmdline-tools\latest\bin\sdkmanager.bat'
    if (-not (Test-Path $sdkman)) { return $false }
    Write-Host "SDK component $component missing -- installing via sdkmanager..."
    & $sdkman "--sdk_root=$sdk" $component | Out-Null
    if ($LASTEXITCODE -ne 0) { Write-Host "  sdkmanager failed (exit $LASTEXITCODE)"; return $false }
    Start-Sleep -Seconds 2
    return (Test-Path $dir)
}

$platformDir = Join-Path $sdk 'platforms\android-35'
if (-not (Ensure-SdkComponent 'platforms;android-35' $platformDir)) {
    throw "SDK platform android-35 missing. Install it with: `"$sdk\cmdline-tools\latest\bin\sdkmanager.bat`" `"platforms;android-35`" (or point sdk.dir in android\local.properties at an SDK that has it)."
}
$bt = Get-ChildItem (Join-Path $sdk 'build-tools') -Directory -ErrorAction SilentlyContinue |
    Sort-Object { [version]$_.Name } -Descending | Select-Object -First 1
if (-not $bt) {
    if (-not (Ensure-SdkComponent 'build-tools;35.0.0' (Join-Path $sdk 'build-tools\35.0.0'))) {
        throw "no build-tools installed. Install with: `"$sdk\cmdline-tools\latest\bin\sdkmanager.bat`" `"build-tools;35.0.0`""
    }
    $bt = Get-ChildItem (Join-Path $sdk 'build-tools') -Directory -ErrorAction SilentlyContinue |
        Sort-Object { [version]$_.Name } -Descending | Select-Object -First 1
}
Write-Host "  SDK platform: android-35 ($platformDir)"
Write-Host "  build-tools:  $($bt.Name)"

# --- build --------------------------------------------------------------------
$variant = if ($Release) { 'release' } else { 'debug' }
$task = ":app:assemble$((Get-Culture).TextInfo.ToTitleCase($variant))"

Write-Host "Building Android $variant APK..."
Write-Host "  SDK: $sdk"
Push-Location $androidDir
try {
    if ($Clean) {
        & $wrapper clean --no-daemon --no-watch-fs
        if ($LASTEXITCODE -ne 0) { throw "gradlew clean failed (exit $LASTEXITCODE)" }
    }
    & $wrapper $task --no-daemon --no-watch-fs
    if ($LASTEXITCODE -ne 0) { throw "gradlew failed (exit $LASTEXITCODE)" }
} finally { Pop-Location }

# release builds are unsigned by default -> different file name.
$apkName = if ($Release) { 'app-release-unsigned.apk' } else { 'app-debug.apk' }
$apk = Join-Path $androidDir "app\build\outputs\apk\$variant\$apkName"
if (-not (Test-Path $apk)) { throw "expected APK not found: $apk" }
$mb = [math]::Round((Get-Item $apk).Length / 1MB, 1)
Write-Host "Built: $apk ($mb MB)"

if ($Release) {
    Write-Host 'WARNING: release APK is unsigned and cannot be installed until signed.'
}

# --- copy to bin\ (same place as bin\mycam.exe) ---------------------------------
$bin = Join-Path $root 'bin'
if (Test-Path $bin) {
    $apkCopy = Join-Path $bin (Split-Path $apk -Leaf)
    Copy-Item -LiteralPath $apk -Destination $apkCopy -Force
    Write-Host "Copied: $apkCopy"
} else {
    Write-Host "  (no bin\ folder — skipped copy; run scripts\build-mycam.ps1 first to create it)"
}

# --- optional install ----------------------------------------------------------
if ($Install) {
    if ($Release) { throw '-Install requires a signed APK; build debug instead (drop -Release)' }
    $adb = Join-Path $sdk 'platform-tools\adb.exe'
    if (-not (Test-Path $adb)) { throw "adb not found: $adb" }

    Write-Host 'Looking for a connected device...'
    $line = & $adb devices | Select-String -Pattern '^\S+\s+device$' | Select-Object -First 1
    if (-not $line) { throw 'no device connected (enable USB debugging and authorize this host)' }
    $serial = ($line.ToString() -split '\s+')[0]

    Write-Host "Installing to $serial ..."
    & $adb -s $serial install -r $apk
    if ($LASTEXITCODE -ne 0) { throw 'adb install failed' }

    Write-Host 'Launching com.mycam.app/.MainActivity ...'
    & $adb -s $serial shell am start -n com.mycam.app/.MainActivity | Out-Null
    if ($LASTEXITCODE -ne 0) { Write-Host '  (launch failed — open the app manually)' }

    Write-Host "Installed + launched on $serial"
}
