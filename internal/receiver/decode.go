package receiver

import (
	"bytes"
	"errors"
	"io"
	"os"
	"os/exec"
	"sync"
)

// H264Decoder decodes an Annex-B H.264 byte stream to MJPEG using ffmpeg as
// a subprocess, and publishes each decoded JPEG frame to a FrameStore.
//
// This is the Phase 1 decode path. A native decoder (Media Foundation /
// DirectShow) replaces it in a later phase without touching the FrameStore
// contract.
type H264Decoder struct {
	proc  *exec.Cmd
	stdin io.WriteCloser

	frames *FrameStore
	stop   chan struct{}
	once   sync.Once
}

// newH264Decoder spawns ffmpeg in mjpeg-output mode.
func newH264Decoder(frames *FrameStore) (*H264Decoder, error) {
	cmd := exec.Command("ffmpeg",
		"-hide_banner", "-loglevel", "error",
		"-fflags", "nobuffer",
		"-flags", "low_delay",
		"-f", "h264",
		"-i", "pipe:0",
		"-c:v", "mjpeg",
		"-q:v", "4",
		"-f", "mjpeg",
		"pipe:1",
	)
	stdin, err := cmd.StdinPipe()
	if err != nil {
		return nil, err
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return nil, err
	}
	cmd.Stderr = os.Stderr
	if err := cmd.Start(); err != nil {
		return nil, err
	}
	d := &H264Decoder{proc: cmd, stdin: stdin, frames: frames, stop: make(chan struct{})}
	go d.readOutput(stdout)
	return d, nil
}

// WriteNAL feeds one NAL unit (Annex-B format, start code included) into the
// decoder.
func (d *H264Decoder) WriteNAL(nalu []byte) error {
	_, err := d.stdin.Write(nalu)
	return err
}

func (d *H264Decoder) Close() {
	d.once.Do(func() {
		close(d.stop)
		_ = d.stdin.Close()
		_ = d.proc.Process.Kill()
		_, _ = d.proc.Process.Wait()
	})
}

func (d *H264Decoder) readOutput(r io.Reader) {
	buf := new(bytes.Buffer)
	tmp := make([]byte, 32*1024)
	for {
		n, err := r.Read(tmp)
		if n > 0 {
			buf.Write(tmp[:n])
			d.extractFrames(buf)
		}
		if err != nil {
			return
		}
	}
}

func (d *H264Decoder) extractFrames(buf *bytes.Buffer) {
	for {
		frame, err := takeJpeg(buf)
		if err != nil {
			return
		}
		d.frames.Put(frame)
	}
}

var errNoFrame = errors.New("no complete JPEG frame in buffer")

// takeJpeg extracts the next complete JPEG frame (0xFFD8 .. 0xFFD9) from the
// front of the buffer. Returns errNoFrame if no complete frame is buffered.
func takeJpeg(buf *bytes.Buffer) ([]byte, error) {
	b := buf.Bytes()
	start := bytes.Index(b, []byte{0xFF, 0xD8})
	if start < 0 {
		buf.Reset()
		return nil, errNoFrame
	}
	buf.Next(start)
	b = buf.Bytes()
	end := jpegEnd(b)
	if end < 0 {
		return nil, errNoFrame
	}
	frame := make([]byte, end)
	buf.Read(frame)
	return frame, nil
}

// jpegEnd returns the index just past the EOI marker (0xFFD9), or -1 if not
// present. 0xFFD9 cannot occur inside entropy-coded scan data because 0xFF
// bytes there are stuffed with 0x00.
func jpegEnd(b []byte) int {
	for i := 0; i < len(b)-1; i++ {
		if b[i] == 0xFF && b[i+1] == 0xD9 {
			return i + 2
		}
	}
	return -1
}
