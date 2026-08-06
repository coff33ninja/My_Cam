package main

import (
	"flag"
	"fmt"
	"log"
	"net"
	"net/http"
	"path/filepath"

	"github.com/mycam/mycam/internal/receiver"
	"github.com/mycam/mycam/internal/signaling"
	"github.com/mycam/mycam/internal/store"
)

func main() {
	host := flag.String("host", "", "LAN IP advertised in the pairing QR (auto-detected if empty)")
	port := flag.Int("port", 0, "HTTP port (0 = auto-assigned)")
	dbPath := flag.String("db", "mycam.db", "SQLite profile store path")
	flag.Parse()

	if *host == "" {
		ip, err := signaling.AdvertisedIP()
		if err != nil {
			log.Fatalf("cannot determine LAN IP: %v (pass -host)", err)
		}
		*host = ip
	}

	manager, err := receiver.NewManager()
	if err != nil {
		log.Fatalf("receiver init: %v", err)
	}

	st, err := store.Open(*dbPath)
	if err != nil {
		log.Fatalf("store init: %v", err)
	}
	defer st.Close()

	ln, err := net.Listen("tcp", fmt.Sprintf(":%d", *port))
	if err != nil {
		log.Fatalf("listen: %v", err)
	}
	port = &ln.Addr().(*net.TCPAddr).Port

	srv := signaling.New(manager, st, *host, *port)
	if dir, err := filepath.Abs(filepath.Dir(*dbPath)); err == nil {
		srv.SetDataDir(dir)
	}

	// Idle test card: while no phone is streaming, the ring carries a live
	// test pattern (SMPTE bars + clock + pairing QR) so virtual camera
	// consumers see a real image instead of black. The caption provider reads
	// live server state every rendered frame. The config reserves the mapping
	// up to 4K so sessions can set their native output bound inside it
	// (ADR-005).
	idle, err := receiver.NewIdleFeed(receiver.VcamConfig())
	if err != nil {
		log.Fatalf("idle feed init: %v", err)
	}
	idle.SetCaption(func() receiver.IdleCardCaption {
		// PairingURI auto-arms a standing QR while the feed is idle, so the
		// card always shows both a scannable QR and the web address to open.
		return receiver.IdleCardCaption{
			Title:  "MyCam Camera",
			Status: "No camera connected",
			URI:    srv.PairingURI(),
			URL:    srv.PairURL(),
		}
	})
	idle.Start()
	defer idle.Close()

	log.Printf("My_Cam PC companion listening on %s:%d (advertised as %s)", *host, *port, *host)
	if err := http.Serve(ln, srv.Handler()); err != nil {
		log.Fatal(err)
	}
}
