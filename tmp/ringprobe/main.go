package main

import (
	"fmt"
	"time"

	"github.com/mycam/mycam/internal/virtualcam"
)

func main() {
	r, err := virtualcam.Open("")
	if err != nil {
		fmt.Printf("open: %v\n", err)
		return
	}
	defer r.Close()
	w, h, stride, fps := r.Info()
	fmt.Printf("geometry: %dx%d stride=%d fps=%d\n", w, h, stride, fps)
	for i := 0; i < 20; i++ {
		f, err := r.Latest()
		age := r.HeartbeatAgeMs()
		if err != nil {
			fmt.Printf("t=%+v: %v\n", time.Now().Format("15:04:05.000"), err)
		} else {
			var px [8]byte
			copy(px[:], f.Data[:8])
			fmt.Printf("t=%+v: seq=%d age=%dms firstpx=% x\n", time.Now().Format("15:04:05.000"), f.Seq, age, px)
		}
		time.Sleep(500 * time.Millisecond)
	}
}
