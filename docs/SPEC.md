# My_Cam — Wireless Camera Bridge

Specification. Working title `My_Cam`. This document defines what we are building, why, and how it is verified. Code does not exist yet; this is the contract for everything that follows.

---

## 1. Goal

One Android phone acts as a wireless camera for a Windows PC: the phone streams its camera(s) to the PC over local Wi-Fi, the PC exposes it as a virtual camera alongside the PC's own webcam, and phone + PC cameras can run simultaneously — individually or composited into one feed.

The product is camera-first. It does one thing and does it well.

## 2. Scope

### In scope (v1)

| Piece | Deliverable |
| --- | --- |
| Android app | Camera capture (CameraX, Camera2 probe), hardware H.264/H.265 encode, WebRTC transport, QR pairing, control channel, front/rear switching, torch, mic audio, quality presets, battery/temperature/Wi-Fi stats |
| PC companion | WebRTC receiver service (multi-peer), local web dashboard (pairing QR, sources, live preview, stats, recommendations), virtual camera output, capability engine, local device-profile DB, self-learning feedback |
| Multi-camera | N phone sources + PC webcam; each source exposable as its own virtual camera, plus one composited feed |
| Fallback | If no virtual camera backend is available, the dashboard still gives a low-latency preview and a browser-consumable URL |

### Out of scope (v1)

- iOS app
- Internet / remote (non-LAN) streaming
- USB fallback transport
- Custom native kernel-driver virtual camera (separate research track, later phase)
- Bluetooth control channel
- Phone-side recording
- Two-way audio (PC → phone speaker)
- A compatibility web service (interface reserved, local-first is the default)

## 3. Principles

1. **Hardware APIs are authoritative; web/DB information is advisory.** If the spec sheet says 4K60 but Camera2 says no, the phone wins.
2. **Local-first.** Everything works on a single LAN with zero cloud dependency. Remote lookup is an optional later layer.
3. **Camera-first.** No file manager, no weather widget, no remote-control bloat.
4. **Composable.** Phone camera → transport → PC service → virtual camera / composite is a pipeline of swappable modules, so MediaPipe processing or new transports slot in later without redesign.

## 4. Architecture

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
                               (v1: OBS Virtual Camera,
                                fallback: preview/URL)
```

### Modules (PC)

| Module | Responsibility |
| --- | --- |
| `receiver` | N concurrent WebRTC peers; video+audio+data channel; stats (latency, loss, jitter) |
| `signaling` | Local WebSocket + HTTP server; pairing-token issuance; SDP exchange |
| `capability` | Device profile store (SQLite), recommendation engine, stream-outcome learning |
| `compositor` | Merges sources (side-by-side / PIP / grid) when "Combined" is requested |
| `virtualcam` | Feeds a source or composite to the virtual camera backend; preview fallback |
| `dashboard` | Served by the same process; QR pairing, source management, layouts, stats, recommendations |

### Modules (Android)

| Module | Responsibility |
| --- | --- |
| `capture` | CameraX/Camera2; camera switching, torch, zoom |
| `encode` | MediaCodec hardware H.264/H.265 at negotiated settings |
| `transport` | WebRTC peer (video + optional Opus audio + data channel) |
| `control` | Sends/receives control JSON over the data channel |
| `pairing` | QR scan → signaling connect → ICE exchange |
| `probe` | Camera2 capability enumeration and live setting validation |
| `telemetry` | Battery, temperature, Wi-Fi signal, stream health |

## 5. Transport & protocol

- **Transport:** WebRTC (DTLS-SRTP). Chosen for hardware encoding, adaptive bitrate, congestion control, audio, encryption, and future NAT traversal.
- **Video:** H.264 baseline→high (universal). H.265 negotiated only when both ends confirm support. The receiver accepts high-resolution sources (1080p, 2K, 4K) and outputs at the session's **native output bound** (ADR-005): the bound is the negotiated source's native size chosen once per session (e.g. 1080p60 in → 1080p60 out), and the decode `scale,pad` filter matches the source to it while the frame rate passes through (no fps normalization — the ring header tracks the source ladder). fps is dynamic 30–60+ within the session. Bitrate adapts via WebRTC congestion control; a manual quality preset caps the source's upper bound. Degradation is feedback-driven and downward on the **source** — bitrate first, then resolution/fps steps (4K → 1080p → 720p); the output bound stays fixed for the session (mid-session steps renegotiate the source only, never the vcam format).

- **Transport:** any network adapter the OS exposes. The pair never assumes the link type — Ethernet, Wi-Fi 5/6/6E, 5G (tethering or standalone), VPN tunnels, IPN — because the same link can change (Ethernet ↔ Wi-Fi ↔ VPN) while streaming. The actual capacity comes from measured throughput/RTT/loss/jitter (WebRTC congestion control + telemetry), not from the adapter's nominal link speed.
- **Audio:** Opus mic stream, optional (default off).
- **Control:** a dedicated RTCDataChannel. All messages are JSON.

### Signaling / pairing

1. PC starts `signaling` on a dynamic LAN port and renders a QR code.
2. QR payload (URI):
   ```
   mycam://pair?v=1&host=<pc-lan-ip>&port=<port>&token=<single-use-token>
   ```
3. Phone scans → connects to `ws://host:port/ws?token=...`.
4. Token is single-use, 60s TTL, regenerates on each pairing-session start, and is bound to the phone that consumed it. QR stops displaying once paired.
5. SDP offer/answer + ICE candidates exchange over the WebSocket. ICE runs on the local network only (mDNS/STUN-free; direct host candidates). Media flows phone→PC.

### Control messages (data channel, JSON)

| Direction | Message | Purpose |
| --- | --- | --- |
| Phone → PC | `capability_report` | Device + camera metadata (see §7) |
| PC → Phone | `set_source` | front / rear / off |
| PC → Phone | `set_torch` | on / off |
| PC → Phone | `set_quality` | resolution / fps / bitrate preset |
| PC → Phone | `set_zoom` | zoom factor |
| PC → Phone | `set_audio` | mic on / off |
| Phone → PC | `telemetry` | battery, temperature, Wi-Fi RSSI, encode stats (measured fps + bitrate) |
| Phone → PC | `stream_event` | started / stopped / error / throttled |
| Phone → PC | `probe_result` | result of a settings probe attempt |
| PC → Phone | `system_check` | ask the phone to run a short encode probe (width/height/fps/samples) |
| Phone → PC | `system_check_result` | probe outcome: ok, measured fps, bitrate, codec, start timestamp |
| Both | `ping` / `pong` | keepalive + RTT — the PC's adaptive engine samples round-trip time over the control channel via ping/pong (§7.2) |
| Both | `error` | structured failure info |

**E2E handshake (link verification):** `system_check` asks the phone to encode
a short burst at a requested resolution with its real encoder and reply
`system_check_result` with measured fps + bitrate and a start timestamp. The PC
times the round trip and, together with video bytes received during the window,
reports live RTT and throughput. This powers the dashboard's "Verify link"
button and the phone's in-app connection test (user-facing on both ends, §15).

## 6. Reconnect & resilience

- Lost media connection → exponential backoff reconnect to the signaling server; the stream restarts automatically. Live stream = always drop old frames, never buffer.
- Phone screen off / app backgrounded → foreground service holds the camera and stream.
- Thermal throttling (from `telemetry`) → receiver automatically downgrades the **source** to the next-lower quality preset and notifies the user.
- Congestion / packet loss / high latency / weak Wi-Fi signal → same downgrade path on the source: bitrate, then resolution/fps steps (4K → 1080p → 720p). The output bound stays fixed for the session (ADR-005); quality only drops when hardware or network actually degrades.
- The downgrade path is stable against oscillation: a step the encode/decode path cannot sustain (encode/decode fps below target) is **capped off** for the rest of the session, while a network-caused downgrade recovers once the link does (§7.2.1).
- Multiple phones → each gets its own peer, its own virtual camera, and its own controls.

## 7. Capability engine

### 7.1 Capability report (phone → PC)

Probed from Camera2 characteristics + MediaCodec — never from marketing specs.

```json
{
  "device": { "manufacturer": "Samsung", "model": "SM-X520", "android": "16", "fingerprint": "samsung/sm-x520..." },
  "cameras": [
    {
      "id": "0",
      "facing": "rear",
      "sizes": [["3840x2160", 30], ["1920x1080", 60], ["1920x1080", 30]],
      "encoders": ["h264", "h265"],
      "hardware_level": "full",
      "capabilities": ["raw", "burst", "eis", "flash"],
      "quirks": []
    }
  ]
}
```

`quirks` is populated by probes and learned sessions — e.g. "4K disables stabilization", "autofocus lost above 1080p".

### 7.2 Recommendation logic

The PC picks the best configuration for the whole pipeline, not just the phone:

```
phone_capabilities ∩ pc_decode_capabilities ∩ network_budget
```

The intersection has **no artificial resolution ceiling** — the source runs at
the highest config the phone, network, and PC decode budget allow (up to the
phone's maximum, typically 4K). The PC's **output bound follows the source**
(ADR-005): at session start it is set to the negotiated native size that the
capability report, `system_check_result`, and measured PC decode budget
support, so a 1080p/4K phone yields a 1080p (or higher) vcam + preview instead
of a fixed 720p30. The PC never forces the phone down just to fit. The
network budget is **measured, not assumed from the adapter** (a gigabit
Ethernet link and a 5G tether each report their own real throughput/loss via
congestion control + telemetry):

- Phone capable of 4K60 + healthy network + PC decode headroom → recommend **4K30 H.265**, output bound 4K.
- Phone 4K30 + Wi-Fi 6/5G + decodable PC → recommend **4K30 or 1080p60 H.264/H.265**, chosen from measured budget; output bound matches the recommended step.
- Phone 1080p30 + constrained budget (poor signal, tunnel overhead) → recommend **1080p30 H.264**, then let telemetry drive downward if needed.
- Unknown device → conservative default **720p30 H.264**, then probe upward as far as hardware and network sustain.

Sustain-first, downgrade-last: both ends run whatever quality is configured for
as long as hardware and network hold; quality is lowered **only** on actual
degradation — congestion, loss, latency, or thermal — via the source
steps (4K → 1080p → 720p), bitrate first. The output bound stays fixed for the
session; mid-session downgrades are absorbed by the decode `scale` filter, and
fps stays dynamic 30–60+ (ADR-005).

### 7.2.1 Adaptive control loop (anti-oscillation)

One controller (`internal/quality`) walks the ladder. Each evaluation tick
combines the full signal set from both ends:

- **RTT** — ping/pong round-trip over the control data channel (ICE
  candidate-pair RTT is unreliable in pion stats, so the PC measures the data
  path directly).
- **Packet loss + jitter** — WebRTC inbound-video stats.
- **Decode throughput** — frames/sec the PC's decode pipeline actually
  publishes to the ring (ignored during the ~4s startup ramp).
- **Encode throughput** — phone telemetry `encode_fps`/`encode_bitrate`,
  measured as deltas over the stats window by the phone's outbound-rtp sampler.
- **Wi-Fi RSSI** — phone telemetry; a weak signal steps the source down before
  loss spikes.
- **PC host load** — CPU/RAM headroom and thermal state.

A sustained (SustainSamples) bad sample steps the source down; sustained good
samples step back up, gated by a cooldown and a post-downgrade lockout.
Downgrades split into two classes:

- **Capability-driven** (encode or decode fps below the step's target — the
  source or sink has proven it cannot sustain that step): the controller's
  **ceiling is permanently capped at the new step for the session**, so it
  settles at the highest config the pair can actually sustain instead of
  re-climbing into a step it just failed (the 4K/1080p → 3fps → downgrade →
  re-upgrade → downgrade oscillation).
- **Network-driven** (loss, RTT, jitter, RSSI): transient; the ceiling is
  untouched and the ladder re-climbs once the network recovers.

The ceiling resets on a fresh session (new pairing/stream).

### 7.3 Profile store

- SQLite keyed by device fingerprint.
- Lookup order: local profile → (future) remote compatibility service → generated probe profile.
- Unknown device → run a probe pass: attempt candidate settings, record `probe_result` for each, cache the profile.

### 7.4 Self-learning

Every completed stream session logs a row:

```
device_fingerprint, camera_id, resolution, fps, codec, bitrate,
stabilization, hdr, focus_mode, exposure_mode,
outcome: SUCCESS | FAIL | CRASH | FRAME_DROPS | THERMAL | HIGH_LATENCY
```

Aggregated per device+config and surfaced as **⭐ recommended** / **⚠️ avoid**. The compatibility knowledge becomes real-world behavior, not a spec sheet. Data stays local.

## 8. Virtual camera strategy

| Tier | Backend | Status |
| --- | --- | --- |
| v1 | Native Media Foundation / DirectShow virtual camera | No OBS dependency. Two user-mode backends: DirectShow capture-source filter + Media Foundation virtual camera (`MFCreateVirtualCamera`, Win11 22621+) |

Virtual camera research tracks (resolved at Phase 2 start, see ADR-002):

1. **Backend shape — resolved:** two user-mode backends, no kernel driver.
   DirectShow filter registered per-user under
   `HKCU\Software\Classes\CLSID\{CLSID_VideoInputDeviceCategory}\Instance\{clsid}`
   (no admin); MF virtual camera via `MFCreateVirtualCamera(
   MFVirtualCameraType_SoftwareCameraSource)` backed by a software MFT.
   MSVC build toolchain.
2. **Consumer compatibility — resolved (matrix in ADR-002):** OBS (win-dshow)
   and Discord desktop enumerate DirectShow; Teams, Chromium, and the Camera
   app enumerate Media Foundation. Both backends are required.
3. **Feed path — resolved:** both backends consume the existing `MyCamVcam`
   ring produced by `internal/receiver/vcamout.go`. No ffmpeg/MF sink needed.
   Consumers must open the mapping read-write for the atomic-load protocol
   (ADR-004).

**Standby output (idle feed):** with no phone connected, the ring carries a
live test card instead of black — SMPTE color bars, a sweeping line, device
name + dynamic status text (pairing ready / connected / offline), a clock, and
the pairing QR. It is produced by a Go-side idle producer
(`internal/receiver/idlefeed.go`, rendering via `internal/virtualcam/testcard.go`)
in the same YUY2 format and geometry as the last session's output bound
(ADR-005), so the virtual camera always shows meaningful content, the ring
stays enumerable before the first phone, and the idle→live handoff does not
change the consumer's negotiated format. Handoff is in-process: a session's
first committed ring frame takes over and the idle feed stops (a
`livePublishers` count); when the last session ends, the idle feed resumes.
Both producers call `Writer.SyncSeq()` before their first write so the shared
header sequence — and therefore the consumers' slot index — continues
seamlessly (ADR-004).

Compositor backend: ffmpeg `filter_complex` composite → virtual camera input. The identical composite feeds the preview fallback, so one code path covers both.

## 9. Security

- Media is encrypted in transit (DTLS-SRTP) by construction.
- Pairing token: single-use, 60s TTL, bound to the consuming phone.
- No listening port is reachable without a valid token.
- Pairing UI only active on demand; auto-expires.
- No telemetry or analytics are sent off-LAN. Compatibility data is opt-in if a remote lookup is ever added.

## 10. Constraints

- **Latency:** typical end-to-end < 200 ms on a healthy LAN; acceptable < 400 ms. Live-stream semantics (always drop, never buffer).
- **Quality:** sustain-first, downgrade-last. The source runs at the highest config the phone/camera, network, and PC decode budget allow — up to 4K for modern phones and high-bitrate IP cameras. The PC outputs at the session's **native output bound** (chosen once per session from the negotiated source; ADR-005) — no fixed 720p downscale. Quality drops only on actual hardware/network degradation (bitrate → resolution/fps steps); no artificial input ceiling. (ADR-003 input side, ADR-005 output side)
- **Network:** works over any adapter — Ethernet, Wi-Fi 5/6/6E, 5G cellular (tether/standalone), VPN tunnels, IPN. Budget is measured in real time, never assumed from the adapter type or nominal link speed.
- **Multi-source:** the PC handles several simultaneous peers without the UI choking (target: 2 phone + 1 webcam on the dev machine, an 8-core/16-thread Ryzen with gigabit Ethernet + Wi-Fi 6).
- **Battery:** quality presets should exist for battery-conscious streaming; app surfaces battery + temperature.
- **Codec:** H.264 must work on essentially any Android device; H.265 is a bonus.
- **Windows 10/11** for the PC companion.

## 11. Edge cases

| Case | Behavior |
| --- | --- |
| Wi-Fi drops mid-stream | Auto-reconnect with backoff; live feed resumes |
| Adapter switch (Ethernet ↔ Wi-Fi ↔ VPN) mid-stream | Congestion control re-measures the new budget; source steps down only if the new link requires it |
| Weak 5 GHz / flaky router | Quality auto-downgrades on measured loss; USB fallback noted as a future transport |
| 5G tethering / cellular | Sustains high quality on good signal; steps down on loss/jitter, recovers on improvement |
| VPN / IPN overhead | Treated as measured budget reduction; tunnel reconnects trigger the same backoff |
| Phone locks screen | Foreground service keeps camera + stream alive |
| Thermal throttle | Automatic downgrade + user notification |
| No OBS installed | Preview + URL fallback; virtual camera disabled with a clear message |
| No camera connected | Ring carries the live standby test card (status + pairing QR) — the virtual camera never shows black; a session takes over on its first frame and hands back on disconnect |
| Two phones at once | Separate peers, separate virtual cameras, independent controls |
| Unknown phone model | Conservative default, probe pass, profile cached |
| Pairing QR stale | Token expires; PC shows a fresh QR |
| App killed mid-stream | PC shows source offline; reconnection offered |

## 12. Acceptance criteria

### Phase 1 — End-to-end proof of concept
- [x] Phone app scans PC QR, streams rear camera over LAN; PC dashboard shows live preview
- [ ] Latency on a healthy Wi-Fi LAN is typically under 200 ms
- [x] Front/rear switch, torch, and quality preset changes work via the control channel while streaming
- [ ] Phone app streams at the negotiated quality (up to 4K on capable hardware/network); the PC sustains it and only downgrades the source when congestion/loss/thermal/hardware feedback demands it
- [ ] The PC's output bound matches the negotiated source (ADR-005): a session whose source sustains 1080p60 produces a 1080p60 vcam + preview, not a fixed 720p30; fps stays dynamic 30–60+ without a vcam format change
- [ ] Mid-session source downgrades (e.g. 4K → 720p) keep the output bound stable and are absorbed by the decode `scale` filter — no consumer-visible format flip
- [ ] Disconnect (app killed, Wi-Fi off) and reconnect behaves correctly
- [x] Capability report is exchanged and the device profile is persisted to SQLite
- [x] PC self-test reports ffmpeg/vcam/CPU/RAM/disk/adapters with a verdict (SPEC §15.1)
- [x] E2E handshake verifies a connected phone from the dashboard: RTT, encode fps, bitrate, throughput (SPEC §15.2)

### Phase 2 — Virtual camera & audio
- [ ] "Phone Camera" appears as a selectable camera in Discord/OBS/Teams without OBS running
  - [ ] DirectShow backend (`vcam-filter/`): appears in OBS win-dshow and Discord
  - [x] Media Foundation backend (`MFCreateVirtualCamera`): implemented and verified — device "MyCam Camera" registers and enumerates via `MFEnumDeviceSources`; the harness activates the source in-process and pulls full-size ring frames (`scripts/verify-vcam-mf.ps1`; Teams appearance under the parent bullet)
  - [x] Filter consumes the live `MyCamVcam` ring and delivers the decoded feed (verified in-process via `scripts/verify-vcam.ps1`; real-app appearance under the parent bullet)
- [ ] Mic audio streams; toggle works
- [ ] PC webcam is enumerable as its own source; "Phone Camera" and "PC Camera" coexist

### Phase 3 — Compositing
- [ ] "Combined Camera" outputs phone + PC side-by-side and PIP layouts
- [ ] Layout switching works live without re-selecting the camera in the consuming app

### Phase 4 — Capability intelligence
- [ ] Recommendation engine picks sensible configs for known and unknown devices
- [ ] Self-learning records sessions and surfaces ⭐/⚠️ ratings per device+config
- [ ] Probe pass runs on unknown devices and caches results

## 13. Roadmap

| Phase | Content |
| --- | --- |
| 0 | This spec; ADRs for each locked decision; repo scaffold |
| 1 | PC receiver + signaling + dashboard; Android capture + WebRTC; LAN proof of concept |
| 2 | Native virtual camera (DirectShow/MFT); audio; multi-source; control polish |
| 3 | Compositor + layouts |
| 4 | Capability engine + profile DB + self-learning |
| 5 | Research tracks: USB fallback, remote/NAT, iOS |

## 14. Decisions

### Locked

1. **PC companion stack:** Go + Pion WebRTC, single binary, built-in web dashboard served by the same process. (ADR-001)
2. **Virtual camera v1:** native Media Foundation / DirectShow, no OBS dependency. (ADR-002)
3. **Composite backend:** ffmpeg `filter_complex` → virtual camera / preview.
4. **High-res sources, native output bound:** no input ceiling — the receiver accepts 1080p/2K/4K and IP-camera feeds; the session output bound is the negotiated native size chosen once per session (ring created at the bound, fps dynamic 30–60+), not a fixed 720p30. (ADR-003 input side; ADR-005 output side)
5. **Ring consumer access:** native backends open the `MyCamVcam` mapping read-write so the interlocked load protocol can run; LOCK CMPXCHG faults on read-only views. (ADR-004)

### To confirm at implementation

4. ~~Android transport SDK artifact~~ **resolved:** `io.getstream:stream-webrtc-android:1.3.10` on Maven Central — a modern libwebrtc fork whose Java API (PeerConnectionFactory, RtpCapabilities, DataChannel.Buffer, RTCStats) is used by `android/app`. `setCodecPreferences` narrows the offer to H.264; mDNS obfuscation is disabled via field trial for plain host candidates.
5. Naming/branding of the virtual cameras and the product.

## 15. Diagnostics & verification

Both ends get user-facing health checks: a PC self-test and a phone↔PC
end-to-end handshake.

### 15.1 PC self-test (dashboard "Run PC self-test", `GET /api/diagnostics`)

`internal/diag` measures what the pipeline actually depends on:

- **ffmpeg** on PATH + version (the decode pipeline's sole external binary)
- **virtual camera ring:** create + write a throwaway frame (distinct ring name — the live feed is never touched)
- **CPU** name + logical threads, **RAM** total + available
- **data-disk** free space
- **network adapters:** link state, nominal link speed, addresses

Plus a `decode_tier` estimate from thread count (a floor, not a ceiling) and a
verdict — `pass` / `warn` / `fail` — with a list of issues. Nominal adapter
speed is reported for information only; the real budget is the measured
handshake / congestion-control figures (§7.2), never the label.

### 15.2 E2E handshake (dashboard "Verify link", `POST /api/sources/{id}/verify`)

1. PC sends `system_check` over the data channel (default 1080p30, 60 frames).
2. Phone encodes the probe burst with its real encoder and replies
   `system_check_result` with measured fps + bitrate and a start timestamp.
3. PC reports: probe ok?, round-trip time, phone encode fps, bitrate, codec,
   and video throughput measured during the window (`RxBytes · 8 / elapsed`).

Failures (no control channel, timeout, probe error) are surfaced in the result
rather than silently skipped, so a phone that cannot sustain the link is caught
before a session degrades unexpectedly. The Android app mirrors the dashboard
with an in-app "test connection" view (Phase 4).
