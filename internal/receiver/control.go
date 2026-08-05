package receiver

import (
	"encoding/json"
	"errors"
	"log"
	"sync"
	"time"

	"github.com/mycam/mycam/internal/control"
	"github.com/pion/webrtc/v4"
)

// ControlChannel is the phone's RTCDataChannel ("control"). All frames are
// JSON per docs/SPEC.md §5.
type ControlChannel struct {
	mu            sync.Mutex
	dc            *webrtc.DataChannel
	open          bool
	onCommand     func(*control.Msg)               // PC -> phone commands set by the server
	onReport      func(*control.CapabilityReport)  // phone -> PC capability hook
	onTelemetry   func(*control.Telemetry)         // phone -> PC telemetry hook
	onCheckResult func(*control.SystemCheckResult) // phone -> PC handshake reply hook
	pongCh        chan struct{}                    // set while a ping awaits its pong
}

// newControlChannel wraps the data channel and routes inbound phone->PC
// messages. It also answers ping, records capability reports, forwards
// telemetry to the adaptive quality engine, and delivers handshake results.
func newControlChannel(dc *webrtc.DataChannel, onReport func(*control.CapabilityReport), onTelemetry func(*control.Telemetry), onCheckResult func(*control.SystemCheckResult)) *ControlChannel {
	c := &ControlChannel{dc: dc, onReport: onReport, onTelemetry: onTelemetry, onCheckResult: onCheckResult}
	dc.OnOpen(func() {
		c.mu.Lock()
		c.open = true
		c.mu.Unlock()
		log.Printf("control: channel open")
	})
	dc.OnMessage(func(msg webrtc.DataChannelMessage) {
		m, err := control.Parse(msg.Data)
		if err != nil {
			log.Printf("control: %v", err)
			return
		}
		switch m.Type {
		case control.TypePing:
			c.Send(control.Msg{Type: control.TypePong, TS: m.Timestamp()})
		case control.TypePong:
			c.notifyPong()
		case control.TypeCapabilityReport:
			if m.Report == nil {
				return
			}
			if c.onReport != nil {
				c.onReport(m.Report)
			}
			log.Printf("control: capability_report from %s %s (cameras=%d)",
				m.Report.Device.Manufacturer, m.Report.Device.Model, len(m.Report.Cameras))
		case control.TypeTelemetry:
			if m.Telemetry == nil {
				return
			}
			if c.onTelemetry != nil {
				c.onTelemetry(m.Telemetry)
			}
			log.Printf("control: telemetry battery=%d%% rssi=%d",
				m.Telemetry.Battery, m.Telemetry.WiFiRSSI)
		case control.TypeSystemCheckResult:
			if m.CheckResult == nil {
				return
			}
			if c.onCheckResult != nil {
				c.onCheckResult(m.CheckResult)
			}
			log.Printf("control: system_check_result ok=%v fps=%.1f",
				m.CheckResult.OK, m.CheckResult.EncodeFPS)
		default:
			// Future phone->PC messages (stream_event, probe_result, ...)
			// land here; the server can route them to a store.
		}
	})
	return c
}

// Send writes one message frame to the phone.
func (c *ControlChannel) Send(m control.Msg) error {
	data, err := json.Marshal(m)
	if err != nil {
		return err
	}
	c.mu.Lock()
	open := c.open
	c.mu.Unlock()
	if !open {
		return nil // channel not up yet; drop
	}
	return c.dc.SendText(string(data))
}

// Open reports whether the data channel is open.
func (c *ControlChannel) Open() bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.open
}

// SetCommandHandler installs the handler for PC->phone commands. Called by
// the server so the dashboard can drive the phone.
func (c *ControlChannel) SetCommandHandler(h func(*control.Msg)) {
	c.mu.Lock()
	c.onCommand = h
	c.mu.Unlock()
}

// Command sends a set_* command to the phone.
func (c *ControlChannel) Command(m control.Msg) error {
	return c.Send(m)
}

// notifyPong wakes the goroutine waiting in PingRTT, if any.
func (c *ControlChannel) notifyPong() {
	c.mu.Lock()
	ch := c.pongCh
	c.mu.Unlock()
	if ch != nil {
		select {
		case ch <- struct{}{}:
		default:
		}
	}
}

// PingRTT measures round-trip time over the control channel by sending a ping
// and waiting for the phone's pong. Unlike ICE candidate-pair RTT — which is
// often unpopulated in pion stats — this measures the actual data path the
// control and quality messages travel, so the adaptive engine gets a real
// network signal (SPEC §6). Returns an error on timeout or a closed channel.
func (c *ControlChannel) PingRTT(timeout time.Duration) (time.Duration, error) {
	done := make(chan struct{}, 1)
	c.mu.Lock()
	c.pongCh = done
	open := c.open
	c.mu.Unlock()
	defer func() {
		c.mu.Lock()
		c.pongCh = nil
		c.mu.Unlock()
	}()
	if !open {
		return 0, errors.New("control channel not open")
	}
	start := time.Now()
	if err := c.Send(control.Msg{Type: control.TypePing, TS: start.UnixMilli()}); err != nil {
		return 0, err
	}
	select {
	case <-done:
		return time.Since(start), nil
	case <-time.After(timeout):
		return 0, errors.New("ping timed out")
	}
}
