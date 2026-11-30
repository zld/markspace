// Package clock maps between the integer tick domains used by transport
// events (RTP timestamps), container sample tables (track timescale) and a
// canonical rational media time in seconds.
//
// All conversions use integer or arbitrary-precision rational arithmetic.
// A value that cannot be represented exactly in the target domain is reported
// with fault.CodeUnrepresentable instead of being silently rounded.
package clock

import (
	"math/big"

	"mediakernel/internal/fault"
)

// Rat is an exact rational number (numerator/denominator, denominator > 0).
type Rat struct {
	num *big.Rat
}

// NewRat builds n/d. d must be positive.
func NewRat(n, d int64) (Rat, error) {
	if d <= 0 {
		return Rat{}, fault.New(fault.CodeBadArgument, "non-positive denominator %d", d)
	}
	return Rat{num: big.NewRat(n, d)}, nil
}

// NewRatInt builds a whole-number rational.
func NewRatInt(n int64) Rat { return Rat{num: big.NewRat(n, 1)} }

// Num returns the numerator.
func (r Rat) Num() int64 { return r.num.Num().Int64() }

// Den returns the denominator (always positive).
func (r Rat) Den() int64 { return r.num.Denom().Int64() }

// String renders the rational as "n/d" (or "n" when integral).
func (r Rat) String() string { return r.num.RatString() }

// Equal reports whether two rationals represent the same value.
func (r Rat) Equal(o Rat) bool { return r.num.Cmp(o.num) == 0 }

// Cmp returns -1, 0 or 1 like big.Rat.Cmp.
func (r Rat) Cmp(o Rat) int { return r.num.Cmp(o.num) }

// Mul returns r*o exactly.
func (r Rat) Mul(o Rat) Rat { return Rat{num: new(big.Rat).Mul(r.num, o.num)} }

// Add returns r+o exactly.
func (r Rat) Add(o Rat) Rat { return Rat{num: new(big.Rat).Add(r.num, o.num)} }

// Sub returns r-o exactly.
func (r Rat) Sub(o Rat) Rat { return Rat{num: new(big.Rat).Sub(r.num, o.num)} }

// IsZero reports whether the value is zero.
func (r Rat) IsZero() bool { return r.num.Sign() == 0 }

// Timeline binds a tick domain (e.g. a track timescale of 90000 ticks per
// second, or an RTP clock of 48000 Hz) to canonical seconds.
type Timeline struct {
	ticksPerSecond uint32
}

// New builds a Timeline. timescale must be positive.
func New(timescale uint32) (*Timeline, error) {
	if timescale == 0 {
		return nil, fault.New(fault.CodeBadArgument, "zero timescale")
	}
	return &Timeline{ticksPerSecond: timescale}, nil
}

// Timescale returns the ticks-per-second of this domain.
func (t *Timeline) Timescale() uint32 { return t.ticksPerSecond }

// ToSeconds converts a tick count to exact rational seconds.
func (t *Timeline) ToSeconds(ticks int64) (Rat, error) {
	return NewRat(ticks, int64(t.ticksPerSecond))
}

// FromSeconds converts exact rational seconds to a tick count. The result
// must be integral and fit int64, otherwise CodeUnrepresentable is returned.
func (t *Timeline) FromSeconds(sec Rat) (int64, error) {
	return MulDiv(sec.Num(), int64(t.ticksPerSecond), sec.Den())
}

// MulDiv computes (a*b)/c exactly, requiring an integral result that fits
// int64. It is the single primitive used for cross-domain conversion so the
// overflow and non-representability rules live in one place.
func MulDiv(a, b, c int64) (int64, error) {
	if c == 0 {
		return 0, fault.New(fault.CodeBadArgument, "zero divisor in MulDiv")
	}
	p := new(big.Int).Mul(big.NewInt(a), big.NewInt(b))
	q, rem := new(big.Int).QuoRem(p, big.NewInt(c), new(big.Int))
	if rem.Sign() != 0 {
		return 0, fault.New(fault.CodeUnrepresentable,
			"(%d*%d)/%d is not integral", a, b, c)
	}
	if !q.IsInt64() {
		return 0, fault.New(fault.CodeUnrepresentable,
			"(%d*%d)/%d overflows int64", a, b, c)
	}
	return q.Int64(), nil
}

// Convert maps a tick value from one timeline to another, requiring an exact
// integral result in the destination domain.
func Convert(ticks int64, from, to *Timeline) (int64, error) {
	if from == nil || to == nil {
		return 0, fault.New(fault.CodeBadArgument, "nil timeline in Convert")
	}
	return MulDiv(ticks, int64(to.ticksPerSecond), int64(from.ticksPerSecond))
}
