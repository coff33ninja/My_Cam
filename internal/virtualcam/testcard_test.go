package virtualcam

import (
	"testing"
	"time"
)

// fixedNow gives a deterministic sweep position (frac=0, sweep at x=0).
var fixedNow = time.Unix(0, 0)

func fillBuf(t *testing.T, c Caption, qr [][]bool) ([]byte, *TestCard) {
	t.Helper()
	tc := NewTestCard(1280, 720)
	buf := make([]byte, 1280*720*2)
	tc.Fill(buf, c, qr, fixedNow)
	return buf, tc
}

func yuy2At(buf []byte, stride, x, y int) (y0, u, v uint8) {
	i := y*stride + x*2
	return buf[i], buf[i+1], buf[i+3]
}

func TestTestCardBackground(t *testing.T) {
	buf, _ := fillBuf(t, Caption{}, nil)
	// Corner well away from bars, sweep, text, and QR.
	for _, p := range [][2]int{{0, 300}, {1280 - 2, 300}, {640, 500}} {
		y, u, v := yuy2At(buf, 2560, p[0], p[1])
		if y != 16 || u != 128 || v != 128 {
			t.Errorf("background @%v = YCbCr(%d,%d,%d), want (16,128,128)", p, y, u, v)
		}
	}
}

func TestTestCardBars(t *testing.T) {
	buf, _ := fillBuf(t, Caption{}, nil)
	want := []uint8{180, 162, 131, 112, 84, 65, 35}
	probeY := 600 + 120/2 // barsY(600) + barH/2
	for i, w := range want {
		x := int((float64(i) + 0.5) * float64(1280) / float64(7))
		x -= x % 2 // keep even for YUY2
		y, _, _ := yuy2At(buf, 2560, x, probeY)
		if y != w {
			t.Errorf("bar %d: Y at x=%d = %d, want %d", i, x, y, w)
		}
	}
}

func TestTestCardSweepMoves(t *testing.T) {
	tc := NewTestCard(1280, 720)
	bufA := make([]byte, 1280*720*2)
	bufB := make([]byte, 1280*720*2)
	tc.Fill(bufA, Caption{}, nil, fixedNow)                              // frac=0 -> x≈0
	tc.Fill(bufB, Caption{}, nil, fixedNow.Add(1000*time.Millisecond))   // frac=0.5 -> x≈639
	y, _, _ := yuy2At(bufB, 2560, 640, 601)
	if y != 255 {
		t.Errorf("sweep at t+1s @(640,601) = Y %d, want 255", y)
	}
	// At t=0 the sweep is at x=0, so (640,601) must be the underlying bar.
	y, _, _ = yuy2At(bufA, 2560, 640, 601)
	if y == 255 {
		t.Errorf("sweep present at x=640 at t=0, want bar color")
	}
}

func TestTestCardTextRendered(t *testing.T) {
	buf, _ := fillBuf(t, Caption{Title: "MyCam Camera", Status: "No camera connected"}, nil)
	// Title starts at margin(40), y=20, scale 3; 'M' top-left pixel is set.
	y, u, v := yuy2At(buf, 2560, 40, 20)
	if y != 235 || u != 128 || v != 128 {
		t.Errorf("title pixel @(40,20) = YCbCr(%d,%d,%d), want (235,128,128)", y, u, v)
	}
}

func TestTestCardQR(t *testing.T) {
	qr := make([][]bool, 21)
	for i := range qr {
		qr[i] = make([]bool, 21)
	}
	qr[10][10] = true
	buf, _ := fillBuf(t, Caption{URI: "mycam://pair?v=1"}, qr)

	// Box geometry mirrors drawQR: box=(21+8)*6=174, x0=1280-174-40=1066.
	x0, y0 := 1280-174-40, (600-174)/2
	// Module (10,10) -> pixel (x0+14*6, y0+14*6) should be black.
	px, py := x0+84, y0+84
	y, _, _ := yuy2At(buf, 2560, px, py)
	if y != 0 {
		t.Errorf("QR module pixel @(%d,%d) = Y %d, want 0", px, py, y)
	}
	// Quiet zone pixel should be white.
	y, _, _ = yuy2At(buf, 2560, x0+2, y0+2)
	if y != 240 {
		t.Errorf("QR quiet zone @(%d,%d) = Y %d, want 240", x0+2, y0+2, y)
	}
}

func TestDrawTextAdvancesY(t *testing.T) {
	tc := NewTestCard(320, 240)
	buf := make([]byte, 320*240*2)
	next := drawText(buf, tc.stride, 8, 8, "Hi", 1, 200, 128, 128)
	if next != 8+8 {
		t.Errorf("drawText returned y=%d, want %d", next, 8+8)
	}
}

func TestNewTestCardGeometry(t *testing.T) {
	tc := NewTestCard(640, 480)
	if tc.width != 640 || tc.height != 480 || tc.stride != 1280 {
		t.Errorf("geometry = %dx%d stride %d", tc.width, tc.height, tc.stride)
	}
}
