// Package model holds the shared types used by the scanner, index, bundle,
// transaction and report subsystems.
package model

import (
	"errors"
	"fmt"
	"math"
)

// Tick is an integer amount on a Timebase. Every media time in medialint is
// expressed in ticks; floating point accumulation is never used.
type Tick int64

// Timebase is the number of ticks per second. It is shared by video, dialogue,
// subtitle and sound-effect intervals so that they can be compared and
// reported on one integer scale.
type Timebase struct {
	Timescale int64
}

// NewTimebase validates a tick rate.
func NewTimebase(timescale int64) (Timebase, error) {
	if timescale <= 0 {
		return Timebase{}, fmt.Errorf("model: timescale must be positive, got %d", timescale)
	}
	return Timebase{Timescale: timescale}, nil
}

// Millis converts milliseconds to ticks using exact integer arithmetic,
// rounding half away from zero.
func (tb Timebase) Millis(ms int64) (Tick, error) {
	if tb.Timescale <= 0 {
		return 0, errors.New("model: uninitialised timebase")
	}
	if ms > 0 && ms > math.MaxInt64/tb.Timescale {
		return 0, fmt.Errorf("model: %d ms overflows %d ticks/second", ms, tb.Timescale)
	}
	if ms < 0 && ms < math.MinInt64/tb.Timescale {
		return 0, fmt.Errorf("model: %d ms overflows %d ticks/second", ms, tb.Timescale)
	}
	return Tick(divRound(ms*tb.Timescale, 1000)), nil
}

// Micros converts microseconds to ticks using exact integer arithmetic,
// rounding half away from zero.
func (tb Timebase) Micros(us int64) (Tick, error) {
	if tb.Timescale <= 0 {
		return 0, errors.New("model: uninitialised timebase")
	}
	if us > 0 && us > math.MaxInt64/tb.Timescale {
		return 0, fmt.Errorf("model: %d us overflows %d ticks/second", us, tb.Timescale)
	}
	if us < 0 && us < math.MinInt64/tb.Timescale {
		return 0, fmt.Errorf("model: %d us overflows %d ticks/second", us, tb.Timescale)
	}
	return Tick(divRound(us*tb.Timescale, 1_000_000)), nil
}

// ToMillis reports ticks in whole milliseconds, rounding half away from zero.
func (tb Timebase) ToMillis(t Tick) int64 {
	if tb.Timescale <= 0 {
		return 0
	}
	return divRound(int64(t)*1000, tb.Timescale)
}

// ToMicros reports ticks in whole microseconds, rounding half away from zero.
func (tb Timebase) ToMicros(t Tick) int64 {
	if tb.Timescale <= 0 {
		return 0
	}
	return divRound(int64(t)*1_000_000, tb.Timescale)
}

// divRound divides n by a positive denominator, rounding half away from zero.
func divRound(n, d int64) int64 {
	if d <= 0 {
		return 0
	}
	if n >= 0 {
		return (n + d/2) / d
	}
	return -((-n + d/2) / d)
}

// Interval is a half-open tick interval [Start, End).
type Interval struct {
	Start Tick
	End   Tick
}

// Valid reports whether the interval is ordered.
func (i Interval) Valid() bool { return i.End >= i.Start }

// Duration returns End-Start, or zero for an inverted interval.
func (i Interval) Duration() Tick {
	if !i.Valid() {
		return 0
	}
	return i.End - i.Start
}

// Contains reports whether t is inside [Start, End).
func (i Interval) Contains(t Tick) bool { return t >= i.Start && t < i.End }

// Overlaps reports whether two half-open intervals share any tick.
func (i Interval) Overlaps(o Interval) bool {
	return i.Start < o.End && o.Start < i.End
}

// Intersection returns the overlapping part and false when disjoint.
func (i Interval) Intersection(o Interval) (Interval, bool) {
	start := i.Start
	if o.Start > start {
		start = o.Start
	}
	end := i.End
	if o.End < end {
		end = o.End
	}
	if end <= start {
		return Interval{}, false
	}
	return Interval{Start: start, End: end}, true
}

// Deviation reports how far an interval lies outside i: zero when fully
// contained, otherwise the larger of the leading/trailing excess.
func (i Interval) Deviation(o Interval) Tick {
	var lead, trail Tick
	if o.Start < i.Start {
		lead = i.Start - o.Start
	}
	if o.End > i.End {
		trail = o.End - i.End
	}
	if trail > lead {
		return trail
	}
	return lead
}

// PointDeviation reports the signed distance of t from [Start, End): negative
// before the interval, positive after it, zero inside.
func (i Interval) PointDeviation(t Tick) Tick {
	if t < i.Start {
		return t - i.Start
	}
	if t > i.End {
		return t - i.End
	}
	return 0
}

// MergeIntervals sorts and coalesces overlapping or adjacent intervals.
func MergeIntervals(in []Interval) []Interval {
	if len(in) == 0 {
		return nil
	}
	sorted := make([]Interval, len(in))
	copy(sorted, in)
	sortIntervals(sorted)
	out := sorted[:1]
	for _, iv := range sorted[1:] {
		last := &out[len(out)-1]
		if iv.Start <= last.End {
			if iv.End > last.End {
				last.End = iv.End
			}
			continue
		}
		out = append(out, iv)
	}
	return out
}

func sortIntervals(ivs []Interval) {
	// insertion sort keeps the dependency surface tiny and is stable.
	for i := 1; i < len(ivs); i++ {
		for j := i; j > 0 && lessInterval(ivs[j], ivs[j-1]); j-- {
			ivs[j], ivs[j-1] = ivs[j-1], ivs[j]
		}
	}
}

func lessInterval(a, b Interval) bool {
	if a.Start != b.Start {
		return a.Start < b.Start
	}
	return a.End < b.End
}

// ByteRange is a half-open byte interval [Start, End) in an input file.
type ByteRange struct {
	Start int64
	End   int64
}

// Len returns the number of bytes, or zero for an inverted range.
func (r ByteRange) Len() int64 {
	if r.End <= r.Start {
		return 0
	}
	return r.End - r.Start
}

// Valid reports whether the range is ordered and non-negative.
func (r ByteRange) Valid() bool { return r.Start >= 0 && r.End >= r.Start }

// Within reports whether the range fits inside limit bytes.
func (r ByteRange) Within(limit int64) bool { return r.Valid() && r.End <= limit }

// Overlaps reports whether two ranges share a byte.
func (r ByteRange) Overlaps(o ByteRange) bool {
	return r.Start < o.End && o.Start < r.End
}

// Deviation reports how far r lies outside o, in bytes.
func (r ByteRange) Deviation(o ByteRange) int64 {
	var lead, trail int64
	if r.Start < o.Start {
		lead = o.Start - r.Start
	}
	if r.End > o.End {
		trail = r.End - o.End
	}
	if trail > lead {
		return trail
	}
	return lead
}

// MergeByteRanges sorts and coalesces overlapping or adjacent ranges. Empty
// and inverted ranges are dropped.
func MergeByteRanges(in []ByteRange) []ByteRange {
	out := make([]ByteRange, 0, len(in))
	for _, r := range in {
		if r.Len() > 0 {
			out = append(out, r)
		}
	}
	if len(out) == 0 {
		return nil
	}
	// insertion sort: fixture and finding sets are small.
	for i := 1; i < len(out); i++ {
		for j := i; j > 0 && lessByteRange(out[j], out[j-1]); j-- {
			out[j], out[j-1] = out[j-1], out[j]
		}
	}
	merged := out[:1]
	for _, r := range out[1:] {
		last := &merged[len(merged)-1]
		if r.Start <= last.End {
			if r.End > last.End {
				last.End = r.End
			}
			continue
		}
		merged = append(merged, r)
	}
	return merged
}

func lessByteRange(a, b ByteRange) bool {
	if a.Start != b.Start {
		return a.Start < b.Start
	}
	return a.End < b.End
}

func (r ByteRange) String() string { return fmt.Sprintf("[%d,%d)", r.Start, r.End) }

func (i Interval) String() string { return fmt.Sprintf("[%d,%d)", i.Start, i.End) }
