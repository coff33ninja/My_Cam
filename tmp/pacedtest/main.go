package main

// Reproduces the server-side decode chain (decode.go ffmpeg1) fed with
// real-time paced NALs exactly like the sender emits them, to isolate the
// first-frame delay seen live.

import (
	"bytes"
	"fmt"
	"os"
	"os/exec"
	"strconv"
	"sync/atomic"
	"time"

	"github.com/pion/webrtc/v4/pkg/media/h264reader"
)

var startCode = []byte{0x00, 0x00, 0x00, 0x01}

func main() {
	mode := "withfps"
	if len(os.Args) > 1 {
		mode = os.Args[1]
	}
	paceMs := 0
	if len(os.Args) > 2 {
		paceMs, _ = strconv.Atoi(os.Args[2])
	}
	shimMs := 0
	if len(os.Args) > 3 {
		shimMs, _ = strconv.Atoi(os.Args[3])
	}
	runSecs := 8
	if len(os.Args) > 5 {
		if v, err := strconv.Atoi(os.Args[5]); err == nil {
			runSecs = v
		}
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
		if mode == "dbg" || mode == "shimdbg" {
			decArgs = []string{
				"-hide_banner", "-loglevel", "debug",
				"-probesize", "32", "-analyzeduration", "0",
				"-f", "h264",
				"-i", "pipe:0",
			}
		}
		if mode == "shim1" {
			decArgs = []string{
				"-hide_banner", "-loglevel", "error",
				"-probesize", "32", "-analyzeduration", "0",
				"-threads", "1",
				"-f", "h264",
				"-i", "pipe:0",
			}
		}
		if mode == "shim1q" {
			decArgs = []string{
				"-hide_banner", "-loglevel", "error",
				"-probesize", "32", "-analyzeduration", "0",
				"-threads", "1", "-thread_queue_size", "1",
				"-f", "h264",
				"-i", "pipe:0",
			}
		}
		if mode == "shimts" {
			decArgs = []string{
				"-hide_banner", "-loglevel", "error",
				"-probesize", "32", "-analyzeduration", "0",
				"-debug", "ts",
				"-f", "h264",
				"-i", "pipe:0",
			}
		}
		if mode == "shimrep" {
			decArgs = []string{
				"-hide_banner", "-report",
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
	if mode == "shimrep" {
		dec.Env = append(os.Environ(), "FFREPORT=file=E:\\SCRIPTS\\Servers\\My_Cam\\data\\shimrep.log:level=info")
	}
	decIn, err := dec.StdinPipe()
	if err != nil {
		panic(err)
	}
	decOut, err := dec.StdoutPipe()
	if err != nil {
		panic(err)
	}
	dec.Stderr = os.Stderr
	if len(os.Args) > 4 {
		f, _ := os.Create(os.Args[4])
		dec.Stderr = f
		defer f.Close()
	}
	if err := dec.Start(); err != nil {
		panic(err)
	}
	if mode == "shimrep" {
		dec.Env = append(os.Environ(), "FFREPORT=file=E:\\SCRIPTS\\Servers\\My_Cam\\data\\shimrep.log:level=info")
	}

	frameSize := 1280 * 720 * 2
	var startNano = time.Now().UnixNano()
	var firstWriteNano atomic.Int64
	reported := make(chan struct{})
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
					if n == 1 {
						fw := time.Duration(firstWriteNano.Load())
						fmt.Printf("mode=%s first frame after %v (IDR at %v)\n", mode, time.Duration(time.Now().UnixNano()-startNano), fw)
						close(reported)
					}
					if n == 10 {
						fmt.Printf("mode=%s frame 10 at %v\n", mode, time.Duration(time.Now().UnixNano()-startNano))
					}
				}
			}
			if err != nil {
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

	shim := mode == "shim" || mode == "shim2" || mode == "shimdbg" || mode == "shim1" || mode == "shim1q" || mode == "shimts" || mode == "shimrep"
	shimPeriod := time.Millisecond * 100
	if mode == "shim2" {
		shimPeriod = time.Millisecond * 200
	}
	if shimMs > 0 {
		shimPeriod = time.Duration(shimMs) * time.Millisecond
	}
	var shimTick *time.Ticker
	if shim {
		shimTick = time.NewTicker(shimPeriod)
		defer shimTick.Stop()
	}
	var dumpFile *os.File
	dumpDone := false
	if shim {
		dumpFile, _ = os.Create("E:\\SCRIPTS\\Servers\\My_Cam\\data\\harness.nals.bin")
		defer dumpFile.Close()
	}

	finishAt := time.Now().Add(time.Duration(runSecs) * time.Second)
	for {
		if shim {
			select {
			case <-shimTick.C:
				writeAll()
				continue
			default:
			}
		}
		if time.Now().After(finishAt) {
			break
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
			if paceMs > 0 {
				time.Sleep(time.Duration(paceMs) * time.Millisecond)
			}
		}
		buf = append(buf, startCode...)
		buf = append(buf, nal.Data...)
		if dumpFile != nil && !dumpDone && len(buf) >= 8000 {
			dumpFile.Write(buf)
			dumpDone = true
		}
		if typ == 5 && firstWrite.IsZero() {
			firstWrite = time.Now()
			firstWriteNano.Store(firstWrite.UnixNano() - start.UnixNano())
		}
	}
	writeAll()
	select {
	case <-reported:
	case <-time.After(10 * time.Second):
		fmt.Printf("mode=%s NO FIRST FRAME within 10s of input end\n", mode)
	}
	_ = decIn.Close()
	_ = dec.Process.Kill()
	_, _ = dec.Process.Wait()
	_ = producer.Process.Kill()
	_, _ = producer.Process.Wait()
	fmt.Printf("mode=%s done (total %.1fs)\n", mode, time.Since(start).Seconds())
}
