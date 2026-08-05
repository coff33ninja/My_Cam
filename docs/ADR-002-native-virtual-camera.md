# ADR-002 — Virtual Camera v1: Native Media Foundation / DirectShow (no OBS)

- Status: Accepted
- Date: 2026-08-05
- Updated: 2026-08-05 (Phase 2 resolution; MF backend implemented + verified — §"Implementation status")

## Context

The whole point of the product is that the phone camera becomes a normal Windows camera: selectable in Discord, OBS, Teams, Zoom, browsers. The default community path (OBS Virtual Camera) requires OBS to be installed and running, which makes the feature conditional on third-party software.

## Decision

v1 uses a native Windows virtual camera: register a device that consumes frames from our pipeline and presents itself as a video capture source. Target shape is a user-mode DirectShow filter registered as a capture device (whitelist/PrivateCamera approach), falling back to a signed kernel driver only if consumer compatibility demands it.

## Rationale

- No dependency on OBS. The camera works on a bare PC.
- Single frame pipeline (decode → composite → virtual device) covers preview, virtual cam, and recording later.
- User-mode DirectShow/MFT is the fastest path that still shows up in real apps; kernel driver is the escalation path with clear cost (signing).

## Consequences

- This is the highest-risk module. Research tracks are enumerated in SPEC §8 and must be resolved during Phase 0/2 before broad Phase 2 work.
- Compatibility with each target consumer (Discord/OBS/Teams/Chromium) must be verified on hardware.
- Windows-only interop lives in an isolated package so the rest of the codebase stays platform-neutral.

## Phase 2 resolution (2026-08-05)

The SPEC §8 research tracks are now resolved. Both backends are user-mode;
no kernel driver. Build toolchain is MSVC (VS2022 Community 14.44, Windows
SDK 10.0.26100) — the reference compiler for DirectShow/MF.

### Track 1 — Backend shape

Two complementary user-mode devices, because the target consumers split
across the two Windows capture APIs:

1. **DirectShow capture-source filter** (`vcam-filter/`), registered per-user
   (no admin) as a video capture device under
   `HKCU\Software\Classes\CLSID\{CLSID_VideoInputDeviceCategory}\Instance\{clsid}`.
   Visible to DirectShow consumers (SPEC track 2 below).
2. **Media Foundation virtual camera** (`vcam-mf/`) via `MFCreateVirtualCamera(
   MFVirtualCameraType_SoftwareCameraSource, ...)` (Windows 11 22H2 build
   22621+; dev machine 26200 qualifies). Visible to Media Foundation
   consumers. The camera's CLSID resolves to a software media source that
   reads the same ring.

### Track 2 — Consumer compatibility (measured/verified where possible)

| Consumer | Capture API | Backend that appears |
| --- | --- | --- |
| OBS Studio (win-dshow, 32.x on dev box) | DirectShow | DirectShow filter |
| Discord desktop | DirectShow | DirectShow filter |
| Microsoft Teams | Media Foundation | MF virtual camera |
| Chromium / Edge `getUserMedia` | Media Foundation | MF virtual camera |
| Windows "Camera" app | Media Foundation | MF virtual camera |

DirectShow-only virtual cameras (e.g. the OBS virtual cam) do NOT appear in
MF consumers (Teams, Camera app). Hence both backends are required for the
SPEC Phase 2 acceptance criterion (Discord/OBS/Teams).

### Track 3 — Feed path

Already resolved by the ring transport: `internal/receiver/vcamout.go`
produces YUY2 frames into the `MyCamVcam` named file mapping (§5 contract in
`internal/virtualcam/vcam_ring.h`), and both native backends consume it. No
ffmpeg/MF sink required. Ring consumers must open the mapping read-write for
the atomic-load protocol (ADR-004).

## Implementation status (2026-08-05)

MF backend implemented in `vcam-mf/` and verified by
`scripts/verify-vcam-mf.ps1` (PASS). Verified in-process: full source
contract (`IMFMediaSourceEx`, `IMFGetService`, `IKsControl`,
`IMFSampleAllocatorControl`), stream attributes (`PINNAME_VIDEO_CAPTURE`,
frameserver-shared), single selected stream (YUY2 1280×720@30), and 12/12
full-size samples carrying real ring content. Verified at system level: the
device "MyCam Camera (Windows Virtual Camera)" is created and enumerable via
`MFEnumDeviceSources`.

Two environment facts had to be discovered the hard way and are now codified
in the verify script:

1. **The FrameServer service must be running.** On machines with no physical
   camera the `Windows Camera Frame Server` (`FrameServer`) and
   `FrameServerMonitor` services are Stopped/Manual. With them stopped,
   `IMFVirtualCamera::Start` fails with `ERROR_PATH_NOT_FOUND`. Start once as
   admin: `Start-Service FrameServer; Start-Service FrameServerMonitor`.
2. **The source CLSID must be registered machine-wide (HKLM).** FrameServer
   runs as `NT AUTHORITY\LocalService`, which only reads the machine-wide COM
   class table. A per-user (HKCU) `regsvr32` is invisible to it and `Start`
   fails. `DllRegisterServer` therefore writes HKLM when elevated (falling
   back to HKCU for non-elevated same-user use); `verify-vcam-mf.ps1` runs
   the registration elevated (one UAC prompt).

FrameServer activation itself (the full pipeline: app → FrameServer →
source → ring) is not exercised by the harness; the remaining acceptance gate
is opening the device in a real consumer app (SPEC §12 Phase 2).

## Cross-references

- SPEC §8, §12 Phase 2, §14.2
- SPEC §8 research tracks 1–3 are resolved; status updated there
