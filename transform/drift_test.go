package transform

import (
	"testing"

	"streamcheck/timeline"
)

func videoTB() timeline.Rate { return timeline.Rate{Num: 90000, Den: 1} }

// makeSamples builds n samples each 3000 common ticks apart on a 90k clock.
func makeSamples(n int) []timeline.RawSample {
	out := make([]timeline.RawSample, n)
	for i := range out {
		ct := int64(i * 3000)
		out[i] = timeline.RawSample{
			Index: i, Keyframe: true,
			CommonTime: timeline.Ticks{Value: ct, TimeBase: timeline.CommonTimeBase},
		}
	}
	return out
}

// makePackets builds one packet per sample with timestamps matching samples.
func makePackets(n int, startSeq uint16, tsFn func(i int) int64) []timeline.ReorderedPacket {
	out := make([]timeline.ReorderedPacket, n)
	for i := range out {
		out[i] = timeline.ReorderedPacket{
			Sequence:      startSeq + uint16(i),
			UnwrappedSeq:  int64(startSeq) + int64(i),
			UnwrappedTime: tsFn(i),
			ByteOffset:    int64(i * 12),
		}
	}
	return out
}

func TestCorrectDriftNoSkew(t *testing.T) {
	n := 12
	samples := makeSamples(n)
	pkts := makePackets(n, 100, func(i int) int64 { return int64(i * 3000) })
	bag := &timeline.ErrorBag{}
	cfg := DefaultDriftConfig(100)
	rep := CorrectDrift("t", videoTB(), pkts, samples, cfg, bag)
	if rep.Rejected {
		t.Fatalf("clean drift rejected: %s", rep.RejectReason)
	}
	if rep.SlopePPM != 0 {
		t.Fatalf("slope=%d ppm, want 0", rep.SlopePPM)
	}
	if len(rep.Corrections) != n {
		t.Fatalf("corrections=%d, want %d", len(rep.Corrections), n)
	}
}

func TestCorrectDriftGradualSkewAccepted(t *testing.T) {
	n := 20
	samples := makeSamples(n)
	// RTP clock runs 100 ppm slow relative to the reference.
	pkts := makePackets(n, 0, func(i int) int64 {
		base := int64(i * 3000)
		return base - base*100/1_000_000
	})
	bag := &timeline.ErrorBag{}
	rep := CorrectDrift("t", videoTB(), pkts, samples, DefaultDriftConfig(0), bag)
	if rep.Rejected {
		t.Fatalf("correctable skew rejected: %s", rep.RejectReason)
	}
	if rep.SlopePPM < 50 || rep.SlopePPM > 150 {
		t.Fatalf("measured slope=%d ppm, want ~100", rep.SlopePPM)
	}
}

func TestCorrectDriftExcessiveSkewRejected(t *testing.T) {
	n := 20
	samples := makeSamples(n)
	// 5% skew far beyond the 1000 ppm limit.
	pkts := makePackets(n, 0, func(i int) int64 {
		base := int64(i * 3000)
		return base - base*5/100
	})
	bag := &timeline.ErrorBag{}
	rep := CorrectDrift("t", videoTB(), pkts, samples, DefaultDriftConfig(0), bag)
	if !rep.Rejected {
		t.Fatal("excessive skew must be rejected")
	}
	if bag.FatalCount() == 0 {
		t.Fatal("rejection must record a non-recoverable error")
	}
}

func TestCorrectDriftRecordsBeforeAfter(t *testing.T) {
	n := 16
	samples := makeSamples(n)
	// A real linear drift (not just a constant phase offset, which the origin
	// anchor correctly absorbs) produces growing corrections at later anchors.
	pkts := makePackets(n, 0, func(i int) int64 {
		base := int64(i * 3000)
		return base - base*500/1_000_000
	})
	bag := &timeline.ErrorBag{}
	rep := CorrectDrift("t", videoTB(), pkts, samples, DefaultDriftConfig(0), bag)
	if rep.Rejected {
		t.Fatal(rep.RejectReason)
	}
	if len(rep.Corrections) != n {
		t.Fatalf("corrections=%d, want %d", len(rep.Corrections), n)
	}
	// Every record must carry track, anchor index and a valid before instant.
	nonZero := 0
	for _, c := range rep.Corrections {
		if c.Track != "t" || c.Before.TimeBase != timeline.CommonTimeBase {
			t.Fatal("correction missing track or common time base")
		}
		if c.DeltaTicks != 0 {
			nonZero++
		}
	}
	if nonZero == 0 {
		t.Fatal("linear drift produced no non-zero corrections")
	}
}
