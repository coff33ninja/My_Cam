# ADR-002 — Virtual Camera v1: Native Media Foundation / DirectShow (no OBS)

- Status: Accepted
- Date: 2026-08-05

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

## Cross-references

- SPEC §8, §12 Phase 2, §14.2
