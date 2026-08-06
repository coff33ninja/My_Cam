package receiver

import (
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"log"
	"sync"
	"sync/atomic"
	"time"

	"github.com/mycam/mycam/internal/control"
	"github.com/mycam/mycam/internal/diag"
	"github.com/mycam/mycam/internal/quality"
	"github.com/mycam/mycam/internal/virtualcam"
	"github.com/pion/webrtc/v4"
)

// SigMsg is a signaling message exchanged over the WebSocket relay.
type SigMsg struct {
	Type      string          `json:"type"` // offer | answer | ice
	SDP       string          `json:"sdp,omitempty"`
	Candidate json.RawMessage `json:"candidate,omitempty"`
}

// Stats exposes a session's live counters.
type Stats struct {
	State     string
	Codec     string
	RxBytes   atomic.Int64
	RxPackets atomic.Int64
	Nalus     atomic.Int64
	Frames    atomic.Int64
}

// Session wraps one WebRTC peer connection: it receives the phone's video
// track, decodes it, and publishes frames to a FrameStore.
type Session struct {
	ID      string
	manager *Manager

	pc     *webrtc.PeerConnection
	frames *FrameStore
	asm    *h264Assembler

	mu            sync.Mutex
	send          func([]byte) error
	iceBuf        []json.RawMessage
	answerFlushed bool
	closed        bool

	decoder *H264Decoder

	// vcam is the virtual camera ring producer for this session's decoded
	// feed, or nil when shared memory could not be created.
	vcam *virtualcam.Writer

	control *ControlChannel

	// verifyPending, when non-nil, receives the next system_check_result so
	// Session.Verify can await the handshake reply. Guarded by mu.
	verifyPending chan *control.SystemCheckResult

	// Report holds the latest phone capability report, guarded by mu.
	report *control.CapabilityReport

	// reportReady is closed once the first capability report has been applied
	// (output bound set). OnTrack waits on it so the decoder is built at the
	// session's output bound, not the pre-report default (ADR-005).
	reportReady chan struct{}

	// boundApplied is set exactly once, by the first report that fixes the
	// session's output bound (ADR-005). Later reports renegotiate only the
	// source ladder; the output WxH must never flip mid-session (consumer
	// media type is fixed at graph build).
	boundApplied atomic.Bool

	// OnReport is called with each new capability report; the server uses it
	// to persist profiles.
	onReport func(*control.CapabilityReport)

	// q is the adaptive source-quality controller (SPEC §6, ADR-003). It
	// starts conservative until the capability report arrives.
	q *quality.Controller

	// tele holds the latest phone telemetry snapshot (battery/thermal/encode
	// fps). The telemetry handler stores it; qualityLoop consumes it each tick
	// so a single evaluator sees the full signal set (stats + host + decode
	// fps + phone telemetry) instead of two feeders resetting each other.
	teleMu        sync.Mutex
	teleThermal   string
	teleEncodeFPS int
	teleRSSI      int

	// load samples PC host CPU/RAM load on each quality tick.
	load *diag.Sampler

	quit chan struct{}

	Stats Stats
}

func newSession(id string, m *Manager) (*Session, error) {
	pc, err := m.api.NewPeerConnection(webrtc.Configuration{})
	if err != nil {
		return nil, err
	}
	vcam, err := virtualcam.New("", VcamConfig())
	if err != nil {
		log.Printf("session %s: virtual camera disabled: %v", id, err)
	}
	s := &Session{
		ID:          id,
		manager:     m,
		pc:          pc,
		frames:      NewFrameStore(),
		asm:         &h264Assembler{},
		vcam:        vcam,
		reportReady: make(chan struct{}),
		load:        &diag.Sampler{},
		quit:        make(chan struct{}),
	}
	if q, err := quality.NewController(defaultLadder(), 0, quality.DefaultConfig()); err == nil {
		s.q = q
	}
	go s.qualityLoop()

	pc.OnConnectionStateChange(func(st webrtc.PeerConnectionState) {
		s.Stats.State = st.String()
		if st == webrtc.PeerConnectionStateFailed || st == webrtc.PeerConnectionStateClosed {
			s.Close()
		}
	})

	pc.OnTrack(func(track *webrtc.TrackRemote, _ *webrtc.RTPReceiver) {
		s.Stats.Codec = track.Codec().MimeType
		if track.Codec().MimeType != webrtc.MimeTypeH264 {
			log.Printf("session %s: unsupported codec %s", s.ID, track.Codec().MimeType)
			return
		}
		// Wait briefly for the capability report so the output bound is set
		// before the decoder captures the ring geometry (ADR-005). The phone
		// sends the report as soon as its control channel opens, normally
		// before the first video frame; the timeout covers devices that never
		// report (decoder then uses the current, pre-report geometry).
		select {
		case <-s.reportReady:
		case <-s.quit:
			return
		case <-time.After(3 * time.Second):
			log.Printf("session %s: no capability report before track; decoder uses current geometry", s.ID)
		}
		dec, err := newH264Decoder(s.frames, s.vcam)
		if err != nil {
			log.Printf("session %s: decoder start: %v", s.ID, err)
			return
		}
		s.mu.Lock()
		s.decoder = dec
		s.mu.Unlock()
		defer dec.Close()

		var nalTypeCount [32]int64
		var firstSps, firstPps, firstIdr bool

		for {
			pkt, _, err := track.ReadRTP()
			if err != nil {
				return
			}
			s.Stats.RxPackets.Add(1)
			s.Stats.RxBytes.Add(int64(len(pkt.Payload)))
			if s.Stats.RxPackets.Load() == 1 {
				log.Printf("session %s: first RTP packet received", s.ID)
			}
			if pkt.Marker {
				if n := s.Stats.Frames.Add(1); n == 1 || n%300 == 0 {
					log.Printf("session %s: frames=%d nals=%d rx=%d", s.ID, n, s.Stats.Nalus.Load(), s.Stats.RxPackets.Load())
				}
			}
			if s.Stats.RxPackets.Load() <= 20 {
				pt := byte(0)
				if len(pkt.Payload) > 0 {
					pt = pkt.Payload[0] & 0x1f
				}
				log.Printf("session %s: pkt#%d pt=%d plen=%d", s.ID, s.Stats.RxPackets.Load(), pt, len(pkt.Payload))
			}
			nalu := s.asm.unmarshal(pkt.Payload, pkt.SequenceNumber)
			// A nil NAL means a partial FU-A unit that did not finish in this
			// packet, or a unit dropped due to packet loss; nothing is emitted.
			if len(nalu) == 0 {
				continue
			}
			if s.Stats.Nalus.Add(1) == 1 {
				log.Printf("session %s: first NAL received (type %d)", s.ID, nalu[0]&0x1f)
			}
			typ := byte(0)
			if len(nalu) >= 5 {
				typ = nalu[4] & 0x1f
			}
			if typ < 32 {
				nalTypeCount[typ]++
			}
			switch typ {
			case 7:
				if !firstSps {
					firstSps = true
					log.Printf("session %s: FIRST SPS (type 7) at nal#%d", s.ID, s.Stats.Nalus.Load())
				}
			case 8:
				if !firstPps {
					firstPps = true
					log.Printf("session %s: FIRST PPS (type 8) at nal#%d", s.ID, s.Stats.Nalus.Load())
				}
			case 5:
				if !firstIdr {
					firstIdr = true
					log.Printf("session %s: FIRST IDR (type 5) at nal#%d", s.ID, s.Stats.Nalus.Load())
				}
			}
			if s.Stats.Nalus.Load() <= 12 {
				log.Printf("session %s: nal#%d type=%d len=%d", s.ID, s.Stats.Nalus.Load(), typ, len(nalu))
			}
			if s.Stats.Nalus.Load()%1000 == 0 {
				log.Printf("session %s: rx=%d rxbytes=%d nals=%d [sps=%d idr=%d p=%d other=%d]", s.ID, s.Stats.RxPackets.Load(), s.Stats.RxBytes.Load(), s.Stats.Nalus.Load(), nalTypeCount[7], nalTypeCount[5], nalTypeCount[1], s.Stats.Nalus.Load()-nalTypeCount[7]-nalTypeCount[5]-nalTypeCount[1])
			}
			if err := dec.WriteNAL(nalu); err != nil {
				return
			}
		}
	})

	pc.OnDataChannel(func(dc *webrtc.DataChannel) {
		if dc.Label() != "control" {
			log.Printf("session %s: ignoring datachannel %q", s.ID, dc.Label())
			return
		}
		s.mu.Lock()
		s.control = newControlChannel(dc, func(r *control.CapabilityReport) {
			s.setLadderFromReport(r)
			s.mu.Lock()
			if s.report == nil {
				// First report: its output bound is now fixed for the session
				// (ADR-005). Unblock OnTrack, which is waiting to build the
				// decoder at that bound.
				close(s.reportReady)
			}
			s.report = r
			hook := s.onReport
			s.mu.Unlock()
			if hook != nil {
				hook(r)
			}
		}, func(t *control.Telemetry) {
			s.teleMu.Lock()
			s.teleThermal = t.ThermalState
			s.teleEncodeFPS = t.EncodeFPS
			s.teleRSSI = t.WiFiRSSI
			s.teleMu.Unlock()
		}, func(r *control.SystemCheckResult) {
			if r == nil {
				return
			}
			s.mu.Lock()
			done := s.verifyPending
			s.mu.Unlock()
			if done != nil {
				select {
				case done <- r:
				default:
				}
			}
		})
		ch := s.control
		s.mu.Unlock()
		ch.SetCommandHandler(func(m *control.Msg) {
			// Future server-side command routing hooks here.
		})
	})

	pc.OnICECandidate(func(c *webrtc.ICECandidate) {
		if c == nil {
			return
		}
		raw, err := json.Marshal(c.ToJSON())
		if err != nil {
			return
		}
		s.sendCandidate(raw)
	})

	return s, nil
}

// SetSendFunc installs the signaling relay writer (the WebSocket).
func (s *Session) SetSendFunc(f func([]byte) error) {
	s.mu.Lock()
	s.send = f
	s.mu.Unlock()
}

// Frames returns the decoded-frame store for this session.
func (s *Session) Frames() *FrameStore {
	return s.frames
}

// Control returns the control data channel, or nil until the phone opens it.
func (s *Session) Control() *ControlChannel {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.control
}

// SetReportHook installs the callback fired on each incoming capability
// report, used by the server to persist device profiles.
func (s *Session) SetReportHook(h func(*control.CapabilityReport)) {
	s.mu.Lock()
	s.onReport = h
	s.mu.Unlock()
}

// Report returns the latest capability report, or nil.
func (s *Session) Report() *control.CapabilityReport {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.report
}

// SendCommand sends a PC->phone command over the control channel. Returns an
// error if no control channel is open yet.
func (s *Session) SendCommand(m control.Msg) error {
	ch := s.Control()
	if ch == nil {
		return fmt.Errorf("session %s: control channel not open", s.ID)
	}
	return ch.Command(m)
}

// VerifyResult reports one E2E handshake verification run.
type VerifyResult struct {
	OK             bool    `json:"ok"`
	RTTMS          int64   `json:"rtt_ms"`
	PhoneFPS       float64 `json:"phone_fps"`
	PhoneBitrate   int64   `json:"phone_bitrate"`
	PhoneCodec     string  `json:"phone_codec"`
	ElapsedMS      int64   `json:"elapsed_ms"`
	RxBytes        int64   `json:"rx_bytes"`
	ThroughputMbps float64 `json:"throughput_mbps"`
	Errors         string  `json:"errors,omitempty"`
}

// Verify runs the E2E handshake (SPEC §15.2): it sends a system_check to the
// phone, waits for the probe result within timeout, and reports the measured
// round-trip time plus video bytes received during the window as a live
// throughput estimate. OK mirrors the phone's probe success.
func (s *Session) Verify(req control.SystemCheck, timeout time.Duration) (*VerifyResult, error) {
	ch := s.Control()
	if ch == nil || !ch.Open() {
		return nil, fmt.Errorf("session %s: control channel not open", s.ID)
	}
	done := make(chan *control.SystemCheckResult, 1)
	s.mu.Lock()
	s.verifyPending = done
	s.mu.Unlock()
	defer func() {
		s.mu.Lock()
		s.verifyPending = nil
		s.mu.Unlock()
	}()

	params, err := json.Marshal(req)
	if err != nil {
		return nil, err
	}
	rxStart := s.Stats.RxBytes.Load()
	start := time.Now()
	if err := s.SendCommand(control.Msg{Type: control.TypeSystemCheck, Params: params}); err != nil {
		return nil, err
	}
	var res *control.SystemCheckResult
	select {
	case res = <-done:
	case <-time.After(timeout):
		return nil, fmt.Errorf("session %s: system check timed out after %v", s.ID, timeout)
	}
	elapsed := time.Since(start)
	rx := s.Stats.RxBytes.Load() - rxStart
	var mbps float64
	if elapsed > 0 {
		mbps = float64(rx) * 8 / elapsed.Seconds() / 1e6
	}
	var rtt int64
	if res.StartedMS > 0 {
		rtt = time.Now().UnixMilli() - res.StartedMS
	}
	return &VerifyResult{
		OK:             res.OK,
		RTTMS:          rtt,
		PhoneFPS:       res.EncodeFPS,
		PhoneBitrate:   res.Bitrate,
		PhoneCodec:     res.Codec,
		ElapsedMS:      elapsed.Milliseconds(),
		RxBytes:        rx,
		ThroughputMbps: mbps,
		Errors:         res.Errors,
	}, nil
}

// HandleOffer accepts the remote SDP offer and returns the local answer.
func (s *Session) HandleOffer(sdp string) (string, error) {
	if err := s.pc.SetRemoteDescription(webrtc.SessionDescription{Type: webrtc.SDPTypeOffer, SDP: sdp}); err != nil {
		return "", err
	}
	answer, err := s.pc.CreateAnswer(nil)
	if err != nil {
		return "", err
	}
	if err := s.pc.SetLocalDescription(answer); err != nil {
		return "", err
	}

	// Flush ICE candidates gathered while the answer was pending. The relay
	// writes the answer message before these, so ordering is preserved.
	s.mu.Lock()
	s.answerFlushed = true
	pending := s.iceBuf
	s.iceBuf = nil
	s.mu.Unlock()
	for _, c := range pending {
		s.sendIce(c)
	}
	return answer.SDP, nil
}

// AddICECandidate forwards a remote ICE candidate into the peer connection.
func (s *Session) AddICECandidate(raw json.RawMessage) error {
	var init webrtc.ICECandidateInit
	if err := json.Unmarshal(raw, &init); err != nil {
		return err
	}
	return s.pc.AddICECandidate(init)
}

func (s *Session) sendCandidate(raw json.RawMessage) {
	s.mu.Lock()
	if !s.answerFlushed {
		s.iceBuf = append(s.iceBuf, raw)
		s.mu.Unlock()
		return
	}
	s.mu.Unlock()
	s.sendIce(raw)
}

// defaultLadder is a conservative pre-report ladder. The real ladder is built
// from the phone's capability report as soon as one arrives.
func defaultLadder() []quality.Step {
	return []quality.Step{
		{Width: 1280, Height: 720, FPS: 30, Bitrate: 4000000, Label: "720p30"},
		{Width: 960, Height: 540, FPS: 30, Bitrate: 2000000, Label: "540p30"},
	}
}

// maxOutputWidth/Height is the largest output bound the ring is reserved for
// (ADR-005). Phones and IP cameras report up to 4K; the mapping is created
// with this reservation once, so the bound never needs the ring re-created
// mid-session. Reserving a 4K YUY2 frame (3 slots) costs ~50 MB of paged
// virtual address space, which is committed only as frames are written.
const (
	maxOutputWidth  = 3840
	maxOutputHeight = 2160
)

// VcamConfig is the shared ring geometry: the idle/initial 720p30 format,
// reserved up to maxOutput so a session's native output bound (up to 4K) fits
// inside the mapping created here (ADR-005). Used by both the idle feed and
// every session so producers agree on one ring.
func VcamConfig() virtualcam.Config {
	return virtualcam.Config{
		Width:     1280,
		Height:    720,
		FPS:       30,
		MaxWidth:  maxOutputWidth,
		MaxHeight: maxOutputHeight,
	}
}

// applyOutputBound sets the session's output bound once, from the ladder's top
// step (the negotiated native size, ADR-005). The bound is clamped to the ring
// reservation; beyond that the decode scale filter absorbs the source. Only the
// first report fixes the bound — later reports renegotiate the source ladder,
// never the output geometry (consumer media type is fixed at graph build).
func (s *Session) applyOutputBound(ladder []quality.Step) {
	if len(ladder) == 0 {
		return
	}
	if !s.boundApplied.CompareAndSwap(false, true) {
		return
	}
	top := ladder[0]
	w, h, fps := top.Width, top.Height, top.FPS
	if w > maxOutputWidth {
		w = maxOutputWidth
	}
	if h > maxOutputHeight {
		h = maxOutputHeight
	}
	if s.vcam == nil {
		return
	}
	if err := s.vcam.SetResolution(w, h, fps); err != nil {
		log.Printf("session %s: output bound %dx%d@%d rejected: %v", s.ID, w, h, fps, err)
		return
	}
	log.Printf("session %s: output bound set to %dx%d@%d (native, ADR-005)", s.ID, w, h, fps)
}

// setLadderFromReport builds the source-quality ladder from the first camera
// of a capability report and replaces the session's controller (sustain-first:
// start at the top of the ladder). The first report also fixes the session's
// output bound to the ladder top (ADR-005); later reports and mid-session
// ladder steps renegotiate only the source.
func (s *Session) setLadderFromReport(r *control.CapabilityReport) {
	if r == nil || len(r.Cameras) == 0 {
		return
	}
	cam := r.Cameras[0]
	sizes := make([]quality.Size, 0, len(cam.Sizes))
	for _, sz := range cam.Sizes {
		if len(sz) != 3 {
			continue
		}
		sizes = append(sizes, quality.Size{Width: sz[0], Height: sz[1], FPS: sz[2]})
	}
	ladder := quality.BuildLadder(sizes)
	if len(ladder) == 0 {
		return
	}
	q, err := quality.NewController(ladder, 0, quality.DefaultConfig())
	if err != nil {
		return
	}
	s.mu.Lock()
	s.q = q
	s.mu.Unlock()
	s.applyOutputBound(ladder)
	log.Printf("session %s: quality ladder rebuilt (%d steps), top %s", s.ID, len(ladder), ladder[0].Label)
}

// feedQuality runs one sample through the adaptive controller and applies a
// downgrade/upgrade decision by sending a set_quality command to the phone.
func (s *Session) feedQuality(in quality.Input) {
	s.mu.Lock()
	q := s.q
	s.mu.Unlock()
	if q == nil {
		return
	}
	dec := q.Evaluate(in)
	if dec.Action == quality.ActionHold {
		return
	}
	step := q.Current()
	log.Printf("session %s: quality %s -> %s (step %d): %s",
		s.ID, dec.Action, step.Label, dec.Index, dec.Reason)
	params, err := json.Marshal(control.SetQuality{
		Width: step.Width, Height: step.Height, FPS: step.FPS, Bitrate: step.Bitrate,
	})
	if err != nil {
		return
	}
	if err := s.SendCommand(control.Msg{Type: control.TypeSetQuality, Params: params}); err != nil {
		log.Printf("session %s: quality command: %v", s.ID, err)
		return
	}
	// ADR-005 §1.3: the output bound (WxH) is fixed per session, but the frame
	// rate is fully dynamic — the ring header fps follows the source ladder so
	// consumers pace honestly instead of being forced to the bound. Only sync
	// after the command reached the phone so the ring never drifts from the
	// step the source is actually on.
	if s.vcam != nil && s.vcam.FPS() != step.FPS {
		if err := s.vcam.SetFPS(step.FPS); err != nil {
			log.Printf("session %s: fps sync to %d: %v", s.ID, step.FPS, err)
		} else {
			log.Printf("session %s: output fps synced to source step %d", s.ID, step.FPS)
		}
	}
}

// qualityLoop polls WebRTC stats, host load, PC decode throughput, and the
// phone's telemetry snapshot, and feeds one combined sample to the adaptive
// controller so sustained degradation (network, thermal, or PC decode budget)
// triggers a source downgrade (SPEC §6, §7.2, ADR-003).
func (s *Session) qualityLoop() {
	t := time.NewTicker(2 * time.Second)
	defer t.Stop()
	tick := 0
	for {
		select {
		case <-s.quit:
			return
		case <-t.C:
			tick++
			in := statsInput(s.pc.GetStats())
			in.CPUPercent = s.load.CPUPercent()
			in.RAMPercent = s.load.RAMPercent()
			s.teleMu.Lock()
			in.ThermalState = s.teleThermal
			in.EncodeFPS = s.teleEncodeFPS
			in.WiFiRSSI = s.teleRSSI
			s.teleMu.Unlock()
			// Network RTT over the control channel: ICE candidate-pair RTT is
			// often 0 in pion stats, so measure the data path directly with a
			// ping/pong. Fall back to the ICE value when the ping fails.
			if ch := s.Control(); ch != nil && ch.Open() {
				if rtt, err := ch.PingRTT(500 * time.Millisecond); err == nil {
					in.RTTMS = float64(rtt.Milliseconds())
				}
			}
			// PC decode budget (SPEC §7.2): the ring only advances as fast as
			// the decode pipeline sustains. Ignore the startup ramp (~6s to the
			// first frame) so a slow warm-up is not mistaken for a slow PC.
			s.mu.Lock()
			dec := s.decoder
			s.mu.Unlock()
			if dec != nil && dec.FeedAge() > 4*time.Second {
				in.DecodeFPS = dec.OutputFPS()
			}
			if tick%5 == 0 {
				log.Printf("session %s: quality sample decode=%.1f loss=%.1f%% rtt=%.0fms cpu=%.0f%% thermal=%s enfps=%d",
					s.ID, in.DecodeFPS, in.LossPct, in.RTTMS, in.CPUPercent, in.ThermalState, in.EncodeFPS)
			}
			s.feedQuality(in)
		}
	}
}

// statsInput converts a WebRTC stats report into a quality.Input: RTT from the
// best succeeded candidate pair, loss/jitter from the inbound video stream.
func statsInput(report webrtc.StatsReport) quality.Input {
	var in quality.Input
	var bestRTT float64
	for _, st := range report {
		switch v := st.(type) {
		case *webrtc.InboundRTPStreamStats:
			if v.Kind != "video" {
				continue
			}
			total := uint64(v.PacketsReceived) + uint64(v.PacketsLost)
			if total > 0 {
				in.LossPct = 100 * float64(v.PacketsLost) / float64(total)
			}
			in.JitterMS = v.Jitter * 1000
		case *webrtc.ICECandidatePairStats:
			if v.State == webrtc.StatsICECandidatePairStateSucceeded &&
				v.CurrentRoundTripTime > 0 &&
				(bestRTT == 0 || v.CurrentRoundTripTime < bestRTT) {
				bestRTT = v.CurrentRoundTripTime
			}
		}
	}
	in.RTTMS = bestRTT * 1000
	return in
}

// Close tears down the peer connection, the decoder, and the manager entry.
func (s *Session) Close() {
	s.mu.Lock()
	if s.closed {
		s.mu.Unlock()
		return
	}
	s.closed = true
	dec := s.decoder
	s.mu.Unlock()

	close(s.quit)

	if dec != nil {
		dec.Close()
	}
	if s.vcam != nil {
		_ = s.vcam.Close()
	}
	_ = s.pc.Close()
	s.manager.Remove(s.ID)
}

func (s *Session) sendIce(raw json.RawMessage) {
	msg := SigMsg{Type: "ice", Candidate: raw}
	data, err := json.Marshal(msg)
	if err != nil {
		return
	}
	s.mu.Lock()
	send := s.send
	s.mu.Unlock()
	if send != nil {
		_ = send(data)
	}
}

func randomID() string {
	b := make([]byte, 8)
	_, _ = rand.Read(b)
	return hex.EncodeToString(b)
}
