// Package align merges keyframe boundaries across representations and
// checks RTP timestamp anchors.
//
// Boundaries are only emitted where every representation has a keyframe
// within one media clock tick, so a packager never cuts a segment in the
// middle of a GOP. RTP anchors are read-only evidence: they validate the
// fMP4 time mapping and never overwrite it.
package align

import (
	"sort"

	"avcheck/internal/fault"
)

// Keyframe is one sync sample on a representation's video track.
type Keyframe struct {
	TimeNS     int64 `json:"time_ns"`
	DataOffset int64 `json:"data_offset"`
	Fragment   int   `json:"fragment"`
}

// Representation carries the keyframe list, timescale and tick length of one
// video track.
type Representation struct {
	Name      string     `json:"name"`
	Timescale uint32     `json:"timescale"`
	TickNS    int64      `json:"tick_ns"`
	Keyframes []Keyframe `json:"keyframes"`
}

// TickRef expresses one boundary in a representation's own tick units.
type TickRef struct {
	Representation string `json:"representation"`
	Ticks          int64  `json:"ticks"`
	OffsetNS       int64  `json:"offset_ns"`
}

// Boundary is one common keyframe where every representation may cut.
type Boundary struct {
	TimeNS        int64     `json:"time_ns"`
	Ticks         []TickRef `json:"ticks"`
	MaxErrorNS    int64     `json:"max_error_ns"`
	MaxErrorTicks int       `json:"max_error_ticks"`
}

// Skipped is a candidate keyframe that was not common to all representations.
type Skipped struct {
	Representation string `json:"representation"`
	TimeNS         int64  `json:"time_ns"`
	Reason         string `json:"reason"`
}

// Result is the reconciled segmentation.
type Result struct {
	Boundaries    []Boundary `json:"boundaries"`
	Skipped       []Skipped  `json:"skipped"`
	MaxErrorTicks int        `json:"max_error_ticks"`
	MaxErrorNS    int64      `json:"max_error_ns"`
	ToleranceNS   int64      `json:"tolerance_ns"`
}

// tickAt converts nanoseconds to ticks for a representation, rounding to
// the nearest tick.
func tickAt(r Representation, ns int64) int64 {
	if r.TickNS <= 0 {
		return 0
	}
	q := ns / r.TickNS
	rem := ns % r.TickNS
	if rem < 0 {
		rem = -rem
	}
	if rem*2 >= r.TickNS {
		if ns < 0 {
			q--
		} else {
			q++
		}
	}
	return q
}

func nearestKeyframe(keys []Keyframe, t int64) (int64, int64) {
	bestDiff := int64(1<<63 - 1)
	best := int64(0)
	for _, k := range keys {
		d := k.TimeNS - t
		if d < 0 {
			d = -d
		}
		if d < bestDiff {
			bestDiff = d
			best = k.TimeNS
		}
	}
	return best, bestDiff
}

// CommonBoundaries intersects keyframes across representations. The first
// representation in name order supplies the candidate times; every other
// representation must have a keyframe within one of its own media ticks.
func CommonBoundaries(reps []Representation) (Result, error) {
	var res Result
	if len(reps) == 0 {
		return res, fault.New(fault.StageAlign, fault.ReasonNoKeyframe, -1,
			"no representations to align")
	}
	sorted := append([]Representation(nil), reps...)
	sort.SliceStable(sorted, func(i, j int) bool { return sorted[i].Name < sorted[j].Name })
	tolerance := int64(0)
	for _, r := range sorted {
		if r.TickNS <= 0 {
			return res, fault.New(fault.StageAlign, fault.ReasonInvalidTimescale, -1,
				"representation %q has no valid tick length", r.Name)
		}
		if r.TickNS > tolerance {
			tolerance = r.TickNS
		}
		if len(r.Keyframes) == 0 {
			return res, fault.New(fault.StageAlign, fault.ReasonNoKeyframe, -1,
				"representation %q has no keyframes", r.Name)
		}
	}
	res.ToleranceNS = tolerance

	ref := sorted[0]
	for _, kf := range ref.Keyframes {
		b := Boundary{TimeNS: kf.TimeNS, Ticks: make([]TickRef, len(sorted))}
		ok := true
		for i, r := range sorted {
			nearest, diff := nearestKeyframe(r.Keyframes, kf.TimeNS)
			if diff > tolerance {
				res.Skipped = append(res.Skipped, Skipped{
					Representation: r.Name,
					TimeNS:         kf.TimeNS,
					Reason:         "no keyframe within one media tick",
				})
				ok = false
				break
			}
			ticks := tickAt(r, nearest)
			b.Ticks[i] = TickRef{Representation: r.Name, Ticks: ticks, OffsetNS: nearest - kf.TimeNS}
			if diff > b.MaxErrorNS {
				b.MaxErrorNS = diff
			}
			tickDelta := tickAt(r, diff)
			if int(tickDelta) > b.MaxErrorTicks {
				b.MaxErrorTicks = int(tickDelta)
			}
		}
		if !ok {
			continue
		}
		if b.MaxErrorTicks > res.MaxErrorTicks {
			res.MaxErrorTicks = b.MaxErrorTicks
		}
		if b.MaxErrorNS > res.MaxErrorNS {
			res.MaxErrorNS = b.MaxErrorNS
		}
		res.Boundaries = append(res.Boundaries, b)
	}
	if len(res.Boundaries) == 0 {
		return res, fault.New(fault.StageAlign, fault.ReasonNoKeyframe, -1,
			"representations share no keyframe within %d ns", tolerance)
	}
	return res, nil
}

// Segment is one output segment between adjacent common boundaries.
type Segment struct {
	Index   int       `json:"index"`
	StartNS int64     `json:"start_ns"`
	EndNS   int64     `json:"end_ns"`
	Ticks   []TickRef `json:"ticks"`
}

// Segments converts boundaries into a closed segment list. The final
// segment ends at endNS, chosen by the caller as the earliest common media
// end; boundaries at or after that end are dropped.
func (r Result) Segments(endNS int64) []Segment {
	segs := make([]Segment, 0, len(r.Boundaries))
	for i, b := range r.Boundaries {
		if b.TimeNS >= endNS {
			break
		}
		end := endNS
		if i+1 < len(r.Boundaries) {
			end = r.Boundaries[i+1].TimeNS
		}
		if end <= b.TimeNS {
			continue
		}
		segs = append(segs, Segment{
			Index:   len(segs),
			StartNS: b.TimeNS,
			EndNS:   end,
			Ticks:   b.Ticks,
		})
	}
	return segs
}
