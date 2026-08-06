# ADR-005 — Native Output Bound (Bound-then-Native)

- Status: Accepted
- Date: 2026-08-06
- Supersedes: the output-side half of ADR-003 (fixed 720p30 output target). The
  input-side half (no resolution ceiling on the source) is unchanged.

## Context

The receiver always outputs 1280×720@30 regardless of what the phone sends:
`internal/receiver/session.go` `newSession` creates the vcam at
`virtualcam.Config{Width: 1280, Height: 720, FPS: 30}` and the ffmpeg decode
pipeline's `scale` filter (`decode.go`) downscales every negotiated resolution
(up to 4K from the capability report) to it. So even a phone that sustains
1080p/4K has its quality discarded at the ring — the visible quality is "make
believe," and the roadmap (STATUS §2.3 item 7) cannot be observed.

The output should follow the negotiated source. The question is *how* it can,
given the native consumers:

- **fps is already dynamic per frame and safe.** The DirectShow filter re-reads
  `m_ring.fps()` on every `FillBuffer` (`vcam-filter/mycamfilter.cpp:246`) and
  paces delivery from it, so 30 ↔ 60 transitions at a fixed resolution are
  consumer-safe.
- **mid-session resolution flips are NOT safe.** The DirectShow filter copies
  `min(ring.frameBytes, cbData)` where `cbData` is the allocator buffer size
  fixed at graph build from the negotiated media type
  (`mycamfilter.cpp:252`). A ring frame **larger** than the negotiated size is
  silently truncated and black-padded → corrupt output in Teams/OBS/Camera.
  Media Foundation and the real consumers have the same single-format
  expectation (ADR-002).

The ring mapping is also fixed-size at creation: `virtualcam.New` computes
`total = frameBase + slotCount*frameBytes` once (`vcam.go:127`), and
`Writer.SetResolution` (`vcam.go:240`) updates only the header — growing the
advertised `frameBytes` beyond the mapping's reserved size would overflow the
mapping. So the bound must be established at ring creation, not grown into
later.

## Decision

**Bound-then-native:** the session output bound equals the negotiated native
size of the source, chosen **once per session** at session start, and the ring
is created at that bound before decoding begins.

1. **Output bound selection (SPEC §7.2):** at session start, compute the bound
   from `capability_report ∩ system_check_result ∩ PC decode budget`
   (measured, not nominal). A phone that sustains 1080p60 on a healthy link
   yields a **1080p60** vcam + MJPEG preview — native, not downscaled to 720p.
   A 4K-capable phone yields a 4K bound when the PC decode bench and network
   budget support it.
2. **Ring created at the bound:** the ring mapping is created (or re-created,
   with a reserved maximum so it never needs to grow) at the session bound.
   `SetResolution` only ever moves within the reserved size.
3. **fps fully dynamic 30–60+** within the session (consumers re-read the
   header's fps per frame); the ladder's fps field is honored end-to-end.
4. **Mid-session ladder steps renegotiate only the source (encoder) side.** The
   phone rebinds its camera; the output stays at the session bound — the decode
   `scale` filter absorbs the source's lower resolution/fps. **No mid-session
   vcam format flips** (the consumer buffer constraint).
5. **Idle feed matches the last session geometry** so the ring's format is
   stable across the handoff boundary: the standby test card renders at the
   last session's bound, not a hard-coded 1280×720.

## Rationale

- A per-session bound chosen from the measured pipeline gives real native
  output (1080p60 in → 1080p60 out) without violating the consumer buffer
  contract: each consumer negotiates exactly one stable format per session.
- Reserving the ring at the bound avoids the re-mapping/overflow trap entirely;
  consumers never see an advertised frame larger than the mapping.
- fps dynamism is nearly free — the ring already carries fps in the header and
  consumers already re-read it per frame.
- Keeping mid-session changes source-only preserves the DirectShow/MF graph
  lifetime (one negotiated media type per connection), which is what Teams/OBS
  and the Camera app rely on.
- IP-camera (RTSP/ONVIF) sources plug into the same path: an RTSP source's
  negotiated stream (e.g. 1080p30 H.265) feeds the identical "choose bound
  once, decode-to-bound" flow (FUTURE.md §2 `sourceadapter`).

## Consequences

- Consumers keep a stable single format per session; no truncation/corruption.
- 1080p60 in → 1080p60 out on hardware/network that sustains it; the 720p cap
  is gone (STATUS §2.3 item 7 resolved).
- The bitrate ceiling work (STATUS §2.3 item 6) becomes meaningful: a 1080p60
  or 4K bound needs a per-preset ceiling derived from measured link throughput,
  not the fixed 10 Mbps constant.
- Ring creation must reserve (or re-create at) the bound; `SetResolution`
  stays bounded by the reservation. `decode.go`'s scale target and
  `yuy2Sink.frameBytes` must be built from the bound (they already read the
  writer's geometry, so binding them to the bound-created writer suffices).
- The decode `scale` filter applies **no `fps=` normalization** — the output
  frame rate passes through the source, and the session syncs the ring header
  fps to each applied ladder step after a successful `set_quality`
  (`Writer.SetFPS`). Forcing `fps=<bound>` duplicates degraded sources and
  falsifies the PC decode-budget measurement (`sink.FPS()`), which defeats the
  graceful-degradation loop.
- The decode `scale` filter **never upscales**: `min(iw,W)/min(ih,H)` makes the
  bound a downscale-only ceiling, so a source degraded below the bound is
  delivered at native size centered on the bound canvas (pad) instead of
  fabricated up to it. The pipeline only downsizes or passes through; it never
  invents pixels (the YouTube-auto analogue of the adaptive quality loop).
- Idle feed renders at the last session bound (test card resize on handoff).
- Implementation order (incremental): (1) bound selection, (2) ring created at
  the bound, (3) decoder scale + sink follow, (4) idle feed adopts last
  geometry, (5) verify with a live 1080p60 source.

## Cross-references

- SPEC §5 (transport), §7.2 (recommendation logic), §8 (virtual camera
  strategy — idle feed), §10 (constraints), §12 Phase 1, §14.4 (decisions)
- ADR-003 (superseded on the output side only), ADR-002, ADR-004
- STATUS §2.2 fix-plan item 5, §2.3 items 6 & 7
- FUTURE.md §2 (IP-camera `sourceadapter`)
