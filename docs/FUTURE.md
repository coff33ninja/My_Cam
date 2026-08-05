# Future: RTSP / ONVIF / IP Camera Sources

Forward-looking note on adding hardware IP cameras to My_Cam. This is a design sketch for a later phase, not a committed plan.

---

## 1. Why it fits the project

My_Cam is a camera pipeline: capture → transport → PC service → virtual camera / composite. Every stage is a swappable module (SPEC §3.4), and the PC side already speaks the language of remote video sources. Because the pipeline never assumes *where* frames come from, an IP camera is just another source that lands in the same `receiver` → `virtualcam` / `compositor` path.

Two broad classes of device:

- **RTSP-only cameras** (most IP cams, NVRs, webcams-over-LAN): stream H.264/H.265 over RTSP. No control protocol beyond the stream itself.
- **ONVIF cameras** (most professional/IP cams): expose an RTSP or RTP stream *plus* a SOAP control API (PTZ, presets, streams, discovery, profiles). ONVIF is a profile system — Profile S (streaming), Profile T (advanced streaming + motion), Profile G (recording) — on top of the same transport underneath.

## 2. Where it slots into the architecture

```
        IP CAMERA (RTSP/ONVIF)                       WINDOWS PC
   H.264/H.265 RTSP stream                    Dashboard (web UI)
        │                                             ▲
        │                                     ┌───────┴────────┐
        │      RTSP client (RTP depacketizer) ▼                ▼
        └────────────────────────►  SourceAdapter   ──►  VirtualCamOutput
        │       ONVIF SOAP (PTZ, presets)    │               / preview
        └───────────►  ONVIF Client ──► ControlEngine
```

A `sourceadapter` module normalizes every input (phone WebRTC peer, IP camera RTSP, future USB) into one internal frame type, so the receiver, compositor, and virtual camera don't change per source.

## 3. Scope sketch (later phase)

### In scope
- RTSP source: RTSP client, H.264/H.265 depacketization (the same codecs the phone path already decodes), RTSP auth, URL-based add (`rtsp://user:pass@host:554/stream1`), ONVIF auto-discovery via WS-Discovery.
- ONVIF source: Profile S/T stream provisioning, PTZ + preset control surfaced in the dashboard control channel, stream switching.
- Multiple cameras of mixed type (phone + RTSP + ONVIF) composited together.

### Out of scope (for this phase)
- NVR/DVR management (recording, timeline, storage).
- Camera-side recording / motion-triggered events beyond surface-level plumbing.
- Cloud/remote (non-LAN) camera access (consistent with SPEC §2).

## 4. Mapping to existing modules

| Existing piece | New work |
| --- | --- |
| `receiver` (WebRTC peers) | A parallel `rtsp` receiver that terminates RTP and hands frames to the same frame pipeline |
| `control` (data-channel JSON) | An `onvif` control adapter so dashboard sliders (PTZ, presets) target the camera instead of the phone |
| `capability` (profile DB) | Camera capability reports from ONVIF `GetDeviceInformation` / `GetProfiles` instead of Camera2 probes |
| `compositor` | Unchanged — sources are sources, layouts already merge N of them |
| `virtualcam` | Unchanged — receives frames, output is source-agnostic |
| `signaling` / pairing | Replaced by add-camera flow (URL + credentials + discovery) |

## 5. Protocol notes

- **RTSP** is plaintext by default; use RTSPS/TLS where the camera supports it. Credentials in the URL are the norm (mirror the existing `mycam://` pairing URI idea but for camera URLs).
- **ONVIF** discovery (WS-Discovery over UDP multicast) can enumerate cameras on the LAN; a "discover cameras" button in the dashboard is the natural entry point.
- **Codec reality**: IP cams are overwhelmingly H.264; H.265/HEVC and MJPEG exist. MJPEG is trivially supported by the pipeline and a fine low-cost fallback. The internal frame type must carry codec metadata so the virtual camera output layer can make the same decisions it makes for phone frames.
- **Interop in Go**: gortsplib (RTSP/RTP client) and a SOAP client for ONVIF cover the protocol surface; exact library choice is verified at implementation time, never assumed (SPEC §14 precedent).

## 6. Risks & open questions

1. **Auth variety** — cameras implement RTSP auth (basic/digest), HTTP digest, or nothing. Normalize in the client; do not ask the user to hand-roll it.
2. **PTZ semantics differ per vendor** — ONVIF standardizes the *interface*, not the behavior. Relative/absolute moves, speeds, and presets need a compatibility shim per vendor family, learned the way the capability engine learns phone quirks.
3. **Discovery reliability** — WS-Discovery is multicast and firewalls often block it; always fall back to manual URL entry.
4. **Latency budget** — RTSP pulls are not WebRTC-paced; TCP vs UDP transport selection and receive buffering decide whether latency stays in the same <200 ms class.
5. **Licensing** — RTSP/ONVIF client code and vendor SDKs may carry their own licenses; keep the module isolated so the core stays clean.

## 7. Suggested roadmap slot

This is a natural **Phase 5+** research track (alongside USB fallback and remote/NAT per SPEC §13), because it reuses the receiver pipeline and virtual camera that Phase 1–3 build. It does not change any locked decision in SPEC §14.

## Cross-references

- SPEC §2 (out of scope v1), §3.4 (composable pipeline), §4 (modules), §13 (roadmap)
- ADR-001 (Go + Pion stack — the RTSP/ONVIF client runs in the same process)
- ADR-002 (virtual camera output is source-agnostic by design)
