# My_Cam — Wireless Camera Bridge

One Android phone acts as a wireless camera for a Windows PC: the phone
streams its camera over local Wi-Fi, the PC exposes it as a virtual camera
alongside the PC's own webcam, and phone + PC cameras can run simultaneously —
individually or composited into one feed.

Camera-first, local-first. The full contract is in `docs/SPEC.md`.

## Status

The Android app under `android/` is a full implementation (CameraX capture,
WebRTC H.264 transport, control channel, QR pairing, capability probe,
telemetry) and has been device-verified: launch, QR pairing, streaming, and
control all work on a real phone over local Wi-Fi. There are still stutters at
1080p/4K — the phone-side encode path caps at 1–3 fps there (a per-frame CPU
copy chain; under investigation, see `docs/STATUS.md` §2.2) — while 720p holds
~30 fps. The PC companion is hard-capped at 720p output (fixed vcam ring +
decode scale, `docs/STATUS.md` §2.2 fix plan #5), but that is an
output-resolution cap, not a frame-rate limit: measured on the work PC
(2c/4t Pentium), the live decode→scale→MJPEG chain sustains 40–116 fps from
240p through 4K — only 8K (17 fps) exceeds the box's decode budget — so every
quality the phone actually sends stays ahead of the 30 fps target
(`scripts/test-pc-capabilities.ps1` reproduces this on any machine and prints
the host specs; hardware differs, e.g. the R7 2700X home PC has far more
headroom). Router/AP quality matters on top of the phone-side bottleneck. `mycam-sender` (an x264 test
pattern over WebRTC) remains as the deterministic sender for CI-style checks
(see `docs/STATUS.md`).

What works today, verified live:

- End-to-end LAN pipeline: x264 → WebRTC → ffmpeg decode → YUY2 shared ring →
  MJPEG preview + dashboard. First-frame latency ~616 ms, sustained ~29 fps.
- Native DirectShow virtual camera filter and Media Foundation virtual camera,
  both reading the live ring (see [Virtual camera](#virtual-camera)).
- A standby idle feed: with no phone connected, the ring carries a live test
  card (SMPTE bars, status text, clock, pairing QR) instead of black, and a
  session hands over to/from it automatically.

## Architecture

```
              ANDROID PHONE                        WINDOWS PC
   CameraX / Camera2 capture                 Dashboard (web UI, QR, stats)
          │                                          ▲
   H.264/H.265 hardware encoder                      │
          │                                          │
   WebRTC peer ────────────────►  ReceiverService (Pion WebRTC, multi-peer)
          │  (H.264 + Opus +                        │
          │   DataChannel control)                  │
          │                          ┌──────────────┴──────────────┐
          │                          ▼                            ▼
   Capability report ──►      CapabilityEngine             Compositor
                                (profile DB,                (single feed,
                                 recommendations,            layouts)
                                 self-learning)
                                             │
                                             ▼
                                      VirtualCamOutput
                                (v1: MF / DirectShow,
                                 fallback: preview/URL)
```

The PC pipeline is a chain of swappable modules — receiver, signaling,
capability, compositor, virtualcam — so a phone streams to the receiver, the
receiver decodes and publishes YUY2 frames into a named shared-memory ring
(`MyCamVcam`), and the native virtual camera backends consume that ring.

## Repo layout

| Path | What it is |
| --- | --- |
| `cmd/mycam` | PC companion: receiver + signaling + dashboard + diagnostics |
| `cmd/mycam-sender` | Test-pattern sender (deterministic CI-style checks; the phone is device-verified) |
| `internal/receiver` | WebRTC sessions, ffmpeg decode, ring publish, standby idle feed |
| `internal/signaling` | HTTP/WebSocket server: pairing tokens, QR, SDP relay, control API |
| `internal/virtualcam` | `MyCamVcam` ring, test-card renderer, ring C header contract |
| `internal/quality` | Adaptive quality engine (sustain-first, downgrade-last) |
| `internal/store` | SQLite device profiles + session-learning logs |
| `internal/control` | Control-channel message types + capability report |
| `internal/diag` | Dashboard self-test (ffmpeg, vcam ring, CPU/RAM/disk/adapters) |
| `vcam-filter` | DirectShow virtual camera filter (C++, MSVC) |
| `vcam-mf` | Media Foundation virtual camera backend (C++, MSVC) |
| `android` | Android app (Kotlin): capture, WebRTC transport, control, pairing, probe, telemetry |
| `scripts` | Build + verification scripts |
| `docs` | Spec, ADRs, findings |

## Quick start

```powershell
# PC companion (auto port, auto LAN IP) — prints the dashboard URL + pairing QR
# NOTE: run from an ELEVATED (admin) terminal. mycam creates the
# Global\MyCamVcam shared ring, which requires SeCreateGlobalPrivilege.
go run ./cmd/mycam
#   The pairing QR code is shown in two places:
#     - the camera feed itself (standby test card, via the virtual camera), and
#     - the pairing/dashboard web page, e.g. http://localhost:5473/
#   (the port is auto-assigned and printed at startup)

# Test-pattern sender against it (mycam-sender itself does not need elevation)
go run ./cmd/mycam-sender -url http://127.0.0.1:<port>

# Build a release binary into bin\
powershell -File scripts\build-mycam.ps1
#   bin\mycam.exe carries a requireAdministrator manifest, so it always
#   prompts for elevation on launch (needed for the Global\MyCamVcam ring).
```

Then run the built binary from the `bin` folder (elevated terminal):

```powershell
cd bin
.\mycam.exe
```

The exe prints the auto-assigned dashboard URL and pairing QR at startup.

Requires Windows 10/11, Go 1.26+, and `ffmpeg` on PATH (the decode pipeline's
sole external binary). The native virtual camera backends additionally require
MSVC — Visual Studio 2022 (Community is fine) with the Desktop C++ workload and
a Windows 10/11 SDK (10.0.26100.0 verified).

One command provisions the whole toolchain (VS2022 Build Tools + Desktop C++
workload + Windows 11 SDK 10.0.26100, Go, ffmpeg) — idempotent, skips what's
already installed. Run it elevated (admin shell):

```powershell
powershell -ExecutionPolicy Bypass -File scripts\install-tools.ps1
```

Flags: `-SkipVs`, `-SkipGo`, `-SkipFfmpeg` to skip any one tool.

### Android app

```powershell
# build the debug APK; add -Install to also adb install -r and launch on a device
powershell -File scripts\build-android.ps1 -Install
```

Or manually: `cd android` then `.\gradlew.bat :app:assembleDebug --no-daemon --no-watch-fs`
and `adb install -r app\build\outputs\apk\debug\app-debug.apk`.

Requires JDK 17/21 and the Android SDK 35 (`android/local.properties` →
`sdk.dir`). The project Gradle wrapper is pinned to 8.10.2. In the app, press
the square **Scan QR** button and point at the PC's QR code (a scan frame
appears over the preview), or open a `mycam://pair?...` link. The **PCs**
settings screen stores multiple pairing targets so you can reconnect to any PC
without re-scanning. The camera streams at 1920×1080@30 (H.264, continuous
autofocus, 10 Mbps encoder ceiling) and the feed stays upright in both portrait
and landscape. Device-verified on a real phone; on-device status and remaining
device work are tracked in `docs/STATUS.md`. There are still stutters at
1080p/4K from the phone-side encode path (1–3 fps, STATUS §2.2); 720p holds
~30 fps. The PC companion caps output at 720p (fixed vcam ring + decode scale,
§2.2 fix plan #5) but keeps up frame-rate-wise on tested hardware (see
`scripts/test-pc-capabilities.ps1`). Router/AP quality affects the feed on top
of both.

## Virtual camera

Two native backends consume the `MyCamVcam` ring, so no OBS installation is
needed:

- `vcam-filter` — DirectShow capture-source filter ("MyCam Camera"), enumerated
  by OBS (win-dshow) and Discord.
- `vcam-mf` — Media Foundation virtual camera via `MFCreateVirtualCamera`,
  enumerated by Teams, Chromium, and the Camera app.

Ring consumers open the mapping read-write so the interlocked load protocol can
run (ADR-004).

### Build & register

```powershell
# DirectShow filter
powershell -File scripts/build-vcam.ps1          # -Debug for a debug build
regsvr32 vcam-filter\build\mycamfilter.ax        # register per-user, no admin
regsvr32 /u vcam-filter\build\mycamfilter.ax     # unregister

# Media Foundation source DLL
powershell -File scripts/build-vcam-mf.ps1       # -Debug for a debug build
#   output: vcam-mf\build\mycamsource.dll
#   registration is machine-wide (HKLM, UAC prompt) — see verify-vcam-mf.ps1
```

`scripts/build-vcam.ps1` also compiles the vendored DirectShow base classes
into `strmbase.lib` on first run (cached afterwards). Both DLLs link the static
CRT (`/MT`) so they are self-contained inside the consumer process.

### One-time prerequisites (camera-less machines)

The Windows Camera Frame Server service must be running, or
`IMFVirtualCamera::Start` fails with `ERROR_PATH_NOT_FOUND`. It is usually
Stopped/Manual on machines without a physical camera:

```powershell
Start-Service FrameServer
Start-Service FrameServerMonitor
```

The MF source CLSID must be registered machine-wide (HKLM): FrameServer runs as
`NT AUTHORITY\LocalService`, which only sees machine-wide COM classes. The
verify script does this for you via an elevated regsvr32.

## Installer

One Inno Setup installer builds and packages everything for a normal user
double-click:

```powershell
powershell -File scripts\build-installer.ps1     # -SkipBuild to reuse current binaries
#   → bin\MyCamSetup.exe
```

`MyCamSetup.exe` (elevated, UAC) installs to `Program Files\MyCam` and:

- copies `mycam.exe`, `mycamfilter.ax`, `mycamsource.dll`, `vcam-register.exe`;
- registers the DirectShow filter machine-wide (HKLM mirror of its per-user
  `WriteReg` keys — needed because the app runs elevated);
- registers the MF source CLSID machine-wide (HKLM) and creates the persistent
  "MyCam Camera" device via `vcam-register.exe`;
- starts `FrameServer` + `FrameServerMonitor` before creating the device
  (`IMFVirtualCamera::Start` fails without them);
- adds Start-menu/desktop shortcuts (desktop is optional) — `mycam.exe`
  carries a `requireAdministrator` manifest so it prompts for elevation on
  launch from any launcher.

Uninstall reverses all of it: removes the device, unregisters both DLLs, stops
the FrameServer services, and deletes the HKLM keys.

`installer/installer.iss` is the Inno script; `scripts/build-installer.ps1`
builds the three artifacts (unless `-SkipBuild`), sanity-checks them, and
compiles via ISCC. Inno Setup 6 is auto-installed by
`scripts/install-tools.ps1` (or pass `-SkipInno`).

`scripts/verify-installer.ps1` is the repeatable end-to-end check: it installs
`bin\MyCamSetup.exe` silently (UAC), verifies the shipped files, the HKLM/HKCU
DirectShow registration, the MF CLSID, both Camera Frame Server services, the
MF virtual camera (`vcam-register -check`), and that the DirectShow capture
device enumerates exactly the way OBS enumerates it (`ds-check.exe` — system
device enumerator over `CLSID_VideoInputDeviceCategory`, filter instantiation,
`IAMStreamConfig` pin), then uninstalls to leave the machine clean.

## Scripts

| Script | What it does |
| --- | --- |
| `scripts/install-tools.ps1` | Provisions the toolchain (VS2022 Build Tools + Desktop C++ + Windows 11 SDK 10.0.26100, Go, ffmpeg, Inno Setup 6) via winget. Idempotent; run elevated. Flags: `-SkipVs`, `-SkipGo`, `-SkipFfmpeg`, `-SkipInno` |
| `scripts/build-mycam.ps1` | Builds the Go PC companion → `bin\mycam.exe` (embeds a `requireAdministrator` manifest via go-winres). Flags: `-Debug` |
| `scripts/build-vcam.ps1` | Builds the DirectShow filter → `vcam-filter\build\mycamfilter.ax` and the OBS-style enumeration check → `vcam-filter\build\ds-check.exe`. Flags: `-Debug`, `-SkipFilter` (skip the filter rebuild — a DirectShow consumer process may lock the .ax — and build only `ds-check.exe`) |
| `scripts/build-vcam-mf.ps1` | Builds the MF media source → `vcam-mf\build\mycamsource.dll` and the device helper → `vcam-mf\build\vcam-register.exe`. Self-heals the locked FrameServer DLL by restarting the service (elevated). Flags: `-Debug` |
| `scripts/build-installer.ps1` | Builds all three artifacts (unless `-SkipBuild`), sanity-checks them, then compiles the Inno script → `bin\MyCamSetup.exe`. Flags: `-SkipBuild` |
| `scripts/verify-installer.ps1` | End-to-end installer verification: silent-installs `bin\MyCamSetup.exe` (elevated), then verifies files, the HKLM/HKCU DirectShow registration, the MF CLSID, both Camera Frame Server services, MF device enumeration (`vcam-register -check`), and OBS-style DirectShow enumeration (`ds-check.exe`), then uninstalls by default. Flags: `-SkipBuild`, `-KeepInstalled` |
| `scripts/test-pc-capabilities.ps1` | Benchmarks whether THIS PC can sustain the negotiated source qualities through the companion's live decode→scale→MJPEG chain. Reproduces the exact `decode.go` ffmpeg pipeline against synthetic H.264 sources at 240p/360p/480p/720p/1080p/2K/4K/8K, prints the host specs (CPU, cores, RAM, GPU, disk, network), and reports sustained fps + PASS/FAIL per quality (target ≥ 30 fps). Answers "is the PC the bottleneck?" on any hardware. Flags: `-Qualities` (e.g. `1080p,4K`), `-Seconds`, `-KeepFiles`, `-Debug`, `-SkipSpecs` |
| `scripts/build-android.ps1` | Builds the Android debug APK → `android\app\build\outputs\apk\debug\app-debug.apk`, and copies it into `bin\` when that folder exists (same place as `bin\mycam.exe`). Flags: `-Install`, `-Clean`, `-Release`, `-SkipProvision` |
| `scripts/verify-vcam.ps1` | One-command DirectShow verification: builds + per-user registers the filter, builds the Go ring producer (`tmp\ringwriter.exe`) and the frame-flow harness (`smoketest.exe`), starts the producer, runs the harness (filter→renderer graph, ≥75 frames in 3s, non-black ring content), reports PASS/FAIL. Flags: `-Build`, `-KeepProducer` |
| `scripts/verify-vcam-mf.ps1` | One-command MF verification: builds the source DLL, registers its CLSID machine-wide (elevated, UAC), registers + activates the "MyCam Camera" device via `MFCreateVirtualCamera`, builds and runs the in-process harness (`mf-smoketest.exe`, 12 full 1280×720 YUY2 frames), reports PASS/FAIL. Device is left registered for real-app checks. Flags: `-Build`, `-KeepProducer`, `-RemoveDevice` |

```powershell
powershell -ExecutionPolicy Bypass -File scripts\verify-vcam.ps1
powershell -ExecutionPolicy Bypass -File scripts\verify-vcam-mf.ps1
powershell -ExecutionPolicy Bypass -File scripts\verify-installer.ps1
```

All verify scripts exit nonzero on failure. The DirectShow harness requires
the filter to be registered; the MF harness verifies the full
`IMFMediaSourceEx`/`IMFGetService`/`IKsControl`/`IMFSampleAllocatorControl`
contract, stream attributes, presentation descriptor, and real ring content;
the installer check is described in the [Installer](#installer) section.

## Tests

```powershell
go test ./internal/...     # unit + ring/renderer tests
go vet ./internal/...
```

Native smoke tests run as part of the verification scripts above
(`vcam-filter/tests/smoketest.cpp`, `vcam-mf/tests/mf-smoketest.cpp`).

## Docs

| Doc | Purpose |
| --- | --- |
| `docs/SPEC.md` | The contract: goal, architecture, transport, virtual camera strategy, acceptance criteria |
| `docs/ADR-001-go-pion-stack.md` | Go + Pion WebRTC decision |
| `docs/ADR-002-native-virtual-camera.md` | Two user-mode backends, no kernel driver; consumer matrix |
| `docs/ADR-003-high-res-sources-downscaled-output.md` | No input resolution ceiling; bounded output target |
| `docs/ADR-004-directshow-ring-readwrite-mapping.md` | Ring mapping + multi-producer rules |
| `docs/FINDINGS_phase1.md` | First-frame latency investigation |
| `docs/STATUS.md` | Living status tracker — what exists, what's next |
