package receiver

import (
	"bytes"
	"testing"
	"time"

	"github.com/mycam/mycam/internal/virtualcam"
	"golang.org/x/sys/windows"
)

// TestVcamOutCloseWithoutClient guards the teardown path: Close() must not
// hang when ffmpeg never opens the pipe (no client connects).
func TestVcamOutCloseWithoutClient(t *testing.T) {
	name := "MyCamVcam_noclient_test"
	vw, err := virtualcam.New(name, virtualcam.Config{Width: 160, Height: 90, FPS: 30})
	if err != nil {
		t.Fatalf("virtualcam.New: %v", err)
	}
	defer vw.Close()

	out, err := newVcamOut(vw)
	if err != nil {
		t.Fatalf("newVcamOut: %v", err)
	}

	done := make(chan struct{})
	go func() {
		out.Close()
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(3 * time.Second):
		t.Fatalf("Close hung with no pipe client")
	}
}

// TestVcamOutPipeBridge simulates ffmpeg: a client process (here a goroutine)
// opens the named pipe and writes rawvideo bytes; the drain loop must split
// them into fixed-size frames and publish each into the ring buffer.
func TestVcamOutPipeBridge(t *testing.T) {
	name := "MyCamVcam_pipe_test"
	vw, err := virtualcam.New(name, virtualcam.Config{Width: 160, Height: 90, FPS: 30})
	if err != nil {
		t.Fatalf("virtualcam.New: %v", err)
	}
	defer vw.Close()

	out, err := newVcamOut(vw)
	if err != nil {
		t.Fatalf("newVcamOut: %v", err)
	}
	defer out.Close()

	fb := vw.FrameBytes()
	// Simulate ffmpeg: open the client side of the pipe with GENERIC_WRITE.
	go func() {
		pn, _ := windows.UTF16PtrFromString(`\\.\pipe\` + name)
		h, err := windows.CreateFile(pn, windows.GENERIC_WRITE, 0, nil, windows.OPEN_EXISTING, 0, 0)
		if err != nil {
			t.Errorf("client open pipe: %v", err)
			return
		}
		defer windows.CloseHandle(h)
		frames := make([][]byte, 3)
		for i := range frames {
			frames[i] = bytes.Repeat([]byte{byte(i + 1)}, fb)
			var done uint32
			if err := windows.WriteFile(h, frames[i], &done, nil); err != nil {
				t.Errorf("write frame %d: %v", i, err)
				return
			}
			time.Sleep(20 * time.Millisecond)
		}
	}()

	r, err := virtualcam.Open(name)
	if err != nil {
		t.Fatalf("virtualcam.Open: %v", err)
	}
	defer r.Close()

	// Poll until the third frame (the newest) is committed.
	deadline := time.Now().Add(5 * time.Second)
	for {
		got, err := r.Latest()
		if err == nil && got.Seq == 3 {
			if !bytes.Equal(got.Data, bytes.Repeat([]byte{3}, fb)) {
				t.Fatalf("ring holds wrong payload")
			}
			if got.Width != 160 || got.Height != 90 || got.Format != virtualcam.FormatYUY2 {
				t.Fatalf("geometry = %dx%d format %#x", got.Width, got.Height, got.Format)
			}
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for frame 3 (last=%v)", err)
		}
		time.Sleep(10 * time.Millisecond)
	}
}
