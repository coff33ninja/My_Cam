package virtualcam

// ring.go mirrors the layout defined in vcam_ring.h. The two must stay in
// sync; layoutParityTest asserts the byte offsets used here against the
// canonical header. Change vcam_ring.h first, then update this file.

import (
	"sync/atomic"
	"unsafe"
)

const (
	magic      uint64 = 0x4D5943414D563031 // "MYCAMV01"
	layoutVer  uint32 = 1
	slotCount  uint32 = 3
	headerSize int    = 256
	slotStride int    = 16
	frameAlign int    = 16
	frameBase  int    = 304 // header + 3 slots, 16-aligned
)

// FourCC is a raw FOURCC pixel format code ('YUY2' etc.).
type FourCC uint32

// Pixel formats.
const (
	FormatYUY2 FourCC = 0x32595559 // 'YUY2'
)

// header is the in-memory view of MyCamVcmHeader. Field order is fixed and
// matches vcam_ring.h; do not reorder.
type header struct {
	magic         uint64
	version       uint32
	width         uint32
	height        uint32
	fps           uint32
	stride        uint32
	frameBytes    uint32
	slotCount     uint32
	fourcc        uint32
	producerSeq   uint64
	lastWriteMs   uint64
	maxFrameBytes uint32 // reserved mapping capacity for one frame slot (ADR-005)
	reserved      [headerSize - 60]byte
}

// slot is the in-memory view of MyCamVcmSlot.
type slot struct {
	seq   uint64
	ready uint32
	pad   uint32
}

func (h *header) valid() bool {
	return h != nil && h.magic == magic && h.version == layoutVer &&
		h.slotCount == slotCount && h.frameBytes > 0
}

// slotAt returns the slot for index i as an atomic-friendly pointer.
func slotAt(base unsafe.Pointer, i int) *slot {
	return (*slot)(unsafe.Add(base, uintptr(headerSize+i*slotStride)))
}

// frameAt returns a pointer to the start of frame slot i's pixel bytes.
func frameAt(base unsafe.Pointer, i int) unsafe.Pointer {
	h := (*header)(base)
	return unsafe.Add(base, uintptr(frameBase)+uintptr(i)*uintptr(h.frameBytes))
}

// atomic wrappers over the shared header/slot fields. All four-byte/eight-byte
// accesses go through sync/atomic so the commit protocol's ordering guarantees
// in vcam_ring.h hold on every Windows target.

func loadSeq(h *header) uint64         { return atomic.LoadUint64(&h.producerSeq) }
func storeSeq(h *header, v uint64)     { atomic.StoreUint64(&h.producerSeq, v) }
func loadWriteMs(h *header) uint64     { return atomic.LoadUint64(&h.lastWriteMs) }
func storeWriteMs(h *header, v uint64) { atomic.StoreUint64(&h.lastWriteMs, v) }
func storeSlotSeq(s *slot, v uint64)   { atomic.StoreUint64(&s.seq, v) }
func storeSlotReady(s *slot)           { atomic.StoreUint32(&s.ready, 1) }
func clearSlotReady(s *slot)           { atomic.StoreUint32(&s.ready, 0) }
func slotReady(s *slot) bool           { return atomic.LoadUint32(&s.ready) == 1 }
func slotSeq(s *slot) uint64           { return atomic.LoadUint64(&s.seq) }
func loadMaxFrameBytes(h *header) uint32 {
	return atomic.LoadUint32(&h.maxFrameBytes)
}
func storeMaxFrameBytes(h *header, v uint32) {
	atomic.StoreUint32(&h.maxFrameBytes, v)
}
