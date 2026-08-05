package receiver

import (
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"log"
	"os"
	"sync"
	"sync/atomic"

	"github.com/mycam/mycam/internal/control"
	"github.com/mycam/mycam/internal/virtualcam"
	"github.com/pion/rtp/codecs"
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
}

// Session wraps one WebRTC peer connection: it receives the phone's video
// track, decodes it, and publishes frames to a FrameStore.
type Session struct {
	ID      string
	manager *Manager

	pc     *webrtc.PeerConnection
	frames *FrameStore
	dep    *codecs.H264Packet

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

	// Report holds the latest phone capability report, guarded by mu.
	report *control.CapabilityReport

	// OnReport is called with each new capability report; the server uses it
	// to persist profiles.
	onReport func(*control.CapabilityReport)

	Stats Stats
}

func newSession(id string, m *Manager) (*Session, error) {
	pc, err := m.api.NewPeerConnection(webrtc.Configuration{})
	if err != nil {
		return nil, err
	}
	vcam, err := virtualcam.New("", virtualcam.Config{Width: 1280, Height: 720, FPS: 30})
	if err != nil {
		log.Printf("session %s: virtual camera disabled: %v", id, err)
	}
	s := &Session{
		ID:      id,
		manager: m,
		pc:      pc,
		frames:  NewFrameStore(),
		dep:     &codecs.H264Packet{},
		vcam:    vcam,
	}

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
			if s.Stats.RxPackets.Load() <= 20 {
				pt := byte(0)
				if len(pkt.Payload) > 0 {
					pt = pkt.Payload[0] & 0x1f
				}
				log.Printf("session %s: pkt#%d pt=%d plen=%d", s.ID, s.Stats.RxPackets.Load(), pt, len(pkt.Payload))
			}
			nalu, err := s.dep.Unmarshal(pkt.Payload)
			// A zero-length NAL means a partial FU-A unit that did not finish
			// in this packet; nothing is emitted yet.
			if err != nil || len(nalu) == 0 {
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
			if s.Stats.Nalus.Load() <= 6 {
				f, _ := os.OpenFile("E:\\SCRIPTS\\Servers\\My_Cam\\data\\firstnals.bin", os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o644)
				if f != nil {
					f.Write([]byte(fmt.Sprintf("--- nalu#%d ---\n", s.Stats.Nalus.Load())))
					f.Write(nalu)
					f.Write([]byte("\n"))
					f.Close()
				}
			}
			if s.Stats.Nalus.Load()%250 == 0 {
				log.Printf("session %s: rx=%d rxbytes=%d nals=%d [sps=%d pps=%d idr=%d p=%d other=%d]", s.ID, s.Stats.RxPackets.Load(), s.Stats.RxBytes.Load(), s.Stats.Nalus.Load(), nalTypeCount[7], nalTypeCount[8], nalTypeCount[5], nalTypeCount[1], s.Stats.Nalus.Load()-nalTypeCount[7]-nalTypeCount[8]-nalTypeCount[5]-nalTypeCount[1])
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
			s.mu.Lock()
			s.report = r
			hook := s.onReport
			s.mu.Unlock()
			if hook != nil {
				hook(r)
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
