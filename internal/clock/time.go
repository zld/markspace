// Package clock provides mediacross' single source of truth for time.
//
// Every timestamp that enters the pipeline is converted exactly once, from its
// native tick scale into an exact rational number of seconds, and is then
// carried as a Timestamp value. Downstream subsystems read the converted value
// instead of accumulating deltas on their own; that is what keeps a sample's
// output position traceable to its original offset.
package clock

import (
	"fmt"
	"math"
	"math/big"

	"mediacross/internal/report"
)

// Rational is an exact, normalised fraction with a positive denominator.
// The zero value is not meaningful; construct values with NewRational or the
// arithmetic methods.
type Rational struct {
	Num int64
	Den int64
}

// ErrZeroDenominator is returned when a rational is constructed with Den == 0.
var ErrZeroDenominator = fmt.Errorf("rational denominator is zero")

// NewRational builds a normalised rational. The denominator must be positive.
func NewRational(num, den int64) (Rational, error) {
	if den == 0 {
		return Rational{}, report.New(report.StageClock, report.ClassInvalidTimestamp, "zero denominator").
			Wrap(ErrZeroDenominator)
	}
	if den < 0 {
		num, den = -num, -den
	}
	g := gcd(num, den)
	return Rational{Num: num / g, Den: den / g}, nil
}

// MustRational is NewRational for compile-time constants.
func MustRational(num, den int64) Rational {
	r, err := NewRational(num, den)
	if err != nil {
		panic(err)
	}
	return r
}

// Zero is the additive identity.
func Zero() Rational { return Rational{Num: 0, Den: 1} }

// FromInt converts an integer to a rational.
func FromInt(v int64) Rational { return Rational{Num: v, Den: 1} }

// IsZero reports whether r == 0.
func (r Rational) IsZero() bool { return r.Num == 0 }

// Sign returns -1, 0 or +1.
func (r Rational) Sign() int {
	switch {
	case r.Num < 0:
		return -1
	case r.Num > 0:
		return 1
	default:
		return 0
	}
}

// Neg returns -r.
func (r Rational) Neg() Rational { return Rational{Num: -r.Num, Den: r.Den} }

// IsValid reports whether the rational carries a meaningful denominator. The
// zero value is treated as zero by the arithmetic helpers so that Timestamp's
// zero value remains usable.
func (r Rational) IsValid() bool { return r.Den != 0 }

func (r Rational) rat() *big.Rat {
	if r.Den == 0 {
		return new(big.Rat)
	}
	return new(big.Rat).SetFrac64(r.Num, r.Den)
}

func fromRat(x *big.Rat) (Rational, error) {
	if !x.Num().IsInt64() || !x.Denom().IsInt64() {
		return Rational{}, report.New(report.StageClock, report.ClassInvalidTimestamp, "rational overflows int64")
	}
	return NewRational(x.Num().Int64(), x.Denom().Int64())
}

// Add returns r + o.
func (r Rational) Add(o Rational) (Rational, error) {
	return fromRat(new(big.Rat).Add(r.rat(), o.rat()))
}

// Sub returns r - o.
func (r Rational) Sub(o Rational) (Rational, error) {
	return fromRat(new(big.Rat).Sub(r.rat(), o.rat()))
}

// Mul returns r * o.
func (r Rational) Mul(o Rational) (Rational, error) {
	return fromRat(new(big.Rat).Mul(r.rat(), o.rat()))
}

// MulInt returns r * k.
func (r Rational) MulInt(k int64) (Rational, error) {
	return fromRat(new(big.Rat).Mul(r.rat(), new(big.Rat).SetInt64(k)))
}

// Cmp returns -1 if r < o, 0 if equal, +1 if r > o.
func (r Rational) Cmp(o Rational) int { return r.rat().Cmp(o.rat()) }

// Float returns an approximate value; use it only for display, never for
// comparisons that must be exact.
func (r Rational) Float() float64 {
	f, _ := new(big.Rat).SetFrac64(r.Num, r.Den).Float64()
	return f
}

// String renders the rational in canonical "num/den" form.
func (r Rational) String() string { return fmt.Sprintf("%d/%d", r.Num, r.Den) }

// RescaleRounded converts r to integer ticks at the given scale using
// round-half-away-from-zero. The absolute error is at most half a tick.
func (r Rational) RescaleRounded(scale uint32) (int64, error) {
	if scale == 0 {
		return 0, report.New(report.StageClock, report.ClassInvalidTimestamp, "output timescale is zero")
	}
	num := new(big.Int).Mul(big.NewInt(r.Num), big.NewInt(int64(scale)))
	den := big.NewInt(r.Den)
	// Round half away from zero: (2*num + sign*den) / (2*den) using integer
	// division truncated toward zero.
	twiceNum := new(big.Int).Mul(num, big.NewInt(2))
	twiceDen := new(big.Int).Mul(den, big.NewInt(2))
	if twiceNum.Sign() < 0 {
		twiceNum.Sub(twiceNum, den)
	} else {
		twiceNum.Add(twiceNum, den)
	}
	q := new(big.Int).Quo(twiceNum, twiceDen)
	if !q.IsInt64() {
		return 0, report.New(report.StageClock, report.ClassInvalidTimestamp, "rescaled timestamp overflows int64")
	}
	return q.Int64(), nil
}

// RescaleExact converts r to integer ticks at the given scale, returning
// ErrInexact when the value cannot be represented without loss.
func (r Rational) RescaleExact(scale uint32) (int64, error) {
	if scale == 0 {
		return 0, report.New(report.StageClock, report.ClassInvalidTimestamp, "output timescale is zero")
	}
	num := new(big.Int).Mul(big.NewInt(r.Num), big.NewInt(int64(scale)))
	q, rem := new(big.Int).QuoRem(num, big.NewInt(r.Den), new(big.Int))
	if rem.Sign() != 0 {
		return 0, report.New(report.StageClock, report.ClassTimebaseAmbiguity,
			"value %s is not exactly representable at timescale %d", r, scale).Wrap(ErrInexact)
	}
	if !q.IsInt64() {
		return 0, report.New(report.StageClock, report.ClassInvalidTimestamp, "rescaled timestamp overflows int64")
	}
	return q.Int64(), nil
}

// ErrInexact indicates a lossy rescale was requested via RescaleExact.
var ErrInexact = fmt.Errorf("value not exactly representable")

// MicrosRounded returns the value in microseconds, rounded to nearest.
func (r Rational) MicrosRounded() (int64, error) {
	return r.RescaleRounded(1_000_000)
}

// DurationWithin reports whether |a-b| <= tolerance exactly.
func DurationWithin(a, b, tolerance Rational) bool {
	d, err := a.Sub(b)
	if err != nil {
		return false
	}
	if d.Sign() < 0 {
		d = d.Neg()
	}
	return d.Cmp(tolerance) <= 0
}

// OneMicrosecond is the acceptance tolerance for output duration error.
func OneMicrosecond() Rational { return Rational{Num: 1, Den: 1_000_000} }

// Timestamp records a sample's time at every stage the pipeline needs:
// the raw tick value as read, the same value after modular repair, the exact
// rational media value including any source-switch correction, and the final
// value in the output timescale. Subsystems must carry this record rather than
// recomputing positions from deltas.
type Timestamp struct {
	raw      int64
	scale    uint32
	fixed    int64
	wraps    int64
	corr     Rational
	outScale uint32
	outTicks int64
}

// NewTimestamp validates raw and converts it once at its native scale. The
// output scale defaults to the input scale; call WithOutputScale to change it.
func NewTimestamp(raw int64, scale uint32) (Timestamp, error) {
	if scale == 0 {
		return Timestamp{}, report.New(report.StageClock, report.ClassInvalidTimestamp,
			"input timescale is zero")
	}
	if raw < 0 {
		return Timestamp{}, report.New(report.StageClock, report.ClassInvalidTimestamp,
			"negative presentation timestamp %d", raw)
	}
	t := Timestamp{raw: raw, scale: scale, fixed: raw, outScale: scale}
	return t.normalize()
}

// Raw returns the presentation timestamp exactly as it appeared in the input.
func (t Timestamp) Raw() int64 { return t.raw }

// Scale returns the input timescale (ticks per second).
func (t Timestamp) Scale() uint32 { return t.scale }

// Fixed returns the timestamp after modular expansion, in the input timescale.
func (t Timestamp) Fixed() int64 { return t.fixed }

// Wraps returns how many modular periods were added while expanding.
func (t Timestamp) Wraps() int64 { return t.wraps }

// Correction returns the exact offset added when crossing a source boundary.
func (t Timestamp) Correction() Rational { return t.corr }

// OutScale returns the output timescale.
func (t Timestamp) OutScale() uint32 { return t.outScale }

// OutTicks returns the media value (fixed time plus correction) expressed in
// the output timescale.
func (t Timestamp) OutTicks() int64 { return t.outTicks }

// FixedValue returns the exact media value before any boundary correction.
func (t Timestamp) FixedValue() (Rational, error) {
	return NewRational(t.fixed, int64(t.scale))
}

// MediaValue returns the exact media value including the boundary correction.
func (t Timestamp) MediaValue() (Rational, error) {
	v, err := NewRational(t.fixed, int64(t.scale))
	if err != nil {
		return Rational{}, err
	}
	return v.Add(t.corr)
}

// WithFixed returns a copy with the repaired (unwrapped) tick value. The
// output ticks are recomputed from the single canonical media value.
func (t Timestamp) WithFixed(fixed int64, wraps int64) (Timestamp, error) {
	if fixed < 0 {
		return Timestamp{}, report.New(report.StageClock, report.ClassInvalidTimestamp,
			"negative repaired timestamp %d", fixed)
	}
	c := t
	c.fixed = fixed
	c.wraps = wraps
	return c.normalize()
}

// WithCorrection returns a copy shifted by corr seconds (used at source
// switches), recorded in the output timescale.
func (t Timestamp) WithCorrection(corr Rational, outScale uint32) (Timestamp, error) {
	if outScale == 0 {
		return Timestamp{}, report.New(report.StageClock, report.ClassInvalidTimestamp, "output timescale is zero")
	}
	c := t
	c.corr = corr
	c.outScale = outScale
	return c.normalize()
}

// WithOutputScale returns a copy rendered at a different output timescale
// without changing the underlying media value.
func (t Timestamp) WithOutputScale(outScale uint32) (Timestamp, error) {
	if outScale == 0 {
		return Timestamp{}, report.New(report.StageClock, report.ClassInvalidTimestamp, "output timescale is zero")
	}
	c := t
	c.outScale = outScale
	return c.normalize()
}

// normalize derives outTicks from the single canonical media value.
func (t Timestamp) normalize() (Timestamp, error) {
	v, err := t.MediaValue()
	if err != nil {
		return Timestamp{}, err
	}
	ticks, err := v.RescaleRounded(t.outScale)
	if err != nil {
		return Timestamp{}, err
	}
	if ticks < 0 {
		return Timestamp{}, report.New(report.StageClock, report.ClassInvalidTimestamp,
			"negative output timestamp %d", ticks)
	}
	t.outTicks = ticks
	return t, nil
}

// DurationTo returns the exact signed media duration from t to other.
func (t Timestamp) DurationTo(other Timestamp) (Rational, error) {
	a, err := t.MediaValue()
	if err != nil {
		return Rational{}, err
	}
	b, err := other.MediaValue()
	if err != nil {
		return Rational{}, err
	}
	return b.Sub(a)
}

// CommonScale returns the least common multiple of the supplied timescales.
// Using it as the output timescale makes every input duration exactly
// representable at the output, so duration error is zero rather than merely
// bounded.
func CommonScale(scales []uint32) (uint32, error) {
	if len(scales) == 0 {
		return 0, report.New(report.StageClock, report.ClassInvalidTimestamp, "no timescales supplied")
	}
	l := uint64(1)
	for _, s := range scales {
		if s == 0 {
			return 0, report.New(report.StageClock, report.ClassInvalidTimestamp, "timescale is zero")
		}
		g := uint64(gcd(int64(l), int64(s)))
		next := l / g * uint64(s)
		if next > math.MaxUint32 {
			return 0, report.New(report.StageClock, report.ClassTimebaseAmbiguity,
				"common timescale overflows uint32 (%d over %d)", next, math.MaxUint32)
		}
		l = next
	}
	return uint32(l), nil
}

func gcd(a, b int64) int64 {
	if a < 0 {
		a = -a
	}
	if b < 0 {
		b = -b
	}
	for b != 0 {
		a, b = b, a%b
	}
	if a == 0 {
		return 1
	}
	return a
}
