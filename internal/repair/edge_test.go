package repair_test

import (
	"testing"

	"avpipe/internal/model"
	"avpipe/internal/repair"
	"avpipe/internal/scan"
)

func track(samples ...scan.Sample) *scan.Index {
	return &scan.Index{Plan: model.Plan{Timescale: 90000}, Tracks: []scan.Track{{
		ID: 1, Kind: "video", Timescale: 90000, Complete: true, Samples: samples,
	}}}
}

func sample(i int, ticks int64, ssrc uint32) scan.Sample {
	ns, _ := model.TicksToNS(ticks, 90000)
	return scan.Sample{Track: 1, Index: i, RawTicks: ticks, RawNS: ns, DurationTicks: 3000, RTPSSRC: ssrc}
}

func TestSwitchEvidenceMatrix(t *testing.T) {
	cases := []struct {
		name     string
		samples  []scan.Sample
		wantKind repair.Kind
		wantStop bool
	}{
		{
			name:     "ssrc change with restart",
			samples:  []scan.Sample{sample(0, 0, 1), sample(1, 3000, 1), sample(2, 700, 2), sample(3, 3700, 2)},
			wantKind: repair.KindSourceSwitch,
		},
		{
			// With SSRC present and unchanged, a restarted clock cannot be
			// attributed to a source switch: it is an illegal timestamp.
			name:     "clock restart near zero, ssrc unchanged",
			samples:  []scan.Sample{sample(0, 0, 1), sample(1, 3000, 1), sample(2, 900, 1), sample(3, 3900, 1)},
			wantStop: true,
		},
		{
			// Without SSRC metadata the near-zero restart is the only
			// evidence available and is accepted as a source switch.
			name:     "clock restart near zero, no ssrc metadata",
			samples:  []scan.Sample{sample(0, 0, 0), sample(1, 3000, 0), sample(2, 900, 0), sample(3, 3900, 0)},
			wantKind: repair.KindSourceSwitch,
		},
		{
			name:     "backward jump far from zero without ssrc change",
			samples:  []scan.Sample{sample(0, 100000, 1), sample(1, 103000, 1), sample(2, 102500, 1)},
			wantStop: true,
		},
		{
			name:     "large forward jump without evidence",
			samples:  []scan.Sample{sample(0, 0, 1), sample(1, 3000, 1), sample(2, 900000, 1)},
			wantStop: true,
		},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			tr := repair.Repair(track(c.samples...)).TrackByID(1)
			if tr.Stopped != c.wantStop {
				t.Fatalf("stopped = %t, want %t (issues %v)", tr.Stopped, c.wantStop, tr.Issues)
			}
			if !c.wantStop {
				found := false
				for _, corr := range tr.Corrections {
					if corr.Kind == c.wantKind {
						found = true
						if corr.CorrectedNS != corr.RawNS+corr.OffsetNS {
							t.Fatalf("switch correction breaks raw+offset=corrected")
						}
					}
				}
				if !found {
					t.Fatalf("no %s correction: %+v", c.wantKind, tr.Corrections)
				}
			}
		})
	}
}

func TestWrapExactlyAtBoundary(t *testing.T) {
	// Last sample just below 2^32, next sample just after rollover.
	samples := []scan.Sample{
		sample(0, (1<<32)-6000, 1),
		sample(1, (1<<32)-3000, 1),
		sample(2, 0, 1),
		sample(3, 3000, 1),
	}
	tr := repair.Repair(track(samples...)).TrackByID(1)
	if tr.Stopped {
		t.Fatalf("valid wrap stopped the track: %v", tr.Issues)
	}
	if len(tr.Samples) != 4 {
		t.Fatalf("kept %d samples, want 4", len(tr.Samples))
	}
	var wrapSeen int
	for _, corr := range tr.Corrections {
		if corr.Kind == repair.KindClockWrap {
			wrapSeen++
		}
	}
	if wrapSeen != 1 {
		t.Fatalf("wrap corrections = %d, want 1", wrapSeen)
	}
	// After repair the timeline must be strictly increasing.
	for i := 1; i < len(tr.Samples); i++ {
		if tr.Samples[i].CorrectedNS < tr.Samples[i-1].EndNS() {
			t.Fatalf("repaired timeline not monotonic at %d", i)
		}
	}
}

func TestImplausibleWrapStops(t *testing.T) {
	// A wrap-scale backward jump whose unwrapped reading does not land near
	// the expected next timestamp is not a clock wrap and stops the track.
	idx := track(
		sample(0, 0, 1),
		sample(1, 3000, 1),
		sample(2, (1<<32)-300000000, 1),
	)
	tr := repair.Repair(idx).TrackByID(1)
	if !tr.Stopped {
		t.Fatal("implausible wrap was accepted")
	}
	if tr.StopIssue == nil || tr.StopIssue.Code != model.CodeInvalidTimestamp {
		t.Fatalf("stop issue = %+v", tr.StopIssue)
	}
}

func TestLateSourceSwitchWithHighRestartValue(t *testing.T) {
	// A later source switch where the replacement clock restarts above one
	// step but below the previous reading: the SSRC change is the evidence.
	samples := []scan.Sample{
		sample(0, 0, 1), sample(1, 3000, 1), sample(2, 6000, 1),
		sample(3, 9000, 1), sample(4, 12000, 1),
		sample(5, 600, 2), sample(6, 3600, 2), sample(7, 6600, 2),
	}
	tr := repair.Repair(track(samples...)).TrackByID(1)
	if tr.Stopped {
		t.Fatalf("late switch stopped track: %v", tr.Issues)
	}
	if len(tr.Samples) != 8 {
		t.Fatalf("kept %d samples, want 8", len(tr.Samples))
	}
	if tr.Corrections[0].Kind != repair.KindSourceSwitch {
		t.Fatalf("correction kind = %s, want source_switch", tr.Corrections[0].Kind)
	}
	if tr.Corrections[0].Sample != 5 {
		t.Fatalf("correction at sample %d, want 5", tr.Corrections[0].Sample)
	}
	for i := 1; i < len(tr.Samples); i++ {
		if tr.Samples[i].CorrectedNS < tr.Samples[i-1].EndNS() {
			t.Fatalf("timeline not monotonic at sample %d", i)
		}
	}
}

func TestHighClockSourceSwitchNotMistakenForWrap(t *testing.T) {
	// The old source has advanced past half the 32-bit space, so switching to
	// a fresh clock near zero looks wrap-scale. The SSRC change is decisive.
	samples := []scan.Sample{
		sample(0, 3_000_000_000, 1),
		sample(1, 3_000_003_000, 1),
		sample(2, 500, 2),
		sample(3, 3500, 2),
	}
	tr := repair.Repair(track(samples...)).TrackByID(1)
	if tr.Stopped {
		t.Fatalf("ssrc-evidenced switch misclassified as wrap: %v", tr.Issues)
	}
	var switchSeen bool
	for _, c := range tr.Corrections {
		if c.Kind == repair.KindSourceSwitch {
			switchSeen = true
		}
	}
	if !switchSeen {
		t.Fatalf("no source_switch correction: %+v", tr.Corrections)
	}
}
