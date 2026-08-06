// Package virtualcam is the Go producer/consumer side of the virtual camera
// shared memory ring buffer. The Go server maps "Global\MyCamVcam", writes
// decoded YUY2 frames, and the native backends (DirectShow filter, Media
// Foundation source) read the newest committed frame for delivery to capture
// consumers.
//
// Windows-only. Building this package on non-Windows platforms is unsupported.
package virtualcam

import (
	"errors"
	"fmt"
	"syscall"
	"time"
	"unsafe"

	"golang.org/x/sys/windows"
)

// DefaultName is the named file-mapping object the producer creates and the
// native backends open. It lives in the Global namespace so the Media
// Foundation source is reachable from FrameServer, which activates it in
// session 0 (NT AUTHORITY\LocalService) while mycam runs in the user's
// session; "Local\" objects are per-session and invisible across sessions.
// Creating Global-namespace objects requires SeCreateGlobalPrivilege, so mycam
// must run elevated.
const DefaultName = `Global\MyCamVcam`

var procConvertSddlToSd = windows.NewLazySystemDLL("advapi32.dll").NewProc("ConvertStringSecurityDescriptorToSecurityDescriptorW")

// makeSecurityAttributes returns a SECURITY_ATTRIBUTES whose DACL grants
// Everyone read/write access to the mapping. FrameServer must open the
// Global-namespace mapping read-write to serve the MF virtual camera (ADR-004:
// the consumer's LOCK CMPXCHG atomic-load protocol faults on a read-only page),
// and the default DACL of a user-created Global object would deny LocalService
// write access. The mapping carries only unencrypted video frames, so a
// permissive DACL is acceptable here.
func makeSecurityAttributes() (*windows.SecurityAttributes, error) {
	sddl, err := windows.UTF16PtrFromString("D:(A;;GA;;;WD)")
	if err != nil {
		return nil, err
	}
	var sd *windows.SECURITY_DESCRIPTOR
	r1, _, e1 := procConvertSddlToSd.Call(
		uintptr(unsafe.Pointer(sddl)),
		uintptr(1), // SDDL_REVISION_1
		uintptr(unsafe.Pointer(&sd)),
		0)
	if r1 == 0 {
		if e1 != syscall.Errno(0) {
			return nil, e1
		}
		return nil, syscall.EINVAL
	}
	return &windows.SecurityAttributes{
		Length:             uint32(unsafe.Sizeof(windows.SecurityAttributes{})),
		SecurityDescriptor: sd,
	}, nil
}

// fileMapAllAccess is FILE_MAP_ALL_ACCESS (0x0006), which x/sys does not name.
const fileMapAllAccess = windows.FILE_MAP_WRITE | windows.FILE_MAP_READ

// Errors returned by the package.
var (
	ErrNoFrame   = errors.New("vcam: no committed frame available")
	ErrTooSmall  = errors.New("vcam: frame buffer smaller than slot frame_bytes")
	ErrBadHeader = errors.New("vcam: shared mapping has an invalid or missing header")
)

// Config describes the ring buffer geometry at creation time.
type Config struct {
	Width  int
	Height int
	FPS    int
	Format FourCC // defaults to FormatYUY2
	// MaxWidth/MaxHeight reserve the mapping for a larger geometry than the
	// initial one, so SetResolution can grow the frame without re-creating the
	// mapping (ADR-005: output bound chosen once, ring created at the bound,
	// never grown into). The header advertises max_frame_bytes accordingly.
	// Defaults to Width/Height (no reservation) when <= 0.
	MaxWidth  int
	MaxHeight int
}

func (c *Config) normalized() (w, h, fps int, f FourCC) {
	if c.Width <= 0 {
		c.Width = 1280
	}
	if c.Height <= 0 {
		c.Height = 720
	}
	if c.MaxWidth <= 0 {
		c.MaxWidth = c.Width
	}
	if c.MaxHeight <= 0 {
		c.MaxHeight = c.Height
	}
	if c.MaxWidth < c.Width {
		c.MaxWidth = c.Width
	}
	if c.MaxHeight < c.Height {
		c.MaxHeight = c.Height
	}
	if c.FPS <= 0 {
		c.FPS = 30
	}
	if c.Format == 0 {
		c.Format = FormatYUY2
	}
	return c.Width, c.Height, c.FPS, c.Format
}

// mapToPtr reinterprets a uintptr returned by MapViewOfFile as unsafe.Pointer
// in a way go vet's unsafeptr check accepts.
func mapToPtr(view uintptr) unsafe.Pointer {
	return *(*unsafe.Pointer)(unsafe.Pointer(&view))
}

// Writer produces frames into the ring buffer. It is the only component
// allowed to write shared memory.
type Writer struct {
	name          string
	handle        windows.Handle
	view          unsafe.Pointer
	hdr           *header
	width         uint32
	height        uint32
	fps           uint32
	fourcc        FourCC
	capFrameBytes uint32 // reserved capacity of one frame slot (== max_frame_bytes)
	seq           uint64
}

// New creates (or reuses) the named file mapping and initializes the ring
// header if it does not already carry a valid header.
func New(name string, cfg Config) (*Writer, error) {
	if name == "" {
		name = DefaultName
	}
	nw, nh, nfps, nfmt := cfg.normalized()
	if nfmt != FormatYUY2 {
		return nil, fmt.Errorf("vcam: unsupported format fourcc %#x", uint32(nfmt))
	}
	capW, capH := cfg.MaxWidth, cfg.MaxHeight
	capFrameBytes := capW * 2 * capH
	// The mapping is sized for the reservation (cap), not the initial geometry,
	// so the output bound can later move anywhere inside it (ADR-005).
	total := uint64(frameBase) + uint64(slotCount)*uint64(capFrameBytes)

	wn, err := windows.UTF16PtrFromString(name)
	if err != nil {
		return nil, err
	}
	sa, err := makeSecurityAttributes()
	if err != nil {
		return nil, fmt.Errorf("vcam: security descriptor: %w", err)
	}
	handle, err := windows.CreateFileMapping(
		windows.InvalidHandle,
		sa,
		windows.PAGE_READWRITE,
		uint32(total>>32), uint32(total),
		wn,
	)
	// The descriptor is copied into the kernel object; the local copy is no
	// longer needed.
	_ , _ = syscall.LocalFree(syscall.Handle(uintptr(unsafe.Pointer(sa.SecurityDescriptor))))
	if err != nil {
		// ERROR_ALREADY_EXISTS is not a failure: the named mapping already
		// exists (e.g. a peer producer created it) and the returned handle
		// references it. Reuse it so multiple producers share one ring.
		if !errors.Is(err, windows.ERROR_ALREADY_EXISTS) {
			return nil, fmt.Errorf("vcam: CreateFileMapping(%s): %w", name, err)
		}
	}
	view, err := windows.MapViewOfFile(handle, fileMapAllAccess, 0, 0, 0)
	if err != nil {
		windows.CloseHandle(handle)
		return nil, fmt.Errorf("vcam: MapViewOfFile(%s): %w", name, err)
	}

	w := &Writer{
		name:          name,
		handle:        handle,
		view:          mapToPtr(view),
		width:         uint32(nw),
		height:        uint32(nh),
		fps:           uint32(nfps),
		fourcc:        nfmt,
		capFrameBytes: uint32(capFrameBytes),
		seq:           1,
	}
	w.hdr = (*header)(w.view)
	// The real capacity is the mapping's reserved max_frame_bytes, which the
	// creating producer wrote. If a peer reused a mapping created with a
	// different (possibly smaller) reservation, this writer must honor the
	// mapping's capacity, not its own config, or SetResolution could overflow.
	if w.hdr.valid() {
		if mf := loadMaxFrameBytes(w.hdr); mf > 0 {
			w.capFrameBytes = mf
		} else {
			// Legacy mapping with no reservation: the real mapping size is
			// unknown, so refuse to grow beyond the current frame.
			w.capFrameBytes = w.hdr.frameBytes
		}
	}

	if !w.hdr.valid() {
		// Fresh mapping (or a stale file from a crashed run): write the header.
		h := w.hdr
		h.magic = magic
		h.version = layoutVer
		h.width = uint32(nw)
		h.height = uint32(nh)
		h.fps = uint32(nfps)
		h.stride = uint32(nw * 2)
		h.frameBytes = uint32(nw * 2 * nh)
		h.slotCount = slotCount
		h.fourcc = uint32(nfmt)
		storeMaxFrameBytes(h, w.capFrameBytes)
		storeSeq(h, 0)
		storeWriteMs(h, 0)
		for i := 0; i < int(slotCount); i++ {
			s := slotAt(w.view, i)
			storeSlotSeq(s, 0)
			clearSlotReady(s)
		}
	}
	return w, nil
}

// FrameBytes returns the fixed byte size of one frame slot.
func (w *Writer) FrameBytes() int {
	return int(w.hdr.frameBytes)
}

// Name returns the named file-mapping object backing this ring.
func (w *Writer) Name() string { return w.name }

// Width / Height / FPS return the current geometry.
func (w *Writer) Width() int  { return int(w.hdr.width) }
func (w *Writer) Height() int { return int(w.hdr.height) }
func (w *Writer) FPS() int    { return int(w.hdr.fps) }

// Write copies one frame into the ring and commits it. The producer advances
// seq once per call; a nil or zero-length frame is ignored. Seq starts at 1 so
// that producer_seq == 0 unambiguously means "no frames committed yet".
func (w *Writer) Write(frame []byte) error {
	h := w.hdr
	if len(frame) < int(h.frameBytes) {
		return ErrTooSmall
	}
	i := int(w.seq % uint64(slotCount))
	dst := frameAt(w.view, i)
	copy(unsafe.Slice((*byte)(dst), int(h.frameBytes)), frame[:h.frameBytes])

	storeSlotSeq(slotAt(w.view, i), w.seq)
	storeSlotReady(slotAt(w.view, i))
	storeSeq(h, w.seq)
	storeWriteMs(h, uint64(time.Now().UnixMilli()))
	w.seq++
	return nil
}

// SyncSeq re-aligns this writer's private seq counter with the shared header,
// then advances by one. Required for a secondary producer (e.g. the idle test
// card) that only writes while the primary feed is paused: the reader indexes a
// slot by the header seq and validates slot seq against it, so a resumed
// producer must continue the header's sequence rather than restart at 1.
func (w *Writer) SyncSeq() {
	w.seq = loadSeq(w.hdr) + 1
}

// SetResolution updates the advertised geometry to any size inside the
// mapping's reserved capacity (ADR-005). Callers must restart the feed around
// it; consumers pick the new size up at the next committed frame. Returns an
// error if the requested frame is larger than the mapping reserved for one
// slot — the ring cannot be re-created mid-session, so the bound must have
// been chosen within capacity at creation.
func (w *Writer) SetResolution(width, height, fps int) error {
	if width <= 0 || height <= 0 {
		return fmt.Errorf("vcam: invalid resolution %dx%d", width, height)
	}
	if fps <= 0 {
		fps = 30
	}
	if uint64(width)*2*uint64(height) > uint64(w.capFrameBytes) {
		return fmt.Errorf("vcam: %dx%d exceeds reserved mapping capacity (%d bytes/frame)",
			width, height, w.capFrameBytes)
	}
	h := w.hdr
	h.width = uint32(width)
	h.height = uint32(height)
	h.fps = uint32(fps)
	h.stride = uint32(width * 2)
	h.frameBytes = uint32(width * 2 * height)
	return nil
}

// SetFPS updates only the advertised frame rate, leaving the geometry
// unchanged. The output resolution bound is fixed per session (ADR-005), but
// the frame rate is fully dynamic: consumers re-read the header's fps every
// frame, so the header can follow the source ladder as it degrades or recovers
// (ADR-005 §1.3). Safe to call mid-session, unlike SetResolution.
func (w *Writer) SetFPS(fps int) error {
	if fps <= 0 {
		return fmt.Errorf("vcam: invalid fps %d", fps)
	}
	w.hdr.fps = uint32(fps)
	return nil
}

// Close unmaps the view and closes the mapping handle.
func (w *Writer) Close() error {
	var err error
	if w.view != nil {
		if e := windows.UnmapViewOfFile(uintptr(w.view)); e != nil {
			err = e
		}
		w.view = nil
	}
	if w.handle != 0 {
		if e := windows.CloseHandle(w.handle); e != nil && err == nil {
			err = e
		}
		w.handle = 0
	}
	return err
}

// Reader opens the ring buffer as a consumer. It is used by tests and can
// stand in for the native filter.
type Reader struct {
	name   string
	handle windows.Handle
	view   unsafe.Pointer
	hdr    *header
}

// Open maps the existing named file mapping. Fails if the producer has not
// created it yet.
func Open(name string) (*Reader, error) {
	if name == "" {
		name = DefaultName
	}
	handle, err := openFileMapping(fileMapAllAccess, name)
	if err != nil {
		return nil, fmt.Errorf("vcam: OpenFileMapping(%s): %w", name, err)
	}
	view, err := windows.MapViewOfFile(handle, fileMapAllAccess, 0, 0, 0)
	if err != nil {
		windows.CloseHandle(handle)
		return nil, fmt.Errorf("vcam: MapViewOfFile(%s): %w", name, err)
	}
	r := &Reader{name: name, handle: handle, view: mapToPtr(view)}
	r.hdr = (*header)(r.view)
	if !r.hdr.valid() {
		r.Close()
		return nil, ErrBadHeader
	}
	return r, nil
}

// Info returns the current advertised geometry.
func (r *Reader) Info() (width, height, stride, fps int) {
	h := r.hdr
	return int(h.width), int(h.height), int(h.stride), int(h.fps)
}

// HeartbeatAgeMs returns how many milliseconds have passed since the
// producer last committed a frame (watchdog input; -1 if never).
func (r *Reader) HeartbeatAgeMs() int64 {
	last := loadWriteMs(r.hdr)
	if last == 0 {
		return -1
	}
	return time.Now().UnixMilli() - int64(last)
}

// Frame holds one delivered frame and its geometry snapshot.
type Frame struct {
	Seq    uint64
	Data   []byte
	Width  int
	Height int
	Stride int
	FPS    int
	Format FourCC
}

// Latest returns the newest committed frame as a copy. Returns ErrNoFrame if
// the producer has not committed anything or the newest slot is mid-commit.
func (r *Reader) Latest() (Frame, error) {
	h := r.hdr
	s := loadSeq(h)
	if s == 0 {
		return Frame{}, ErrNoFrame
	}
	i := int(s % uint64(slotCount))
	sl := slotAt(r.view, i)
	if !slotReady(sl) || slotSeq(sl) != s {
		return Frame{}, ErrNoFrame
	}
	fb := int(h.frameBytes)
	data := make([]byte, fb)
	src := unsafe.Slice((*byte)(frameAt(r.view, i)), fb)
	copy(data, src)
	return Frame{
		Seq:    s,
		Data:   data,
		Width:  int(h.width),
		Height: int(h.height),
		Stride: int(h.stride),
		FPS:    int(h.fps),
		Format: FourCC(h.fourcc),
	}, nil
}

// Close unmaps the view and closes the mapping handle.
func (r *Reader) Close() error {
	var err error
	if r.view != nil {
		if e := windows.UnmapViewOfFile(uintptr(r.view)); e != nil {
			err = e
		}
		r.view = nil
	}
	if r.handle != 0 {
		if e := windows.CloseHandle(r.handle); e != nil && err == nil {
			err = e
		}
		r.handle = 0
	}
	return err
}

var procOpenFileMappingW = windows.NewLazySystemDLL("kernel32.dll").NewProc("OpenFileMappingW")

// openFileMapping opens a named file mapping via kernel32.OpenFileMappingW,
// which is not exposed by golang.org/x/sys/windows.
func openFileMapping(access uint32, name string) (windows.Handle, error) {
	np, err := windows.UTF16PtrFromString(name)
	if err != nil {
		return 0, err
	}
	r1, _, e1 := procOpenFileMappingW.Call(uintptr(access), 0, uintptr(unsafe.Pointer(np)))
	if r1 == 0 {
		if e1 != syscall.Errno(0) {
			return 0, e1
		}
		return 0, syscall.EINVAL
	}
	return windows.Handle(r1), nil
}
