package archive

import (
	"errors"
	"fmt"
	"math"
	"sort"
)

const DefaultTimecodeScaleNs = 1_000_000 // Matroska default: 1 ms

var (
	ErrClockOverflow = errors.New("clock value overflows int64 nanoseconds")
	ErrClockNegative = errors.New("clock value is negative")
	ErrClockScale    = errors.New("timecode scale must be positive")
)

// TicksToNanos converts Matroska timecode ticks to integer nanoseconds.
// It rejects negative and overflowing values instead of silently wrapping.
func TicksToNanos(ticks int64, scaleNs uint64) (int64, error) {
	if scaleNs == 0 {
		return 0, ErrClockScale
	}
	if ticks < 0 {
		return 0, ErrClockNegative
	}
	if scaleNs > math.MaxInt64 {
		return 0, ErrClockOverflow
	}
	scale := int64(scaleNs)
	if ticks != 0 && ticks > math.MaxInt64/scale {
		return 0, ErrClockOverflow
	}
	return ticks * scale, nil
}

// TimeNs converts a cluster timecode and signed block-relative timecode to
// nanoseconds. A negative result is an invalid Matroska timeline.
func TimeNs(clusterTicks uint64, relative int16, scaleNs uint64) (int64, error) {
	if clusterTicks > math.MaxInt64 {
		return 0, ErrClockOverflow
	}
	base := int64(clusterTicks)
	rel := int64(relative)
	if rel < 0 && base < -rel {
		return 0, ErrClockNegative
	}
	if rel > 0 && base > math.MaxInt64-rel {
		return 0, ErrClockOverflow
	}
	ticks := base + rel
	return TicksToNanos(ticks, scaleNs)
}

// MergeIntervals merges overlapping half-open intervals and returns a new,
// sorted slice. Touching intervals are kept separate so adjacent events retain
// their exact boundaries; callers that want coalescing use MergeIntervalsTouching.
func MergeIntervals(in []Interval) []Interval {
	return mergeIntervals(in, false)
}

// MergeIntervalsTouching also coalesces exactly adjacent intervals.
func MergeIntervalsTouching(in []Interval) []Interval {
	return mergeIntervals(in, true)
}

func mergeIntervals(in []Interval, touching bool) []Interval {
	if len(in) == 0 {
		return nil
	}
	cp := make([]Interval, 0, len(in))
	for _, v := range in {
		if v.End < v.Start {
			v.Start, v.End = v.End, v.Start
		}
		cp = append(cp, v)
	}
	sort.SliceStable(cp, func(i, j int) bool {
		if cp[i].Start != cp[j].Start {
			return cp[i].Start < cp[j].Start
		}
		return cp[i].End < cp[j].End
	})
	out := []Interval{cp[0]}
	for _, v := range cp[1:] {
		last := &out[len(out)-1]
		joined := v.Start < last.End || (touching && v.Start == last.End)
		if joined {
			if v.End > last.End {
				last.End = v.End
			}
			continue
		}
		out = append(out, v)
	}
	return out
}

// Overlaps reports whether two half-open intervals share time. Point events
// (Start == End) overlap when they fall inside the other interval.
func Overlaps(a, b Interval) bool {
	if a.Start == a.End {
		return a.Start >= b.Start && a.Start < b.End
	}
	if b.Start == b.End {
		return b.Start >= a.Start && b.Start < a.End
	}
	return a.Start < b.End && b.Start < a.End
}

func intervalString(i Interval) string {
	return fmt.Sprintf("[%d,%d)", i.Start, i.End)
}
