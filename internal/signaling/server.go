package signaling

import (
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/gorilla/websocket"
	"github.com/mycam/mycam/internal/control"
	"github.com/mycam/mycam/internal/diag"
	"github.com/mycam/mycam/internal/receiver"
	"github.com/mycam/mycam/internal/store"
)

// pairingTTL is the QR refresh interval: a pairing token is minted on demand
// (standing QR) and rotated with a fresh token every time this window elapses,
// so both the feed's test card and the dashboard show a renewed QR every 30s.
const pairingTTL = 30 * time.Second

var upgrader = websocket.Upgrader{
	CheckOrigin: func(r *http.Request) bool { return true },
}

type Pairing struct {
	Token     string
	ExpiresAt time.Time
}

// Server wires the receiver manager to an HTTP/WebSocket surface: pairing,
// signaling relay, source status, control commands, and live MJPEG preview.
type Server struct {
	manager *receiver.Manager
	store   *store.Store
	lanIP   string
	port    int

	// dataDir is where profile/diagnostic data lives, used by the self-test
	// for its disk-space check.
	dataDir string

	mu      sync.Mutex
	pairing *Pairing
}

func New(manager *receiver.Manager, st *store.Store, lanIP string, port int) *Server {
	return &Server{manager: manager, store: st, lanIP: lanIP, port: port}
}

// SetDataDir configures the directory used for the self-test disk check.
func (s *Server) SetDataDir(dir string) {
	s.dataDir = dir
}

// Handler builds the HTTP route table.
func (s *Server) Handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("/", handleIndex)
	mux.HandleFunc("/api/pair/start", s.handlePairStart)
	mux.HandleFunc("/api/pair/status", s.handlePairStatus)
	mux.HandleFunc("/qr.png", s.handleQR)
	mux.HandleFunc("/ws", s.handleWS)
	mux.HandleFunc("/api/sources", s.handleSources)
	mux.HandleFunc("/api/sources/", s.handleSourceControl)
	mux.HandleFunc("/api/diagnostics", s.handleDiagnostics)
	mux.HandleFunc("/preview/", s.handlePreview)
	return mux
}

func (s *Server) qrData(token string) string {
	return fmt.Sprintf("mycam://pair?v=1&host=%s&port=%d&token=%s", s.lanIP, s.port, token)
}

func (s *Server) handlePairStart(w http.ResponseWriter, r *http.Request) {
	token, err := randomToken()
	if err != nil {
		http.Error(w, "token generation failed", http.StatusInternalServerError)
		return
	}
	p := &Pairing{Token: token, ExpiresAt: time.Now().Add(pairingTTL)}
	s.mu.Lock()
	s.pairing = p
	s.mu.Unlock()

	json.NewEncoder(w).Encode(map[string]any{
		"token":      token,
		"expires_in": int(pairingTTL.Seconds()),
		"expires_at": p.ExpiresAt.Unix(),
		"qr_data":    s.qrData(token),
	})
}

// activePairing returns the current pairing, creating one the first time it is
// needed so the idle card always has a scannable QR (a standing "pair me"
// banner rather than a manual window). When the token's window elapses a fresh
// token is minted — the QR rotates every pairingTTL so the displayed code is
// short-lived; it is consumed (single-use) when a phone connects via /ws?token=...
func (s *Server) activePairing() *Pairing {
	s.mu.Lock()
	defer s.mu.Unlock()
	p := s.pairing
	now := time.Now()
	if p == nil || now.After(p.ExpiresAt) {
		t, err := randomToken()
		if err != nil {
			return p
		}
		p = &Pairing{Token: t, ExpiresAt: now.Add(pairingTTL)}
		s.pairing = p
	}
	return p
}

// PairingURI returns the current pairing URI (mycam://...) to embed on the
// idle test card. A pairing is created on demand, so the QR is always present
// while the feed is idle rather than only within a manual pairing window.
func (s *Server) PairingURI() string {
	p := s.activePairing()
	if p == nil {
		return ""
	}
	return s.qrData(p.Token)
}

// PairURL returns the human-facing web origin of this PC companion
// ("http://<lanIP>:<port>"), the address to open to reach the dashboard and
// pairing controls. It is shown on the idle card so a viewer of the camera
// feed knows where to go, without needing to read the deep-link QR.
func (s *Server) PairURL() string {
	return fmt.Sprintf("http://%s:%d", s.lanIP, s.port)
}

func (s *Server) handlePairStatus(w http.ResponseWriter, r *http.Request) {
	p := s.activePairing()

	w.Header().Set("Content-Type", "application/json")
	if p == nil {
		io.WriteString(w, "null")
		return
	}
	json.NewEncoder(w).Encode(map[string]any{
		"token":      p.Token,
		"expires_at": p.ExpiresAt.Unix(),
		"qr_data":    s.qrData(p.Token),
	})
}

func (s *Server) handleQR(w http.ResponseWriter, r *http.Request) {
	p := s.activePairing()
	if p == nil {
		http.NotFound(w, r)
		return
	}
	png, err := qrPNG(s.qrData(p.Token))
	if err != nil {
		http.Error(w, "QR generation failed", http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "image/png")
	w.Header().Set("Cache-Control", "no-store") // QR rotates every 30s; never cache
	w.Write(png)
}

func (s *Server) handleWS(w http.ResponseWriter, r *http.Request) {
	token := r.URL.Query().Get("token")

	s.mu.Lock()
	p := s.pairing
	if p == nil || p.Token != token || time.Now().After(p.ExpiresAt) {
		s.mu.Unlock()
		http.Error(w, "invalid or expired pairing token", http.StatusUnauthorized)
		return
	}
	s.pairing = nil // single-use
	s.mu.Unlock()

	conn, err := upgrader.Upgrade(w, r, nil)
	if err != nil {
		return
	}

	sess, err := s.manager.NewSession()
	if err != nil {
		conn.Close()
		return
	}
	if s.store != nil {
		sess.SetReportHook(func(r *control.CapabilityReport) {
			if err := s.store.UpsertProfile(r); err != nil {
				log.Printf("ws: persist profile: %v", err)
			}
		})
	}
	sess.SetSendFunc(func(data []byte) error {
		return conn.WriteMessage(websocket.TextMessage, data)
	})
	defer func() {
		sess.Close()
		conn.Close()
	}()

	for {
		_, data, err := conn.ReadMessage()
		if err != nil {
			return
		}
		var msg receiver.SigMsg
		if err := json.Unmarshal(data, &msg); err != nil {
			continue
		}
		switch msg.Type {
		case "offer":
			answer, err := sess.HandleOffer(msg.SDP)
			if err != nil {
				log.Printf("ws: offer failed: %v", err)
				return
			}
			if err := conn.WriteJSON(receiver.SigMsg{Type: "answer", SDP: answer}); err != nil {
				return
			}
		case "ice":
			if len(msg.Candidate) == 0 {
				continue
			}
			if err := sess.AddICECandidate(msg.Candidate); err != nil {
				log.Printf("ws: ice failed: %v", err)
			}
		}
	}
}

func (s *Server) handleSources(w http.ResponseWriter, r *http.Request) {
	type sourceInfo struct {
		ID          string                    `json:"id"`
		State       string                    `json:"state"`
		Codec       string                    `json:"codec"`
		Bytes       int64                     `json:"bytes"`
		Packets     int64                     `json:"packets"`
		Nalus       int64                     `json:"nalus"`
		Frames      int64                     `json:"frames"`
		ControlOpen bool                      `json:"control_open"`
		Device      string                    `json:"device,omitempty"`
		Capability  *control.CapabilityReport `json:"capability,omitempty"`
	}
	list := make([]sourceInfo, 0)
	for _, sess := range s.manager.List() {
		ch := sess.Control()
		info := sourceInfo{
			ID:      sess.ID,
			State:   sess.Stats.State,
			Codec:   sess.Stats.Codec,
			Bytes:   sess.Stats.RxBytes.Load(),
			Packets: sess.Stats.RxPackets.Load(),
			Nalus:   sess.Stats.Nalus.Load(),
			Frames:  sess.Frames().Frames(),
		}
		if ch != nil {
			info.ControlOpen = ch.Open()
		}
		if rep := sess.Report(); rep != nil {
			info.Device = rep.Device.Manufacturer + " " + rep.Device.Model
			info.Capability = rep
		}
		list = append(list, info)
	}
	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(list)
}

func (s *Server) handleDiagnostics(w http.ResponseWriter, r *http.Request) {
	rep := diag.RunPC(s.dataDir)
	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(rep)
}

// handleSourceControl forwards a control command to a session's phone over
// the RTCDataChannel. POST /api/sources/{id}/control with a JSON body:
//
//	{"type":"set_torch","params":{"on":true}}
//	{"type":"set_source","params":{"source":"rear"}}
//	{"type":"set_quality","params":{"width":1920,"height":1080,"fps":30,"bitrate":4000000}}
//	{"type":"set_zoom","params":{"zoom":2}}
//	{"type":"set_audio","params":{"on":true}}
//
// POST /api/sources/{id}/verify runs the E2E handshake instead.
func (s *Server) handleSourceControl(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "POST only", http.StatusMethodNotAllowed)
		return
	}
	id := strings.TrimPrefix(r.URL.Path, "/api/sources/")
	if strings.HasSuffix(id, "/verify") {
		s.handleSourceVerify(w, r, strings.TrimSuffix(id, "/verify"))
		return
	}
	id = strings.TrimSuffix(id, "/control")
	sess := s.manager.Get(id)
	if sess == nil {
		http.NotFound(w, r)
		return
	}

	var req control.Msg
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		http.Error(w, "bad json: "+err.Error(), http.StatusBadRequest)
		return
	}
	if err := sess.SendCommand(req); err != nil {
		http.Error(w, err.Error(), http.StatusConflict)
		return
	}
	json.NewEncoder(w).Encode(map[string]any{"sent": true, "type": req.Type})
}

// handleSourceVerify runs the E2E handshake against a connected phone and
// returns the measured round-trip and throughput (SPEC §15.2).
func (s *Server) handleSourceVerify(w http.ResponseWriter, r *http.Request, id string) {
	sess := s.manager.Get(id)
	if sess == nil {
		http.NotFound(w, r)
		return
	}
	req := control.SystemCheck{Width: 1920, Height: 1080, FPS: 30, Samples: 60}
	if r.Body != nil {
		var body control.SystemCheck
		if err := json.NewDecoder(r.Body).Decode(&body); err == nil {
			if body.Width > 0 {
				req.Width = body.Width
			}
			if body.Height > 0 {
				req.Height = body.Height
			}
			if body.FPS > 0 {
				req.FPS = body.FPS
			}
			if body.Samples > 0 {
				req.Samples = body.Samples
			}
		}
	}
	res, err := sess.Verify(req, 8*time.Second)
	if err != nil {
		http.Error(w, err.Error(), http.StatusGatewayTimeout)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(res)
}

func (s *Server) handlePreview(w http.ResponseWriter, r *http.Request) {
	id := strings.TrimPrefix(r.URL.Path, "/preview/")
	id = strings.TrimSuffix(id, "/stream.mjpeg")
	sess := s.manager.Get(id)
	if sess == nil {
		http.NotFound(w, r)
		return
	}

	frames := sess.Frames()
	subID, ch := frames.Subscribe()
	defer frames.Unsubscribe(subID)

	w.Header().Set("Content-Type", "multipart/x-mixed-replace; boundary=frame")
	fl, ok := w.(http.Flusher)
	if !ok {
		return
	}

	if latest := frames.Latest(); latest != nil {
		writeJpeg(w, latest)
		fl.Flush()
	}
	for frame := range ch {
		writeJpeg(w, frame)
		fl.Flush()
	}
}

func writeJpeg(w io.Writer, frame []byte) {
	fmt.Fprintf(w, "--frame\r\nContent-Type: image/jpeg\r\nContent-Length: %d\r\n\r\n", len(frame))
	_, _ = w.Write(frame)
	io.WriteString(w, "\r\n")
}

func randomToken() (string, error) {
	b := make([]byte, 16)
	if _, err := rand.Read(b); err != nil {
		return "", err
	}
	return hex.EncodeToString(b), nil
}

// AdvertisedIP returns an IPv4 address for the pairing QR so a phone on the
// same network can reach this PC. Tunnels and VPNs (ProTUN, Tailscale,
// WireGuard, WSL vEthernet, TAP adapters, …) own addresses that look private
// but are not routable from the phone, so they are excluded first. The best
// candidate is an RFC1918 private address on a physical broadcast-capable
// adapter (Ethernet/Wi-Fi); non-RFC1918 and non-broadcast candidates are
// fallbacks, in that order.
func AdvertisedIP() (string, error) {
	ifaces, err := net.Interfaces()
	if err != nil {
		return "", err
	}

	var physical []net.IP // private IPs on broadcast-capable adapters
	var private []net.IP  // private IPs on any remaining non-tunnel adapter
	var anyIP []net.IP    // every other usable address

	for _, iface := range ifaces {
		if iface.Flags&net.FlagUp == 0 || iface.Flags&net.FlagLoopback != 0 {
			continue
		}
		if isTunnelIface(iface.Name) {
			continue
		}
		addrs, err := iface.Addrs()
		if err != nil {
			continue
		}
		for _, a := range addrs {
			ipnet, ok := a.(*net.IPNet)
			if !ok {
				continue
			}
			ip4 := ipnet.IP.To4()
			if ip4 == nil || !isUsableIP(ip4) {
				continue
			}
			switch {
			case ip4.IsPrivate() && iface.Flags&net.FlagBroadcast != 0:
				physical = append(physical, ip4)
			case ip4.IsPrivate():
				private = append(private, ip4)
			default:
				anyIP = append(anyIP, ip4)
			}
		}
	}

	switch {
	case len(physical) > 0:
		return physical[0].String(), nil
	case len(private) > 0:
		return private[0].String(), nil
	case len(anyIP) > 0:
		return anyIP[0].String(), nil
	}
	return "", fmt.Errorf("no suitable LAN IP found")
}

// tunnelNameHints are lowercase substrings of adapter names that identify
// tunnel/VPN/virtual adapters. Go's Windows interface enumeration does not set
// net.FlagPointToPoint, so exclusion must be name-based.
var tunnelNameHints = []string{
	"tun", "tap", "vpn", "protun", "proton", "tailscale", "wireguard",
	"zerotier", "nordlynx", "openvpn", "mullvad", "veth", "vethernet",
	"utun", "vtun", "wsl", "isatap", "teredo", "6to4",
}

func isTunnelIface(name string) bool {
	lower := strings.ToLower(name)
	for _, h := range tunnelNameHints {
		if strings.Contains(lower, h) {
			return true
		}
	}
	return false
}

// isUsableIP rejects unspecified, link-local (APIPA) and multicast addresses.
func isUsableIP(ip net.IP) bool {
	if ip.IsUnspecified() || ip.IsLinkLocalUnicast() || ip.IsMulticast() {
		return false
	}
	return true
}
