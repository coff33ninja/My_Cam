# Phase 1 Findings — 6.7s first-frame root cause

Date: 2026-08-05. All timings live on the Ryzen 7 2700X test machine.

## Status
The live pipeline **runs** but is unusable: first frame to the vcam ring takes
**~6.7s**, sustained throughput is **~2.6fps**. This is now fully reproduced in
the harness and the cause is identified below. No fix is deployed yet; Phase 2
targets the ffmpeg1 stall.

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

### 5. ROOT CAUSE: ffmpeg1 stalls on a 30fps-paced thin stream
Reproduced in the harness (`tmp/pacedtest`), which can now pace its input like
the real sender (arg 2 = pace ms, arg 3 = shim period ms, arg 4 = stderr log):
- **Flood input** (producer at max speed, 100ms shim): first frame **160ms**.
- **30fps-paced input** (33ms/frame, 100ms shim): first frame **5.03s**,
  frame 10 at 7.53s — the live behavior, exactly.
- Paced + 500ms shim: first frame **6.5s** (worse; bigger first burst helps
  nothing, so it is NOT a burst-size problem).
- Paced + `-fflags nobuffer -flags low_delay -framerate 30` (ld mode): **no
  first frame within 90s** (much worse).

Interpretation: ffmpeg1's h264 demuxer has a fixed ~5s warm-up on a continuous,
duration-less, thin pipe stream regardless of burst shaping. Suspects for Phase 2:
timestamp/duration estimation on the endless pipe (demuxer guessed `25 fps,
60 tbr`), or demuxer segment re-lock at SPS/PPS/IDR boundaries.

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
