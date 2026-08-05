package control

// CapabilityReport is the phone->PC capability_report message. Probed from
// Camera2 characteristics + MediaCodec, never marketing specs (SPEC §7.1).
type CapabilityReport struct {
	Device  Device   `json:"device"`
	Cameras []Camera `json:"cameras"`
}

// Device identifies the phone.
type Device struct {
	Manufacturer string `json:"manufacturer"`
	Model        string `json:"model"`
	Android      string `json:"android"`
	Fingerprint  string `json:"fingerprint"`
}

// Camera describes one physical camera on the device.
type Camera struct {
	ID            string   `json:"id"`
	Facing        string   `json:"facing"` // front | rear | external
	Sizes         [][3]int `json:"sizes"`  // [width, height, fps]
	Encoders      []string `json:"encoders"`
	HardwareLevel string   `json:"hardware_level"`
	Capabilities  []string `json:"capabilities"`
	Quirks        []string `json:"quirks"`
}

// Telemetry is the periodic phone->PC telemetry message (SPEC §5).
type Telemetry struct {
	Battery       int     `json:"battery,omitempty"`     // percent
	Temperature   float64 `json:"temperature,omitempty"` // degrees C
	WiFiRSSI      int     `json:"wifi_rssi,omitempty"`   // dBm
	EncodeFPS     int     `json:"encode_fps,omitempty"`
	EncodeBitrate int64   `json:"encode_bitrate,omitempty"` // bits/sec
	ThermalState  string  `json:"thermal_state,omitempty"`  // nomial | light | severe | shutdown
}

// ProbeResult records the outcome of one settings probe attempt (SPEC §7.4).
type ProbeResult struct {
	CameraID      string `json:"camera_id,omitempty"`
	Width         int    `json:"width,omitempty"`
	Height        int    `json:"height,omitempty"`
	FPS           int    `json:"fps,omitempty"`
	Codec         string `json:"codec,omitempty"`
	Bitrate       int64  `json:"bitrate,omitempty"`
	Stabilization bool   `json:"stabilization,omitempty"`
	HDR           bool   `json:"hdr,omitempty"`
	FocusMode     string `json:"focus_mode,omitempty"`
	ExposureMode  string `json:"exposure_mode,omitempty"`
	OK            bool   `json:"ok"`
	LatencyMS     int    `json:"latency_ms,omitempty"`
	Frames        int    `json:"frames,omitempty"` // observed frames over the probe window
	Dropped       int    `json:"dropped,omitempty"`
	Err           string `json:"err,omitempty"`
}
