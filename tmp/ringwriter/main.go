package main

// Tiny test producer: creates the MyCamVcam ring and writes animated YUY2
// frames (red-green-blue cycling) at the nominal rate. Used only to verify
// that the DirectShow filter reads real content out of the ring.

import (
	"fmt"
	"os"
	"os/signal"
	"time"

	"github.com/mycam/mycam/internal/virtualcam"
)

func main() {
	w, err := virtualcam.New("", virtualcam.Config{Width: 1280, Height: 720, FPS: 30})
	if err != nil {
		fmt.Printf("new: %v\n", err)
		os.Exit(1)
	}
	defer w.Close()

	frame := make([]byte, w.FrameBytes())
	interrupt := make(chan os.Signal, 1)
	signal.Notify(interrupt, os.Interrupt)

	done := make(chan struct{})
	go func() {
		// Fill each row with a horizontal gradient; hue cycles over time.
		for i := 0; ; i++ {
			hue := byte(i % 6)
			for row := 0; row < 720; row++ {
				base := row * 1280 * 2
				for col := 0; col < 1280; col += 2 {
					// YUY2: Y0 Cb Y1 Cr
					y := byte((row * 255) / 720)
					var cb, cr byte
					switch hue {
					case 0: // red
						cb, cr = 90, 240
					case 1: // green
						cb, cr = 54, 34
					case 2: // blue
						cb, cr = 240, 110
					case 3: // yellow
						cb, cr = 16, 146
					case 4: // cyan
						cb, cr = 166, 16
					default: // magenta
						cb, cr = 202, 222
					}
					off := base + col*2
					frame[off] = y
					frame[off+1] = cb
					frame[off+2] = y
					frame[off+3] = cr
				}
			}
			select {
			case <-interrupt:
				close(done)
				return
			default:
			}
			if err := w.Write(frame); err != nil {
				fmt.Printf("write: %v\n", err)
				close(done)
				return
			}
			if i%30 == 0 {
				fmt.Printf("wrote frame %d\n", i)
			}
			time.Sleep(time.Second / 30)
		}
	}()

	<-done
}
