#pragma once

// vcam_ring.h -- canonical shared-memory contract for the My_Cam virtual
// camera transport.
//
// The Go producer (internal/virtualcam) and the native DirectShow capture
// filter (vcam-filter/) communicate through one named file mapping,
// "Global\MyCamVcam" by default. The Go side mirrors this layout in ring.go; a
// Go test asserts that the mirror matches the constants below. Change this
// header first.
//
// Concurrency contract
// --------------------
// Only the producer writes. The producer commits a frame in this order:
//   1. write the pixel bytes into frame area slot i
//   2. store slot[i].seq  (full barrier: _InterlockedExchange64)
//   3. store slot[i].ready = 1  (full barrier: InterlockedExchange)
//   4. store header.producer_seq = i  (full barrier)
//   5. store header.last_write_ms = GetTickCount64()  (full barrier)
// The consumer snapshots producer_seq S, then accepts frame slot S%slot_count
// only when ready == 1 AND seq == S. Slot i is never rewritten until S has
// advanced by slot_count, so a consumer that copies within slot_count-1 frame
// periods never observes a partially written frame. Any value of producer_seq
// is therefore always a fully committed frame.
//
// The two YUY2 bytes of a black pixel are 0x00 0x80 0x00 0x80; consumers use
// that to synthesize black frames when the producer stalls (watchdog).
//
// Consumer access rights: a consumer that mirrors the commit protocol with
// InterlockedCompareExchange-style atomic loads MUST open and map the ring
// with read+write access. LOCK CMPXCHG faults on a read-only page even though
// the consumer only reads (see docs/ADR-004).

#include <stdint.h>
#include <stddef.h>

#define MYCAM_VCM_MAGIC         UINT64_C(0x4D5943414D563031) // "MYCAMV01"
#define MYCAM_VCM_VERSION       1
#define MYCAM_VCM_SLOTS         3
#define MYCAM_VCM_FOURCC_YUY2   UINT32_C(0x32595559)         // 'YUY2'
#define MYCAM_VCM_HEADER_SIZE   256
#define MYCAM_VCM_SLOT_STRIDE   16

typedef struct MyCamVcmSlot {
    uint64_t seq;   // producer write index held by this slot
    uint32_t ready; // 1 once the pixel bytes are fully committed
    uint32_t pad;
} MyCamVcmSlot;

typedef struct MyCamVcmHeader {
    uint64_t magic;        // MYCAM_VCM_MAGIC
    uint32_t version;      // MYCAM_VCM_VERSION
    uint32_t width;
    uint32_t height;
    uint32_t fps;          // nominal producer rate
    uint32_t stride;       // bytes per row (== width*2 for YUY2)
    uint32_t frame_bytes;  // stride * height
    uint32_t slot_count;   // MYCAM_VCM_SLOTS
    uint32_t fourcc;       // MYCAM_VCM_FOURCC_YUY2
    uint64_t producer_seq; // last committed write index
    uint64_t last_write_ms;// producer system epoch ms (UnixMilli) at last commit (watchdog)
    uint32_t max_frame_bytes; // reserved mapping capacity for one frame slot
                             // (ADR-005); always >= frame_bytes so a producer can
                             // SetResolution up to this size without re-creating
                             // the mapping. 0 means "no reservation" (legacy).
    uint8_t  reserved[MYCAM_VCM_HEADER_SIZE - 64];
} MyCamVcmHeader;

#define MYCAM_VCM_SLOTS_OFFSET   MYCAM_VCM_HEADER_SIZE // 256
// Frame area base: after header + slot table, 16-byte aligned.
#define MYCAM_VCM_FRAME_ALIGN    16
#define MYCAM_VCM_FRAME_BASE     \
    ((MYCAM_VCM_SLOTS_OFFSET + MYCAM_VCM_SLOTS * MYCAM_VCM_SLOT_STRIDE \
      + (MYCAM_VCM_FRAME_ALIGN - 1)) & ~(uint64_t)(MYCAM_VCM_FRAME_ALIGN - 1))

#define MYCAM_VCM_SLOT(p, i) \
    ((MyCamVcmSlot*)((uint8_t*)(p) + MYCAM_VCM_SLOTS_OFFSET + (i) * MYCAM_VCM_SLOT_STRIDE))
#define MYCAM_VCM_FRAME(p, i) \
    ((uint8_t*)(p) + MYCAM_VCM_FRAME_BASE + (i) * ((MyCamVcmHeader*)(p))->frame_bytes)

#define MYCAM_VCM_TOTAL_SIZE(frame_bytes) \
    (MYCAM_VCM_FRAME_BASE + (uint64_t)MYCAM_VCM_SLOTS * (uint64_t)(frame_bytes))

_Static_assert(sizeof(MyCamVcmHeader) == MYCAM_VCM_HEADER_SIZE,
               "MyCamVcmHeader must be 256 bytes");
_Static_assert(sizeof(MyCamVcmSlot) == MYCAM_VCM_SLOT_STRIDE,
               "MyCamVcmSlot must be 16 bytes");
_Static_assert(offsetof(MyCamVcmHeader, magic) == 0, "magic offset");
_Static_assert(offsetof(MyCamVcmHeader, version) == 8, "version offset");
_Static_assert(offsetof(MyCamVcmHeader, width) == 12, "width offset");
_Static_assert(offsetof(MyCamVcmHeader, height) == 16, "height offset");
_Static_assert(offsetof(MyCamVcmHeader, fps) == 20, "fps offset");
_Static_assert(offsetof(MyCamVcmHeader, stride) == 24, "stride offset");
_Static_assert(offsetof(MyCamVcmHeader, frame_bytes) == 28, "frame_bytes offset");
_Static_assert(offsetof(MyCamVcmHeader, slot_count) == 32, "slot_count offset");
_Static_assert(offsetof(MyCamVcmHeader, fourcc) == 36, "fourcc offset");
_Static_assert(offsetof(MyCamVcmHeader, producer_seq) == 40, "producer_seq offset");
_Static_assert(offsetof(MyCamVcmHeader, last_write_ms) == 48, "last_write_ms offset");
_Static_assert(offsetof(MyCamVcmHeader, max_frame_bytes) == 56, "max_frame_bytes offset");
_Static_assert(offsetof(MyCamVcmSlot, seq) == 0, "slot seq offset");
_Static_assert(offsetof(MyCamVcmSlot, ready) == 8, "slot ready offset");
_Static_assert(MYCAM_VCM_FRAME_BASE == 304, "frame base offset");
