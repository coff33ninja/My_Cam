// Command preview renders the idle test card to preview.png for visual
// inspection of the virtual camera standby feed.
package main

import (
	"image"
	"image/color"
	"image/png"
	"log"
	"os"
	"time"

	"github.com/mycam/mycam/internal/virtualcam"
	"github.com/skip2/go-qrcode"
)

const w, h = 1280, 720

func main() {
	q, err := qrcode.New("mycam://pair?v=1&host=10.2.0.2&port=27878&token=0123456789abcdef", qrcode.Medium)
	if err != nil {
		log.Fatal(err)
	}
	grid := q.Bitmap()

	tc := virtualcam.NewTestCard(w, h)
	buf := make([]byte, w*h*2)
	now := time.Now()
	tc.Fill(buf, virtualcam.Caption{
		Title:  "MyCam Camera",
		Status: "No camera connected - scan the QR to pair",
		URI:    "mycam://pair?v=1&host=10.2.0.2&port=27878",
	}, grid, now)

	out, err := os.Create("preview.png")
	if err != nil {
		log.Fatal(err)
	}
	defer out.Close()
	if err := png.Encode(out, yuy2ToRGB(buf)); err != nil {
		log.Fatal(err)
	}
	log.Println("wrote preview.png")
}

func yuy2ToRGB(buf []byte) *image.RGBA {
	img := image.NewRGBA(image.Rect(0, 0, w, h))
	for y := 0; y < h; y++ {
		row := y * w * 2
		for x := 0; x < w; x += 2 {
			i := row + x*2
			y0, u, v := buf[i], buf[i+1], buf[i+3]
			img.Set(x, y, yuv(y0, u, v))
			img.Set(x+1, y, yuv(buf[i+2], u, v))
		}
	}
	return img
}

func yuv(y, u, v uint8) color.RGBA {
	c := int(y) - 16
	d := int(u) - 128
	e := int(v) - 128
	clamp := func(x int) uint8 {
		if x < 0 {
			return 0
		}
		if x > 255 {
			return 255
		}
		return uint8(x)
	}
	return color.RGBA{
		R: clamp((298*c + 409*e + 128) >> 8),
		G: clamp((298*c - 100*d - 208*e + 128) >> 8),
		B: clamp((298*c + 516*d + 128) >> 8),
		A: 255,
	}
}
