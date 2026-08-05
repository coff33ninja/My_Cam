# ADR-004 — Ring Consumers Open the Mapping Read-Write for Atomic Loads

- Status: Accepted
- Date: 2026-08-05

## Context

The `MyCamVcam` shared ring (`internal/virtualcam/vcam_ring.h`) is produced by
the Go side with full-barrier Interlocked stores. Consumers mirror the commit
protocol with full-barrier atomic loads. In the DirectShow filter
(`vcam-filter/mycamfilter.cpp`) that load is implemented as
`InterlockedCompareExchange64(p, 0, 0)` (`aLoad64`/`aLoad32`) so a read can
never tear and observes the producer's ordering guarantees.

When the filter first opened the ring with `FILE_MAP_READ`, the very first
ring read in `FillBuffer` crashed with 0xC0000005 (access violation) even
though every address was in-bounds and the producer was committing frames.

## Decision

Consumers open and map the shared ring with **read+write** access
(`OpenFileMappingW` / `MapViewOfFile` with `FILE_MAP_READ | FILE_MAP_WRITE`),
even though they only read.

## Consequences

- `LOCK CMPXCHG` (the instruction compiled from the `InterlockedCompareExchange`
  load) faults on a read-only page: the `LOCK` prefix requires write permission
  on the cache line. Granting write access on the view is required for the
  atomic-load pattern to work; the consumer still never stores.
- The requirement applies to every ring consumer, including the planned Media
  Foundation MFT backend — it must map read-write too or it will crash on its
  first read.
- A plain `volatile` load would avoid the fault (aligned x64 loads are atomic,
  and MSVC `volatile` gives acquire semantics), but it has no explicit barrier
  and diverges from the Go `Reader`'s `sync/atomic` contract. We keep the
  interlocked loads and take write access instead.
- The trap is subtle (same-process refcounts never hit it), so it is now
  documented here and in `vcam_ring.h`'s concurrency contract.

## Multiple producers on one ring

The ring also supports several concurrent producers (the Go standby idle feed
plus live session writers). Two contract rules make this safe:

1. **`CreateFileMapping` must treat `ERROR_ALREADY_EXISTS` as success.** The
   first producer creates the named mapping; every later producer (a session
   writer joining while the idle feed holds the ring, or a second session)
   receives `ERROR_ALREADY_EXISTS` and must open-and-reuse that mapping instead
   of failing. Returning an error here leaves the session with no writer and
   silently disables the virtual camera for that peer.
2. **`Writer.SyncSeq()` before a producer's first write.** Each writer keeps a
   private sequence used to pick its ring slot; readers index by the header
   sequence and validate slot seq. A producer joining mid-stream must re-align
   its private seq to the header (`seq = header + 1`) on its first committed
   write so handover frames are never stale or skipped.

Regression coverage: `TestSecondWriterReusesMapping`
(`internal/virtualcam/vcam_test.go`) — a second `New` on the same mapping
succeeds and `SyncSeq` continues the header sequence.

## Cross-references

- `internal/virtualcam/vcam_ring.h` concurrency contract (updated 2026-08-05)
- `vcam-filter/mycamfilter.cpp` — `RingReader::open` / `aLoad64` / `aLoad32`
- `internal/receiver/vcamout.go` / `idlefeed.go` — session + idle producers:
  `livePublishers` handoff count, first-frame `SyncSeq`
- `internal/virtualcam/vcam_test.go` — `TestSecondWriterReusesMapping`
- Verification: `scripts/verify-vcam.ps1` + `vcam-filter/tests/smoketest.cpp`
