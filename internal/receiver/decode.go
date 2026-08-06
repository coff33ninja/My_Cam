package receiver

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"log"
	"os"
	"os/exec"
	"sync"
	"time"

	"github.com/mycam/mycam/internal/virtualcam"
)

// defaultVcamGeometry is used when no ring writer is attached: the MJPEG
// preview still needs a fixed frame size to demux the rawvideo stream.
const (
	defaultVcamWidth  = 1280
	defaultVcamHeight = 720
	defaultVcamFPS    = 30
)

// H264Decoder decodes an Annex-B H.264 byte stream into two outputs using two
// chained ffmpeg subprocesses:
//
//	ffmpeg1 (decode): H.264 (stdin)  -> raw YUY2, fixed WxH (stdout)
//	ffmpeg2 (encode): raw YUY2 (stdin) -> MJPEG (stdout)
//
// The raw YUY2 stdout is split into frames by this process: each full frame is
// published into the virtual camera ring buffer (when a writer is attached)
// and forwarded to ffmpeg2's stdin so the dashboard keeps receiving JPEG
// previews.
//
// Windows ffmpeg cannot write to an existing named pipe (its file protocol
// opens with CREATE_ALWAYS, which fails on pipes with ERROR_ALREADY_EXISTS),
// so the ring transport cannot be fed through a named-pipe bridge. Instead the
// rawvideo stream is carried on stdout and framing happens here.
//
// This is the Phase 1 decode path. A native decoder (Media Foundation /
// DirectShow) replaces it in a later phase without touching the FrameStore
// contract.
type H264Decoder struct {
	proc      *exec.Cmd
	stdin     io.WriteCloser
	mjpegProc *exec.Cmd

	frames *FrameStore
	sink   *yuy2Sink
	stop   chan struct{}
	once   sync.Once
	wg     sync.WaitGroup

	// feed buffers NAL units so they can be written to ffmpeg1 in ~100ms
	// bursts. ffmpeg's h264 demuxer paces its output on a thin real-time
	// stream (measured ~1fps until EOF/close), but decodes instantly when
	// given chunked input; the shim turns continuous 30fps NAL arrival into
	// bursty writes (pacedtest: first frame 162ms vs 18.6s unshimmed).
	feed    chan []byte
	feedErr chan error

	createdAt time.Time
}

const (
	feedShimPeriod = 100 * time.Millisecond
	feedShimMaxBuf = 256 * 1024
)

// newH264Decoder spawns the decoder + MJPEG encoder pair. The ring writer vw
// may be nil, in which case frames are only forwarded to the MJPEG preview.
func newH264Decoder(frames *FrameStore, vw *virtualcam.Writer) (*H264Decoder, error) {
	w, h, fps := defaultVcamWidth, defaultVcamHeight, defaultVcamFPS
	if vw != nil {
		w, h, fps = vw.Width(), vw.Height(), vw.FPS()
	}
	// No fps filter: the output frame rate passes through the source, so the
	// ring header (synced by the session to the current ladder step) stays
	// honest when the quality controller steps the source down or up
	// (ADR-005 §1.3 — the bound's fps is a ceiling, not a forcing function).
	// No upscaling either: min(iw,W)/min(ih,H) makes the bound a downscale-only
	// ceiling — a degraded 720p source is delivered at native 720p centered on
	// the bound canvas instead of being fabricated up to it. The pipeline never
	// invents pixels; it only downsizes or passes through (YouTube-style auto).
	scaled := fmt.Sprintf("scale=w='min(%d,iw)':h='min(%d,ih)':force_original_aspect_ratio=decrease:flags=lanczos,pad=%d:%d:(ow-iw)/2:(oh-ih)/2", w, h, w, h)

	dec := exec.Command("ffmpeg",
		"-hide_banner", "-loglevel", "error",
		"-probesize", "32", "-analyzeduration", "0",
		"-f", "h264",
		"-i", "pipe:0",
		"-map", "0:v:0",
		"-vf", scaled,
		"-c:v", "rawvideo", "-pix_fmt", "yuyv422",
		"-f", "rawvideo",
		"pipe:1",
	)
	enc := exec.Command("ffmpeg",
		"-hide_banner", "-loglevel", "error",
		"-f", "rawvideo",
		"-pix_fmt", "yuyv422",
		"-video_size", fmt.Sprintf("%dx%d", w, h),
		"-framerate", fmt.Sprintf("%d", fps),
		"-i", "pipe:0",
		"-c:v", "mjpeg",
		"-q:v", "3",
		"-f", "mjpeg",
		"pipe:1",
	)
	dec.Stderr = os.Stderr
	enc.Stderr = os.Stderr

	decIn, err := dec.StdinPipe()
	if err != nil {
		return nil, err
	}
	decOut, err := dec.StdoutPipe()
	if err != nil {
		return nil, err
	}
	encIn, err := enc.StdinPipe()
	if err != nil {
		return nil, err
	}
	encOut, err := enc.StdoutPipe()
	if err != nil {
		return nil, err
	}
	// Start the encoder first so its stdin is open before the decoder emits
	// its first frame.
	if err := enc.Start(); err != nil {
		return nil, err
	}
	if err := dec.Start(); err != nil {
		_ = enc.Process.Kill()
		return nil, err
	}

	d := &H264Decoder{
		proc:      dec,
		stdin:     decIn,
		mjpegProc: enc,
		frames:    frames,
		stop:      make(chan struct{}),
		feed:      make(chan []byte, 1024),
		feedErr:   make(chan error, 1),
		createdAt: time.Now(),
	}
	log.Printf("vcam: decoder started at %v", d.createdAt.Format("15:04:05.000"))
	d.sink = newYuy2Sink(w*h*2, vw, encIn)
	d.sink.Start(decOut)
	d.wg.Add(2)
	go d.feedLoop()
	go d.readMjpeg(encOut)
	return d, nil
}

// OutputFPS returns the frames/sec the decoded pipeline is publishing to the
// ring (0 until the sink has two samples). It feeds the adaptive source-quality
// controller so a PC that cannot sustain the negotiated source steps it down.
func (d *H264Decoder) OutputFPS() float64 {
	if d.sink == nil {
		return 0
	}
	return d.sink.FPS()
}

// FeedAge returns how long the decoded feed has been publishing frames, or 0
// if none have reached the ring yet.
func (d *H264Decoder) FeedAge() time.Duration {
	if d.sink == nil {
		return 0
	}
	return d.sink.Age()
}

// WriteNAL queues one NAL unit (Annex-B format, start code included) for the
// decoder. Returns io.EOF after Close, or a decode error if ffmpeg1 exits.
func (d *H264Decoder) WriteNAL(nalu []byte) error {
	select {
	case d.feed <- nalu:
		return nil
	case err := <-d.feedErr:
		return err
	case <-d.stop:
		return io.EOF
	}
}

// feedLoop drains the NAL queue into ffmpeg1's stdin in bursts: accumulated
// data is flushed every feedShimPeriod, or early once it exceeds feedShimMaxBuf.
func (d *H264Decoder) feedLoop() {
	defer d.wg.Done()
	buf := make([]byte, 0, feedShimMaxBuf)
	tick := time.NewTicker(feedShimPeriod)
	defer tick.Stop()
	firstFlush := true
	flush := func() {
		if len(buf) == 0 {
			return
		}
		if firstFlush {
			firstFlush = false
			log.Printf("vcam: feed shim first flush at %v (%d bytes)", time.Since(d.createdAt).Round(time.Millisecond), len(buf))
		}
		log.Printf("vcam: flush %d bytes at %v", len(buf), time.Since(d.createdAt).Round(time.Millisecond))
		for len(buf) > 0 {
			n, err := d.stdin.Write(buf)
			if err != nil {
				select {
				case d.feedErr <- err:
				default:
				}
				buf = buf[:0]
				return
			}
			buf = buf[n:]
		}
	}
	for {
		select {
		case nalu := <-d.feed:
			buf = append(buf, nalu...)
			if len(buf) >= feedShimMaxBuf {
				flush()
			}
		case <-tick.C:
			flush()
		case <-d.stop:
			flush()
			return
		}
	}
}

func (d *H264Decoder) Close() {
	d.once.Do(func() {
		close(d.stop)
		_ = d.stdin.Close()
		_ = d.proc.Process.Kill()
		_, _ = d.proc.Process.Wait()
		if d.sink != nil {
			// Closes the encoder's stdin; the encoder exits on EOF. Also
			// waits for the rawvideo drain loop to finish (it ends when the
			// decoder process is killed above).
			d.sink.Close()
		}
		_ = d.mjpegProc.Process.Kill()
		_, _ = d.mjpegProc.Process.Wait()
		d.wg.Wait()
	})
}

// readMjpeg consumes the MJPEG encoder's stdout and publishes complete JPEG
// frames into the FrameStore.
func (d *H264Decoder) readMjpeg(r io.Reader) {
	defer d.wg.Done()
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
