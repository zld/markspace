// Package clock holds the single nanosecond time base shared by every
// subsystem, plus the 32-bit RTP timestamp unwrap logic.
package clock

import (
	"math"

	"mediapipeline/internal/model"
)

// NS is the canonical time unit: int64 nanoseconds since a stream-local
// epoch. Negative values are reserved for "unknown".
type NS int64

// FromTicks converts a tick count in the given timescale to nanoseconds.
// A zero timescale yields 0 rather than dividing by zero.
func FromTicks(ticks uint64, timescale uint32) NS {
	if timescale == 0 {
		return 0
	}
	return NS(math.Round(float64(ticks) * 1e9 / float64(timescale)))
}

// ToTicks converts nanoseconds back to a tick count in the given timescale.
func ToTicks(t NS, timescale uint32) uint64 {
	if timescale == 0 {
		return 0
	}
	return uint64(math.Round(float64(t) * float64(timescale) / 1e9))
}

// Abs returns the absolute value of a nanosecond duration.
func Abs(t NS) NS {
	if t < 0 {
		return -t
	}
	return t
}

// Unwrapper expands 32-bit RTP timestamps into monotonically non-decreasing
// 64-bit values. A wrap is only accepted when continuity still holds: a
// backward jump shorter than half the 32-bit range counts as one wrap, any
// larger backward jump is a broken continuity error.
type Unwrapper struct {
	last     uint64
	haveLast bool
}

const halfRange32 = uint64(1) << 31

// Expand feeds one raw 32-bit timestamp and returns its full 64-bit value.
func (u *Unwrapper) Expand(raw uint32) (uint64, *model.MediaError) {
	raw64 := uint64(raw)
	if !u.haveLast {
		u.last, u.haveLast = raw64, true
		return raw64, nil
	}
	prev := u.last
	prevLow := uint32(prev)
	// Ring distance on the 32-bit cycle: the subtraction wraps in uint32,
	// so a true upward wrap (raw just below prevLow) appears as a small
	// positive distance, while a genuine backward gap stays negative and a
	// huge forward gap stays large positive.
	delta := int64(int32(raw - prevLow))
	half := int64(halfRange32)
	switch {
	case delta == 0:
		// Identical timestamp: no movement, no wrap.
	case delta >= half || delta <= -half:
		// A jump of half the 32-bit range or more is ambiguous: it cannot be
		// distinguished from a wrap the sender went through without us, so
		// continuity cannot be established.
		return 0, model.NewError(model.CodeTimestampWrapBroken, "", -1,
			"timestamp jump %d ticks reaches half 32-bit range; continuity broken", delta)
	case delta > 0 && raw < prevLow:
		// Small positive ring distance with a raw value below the previous
		// low bits: the counter crossed the 32-bit upward edge.
		prev += 1 << 32
	}
	expanded := (prev &^ 0xffffffff) | raw64
	u.last = expanded
	return expanded, nil
}

// RTPToNS converts an unwrapped RTP timestamp to nanoseconds.
func RTPToNS(expanded uint64, clockRate uint32) NS {
	if clockRate == 0 {
		return 0
	}
	return FromTicks(expanded, clockRate)
}

// Cutpoint is a shared stream boundary (e.g. rendition switch point) on the
// nanosecond time base. All renditions in a fan-out share the same set.
type Cutpoint struct {
	Index int `json:"index"`
	At    NS  `json:"at_ns"`
}

// Clock anchors a family of tracks and renditions to one time base. It maps
// per-track tick domains onto the shared nanosecond axis.
type Clock struct {
	EpochNS   NS         `json:"epoch_ns"`
	Cutpoints []Cutpoint `json:"cutpoints"`
}

// NewClock builds a clock with evenly spaced cutpoints in nanoseconds.
func NewClock(epoch NS, count int, spacing NS) *Clock {
	c := &Clock{EpochNS: epoch}
	for i := 0; i < count; i++ {
		c.Cutpoints = append(c.Cutpoints, Cutpoint{Index: i, At: epoch + NS(i)*spacing})
	}
	return c
}

// Map places a track-relative nanosecond timestamp onto the clock axis.
func (c *Clock) Map(t NS) NS {
	return c.EpochNS + t
}
