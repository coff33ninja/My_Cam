# Phase 1 Findings — 6.7s first-frame root cause

Date: 2026-08-05. All timings live on the Ryzen 7 2700X test machine.

## Status — RESOLVED
The 6.7s first-frame / 2.6fps stall was traced to a sender-side pacing bug
(per-slice `WriteSample` + sleep instead of per-frame), not the receiver.
Fixed by flushing once per frame (`first_mb_in_slice == 0` detection) in
`cmd/mycam-sender/main.go`. Verified live: first frame to the vcam ring
**~616ms**, sustained **~29fps**. Remaining work: first-frame latency headroom
(harness control achieves 156ms when all data is buffered; live is bounded by
the h264 demuxer's ~350KB accumulation threshold and the 0–100ms feed-shim
tick) and a real-phone/Wi-Fi validation. See the repro notes below for the
historical findings that led here.

## Pipeline (all stages, flow-controlled back to the source)
```
sender x264 (30fps paced) -> RTP/UDP -> session reader
  -> dec.WriteNAL -> feed chan -> feedLoop (100ms flush, 256KB cap)
  -> ffmpeg1 (h264 -> rawvideo yuyv422) stdout
  -> yuy2Sink (ring publish + forward) -> ffmpeg2 (rawvideo -> mjpeg) stdout
  -> readMjpeg -> FrameStore (dashboard)
```
Every link is a blocking pipe/channel, so the **slowest consumer throttles the
entire chain**. The slowest consumer is ffmpeg1.

## Decisive findings

### 1. The whole stack is idle — nothing is CPU-bound
- Machine 74% idle. Live stack measured CPU: ffmpeg1 0.05%, ffmpeg2 0.03%,
  sender-x264 0.03%, mycam 0.01%, sender 0.01%.
- All processes appear idle because every upstream pipe is blocked waiting on
  ffmpeg1's slow consume rate.

### 2. Content is fine
- `data/firstnals.bin` (exact live bytes, SPS+PPS+IDR) decodes standalone in
  **152ms, exit 0**, producing the full 1,843,200-byte 1280x720 YUY2 frame.
- PPS (`68 EF 0F CB`) is present right after SPS on the wire; earlier
  "PPS never crosses" conclusion was wrong.

### 3. Feed/shim stage is fast
- Live: first feed flush at **102ms** (8367 bytes); flush cadence is a rock-solid
  100ms +/- 10ms with **zero gaps >109ms** across 10,733 flushes (proves
  ffmpeg1 never back-pressures its stdin).

### 4. The stall is INSIDE ffmpeg1
- Live sink first byte at 6.702s; first ring frame at 6.704s (2ms apart) —
  the delay is purely ffmpeg1 producing its first output byte.
- ffmpeg1's debug log (`data/dec1.err.log`, 21k lines) grows at ~19.5 lines/s;
  the first `Writing frame` (line 158) therefore landed at ~8s wall — ffmpeg1
  genuinely decoded nothing for ~7s.
- `Reinit context`/filter-graph re-init is NOT happening repeatedly (the
  rotating decoder contexts are just the 16 frame threads).

### 5. TRUE ROOT CAUSE: sender paced per-slice, not per-frame
The sender's `WriteSample` + `time.Sleep(frameDur)` ran once per **slice NAL**
(~11 slices/frame), so each frame took ~11×33ms ≈ 363ms → **~2.7fps** — the
same as the harness's "30fps-paced" repro (5.03s first frame) because the
harness fed thin data at that effective rate. Fixed in
`cmd/mycam-sender/main.go` (flush + sleep only on `first_mb_in_slice == 0`).

Remaining receiver-side effect (not the stall): ffmpeg1's h264 demuxer buffers
~350KB before first output on a chunked pipe, so first-frame latency scales with
feed rate (616ms at ~1MB/s, ~1.1s at ~280KB/s). The 156ms harness control only
holds when all data is available at once. Candidate mitigations (uncommitted):
reduce the 0–100ms feed-shim tick, or a sender-side startup burst.

### 5b. Historical note
Earlier harness runs labeled "30fps-paced input → 5.03s" actually reproduced
the *buggy sender's* effective rate, not a 30fps stream. With per-frame pacing
the same harness shim control returns ~154–160ms.

## Ruled out
- CPU contention (machine idle; harness fast on flood while live stack runs).
- Console/no-console and stderr-to-file (hidden harness run still fast).
- PPS missing, NAL batching, first-burst size, shim period tuning.

## Repro commands (harness, arg order: mode, paceMs, shimMs, stderrLog)
```
go run . shim            # flood, 100ms shim            -> 160ms first frame
go run . shim 33         # 30fps-paced, 100ms shim      -> 5.03s first frame (LIVE)
go run . shim 33 500     # 30fps-paced, 500ms shim      -> 6.5s first frame
```

## Live stack currently running
- `mycam.exe` PID 2828 (`-host 192.168.0.100 -port 48620 -db data\mycam.db`)
- `mycam-sender.exe` PID 29876 (`-url http://127.0.0.1:48620 -w 1280 -h 720 -fps 30`)
- ffmpeg: 1964 (sender x264), 9312 (ffmpeg1 debug decoder), 25628 (ffmpeg2 mjpeg)
- Logs: `data\server.err.log` (mycam), `data\dec1.err.log` (ffmpeg1),
  `data\sender.err.log` (sender; proves 29.6fps production).

## Instrumentation currently in source (to remove before commit)
- `internal/receiver/decode.go`: `-loglevel debug` on ffmpeg1, stderr redirected
  to `data/dec1.err.log`, per-flush logging, first-flush timing log.
- `internal/receiver/session.go`: per-packet/NAL logging (first 20/12), first-6-NAL
  dump to `data/firstnals.bin`.
- `tmp/pacedtest/main.go`: harness with flood/paced/shim modes + byte dump.
