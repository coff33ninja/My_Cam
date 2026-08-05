# Project Status — My_Cam

Date: 2026-08-06. A living record of what exists in the repo right now, where each piece works, and what is next. If a file or module is not listed here, it is either scaffolding or dead weight.

---

## 1. What this project is

Android phone → WebRTC → Windows PC, exposed as a native virtual camera. Camera-first, local-first, composable pipeline (SPEC.md). The Android app now exists as a full capture→encode→transport→control implementation under `android/app` (Kotlin, CameraX + WebRTC) and is **device-verified on a Redmi Note 10 Pro (MIUI 13, Android 13)** — it launches, pairs, streams, and accepts control without crashing (SPEC §12 Phase 1). `cmd/mycam-sender` (x264 test pattern over WebRTC) remains the deterministic sender for CI-style checks. Remaining device work is rotation-lock behavior and broader ROM coverage (§5.2).

## 2. Current state in one paragraph

The end-to-end LAN pipeline is **working and verified live**: `mycam-sender` encodes a test pattern with x264, streams H.264 over WebRTC/UDP, `mycam` decodes it via an ffmpeg subprocess pipeline, publishes YUY2 frames into a shared-memory ring, and serves an MJPEG preview + dashboard over HTTP. First-frame latency was debugged from 6.7s down to ~616ms (sustained ~29fps); root cause was sender-side per-slice pacing, now fixed (FINDINGS_phase1.md). The DirectShow virtual camera filter (`vcam-filter/`) is implemented and **verified end-to-end**: `scripts/verify-vcam.ps1` starts the ring producer, builds a filter→renderer graph, and confirms real YUY2 1280×720@30 ring content flows at ~30fps (ADR-004 documents the ring-mapping trap it exposed). The Media Foundation virtual camera backend (`vcam-mf/`) is implemented and **verified**: `scripts/verify-vcam-mf.ps1` registers a persistent "MyCam Camera" device via `MFCreateVirtualCamera`, confirms it enumerates through `MFEnumDeviceSources`, and the in-process harness activates the source, installs an allocator, and pulls 12 full 1280×720 YUY2 frames carrying real ring content. The ring now also carries a live standby test card (SMPTE bars, sweeping line, status text, clock, pairing QR) whenever no phone is connected — a Go-side idle feed (`internal/receiver/idlefeed.go`) fills the ring at 1280×720@30 and hands off to/from live sessions in-process, so the virtual camera never shows black while waiting to pair. The Android app (`android/app`) implements the full SPEC §5 contract: CameraX capture with an ImageAnalysis consumer, WebRTC transport (H.264 via MediaCodec hardware encoder through `DefaultVideoEncoderFactory`, mDNS off for plain LAN host candidates), a `control` RTCDataChannel, ZXing QR pairing into the `mycam://pair?...` URI, a WebSocket signaling relay, Camera2+MediaCodec capability probing, an encode probe for the E2E handshake, and periodic telemetry. It is orchestrated by `StreamController` and kept alive by a foreground `StreamService` (camera lifecycle owned by the service so capture survives the activity). `:app:assembleDebug` is green (APK ≈ 50 MB). It has **not** been run on a physical device yet. Two environment quirks were discovered and are documented in ADR-002: the FrameServer service must be running, and the source CLSID must be registered machine-wide (HKLM) because FrameServer runs as a service account. Quality adaptation engine and PC diagnostics are implemented with tests.

## 3. Working binaries

| Binary | Source | What it does |
| --- | --- | --- |
| `mycam` | `cmd/mycam/main.go` | PC companion: receiver manager + signaling server + dashboard + diagnostics. Flags: `-host`, `-port` (0=auto), `-db` |
| `mycam-sender` | `cmd/mycam-sender/main.go` | Test-pattern sender (stands in for the Android app). Flags: `-url`, `-w`, `-h`, `-fps`, plus quality/audio/torch/source controls |
| `app-debug.apk` | `android/` (Gradle) | Android app — capture + WebRTC + control. Built by `scripts\build-android.ps1`; device-verified on one device (§5) |

## 4. Module inventory (PC, Go)

| Package | Files | Status |
| --- | --- | --- |
| `internal/receiver` | `manager.go`, `session.go`, `decode.go`, `framestore.go`, `vcamout.go`, `control.go`, `idlefeed.go` | Core pipeline. Multi-peer manager, per-peer WebRTC sessions, ffmpeg decode (h264→YUY2→MJPEG), ring publish (session handoff via `livePublishers` count), standby test-card feed (`idlefeed.go`, SPEC §8), control channel handling. Tests: `stats_input_test.go`, `vcamout_test.go` |
| `internal/signaling` | `server.go`, `qr.go`, `index.go` | HTTP+WS server: pairing tokens (60s TTL, single-use), QR, SDP relay, source control API, preview, diagnostics |
| `internal/virtualcam` | `vcam.go`, `ring.go`, `testcard.go`, `vcam_ring.h` | `MyCamVcam` named file mapping ring (YUY2, slot-based, watchdog `last_write_ms`). `Writer.SyncSeq` for multi-producer sequence continuity; `TestCard` renders the standby card (SMPTE bars + 5x7 text + QR). Platform-neutral API + C header contract consumed by native backends. Tests: `vcam_test.go`, `testcard_test.go` |
| `internal/quality` | `adaptive.go` | Adaptive quality engine: sustain-first, downgrade-last; walks a caller-supplied config ladder from network/thermal signals (ADR-003) |
| `internal/store` | `store.go` | SQLite (modernc, pure-Go): device capability profiles + stream-session learning logs (SPEC §7.3/§7.4) |
| `internal/control` | `control.go`, `parse.go`, `report.go` | Control-channel message types, parsing, capability report structs |
| `internal/diag` | `diag.go` | Dashboard self-test: ffmpeg on PATH, vcam ring, CPU/RAM headroom, disk, network adapters |

## 5. Android app (Phase 1, device-verified on one device)

`android/` Gradle project: SDK 35, minSdk 26, AGP 8.7.3, Kotlin 2.0.21, project wrapper pinned to Gradle 8.10.2 (run `.\gradlew.bat :app:assembleDebug --no-daemon --no-watch-fs`). WebRTC via `io.getstream:stream-webrtc-android:1.3.10` (Maven Central). App package `com.mycam.app`; deep link `mycam://pair?...`.

| Package | Files | Status |
| --- | --- | --- |
| `capture` | `CameraController.kt`, `YuvConverter.kt`, `AnalysisFrameConsumer.kt` | CameraX Preview + ImageAnalysis; front/rear switch, torch, linear zoom, resolution/fps rebind; 1080p default analysis with 720p QR-scan phase; `setOutputImageRotationEnabled` (upright encoded frames — rotation in the pixels, not RTP metadata, which Pion/ffmpeg ignore); display-rotation rebind for portrait/landscape; continuous autofocus via `Camera2Interop`; `imageToI420` handles non-contiguous strides; analyzer thread reused across rebinds |
| `transport` | `WebRtcController.kt`, `WebRtcListener.kt` | H.264 SEND_ONLY peer (codec preferences), `control` data channel, mDNS field trial off, encoder bitrate cap via sender `RtpParameters.maxBitrateBps` (10 Mbps ceiling; WebRTC rate control drops below it only on transport congestion), RTCStats outbound-rtp sampler (encode fps/bitrate), teardown |
| `signaling` | `SignalingClient.kt`, `SignalingListener.kt`, `PairingUri.kt` | OkHttp WebSocket to `/ws?token=`; offer/answer/ICE relay; `mycam://pair` URI parse |
| `control` | `ControlMessage.kt`, `CapabilityReport.kt` | Envelope builder + all MsgTypes; capability_report / telemetry / system_check_result payloads — field-for-field mirror of `internal/control/{control,report}.go` |
| `probe` | `CapabilityProbe.kt`, `EncodeProbe.kt` | Camera2 characteristics + MediaCodec enumeration (sizes `[w,h,fps]`, hardware_level, capabilities); standalone MediaCodec H.264 encode probe (synthetic motion frames) for the E2E handshake |
| `pairing` | `QrScanner.kt` | ZXing planar-YUV decode of the pairing QR |
| `ui` | `QrScanOverlayView.kt` | Square scan frame (scrim, corner brackets, animated scan line) drawn over the preview while PAIRING so scanning is unmistakable |
| `settings` | `SettingsActivity.kt`, `PcStore.kt`, `PcConnector.kt` | Multi-PC support: persist host:port targets (SharedPreferences), connect to any saved PC by requesting a fresh token over `POST /api/pair/start` (QR tokens are single-use) |
| `telemetry` | `DeviceTelemetry.kt` | battery %, battery temp (sticky battery broadcast), Wi-Fi RSSI, thermal state |
| `core` | `StreamController.kt` | Orchestrator: QR scan → WS signaling → WebRTC (explicit, button-triggered); 1920×1080@30 streaming default (set_quality degrades it), 720p scan phase; encoder bitrate ceiling; display-rotation forwarding; control dispatch (set_source/torch/quality/zoom/audio, ping→pong, system_check); telemetry loop; stop/fail emit stream_event |
| `service` | `StreamService.kt` | Foreground `LifecycleService` (camera\|microphone), owns the camera lifecycle so capture survives the activity; notification with Stop action |
| `MainActivity.kt` + `res/layout/activity_main.xml` | Preview full-screen, square **Scan QR** button, Switch/Torch/Stop, Settings gear, scan-frame overlay, status text, `mycam://` deep link, runtime permissions (camera, mic, notifications); rotation handled via `configChanges` (no activity recreation) + `onConfigurationChanged` → display-rotation rebind |

Build: `powershell -File scripts\build-android.ps1` (or `cd android && .\gradlew.bat :app:assembleDebug --no-daemon --no-watch-fs`) → `app/build/outputs/apk/debug/app-debug.apk` (~50 MB). Requires JDK 17/21 + Android SDK 35 (`local.properties` → `sdk.dir`).

### 5.1 On-device verification record (Redmi Note 10 Pro, MIUI 13, Android 13)

- Launch: no crash at startup (a prior build crashed on a `SecurityException` reading the `@hide` `device_state_rotation_lock` setting; `isRotationLocked` now catches it and falls back to the public `ACCELEROMETER_ROTATION`).
- Pairing → signaling → WebRTC stream → control round-trip verified on the LAN.
- Camera switch, torch, zoom, and quality changes work via the control channel while streaming.
- Foreground service keeps the capture alive across activity transitions.
- **Rotation lock works** — after a full app reinstall the locked/unlocked behavior is correct on this device (the earlier misbehavior was a stale install, not a code bug).
- **Connection loss ends badly.** When the app loses the connection to the PC server (PC sleeps, app restarts, Wi-Fi blip, signaling drop), the app closes/crashes instead of waiting for a new server or a refreshed session. `fail()` disposes the WebRTC native factory while the CameraX analyzer is still pushing frames into the disposed `videoSource` (process death). See §5.2 "Connection loss" — fix in progress.

### 5.2 Android APK — what is capable / partial / not done

**Works (verified on device):**
- CameraX capture → MediaCodec H.264 encode → WebRTC H.264 SEND_ONLY transport (`control` data channel).
- QR pairing (`ZXing`, `mycam://pair` deep link) + WebSocket signaling; multi-PC support via `PcStore` (saved host:port targets, fresh token via `POST /api/pair/start`).
- Control channel: `set_source` (front/rear), `set_torch`, `set_zoom`, `set_quality` (resolution/fps), `ping→pong`, `system_check`; `set_audio` wired to the mic track.
- Telemetry loop (battery %, battery temp, Wi-Fi RSSI, thermal state) + capability report + E2E handshake encode probe.
- Foreground `LifecycleService` (camera|mic) with Stop-action notification.
- Camera switch + torch + linear zoom (CameraX), continuous autofocus, upright encoded frames.
- Rotation lock (auto-rotate on/off) respected, incl. live change via `ContentObserver` (verified after clean reinstall).

**Partial / known limitations:**
- **Connection loss closes/crashes the app (root cause identified).** When the server vanishes (PC asleep, app restarted, signaling dropped, Wi-Fi blip), `StreamController.fail()` disposes the WebRTC native factory/`videoSource` while the CameraX analyzer is still delivering frames into it → native crash / process exit. It must instead tear down the transport safely, keep the camera + QR pairing alive, and wait for a new server or reconnect. (Also: **pairing must persist after each session** — today a session ending leaves no way to re-pair to a fresh server without relaunching the app.)
- **E2E handshake is dev-testing mode only.** `system_check`/`system_check_result` runs from the dashboard "Verify link" (SPEC §15.2); it is not yet wired into the phone-side flow as a consistent, repeatable gate, and it is exercised only in dev testing. Must become a stable, always-on check with defined retry/timeout semantics before Phase 1 acceptance is trustworthy.
- **Single-device verification.** Verified on one device (Redmi Note 10 Pro). No other Android version/ROM has been exercised.
- **QR in the idle feed only appears after a pairing token exists.** Token minting is dashboard-driven (`POST /api/pair/start`); the ring's standby QR reflects whatever token `server.pairing` holds and regenerates only when the URI changes (60s TTL). No phone-side token auto-mint on connect.
- **Mic audio** — track + `set_audio` exist and `RECORD_AUDIO` is requested, but no end-to-end audio test has been run.
- **`set_quality` bitrate field** — accepted but not per-preset: encoder runs under a fixed 10 Mbps ceiling (`setVideoMaxBitrate`); WebRTC congestion control drives actual bitrate below it, and resolution/fps presets rebind the analyzer (SPEC §5 allows this).
- **`set_source: "off"`** — constant exists but the phone ignores it (off = stop streaming is undefined phone-side).
- **`probe_result`** — not emitted (legacy settings-probe pass; the E2E handshake uses `system_check`/`system_check_result` instead).
- **Auto-reconnect** — WS/peer loss puts the phone in ERROR and requires manual re-pair; no exponential-backoff reconnect.

**Not done:**
- Connection-loss resilience: safe teardown + keep QR pairing alive + wait/reconnect on server loss (fix in progress).
- E2E handshake as a consistent, always-on, repeatable gate (currently dev-testing mode only).
- Multi-device / multi-ROM verification matrix.
- Phone-side automatic pairing-token minting for the idle-feed QR.
- End-to-end mic audio verification.
- Per-preset bitrate control.
- `set_source: "off"` semantics, `probe_result`, auto-reconnect.

## 6. Native virtual camera (Phase 2)

### DirectShow filter — implemented and verified
- `vcam-filter/mycamfilter.cpp` — capture-source filter presenting "MyCam Camera" as a video capture device; reads newest committed frame from the ring, delivers YUY2. Ring consumer maps read-write for the atomic-load protocol (ADR-004).
- `vcam-filter/tests/smoketest.cpp` — self-validating frame-flow harness: creates the filter, checks pins/caps (YUY2 1280×720@30 sample=1843200), connects to a NullRenderer and a counting renderer, runs 3s, verifies ≥75 frames and real (non-black) ring content. Exit 0 = PASS. (SampleGrabber/qedit callbacks never fire for this source in-process — the counting renderer is the ground truth.)
- `scripts/verify-vcam.ps1` — one-command reproducible verification: builds+registers the filter, builds and starts `tmp/ringwriter` (Go ring producer), builds and runs the harness, stops the producer, reports PASS/FAIL. `-Build` forces a filter rebuild; `-KeepProducer` leaves the ring up.
- `vcam-filter/baseclasses/` — vendored DirectShow base classes (MIT, `LICENSE-MIT` included).
- `scripts/build-vcam.ps1` — MSVC (VS2022 + WinSDK 10.0.26100) build → `vcam-filter/build/mycamfilter.ax`. Register per-user (no admin): `regsvr32 vcam-filter\build\mycamfilter.ax`.
- Build artifacts (`*.obj`, `*.lib`, `*.exp`, `build/`) are gitignored.
- Remaining: real-app appearance (OBS/Discord) — the harness proves in-process delivery, not that a consumer app enumerates the device (SPEC §12 Phase 2).

### Media Foundation virtual camera — implemented and verified
- `vcam-mf/mycamsource.cpp` — software media source (`IMFMediaSourceEx + IMFGetService + IKsControl + IMFSampleAllocatorControl`) activated by CLSID as a FrameServer virtual camera; reads the newest committed frame from the ring (read-write mapping, ADR-004) and delivers YUY2 1280×720@30 with black-watchdog fallback. STL-free (see ADR-002 environment defect).
- `vcam-mf/tests/mf-smoketest.cpp` — in-process harness: activates the source, checks the full contract (interfaces, stream attributes `PINNAME_VIDEO_CAPTURE`/frameserver-shared, selected single stream, media type), installs an allocator via `MFCreateVideoSampleAllocatorEx`, starts it, pulls 12 samples (12/12, 1843200 B each) and verifies real ring content. Exit 0 = PASS.
- `vcam-mf/tests/vcam-register.cpp` — registers/activates the device via `MFCreateVirtualCamera`/`IMFVirtualCamera::Start` (System lifetime, CurrentUser access) and verifies enumeration via `MFEnumDeviceSources`. `-remove` unregisters, `-check` only enumerates.
- `scripts/verify-vcam-mf.ps1` — one-command reproducible verification: builds the DLL, registers the CLSID machine-wide (elevated regsvr32, UAC), builds+starts `tmp/ringwriter`, registers the device, runs the harness, reports PASS/FAIL. Device is left registered for real-app checks; `-RemoveDevice` cleans it up.
- `scripts/build-vcam-mf.ps1` — MSVC build (links `mfplat mfsensorgroup mfuuid ole32 oleaut32 advapi32 user32`) → `vcam-mf/build/mycamsource.dll`.
- Remaining: real-app appearance (Teams/Chromium/Camera app) — the harness proves in-process delivery + enumeration; FrameServer full-pipeline streaming needs a real consumer (SPEC §12 Phase 2).

### Consumer matrix (ADR-002, resolved)
| Consumer | API | Backend |
| --- | --- | --- |
| OBS (win-dshow), Discord | DirectShow | filter (done) |
| Teams, Chromium, Camera app | Media Foundation | MF vcam (done, real-app check pending) |

## 7. Docs

| Doc | Purpose |
| --- | --- |
| `docs/SPEC.md` | The contract. §15 now includes diagnostics; virtual camera research tracks marked resolved |
| `docs/ADR-001-go-pion-stack.md` | Go + Pion WebRTC decision |
| `docs/ADR-002-native-virtual-camera.md` | Two user-mode backends (DS filter + MF vcam), no kernel driver; updated with Phase 2 resolution + consumer matrix |
| `docs/ADR-003-high-res-sources-downscaled-output.md` | No input resolution ceiling; bounded output target; measured capacity |
| `docs/ADR-004-directshow-ring-readwrite-mapping.md` | Ring consumers must map read-write: LOCK CMPXCHG faults on read-only views |
| `docs/FINDINGS_phase1.md` | First-frame latency root-cause investigation (6.7s→616ms), repro commands, live process table |
| `docs/FUTURE.md` | RTSP / ONVIF / IP camera sources — design sketch for a later phase |

## 8. What is NOT done yet (gaps)

- **Android app — connection-loss resilience missing.** The app closes/crashes when it loses the server (PC sleeps, app restarted, signaling drop, Wi-Fi blip): `StreamController.fail()` disposes the WebRTC native factory while the CameraX analyzer still pushes frames into the disposed `videoSource`. It should tear down the transport safely, keep the camera + QR pairing alive, and wait for a new server / reconnect. Pairing must also persist across sessions (today a session end leaves no re-pair path without relaunching). Verified on one device only (Redmi Note 10 Pro, MIUI 13, Android 13): launch, pairing, streaming, control, rotation lock. SPEC §12 Phase 1's "scan QR → stream → control while streaming → reconnect" stays mostly checked; "reconnect" is not implemented (see §5.2).
- **E2E handshake is dev-testing mode only (SPEC §15.2).** `system_check`/`system_check_result` is triggered from the dashboard "Verify link" and has not been made a consistent, always-on, repeatable gate with defined retry/timeout semantics on the phone side. Documented here as a known issue to resolve before Phase 1 acceptance.
- **Mic audio (Opus)** — track + `set_audio` control are implemented and `RECORD_AUDIO` is requested, but no end-to-end mic test exists (SPEC §12 Phase 2 "Mic audio streams").
- **Auto-reconnect (SPEC §6)** — not implemented: WS/peer loss puts the phone in ERROR and requires manual re-pair. No exponential-backoff reconnect yet.
- **`set_source: "off"`** — the constant exists in `control` but the phone ignores it (off = stop streaming is undefined phone-side).
- **`probe_result`** — the phone does not emit it (legacy settings-probe pass, SPEC §7.3/§7.4 is Phase 4). The E2E handshake uses `system_check`/`system_check_result` (§15.2), which is implemented.
- **`set_quality` bitrate field** — accepted but not per-preset: the encoder runs under a fixed 10 Mbps ceiling (`setVideoMaxBitrate`); WebRTC congestion control drives the actual bitrate below it, and resolution/fps presets still rebind the analyzer (SPEC §5 explicitly allows this).
- **Real-app acceptance of both virtual cameras** — harnesses prove in-process delivery + enumeration; opening the device in a real consumer app (OBS/Discord for DS, Teams/Chromium/Camera app for MF) is the final Phase 2 gate.
- **Compositor** (`filter_complex` layouts) — SPEC Phase 3, not started.
- **Capability engine recommendation/self-learning UX** — store + control report exist; recommendation surfacing in the dashboard is minimal.
- **iOS, USB fallback, remote/NAT, RTSP/ONVIF** — out of scope / future (SPEC §13, FUTURE.md).

## 9. Known active dev artifacts

- `tmp/pacedtest/main.go` — pacing harness (flood/paced/shim modes). Kept for repro; `tmp/` is committed.
- `tmp/ringwriter/main.go` — throwaway ring producer (animated YUY2) used by `scripts/verify-vcam.ps1` as the producer stand-in; `tmp/ringprobe/main.go` opens/reads the live ring.
- `tmp/preview`, `tmp/pxprobe` — throwaway idle-card snapshot renderer and pixel probe (distinguishes SMPTE standby card from live feed by bar colors); `preview.png` at repo root is a generated card snapshot.
- `data/` — runtime SQLite DB + logs; gitignored. Root-level `mycam.db*` also gitignored.
- ffmpeg `-report` files land in a stray `E` file — gitignored.
- Instrumentation notes in FINDINGS §"Instrumentation currently in source": `decode.go` may still carry `-loglevel debug` / per-flush logging to be cleaned before a release build.

## 10. How to run (current)

```
# PC companion (auto port, auto LAN IP)
go run ./cmd/mycam

# Test-pattern sender against it
go run ./cmd/mycam-sender -url http://127.0.0.1:<port>

# Android app: build the debug APK (one-command wrapper script, or raw gradlew)
powershell -File scripts\build-android.ps1            # build only
powershell -File scripts\build-android.ps1 -Install   # build + adb install + launch
#   raw equivalent: cd android; .\gradlew.bat :app:assembleDebug --no-daemon --no-watch-fs
#   output: android\app\build\outputs\apk\debug\app-debug.apk
#   usage: open the app, point at the PC's pairing QR, or open a mycam://pair?... link

# Build + register the DirectShow filter
powershell -File scripts/build-vcam.ps1
regsvr32 vcam-filter\build\mycamfilter.ax

# One-command end-to-end verification (builds filter+producer+harness, runs, PASS/FAIL)
powershell -File scripts/verify-vcam.ps1

# MF virtual camera: verify (registers HKLM CLSID via UAC, registers the device, runs harness)
powershell -File scripts/verify-vcam-mf.ps1
# Real-app check: keep tmp\ringwriter running, open "MyCam Camera" in Teams/browser.
# One-time admin prerequisites (no physical camera present):
#   Start-Service FrameServer; Start-Service FrameServerMonitor
```

## Cross-references

- SPEC §12 acceptance checkboxes drive §8 "what is NOT done"
- ADR-002/003 for the two design decisions in flight
- FINDINGS_phase1.md for the latency work behind "working and verified live"
- SPEC §14 (resolved) records the Android WebRTC SDK artifact; §5 of this file tracks the app's module state
