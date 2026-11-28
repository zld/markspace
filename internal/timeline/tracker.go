package timeline

import (
	"fmt"

	"mediasync/internal/fault"
)

// TimestampTracker validates a monotonically increasing 32-bit media timestamp
// series (RTP timestamps, or any counter that wraps at 2^32). It distinguishes
// a legitimate wrap from a regression and reports duplicates without treating
// them as damage, so a packetized stream can be checked before it is trusted.
type TimestampTracker struct {
	track uint32
	scale Rational
	// bits is the wrap width (32 for RTP).
	bits uint
	// hasPrev guards the first observation.
	hasPrev bool
	prev    uint32
	raw     int64 // unwrapped 64-bit position
	wraps   int
	// firstRaw is the first raw value, used to bound the unwrapped position.
	firstRaw int64
}

// NewTimestampTracker returns a tracker for a 32-bit timestamp series on track.
func NewTimestampTracker(track uint32, scale Rational) *TimestampTracker {
	return &TimestampTracker{track: track, scale: scale, bits: 32}
}

// Observation is the result of feeding one timestamp.
type Observation struct {
	// Value is the unwrapped position, safe for ordering across wraps.
	Value int64
	// Wrapped reports a wrap at this observation.
	Wrapped bool
	// Duplicate reports the same timestamp as the previous observation.
	Duplicate bool
	// Regressed reports a backwards step that is not a wrap.
	Regressed bool
}

// Observe feeds one raw timestamp value.
//
// A forward step is any uint32 change whose signed 32-bit delta is positive.
// Within such a step, a raw value below the previous one can only be a wrap of
// the 32-bit counter, so each genuine wrap is counted exactly once regardless
// of how many wraps precede it. Steps must stay below 2^31 ticks, which holds
// for RTP media clocks between packets.
func (t *TimestampTracker) Observe(raw uint32) (Observation, *fault.Fault) {
	obs := Observation{Value: int64(raw)}
	if !t.hasPrev {
		t.hasPrev, t.prev, t.raw, t.firstRaw = true, raw, int64(raw), int64(raw)
		return obs, nil
	}
	delta := int64(int32(raw - t.prev))
	switch {
	case delta == 0:
		obs.Duplicate = true
		obs.Value = t.raw
		return obs, &fault.Fault{Kind: fault.KindDuplicateTS, TrackID: t.track, HasTrack: true,
			Ticks:  &fault.TickRange{Start: t.raw, End: t.raw, Base: t.scale.String()},
			Detail: fmt.Sprintf("timestamp %d repeated", raw)}
	case delta < 0:
		obs.Regressed = true
		obs.Value = int64(raw)
		return obs, &fault.Fault{Kind: fault.KindRegression, TrackID: t.track, HasTrack: true,
			Ticks:  &fault.TickRange{Start: int64(raw), End: t.raw, Base: t.scale.String()},
			Detail: fmt.Sprintf("timestamp regresses by %d", -delta)}
	}
	next := t.raw + delta
	if next < t.raw {
		obs.Value = t.raw
		return obs, &fault.Fault{Kind: fault.KindOverflow, TrackID: t.track, HasTrack: true,
			Detail: fmt.Sprintf("unwrapped timestamp overflows int64 at %d", t.raw)}
	}
	wrapped := raw < t.prev
	if wrapped {
		t.wraps++
		obs.Wrapped = true
	}
	t.prev = raw
	t.raw = next
	obs.Value = next
	if wrapped {
		return obs, &fault.Fault{Kind: fault.KindWrap, Severity: fault.SevWarning, TrackID: t.track, HasTrack: true,
			Ticks:  &fault.TickRange{Start: next, End: next, Base: t.scale.String()},
			Detail: fmt.Sprintf("timestamp wrapped at %d (wrap #%d)", raw, t.wraps)}
	}
	return obs, nil
}

// Value returns the latest unwrapped position.
func (t *TimestampTracker) Value() int64 { return t.raw }

// Wraps returns how many wraps have been observed.
func (t *TimestampTracker) Wraps() int { return t.wraps }

// JitterResult summarises RTP arrival ordering against the media clock.
type JitterResult struct {
	// MaxGap is the largest observed media-clock step between packets.
	MaxGap int64
	// Duplicates and Regressions count out-of-order arrivals.
	Duplicates  int
	Regressions int
	// ExpectedStep is the nominal step implied by the packet count.
	ExpectedStep int64
}

// CheckRTP consumes serialized packets' timestamps through a tracker and
// reports ordering defects. It is used to prove the dialogue stream shares the
// timeline rather than having been exported on its own clock.
func CheckRTP(timestamps []uint32, step uint32, track uint32) (JitterResult, fault.Report) {
	rep := fault.Report{Stage: "timeline"}
	tr := NewTimestampTracker(track, MustRational(90000, 1))
	var res JitterResult
	res.ExpectedStep = int64(step)
	var prev int64 = -1
	for i, ts := range timestamps {
		obs, f := tr.Observe(ts)
		if f != nil {
			switch f.Kind {
			case fault.KindDuplicateTS:
				res.Duplicates++
			case fault.KindRegression:
				res.Regressions++
			}
			rep.Add(*f)
		}
		if prev >= 0 && obs.Value >= 0 {
			if gap := obs.Value - prev; gap > res.MaxGap {
				res.MaxGap = gap
			}
		}
		prev = obs.Value
		_ = i
	}
	return res, rep
}
