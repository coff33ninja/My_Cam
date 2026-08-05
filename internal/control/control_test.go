package control

import (
	"encoding/json"
	"testing"
)

func TestSystemCheckRequestRoundTrip(t *testing.T) {
	req := SystemCheck{Width: 1920, Height: 1080, FPS: 30, Samples: 60}
	params, err := json.Marshal(req)
	if err != nil {
		t.Fatal(err)
	}
	raw, err := json.Marshal(Msg{Type: TypeSystemCheck, Params: params, TS: 1})
	if err != nil {
		t.Fatal(err)
	}
	parsed, err := Parse(raw)
	if err != nil {
		t.Fatal(err)
	}
	if parsed.Type != TypeSystemCheck {
		t.Fatalf("type = %q, want %q", parsed.Type, TypeSystemCheck)
	}
	var got SystemCheck
	if err := parsed.ParamsTo(&got); err != nil {
		t.Fatal(err)
	}
	if got != req {
		t.Fatalf("params round-trip = %+v, want %+v", got, req)
	}
}

func TestSystemCheckResultRoundTrip(t *testing.T) {
	res := &SystemCheckResult{OK: true, EncodeFPS: 29.7, Bitrate: 4200000, Codec: "h264", StartedMS: 1234}
	raw, err := json.Marshal(Msg{Type: TypeSystemCheckResult, CheckResult: res, TS: 1235})
	if err != nil {
		t.Fatal(err)
	}
	parsed, err := Parse(raw)
	if err != nil {
		t.Fatal(err)
	}
	if parsed.CheckResult == nil {
		t.Fatal("check_result missing after parse")
	}
	if parsed.CheckResult.EncodeFPS != 29.7 || parsed.CheckResult.Bitrate != 4200000 || parsed.CheckResult.StartedMS != 1234 {
		t.Fatalf("check_result round-trip = %+v", parsed.CheckResult)
	}
	if parsed.Type != TypeSystemCheckResult {
		t.Fatalf("type = %q, want %q", parsed.Type, TypeSystemCheckResult)
	}
}

func TestSystemCheckResultWithErrors(t *testing.T) {
	res := &SystemCheckResult{OK: false, Errors: "ffmpeg: exit status 1", StartedMS: 1}
	raw, err := json.Marshal(Msg{Type: TypeSystemCheckResult, CheckResult: res, TS: 2})
	if err != nil {
		t.Fatal(err)
	}
	parsed, err := Parse(raw)
	if err != nil {
		t.Fatal(err)
	}
	if parsed.CheckResult == nil || parsed.CheckResult.OK || parsed.CheckResult.Errors == "" {
		t.Fatalf("error result round-trip = %+v", parsed.CheckResult)
	}
}
