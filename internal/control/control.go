// Package control defines the JSON messages exchanged over the WebRTC data
// channel between the phone and the PC. Contract lives in docs/SPEC.md §5.
package control

import (
	"encoding/json"
	"time"
)

// Msg is the envelope for every data-channel message. Exactly one payload
// field is set, selected by Type.
type Msg struct {
	Type        string             `json:"type"`
	ID          string             `json:"id,omitempty"`           // optional request id for correlation
	Params      json.RawMessage    `json:"params,omitempty"`       // set_* commands
	Report      *CapabilityReport  `json:"report,omitempty"`       // capability_report
	Telemetry   *Telemetry         `json:"telemetry,omitempty"`    // telemetry
	Event       string             `json:"event,omitempty"`        // stream_event: started|stopped|error|throttled
	Reason      string             `json:"reason,omitempty"`       // error detail
	Probe       *ProbeResult       `json:"probe,omitempty"`        // probe_result
	CheckResult *SystemCheckResult `json:"check_result,omitempty"` // system_check_result
	TS          int64              `json:"ts,omitempty"`           // unix ms
}

// Direction constants.
const (
	DirectionPhoneToPC = "phone->pc"
	DirectionPCToPhone = "pc->phone"
)

// Msg types.
const (
	TypeCapabilityReport  = "capability_report"
	TypeSetSource         = "set_source"
	TypeSetTorch          = "set_torch"
	TypeSetQuality        = "set_quality"
	TypeSetZoom           = "set_zoom"
	TypeSetAudio          = "set_audio"
	TypeTelemetry         = "telemetry"
	TypeStreamEvent       = "stream_event"
	TypeProbeResult       = "probe_result"
	TypePing              = "ping"
	TypePong              = "pong"
	TypeSystemCheck       = "system_check"
	TypeSystemCheckResult = "system_check_result"
	TypeError             = "error"
)

// Stream events.
const (
	EventStarted   = "started"
	EventStopped   = "stopped"
	EventError     = "error"
	EventThrottled = "throttled"
)

// Command params.

// SetSource selects which camera is active.
type SetSource struct {
	Source string `json:"source"` // front | rear | off
}

// SetTorch toggles the flash/torch.
type SetTorch struct {
	On bool `json:"on"`
}

// SetQuality caps the encode pipeline. Bitrate is bits/sec, 0 = encoder default.
type SetQuality struct {
	Width   int `json:"width,omitempty"`
	Height  int `json:"height,omitempty"`
	FPS     int `json:"fps,omitempty"`
	Bitrate int `json:"bitrate,omitempty"`
}

// SetZoom sets the digital zoom factor.
type SetZoom struct {
	Zoom float64 `json:"zoom"`
}

// SetAudio toggles the mic stream.
type SetAudio struct {
	On bool `json:"on"`
}

// SystemCheck asks the phone to run a short encode probe (SPEC §5 handshake).
// The PC uses the reply to verify the E2E link and measure phone throughput.
type SystemCheck struct {
	Width   int `json:"width,omitempty"`
	Height  int `json:"height,omitempty"`
	FPS     int `json:"fps,omitempty"`
	Samples int `json:"samples,omitempty"` // frames to encode for the probe
}

// SystemCheckResult is the phone's reply: measured encode throughput plus the
// timestamp the phone started the probe, so the PC can compute round-trip time.
type SystemCheckResult struct {
	OK        bool    `json:"ok"`
	EncodeFPS float64 `json:"encode_fps,omitempty"`
	Bitrate   int64   `json:"bitrate,omitempty"`
	Codec     string  `json:"codec,omitempty"`
	Errors    string  `json:"errors,omitempty"`
	StartedMS int64   `json:"started_ms,omitempty"`
}

// Timestamp returns the message timestamp in unix ms, defaulting to now.
func (m *Msg) Timestamp() int64 {
	if m.TS != 0 {
		return m.TS
	}
	return time.Now().UnixMilli()
}
