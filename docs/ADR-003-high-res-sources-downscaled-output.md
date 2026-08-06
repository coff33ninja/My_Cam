# ADR-003 — High-Res Sources, Downscaled Output

- Status: Accepted (input side); **superseded on the output side by ADR-005
  (2026-08-06)** — the "no resolution ceiling on the source" decision stands,
  the "downscale to a fixed 720p30 output target" decision is replaced by a
  native output bound chosen once per session.
- Date: 2026-08-05

## Context

The phone hardware can capture 1080p60, 2K, 4K, and beyond. The receiver must
be able to **accept and decode high-resolution sources** and downscale them to
the virtual-camera output target. Receiving 4K and downscaling to 720p output
yields visibly sharper detail than a natively-720p source, so the input side
should use the full capability range that the phone, network, and PC decode
hardware allow. The product targets any PC and any network path — the dev
machine alone (Ryzen 7 2700X, 8c/16t, gigabit Ethernet + Wi-Fi 6, 5G tethering
available) sustains 4K decode comfortably, and faster machines do even more.
Links are heterogeneous: Ethernet, Wi-Fi 5/6/6E, 5G, VPN tunnels, and IPN can
all carry the stream, so the pipeline must measure capacity rather than assume
it from the adapter.

## Decision

There is **no resolution ceiling on the input**. The receiver accepts whatever
the phone sends (1080p, 2K, 4K) as long as the phone, network, and PC decode
hardware support it, then downscales to the configured output target
(720p30 by default, configurable). Network capacity is **measured in real time**
(throughput/RTT/loss/jitter via WebRTC congestion control + telemetry) and
works over any adapter — Ethernet, Wi-Fi 5/6/6E, 5G, VPN, IPN — with no
assumption baked in from the adapter type.

The **output target** is the bounded thing: the virtual camera / composite feed
geometry is fixed per session (e.g. 1280x720@30), set by the dashboard, and the
decode pipeline (`scale=…,fps=…`) downscales the source to it. That is the
verified decode path (decode.go `scaled` filter) and needs no change for
high-res input — the filter already handles any input size.

Degradation is **feedback-driven and downward on the input side**. When
congestion, packet loss, high latency, or thermal throttling is detected, the
pipeline asks the source for a lower input configuration (lower bitrate, then a
lower resolution/fps step such as 4K → 1080p → 720p). The output target does
not change during a session.

## Rationale

- Competitive position: receiving and downscaling high-res sources is the
  differentiator — most competitors cap the input or require the user to
  juggle output settings. Keeping the input path open to 4K means the product
  beats them on quality on hardware that can do it.
- The decode chain is resolution-agnostic (`scale + pad + fps` filter), so
  supporting high-res input is nearly free once the feed is fast enough.
- The bounded output target keeps vcam geometry, compositor layouts, and the
  dashboard preview stable regardless of source resolution.
- Phone-side presets still expose the full ladder (up to 4K); the pipeline only
  negotiates down when the network or PC demands it.

## Consequences

- Recommendation logic (SPEC §7.2) picks the best input config the phone,
  network, and PC decode budget allow, up to the phone's maximum — no 720p
  clamp on input. The budget is measured per-session (incl. over 5G/VPN/IPN),
  so the same binary behaves correctly on a gigabit LAN and on a constrained
  tunnel.
- Faster machines get higher source quality automatically (better decode headroom
  = less downgrade pressure); the same binary is future-proof across PC tiers.
- `set_quality` from the dashboard chooses a source preset and/or the output
  target independently; source can be high-res, output stays fixed.
- Telemetry (RTT via control-channel ping/pong, loss, jitter, Wi-Fi RSSI,
  encode/decode throughput, thermal) drives the auto-downgrade of the
  *source*; the output target is only changed by the user.
- **Anti-oscillation (2026-08-06):** a capability-driven downgrade — encode or
  decode fps below the step's target, i.e. the source or sink has proven it
  cannot sustain that step — permanently caps the controller's ceiling at that
  step for the session. Network-driven downgrades (loss/RTT/jitter/RSSI) leave
  the ceiling alone and recover when the link does. This settles the observed
  live oscillation (4K/1080p → ~3fps → downgrade → 30fps at 720p → re-upgrade →
  downgrade every ~20–40s) into one downgrade to the sustainable step. The
  ceiling resets each session (SPEC §7.2.1).
- Faster machines get higher source quality automatically (better decode headroom
  = less downgrade pressure); the same binary is future-proof across PC tiers.

## Cross-references

- SPEC §5 (transport & protocol), §6 (resilience), §7.2 (recommendation logic),
  §10 (constraints), §12 Phase 1, §14.4
