# Project Status — My_Cam

Date: 2026-08-05. A living record of what exists in the repo right now, where each piece works, and what is next. If a file or module is not listed here, it is either scaffolding or dead weight.

---

## 1. What this project is

Android phone → WebRTC → Windows PC, exposed as a native virtual camera. Camera-first, local-first, composable pipeline (SPEC.md). The Android app does not exist yet (`android/app` is an empty placeholder) — the PC side is the entire current implementation, and the "phone" is simulated by `cmd/mycam-sender` (x264 test pattern over WebRTC).

## 2. Current state in one paragraph

The end-to-end LAN pipeline is **working and verified live**: `mycam-sender` encodes a test pattern with x264, streams H.264 over WebRTC/UDP, `mycam` decodes it via an ffmpeg subprocess pipeline, publishes YUY2 frames into a shared-memory ring, and serves an MJPEG preview + dashboard over HTTP. First-frame latency was debugged from 6.7s down to ~616ms (sustained ~29fps); root cause was sender-side per-slice pacing, now fixed (FINDINGS_phase1.md). The DirectShow virtual camera filter (`vcam-filter/`) is implemented and **verified end-to-end**: `scripts/verify-vcam.ps1` starts the ring producer, builds a filter→renderer graph, and confirms real YUY2 1280×720@30 ring content flows at ~30fps (ADR-004 documents the ring-mapping trap it exposed). The Media Foundation virtual camera backend is designed but **not yet implemented**. Quality adaptation engine and PC diagnostics are implemented with tests.

## 3. Working binaries

| Binary | Source | What it does |
| --- | --- | --- |
| `mycam` | `cmd/mycam/main.go` | PC companion: receiver manager + signaling server + dashboard + diagnostics. Flags: `-host`, `-port` (0=auto), `-db` |
| `mycam-sender` | `cmd/mycam-sender/main.go` | Test-pattern sender (stands in for the Android app). Flags: `-url`, `-w`, `-h`, `-fps`, plus quality/audio/torch/source controls |

## 4. Module inventory (PC, Go)

| Package | Files | Status |
| --- | --- | --- |
| `internal/receiver` | `manager.go`, `session.go`, `decode.go`, `framestore.go`, `vcamout.go`, `control.go` | Core pipeline. Multi-peer manager, per-peer WebRTC sessions, ffmpeg decode (h264→YUY2→MJPEG), ring publish, control channel handling. Tests: `stats_input_test.go`, `vcamout_test.go` |
| `internal/signaling` | `server.go`, `qr.go`, `index.go` | HTTP+WS server: pairing tokens (60s TTL, single-use), QR, SDP relay, source control API, preview, diagnostics |
| `internal/virtualcam` | `vcam.go`, `ring.go`, `vcam_ring.h` | `MyCamVcam` named file mapping ring (YUY2, slot-based, watchdog `last_write_ms`). Platform-neutral API + C header contract consumed by native backends |
| `internal/quality` | `adaptive.go` | Adaptive quality engine: sustain-first, downgrade-last; walks a caller-supplied config ladder from network/thermal signals (ADR-003) |
| `internal/store` | `store.go` | SQLite (modernc, pure-Go): device capability profiles + stream-session learning logs (SPEC §7.3/§7.4) |
| `internal/control` | `control.go`, `parse.go`, `report.go` | Control-channel message types, parsing, capability report structs |
| `internal/diag` | `diag.go` | Dashboard self-test: ffmpeg on PATH, vcam ring, CPU/RAM headroom, disk, network adapters |

## 5. Native virtual camera (Phase 2)

### DirectShow filter — implemented and verified
- `vcam-filter/mycamfilter.cpp` — capture-source filter presenting "MyCam Camera" as a video capture device; reads newest committed frame from the ring, delivers YUY2. Ring consumer maps read-write for the atomic-load protocol (ADR-004).
- `vcam-filter/tests/smoketest.cpp` — self-validating frame-flow harness: creates the filter, checks pins/caps (YUY2 1280×720@30 sample=1843200), connects to a NullRenderer and a counting renderer, runs 3s, verifies ≥75 frames and real (non-black) ring content. Exit 0 = PASS. (SampleGrabber/qedit callbacks never fire for this source in-process — the counting renderer is the ground truth.)
- `scripts/verify-vcam.ps1` — one-command reproducible verification: builds+registers the filter, builds and starts `tmp/ringwriter` (Go ring producer), builds and runs the harness, stops the producer, reports PASS/FAIL. `-Build` forces a filter rebuild; `-KeepProducer` leaves the ring up.
- `vcam-filter/baseclasses/` — vendored DirectShow base classes (MIT, `LICENSE-MIT` included).
- `scripts/build-vcam.ps1` — MSVC (VS2022 + WinSDK 10.0.26100) build → `vcam-filter/build/mycamfilter.ax`. Register per-user (no admin): `regsvr32 vcam-filter\build\mycamfilter.ax`.
- Build artifacts (`*.obj`, `*.lib`, `*.exp`, `build/`) are gitignored.
- Remaining: real-app appearance (OBS/Discord) — the harness proves in-process delivery, not that a consumer app enumerates the device (SPEC §12 Phase 2).

### Media Foundation virtual camera — designed, not implemented
- ADR-002 track: `MFCreateVirtualCamera(MFVirtualCameraType_SoftwareCameraSource, ...)` (Win11 22H2 22621+), CLSID resolves to a software MFT reading the same ring. Needed for Teams/Chromium/Camera-app consumers (DirectShow-only cameras are invisible to MF).

### Consumer matrix (ADR-002, resolved)
| Consumer | API | Backend |
| --- | --- | --- |
| OBS (win-dshow), Discord | DirectShow | filter (done) |
| Teams, Chromium, Camera app | Media Foundation | MF vcam (todo) |

## 6. Docs

| Doc | Purpose |
| --- | --- |
| `docs/SPEC.md` | The contract. §15 now includes diagnostics; virtual camera research tracks marked resolved |
| `docs/ADR-001-go-pion-stack.md` | Go + Pion WebRTC decision |
| `docs/ADR-002-native-virtual-camera.md` | Two user-mode backends (DS filter + MF vcam), no kernel driver; updated with Phase 2 resolution + consumer matrix |
| `docs/ADR-003-high-res-sources-downscaled-output.md` | No input resolution ceiling; bounded output target; measured capacity |
| `docs/ADR-004-directshow-ring-readwrite-mapping.md` | Ring consumers must map read-write: LOCK CMPXCHG faults on read-only views |
| `docs/FINDINGS_phase1.md` | First-frame latency root-cause investigation (6.7s→616ms), repro commands, live process table |
| `docs/FUTURE.md` | RTSP / ONVIF / IP camera sources — design sketch for a later phase |

## 7. What is NOT done yet (gaps)

- **Android app** — `android/app` is empty. The whole product intent is phone-first; the sender is a test stand-in.
- **Media Foundation virtual camera backend** — designed only. Phase 2 acceptance (Teams) depends on it.
- **Compositor** (`filter_complex` layouts) — SPEC Phase 3, not started.
- **Capability engine recommendation/self-learning UX** — store + control report exist; recommendation surfacing in the dashboard is minimal.
- **Audio** (Opus mic) — control surface exists; no end-to-end test.
- **iOS, USB fallback, remote/NAT, RTSP/ONVIF** — out of scope / future (SPEC §13, FUTURE.md).

## 8. Known active dev artifacts

- `tmp/pacedtest/main.go` — pacing harness (flood/paced/shim modes). Kept for repro; `tmp/` is committed.
- `tmp/ringwriter/main.go` — throwaway ring producer (animated YUY2) used by `scripts/verify-vcam.ps1` as the producer stand-in; `tmp/ringprobe/main.go` opens/reads the live ring.
- `data/` — runtime SQLite DB + logs; gitignored. Root-level `mycam.db*` also gitignored.
- ffmpeg `-report` files land in a stray `E` file — gitignored.
- Instrumentation notes in FINDINGS §"Instrumentation currently in source": `decode.go` may still carry `-loglevel debug` / per-flush logging to be cleaned before a release build.

## 9. How to run (current)

```
# PC companion (auto port, auto LAN IP)
go run ./cmd/mycam

# Test-pattern sender against it
go run ./cmd/mycam-sender -url http://127.0.0.1:<port>

# Build + register the DirectShow filter
powershell -File scripts/build-vcam.ps1
regsvr32 vcam-filter\build\mycamfilter.ax

# One-command end-to-end verification (builds filter+producer+harness, runs, PASS/FAIL)
powershell -File scripts/verify-vcam.ps1
```

## Cross-references

- SPEC §12 acceptance checkboxes drive §7 "what is NOT done"
- ADR-002/003 for the two design decisions in flight
- FINDINGS_phase1.md for the latency work behind "working and verified live"
