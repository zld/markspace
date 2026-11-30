// Package clock unifies the time bases used across manifests and CMAF
// fragments: RTP-style 32-bit timestamp and 16-bit sequence number wrap
// expansion, checked tick arithmetic, drift estimation and variable frame
// rate (VFR) duration handling. Durations are always derived from actual
// sample deltas, never from a fixed frame interval.
package clock

import (
	"errors"
	"math"
)

// RFC 3550 Appendix A.1 ordering thresholds. Sequence numbers live in a
// 2^16 modulus and timestamps in a 2^32 modulus; the half-space boundary is
// therefore different for each width.
const (
	MaxDropout  uint32 = 3000
	MaxMisorder uint32 = 100
)

const (
	mod16 = uint64(1) << 16
	mod32 = uint64(1) << 32
	half32 = uint32(1) << 31
)

var (
	// ErrOverflow is returned when checked tick arithmetic overflows int64
	// or the expanded uint64 counter space.
	ErrOverflow = errors.New("timestamp arithmetic overflow")
	// ErrJump is returned when a delta is neither in-order nor a legal wrap.
	ErrJump = errors.New("timestamp jump larger than one wrap window")
)

// ExpandU32 expands a raw 32-bit timestamp against the previous expanded
// value using the modular half-space wrap rule (values up to 2^31 ahead are
// forward steps, larger forward deltas are wraps). The boolean reports
// whether a 2^32 wrap occurred. ErrJump marks a jump beyond the RTP dropout
// window, and ErrOverflow means the expanded counter leaves the int64
// addressable range used by the rest of the pipeline.
func ExpandU32(prev uint64, cur uint32) (uint64, bool, error) {
	diff := cur - uint32(prev)
	// Unsigned modular delta. A small positive diff is a forward step; if
	// the raw value crossed the modulus edge (cur < previous raw) that step
	// is still a wrap, mirroring RTP rollover counting. A large diff (the
	// modular image of a small negative number) is a backward wrap.
	prevRaw := uint32(prev)
	switch {
	case diff == 0:
		return prev, false, nil
	case diff <= MaxDropout:
		if prev > math.MaxInt64-uint64(diff) {
			return 0, false, ErrOverflow
		}
		return prev + uint64(diff), cur < prevRaw, nil
	case diff < half32:
		// forward jump beyond the dropout window: neither order nor a wrap
		return 0, false, ErrJump
	default:
		// backward modular jump to (cur), i.e. a step of -(mod32-diff);
		// underflow only when the expanded history cannot cover that step
		if prev < mod32-uint64(diff) {
			return 0, true, ErrOverflow
		}
		return prev + uint64(diff) - mod32, true, nil
	}
}

// ExpandU16 expands a 16-bit RTP sequence number against the previous
// expanded value. The boolean reports a 2^16 wrap. The rollover packing
// matches pion/rtp's Sequencer state model (lower 16 bits = raw value,
// upper bits = rollover count).
func ExpandU16(prev uint64, cur uint16) (uint64, bool, error) {
	// keep the delta inside the 16-bit modulus so wrap deltas stay small
	diff := (uint32(cur) - uint32(uint16(prev))) % uint32(mod16)
	prevRaw := uint16(prev)
	switch {
	case diff == 0:
		return prev, false, nil
	case diff <= MaxDropout:
		if prev > math.MaxInt64-uint64(diff) {
			return 0, false, ErrOverflow
		}
		return prev + uint64(diff), cur < prevRaw, nil
	case diff < uint32(mod16/2):
		return 0, false, ErrJump
	default:
		// backward modular jump; underflow only when the expanded history
		// cannot cover the (mod16-diff) backward step
		if prev < mod16-uint64(diff) {
			return 0, true, ErrOverflow
		}
		return prev + uint64(diff) - mod16, true, nil
	}
}

// Add64 is checked uint64 addition on the int64-addressable range.
func Add64(a, b uint64) (uint64, error) {
	if a > math.MaxInt64-b {
		return 0, ErrOverflow
	}
	return a + b, nil
}

// Mark is one segment's raw timing record, in its declared timescale.
type Mark struct {
	Index           int
	Segment         string
	RawSeq          uint16
	RawBaseTS       uint32
	Timescale       uint32
	SampleDurations []uint32 // actual per-sample deltas; may vary (VFR)
}

// Row is one segment's row in the expanded continuity timeline.
type Row struct {
	Index      int     `json:"index"`
	Segment    string  `json:"segment"`
	Seq        uint64  `json:"seq"`
	Wrap       bool    `json:"wrap"`
	StartMs    float64 `json:"start_ms"`
	DurationMs float64 `json:"duration_ms"`
	EndMs      float64 `json:"end_ms"`
	GapMs      float64 `json:"gap_ms"`
	VFR        bool    `json:"vfr"`
}

// Timeline is the fully expanded, single-timebase view.
type Timeline struct {
	Rows             []Row   `json:"rows"`
	TotalMs          float64 `json:"total_ms"`
	DriftPPM         float64 `json:"drift_ppm"`
	Discontinuities  int     `json:"discontinuities"`
	Overflow         bool    `json:"overflow"`
}

func ticksToMs(ticks uint64, timescale uint32) float64 {
	if timescale == 0 {
		return 0
	}
	return float64(ticks) * 1000 / float64(timescale)
}

// sumDurations totals actual sample deltas with overflow checking. A zero
// length means the segment declares no samples and therefore no duration.
func sumDurations(d []uint32) (uint64, bool, error) {
	var sum uint64
	distinct := map[uint32]struct{}{}
	for _, x := range d {
		distinct[x] = struct{}{}
		s, err := Add64(sum, uint64(x))
		if err != nil {
			return 0, false, err
		}
		sum = s
	}
	return sum, len(distinct) > 1, nil
}

// Build expands raw marks into a single millisecond timeline. Wrap events,
// inter-segment gaps, VFR segments and cumulative drift are derived from
// the recorded timestamps and sample deltas. Per-segment overflow errors
// are returned in order and also flagged on the result.
func Build(marks []Mark) (*Timeline, []error) {
	tl := &Timeline{Rows: make([]Row, 0, len(marks))}
	var errs []error
	var prevBase, prevEnd, gapSum, expectedSpan uint64
	var prevSeq uint64
	var prevScale uint32
	for i, m := range marks {
		var seq uint64
		var seqWrap bool
		if i == 0 {
			seq = uint64(m.RawSeq)
		} else {
			exp, wrap, err := ExpandU16(prevSeq, m.RawSeq)
			if err != nil {
				errs = append(errs, err)
				tl.Overflow = errors.Is(err, ErrOverflow)
				seq, seqWrap = uint64(m.RawSeq), false
			} else {
				seq, seqWrap = exp, wrap
			}
		}
		prevSeq = seq
		if i > 0 {
			exp, wrap, err := ExpandU32(prevBase, m.RawBaseTS)
			if err != nil {
				errs = append(errs, err)
				tl.Overflow = errors.Is(err, ErrOverflow)
				prevBase += uint64(m.RawBaseTS) // best effort keeps rows present
			} else {
				prevBase = exp
				_ = wrap
			}
		} else {
			prevBase = uint64(m.RawBaseTS)
		}
		dur, vfr, err := sumDurations(m.SampleDurations)
		if err != nil {
			errs = append(errs, err)
			tl.Overflow = true
		}
		end, err := Add64(prevBase, dur)
		if err != nil {
			errs = append(errs, err)
			tl.Overflow = true
			end = prevBase
		}
		var gapTicks int64
		if i > 0 && m.Timescale == prevScale {
			gapTicks = int64(prevBase) - int64(prevEnd)
			if gapTicks != 0 {
				tl.Discontinuities++
			}
			g, err := Add64(gapSum, abs64(gapTicks))
			if err == nil {
				gapSum = g
			}
		}
		span, err := Add64(expectedSpan, dur)
		if err == nil {
			expectedSpan = span
		}
		row := Row{
			Index: i, Segment: m.Segment, Seq: seq, Wrap: seqWrap,
			StartMs: ticksToMs(prevBase, m.Timescale),
			EndMs:   ticksToMs(end, m.Timescale),
			DurationMs: ticksToMs(dur, m.Timescale),
			GapMs:   gapTicksToMs(gapTicks, m.Timescale),
			VFR:     vfr,
		}
		tl.Rows = append(tl.Rows, row)
		prevEnd, prevScale = end, m.Timescale
	}
	if len(tl.Rows) > 0 {
		tl.TotalMs = tl.Rows[len(tl.Rows)-1].EndMs
	}
	if expectedSpan > 0 {
		tl.DriftPPM = float64(gapSum) * 1e6 / float64(expectedSpan)
	}
	return tl, errs
}

func abs64(x int64) uint64 {
	if x < 0 {
		return uint64(-x)
	}
	return uint64(x)
}

func gapTicksToMs(ticks int64, timescale uint32) float64 {
	if timescale == 0 {
		return 0
	}
	return float64(ticks) * 1000 / float64(timescale)
}
