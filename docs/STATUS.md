# Project Status — My_Cam

Date: 2026-08-06. A living record of what exists in the repo right now, where each piece works, and what is next. If a file or module is not listed here, it is either scaffolding or dead weight.

---

## 1. What this project is

Android phone → WebRTC → Windows PC, exposed as a native virtual camera. Camera-first, local-first, composable pipeline (SPEC.md). The Android app now exists as a full capture→encode→transport→control implementation under `android/app` (Kotlin, CameraX + WebRTC) and is **device-verified on a Redmi Note 10 Pro (MIUI 13, Android 13)** — it launches, pairs, streams, and accepts control without crashing (SPEC §12 Phase 1). `cmd/mycam-sender` (x264 test pattern over WebRTC) remains the deterministic sender for CI-style checks. Remaining device work is rotation-lock behavior and broader ROM coverage (§5.2).

## 2. Current state in one paragraph

The end-to-end LAN pipeline is **working and verified live**: `mycam-sender` encodes a test pattern with x264, streams H.264 over WebRTC/UDP, `mycam` decodes it via an ffmpeg subprocess pipeline, publishes YUY2 frames into a shared-memory ring, and serves an MJPEG preview + dashboard over HTTP. First-frame latency was debugged from 6.7s down to ~616ms (sustained ~29fps); root cause was sender-side per-slice pacing, now fixed (FINDINGS_phase1.md). The DirectShow virtual camera filter (`vcam-filter/`) is implemented and **verified end-to-end**: `scripts/verify-vcam.ps1` starts the ring producer, builds a filter→renderer graph, and confirms real YUY2 1280×720@30 ring content flows at ~30fps (ADR-004 documents the ring-mapping trap it exposed). The Media Foundation virtual camera backend (`vcam-mf/`) is implemented and **verified**: `scripts/verify-vcam-mf.ps1` registers a persistent "MyCam Camera" device via `MFCreateVirtualCamera`, confirms it enumerates through `MFEnumDeviceSources`, and the in-process harness activates the source, installs an allocator, and pulls 12 full 1280×720 YUY2 frames carrying real ring content. The ring now also carries a live standby test card (SMPTE bars, sweeping line, status text, clock, pairing QR) whenever no phone is connected — a Go-side idle feed (`internal/receiver/idlefeed.go`) fills the ring at 1280×720@30 and hands off to/from live sessions in-process, so the virtual camera never shows black while waiting to pair. The Android app (`android/app`) implements the full SPEC §5 contract: CameraX capture with an ImageAnalysis consumer, WebRTC transport (H.264 via MediaCodec hardware encoder through `DefaultVideoEncoderFactory`, mDNS off for plain LAN host candidates), a `control` RTCDataChannel, ZXing QR pairing into the `mycam://pair?...` URI, a WebSocket signaling relay, Camera2+MediaCodec capability probing, an encode probe for the E2E handshake, and periodic telemetry. It is orchestrated by `StreamController` and kept alive by a foreground `StreamService` (camera lifecycle owned by the service so capture survives the activity). `:app:assembleDebug` is green (APK ≈ 50 MB). It has **not** been run on a physical device yet. Two environment quirks were discovered and are documented in ADR-002: the FrameServer service must be running, and the source CLSID must be registered machine-wide (HKLM) because FrameServer runs as a service account. Quality adaptation engine and PC diagnostics are implemented with tests.

## 2.1 Session work — 2026-08-06: adaptive quality stabilization

The live phone session (Xiaomi 2209116AG) proved the quality engine oscillated: at
4K/1080p the phone sustains only ~3-5 fps (frames ~200-370 KB, decoder output
`decode=3.5`), the engine downgraded to 720p where it held 30 fps, then re-upgraded
into 1080p and cycled every ~20-40s. Two fixes shipped this session:

- **Anti-oscillation ceiling cap (PC, `internal/quality/adaptive.go`).** A
  downgrade driven by encode/decode throughput below the step's target now
  permanently caps the controller's ceiling at that step for the session, so
  the engine settles at the highest config the pair can actually sustain.
  Network-driven downgrades (loss/RTT/jitter/RSSI) still recover. Verified:
  live log shows a single downgrade with `| ceiling capped at step N`; tests in
  `adaptive_test.go` (`TestDecodeFPSLagDowngradeAndBlocksRecovery`,
  `TestLossDowngradeDoesNotCapCeiling`).
- **Telemetry fixes.**
  - *Android encode fps/bitrate were 1000× too large* — `WebRtcController.kt`
    `StatsState` divided the microsecond delta by 1e6 (seconds) but applied the
    `*1000` factors for ms; `enfps=3498` was really ~3.5 fps. Now measured as
    real deltas over the stats window.
  - *PC RTT was always 0* — ICE candidate-pair RTT is unreliable in pion stats;
    the PC now measures RTT via control-channel `ping`/`pong`
    (`internal/receiver/control.go` `PingRTT`) each quality tick, with ICE as
    fallback.
  - *Wi-Fi RSSI now feeds the engine* — new `Input.WiFiRSSI` + `RSSIDowngrade`
    config (default −80 dBm): weak signal steps the source down before loss
    spikes.
- PC side rebuilt + deployed via the `MyCamDev` scheduled task (mycam.exe, pid
  33540). Android APK rebuilt with the enfps fix at
  `android/app/build/outputs/apk/debug/app-debug.apk`; the 01:29 session log
  confirmed the new APK is on the phone — `enfps` now reports real throughput
  (2 → 1 fps) and `rtt` is live (2–8 ms), and both capability downgrades fired
  with `| ceiling capped at step N` (4K → 1080p), so the anti-oscillation cap is
  working end to end. See §2.2 for the new bottleneck this exposed.

## 2.2 Under investigation — phone encode path caps at 1–3 fps (2026-08-06)

The live session that validated the fixes exposed the next problem, and it is
**our phone-side encode path, not the network or a stale APK** (the rebuilt APK
is installed and confirmed live — `enfps` reads real now). With RTT 2–8 ms, 0%
loss, and Wi-Fi RSSI −39 to −50 dBm (healthy), the phone sustains only **1–3
fps at 1080p/4K** in our pipeline — while ASUS GlideX delivers smooth **1080p60**
on the same phone over the same link. Earlier sessions reached 30 fps at 720p,
so the cliff is between 720p and 1080p.

Confirmed from the code:

1. **The encode path is a per-frame CPU copy chain.** CameraX `ImageAnalysis`
   (1080p/4K) → `YuvConverter.imageToI420` allocates a fresh
   `JavaI420Buffer` (12 MB at 4K) and copies all three planes row-by-row
   (`capture/YuvConverter.kt`) → `onFrameCaptured` pushes the Java buffer,
   which libwebrtc copies again into native memory for the MediaCodec input.
   That is multiple full-frame CPU memcpys plus per-frame heap allocation —
   the cost scales with pixels, which is exactly why 720p (30 fps) collapses
   to ~2 fps at 4K and ~3 fps at 1080p.
2. **`DefaultVideoEncoderFactory(rootEglBase.eglBaseContext, true, true)`
   enables OpenH264 software-encode fallback** (`transport/WebRtcController.kt`
   line 95). If the device ever falls back to the software encoder (profile or
   hardware-negotiation mismatch — we force Constrained Baseline,
   `profile-level-id=42001f`), software H.264 at 1080p caps at a few fps.
   Which encoder actually runs is not yet logged.
3. **`setOutputImageRotationEnabled(true)` adds a CPU rotation copy** of every
   buffer so the stream is upright on the PC (Pion/ffmpeg ignore rotation
   metadata). Correct, but it costs another full-frame copy at high res.
4. **Rebinds stall the feed.** Each `set_quality` rebinds the CameraX analysis
   use case; the log shows 1–2.4 s feed gaps and near-empty 32-byte flushes
   right after downgrades — the auto-adjustment makes the lag visibly worse
   while the phone restarts its encode path.

The reference design is GlideX's: feed MediaCodec **from a camera Surface**
(zero-copy, encoder consumes sensor output directly) instead of a CPU YUV
round-trip. That is how the same phone sustains 1080p60.

**Companion conversion is NOT the fps bottleneck (measured 2026-08-06).**
The PC's live decode→scale→MJPEG chain has ample headroom even on the work PC
(Pentium Gold G5400, 2c/4t): the exact `decode.go` ffmpeg commands, both stages
concurrent, sustained **64.7 fps from a 1080p source** and **43.6 fps from a 4K
source**, both downscaled to 720p (feed-as-fast-as-possible bench). The fixed
720p output is an *output-resolution* cap, not a frame-rate limiter — when the
phone actually delivers 30 fps, the ring publishes them. With only ~3.5 fps
arriving over a healthy link (0% loss, RTT 2–8 ms), the input itself is the
limiter, which is what §2.2's phone-side investigation targets.

PC capability varies by machine — the home PC (R7 2700X, 8c/16t) has far more
headroom than the 2c/4t work box, and a weak/older laptop could be the limiter
instead. `scripts\test-pc-capabilities.ps1` reproduces the companion's exact
decode→scale→MJPEG chain against synthetic H.264 sources at
240p/360p/480p/720p/1080p/2K/4K/8K (default), prints the host specs (CPU,
cores, RAM, GPU, disk, network) for cross-machine comparison, and reports
whether THIS machine sustains ≥30 fps per quality. On the work PC all qualities
pass except 8K (17.4 fps — the 2c/4t Pentium's decode budget is the limit
there). The script answers "is the PC the bottleneck?" on any hardware in
seconds.

**Fix plan (next):**
1. Log which encoder is actually used (`MediaCodecVideoEncoder` hardware vs
   OpenH264) and prefer hardware-only (drop `enableOpenH264`, or verify HW
   path). Quickest potential win.
2. Reuse a single `JavaI420Buffer` per resolution instead of allocating per
   frame; drop the CameraX output-rotation copy if measurable.
3. Proper fix: replace the `ImageProxy → I420 → push` path with the zero-copy
   camera-Surface → encoder path (libwebrtc `Camera2VideoCapturer` via
   `SurfaceTextureHelper`, `createVideoSource(true)`), keeping CameraX +
   ImageAnalysis for the QR-scan phase only. This is the GlideX-equivalent
   pipeline and the real fix for 60 fps at 1080p.
 4. Parked separately: manual quality override (Manual vs Dynamic, dashboard
    HTML + Android settings) so a user can pin a preset and stop the auto loop
    from rebinding/stalling the feed.
 5. **Companion output cap (PC side):** the vcam ring and decode pipeline are
    fixed at 1280×720 regardless of the negotiated source, so the PC discards
    everything above 720p even if the phone delivers it. **Decided (2026-08-06):
    bound-then-native output (ADR-005).** Create the ring at the session's
    native output bound (reserved so it never grows), bind the ffmpeg `scale`
    target and `yuy2Sink` to the bound-created writer, keep fps dynamic
    30–60+, and have the idle feed adopt the last session geometry. See §5.1.
    **Core implemented (2026-08-06):** the ring reserves one-frame capacity up
    to 4K via a new `max_frame_bytes` header field (`vcam_ring.h`, `ring.go`,
    `vcam.go` — `SetResolution` now validates against real capacity); the
    session fixes its output bound once from the capability report's ladder top
    (`session.go` `applyOutputBound`, clamped to the reservation); `OnTrack`
    waits for that bound before building the decoder; and the idle feed adopts
    the last session geometry and fps each tick (`idlefeed.go`).
    **Correction (2026-08-06):** the decode `scale` filter no longer forces
    `fps=<bound>` — that normalized/duplicated the source to the bound's rate
    instead of degrading gracefully. The filter now passes the source frame
    rate through, and the session syncs the ring header fps to each applied
    ladder step after a successful `set_quality` (`Writer.SetFPS`,
    `feedQuality`), so a 60→30 source downgrade drops the consumer's pace to
    30 instead of feeding it duplicated 60fps frames (ADR-005 §1.3 was always
    this; the code now matches). `applyOutputBound` also runs exactly once via
    an atomic CAS — a later report with a different ladder top can no longer
    re-flip the session's output geometry mid-session (consumer media type is
    fixed at graph build).

## 2.3 Roadmap — quality control enhancements (captured 2026-08-06)

Ideas from the session, ordered roughly by dependency. None started yet.

1. **60 fps and 2K ladder steps.** The ladder tops at 30 fps and 1080p
   today; add 720p60 / 1080p60 / 2K (2560×1440) presets. **The device is
   already asked what it can do**: `CapabilityProbe.standardLadder` includes
   2560×1440 (`probe/CapabilityProbe.kt:28`), filtered against the sensor's
   real YUV_420_888 output sizes and reported in `CapabilityReport.sizes`, and
   `quality.BuildLadder` (`internal/quality/adaptive.go:343`) builds steps
   purely from that report — so a 2K step appears automatically when the
   device says it can. What actually blocks 2K/60 fps is **not** probing, it is:
   the CPU copy chain (§2.2), the 10 Mbps bitrate ceiling (item 6 — `bitrateFor`
   wants ~11 Mbps for 2K30, ~26 Mbps for 4K30), and the 720p30 output target
   (item 7). Probe-driven ladder construction also means 4K60 should not be
   offered unless the device reports it.
2. **Manual 30/60 fps override (Android app + PC).** Merge into the parked
   Manual-vs-Dynamic override (§2.2 fix-plan item 4): the locked preset gains a
   framerate selector, on both the dashboard HTML and Android settings.
3. **Two-way settings sync (PC ⇄ Android).** One source of truth for the ladder,
   presets, thresholds, and the override, mirrored across both ends. Reuse the
   existing `control` RTCDataChannel with a small versioned settings protocol
   (send → apply → ack → persist). Open question: which side is authoritative —
   PC drives and phone confirms against its probe results, or full mirroring.
4. **Link-aware enforcement / auto-adjust.** Extend the adaptive engine inputs
   with **Wi-Fi connected state** (link up/down, AP handoff, cellular fallback)
   as a first-class signal, and enforce the override (Manual = engine suspended;
   Dynamic = current auto behavior). Open question: what to do on a mid-session
   Wi-Fi drop — hold the last step, force the minimum, or pause the feed.
5. **Codec + bitrate-mode capability reporting (device → PC).** Extend the
   existing probe/report path so the PC knows what the phone can really do
   before recommending or negotiating:
   - **H.265/HEVC detection** — `CapabilityProbe.detectEncoders()` already flags
     `h265` when a hardware HEVC encoder exists, but it is a name-only boolean.
     Add per-codec detail: the actual MediaCodec component name, hw/sw flag,
     supported sizes and fps ranges (`MediaCodecInfo.CodecCapabilities
     .videoCapabilities` for `video/hevc`), and a 0-byte or short media
     encode probe for HEVC (today `EncodeProbe.kt` hardcodes `video/avc` +
     VBR only).
   - **VBR/CBR capability flags** — per codec, report
     `EncoderCapabilities.isBitrateModeSupported(CBR / VBR / CBR_FD)` so the
     PC can pick a preset that the encoder will actually honor (today the
     encode probe assumes VBR and the live path runs under a fixed 10 Mbps
     ceiling).
   - **Reporting** — extend `CapabilityReport` (`control/CapabilityReport.kt`,
      delivered as `probe_result`) with a per-codec list: `name`, `hw`,
      `sizes`, `fps_range`, `bitrate_modes`. Consumed on the PC by the quality
      engine (ladder construction) and the E2E handshake. Prerequisite for
      SPEC §5's "H.265 negotiated only when both ends confirm support" and the
      §7.3/§7.4 capability pass, and for roadmap item 1 (which 60 fps steps to
      offer).
6. **Raise the bitrate ceiling — no hard 10 Mbps cap on either end.** The phone
   encoder is pinned to `DEFAULT_BITRATE_BPS = 10_000_000`
   (`core/StreamController.kt:65`, applied as sender `RtpParameters
   .maxBitrateBps` in `WebRtcController.setVideoMaxBitrate`). That ceiling is
   likely part of why high-res looks soft even when the link is fine, and it
   will cap 4K and 1080p60 regardless of the encode-path fix. Plan:
   - Make the ceiling per-preset and configurable (no magic constant), derived
     from the ladder preset's bitrate field and bounded by **measured link
     throughput** (`internal/receiver/session.go` `ThroughputMbps` + RTT/loss
     telemetry), not a fixed number.
   - Confirm the PC receive/decode path stays uncapped (it currently has no
     `-b:v`/maxrate — ffmpeg decodes whatever arrives; keep it that way) so
     there is no artificial limit on either end; 4K30 H.265 wants well over
     10 Mbps, 1080p60 H.264 up to ~20 Mbps.
   - Tie to item 5: only offer ceilings the encoder actually honors per its
     reported CBR/VBR modes; WebRTC congestion control still backs off below
     the ceiling when the link is saturated.
7. **PC output target must follow the source — stop downscaling everything to
   720p30.** **Decided (2026-08-06); core implemented 2026-08-06** —
   bound-then-native output (ADR-005), see §2.2 item 5 for the landed pieces.
   Today the receiver *always* outputs 1280×720@30 regardless of what the phone
   sends: `internal/receiver/decode.go` defaults (1280×720@30),
   `session.go:98` (`virtualcam.Config{Width: 1280, Height: 720, FPS: 30}`),
   and the idle feed. So even when the phone streams 1080p/4K, the vcam and
   MJPEG preview are downscaled to 720p30 — the quality engine adjusts the
   source while the output stays flat, i.e. the visible quality is "make
   believe." The PC decode budget is not the limit (off-line bench: 4K→720
   lanczos ~149 fps).
   - **Session output bound = negotiated source upper bound, chosen once per
     session** from `capability_report ∩ system_check_result ∩ measured PC
     decode budget` — a 1080p60 source yields a 1080p60 vcam + preview.
   - **Ring created at the bound** (reserved so it never needs to grow);
     `SetResolution` only moves within the reservation. Decoder `scale` target
     and `yuy2Sink.frameBytes` follow the bound-created writer.
   - **fps is dynamic 30–60+ within the session** (ring header fps is re-read
     per frame by consumers — already safe; `mycamfilter.cpp:246`).
   - **Mid-session ladder drops renegotiate only the source**; the decode
     `scale` filter absorbs them and the vcam format never flips (consumer
     buffer contract, ADR-005). Do not flip vcam format mid-stream.
   - **Idle feed adopts the last session geometry** so the idle→live handoff
     keeps the consumer's negotiated format stable.
   - Dependencies: this is what makes items 1–6 observable — 1080p60 steps,
     real CBR/VBR bitrates, and an uncapped ceiling are pointless if the PC
     still outputs 720p30.
8. *More additions pending — the list above was cut off mid-thought; remainder
   to be captured next session.*

## 3. Working binaries

| Binary | Source | What it does |
| --- | --- | --- |
| `mycam` | `cmd/mycam/main.go` | PC companion: receiver manager + signaling server + dashboard + diagnostics. Flags: `-host`, `-port` (0=auto), `-db` |
| `mycam-sender` | `cmd/mycam-sender/main.go` | Test-pattern sender (deterministic CI-style checks; the phone is device-verified). Flags: `-url`, `-w`, `-h`, `-fps`, plus quality/audio/torch/source controls |
| `app-debug.apk` | `android/` (Gradle) | Android app — capture + WebRTC + control. Built by `scripts\build-android.ps1`; device-verified on one device (§5) |

## 4. Module inventory (PC, Go)

| Package | Files | Status |
| --- | --- | --- |
| `internal/receiver` | `manager.go`, `session.go`, `decode.go`, `framestore.go`, `vcamout.go`, `control.go`, `idlefeed.go` | Core pipeline. Multi-peer manager, per-peer WebRTC sessions, ffmpeg decode (h264→YUY2→MJPEG), ring publish (session handoff via `livePublishers` count), standby test-card feed (`idlefeed.go`, SPEC §8), control channel handling (incl. ping/pong RTT for the quality engine). Tests: `stats_input_test.go`, `vcamout_test.go` |
| `internal/signaling` | `server.go`, `qr.go`, `index.go` | HTTP+WS server: pairing tokens (60s TTL, single-use), QR, SDP relay, source control API, preview, diagnostics |
| `internal/virtualcam` | `vcam.go`, `ring.go`, `testcard.go`, `vcam_ring.h` | `MyCamVcam` named file mapping ring (YUY2, slot-based, watchdog `last_write_ms`). `Writer.SyncSeq` for multi-producer sequence continuity; `TestCard` renders the standby card (SMPTE bars + 5x7 text + QR). Platform-neutral API + C header contract consumed by native backends. Tests: `vcam_test.go`, `testcard_test.go` |
| `internal/quality` | `adaptive.go` | Adaptive quality engine: sustain-first, downgrade-last; walks a caller-supplied config ladder from network/thermal signals (ADR-003). Inputs: RTT (control-channel ping), loss/jitter (stats), encode/decode fps, Wi-Fi RSSI, CPU/RAM/thermal. Capability-driven downgrades cap the ceiling for the session (anti-oscillation, SPEC §7.2.1). Tests: `adaptive_test.go` |
| `internal/store` | `store.go` | SQLite (modernc, pure-Go): device capability profiles + stream-session learning logs (SPEC §7.3/§7.4) |
| `internal/control` | `control.go`, `parse.go`, `report.go` | Control-channel message types, parsing, capability report structs |
| `internal/diag` | `diag.go` | Dashboard self-test: ffmpeg on PATH, vcam ring, CPU/RAM headroom, disk, network adapters |

## 5. Android app (Phase 1, device-verified on one device)

`android/` Gradle project: SDK 35, minSdk 26, AGP 8.7.3, Kotlin 2.0.21, project wrapper pinned to Gradle 8.10.2 (run `.\gradlew.bat :app:assembleDebug --no-daemon --no-watch-fs`). WebRTC via `io.getstream:stream-webrtc-android:1.3.10` (Maven Central). App package `com.mycam.app`; deep link `mycam://pair?...`.

| Package | Files | Status |
| --- | --- | --- |
| `capture` | `CameraController.kt`, `YuvConverter.kt`, `AnalysisFrameConsumer.kt` | CameraX Preview + ImageAnalysis; front/rear switch, torch, linear zoom, resolution/fps rebind; 1080p default analysis with 720p QR-scan phase; `setOutputImageRotationEnabled` (upright encoded frames — rotation in the pixels, not RTP metadata, which Pion/ffmpeg ignore); display-rotation rebind for portrait/landscape; continuous autofocus via `Camera2Interop`; `imageToI420` handles non-contiguous strides; analyzer thread reused across rebinds |
| `transport` | `WebRtcController.kt`, `WebRtcListener.kt` | H.264 SEND_ONLY peer (codec preferences), `control` data channel, mDNS field trial off, encoder bitrate cap via sender `RtpParameters.maxBitrateBps` (10 Mbps ceiling; WebRTC rate control drops below it only on transport congestion), RTCStats outbound-rtp sampler (encode fps/bitrate, measured as deltas over the stats window), teardown |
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
- **Stutter/cap is two-sided: phone encode path + companion output.**
  - *Phone:* on a healthy link (RTT 2–8 ms, 0% loss, RSSI −39 to −50 dBm) the phone sustains only 1–3 fps at 1080p/4K — a per-frame CPU copy chain (`ImageProxy → I420 → native` plus output-rotation copies), under investigation in §2.2. 720p holds ~30 fps.
  - *Companion:* the PC output is hard-capped at 720p regardless of the negotiated source — the vcam ring is created fixed at 1280×720 (`internal/receiver/session.go` `newSession`) and the ffmpeg decode pipeline's `scale` filter downscales every negotiated resolution (up to 4K from the capability-report ladder) to it. Even a phone that sustained 1080p would be downscaled to 720p at the ring. The ladder comment explicitly says "The output target (vcam) is unchanged." It should instead resize the ring/decode pipeline to match the negotiated step (see §2.2 fix plan).
  - Router/AP quality is a secondary factor on top of both: a weak/flaky AP stalls the feed further and the adaptive quality engine steps in (see §2.1).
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
