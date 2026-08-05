package diag

import (
	"strings"
	"testing"
)

func TestDecodeTier(t *testing.T) {
	cases := []struct {
		threads int
		want    string
	}{
		{16, "4K capable"},
		{12, "4K capable"},
		{8, "1080p capable"},
		{6, "1080p capable"},
		{4, "720p capable"},
		{1, "720p capable"},
	}
	for _, c := range cases {
		if got := DecodeTier(c.threads); got != c.want {
			t.Errorf("DecodeTier(%d) = %q, want %q", c.threads, got, c.want)
		}
	}
}

func TestVerdict(t *testing.T) {
	okFF := FFmpegInfo{Found: true, Path: `C:\ffmpeg.exe`, Version: "ffmpeg version n7.0"}
	badFF := FFmpegInfo{Found: false, Err: "executable file not found"}
	okV := VCamInfo{OK: true}
	badV := VCamInfo{OK: false, Err: "CreateFileMapping: access denied"}

	if got, issues := verdictFor(okFF, okV, 100, true); got != "pass" || len(issues) != 0 {
		t.Errorf("healthy => verdict %q issues %v, want pass/none", got, issues)
	}
	if got, _ := verdictFor(badFF, okV, 100, true); got != "fail" {
		t.Errorf("missing ffmpeg => verdict %q, want fail", got)
	}
	got, issues := verdictFor(okFF, badV, 0.5, false)
	if got != "warn" {
		t.Errorf("warn conditions => verdict %q, want warn", got)
	}
	if len(issues) != 3 {
		t.Errorf("expected 3 issues (vcam, disk, no NIC), got %d: %v", len(issues), issues)
	}
}

// TestRunPCSmoke runs the real self-test on this host. The pipeline depends
// on ffmpeg being on PATH, so a missing ffmpeg is an assertion failure here.
func TestRunPCSmoke(t *testing.T) {
	rep := RunPC("")
	if rep.OS != "windows" {
		t.Errorf("expected windows, got %q", rep.OS)
	}
	if rep.CPU.Threads < 1 {
		t.Errorf("cpu threads %d", rep.CPU.Threads)
	}
	if rep.RAM.TotalGB < 1 {
		t.Errorf("ram total %.1f GB", rep.RAM.TotalGB)
	}
	if !rep.FFmpeg.Found {
		t.Errorf("ffmpeg must be on PATH for the pipeline: %s", rep.FFmpeg.Err)
	}
	if len(rep.NICs) == 0 {
		t.Errorf("expected at least one NIC")
	}
	if rep.Verdict != "pass" && rep.Verdict != "warn" {
		t.Errorf("unexpected verdict %q", rep.Verdict)
	}
	if !strings.Contains(rep.DecodeTier, "capable") {
		t.Errorf("unexpected decode tier %q", rep.DecodeTier)
	}
}
