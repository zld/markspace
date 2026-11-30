// Package media defines the unified integer-nanosecond time base, the
// locatable error model and low level media helpers shared by every
// subsystem. All time math stays integer based; floating point is never
// used for timeline arithmetic.
package media

import (
	"errors"
	"math"
)

// NanoPerSecond is the number of nanoseconds in one second.
const NanoPerSecond int64 = 1_000_000_000

// MaxTimelineDriftNanos is the allowed cumulative segment boundary drift
// (1 ms). Merging stops once the exact rational timeline and the rounded
// integer timeline diverge by more than this value.
const MaxTimelineDriftNanos int64 = 1_000_000

// Sentinel errors. Callers use errors.Is rather than string matching.
var (
	// ErrZeroTimescale is returned when a manifest declares timescale 0.
	ErrZeroTimescale = errors.New("zero timescale")
	// ErrInvalidDuration marks a missing, negative or unparsable duration.
	ErrInvalidDuration = errors.New("invalid duration")
	// ErrOverflow marks integer time arithmetic that would overflow int64.
	ErrOverflow = errors.New("time arithmetic overflow")
	// ErrTimelineDrift marks a merged timeline exceeding the drift budget.
	ErrTimelineDrift = errors.New("segment timeline drift exceeds 1ms")
)

// mul64 returns a*b or an error when the multiplication overflows int64.
func mul64(a, b int64) (int64, error) {
	if a == 0 || b == 0 {
		return 0, nil
	}
	r := a * b
	if r/a != b {
		return 0, ErrOverflow
	}
	return r, nil
}

// add64 returns a+b or an error when the addition overflows int64.
func add64(a, b int64) (int64, error) {
	r := a + b
	if (b > 0 && r < a) || (b < 0 && r > a) {
		return 0, ErrOverflow
	}
	return r, nil
}

// ScaleToNanos converts value expressed in timescale units-per-second into
// integer nanoseconds using half-up rounding. timescale must be positive.
func ScaleToNanos(value int64, timescale uint32) (int64, error) {
	if timescale == 0 {
		return 0, ErrZeroTimescale
	}
	if value < 0 {
		return 0, ErrInvalidDuration
	}
	ts := int64(timescale)
	num, err := mul64(value, NanoPerSecond)
	if err != nil {
		return 0, err
	}
	q := num / ts
	rem := num % ts
	// compare 2*rem >= ts via rem >= ts-rem to avoid any overflow
	if rem >= ts-rem { // half-up, keeps the per-call error below 1/ts seconds
		q, err = add64(q, 1)
		if err != nil {
			return 0, err
		}
	}
	return q, nil
}

// NanosToScale converts integer nanoseconds back to timescale units with
// half-up rounding. It is the inverse used for RTP clock mapping.
func NanosToScale(nanos int64, timescale uint32) (int64, error) {
	if timescale == 0 {
		return 0, ErrZeroTimescale
	}
	if nanos < 0 {
		return 0, ErrInvalidDuration
	}
	ts := int64(timescale)
	num, err := mul64(nanos, ts)
	if err != nil {
		return 0, err
	}
	q := num / NanoPerSecond
	rem := num % NanoPerSecond
	if rem >= NanoPerSecond-rem {
		q, err = add64(q, 1)
		if err != nil {
			return 0, err
		}
	}
	return q, nil
}

// DecimalSecondsToNanos parses a decimal seconds token (for example an HLS
// EXTINF value) directly into nanoseconds without going through float64.
// More than nine fractional digits are rejected because nanoseconds are the
// smallest representable unit.
func DecimalSecondsToNanos(token string) (int64, error) {
	if token == "" {
		return 0, ErrInvalidDuration
	}
	i := 0
	if token[0] == '-' {
		return 0, ErrInvalidDuration
	}
	if token[0] == '+' {
		i++
		if i == len(token) {
			return 0, ErrInvalidDuration
		}
	}
	var whole, frac int64
	fracDigits := 0
	seenDigit, seenDot := false, false
	for ; i < len(token); i++ {
		c := token[i]
		switch {
		case c >= '0' && c <= '9':
			seenDigit = true
			if !seenDot {
				d := int64(c - '0')
				v, err := mul64(whole, 10)
				if err != nil {
					return 0, err
				}
				whole, err = add64(v, d)
				if err != nil {
					return 0, err
				}
			} else {
				fracDigits++
				if fracDigits > 9 {
					return 0, ErrInvalidDuration
				}
				frac = frac*10 + int64(c-'0')
			}
		case c == '.':
			if seenDot {
				return 0, ErrInvalidDuration
			}
			seenDot = true
		default:
			return 0, ErrInvalidDuration
		}
	}
	if !seenDigit {
		return 0, ErrInvalidDuration
	}
	for ; fracDigits < 9; fracDigits++ {
		frac *= 10
	}
	wholeNs, err := mul64(whole, NanoPerSecond)
	if err != nil {
		return 0, err
	}
	ns, err := add64(wholeNs, frac)
	if err != nil {
		return 0, err
	}
	// Zero is not a valid segment duration; any positive nanosecond count
	// (including sub-second fractions) is accepted.
	if ns <= 0 {
		return 0, ErrInvalidDuration
	}
	return ns, nil
}

// SegmentTime pairs a segment ordinal with its rounded nanosecond duration.
type SegmentTime struct {
	Index         int
	DurationNanos int64
}

// Timeline accumulates segments belonging to one representation. It keeps
// both the rounded nanosecond total and the exact rational residual so the
// cumulative drift is always known.
type Timeline struct {
	timescale uint32
	// residualNum / timescale is the exact residual in nanoseconds:
	// residualNum = sum(raw*1e9) - sum(roundedNanos*timescale).
	residualNum int64
	total       int64
	segments    []SegmentTime
}

// NewTimeline creates a timeline bound to the given positive timescale.
func NewTimeline(timescale uint32) (*Timeline, error) {
	if timescale == 0 {
		return nil, ErrZeroTimescale
	}
	return &Timeline{timescale: timescale}, nil
}

// Add appends one segment expressed in raw timescale units and returns its
// rounded nanosecond duration. It fails on overflow or drift > 1ms.
func (t *Timeline) Add(index, rawUnits int64) (int64, error) {
	if rawUnits <= 0 {
		return 0, ErrInvalidDuration
	}
	nanos, err := ScaleToNanos(rawUnits, t.timescale)
	if err != nil {
		return 0, err
	}
	exact, err := mul64(rawUnits, NanoPerSecond)
	if err != nil {
		return 0, err
	}
	rounded, err := mul64(nanos, int64(t.timescale))
	if err != nil {
		return 0, err
	}
	diff, err := add64(exact, -rounded)
	if err != nil {
		return 0, err
	}
	t.residualNum, err = add64(t.residualNum, diff)
	if err != nil {
		return 0, err
	}
	if t.driftLocked() > MaxTimelineDriftNanos {
		return 0, ErrTimelineDrift
	}
	t.total, err = add64(t.total, nanos)
	if err != nil {
		return 0, err
	}
	t.segments = append(t.segments, SegmentTime{Index: int(index), DurationNanos: nanos})
	return nanos, nil
}

func abs64(v int64) int64 {
	if v < 0 {
		if v == math.MinInt64 {
			return math.MaxInt64
		}
		return -v
	}
	return v
}

// driftLocked converts the rational residual into an absolute nanosecond
// bound. The division itself cannot overflow because |residual| is bounded
// by the per-segment rounding error times the segment count.
func (t *Timeline) driftLocked() int64 {
	return abs64(t.residualNum) / int64(t.timescale)
}

// DriftNanos returns the current absolute cumulative drift in nanoseconds.
func (t *Timeline) DriftNanos() int64 { return t.driftLocked() }

// TotalNanos returns the accumulated rounded segment duration.
func (t *Timeline) TotalNanos() int64 { return t.total }

// Segments returns the accumulated segment durations in playlist order.
func (t *Timeline) Segments() []SegmentTime {
	out := make([]SegmentTime, len(t.segments))
	copy(out, t.segments)
	return out
}
