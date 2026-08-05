package signaling

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

// testServer builds a Server on a fixed LAN IP/port with a nil manager/store.
func testServer() *Server {
	return New(nil, nil, "192.168.0.100", 30467)
}

// TestPairingAutoArmsAndIsStanding asserts the standing-QR behavior: the first
// PairingURI call mints a pairing, and later calls keep the same token within
// the refresh window (so the cached QR bitmap does not churn every frame).
func TestPairingAutoArmsAndIsStanding(t *testing.T) {
	s := testServer()
	first := s.PairingURI()
	if first == "" {
		t.Fatal("PairingURI returned empty on first call; standing QR not armed")
	}
	if !strings.Contains(first, "host=192.168.0.100") || !strings.Contains(first, "port=30467") {
		t.Fatalf("pairing URI missing advertised host/port: %s", first)
	}

	// Repeated calls must not churn the token.
	for i := 0; i < 5; i++ {
		if got := s.PairingURI(); got != first {
			t.Fatalf("pairing URI changed across calls: %q then %q", first, got)
		}
	}

	// PairURL exposes the human-facing web origin.
	url := s.PairURL()
	if url != "http://192.168.0.100:30467" {
		t.Fatalf("PairURL = %q, want http://192.168.0.100:30467", url)
	}
}

// TestPairingSingleUse asserts the token is consumed when a phone connects via
// /ws?token=... and a fresh one is minted afterwards.
func TestPairingSingleUse(t *testing.T) {
	s := testServer()
	token := s.activePairing().Token

	// A /ws handshake with the right token succeeds (upgrader will fail on the
	// non-websocket request, but only after the pairing is consumed).
	r := httptest.NewRequest(http.MethodGet, "/ws?token="+token, nil)
	w := httptest.NewRecorder()
	s.Handler().ServeHTTP(w, r)
	if !strings.Contains(w.Body.String(), "Bad Request") &&
		!strings.Contains(w.Body.String(), "websocket") {
		// Either the upgrade failed (expected for a plain GET) or we got the
		// invalid-token 401. The important part is the consume happened before
		// the upgrade attempt.
		t.Logf("unexpected handler response: %d %s", w.Code, w.Body.String())
	}

	// Token is consumed: a new call mints a different token.
	s.mu.Lock()
	consumed := s.pairing == nil
	s.mu.Unlock()
	if !consumed {
		t.Fatal("pairing not consumed after /ws handshake")
	}
	next := s.PairingURI()
	if next == "" || next == "mycam://pair?v=1&host=192.168.0.100&port=30467&token="+token {
		t.Fatal("PairingURI did not mint a fresh token after consumption")
	}
}

// TestPairingRotatesOnExpiry asserts the 30s QR refresh: once the token's
// window elapses, the next PairingURI call mints a fresh token instead of
// reusing or sliding the old one.
func TestPairingRotatesOnExpiry(t *testing.T) {
	s := testServer()
	first := s.PairingURI()
	if first == "" {
		t.Fatal("no standing pairing minted")
	}

	s.mu.Lock()
	if s.pairing == nil {
		t.Fatal("pairing not stored")
	}
	s.pairing.ExpiresAt = time.Now().Add(-time.Second) // force expiry
	s.mu.Unlock()

	second := s.PairingURI()
	if second == "" || second == first {
		t.Fatalf("token did not rotate after expiry: %q then %q", first, second)
	}
}

// TestPairURLMatchesAdvertisedHost verifies the human URL uses the same LAN IP
// and port advertised in the QR.
func TestPairURLMatchesAdvertisedHost(t *testing.T) {
	s := testServer()
	uri := s.PairingURI()
	url := s.PairURL()
	if !strings.Contains(uri, "host=192.168.0.100") || !strings.Contains(uri, "port=30467") {
		t.Fatalf("QR URI does not advertise expected host/port: %s", uri)
	}
	if !strings.Contains(url, "192.168.0.100:30467") {
		t.Fatalf("PairURL %q does not match QR host/port", url)
	}
}
