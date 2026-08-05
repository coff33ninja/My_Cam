package receiver

import (
	"testing"

	"github.com/pion/webrtc/v4"
)

func TestStatsInputExtractsLossJitterRTT(t *testing.T) {
	report := webrtc.StatsReport{
		"in1": &webrtc.InboundRTPStreamStats{
			Kind:            "video",
			PacketsLost:     100,
			PacketsReceived: 900,
			Jitter:          0.02, // seconds
		},
		"in2": &webrtc.InboundRTPStreamStats{
			Kind:            "audio",
			PacketsLost:     1,
			PacketsReceived: 100,
			Jitter:          0.5,
		},
		"pair1": &webrtc.ICECandidatePairStats{
			State:                webrtc.StatsICECandidatePairStateSucceeded,
			CurrentRoundTripTime: 0.012, // seconds
		},
		"pair2": &webrtc.ICECandidatePairStats{
			State:                webrtc.StatsICECandidatePairStateFailed,
			CurrentRoundTripTime: 0.001, // must be ignored (failed pair)
		},
	}
	in := statsInput(report)
	if in.LossPct < 9.9 || in.LossPct > 10.1 {
		t.Fatalf("LossPct=%v want ~10 (audio stream must be excluded)", in.LossPct)
	}
	if in.JitterMS != 20 {
		t.Fatalf("JitterMS=%v want 20 (audio jitter must be excluded)", in.JitterMS)
	}
	if in.RTTMS != 12 {
		t.Fatalf("RTTMS=%v want 12 (failed pair must be excluded)", in.RTTMS)
	}
}

func TestStatsInputPicksLowestRTT(t *testing.T) {
	report := webrtc.StatsReport{
		"a": &webrtc.ICECandidatePairStats{
			State:                webrtc.StatsICECandidatePairStateSucceeded,
			CurrentRoundTripTime: 0.030,
		},
		"b": &webrtc.ICECandidatePairStats{
			State:                webrtc.StatsICECandidatePairStateSucceeded,
			CurrentRoundTripTime: 0.011,
		},
	}
	if in := statsInput(report); in.RTTMS != 11 {
		t.Fatalf("RTTMS=%v want 11 (lowest succeeded pair)", in.RTTMS)
	}
}

func TestStatsInputEmptyReportIsZero(t *testing.T) {
	in := statsInput(webrtc.StatsReport{})
	if in.RTTMS != 0 || in.LossPct != 0 || in.JitterMS != 0 {
		t.Fatalf("expected zero input, got %+v", in)
	}
}
