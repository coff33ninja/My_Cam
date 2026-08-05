package main

import (
	"bytes"
	"encoding/json"
	"flag"
	"fmt"
	"log"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/gorilla/websocket"
	"github.com/mycam/mycam/internal/control"
	"github.com/pion/webrtc/v4"
	"github.com/pion/webrtc/v4/pkg/media"
	"github.com/pion/webrtc/v4/pkg/media/h264reader"
)

type sigMsg struct {
	Type      string          `json:"type"`
	SDP       string          `json:"sdp,omitempty"`
	Candidate json.RawMessage `json:"candidate,omitempty"`
}

const h264Codec = "level-asymmetry-allowed=1;packetization-mode=1;profile-level-id=42001f"

// startCode is the Annex-B start code the H264Payloader's emitNalus scans for.
var startCode = []byte{0x00, 0x00, 0x00, 0x01}

func main() {
	base := flag.String("url", "http://127.0.0.1:0", "PC companion base URL")
	width := flag.Int("w", 640, "test pattern width")
	height := flag.Int("h", 360, "test pattern height")
	fps := flag.Int("fps", 30, "test pattern frame rate")
	flag.Parse()

	baseURL := *base
	if strings.HasSuffix(baseURL, "/") {
		baseURL = strings.TrimSuffix(baseURL, "/")
	}
	if strings.HasSuffix(baseURL, ":0") {
		log.Fatalf("set -url to the running PC companion (see its console output)")
	}

	// 1. Request a pairing token from the PC.
	res, err := http.Post(baseURL+"/api/pair/start", "application/json", nil)
	if err != nil {
		log.Fatalf("pairing request: %v", err)
	}
	var pair struct {
		Token string `json:"token"`
	}
	if err := json.NewDecoder(res.Body).Decode(&pair); err != nil {
		log.Fatalf("pairing response: %v", err)
	}
	res.Body.Close()
	log.Printf("pairing token acquired")

	// 2. Open the signaling WebSocket.
	u, err := url.Parse(baseURL)
	if err != nil {
		log.Fatalf("parse url: %v", err)
	}
	scheme := "ws"
	if u.Scheme == "https" {
		scheme = "wss"
	}
	wsURL := fmt.Sprintf("%s://%s/ws?token=%s", scheme, u.Host, pair.Token)
	conn, _, err := websocket.DefaultDialer.Dial(wsURL, nil)
	if err != nil {
		log.Fatalf("signaling dial: %v", err)
	}
	defer conn.Close()

	// 3. Build the sender peer connection with one H.264 track.
	me := &webrtc.MediaEngine{}
	if err := me.RegisterDefaultCodecs(); err != nil {
		log.Fatalf("media engine: %v", err)
	}
	api := webrtc.NewAPI(webrtc.WithMediaEngine(me))
	pc, err := api.NewPeerConnection(webrtc.Configuration{})
	if err != nil {
		log.Fatalf("peer connection: %v", err)
	}
	defer pc.Close()

	connected := make(chan struct{})

	track, err := webrtc.NewTrackLocalStaticSample(
		webrtc.RTPCodecCapability{MimeType: webrtc.MimeTypeH264, ClockRate: 90000, SDPFmtpLine: h264Codec},
		"video", "sender",
	)
	if err != nil {
		log.Fatalf("track: %v", err)
	}
	if _, err := pc.AddTrack(track); err != nil {
		log.Fatalf("add track: %v", err)
	}

	// Control data channel: carries JSON control messages (SPEC §5).
	dc, err := pc.CreateDataChannel("control", nil)
	if err != nil {
		log.Fatalf("data channel: %v", err)
	}
	dc.OnOpen(func() {
		log.Printf("control: channel open, sending capability report")
		report := &control.CapabilityReport{
			Device: control.Device{
				Manufacturer: "Go",
				Model:        "mycam-sender",
				Android:      "0",
				Fingerprint:  "go/mycam-sender/testsrc2",
			},
			Cameras: []control.Camera{{
				ID:            "0",
				Facing:        "rear",
				Sizes:         [][3]int{{*width, *height, *fps}},
				Encoders:      []string{"h264"},
				HardwareLevel: "full",
				Capabilities:  []string{"flash"},
				Quirks:        []string{"test pattern only"},
			}},
		}
		msg := control.Msg{Type: control.TypeCapabilityReport, Report: report, TS: time.Now().UnixMilli()}
		data, err := json.Marshal(msg)
		if err != nil {
			log.Printf("report marshal: %v", err)
			return
		}
		if err := dc.SendText(string(data)); err != nil {
			log.Printf("report send: %v", err)
		}
	})
	dc.OnMessage(func(msg webrtc.DataChannelMessage) {
		var m control.Msg
		if err := json.Unmarshal(msg.Data, &m); err != nil {
			return
		}
		switch m.Type {
		case control.TypePing:
			_ = dc.SendText(mustJSON(control.Msg{Type: control.TypePong, TS: time.Now().UnixMilli()}))
		case control.TypePong:
			// keepalive round-trip, nothing to do
		case control.TypeSetTorch:
			var p control.SetTorch
			_ = m.ParamsTo(&p)
			log.Printf("control: set_torch on=%v", p.On)
		case control.TypeSetSource:
			var p control.SetSource
			_ = m.ParamsTo(&p)
			log.Printf("control: set_source source=%q", p.Source)
		case control.TypeSetQuality:
			var p control.SetQuality
			_ = m.ParamsTo(&p)
			log.Printf("control: set_quality %dx%d@%d bitrate=%d", p.Width, p.Height, p.FPS, p.Bitrate)
		case control.TypeSetZoom:
			var p control.SetZoom
			_ = m.ParamsTo(&p)
			log.Printf("control: set_zoom x%.2f", p.Zoom)
		case control.TypeSetAudio:
			var p control.SetAudio
			_ = m.ParamsTo(&p)
			log.Printf("control: set_audio on=%v", p.On)
		case control.TypeSystemCheck:
			var p control.SystemCheck
			_ = m.ParamsTo(&p)
			go runSystemCheck(dc, p)
		default:
			log.Printf("control: unsupported message %q", m.Type)
		}
	})

	pc.OnICECandidate(func(c *webrtc.ICECandidate) {
		if c == nil {
			return
		}
		raw, err := json.Marshal(c.ToJSON())
		if err != nil {
			return
		}
		if err := conn.WriteJSON(sigMsg{Type: "ice", Candidate: raw}); err != nil {
			log.Printf("ice send: %v", err)
		}
	})

	pc.OnConnectionStateChange(func(st webrtc.PeerConnectionState) {
		log.Printf("peer state: %s", st)
		if st == webrtc.PeerConnectionStateConnected {
			close(connected)
		}
	})

	// 4. Offer, then relay answer + remote ICE in a background loop.
	offer, err := pc.CreateOffer(nil)
	if err != nil {
		log.Fatalf("create offer: %v", err)
	}
	if err := pc.SetLocalDescription(offer); err != nil {
		log.Fatalf("set local: %v", err)
	}
	if err := conn.WriteJSON(sigMsg{Type: "offer", SDP: offer.SDP}); err != nil {
		log.Fatalf("offer send: %v", err)
	}

	remoteReady := make(chan struct{})
	go func() {
		defer close(remoteReady)
		for {
			var msg sigMsg
			if err := conn.ReadJSON(&msg); err != nil {
				return
			}
			switch msg.Type {
			case "answer":
				if err := pc.SetRemoteDescription(webrtc.SessionDescription{Type: webrtc.SDPTypeAnswer, SDP: msg.SDP}); err != nil {
					log.Printf("set remote: %v", err)
					return
				}
			case "ice":
				var init webrtc.ICECandidateInit
				if err := json.Unmarshal(msg.Candidate, &init); err != nil {
					continue
				}
				if err := pc.AddICECandidate(init); err != nil {
					log.Printf("add ice: %v", err)
				}
			}
		}
	}()

	// 5. Generate H.264 test frames with ffmpeg and stream them. Wait for the
	// peer connection to be established first: samples written before the
	// media path is live are dropped, and losing the very first SPS/PPS/IDR
	// stalls the decoder until the next keyframe.
	<-connected
	ff := exec.Command("ffmpeg",
		"-hide_banner", "-loglevel", "error",
		"-f", "lavfi",
		"-i", fmt.Sprintf("testsrc2=size=%dx%d:rate=%d", *width, *height, *fps),
		"-c:v", "libx264",
		"-preset", "veryfast",
		"-tune", "zerolatency",
		"-g", fmt.Sprintf("%d", *fps),
		"-x264-params", "repeat-headers=1",
		"-pix_fmt", "yuv420p",
		"-f", "h264", "pipe:1",
	)
	stdout, err := ff.StdoutPipe()
	if err != nil {
		log.Fatalf("ffmpeg stdout: %v", err)
	}
	ff.Stderr = os.Stderr
	if err := ff.Start(); err != nil {
		log.Fatalf("ffmpeg start: %v", err)
	}
	defer func() {
		_ = ff.Process.Kill()
		_, _ = ff.Process.Wait()
	}()

	reader, err := h264reader.NewReader(stdout)
	if err != nil {
		log.Fatalf("h264 reader: %v", err)
	}

	frameDur := time.Second / time.Duration(*fps)
	var buf []byte
	var firstSample sync.Once
	var nSamples, nBytes atomic.Int64
	flush := func() {
		if len(buf) == 0 {
			return
		}
		if err := track.WriteSample(media.Sample{Data: buf, Duration: frameDur}); err != nil {
			log.Printf("write sample: %v", err)
		} else {
			firstSample.Do(func() { log.Printf("first media sample written") })
		}
		nSamples.Add(1)
		nBytes.Add(int64(len(buf)))
		if nSamples.Load()%50 == 0 {
			log.Printf("sender: samples=%d bytes=%d", nSamples.Load(), nBytes.Load())
		}
		buf = nil
	}

	for {
		nal, err := reader.NextNAL()
		if err != nil {
			break
		}
		typ := nal.Data[0] & 0x1f
		// A new frame begins at the first slice of a frame, which has
		// first_mb_in_slice == 0 (the leading "1" bit of the ue(0) code, i.e.
		// bit 7 of the first slice-header byte). Flush the accumulated frame
		// and pace one WriteSample per frame — never per slice, which would
		// pace ~2.7 fps for 11-slice frames.
		frameStart := typ >= 1 && typ <= 5 && len(nal.Data) > 1 && nal.Data[1]&0x80 != 0
		if frameStart && len(buf) > 0 {
			flush()
			time.Sleep(frameDur)
		}
		buf = append(buf, startCode...)
		buf = append(buf, nal.Data...)
	}
	flush()
	<-remoteReady
}

func mustJSON(v any) string {
	b, err := json.Marshal(v)
	if err != nil {
		return "{}"
	}
	return string(b)
}

// runSystemCheck answers the PC's E2E handshake (SPEC §5): encode Samples
// frames at the requested resolution with the same ffmpeg/libx264 settings as
// the live stream, measure fps and bitrate, and report the result. Runs on a
// short-lived probe that does not disturb the streaming encoder.
func runSystemCheck(dc *webrtc.DataChannel, p control.SystemCheck) {
	if p.Width <= 0 {
		p.Width = 1280
	}
	if p.Height <= 0 {
		p.Height = 720
	}
	if p.FPS <= 0 {
		p.FPS = 30
	}
	if p.Samples <= 0 {
		p.Samples = 30
	}
	started := time.Now().UnixMilli()
	cmd := exec.Command("ffmpeg",
		"-hide_banner", "-loglevel", "error",
		"-f", "lavfi",
		"-i", fmt.Sprintf("testsrc2=size=%dx%d:rate=%d", p.Width, p.Height, p.FPS),
		"-c:v", "libx264",
		"-preset", "veryfast",
		"-tune", "zerolatency",
		"-frames:v", strconv.Itoa(p.Samples),
		"-f", "h264", "pipe:1",
	)
	var out, errb bytes.Buffer
	cmd.Stdout = &out
	cmd.Stderr = &errb
	t0 := time.Now()
	runErr := cmd.Run()
	elapsed := time.Since(t0)

	res := control.SystemCheckResult{OK: runErr == nil, StartedMS: started, Codec: "h264"}
	if runErr != nil {
		res.Errors = errb.String()
	} else if elapsed > 0 {
		res.EncodeFPS = float64(p.Samples) / elapsed.Seconds()
		res.Bitrate = int64(float64(out.Len()) * 8 / elapsed.Seconds())
	}
	data, _ := json.Marshal(control.Msg{Type: control.TypeSystemCheckResult, CheckResult: &res, TS: time.Now().UnixMilli()})
	if err := dc.SendText(string(data)); err != nil {
		log.Printf("control: system_check result send: %v", err)
	}
	log.Printf("control: system_check %dx%d@%d %d frames -> ok=%v fps=%.1f bitrate=%d",
		p.Width, p.Height, p.FPS, p.Samples, res.OK, res.EncodeFPS, res.Bitrate)
}
