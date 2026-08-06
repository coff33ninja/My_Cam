package receiver

import (
	"log"
	"sync"
	"time"

	"github.com/mycam/mycam/internal/virtualcam"
	"github.com/skip2/go-qrcode"
)

// IdleCardCaption supplies the dynamic strings drawn on the idle test card.
// SetCaption installs a provider so the card can show live state (pairing URI,
// status) without the producer having to know about the signaling server.
type IdleCardCaption struct {
	Title  string // header, e.g. "MyCam Camera"
	Status string // status line, e.g. "No camera connected"
	URI    string // pairing URI: encoded as the QR code
	URL    string // human-facing web address to open to pair, e.g. "http://192.168.0.100:30467"
}

// IdleFeed is a secondary ring producer that keeps a YUY2 test card in the
// virtual camera while no live session is delivering frames. The single Go
// server can host several peers, so the card is the standby feed for virtual
// camera consumers (Teams, browsers, OBS): they see a real test-pattern image
// instead of black until a phone connects, and again after the last peer
// disconnects.
//
// It owns its own Writer to the same "MyCamVcam" mapping that sessions reuse,
// which keeps the mapping alive (and the device enumerable) even before any
// phone has ever connected. It writes at full rate only while livePublishers
// is zero, so a live session takes over within one tick of its first frame and
// the card returns within one tick of the last session closing. SyncSeq()
// re-aligns its frame sequence with the shared header on each write so the
// reader's slot indexing never sees a stale counter.
//
// ADR-005: the card renders at the ring's current geometry (re-read every
// tick), so after a session closes it adopts that session's output bound
// instead of a hard-coded 720p — the ring's format stays stable across the
// handoff boundary.
type IdleFeed struct {
	w       *virtualcam.Writer
	card    *virtualcam.TestCard
	caption func() IdleCardCaption

	mu    sync.Mutex
	qr    [][]bool // cached QR module grid (data rarely changes)
	qrKey string

	stop chan struct{}
	wg   sync.WaitGroup
}

// NewIdleFeed creates the standby ring producer. The ring is created (or
// reused) here so consumers can enumerate content even before any phone has
// ever connected.
func NewIdleFeed(cfg virtualcam.Config) (*IdleFeed, error) {
	w, err := virtualcam.New("", cfg)
	if err != nil {
		return nil, err
	}
	return &IdleFeed{
		w:    w,
		card: virtualcam.NewTestCard(cfg.Width, cfg.Height),
		stop: make(chan struct{}),
	}, nil
}

// SetCaption installs the caption provider (called once per rendered frame).
// Passing nil disables the dynamic text (title/status/URI still shown with the
// last-known caption).
func (f *IdleFeed) SetCaption(fn func() IdleCardCaption) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.caption = fn
}

// Start begins the standby loop. Call exactly once.
func (f *IdleFeed) Start() {
	f.wg.Add(1)
	go f.run()
}

func (f *IdleFeed) run() {
	defer f.wg.Done()
	var t *time.Ticker
	defer func() {
		if t != nil {
			t.Stop()
		}
	}()
	// buf/card/rate track the ring's current geometry; they are rebuilt when a
	// session's output bound (ADR-005) changes the header mid-run.
	var buf []byte
	var cardW, cardH, curFPS int
	for {
		// Re-read the shared header every tick: sessions move the bound via
		// SetResolution and never restore 720p on close, so the card follows
		// the last session's geometry (ADR-005 §1.5).
		w, h, fps := f.w.Width(), f.w.Height(), f.w.FPS()
		if fps <= 0 {
			fps = 30
		}
		if w != cardW || h != cardH {
			f.card = virtualcam.NewTestCard(w, h)
			buf = make([]byte, w*h*2)
			cardW, cardH = w, h
			log.Printf("idle card: geometry adopted %dx%d (last session bound)", w, h)
		}
		if fps != curFPS {
			if t != nil {
				t.Stop()
			}
			t = time.NewTicker(time.Second / time.Duration(fps))
			curFPS = fps
		}
		select {
		case <-f.stop:
			return
		case now := <-t.C:
			if livePublishers.Load() > 0 {
				continue // a live session is feeding the ring; hands off.
			}
			f.w.SyncSeq()
			c, qr := f.captionFor(now)
			f.card.Fill(buf, c, qr, now)
			if err := f.w.Write(buf); err != nil {
				log.Printf("idle card: ring write: %v", err)
			}
		}
	}
}

// captionFor returns the caption to draw plus a cached QR module grid for the
// pairing URI. The grid is only regenerated when the URI string changes.
func (f *IdleFeed) captionFor(now time.Time) (virtualcam.Caption, [][]bool) {
	f.mu.Lock()
	defer f.mu.Unlock()

	var c IdleCardCaption
	if f.caption != nil {
		c = f.caption()
	}
	if c.URI != "" && c.URI != f.qrKey {
		if q, err := qrcode.New(c.URI, qrcode.Medium); err == nil {
			f.qr = q.Bitmap()
			f.qrKey = c.URI
		}
	}
	return virtualcam.Caption{Title: c.Title, Status: c.Status, URI: c.URI, URL: c.URL}, f.qr
}

// Close stops the standby loop and releases the mapping. The mapping stays
// alive as long as any live session holds its own handle.
func (f *IdleFeed) Close() {
	close(f.stop)
	f.wg.Wait()
	_ = f.w.Close()
}
