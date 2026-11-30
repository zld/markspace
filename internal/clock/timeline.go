// Package clock defines the unified integer media time scale shared by RTP
// tracks, RTCP reports and MP4 fragments. All boundary arithmetic is integer
// or rational; floating point is never used for packet positioning.
package clock

import "errors"

// MediaTick is one tick on the unified media timeline. One second contains
// MediaRate ticks.
type MediaTick int64

const (
	// MediaRate is the ticks-per-second rate of the unified timeline. It is
	// divisible by every common RTP clock rate (8000, 16000, 24000, 44100 is
	// handled via rational conversion, 48000, 90000).
	MediaRate int64 = 90000

	// MaxTick bounds every value placed on the unified timeline. Expansions
	// that would exceed it are reported instead of silently overflowing.
	MaxTick MediaTick = 1 << 62
)

// ErrOverflow and ErrInvalidScale mark boundary-math failures that must be
// surfaced as structured errors by callers.
var (
	ErrOverflow     = errors.New("clock: expanded value overflows media tick range")
	ErrInvalidScale = errors.New("clock: rational scale must have positive numerator and denominator")
)

// Rational maps values measured in a source clock onto the unified timeline.
// A source running at rate r Hz converts with Rational{Num: MediaRate, Den: r}:
//
//	unified = value * Num / Den
//
// The division truncates toward zero, matching integer timeline semantics.
type Rational struct {
	Num int64
	Den int64
}

// Valid reports whether the scale is usable.
func (r Rational) Valid() bool { return r.Num > 0 && r.Den > 0 }

// Convert maps one source-clock value to a unified media tick, rejecting
// non-positive scales and results outside [-MaxTick, MaxTick].
func (r Rational) Convert(value int64) (MediaTick, error) {
	if !r.Valid() {
		return 0, ErrInvalidScale
	}
	// Detect value*Num overflow before multiplying.
	if value != 0 {
		if value > 0 && value > (1<<62)/r.Num {
			return 0, ErrOverflow
		}
		if value < 0 && value < -((1<<62)/r.Num) {
			return 0, ErrOverflow
		}
	}
	scaled := value * r.Num
	q := scaled / r.Den
	if q > int64(MaxTick) || q < -int64(MaxTick) {
		return 0, ErrOverflow
	}
	return MediaTick(q), nil
}

// Add returns t+d, rejecting results outside the representable range.
func Add(t MediaTick, d MediaTick) (MediaTick, error) {
	r := t + d
	if (r > t) != (d > 0) && d != 0 {
		return 0, ErrOverflow
	}
	if r > MaxTick || r < -MaxTick {
		return 0, ErrOverflow
	}
	return r, nil
}

// AbsDelta returns |b-a| on the unified timeline.
func AbsDelta(a, b MediaTick) MediaTick {
	if b >= a {
		return b - a
	}
	return a - b
}
