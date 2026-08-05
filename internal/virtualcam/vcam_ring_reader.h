#pragma once

// vcam_ring_reader.h -- C++ consumer side of the vcam_ring.h ring contract,
// shared by both native backends: the DirectShow capture filter
// (vcam-filter/mycamfilter.cpp) and the Media Foundation virtual camera
// source (vcam-mf/mycamsource.cpp).
//
// Mirrors the Go Reader in internal/virtualcam/ring.go. Reads use full-barrier
// atomic loads so the producer's commit ordering guarantees hold on every
// Windows target. The mapping MUST be opened read-write: the LOCK CMPXCHG
// instruction compiled from the InterlockedCompareExchange loads faults on a
// read-only page even though the consumer only reads (see docs/ADR-004).

#include <windows.h>
#include <stdint.h>
#include <stddef.h>

#define _Static_assert static_assert
#include "vcam_ring.h"
#undef _Static_assert

// Ring name, matching internal/virtualcam DefaultName. The Global namespace is
// required so the mapping is visible across sessions: FrameServer activates
// the MF source in session 0 (NT AUTHORITY\LocalService) while the producer
// runs in the user's session; "Local\" objects are per-session and invisible
// to it. The producer grants Everyone read/write access (see
// internal/virtualcam/vcam.go).
static const wchar_t *const kRingName = L"Global\\MyCamVcam";

// Unix epoch time in milliseconds, the unit the producer writes into
// header.last_write_ms (internal/virtualcam/vcam.go).
static inline ULONGLONG mycamEpochMs() {
    FILETIME ft;
    GetSystemTimeAsFileTime(&ft);
    ULARGE_INTEGER ul;
    ul.LowPart = ft.dwLowDateTime;
    ul.HighPart = ft.dwHighDateTime;
    return (ul.QuadPart - 116444736000000000ULL) / 10000ULL;
}

class RingReader {
public:
    RingReader() {}
    ~RingReader() { close(); }

    bool open(const wchar_t *name = kRingName) {
        close();
        m_hMap = OpenFileMappingW(FILE_MAP_READ | FILE_MAP_WRITE, FALSE, name);
        if (m_hMap == NULL) return false;
        m_view = static_cast<uint8_t *>(MapViewOfFile(m_hMap, FILE_MAP_READ | FILE_MAP_WRITE, 0, 0, 0));
        if (m_view == NULL) {
            CloseHandle(m_hMap);
            m_hMap = NULL;
            return false;
        }
        const MyCamVcmHeader *h = header();
        if (h->magic != MYCAM_VCM_MAGIC || h->version != MYCAM_VCM_VERSION ||
            h->slot_count != MYCAM_VCM_SLOTS || h->frame_bytes == 0) {
            close();
            return false;
        }
        return true;
    }

    void close() {
        if (m_view != NULL) { UnmapViewOfFile(m_view); m_view = NULL; }
        if (m_hMap != NULL) { CloseHandle(m_hMap); m_hMap = NULL; }
    }

    bool valid() const { return m_view != NULL; }

    uint32_t width() const     { return valid() ? header()->width : 0; }
    uint32_t height() const    { return valid() ? header()->height : 0; }
    uint32_t fps() const       { return (valid() && header()->fps) ? header()->fps : 30; }
    uint32_t frameBytes() const{ return valid() ? header()->frame_bytes : 0; }

    uint64_t producerSeq() const {
        return valid() ? aLoad64(&header()->producer_seq) : 0;
    }

    uint64_t lastWriteMs() const {
        if (!valid()) return 0;
        return aLoad64(&header()->last_write_ms);
    }

    // Returns a pointer to the newest fully committed frame, or NULL if no
    // frame has been committed yet or the slot is mid-commit.
    const uint8_t *latest() {
        if (!valid()) return NULL;
        const MyCamVcmHeader *h = header();
        uint64_t s = aLoad64(&h->producer_seq);
        if (s == 0) return NULL;
        uint32_t i = static_cast<uint32_t>(s % h->slot_count);
        const MyCamVcmSlot *sl = MYCAM_VCM_SLOT(m_view, i);
        if (aLoad32(&sl->ready) != 1) return NULL;
        if (aLoad64(&sl->seq) != s) return NULL;
        return MYCAM_VCM_FRAME(m_view, i);
    }

private:
    // aLoad64/aLoad32: full-barrier atomic loads (InterlockedCompareExchange
    // with 0,0). The mapping MUST be opened read-write: the LOCK CMPXCHG
    // instruction faults on a read-only page even though we only read.
    static inline uint64_t aLoad64(const volatile uint64_t *p) {
        return static_cast<uint64_t>(InterlockedCompareExchange64(
            reinterpret_cast<volatile LONG64 *>(const_cast<uint64_t *>(p)), 0, 0));
    }
    static inline uint32_t aLoad32(const volatile uint32_t *p) {
        return static_cast<uint32_t>(InterlockedCompareExchange(
            reinterpret_cast<volatile LONG *>(const_cast<uint32_t *>(p)), 0, 0));
    }
    const MyCamVcmHeader *header() const { return reinterpret_cast<const MyCamVcmHeader *>(m_view); }

    HANDLE m_hMap = NULL;
    uint8_t *m_view = NULL;
};
