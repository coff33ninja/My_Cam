package signaling

import (
	"github.com/skip2/go-qrcode"
)

// qrPNG renders data as a QR code PNG.
func qrPNG(data string) ([]byte, error) {
	return qrcode.Encode(data, qrcode.Medium, 320)
}
