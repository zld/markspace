// Package clock converts between media time bases (RTP clock ticks, edit-unit
// durations) and exact rational nanoseconds. All arithmetic is kept rational
// so that non-integer rates never silently lose precision; values that do not
// fit in int64 nanoseconds are rejected with a unified fault.
package clock

import (
	"math/big"

	"relayctl/internal/fault"
)

// Rate is a rational media clock rate expressed as ticks per second.
// A 90 kHz video clock is Rate{Num: 90000, Den: 1}; a 29.97 fps edit rate
// is Rate{Num: 30000, Den: 1001}.
type Rate struct {
	Num uint64
	Den uint64
}

// Common rates used by the self-generated samples.
var (
	Rate90kHz = Rate{Num: 90000, Den: 1}
	Rate48kHz = Rate{Num: 48000, Den: 1}
)

// Valid rejects zero or overflow-prone time bases.
func (r Rate) Valid() bool {
	return r.Num > 0 && r.Den > 0
}

// Fraction is an exact rational quantity of nanoseconds.
type Fraction struct {
	Num int64
	Den int64 // always positive
}

// nanosPerSecond is 1e9 as a big.Int, reused by the conversion helpers.
var nanosPerSecond = big.NewInt(1_000_000_000)

// maxInt64 / minInt64 as big.Int values for range checks.
var (
	bigMaxInt64 = big.NewInt(0).SetUint64(1<<63 - 1)
	bigMinInt64 = big.NewInt(0).Neg(big.NewInt(0).SetUint64(1 << 63))
)

// TicksToNanos converts ticks counted at rate r into exact nanoseconds:
//
//	nanos = ticks * 1e9 * Den / Num
//
// It returns UNCONVERTIBLE_TIMESTAMP when the rate is invalid, the
// denominator collapses to zero, or the result overflows int64.
func TicksToNanos(ticks int64, r Rate) (Fraction, error) {
	if !r.Valid() {
		return Fraction{}, fault.New(fault.CodeInvalidTimebase,
			"rate must have positive numerator and denominator, got %d/%d", r.Num, r.Den)
	}
	num := big.NewInt(ticks)
	num.Mul(num, nanosPerSecond)
	num.Mul(num, new(big.Int).SetUint64(r.Den))
	den := new(big.Int).SetUint64(r.Num)
	return makeFraction(num, den)
}

// Multiply scales a fraction by a signed rational factor n/d, keeping the
// result exact. Overflow is reported as UNCONVERTIBLE_TIMESTAMP.
func (f Fraction) Multiply(n, d int64) (Fraction, error) {
	if d == 0 {
		return Fraction{}, fault.New(fault.CodeUnconvertibleTS, "zero divisor in fraction multiply")
	}
	num := big.NewInt(f.Num)
	num.Mul(num, big.NewInt(n))
	den := big.NewInt(f.Den)
	den.Mul(den, big.NewInt(d))
	return makeFraction(num, den)
}

// Add returns the exact sum of two nanosecond fractions.
func (f Fraction) Add(o Fraction) (Fraction, error) {
	num := new(big.Int).Mul(big.NewInt(f.Num), big.NewInt(o.Den))
	num.Add(num, new(big.Int).Mul(big.NewInt(o.Num), big.NewInt(f.Den)))
	den := new(big.Int).Mul(big.NewInt(f.Den), big.NewInt(o.Den))
	return makeFraction(num, den)
}

// Sub returns the exact difference of two nanosecond fractions.
func (f Fraction) Sub(o Fraction) (Fraction, error) {
	num := new(big.Int).Mul(big.NewInt(f.Num), big.NewInt(o.Den))
	num.Sub(num, new(big.Int).Mul(big.NewInt(o.Num), big.NewInt(f.Den)))
	den := new(big.Int).Mul(big.NewInt(f.Den), big.NewInt(o.Den))
	return makeFraction(num, den)
}

// Cmp returns -1, 0 or 1 like big.Int.Cmp.
func (f Fraction) Cmp(o Fraction) int {
	l := new(big.Int).Mul(big.NewInt(f.Num), big.NewInt(o.Den))
	r := new(big.Int).Mul(big.NewInt(o.Num), big.NewInt(f.Den))
	return l.Cmp(r)
}

// Sign returns the sign of the fraction.
func (f Fraction) Sign() int {
	switch {
	case f.Num == 0:
		return 0
	case (f.Num < 0) != (f.Den < 0):
		return -1
	default:
		return 1
	}
}

// Round returns the nearest whole nanosecond, halves rounded away from zero.
func (f Fraction) Round() int64 {
	q, rem := new(big.Int), new(big.Int)
	num, den := big.NewInt(f.Num), big.NewInt(f.Den)
	q.QuoRem(num, den, rem)
	twice := new(big.Int).Abs(rem)
	twice.Mul(twice, big.NewInt(2))
	if twice.Cmp(new(big.Int).Abs(den)) >= 0 {
		if num.Sign() < 0 {
			q.Sub(q, big.NewInt(1))
		} else {
			q.Add(q, big.NewInt(1))
		}
	}
	return q.Int64()
}

// Int64 returns the exact value only when the fraction is integral; otherwise
// it reports UNCONVERTIBLE_TIMESTAMP.
func (f Fraction) Int64() (int64, error) {
	num, den := big.NewInt(f.Num), big.NewInt(f.Den)
	if new(big.Int).Mod(num, den).Sign() != 0 {
		return 0, fault.New(fault.CodeUnconvertibleTS,
			"%d/%d ns is not an integral number of nanoseconds", f.Num, f.Den)
	}
	r := new(big.Int).Quo(num, den)
	if r.Cmp(bigMaxInt64) > 0 || r.Cmp(bigMinInt64) < 0 {
		return 0, fault.New(fault.CodeUnconvertibleTS, "nanosecond value %s overflows int64", r.String())
	}
	return r.Int64(), nil
}

// String renders the fraction, reduced for readability.
func (f Fraction) String() string {
	g := new(big.Int).GCD(nil, nil, big.NewInt(abs64(f.Num)), big.NewInt(abs64(f.Den)))
	n, d := f.Num/g.Int64(), f.Den/g.Int64()
	if d < 0 {
		n, d = -n, -d
	}
	if d == 1 {
		return itoa(n) + "ns"
	}
	return itoa(n) + "/" + itoa(d) + "ns"
}

func makeFraction(num, den *big.Int) (Fraction, error) {
	if den.Sign() == 0 {
		return Fraction{}, fault.New(fault.CodeUnconvertibleTS, "zero denominator in time conversion")
	}
	if den.Sign() < 0 {
		num.Neg(num)
		den.Neg(den)
	}
	// Range-check the real value num/den (den > 0), not the unreduced
	// numerator: e.g. 2e18/2 is a perfectly valid int64 quantity.
	if num.Cmp(new(big.Int).Mul(bigMaxInt64, den)) > 0 ||
		num.Cmp(new(big.Int).Mul(bigMinInt64, den)) < 0 {
		return Fraction{}, fault.New(fault.CodeUnconvertibleTS,
			"nanosecond value %s/%s overflows int64", num.String(), den.String())
	}
	g := new(big.Int).GCD(nil, nil, new(big.Int).Abs(num), den)
	num.Quo(num, g)
	den.Quo(den, g)
	return Fraction{Num: num.Int64(), Den: den.Int64()}, nil
}

func abs64(v int64) int64 {
	if v < 0 {
		return -v
	}
	return v
}

func itoa(v int64) string { return big.NewInt(v).String() }
