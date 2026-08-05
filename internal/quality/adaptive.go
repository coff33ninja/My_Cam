// Package quality implements the sustain-first, downgrade-last adaptive
// quality engine (docs/SPEC.md §5/§6, ADR-003). It decides when the source
// stream must step down — or may step back up — based on measured network and
// hardware degradation, walking a caller-supplied ladder of source configs.
// The ladder order encodes the degradation path (bitrate first, then
// resolution/fps steps, per ADR-003). There is no artificial resolution
// ceiling: the ceiling is whatever config the caller selects, up to the
// source's own maximum.
package quality

import (
	"errors"
	"fmt"
	"sort"
	"strings"
	"sync"
	"time"
)

// Step is one entry on the source-quality ladder, ordered high -> low.
type Step struct {
	Width   int
	Height  int
	FPS     int
	Bitrate int // bits/sec; 0 = encoder default
	Label   string
}

// Size is a raw width/height/fps triple, e.g. from a phone capability report.
type Size struct {
	Width  int
	Height int
	FPS    int
}

// Input is one evaluation sample, combining PC-side network stats (from
// WebRTC GetStats), PC-side host load (diag.Sampler), PC-side decode
// throughput (the ring publish rate), and phone-side telemetry
// (control.Telemetry).
type Input struct {
	RTTMS        float64
	LossPct      float64
	JitterMS     float64
	CPUPercent   float64 // PC host busy CPU, 0-100; 0 = unknown
	RAMPercent   float64 // PC host memory in use, 0-100; 0 = unknown
	DecodeFPS    float64 // PC output frames/sec reaching the virtual camera; 0 = unknown
	ThermalState string  // nominal | light | severe | shutdown; "" = unknown
	EncodeFPS    int     // 0 = unknown
	WiFiRSSI     int     // phone WiFi signal in dBm; 0 = unknown
}

// Config tunes thresholds and hysteresis.
type Config struct {
	LossDowngradePct  float64
	LossUpgradePct    float64
	RTTDowngradeMS    float64
	RTTUpgradeMS      float64
	JitterDowngradeMS float64
	JitterUpgradeMS   float64
	CPUDowngradePct   float64 // PC busy-CPU percent that forces a step down; 0 = disabled
	CPUUpgradePct     float64 // busy-CPU percent that blocks recovery; 0 = disabled
	RAMDowngradePct   float64 // PC memory-in-use percent that forces a step down; 0 = disabled
	RAMUpgradePct     float64 // memory-in-use percent that blocks recovery; 0 = disabled
	ThermalDowngrade  string  // "light" | "severe" | "shutdown"; "" = never
	RSSIDowngrade     int     // phone WiFi signal (dBm) at or below which the source steps down; 0 = disabled
	EncodeFPSRatio    float64
	DecodeFPSRatio    float64       // PC output fps must be >= ratio*step.FPS or the source steps down (0 = disabled)
	SustainSamples    int           // consecutive bad samples to step down
	RecoverSamples    int           // consecutive good samples to step up
	Cooldown          time.Duration // minimum time between changes
	DowngradeLockout  time.Duration // upgrades suppressed for this long after a downgrade (anti-flap)
}

// DefaultConfig returns thresholds for a typical LAN/Wi-Fi/5G session.
func DefaultConfig() Config {
	return Config{
		LossDowngradePct:  2.0,
		LossUpgradePct:    0.5,
		RTTDowngradeMS:    400,
		RTTUpgradeMS:      100,
		JitterDowngradeMS: 50,
		JitterUpgradeMS:   20,
		CPUDowngradePct:   95,
		CPUUpgradePct:     85,
		RAMDowngradePct:   95,
		RAMUpgradePct:     85,
		ThermalDowngrade:  "severe",
		RSSIDowngrade:     -80, // weak WiFi signal: step down before loss spikes
		EncodeFPSRatio:    0.8,
		DecodeFPSRatio:    0.7,
		SustainSamples:    5,
		RecoverSamples:    5,
		Cooldown:          3 * time.Second,
		DowngradeLockout:  20 * time.Second,
	}
}

// Action describes what the controller decided.
type Action string

const (
	ActionHold      Action = "hold"
	ActionDowngrade Action = "downgrade"
	ActionUpgrade   Action = "upgrade"
)

// Decision is the outcome of one Evaluate call.
type Decision struct {
	Action Action
	Index  int    // new ladder index when Action != hold
	Reason string // human-readable trigger summary
}

// Controller evaluates samples against a ladder and emits degrade/hold/upgrade
// decisions. Safe for concurrent use.
type Controller struct {
	ladder  []Step
	ceiling int
	cfg     Config

	mu             sync.Mutex
	idx            int
	bad, good      int
	lastChange     time.Time
	noUpgradeUntil time.Time
	now            func() time.Time
}

// NewController builds a controller over ladder (ordered high -> low, so the
// best quality is index 0). ceiling is the best-quality index the session may
// run at (0 = the top of the ladder, i.e. the full source range); it is
// clamped to the ladder. The session starts at the ceiling (sustain-first).
func NewController(ladder []Step, ceiling int, cfg Config) (*Controller, error) {
	if len(ladder) == 0 {
		return nil, errors.New("quality: empty ladder")
	}
	if ceiling < 0 || ceiling >= len(ladder) {
		ceiling = len(ladder) - 1
	}
	return &Controller{
		ladder:  ladder,
		ceiling: ceiling,
		cfg:     cfg,
		idx:     ceiling,
		now:     time.Now,
	}, nil
}

// Current returns the active ladder step.
func (c *Controller) Current() Step {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.ladder[c.idx]
}

// CurrentIndex returns the active ladder index.
func (c *Controller) CurrentIndex() int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.idx
}

// Ceiling returns the best-quality ladder index the controller may climb to.
func (c *Controller) Ceiling() int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.ceiling
}

// Ladder returns a copy of the configured ladder.
func (c *Controller) Ladder() []Step {
	c.mu.Lock()
	defer c.mu.Unlock()
	out := make([]Step, len(c.ladder))
	copy(out, c.ladder)
	return out
}

// SetCeiling changes the best-quality index the controller may climb to.
func (c *Controller) SetCeiling(i int) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if i < 0 || i >= len(c.ladder) {
		i = len(c.ladder) - 1
	}
	c.ceiling = i
	if c.idx < i {
		c.idx = i
	}
}

// Evaluate feeds one sample and returns the decision. A sustained degradation
// (SustainSamples) steps the ladder down (toward lower quality); sustained
// recovery (RecoverSamples) steps back up, never above the ceiling. Both are
// gated by Cooldown. When a downgrade is capability-driven (the encode or
// decode path cannot sustain the step's fps), the ceiling is permanently
// lowered to the new step so the controller settles there instead of
// re-climbing into a step the source or sink has proven it cannot sustain.
func (c *Controller) Evaluate(in Input) Decision {
	c.mu.Lock()
	defer c.mu.Unlock()

	bad, reason, capability := c.degraded(in)
	good := !bad && c.healthy(in)

	switch {
	case bad:
		c.bad++
		c.good = 0
	case good:
		c.good++
		c.bad = 0
	default:
		c.bad, c.good = 0, 0
	}

	now := c.now()
	cooldownOK := c.cfg.Cooldown <= 0 || now.Sub(c.lastChange) >= c.cfg.Cooldown

	if bad && c.bad >= c.cfg.SustainSamples && c.idx < len(c.ladder)-1 && cooldownOK {
		c.idx++
		c.bad, c.good = 0, 0
		c.lastChange = now
		c.noUpgradeUntil = now.Add(c.cfg.DowngradeLockout)
		if capability {
			c.ceiling = c.idx // this step's fps is unattainable; do not retry
			reason += fmt.Sprintf(" | ceiling capped at step %d", c.idx)
		}
		return Decision{Action: ActionDowngrade, Index: c.idx, Reason: reason}
	}
	if good && c.good >= c.cfg.RecoverSamples && c.idx > c.ceiling && cooldownOK &&
		(c.cfg.DowngradeLockout <= 0 || now.After(c.noUpgradeUntil)) {
		c.idx--
		c.bad, c.good = 0, 0
		c.lastChange = now
		return Decision{Action: ActionUpgrade, Index: c.idx, Reason: "conditions recovered"}
	}
	return Decision{Action: ActionHold, Index: c.idx}
}

// degraded reports whether any threshold crossed into "step down" territory.
// The second return is true when the degradation is capability-driven (encode
// or decode fps below target): a source or sink that cannot sustain a step's
// fps will not recover mid-session, so the step is capped off the ladder.
func (c *Controller) degraded(in Input) (bool, string, bool) {
	var reasons []string
	capability := false
	if c.cfg.LossDowngradePct > 0 && in.LossPct > c.cfg.LossDowngradePct {
		reasons = append(reasons, fmt.Sprintf("loss %.1f%%", in.LossPct))
	}
	if c.cfg.RTTDowngradeMS > 0 && in.RTTMS > c.cfg.RTTDowngradeMS {
		reasons = append(reasons, fmt.Sprintf("rtt %.0fms", in.RTTMS))
	}
	if c.cfg.JitterDowngradeMS > 0 && in.JitterMS > c.cfg.JitterDowngradeMS {
		reasons = append(reasons, fmt.Sprintf("jitter %.0fms", in.JitterMS))
	}
	if c.cfg.CPUDowngradePct > 0 && in.CPUPercent >= c.cfg.CPUDowngradePct {
		reasons = append(reasons, fmt.Sprintf("pc cpu %.0f%%", in.CPUPercent))
	}
	if c.cfg.RAMDowngradePct > 0 && in.RAMPercent >= c.cfg.RAMDowngradePct {
		reasons = append(reasons, fmt.Sprintf("pc ram %.0f%%", in.RAMPercent))
	}
	if c.cfg.ThermalDowngrade != "" && in.ThermalState != "" &&
		thermalRank(in.ThermalState) >= thermalRank(c.cfg.ThermalDowngrade) {
		reasons = append(reasons, "thermal "+in.ThermalState)
	}
	if c.cfg.RSSIDowngrade < 0 && in.WiFiRSSI != 0 && in.WiFiRSSI < c.cfg.RSSIDowngrade {
		reasons = append(reasons, fmt.Sprintf("wifi rssi %ddBm", in.WiFiRSSI))
	}
	if c.cfg.EncodeFPSRatio > 0 && in.EncodeFPS > 0 {
		step := c.ladder[c.idx]
		if step.FPS > 0 && float64(in.EncodeFPS) < c.cfg.EncodeFPSRatio*float64(step.FPS) {
			reasons = append(reasons, fmt.Sprintf("encode fps %d < %.0f", in.EncodeFPS, c.cfg.EncodeFPSRatio*float64(step.FPS)))
			capability = true
		}
	}
	if c.cfg.DecodeFPSRatio > 0 && in.DecodeFPS > 0 {
		step := c.ladder[c.idx]
		if step.FPS > 0 && in.DecodeFPS < c.cfg.DecodeFPSRatio*float64(step.FPS) {
			reasons = append(reasons, fmt.Sprintf("pc decode fps %.0f < %.0f", in.DecodeFPS, c.cfg.DecodeFPSRatio*float64(step.FPS)))
			capability = true
		}
	}
	if len(reasons) == 0 {
		return false, "", false
	}
	return true, "degraded: " + strings.Join(reasons, ", "), capability
}

// healthy reports whether every metric is below its recovery threshold.
func (c *Controller) healthy(in Input) bool {
	if c.cfg.LossUpgradePct > 0 && in.LossPct > c.cfg.LossUpgradePct {
		return false
	}
	if c.cfg.RTTUpgradeMS > 0 && in.RTTMS > c.cfg.RTTUpgradeMS {
		return false
	}
	if c.cfg.JitterUpgradeMS > 0 && in.JitterMS > c.cfg.JitterUpgradeMS {
		return false
	}
	if c.cfg.CPUUpgradePct > 0 && in.CPUPercent > c.cfg.CPUUpgradePct {
		return false
	}
	if c.cfg.RAMUpgradePct > 0 && in.RAMPercent > c.cfg.RAMUpgradePct {
		return false
	}
	if c.cfg.ThermalDowngrade != "" && thermalRank(in.ThermalState) >= thermalRank(c.cfg.ThermalDowngrade) {
		return false
	}
	if c.cfg.EncodeFPSRatio > 0 && in.EncodeFPS > 0 {
		step := c.ladder[c.idx]
		if step.FPS > 0 && float64(in.EncodeFPS) < c.cfg.EncodeFPSRatio*float64(step.FPS) {
			return false
		}
	}
	if c.cfg.DecodeFPSRatio > 0 && in.DecodeFPS > 0 {
		step := c.ladder[c.idx]
		if step.FPS > 0 && in.DecodeFPS < c.cfg.DecodeFPSRatio*float64(step.FPS) {
			return false
		}
	}
	return true
}

// thermalRank orders Android thermal states by severity.
func thermalRank(s string) int {
	switch s {
	case "shutdown":
		return 3
	case "severe":
		return 2
	case "light":
		return 1
	default:
		return 0 // nominal or unknown
	}
}

// BuildLadder derives a degradation ladder from the sizes a camera reports.
// Distinct resolutions are sorted by pixel count (desc), and each is doubled
// as a full- and half-bitrate step so degradation is bitrate-first, then
// resolution (ADR-003). Returns nil for empty/invalid input.
func BuildLadder(sizes []Size) []Step {
	type res struct{ w, h, fps int }
	seen := map[res]bool{}
	var list []res
	for _, s := range sizes {
		if s.Width <= 0 || s.Height <= 0 || s.FPS <= 0 {
			continue
		}
		r := res{s.Width, s.Height, s.FPS}
		if seen[r] {
			continue
		}
		seen[r] = true
		list = append(list, r)
	}
	if len(list) == 0 {
		return nil
	}
	sort.Slice(list, func(i, j int) bool {
		ai, aj := list[i].w*list[i].h, list[j].w*list[j].h
		if ai != aj {
			return ai > aj
		}
		return list[i].fps > list[j].fps
	})
	out := make([]Step, 0, 2*len(list))
	for _, r := range list {
		full := bitrateFor(r.w, r.h, r.fps)
		label := fmt.Sprintf("%dx%d@%d", r.w, r.h, r.fps)
		out = append(out,
			Step{Width: r.w, Height: r.h, FPS: r.fps, Bitrate: full, Label: label},
			Step{Width: r.w, Height: r.h, FPS: r.fps, Bitrate: full / 2, Label: label + "/2"},
		)
	}
	return out
}

// bitrateFor estimates a "balanced" bitrate: ~0.1 bits per pixel per frame.
func bitrateFor(w, h, fps int) int {
	b := float64(w) * float64(h) * float64(fps) * 0.1
	if b < 500_000 {
		b = 500_000
	}
	return int(b)
}
