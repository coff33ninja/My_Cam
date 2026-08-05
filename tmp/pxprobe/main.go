// Command pxprobe samples a few ring pixels to distinguish the idle test card
// (SMPTE bars at the bottom) from a live feed.
package main

import (
	"fmt"
	"time"

	"github.com/mycam/mycam/internal/virtualcam"
)

func main() {
	r, err := virtualcam.Open("")
	if err != nil {
		fmt.Println("open:", err)
		return
	}
	defer r.Close()
	f, err := r.Latest()
	if err != nil {
		fmt.Println("latest:", err)
		return
	}
	stride := f.Stride
	y := func(x, yy int) uint8 {
		return f.Data[yy*stride+x*2]
	}
	barY := f.Height - f.Height/6 + 60 // middle of the bar strip
	fmt.Printf("frame %d age=%dms\n", f.Seq, r.HeartbeatAgeMs())
	fmt.Printf("bars(centerY=%d):", barY)
	for i := 0; i < 7; i++ {
		x := int((float64(i) + 0.5) * float64(f.Width) / 7.0)
		x -= x % 2
		fmt.Printf(" %d", y(x, barY))
	}
	fmt.Println()
	now := time.Now()
	fmt.Printf("top-right(1270,10): %d  mid(640,300): %d  sweep(now): tms=%d\n",
		y(1270, 10), y(640, 300), now.UnixMilli()%2000)
}
