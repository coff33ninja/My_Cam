package receiver

import (
	"log"
	"sync"
	"syscall"

	"github.com/mycam/mycam/internal/virtualcam"
	"golang.org/x/sys/windows"
)

// Named-pipe flags and error codes (not all are exposed by x/sys).
const (
	pipeAccessInbound    = 0x0001          // PIPE_ACCESS_INBOUND
	pipeTypeByte         = 0x0000          // PIPE_TYPE_BYTE
	pipeReadModeByte     = 0x0000          // PIPE_READMODE_BYTE
	pipeWait             = 0x0000          // PIPE_WAIT (blocking)
	fileFlagOverlapped   = 0x40000000      // FILE_FLAG_OVERLAPPED
	errIoPending         = syscall.Errno(997)
	errOperationAborted  = syscall.Errno(995)
	errPipeConnected     = syscall.Errno(535)
	errBrokenPipe        = syscall.Errno(109)
	pipeBufferSize       = 1 << 16
)

// vcamOut drains ffmpeg's raw YUY2 output from a named pipe into the virtual
// camera ring buffer. ffmpeg writes the second output to "\\.\pipe\<ring>"
// (Windows named pipes are addressable as file paths); this side creates the
// pipe, waits for ffmpeg to connect, then copies every fixed-size frame into
// the ring. The ring writer must exist before the pipe so the frame geometry
// is known.
//
// All I/O is overlapped on a single manual-reset event so Close() can cancel
// a pending ConnectNamedPipe or ReadFile and never hang session teardown.
type vcamOut struct {
	w    *virtualcam.Writer
	pipe windows.Handle
	ev   windows.Handle
	stop chan struct{}
	once sync.Once
	wg   sync.WaitGroup
}

// newVcamOut creates the named pipe and starts the drain loop. A non-nil
// error means YUY2 output is unavailable; the caller should continue without
// it (MJPEG preview still works).
func newVcamOut(vw *virtualcam.Writer) (*vcamOut, error) {
	pn, err := windows.UTF16PtrFromString(`\\.\pipe\` + vw.Name())
	if err != nil {
		return nil, err
	}
	pipe, err := windows.CreateNamedPipe(
		pn,
		pipeAccessInbound|fileFlagOverlapped,
		pipeTypeByte|pipeReadModeByte|pipeWait,
		1,
		0,
		pipeBufferSize,
		0,
		nil,
	)
	if err != nil {
		return nil, err
	}
	ev, err := windows.CreateEvent(nil, 1, 0, nil)
	if err != nil {
		windows.CloseHandle(pipe)
		return nil, err
	}
	v := &vcamOut{w: vw, pipe: pipe, ev: ev, stop: make(chan struct{})}
	v.wg.Add(1)
	go v.run()
	return v, nil
}

func (v *vcamOut) run() {
	defer v.wg.Done()
	if err := v.connect(); err != nil {
		return
	}

	fb := v.w.FrameBytes()
	frame := make([]byte, fb)
	pos := 0
	tmp := make([]byte, pipeBufferSize)
	for {
		n, rerr := v.readPipe(tmp)
		if n > 0 {
			src := tmp[:n]
			for len(src) > 0 {
				need := fb - pos
				if len(src) < need {
					copy(frame[pos:], src)
					pos += len(src)
					src = nil
				} else {
					copy(frame[pos:], src[:need])
					if werr := v.w.Write(frame); werr != nil {
						log.Printf("vcam: ring write: %v", werr)
					}
					pos = 0
					src = src[need:]
				}
			}
		}
		// Clean close (0 bytes) or pipe error ends the drain loop.
		if rerr != nil || n == 0 {
			return
		}
	}
}

// connect accepts the pipe client (ffmpeg), blocking on the overlapped event
// until connected or cancelled by Close().
func (v *vcamOut) connect() error {
	var ov windows.Overlapped
	ov.HEvent = v.ev
	if err := windows.ResetEvent(v.ev); err != nil {
		return err
	}
	err := windows.ConnectNamedPipe(v.pipe, &ov)
	switch err {
	case nil, errPipeConnected:
		return nil
	case errIoPending:
		if !v.waitForEvent() {
			return errOperationAborted
		}
		var n uint32
		return windows.GetOverlappedResult(v.pipe, &ov, &n, false)
	default:
		return err
	}
}

// readPipe performs one overlapped read, waiting on the event. Returns bytes
// read and the completion error.
func (v *vcamOut) readPipe(tmp []byte) (int, error) {
	var ov windows.Overlapped
	ov.HEvent = v.ev
	if err := windows.ResetEvent(v.ev); err != nil {
		return 0, err
	}
	var n uint32
	err := windows.ReadFile(v.pipe, tmp, &n, &ov)
	if err == nil {
		return int(n), nil
	}
	if err != errIoPending {
		return int(n), err
	}
	if !v.waitForEvent() {
		return 0, errOperationAborted
	}
	err = windows.GetOverlappedResult(v.pipe, &ov, &n, false)
	if err == errBrokenPipe {
		return int(n), err
	}
	return int(n), err
}

// waitForEvent blocks until the I/O event fires. Close() cancels pending I/O,
// which signals the event, so this always returns once Close() runs.
func (v *vcamOut) waitForEvent() bool {
	s, err := windows.WaitForSingleObject(v.ev, windows.INFINITE)
	return err == nil && s == windows.WAIT_OBJECT_0
}

// Close cancels pending I/O, disconnects the pipe, and waits for the drain
// loop to exit. Safe to call more than once.
func (v *vcamOut) Close() {
	v.once.Do(func() {
		close(v.stop)
		_ = windows.CancelIoEx(v.pipe, nil)
		_ = windows.DisconnectNamedPipe(v.pipe)
		_ = windows.CloseHandle(v.pipe)
		_ = windows.CloseHandle(v.ev)
		v.wg.Wait()
	})
}
