package receiver

import (
	"bytes"
	"errors"
	"io"
	"sync"
	"testing"
	"time"

	"github.com/mycam/mycam/internal/virtualcam"
)

// recWriter records everything forwarded to the MJPEG encoder.
type recWriter struct {
	mu  sync.Mutex
	buf []byte
	n   int
}

func (r *recWriter) Write(p []byte) (int, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.buf = append(r.buf, p...)
	r.n += len(p)
	return len(p), nil
}

func (r *recWriter) Close() error { return nil }

// TestYuy2SinkPublishesFrames feeds a raw YUY2 stream through the sink in
// awkward chunk sizes (crossing frame boundaries) and verifies every full
// frame lands in the ring and is forwarded to the encoder intact.
func TestYuy2SinkPublishesFrames(t *testing.T) {
	name := "MyCamVcam_sink_test"
	vw, err := virtualcam.New(name, virtualcam.Config{Width: 160, Height: 90, FPS: 30})
	if err != nil {
		t.Fatalf("virtualcam.New: %v", err)
	}
	defer vw.Close()
	fb := vw.FrameBytes()

	fwd := &recWriter{}
	pr, pw := io.Pipe()
	sink := newYuy2Sink(fb, vw, fwd)
	sink.Start(pr)
	defer sink.Close()

	var total []byte
	var payloads [][]byte
	for i := 1; i <= 3; i++ {
		p := bytes.Repeat([]byte{byte(i)}, fb)
		payloads = append(payloads, p)
		total = append(total, p...)
	}
	go func() {
		for pos := 0; pos < len(total); {
			sz := 1000 + pos%500 // 1000..1499, straddles frame boundaries
			if pos+sz > len(total) {
				sz = len(total) - pos
			}
			if _, err := pw.Write(total[pos : pos+sz]); err != nil {
				return
			}
			pos += sz
		}
		_ = pw.Close()
	}()

	r, err := virtualcam.Open(name)
	if err != nil {
		t.Fatalf("virtualcam.Open: %v", err)
	}
	defer r.Close()

	deadline := time.Now().Add(5 * time.Second)
	for {
		got, err := r.Latest()
		if err == nil && got.Seq == 3 {
			if !bytes.Equal(got.Data, payloads[2]) {
				t.Fatalf("ring holds wrong payload")
			}
			if got.Width != 160 || got.Height != 90 || got.Format != virtualcam.FormatYUY2 {
				t.Fatalf("geometry = %dx%d format %#x", got.Width, got.Height, got.Format)
			}
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for frame 3 (last=%v)", err)
		}
		time.Sleep(10 * time.Millisecond)
	}

	// The forward stream must be exactly the 3 full frames, in order.
	deadline = time.Now().Add(5 * time.Second)
	for {
		fwd.mu.Lock()
		done := fwd.n >= 3*fb
		fwd.mu.Unlock()
		if done {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("forward did not complete: %d bytes", fwd.n)
		}
		time.Sleep(10 * time.Millisecond)
	}
	fwd.mu.Lock()
	defer fwd.mu.Unlock()
	if fwd.n != 3*fb {
		t.Fatalf("forwarded %d bytes, want %d", fwd.n, 3*fb)
	}
	for i, p := range payloads {
		start := i * fb
		if !bytes.Equal(fwd.buf[start:start+fb], p) {
			t.Fatalf("forwarded frame %d corrupted", i+1)
		}
	}
}

// errWriter fails every write, simulating a dead MJPEG encoder.
type errWriter struct{ err error }

func (e *errWriter) Write([]byte) (int, error) { return 0, e.err }
func (e *errWriter) Close() error              { return nil }

// TestYuy2SinkSurvivesEncoderLoss verifies ring publication continues when the
// forward target fails: the virtual camera feed must not depend on the MJPEG
// preview encoder.
func TestYuy2SinkSurvivesEncoderLoss(t *testing.T) {
	name := "MyCamVcam_sink_fail_test"
	vw, err := virtualcam.New(name, virtualcam.Config{Width: 160, Height: 90, FPS: 30})
	if err != nil {
		t.Fatalf("virtualcam.New: %v", err)
	}
	defer vw.Close()
	fb := vw.FrameBytes()

	pr, pw := io.Pipe()
	sink := newYuy2Sink(fb, vw, &errWriter{err: errors.New("encoder dead")})
	sink.Start(pr)
	defer sink.Close()

	go func() {
		for i := 1; i <= 2; i++ {
			_, _ = pw.Write(bytes.Repeat([]byte{byte(i)}, fb))
		}
		_ = pw.Close()
	}()

	r, err := virtualcam.Open(name)
	if err != nil {
		t.Fatalf("virtualcam.Open: %v", err)
	}
	defer r.Close()

	deadline := time.Now().Add(5 * time.Second)
	for {
		got, err := r.Latest()
		if err == nil && got.Seq == 2 {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("ring stopped after encoder loss (last=%v)", err)
		}
		time.Sleep(10 * time.Millisecond)
	}
}
