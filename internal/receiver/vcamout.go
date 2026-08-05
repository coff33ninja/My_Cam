package receiver

import (
	"log"
	"sync"

	"github.com/mycam/mycam/internal/virtualcam"
	"golang.org/x/sys/windows"
)

// Named-pipe flags used by CreateNamedPipe. PIPE_ACCESS_INBOUND means the
// server (us) reads and the client (ffmpeg) writes, which matches ffmpeg
// opening the pipe as an output file with GENERIC_WRITE.
const (
	pipeAccessInbound = 0x0001 // PIPE_ACCESS_INBOUND
	pipeTypeByte      = 0x0000 // PIPE_TYPE_BYTE
	pipeReadModeByte  = 0x0000 // PIPE_READMODE_BYTE
	pipeWait          = 0x0000 // PIPE_WAIT (blocking)
)

const pipeBufferSize = 1 << 16

// vcamOut drains ffmpeg's raw YUY2 output from a named pipe into the virtual
// camera ring buffer. ffmpeg writes the second output to "\\.\pipe\MyCamVcam"
// (Windows named pipes are addressable as file paths); this side creates the
// pipe, waits for ffmpeg to connect, then copies every fixed-size frame into
// the ring. The producer must create the ring before the pipe so the frame
// geometry is known.
type vcamOut struct {
	w    *virtualcam.Writer
	pipe windows.Handle
	stop chan struct{}
	once sync.Once
	wg   sync.WaitGroup
}

// newVcamOut creates the named pipe and starts the drain loop. A non-nil
// error means YUY2 output is unavailable; the caller should continue without
// it (MJPEG preview still works).
func newVcamOut(vw *virtualcam.Writer) (*vcamOut, error) {
	pn, err := windows.UTF16PtrFromString(`\\.\pipe\` + virtualcam.DefaultName)
	if err != nil {
		return nil, err
	}
	pipe, err := windows.CreateNamedPipe(
		pn,
		pipeAccessInbound,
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
	v := &vcamOut{w: vw, pipe: pipe, stop: make(chan struct{})}
	v.wg.Add(1)
	go v.run()
	return v, nil
}

func (v *vcamOut) run() {
	defer v.wg.Done()
	// Blocks until ffmpeg opens the pipe for writing. The handle is closed on
	// Close(), which aborts this wait.
	err := windows.ConnectNamedPipe(v.pipe, nil)
	if err != nil && err != windows.ERROR_PIPE_CONNECTED {
		log.Printf("vcam: connect pipe: %v", err)
		return
	}

	fb := v.w.FrameBytes()
	frame := make([]byte, fb)
	pos := 0
	tmp := make([]byte, pipeBufferSize)
	for {
		n, rerr := readPipe(v.pipe, tmp)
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
		if rerr != nil {
			// ERROR_BROKEN_PIPE / ERROR_NO_DATA: ffmpeg exited or the pipe
			// was closed by us. Either way the drain loop is done.
			return
		}
	}
}

// readPipe wraps windows.ReadFile, returning bytes read and the error. A nil
// error means data was read; io.EOF-style errors surface as the underlying
// pipe error.
func readPipe(h windows.Handle, p []byte) (int, error) {
	var done uint32
	err := windows.ReadFile(h, p, &done, nil)
	return int(done), err
}

// Close disconnects the pipe and stops the drain loop. The ring writer is
// owned by the session and closed separately. Safe to call more than once.
func (v *vcamOut) Close() {
	v.once.Do(func() {
		close(v.stop)
		_ = windows.DisconnectNamedPipe(v.pipe)
		_ = windows.CloseHandle(v.pipe)
		v.wg.Wait()
	})
}
