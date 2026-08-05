package quality

import (
	"testing"
	"time"
)

var testLadder = []Step{
	{3840, 2160, 30, 24000000, "4K30"},
	{1920, 1080, 30, 8000000, "1080p30"},
	{1280, 720, 30, 4000000, "720p30"},
}

func healthy() Input {
	return Input{RTTMS: 10, LossPct: 0, JitterMS: 5, ThermalState: "nominal", EncodeFPS: 30}
}

func sickLoss() Input {
	return Input{RTTMS: 10, LossPct: 8, JitterMS: 5, ThermalState: "nominal", EncodeFPS: 30}
}

// newTest returns a controller whose default config uses immediate changes
// (zero cooldown and no downgrade lockout) so sustain counting is the only gate.
func newTest(ladder []Step, ceiling int) *Controller {
	cfg := DefaultConfig()
	cfg.Cooldown = 0
	cfg.DowngradeLockout = 0
	c, err := NewController(ladder, ceiling, cfg)
	if err != nil {
		panic(err)
	}
	return c
}

func TestHoldAtCeilingWhileHealthy(t *testing.T) {
	c := newTest(testLadder, 0) // ceiling = 4K
	for i := 0; i < 100; i++ {
		if d := c.Evaluate(healthy()); d.Action != ActionHold {
			t.Fatalf("sample %d: action=%s want hold (reason %q)", i, d.Action, d.Reason)
		}
	}
	if c.CurrentIndex() != 0 {
		t.Fatalf("CurrentIndex=%d want 0", c.CurrentIndex())
	}
}

func TestDowngradeAfterSustainedLoss(t *testing.T) {
	c := newTest(testLadder, 0)
	for i := 0; i < 4; i++ { // one short of sustain
		c.Evaluate(sickLoss())
	}
	if c.CurrentIndex() != 0 {
		t.Fatalf("downgraded too early: CurrentIndex=%d want 0", c.CurrentIndex())
	}
	d := c.Evaluate(sickLoss()) // 5th bad sample
	if d.Action != ActionDowngrade {
		t.Fatalf("action=%s want downgrade (reason %q)", d.Action, d.Reason)
	}
	if d.Index != 1 || c.CurrentIndex() != 1 {
		t.Fatalf("Index=%d CurrentIndex=%d want 1", d.Index, c.CurrentIndex())
	}
}

func TestNoDowngradeOnTransientBlip(t *testing.T) {
	c := newTest(testLadder, 0)
	c.Evaluate(sickLoss()) // one bad sample
	for i := 0; i < 20; i++ {
		c.Evaluate(healthy())
	}
	if c.CurrentIndex() != 0 {
		t.Fatalf("transient blip caused downgrade: CurrentIndex=%d want 0", c.CurrentIndex())
	}
}

func TestRecoveryUpgradeNotAboveCeiling(t *testing.T) {
	c := newTest(testLadder, 1) // ceiling = 1080p
	for i := 0; i < 5; i++ {
		c.Evaluate(sickLoss())
	}
	if c.CurrentIndex() != 2 {
		t.Fatalf("after degrade CurrentIndex=%d want 2", c.CurrentIndex())
	}
	for i := 0; i < 5; i++ {
		d := c.Evaluate(healthy())
		if i < 4 && d.Action != ActionHold {
			t.Fatalf("upgraded too early on sample %d: %s", i, d.Action)
		}
	}
	if c.CurrentIndex() != 1 {
		t.Fatalf("after recover CurrentIndex=%d want 1", c.CurrentIndex())
	}
	for i := 0; i < 20; i++ { // must never climb above ceiling
		if d := c.Evaluate(healthy()); d.Action == ActionUpgrade {
			t.Fatalf("upgraded above ceiling: %d", d.Index)
		}
	}
	if c.CurrentIndex() != 1 {
		t.Fatalf("climbed above ceiling: CurrentIndex=%d want 1", c.CurrentIndex())
	}
}

func TestThermalSevereDowngrade(t *testing.T) {
	c := newTest(testLadder, 0)
	in := healthy()
	in.ThermalState = "severe"
	for i := 0; i < 5; i++ {
		c.Evaluate(in)
	}
	if c.CurrentIndex() != 1 {
		t.Fatalf("thermal severe did not downgrade: CurrentIndex=%d want 1", c.CurrentIndex())
	}
}

func TestThermalLightDoesNotDowngrade(t *testing.T) {
	c := newTest(testLadder, 0)
	in := healthy()
	in.ThermalState = "light"
	for i := 0; i < 20; i++ {
		c.Evaluate(in)
	}
	if c.CurrentIndex() != 0 {
		t.Fatalf("thermal light downgraded: CurrentIndex=%d want 0", c.CurrentIndex())
	}
}

func TestBitrateFirstLadderOrdering(t *testing.T) {
	ladder := []Step{
		{3840, 2160, 30, 24000000, "4K@24M"},
		{3840, 2160, 30, 12000000, "4K@12M"},
		{1920, 1080, 30, 8000000, "1080p@8M"},
		{1280, 720, 30, 4000000, "720p@4M"},
	}
	c := newTest(ladder, 0)
	for step := 1; step <= 3; step++ {
		for i := 0; i < 5; i++ {
			c.Evaluate(sickLoss())
		}
		if c.CurrentIndex() != step {
			t.Fatalf("after step %d CurrentIndex=%d want %d", step, c.CurrentIndex(), step)
		}
	}
	for i := 0; i < 10; i++ { // floor: cannot go below last step
		c.Evaluate(sickLoss())
	}
	if c.CurrentIndex() != 3 {
		t.Fatalf("floor not honored: CurrentIndex=%d want 3", c.CurrentIndex())
	}
}

func TestEncodeFPSCollapseDowngrade(t *testing.T) {
	c := newTest(testLadder, 0)
	in := healthy()
	in.EncodeFPS = 10 // target 30, threshold 0.8*30 = 24
	for i := 0; i < 5; i++ {
		c.Evaluate(in)
	}
	if c.CurrentIndex() != 1 {
		t.Fatalf("encode fps collapse did not downgrade: CurrentIndex=%d want 1", c.CurrentIndex())
	}
}

func TestCPUPeakDowngrade(t *testing.T) {
	c := newTest(testLadder, 0)
	in := healthy()
	in.CPUPercent = 98 // default downgrade >= 95
	for i := 0; i < 5; i++ {
		c.Evaluate(in)
	}
	if c.CurrentIndex() != 1 {
		t.Fatalf("cpu peak did not downgrade: CurrentIndex=%d want 1", c.CurrentIndex())
	}
}

func TestRAMPeakDowngrade(t *testing.T) {
	c := newTest(testLadder, 0)
	in := healthy()
	in.RAMPercent = 99 // default downgrade >= 95
	for i := 0; i < 5; i++ {
		c.Evaluate(in)
	}
	if c.CurrentIndex() != 1 {
		t.Fatalf("ram peak did not downgrade: CurrentIndex=%d want 1", c.CurrentIndex())
	}
}

func TestCPULoadBlocksRecovery(t *testing.T) {
	c := newTest(testLadder, 0)
	// Degrade via packet loss first.
	for i := 0; i < 5; i++ {
		c.Evaluate(sickLoss())
	}
	if c.CurrentIndex() != 1 {
		t.Fatalf("loss did not downgrade: CurrentIndex=%d want 1", c.CurrentIndex())
	}
	// Loss clears but CPU is between the upgrade (85) and downgrade (95)
	// thresholds: degraded=false, healthy=false -> must hold, not recover.
	in := healthy()
	in.CPUPercent = 90
	for i := 0; i < 20; i++ {
		if d := c.Evaluate(in); d.Action != ActionHold {
			t.Fatalf("recovered while cpu busy: %s (reason %q)", d.Action, d.Reason)
		}
	}
	if c.CurrentIndex() != 1 {
		t.Fatalf("CurrentIndex=%d want 1", c.CurrentIndex())
	}
	// Only once load drops below the upgrade threshold does recovery begin.
	recovered := healthy()
	for i := 0; i < 5; i++ {
		c.Evaluate(recovered)
	}
	if c.CurrentIndex() != 0 {
		t.Fatalf("did not recover after load dropped: CurrentIndex=%d want 0", c.CurrentIndex())
	}
}

func TestLoadBelowThresholdHolds(t *testing.T) {
	c := newTest(testLadder, 0)
	in := healthy()
	in.CPUPercent = 50 // well under downgrade(95) and upgrade(85)
	in.RAMPercent = 60
	for i := 0; i < 20; i++ {
		if d := c.Evaluate(in); d.Action != ActionHold {
			t.Fatalf("healthy host load caused %s (reason %q)", d.Action, d.Reason)
		}
	}
	if c.CurrentIndex() != 0 {
		t.Fatalf("CurrentIndex=%d want 0", c.CurrentIndex())
	}
}

func TestZeroLoadDisablesCPUAndRAMChecks(t *testing.T) {
	c := newTest(testLadder, 0)
	c.cfg.CPUDowngradePct = 0
	c.cfg.CPUUpgradePct = 0
	c.cfg.RAMDowngradePct = 0
	c.cfg.RAMUpgradePct = 0
	in := healthy()
	in.CPUPercent = 100
	in.RAMPercent = 100
	for i := 0; i < 10; i++ {
		if d := c.Evaluate(in); d.Action != ActionHold {
			t.Fatalf("disabled cpu/ram checks degraded: %s (reason %q)", d.Action, d.Reason)
		}
	}
	if c.CurrentIndex() != 0 {
		t.Fatalf("CurrentIndex=%d want 0", c.CurrentIndex())
	}
}

func TestHysteresisBandNoFlap(t *testing.T) {
	c := newTest(testLadder, 0)
	in := healthy()
	in.LossPct = 1.2 // between upgrade(0.5) and downgrade(2.0)
	for i := 0; i < 100; i++ {
		if d := c.Evaluate(in); d.Action != ActionHold {
			t.Fatalf("hysteresis band flapped on sample %d: %s", i, d.Action)
		}
	}
	if c.CurrentIndex() != 0 {
		t.Fatalf("hysteresis band changed state: CurrentIndex=%d want 0", c.CurrentIndex())
	}
}

func TestCooldownGatesChanges(t *testing.T) {
	c := newTest(testLadder, 0)
	c.cfg.Cooldown = time.Second
	t0 := time.Unix(0, 0)
	c.now = func() time.Time { return t0 }

	for i := 0; i < 5; i++ {
		c.Evaluate(sickLoss()) // first downgrade at t0
	}
	if c.CurrentIndex() != 1 {
		t.Fatalf("first downgrade blocked: CurrentIndex=%d want 1", c.CurrentIndex())
	}
	for i := 0; i < 10; i++ {
		c.Evaluate(sickLoss()) // still at t0, inside cooldown
	}
	if c.CurrentIndex() != 1 {
		t.Fatalf("cooldown not honored: CurrentIndex=%d want 1", c.CurrentIndex())
	}
	c.now = func() time.Time { return t0.Add(2 * time.Second) }
	for i := 0; i < 5; i++ {
		c.Evaluate(sickLoss())
	}
	if c.CurrentIndex() != 2 {
		t.Fatalf("change after cooldown blocked: CurrentIndex=%d want 2", c.CurrentIndex())
	}
}

func TestDowngradeLockoutSuppressesRecovery(t *testing.T) {
	cfg := DefaultConfig()
	cfg.Cooldown = 0
	cfg.DowngradeLockout = 20 * time.Second
	t0 := time.Unix(0, 0)
	c, err := NewController(testLadder, 0, cfg)
	if err != nil {
		t.Fatal(err)
	}
	c.now = func() time.Time { return t0 }

	for i := 0; i < 5; i++ {
		c.Evaluate(sickLoss())
	}
	if c.CurrentIndex() != 1 {
		t.Fatalf("loss did not downgrade: CurrentIndex=%d want 1", c.CurrentIndex())
	}
	// Conditions recovered, but the lockout keeps us pinned at the lower step.
	for i := 0; i < 5; i++ {
		if d := c.Evaluate(healthy()); d.Action == ActionUpgrade {
			t.Fatalf("upgraded during lockout on sample %d: %s", i, d.Reason)
		}
	}
	if c.CurrentIndex() != 1 {
		t.Fatalf("lockout not honored: CurrentIndex=%d want 1", c.CurrentIndex())
	}
	// After the lockout window, recovery is allowed again.
	c.now = func() time.Time { return t0.Add(21 * time.Second) }
	for i := 0; i < 5; i++ {
		c.Evaluate(healthy())
	}
	if c.CurrentIndex() != 0 {
		t.Fatalf("did not recover after lockout: CurrentIndex=%d want 0", c.CurrentIndex())
	}
}

func TestDecodeFPSLagDowngradeAndBlocksRecovery(t *testing.T) {
	c := newTest(testLadder, 0)
	in := healthy()
	in.DecodeFPS = 15 // target 30, threshold 0.7*30 = 21
	for i := 0; i < 5; i++ {
		c.Evaluate(in)
	}
	if c.CurrentIndex() != 1 {
		t.Fatalf("decode fps lag did not downgrade: CurrentIndex=%d want 1", c.CurrentIndex())
	}
	// A sustained lag at 1080p30 too (still 15 < 21) must keep stepping down —
	// decode lag is a hard pin, not a one-shot blip.
	for i := 0; i < 5; i++ {
		c.Evaluate(in)
	}
	if c.CurrentIndex() != 2 {
		t.Fatalf("decode lag should keep stepping down: CurrentIndex=%d want 2", c.CurrentIndex())
	}
	// Capability-driven downgrades permanently lower the ceiling: decode was
	// proven incapable of 4K30 and 1080p30, so once decode sustains 720p the
	// controller must settle there instead of re-climbing into steps it failed.
	if c.Ceiling() != 2 {
		t.Fatalf("decode lag should cap the ceiling: Ceiling=%d want 2", c.Ceiling())
	}
	rec := healthy()
	rec.DecodeFPS = 30
	for i := 0; i < 5; i++ {
		c.Evaluate(rec)
	}
	if c.CurrentIndex() != 2 {
		t.Fatalf("recovery must not re-climb above the cap: CurrentIndex=%d want 2", c.CurrentIndex())
	}
}

func TestLossDowngradeDoesNotCapCeiling(t *testing.T) {
	c := newTest(testLadder, 0)
	for i := 0; i < 5; i++ {
		c.Evaluate(sickLoss())
	}
	if c.CurrentIndex() != 1 {
		t.Fatalf("loss did not downgrade: CurrentIndex=%d want 1", c.CurrentIndex())
	}
	if c.Ceiling() != 0 {
		t.Fatalf("network downgrade must not cap the ceiling: Ceiling=%d want 0", c.Ceiling())
	}
	// Network recovers -> re-upgrade to 4K is allowed.
	for i := 0; i < 5; i++ {
		c.Evaluate(healthy())
	}
	if c.CurrentIndex() != 0 {
		t.Fatalf("loss recovery should climb back: CurrentIndex=%d want 0", c.CurrentIndex())
	}
}

func TestRSSIDowngradeIsNetworkNotCapability(t *testing.T) {
	c := newTest(testLadder, 0)
	in := healthy()
	in.WiFiRSSI = -90 // well below the -80 floor
	for i := 0; i < 5; i++ {
		c.Evaluate(in)
	}
	if c.CurrentIndex() != 1 {
		t.Fatalf("weak signal did not downgrade: CurrentIndex=%d want 1", c.CurrentIndex())
	}
	if c.Ceiling() != 0 {
		t.Fatalf("weak signal is network, must not cap ceiling: Ceiling=%d want 0", c.Ceiling())
	}
	// Signal improves -> recovery to 4K is allowed.
	for i := 0; i < 5; i++ {
		c.Evaluate(healthy())
	}
	if c.CurrentIndex() != 0 {
		t.Fatalf("signal recovery should climb back: CurrentIndex=%d want 0", c.CurrentIndex())
	}
}

func TestRSSIUnknownOrStrongDoesNotDegrade(t *testing.T) {
	c := newTest(testLadder, 0)
	for _, rssi := range []int{0, -45, -60} {
		in := healthy()
		in.WiFiRSSI = rssi
		if d := c.Evaluate(in); d.Action != ActionHold {
			t.Fatalf("rssi=%d should hold: %s", rssi, d.Action)
		}
	}
}

func TestSingleStepLadderNeverDegrades(t *testing.T) {
	c := newTest([]Step{{1280, 720, 30, 4000000, "720p30"}}, 0)
	for i := 0; i < 50; i++ {
		if d := c.Evaluate(sickLoss()); d.Action != ActionHold {
			t.Fatalf("single-step ladder degraded: %s", d.Action)
		}
	}
	if c.CurrentIndex() != 0 {
		t.Fatalf("CurrentIndex=%d want 0", c.CurrentIndex())
	}
}

func TestNewControllerEmptyLadder(t *testing.T) {
	if _, err := NewController(nil, 0, DefaultConfig()); err == nil {
		t.Fatal("expected error for empty ladder")
	}
}

func TestCeilingClamped(t *testing.T) {
	c, err := NewController(testLadder, 99, DefaultConfig())
	if err != nil {
		t.Fatal(err)
	}
	if c.Ceiling() != len(testLadder)-1 {
		t.Fatalf("Ceiling=%d want %d", c.Ceiling(), len(testLadder)-1)
	}
}

func TestBuildLadderOrderingAndBitrateFirst(t *testing.T) {
	sizes := []Size{
		{3840, 2160, 30},
		{1920, 1080, 60},
		{1920, 1080, 30},
		{1280, 720, 30},
		{1920, 1080, 30}, // duplicate
		{0, 0, 0},        // invalid
	}
	l := BuildLadder(sizes)
	want := []struct {
		w, h, fps int
	}{
		{3840, 2160, 30}, {3840, 2160, 30},
		{1920, 1080, 60}, {1920, 1080, 60},
		{1920, 1080, 30}, {1920, 1080, 30},
		{1280, 720, 30}, {1280, 720, 30},
	}
	if len(l) != len(want) {
		t.Fatalf("ladder len=%d want %d: %+v", len(l), len(want), l)
	}
	for i, w := range want {
		if l[i].Width != w.w || l[i].Height != w.h || l[i].FPS != w.fps {
			t.Fatalf("step %d = %dx%d@%d want %dx%d@%d", i, l[i].Width, l[i].Height, l[i].FPS, w.w, w.h, w.fps)
		}
	}
	// bitrate-first: full then half for the same resolution
	if l[0].Bitrate < l[1].Bitrate || l[0].Bitrate != 2*l[1].Bitrate {
		t.Fatalf("bitrate-first order broken: %d then %d", l[0].Bitrate, l[1].Bitrate)
	}
	if l[0].Bitrate == 0 {
		t.Fatal("full-bitrate step should be non-zero")
	}
}
