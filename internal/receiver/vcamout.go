package receiver

import (
	"io"
	"log"
	"sync"
	"sync/atomic"
	"time"

	"github.com/mycam/mycam/internal/virtualcam"
)

// livePublishers counts ring writers that have actually committed at least one
// frame. The idle test card produces only while it is zero, so a live session
// hands the virtual camera feed over the moment its first decoded frame lands
// and reclaims it when the last publisher stops.
var livePublishers atomic.Int32

// yuy2Sink consumes ffmpeg's raw YUY2 output — a byte stream of back-to-back
// fixed-size frames — from an io.Reader. Each full frame is published into the
// virtual camera ring buffer (when a writer is attached) and forwarded to the
// MJPEG encoder process so the dashboard keeps receiving JPEG previews.
//
// The frame size is fixed for the lifetime of the feed and must match the
// geometry the decoder scales to; the ring writer, if any, must agree.
type yuy2Sink struct {
	frameBytes int
	w          *virtualcam.Writer // nil => preview only, no ring publish
	mjpeg      io.WriteCloser     // forward target (MJPEG encoder stdin)
	stop       chan struct{}
	once       sync.Once
	wg         sync.WaitGroup
	fwdOK      atomic.Bool
	nFrames    atomic.Int64
	firstLog   sync.Once
	published  atomic.Bool // has at least one frame reached the ring
	start      time.Time

	// rate computes output frames/sec between FPS() calls (the quality loop
	// polls once per tick). It is the PC decode-budget signal for the
	// adaptive source-quality controller (docs/SPEC.md §7.2, ADR-003).
	rateMu         sync.Mutex
	rateLastN      int64
	rateLastT      time.Time
	rateFPS        float64
	firstFrameUnix atomic.Int64 // unix nanos of the first published frame; 0 = none
}

func newYuy2Sink(frameBytes int, vw *virtualcam.Writer, mjpeg io.WriteCloser) *yuy2Sink {
	s := &yuy2Sink{frameBytes: frameBytes, w: vw, mjpeg: mjpeg, stop: make(chan struct{}), start: time.Now()}
	s.fwdOK.Store(true)
	return s
}

// Start begins draining src in the background. Call exactly once.
func (s *yuy2Sink) Start(src io.Reader) {
	s.wg.Add(1)
	go s.run(src)
}

// run reads the raw stream, buffers a partial frame across reads, and splits
// it into frameBytes-sized frames.
func (s *yuy2Sink) run(src io.Reader) {
	defer s.wg.Done()
	defer func() {
		if s.published.Load() {
			livePublishers.Add(-1)
		}
	}()
	frame := make([]byte, s.frameBytes)
	pos := 0
	tmp := make([]byte, 64*1024)
	firstByte := true
	for {
		n, rerr := src.Read(tmp)
		if n > 0 {
			if firstByte {
				firstByte = false
				log.Printf("vcam: sink first byte at %v", time.Since(s.start).Round(time.Millisecond))
			}
			seg := tmp[:n]
			for len(seg) > 0 {
				need := s.frameBytes - pos
				if len(seg) < need {
					copy(frame[pos:], seg)
					pos += len(seg)
					seg = nil
				} else {
					copy(frame[pos:], seg[:need])
					s.publish(frame)
					pos = 0
					seg = seg[need:]
				}
			}
		}
		if rerr != nil {
			return
		}
	}
}

// FPS returns the frames/second published since the previous call (0 until a
// second sample exists). Safe for concurrent use.
func (s *yuy2Sink) FPS() float64 {
	n := s.nFrames.Load()
	s.rateMu.Lock()
	defer s.rateMu.Unlock()
	now := time.Now()
	if s.rateLastT.IsZero() {
		s.rateLastN, s.rateLastT = n, now
		return 0
	}
	d := now.Sub(s.rateLastT).Seconds()
	if d <= 0 {
		return s.rateFPS
	}
	s.rateFPS = float64(n-s.rateLastN) / d
	s.rateLastN, s.rateLastT = n, now
	return s.rateFPS
}

// Age returns how long the sink has been publishing frames, or 0 if none yet.
func (s *yuy2Sink) Age() time.Duration {
	u := s.firstFrameUnix.Load()
	if u == 0 {
		return 0
	}
	return time.Since(time.Unix(0, u))
}

// publish commits one full frame to the ring and forwards it to the encoder.
func (s *yuy2Sink) publish(frame []byte) {
	s.firstLog.Do(func() {
		log.Printf("vcam: first decoded frame published to ring at %v", time.Since(s.start).Round(time.Millisecond))
		s.firstFrameUnix.Store(time.Now().UnixNano())
	})
	n := s.nFrames.Add(1)
	if n%300 == 0 {
		log.Printf("vcam: ring frames=%d at %v", n, time.Since(s.start).Round(time.Millisecond))
	}
	if s.w != nil {
		if !s.published.Load() {
			// First frame: continue the shared header's sequence so the ring
			// slot indexing stays seamless when handing over from the idle
			// card (whose writer otherwise would be overwritten with seq=1).
			s.w.SyncSeq()
		}
		if err := s.w.Write(frame); err != nil {
			log.Printf("vcam: ring write: %v", err)
		} else if !s.published.Swap(true) {
			livePublishers.Add(1)
		}
	}
	if s.fwdOK.Load() {
		if _, err := s.mjpeg.Write(frame); err != nil {
			// Encoder went away; keep feeding the ring, stop forwarding.
			log.Printf("vcam: mjpeg encoder input: %v", err)
			s.fwdOK.Store(false)
		}
	}
}

// Close stops forwarding and waits for the drain loop. The reader's EOF (from
// the decoder process being killed) is what actually terminates the loop.
func (s *yuy2Sink) Close() {
	s.once.Do(func() {
		close(s.stop)
		_ = s.mjpeg.Close()
		s.wg.Wait()
	})
}
