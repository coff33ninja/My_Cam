package signaling

import (
	"net"
	"strings"
	"testing"
)

// TestAdvertisedIP asserts that the auto-detected pairing address is usable by
// a phone on the LAN: IPv4, not loopback, not link-local, and bound to an up,
// non-tunnel interface. It is environment-dependent (runs against the host's
// real adapters), so it only checks invariants rather than a fixed IP.
func TestAdvertisedIP(t *testing.T) {
	ip, err := AdvertisedIP()
	if err != nil {
		t.Skipf("no advertised IP on this host: %v", err)
	}
	t.Logf("advertised IP: %s", ip)

	ip4 := net.ParseIP(ip)
	if ip4 == nil || ip4.To4() == nil {
		t.Fatalf("not an IPv4 address: %s", ip)
	}
	if ip4.IsLoopback() || ip4.IsUnspecified() {
		t.Fatalf("loopback/unspecified IP advertised: %s", ip)
	}
	if ip4.IsLinkLocalUnicast() || ip4.IsMulticast() {
		t.Fatalf("non-routable IP advertised: %s", ip)
	}

	ifs, err := net.Interfaces()
	if err != nil {
		t.Fatal(err)
	}
	for _, iface := range ifs {
		addrs, err := iface.Addrs()
		if err != nil {
			continue
		}
		for _, a := range addrs {
			ipn, ok := a.(*net.IPNet)
			if !ok || ipn.IP.To4() == nil || ipn.IP.String() != ip {
				continue
			}
			if iface.Flags&net.FlagUp == 0 || iface.Flags&net.FlagLoopback != 0 {
				t.Fatalf("%s is bound to a down or loopback interface %q", ip, iface.Name)
			}
			if isTunnelIface(iface.Name) {
				t.Fatalf("%s is bound to tunnel adapter %q", ip, iface.Name)
			}
			if !strings.HasPrefix(iface.Name, "Ethernet") && !strings.HasPrefix(iface.Name, "Wi-Fi") {
				t.Logf("note: %s is on adapter %q (not Ethernet/Wi-Fi)", ip, iface.Name)
			}
			return
		}
	}
	t.Fatalf("advertised IP %s not found on any adapter", ip)
}
