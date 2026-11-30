// Package clock turns raw track timebases into a single integer-nanosecond
// timeline shared by parsing, indexing, planning, execution and verification.
package clock

import (
	"math/bits"
	"sort"
)

// NanosPerSecond is the number of nanoseconds in one second.
const NanosPerSecond int64 = 1_000_000_000

// DefaultMaxJumpNS bounds a single sample-to-sample forward step. Anything
// larger is treated as a discontinuity and isolated rather than smoothed.
const DefaultMaxJumpNS int64 = 5 * NanosPerSecond

// Sample is one media sample placed on the nanosecond timeline. Raw fields are
// retained so failures can point at the original position in the source.
type Sample struct {
	Index         int   `json:"index"`
	DurationTicks int64 `json:"duration_ticks"`
	RawDTSTicks   int64 `json:"raw_dts_ticks"`
	DTSTicks      int64 `json:"dts_ticks"` // wrap-expanded ticks
	PTSTicks      int64 `json:"pts_ticks"`

	DurationNS int64 `json:"duration_ns"`
	DTS        int64 `json:"dts_ns"`
	PTS        int64 `json:"pts_ns"`

	// Size is filled by the container reader (bytes of sample payload).
	Size int64 `json:"size"`
}

// Fault is an isolated, non-fatal-or-fatal timeline interval. Start and End
// are inclusive sample indexes on the raw timeline.
type Fault struct {
	Kind     ErrKind `json:"kind"`
	TrackID  uint32  `json:"track_id"`
	Start    int     `json:"start_sample"`
	End      int     `json:"end_sample"`
	RawTicks int64   `json:"raw_ticks"`
	Detail   string  `json:"detail"`
}

// Timeline is a monotonic-on-DTS sample sequence for one track.
type Timeline struct {
	TrackID   uint32   `json:"track_id"`
	Timescale uint32   `json:"timescale"`
	WrapBits  uint     `json:"wrap_bits"`
	Samples   []Sample `json:"samples"`
	Faults    []Fault  `json:"faults,omitempty"`

	// Wrapped reports whether a legitimate wrap was expanded.
	Wrapped bool `json:"wrapped"`
}

// TrackInput is the raw tick material for one track. Durations and
// composition offsets are in track-timescale ticks. Offsets may be nil.
type TrackInput struct {
	TrackID   uint32
	Timescale uint32
	WrapBits  uint
	// RawDTS holds the observed, untruncated-to-int64 timestamps in track
	// ticks, exactly as the container declares them (already subject to the
	// container encoding width). When nil, cumulative durations are used.
	RawDTS             []uint64
	Durations          []uint64
	Sizes              []int64
	CompositionOffsets []int64
	MaxJumpNS          int64
}

// TicksToNS converts ticks in the given timescale to integer nanoseconds,
// rounding half up. It reports an error instead of silently overflowing.
func TicksToNS(ticks uint64, timescale uint32) (int64, error) {
	if timescale == 0 {
		return 0, NewError(ErrTrack, 0, -1, 0, "timescale is zero")
	}
	hi, lo := bits.Mul64(ticks, uint64(NanosPerSecond))
	if hi >= uint64(timescale) {
		return 0, NewError(ErrOverflow, 0, -1, int64(ticks&0x7fffffffffffffff), "tick to nanosecond overflow")
	}
	q, r := bits.Div64(hi, lo, uint64(timescale))
	if q > uint64(1<<63-1) {
		return 0, NewError(ErrOverflow, 0, -1, int64(q&0x7fffffffffffffff), "nanosecond value out of range")
	}
	if r*2 >= uint64(timescale) {
		q++
	}
	return int64(q), nil
}

func signedTicks(raw uint64, bits uint) int64 {
	if bits == 0 || bits > 63 {
		return int64(raw)
	}
	if raw >= uint64(1)<<(bits-1) {
		// Reinterpret the low bit-width as two's complement so a wrap is
		// visible as a negative delta between neighbours.
		mask := uint64(1)<<bits - 1
		return int64(int64(raw&mask) - int64(uint64(1)<<bits))
	}
	return int64(raw)
}

// BuildTimeline converts raw durations into nanosecond DTS/PTS positions,
// unwrapping a genuine timer wrap only when continuity can be demonstrated.
// Backward motion, overflow and implausible jumps are returned as structured
// errors; callers must not publish samples beyond them.
func BuildTimeline(in TrackInput) (*Timeline, error) {
	if in.Timescale == 0 {
		return nil, NewError(ErrTrack, in.TrackID, -1, 0, "timescale is zero")
	}
	if len(in.Durations) == 0 {
		return nil, NewError(ErrEmpty, in.TrackID, -1, 0, "track has no samples")
	}
	width := in.WrapBits
	if width == 0 {
		width = 32
	}
	if width != 32 && width != 64 && width != 16 {
		return nil, NewError(ErrTrack, in.TrackID, -1, 0, "unsupported wrap width")
	}
	maxJump := in.MaxJumpNS
	if maxJump <= 0 {
		maxJump = DefaultMaxJumpNS
	}
	if int64(len(in.Sizes)) != 0 && len(in.Sizes) != len(in.Durations) {
		return nil, NewError(ErrTrack, in.TrackID, -1, 0, "sample size table length mismatch")
	}

	// 1. Raw DTS. The container already encoded these at the declared width,
	// so wrap detection compares raw values, not a re-derived accumulator.
	n := len(in.Durations)
	raw := make([]int64, n)
	durTicks := make([]int64, n)
	for i, d := range in.Durations {
		if d > 1<<62 {
			return nil, NewError(ErrOverflow, in.TrackID, i, int64(d), "sample duration out of range")
		}
		durTicks[i] = int64(d)
	}
	if len(in.RawDTS) > 0 {
		if len(in.RawDTS) != n {
			return nil, NewError(ErrTrack, in.TrackID, -1, 0, "raw DTS table length mismatch")
		}
		for i, v := range in.RawDTS {
			if v > 1<<62 {
				return nil, NewError(ErrOverflow, in.TrackID, i, int64(v), "raw DTS out of range")
			}
			raw[i] = int64(v)
		}
	} else {
		var acc uint64
		for i, d := range in.Durations {
			sum, carry := bits.Add64(acc, d, 0)
			if carry != 0 || sum > 1<<62 {
				return nil, NewError(ErrOverflow, in.TrackID, i, int64(acc), "sample duration accumulation overflow")
			}
			acc = sum
			raw[i] = int64(acc)
		}
	}

	// 2. Locate wrap / backward / jump.
	expanded := make([]int64, len(raw))
	copy(expanded, raw)
	var epoch int64
	var wrapIndex = -1
	period := int64(uint64(1) << width)
	if width == 64 {
		// A 64-bit wrap cannot be represented in int64 ticks; rely on the
		// overflow check instead of pretending to unwrap.
		period = 0
	}
	for i := 1; i < len(raw); i++ {
		delta := raw[i] - raw[i-1]
		if delta >= 0 {
			if period != 0 {
				ns, err := deltaNS(delta, in.Timescale)
				if err != nil {
					return nil, err
				}
				if ns > maxJump {
					return nil, discontinuity(in.TrackID, i, raw[i], maxJump)
				}
			}
			continue
		}
		// Negative raw delta: only reinterpret as wrap when it is nearly a
		// full period and the surrounding cadence proves continuity.
		if period == 0 || -delta < period*7/8 {
			return nil, backward(in.TrackID, i, raw[i-1], raw[i])
		}
		if wrapIndex >= 0 {
			return nil, &Error{Kind: ErrBackward, TrackID: in.TrackID, Sample: i, Offset: raw[i],
				Detail: "second wrap inside one track is not supported"}
		}
		recovered := delta + period
		if recovered <= 0 {
			return nil, backward(in.TrackID, i, raw[i-1], raw[i])
		}
		ns, err := deltaNS(recovered, in.Timescale)
		if err != nil {
			return nil, err
		}
		if ns > maxJump {
			return nil, discontinuity(in.TrackID, i, raw[i], maxJump)
		}
		// Continuity before the wrap: the previous step was forward too.
		if i >= 2 && raw[i-1] <= raw[i-2] {
			return nil, backward(in.TrackID, i, raw[i-1], raw[i-2])
		}
		// Continuity after the wrap: at least one following raw timestamp
		// must move forward again inside the new epoch.
		if i+1 < len(raw) && raw[i+1] <= raw[i] {
			return nil, backward(in.TrackID, i, raw[i], raw[i+1])
		}
		epoch = period
		wrapIndex = i
	}
	if wrapIndex >= 0 {
		for i := wrapIndex; i < len(expanded); i++ {
			v, carry := bits.Add64(uint64(expanded[i]), uint64(epoch), 0)
			if carry != 0 || v > 1<<62 {
				return nil, NewError(ErrOverflow, in.TrackID, i, expanded[i], "wrap expansion overflow")
			}
			expanded[i] = int64(v)
		}
	}
	// Post-expansion monotonicity is the final gate.
	for i := 1; i < len(expanded); i++ {
		d := expanded[i] - expanded[i-1]
		if d < 0 {
			return nil, backward(in.TrackID, i, expanded[i-1], expanded[i])
		}
		if period != 0 {
			ns, err := deltaNS(d, in.Timescale)
			if err != nil {
				return nil, err
			}
			if ns > maxJump {
				return nil, discontinuity(in.TrackID, i, expanded[i], maxJump)
			}
		}
	}

	// 3. Convert to nanoseconds once, from absolute expanded ticks.
	t := &Timeline{TrackID: in.TrackID, Timescale: in.Timescale, WrapBits: width, Wrapped: wrapIndex >= 0}
	t.Samples = make([]Sample, len(raw))
	for i := range raw {
		dts, err := TicksToNS(uint64(expanded[i]), in.Timescale)
		if err != nil {
			return nil, withTrack(err, in.TrackID, i, expanded[i])
		}
		dur, err := TicksToNS(uint64(durTicks[i]), in.Timescale)
		if err != nil {
			return nil, withTrack(err, in.TrackID, i, durTicks[i])
		}
		var offTicks int64
		if len(in.CompositionOffsets) == len(raw) {
			offTicks = in.CompositionOffsets[i]
		}
		ptsTicks := expanded[i] + offTicks
		pts, err := TicksToNS(uint64(ptsTicks), in.Timescale)
		if err != nil {
			return nil, withTrack(err, in.TrackID, i, ptsTicks)
		}
		s := Sample{
			Index:         i,
			DurationTicks: durTicks[i],
			RawDTSTicks:   raw[i],
			DTSTicks:      expanded[i],
			PTSTicks:      ptsTicks,
			DurationNS:    dur,
			DTS:           dts,
			PTS:           pts,
		}
		if i < len(in.Sizes) {
			s.Size = in.Sizes[i]
		}
		t.Samples[i] = s
	}
	return t, nil
}

func deltaNS(ticks int64, timescale uint32) (int64, error) {
	if ticks < 0 {
		return 0, NewError(ErrBackward, 0, -1, ticks, "negative delta")
	}
	return TicksToNS(uint64(ticks), timescale)
}

func backward(track uint32, sample int, prev, cur int64) error {
	return &Error{Kind: ErrBackward, TrackID: track, Sample: sample, Offset: cur,
		Detail: "timestamp moves backward"}
}

func discontinuity(track uint32, sample int, at int64, maxJump int64) error {
	return &Error{Kind: ErrDiscontinuity, TrackID: track, Sample: sample, Offset: at,
		Detail: "forward jump exceeds continuity budget"}
}

func withTrack(err error, track uint32, sample int, off int64) error {
	if e, ok := AsError(err); ok {
		e.TrackID = track
		e.Sample = sample
		e.Offset = off
		return e
	}
	return err
}

// DurationNS returns the timeline duration (last DTS + its duration).
func (t *Timeline) DurationNS() int64 {
	if t == nil || len(t.Samples) == 0 {
		return 0
	}
	last := t.Samples[len(t.Samples)-1]
	return last.DTS + last.DurationNS
}

// SortByPTS returns sample indexes ordered by presentation time, which is the
// order a receiver should schedule them in. It is stable for equal PTS.
func (t *Timeline) SortByPTS() []int {
	idx := make([]int, len(t.Samples))
	for i := range idx {
		idx[i] = i
	}
	sort.SliceStable(idx, func(a, b int) bool {
		sa, sb := t.Samples[idx[a]], t.Samples[idx[b]]
		if sa.PTS == sb.PTS {
			return sa.Index < sb.Index
		}
		return sa.PTS < sb.PTS
	})
	return idx
}

// PresentationSpanNS returns the span from the earliest to the latest
// presentation time plus the final sample's duration. Unlike DurationNS it is
// unaffected by a large absolute decode-time base (for example after a wrap
// expansion), so it is the correct denominator for bitrate.
func (t *Timeline) PresentationSpanNS() int64 {
	if t == nil || len(t.Samples) == 0 {
		return 0
	}
	first := t.Samples[0].PTS
	last := t.Samples[0].PTS + t.Samples[0].DurationNS
	for _, s := range t.Samples[1:] {
		if s.PTS < first {
			first = s.PTS
		}
		if end := s.PTS + s.DurationNS; end > last {
			last = end
		}
	}
	if last <= first {
		return 0
	}
	return last - first
}
