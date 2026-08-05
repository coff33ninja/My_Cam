package main

// Reproduces the server-side decode chain (decode.go ffmpeg1) fed with
// real-time paced NALs exactly like the sender emits them, to isolate the
// first-frame delay seen live.

import (
	"bytes"
	"fmt"
	"os"
	"os/exec"
	"time"

	"github.com/pion/webrtc/v4/pkg/media/h264reader"
)

var startCode = []byte{0x00, 0x00, 0x00, 0x01}

func main() {
	mode := "withfps"
	if len(os.Args) > 1 {
		mode = os.Args[1]
	}

	producer := exec.Command("ffmpeg",
		"-hide_banner", "-loglevel", "error",
		"-f", "lavfi",
		"-i", "testsrc2=size=1280x720:rate=30",
		"-c:v", "libx264",
		"-preset", "veryfast",
		"-tune", "zerolatency",
		"-g", "30",
		"-x264-params", "repeat-headers=1",
		"-pix_fmt", "yuv420p",
		"-f", "h264", "pipe:1",
	)
	prodOut, err := producer.StdoutPipe()
	if err != nil {
		panic(err)
	}
	producer.Stderr = os.Stderr
	if err := producer.Start(); err != nil {
		panic(err)
	}

	vf := "scale=1280:720:force_original_aspect_ratio=decrease,pad=1280:720:(ow-iw)/2:(oh-ih)/2,fps=30"
	if mode == "nofps" {
		vf = "scale=1280:720:force_original_aspect_ratio=decrease,pad=1280:720:(ow-iw)/2:(oh-ih)/2"
	}
	decArgs := []string{
		"-hide_banner", "-loglevel", "error",
		"-f", "h264",
		"-i", "pipe:0",
	}
	complete := false
	switch mode {
	case "probe", "probe30", "probenofps", "probevsync", "nobuffer", "burst", "dbg", "shim", "shim2":
		decArgs = []string{
			"-hide_banner", "-loglevel", "error",
			"-probesize", "32", "-analyzeduration", "0",
			"-f", "h264",
			"-i", "pipe:0",
		}
		if mode == "probe30" {
			decArgs = []string{
				"-hide_banner", "-loglevel", "error",
				"-probesize", "32", "-analyzeduration", "0",
				"-framerate", "30",
				"-f", "h264",
				"-i", "pipe:0",
			}
		}
		if mode == "probenofps" {
			vf = "scale=1280:720:force_original_aspect_ratio=decrease,pad=1280:720:(ow-iw)/2:(oh-ih)/2"
		}
		if mode == "probevsync" {
			decArgs = []string{
				"-hide_banner", "-loglevel", "error",
				"-probesize", "32", "-analyzeduration", "0",
				"-fps_mode", "passthrough",
				"-f", "h264",
				"-i", "pipe:0",
			}
		}
		if mode == "nobuffer" {
			decArgs = []string{
				"-hide_banner", "-loglevel", "error",
				"-fflags", "nobuffer",
				"-probesize", "32", "-analyzeduration", "0",
				"-f", "h264",
				"-i", "pipe:0",
			}
		}
		if mode == "dbg" {
			decArgs = []string{
				"-hide_banner", "-loglevel", "debug",
				"-probesize", "32", "-analyzeduration", "0",
				"-f", "h264",
				"-i", "pipe:0",
			}
		}
	case "plain":
		decArgs = []string{
			"-hide_banner", "-loglevel", "error",
			"-probesize", "32", "-analyzeduration", "0",
			"-f", "h264",
			"-i", "pipe:0",
			"-map", "0:v:0",
			"-c:v", "rawvideo", "-pix_fmt", "yuyv422",
			"-f", "rawvideo",
			"pipe:1",
		}
		complete = true
	case "demuxonly":
		decArgs = []string{
			"-hide_banner", "-loglevel", "error",
			"-probesize", "32", "-analyzeduration", "0",
			"-f", "h264",
			"-i", "pipe:0",
			"-c", "copy",
			"-f", "h264",
			"pipe:1",
		}
		complete = true
	case "ld":
		decArgs = []string{
			"-hide_banner", "-loglevel", "error",
			"-fflags", "nobuffer", "-flags", "low_delay",
			"-probesize", "32", "-analyzeduration", "0",
			"-framerate", "30",
			"-f", "h264",
			"-i", "pipe:0",
		}
	}
	if !complete {
		decArgs = append(decArgs,
			"-map", "0:v:0",
			"-vf", vf,
			"-c:v", "rawvideo", "-pix_fmt", "yuyv422",
			"-f", "rawvideo",
			"pipe:1",
		)
	}
	dec := exec.Command("ffmpeg", decArgs...)
	decIn, err := dec.StdinPipe()
	if err != nil {
		panic(err)
	}
	decOut, err := dec.StdoutPipe()
	if err != nil {
		panic(err)
	}
	dec.Stderr = os.Stderr
	if len(os.Args) > 2 {
		f, _ := os.Create(os.Args[2])
		dec.Stderr = f
		defer f.Close()
	}
	if err := dec.Start(); err != nil {
		panic(err)
	}

	frameSize := 1280 * 720 * 2
	frameCh := make(chan int)
	go func() {
		buf := new(bytes.Buffer)
		tmp := make([]byte, 64*1024)
		n := 0
		for {
			rd, err := decOut.Read(tmp)
			if rd > 0 {
				buf.Write(tmp[:rd])
				for buf.Len() >= frameSize {
					buf.Next(frameSize)
					n++
					frameCh <- n
				}
			}
			if err != nil {
				close(frameCh)
				return
			}
		}
	}()

	reader, err := h264reader.NewReader(prodOut)
	if err != nil {
		panic(err)
	}

	start := time.Now()
	var buf []byte
	firstWrite := time.Time{}
	nalCount := 0
	writeAll := func() {
		if len(buf) == 0 {
			return
		}
		if _, err := decIn.Write(buf); err != nil {
			fmt.Printf("dec write err: %v\n", err)
		}
		buf = nil
	}
	first := time.Time{}

	shim := mode == "shim" || mode == "shim2"
	shimPeriod := time.Millisecond * 100
	if mode == "shim2" {
		shimPeriod = time.Millisecond * 200
	}
	var shimTick *time.Ticker
	var tickCh <-chan time.Time
	if shim {
		shimTick = time.NewTicker(shimPeriod)
		tickCh = shimTick.C
	}

feed:
	for {
		if shim {
			select {
			case <-tickCh:
				writeAll()
				continue
			default:
			}
		}
		nal, err := reader.NextNAL()
		if err != nil {
			break
		}
		nalCount++
		if nalCount <= 8 {
			fmt.Printf("mode=%s nal#%d type=%d at %v\n", mode, nalCount, nal.Data[0]&0x1f, time.Since(start))
		}
		typ := nal.Data[0] & 0x1f
		if typ >= 1 && typ <= 5 && len(buf) > 0 {
			if !shim {
				writeAll()
				if mode != "fast" {
					time.Sleep(time.Second / 30)
				}
			}
		}
		buf = append(buf, startCode...)
		buf = append(buf, nal.Data...)
		if typ == 5 && firstWrite.IsZero() {
			firstWrite = time.Now()
		}

		if !shim {
			select {
			case n := <-frameCh:
				if n == 1 {
					first = time.Now()
					fmt.Printf("mode=%s first frame after %v (IDR at %v)\n", mode, first.Sub(start), firstWrite.Sub(start))
				}
				if n == 10 {
					fmt.Printf("mode=%s frame 10 at %v\n", mode, time.Since(start))
					break feed
				}
			default:
			}
		}
	}
	if shim {
		shimTick.Stop()
	}
	writeAll()
	if shim {
		// drain remaining frames
		deadline := time.Now().Add(2 * time.Second)
		for n := range frameCh {
			if n == 1 {
				first = time.Now()
				fmt.Printf("mode=%s first frame after %v (IDR at %v)\n", mode, first.Sub(start), firstWrite.Sub(start))
			}
			if n == 10 {
				fmt.Printf("mode=%s frame 10 at %v\n", mode, time.Since(start))
				break
			}
			if time.Now().After(deadline) {
				fmt.Printf("mode=%s timeout waiting for frames\n", mode)
				break
			}
		}
	}
	_ = decIn.Close()
	_ = dec.Process.Kill()
	_, _ = dec.Process.Wait()
	_ = producer.Process.Kill()
	_, _ = producer.Process.Wait()
	fmt.Printf("mode=%s done (total %.1fs)\n", mode, time.Since(start).Seconds())
}
