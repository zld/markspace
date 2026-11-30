package core

import (
	"math"
	"math/bits"
)

// SecondsToNanos is the number of nanoseconds in one second.
const SecondsToNanos = int64(1_000_000_000)

// Rational is a media clock stated as Num/Den ticks per second. All media
// time is converted to nanoseconds through one of these values so the chosen
// timebase is explicit and covered by tests.
type Rational struct {
	Num int64
	Den int64
}

// NewRational validates a clock rate. Both terms must be positive and the
// denominator must be small enough that Den*1e9 fits in uint64, keeping every
// tick conversion free of silent wraparound.
func NewRational(num, den int64) (Rational, error) {
	if num <= 0 || den <= 0 {
		return Rational{}, NewError(CodeTimebaseInvalid, PhaseClock,
			"clock rate %d/%d is not positive", num, den)
	}
	if uint64(den) > math.MaxUint64/uint64(SecondsToNanos) {
		return Rational{}, NewError(CodeTimebaseInvalid, PhaseClock,
			"clock denominator %d exceeds the supported range", den)
	}
	return Rational{Num: num, Den: den}, nil
}

// Valid reports whether both terms are positive.
func (r Rational) Valid() bool { return r.Num > 0 && r.Den > 0 }

// Reduced returns the clock rate in lowest terms.
func (r Rational) Reduced() Rational {
	if !r.Valid() {
		return r
	}
	g := gcd(r.Num, r.Den)
	return Rational{Num: r.Num / g, Den: r.Den / g}
}

// String renders the rate for diagnostics.
func (r Rational) String() string {
	if r.Den == 1 {
		return itoa(r.Num)
	}
	return itoa(r.Num) + "/" + itoa(r.Den)
}

// mulDiv returns floor(a*b/c) for non-negative a, b and positive c, using
// 128-bit intermediates, plus the division remainder. ok is false when the
// quotient would not fit in uint64.
func mulDiv(a, b, c uint64) (q, rem uint64, ok bool) {
	if c == 0 {
		return 0, 0, false
	}
	hi, lo := bits.Mul64(a, b)
	if hi >= c {
		return 0, 0, false
	}
	q, rem = bits.Div64(hi, lo, c)
	return q, rem, true
}

// ToNanos converts a tick count at this rate to nanoseconds, rounding half
// away from zero. Out-of-range input or output is reported as CodeTimeOverflow
// instead of wrapping.
func (r Rational) ToNanos(ticks int64) (int64, error) {
	if !r.Valid() {
		return 0, NewError(CodeTimebaseInvalid, PhaseClock,
			"clock rate %d/%d is not usable for conversion", r.Num, r.Den)
	}
	if ticks == 0 {
		return 0, nil
	}
	neg := ticks < 0
	var mag uint64
	if neg {
		mag = uint64(-(ticks + 1)) + 1
	} else {
		mag = uint64(ticks)
	}
	factor := uint64(r.Den) * uint64(SecondsToNanos)
	q, rem, ok := mulDiv(mag, factor, uint64(r.Num))
	if !ok {
		return 0, timeOverflow(r, ticks)
	}
	if rem*2 >= uint64(r.Num) {
		q++
	}
	if q > math.MaxInt64 {
		return 0, timeOverflow(r, ticks)
	}
	n := int64(q)
	if neg {
		n = -n
	}
	return n, nil
}

// ToNanosUnsigned converts an unsigned tick count (for example a tfdt base
// decode time), reporting CodeTimeOverflow when the result exceeds int64.
func (r Rational) ToNanosUnsigned(ticks uint64) (int64, error) {
	if ticks > math.MaxInt64 {
		return 0, NewError(CodeTimeOverflow, PhaseClock,
			"tick count %d at rate %d/%d exceeds int64", ticks, r.Num, r.Den)
	}
	return r.ToNanos(int64(ticks))
}

// FromNanos converts a nanosecond instant back to ticks, truncating toward
// zero. It is the inverse of ToNanos up to rounding and is used by tests and
// diagnostics.
func (r Rational) FromNanos(ns int64) (int64, error) {
	if !r.Valid() {
		return 0, NewError(CodeTimebaseInvalid, PhaseClock,
			"clock rate %d/%d is not usable for conversion", r.Num, r.Den)
	}
	if ns == 0 {
		return 0, nil
	}
	neg := ns < 0
	var mag uint64
	if neg {
		mag = uint64(-(ns + 1)) + 1
	} else {
		mag = uint64(ns)
	}
	factor := uint64(r.Den) * uint64(SecondsToNanos)
	q, _, ok := mulDiv(mag, uint64(r.Num), factor)
	if !ok || q > math.MaxInt64 {
		return 0, NewError(CodeTimeOverflow, PhaseClock,
			"nanoseconds %d at rate %d/%d do not fit in ticks", ns, r.Num, r.Den)
	}
	out := int64(q)
	if neg {
		out = -out
	}
	return out, nil
}

// MediaClock is a rational clock with a nanosecond origin. It maps media ticks
// onto the shared timeline as ns = Origin + ToNanos(ticks).
type MediaClock struct {
	Rate   Rational
	Origin int64
}

// NewMediaClock builds a clock at num/den ticks per second with the given
// nanosecond origin.
func NewMediaClock(num, den int64, origin int64) (MediaClock, error) {
	r, err := NewRational(num, den)
	if err != nil {
		return MediaClock{}, err
	}
	return MediaClock{Rate: r, Origin: origin}, nil
}

// ToNanos maps signed media ticks onto shared-timeline nanoseconds.
func (c MediaClock) ToNanos(ticks int64) (int64, error) {
	rel, err := c.Rate.ToNanos(ticks)
	if err != nil {
		return 0, err
	}
	sum, ok := SafeAdd(c.Origin, rel)
	if !ok {
		return 0, NewError(CodeTimeOverflow, PhaseClock,
			"origin %d plus media time %d overflows int64", c.Origin, rel)
	}
	return sum, nil
}

// ToNanosUnsigned maps unsigned media ticks onto shared-timeline nanoseconds.
func (c MediaClock) ToNanosUnsigned(ticks uint64) (int64, error) {
	rel, err := c.Rate.ToNanosUnsigned(ticks)
	if err != nil {
		return 0, err
	}
	sum, ok := SafeAdd(c.Origin, rel)
	if !ok {
		return 0, NewError(CodeTimeOverflow, PhaseClock,
			"origin %d plus media time %d overflows int64", c.Origin, rel)
	}
	return sum, nil
}

// Valid reports whether the clock can be used.
func (c MediaClock) Valid() bool { return c.Rate.Valid() }

// SafeAdd reports a+b and whether it fits in int64.
func SafeAdd(a, b int64) (int64, bool) {
	if b > 0 && a > math.MaxInt64-b {
		return 0, false
	}
	if b < 0 && a < math.MinInt64-b {
		return 0, false
	}
	return a + b, true
}

func timeOverflow(r Rational, ticks int64) error {
	return NewError(CodeTimeOverflow, PhaseClock,
		"tick count %d at rate %d/%d does not fit in int64 nanoseconds", ticks, r.Num, r.Den)
}

func gcd(a, b int64) int64 {
	for b != 0 {
		a, b = b, a%b
	}
	if a < 0 {
		return -a
	}
	return a
}

func itoa(v int64) string {
	if v == 0 {
		return "0"
	}
	neg := v < 0
	var buf [20]byte
	i := len(buf)
	u := uint64(v)
	if neg {
		u = uint64(-(v + 1)) + 1
	}
	for u > 0 {
		i--
		buf[i] = byte('0' + u%10)
		u /= 10
	}
	if neg {
		i--
		buf[i] = '-'
	}
	return string(buf[i:])
}
