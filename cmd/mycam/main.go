package main

import (
	"flag"
	"fmt"
	"log"
	"net"
	"net/http"

	"github.com/mycam/mycam/internal/receiver"
	"github.com/mycam/mycam/internal/signaling"
)

func main() {
	host := flag.String("host", "", "LAN IP advertised in the pairing QR (auto-detected if empty)")
	port := flag.Int("port", 0, "HTTP port (0 = auto-assigned)")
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

	ln, err := net.Listen("tcp", fmt.Sprintf(":%d", *port))
	if err != nil {
		log.Fatalf("listen: %v", err)
	}
	port = &ln.Addr().(*net.TCPAddr).Port

	srv := signaling.New(manager, *host, *port)
	log.Printf("My_Cam PC companion listening on %s:%d (advertised as %s)", *host, *port, *host)
	if err := http.Serve(ln, srv.Handler()); err != nil {
		log.Fatal(err)
	}
}
