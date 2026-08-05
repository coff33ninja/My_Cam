# ADR-001 — PC Companion Stack: Go + Pion WebRTC

- Status: Accepted
- Date: 2026-08-05

## Context

The PC companion must: receive N concurrent WebRTC streams, run a local signaling server, host a pairing/dashboard web UI, drive the virtual camera, and keep the whole thing a small focused binary.

## Decision

Go, with Pion WebRTC (`github.com/pion/webrtc/v4`) for the media plane, and the dashboard served as static files from the same process.

## Rationale

- Matches the existing Go ecosystem in `E:\SCRIPTS\Servers` (go-mcp-computer-use, DockMaster, SSH_Manager_TUI).
- Single static binary, no runtime dependency.
- Pion is the mature pure-Go WebRTC implementation; no CGO/FFmpeg coupling needed for the receive path.
- Concurrency model fits multi-peer receivers.

## Consequences

- Virtual camera interop (DirectShow/MFT) requires Windows API calls from Go. Expected via syscall/CGO helpers in a thin interop layer, isolated so the core stays testable on any OS.
- The media pipeline (decode → composite → virtual device) may use ffmpeg as a child process initially; GPU/Native pipelines come later (see ADR-002).

## Cross-references

- SPEC §4, §5, §14.1
