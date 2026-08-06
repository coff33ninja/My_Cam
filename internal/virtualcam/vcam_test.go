package virtualcam

import (
	"bytes"
	"fmt"
	"testing"
	"time"
	"unsafe"
)

// layoutParityTest pins the Go struct layout to the canonical header in
// vcam_ring.h. If the header changes, update ring.go AND these expectations.
func TestLayoutParity(t *testing.T) {
	checks := []struct {
		name string
		got  uintptr
		want uintptr
	}{
		{"header.sizeof", unsafe.Sizeof(header{}), uintptr(headerSize)},
		{"header.magic", unsafe.Offsetof(header{}.magic), 0},
		{"header.version", unsafe.Offsetof(header{}.version), 8},
		{"header.width", unsafe.Offsetof(header{}.width), 12},
		{"header.height", unsafe.Offsetof(header{}.height), 16},
		{"header.fps", unsafe.Offsetof(header{}.fps), 20},
		{"header.stride", unsafe.Offsetof(header{}.stride), 24},
		{"header.frameBytes", unsafe.Offsetof(header{}.frameBytes), 28},
		{"header.slotCount", unsafe.Offsetof(header{}.slotCount), 32},
		{"header.fourcc", unsafe.Offsetof(header{}.fourcc), 36},
		{"header.producerSeq", unsafe.Offsetof(header{}.producerSeq), 40},
		{"header.lastWriteMs", unsafe.Offsetof(header{}.lastWriteMs), 48},
		{"header.maxFrameBytes", unsafe.Offsetof(header{}.maxFrameBytes), 56},
		{"slot.sizeof", unsafe.Sizeof(slot{}), uintptr(slotStride)},
		{"slot.seq", unsafe.Offsetof(slot{}.seq), 0},
		{"slot.ready", unsafe.Offsetof(slot{}.ready), 8},
		{"slot.pad", unsafe.Offsetof(slot{}.pad), 12},
		{"frameBase", uintptr(frameBase), 304},
	}
	for _, c := range checks {
		if c.got != c.want {
			t.Errorf("%s: got %d, want %d", c.name, c.got, c.want)
		}
	}
}

// TestRoundTrip writes frames from a producer and reads the newest committed
// frame from an independent consumer mapping (the DirectShow filter path).
func TestRoundTrip(t *testing.T) {
	name := "MyCamVcam_test"
	cfg := Config{Width: 1280, Height: 720, FPS: 30}

	w, err := New(name, cfg)
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	defer w.Close()

	// A stale mapping from a previous failed run is reused and re-initialized.
	if w.FrameBytes() != 1280*720*2 {
		t.Fatalf("FrameBytes = %d, want %d", w.FrameBytes(), 1280*720*2)
	}

	r, err := Open(name)
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	defer r.Close()

	if _, err := r.Latest(); err != ErrNoFrame {
		t.Fatalf("Latest before any write: got %v, want ErrNoFrame", err)
	}

	// Write frames, verify the consumer sees the newest one each time.
	prev := []byte{}
	for n := 1; n <= 10; n++ {
		frame := make([]byte, w.FrameBytes())
		for i := range frame {
			frame[i] = byte(n)
		}
		if err := w.Write(frame); err != nil {
			t.Fatalf("Write %d: %v", n, err)
		}
		got, err := r.Latest()
		if err != nil {
			t.Fatalf("Latest %d: %v", n, err)
		}
		if got.Seq != uint64(n) {
			t.Fatalf("Latest %d: seq = %d, want %d", n, got.Seq, n)
		}
		if got.Width != 1280 || got.Height != 720 || got.Stride != 2560 || got.Format != FormatYUY2 {
			t.Fatalf("Latest %d: geometry = %dx%d stride %d fourcc %#x", n, got.Width, got.Height, got.Stride, got.Format)
		}
		if !bytes.Equal(got.Data, frame) {
			t.Fatalf("Latest %d: frame payload mismatch", n)
		}
		if bytes.Equal(got.Data, prev) {
			t.Fatalf("Latest %d: consumer returned a stale frame", n)
		}
		prev = got.Data
	}

	if age := r.HeartbeatAgeMs(); age < 0 {
		t.Fatalf("HeartbeatAgeMs = %d, want >= 0", age)
	}
}

// TestSecondWriterReusesMapping exercises the idle-feed handoff case: a second
// producer opens the same named mapping while the first is still alive. The
// existing mapping must be reused (ERROR_ALREADY_EXISTS is not a failure) and
// SyncSeq lets the second producer continue the header's sequence.
func TestSecondWriterReusesMapping(t *testing.T) {
	name := fmt.Sprintf("MyCamVcam_reuse_%d", time.Now().UnixNano())
	w1, err := New(name, Config{Width: 128, Height: 96, FPS: 30})
	if err != nil {
		t.Fatalf("New (first): %v", err)
	}
	defer w1.Close()

	frame := make([]byte, w1.FrameBytes())
	for i := range frame {
		frame[i] = 1
	}
	if err := w1.Write(frame); err != nil {
		t.Fatalf("first Write: %v", err)
	}

	// Second producer on the same mapping must succeed even though the object
	// already exists.
	w2, err := New(name, Config{Width: 128, Height: 96, FPS: 30})
	if err != nil {
		t.Fatalf("New (second): %v", err)
	}
	defer w2.Close()

	// Continue the sequence from the header instead of restarting at 1.
	w2.SyncSeq()
	for i := range frame {
		frame[i] = 2
	}
	if err := w2.Write(frame); err != nil {
		t.Fatalf("second Write: %v", err)
	}

	r, err := Open(name)
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	defer r.Close()
	got, err := r.Latest()
	if err != nil {
		t.Fatalf("Latest: %v", err)
	}
	if got.Seq != 2 {
		t.Fatalf("Latest seq = %d, want 2 (sequence continued across writers)", got.Seq)
	}
	if got.Data[0] != 2 {
		t.Fatalf("Latest payload = %d, want 2 (second writer's frame)", got.Data[0])
	}
}

// TestWrapAround exercises slot reuse past the ring depth, the classic
// producer-beats-consumer case.
func TestWrapAround(t *testing.T) {
	name := fmt.Sprintf("MyCamVcam_wrap_%d", time.Now().UnixNano())
	w, err := New(name, Config{Width: 64, Height: 48, FPS: 15})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	defer w.Close()

	r, err := Open(name)
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	defer r.Close()

	for n := 1; n <= 20; n++ {
		frame := bytes.Repeat([]byte{byte(n)}, w.FrameBytes())
		if err := w.Write(frame); err != nil {
			t.Fatalf("Write %d: %v", n, err)
		}
	}
	got, err := r.Latest()
	if err != nil {
		t.Fatalf("Latest: %v", err)
	}
	if got.Seq != 20 {
		t.Fatalf("seq = %d, want 20", got.Seq)
	}
	if !bytes.Equal(got.Data, bytes.Repeat([]byte{20}, w.FrameBytes())) {
		t.Fatalf("payload mismatch after wrap-around")
	}
}

func TestWriterFrameSizeError(t *testing.T) {
	w, err := New("MyCamVcam_test_small", Config{Width: 1280, Height: 720})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	defer w.Close()
	if err := w.Write(make([]byte, 16)); err != ErrTooSmall {
		t.Fatalf("Write(16 bytes): got %v, want ErrTooSmall", err)
	}
}

func TestOpenMissing(t *testing.T) {
	if _, err := Open("MyCamVcam_does_not_exist"); err == nil {
		t.Fatalf("Open on a missing mapping should fail")
	}
}

func TestOpenValidatesHeader(t *testing.T) {
	// A mapping created by New always has a valid header, so this checks the
	// happy path is reachable via the same code that validates it.
	name := fmt.Sprintf("MyCamVcam_ok_%d", time.Now().UnixNano())
	w, err := New(name, Config{Width: 320, Height: 240})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	defer w.Close()
	r, err := Open(name)
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	r.Close()
}

// TestReservationBound exercises ADR-005: the mapping is created at a reserved
// capacity larger than the initial geometry, the output bound can move anywhere
// inside it via SetResolution, and moving beyond capacity is rejected. A second
// producer that reuses the mapping inherits the header's capacity, never its
// own (possibly larger) config.
func TestReservationBound(t *testing.T) {
	name := fmt.Sprintf("MyCamVcam_bound_%d", time.Now().UnixNano())
	// Create the ring at 720p but reserve room for 1080p frames.
	w, err := New(name, Config{Width: 1280, Height: 720, FPS: 30, MaxWidth: 1920, MaxHeight: 1080})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	defer w.Close()

	if w.FrameBytes() != 1280*720*2 {
		t.Fatalf("initial FrameBytes = %d, want %d", w.FrameBytes(), 1280*720*2)
	}
	if got := loadMaxFrameBytes(w.hdr); got != 1920*1080*2 {
		t.Fatalf("max_frame_bytes = %d, want %d", got, 1920*1080*2)
	}

	// The bound may move up inside the reservation.
	if err := w.SetResolution(1920, 1080, 60); err != nil {
		t.Fatalf("SetResolution(1080p): %v", err)
	}
	if w.FrameBytes() != 1920*1080*2 {
		t.Fatalf("FrameBytes after bound = %d, want %d", w.FrameBytes(), 1920*1080*2)
	}
	frame := make([]byte, w.FrameBytes())
	for i := range frame {
		frame[i] = 7
	}
	if err := w.Write(frame); err != nil {
		t.Fatalf("Write: %v", err)
	}

	r, err := Open(name)
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	defer r.Close()
	got, err := r.Latest()
	if err != nil {
		t.Fatalf("Latest: %v", err)
	}
	if got.Width != 1920 || got.Height != 1080 || got.FPS != 60 || len(got.Data) != 1920*1080*2 {
		t.Fatalf("consumer geometry = %dx%d@%d len %d, want 1920x1080@60 len %d",
			got.Width, got.Height, got.FPS, len(got.Data), 1920*1080*2)
	}
	if got.Data[0] != 7 {
		t.Fatalf("payload = %d, want 7", got.Data[0])
	}

	// Beyond capacity must be rejected, never silently truncated.
	if err := w.SetResolution(3840, 2160, 30); err == nil {
		t.Fatalf("SetResolution(4K) beyond reservation should fail")
	}
}

// TestSecondWriterInheritsReservation verifies a producer that reuses an
// existing mapping honors the header's reserved capacity even when its own
// config asks for more.
func TestSecondWriterInheritsReservation(t *testing.T) {
	name := fmt.Sprintf("MyCamVcam_inherit_%d", time.Now().UnixNano())
	w1, err := New(name, Config{Width: 320, Height: 240, FPS: 30, MaxWidth: 1280, MaxHeight: 720})
	if err != nil {
		t.Fatalf("New (first): %v", err)
	}
	defer w1.Close()

	// Second writer's config requests a larger reservation than the mapping has;
	// it must inherit the mapping's smaller capacity instead of overflowing.
	w2, err := New(name, Config{Width: 1280, Height: 720, FPS: 30, MaxWidth: 1920, MaxHeight: 1080})
	if err != nil {
		t.Fatalf("New (second): %v", err)
	}
	defer w2.Close()

	if err := w2.SetResolution(1920, 1080, 30); err == nil {
		t.Fatalf("SetResolution beyond inherited capacity should fail")
	}
	if err := w2.SetResolution(1280, 720, 60); err != nil {
		t.Fatalf("SetResolution within inherited capacity: %v", err)
	}
}

// TestSetFPS verifies the frame rate can be re-negotiated mid-session without
// touching the geometry or capacity — the dynamic half of the output contract
// (ADR-005 §1.3) that the quality loop uses to follow the source ladder.
func TestSetFPS(t *testing.T) {
	name := fmt.Sprintf("MyCamVcam_fps_%d", time.Now().UnixNano())
	w, err := New(name, Config{Width: 1920, Height: 1080, FPS: 60, MaxWidth: 1920, MaxHeight: 1080})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	defer w.Close()

	if w.FPS() != 60 {
		t.Fatalf("initial FPS = %d, want 60", w.FPS())
	}

	// Downgrade: fps follows the degraded source step, geometry and capacity
	// unchanged.
	if err := w.SetFPS(30); err != nil {
		t.Fatalf("SetFPS(30): %v", err)
	}
	if w.FPS() != 30 {
		t.Fatalf("FPS after downgrade = %d, want 30", w.FPS())
	}
	if w.Width() != 1920 || w.Height() != 1080 || w.FrameBytes() != 1920*1080*2 {
		t.Fatalf("geometry changed with fps: %dx%d frameBytes %d",
			w.Width(), w.Height(), w.FrameBytes())
	}

	// Consumers see the updated fps on the next frame.
	frame := make([]byte, w.FrameBytes())
	if err := w.Write(frame); err != nil {
		t.Fatalf("Write: %v", err)
	}
	r, err := Open(name)
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	defer r.Close()
	got, err := r.Latest()
	if err != nil {
		t.Fatalf("Latest: %v", err)
	}
	if got.FPS != 30 {
		t.Fatalf("consumer FPS = %d, want 30", got.FPS)
	}

	// Invalid fps is rejected.
	if err := w.SetFPS(0); err == nil {
		t.Fatalf("SetFPS(0) should fail")
	}
}
