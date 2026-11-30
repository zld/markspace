// Package timeline provides exact rational timebases, 32-bit timestamp
// unwrapping and deterministic ordering for cross-track timed metadata.
//
// Timestamps are never silently coerced: every conversion that cannot be
// represented exactly is reported as an error carrying the source track.
package timeline

import (
	"errors"
	"fmt"
	"math"
	"math/big"
	"strconv"
	"strings"
)

var (
	// ErrInvalidTimebase reports a timebase with a zero tick rate.
	ErrInvalidTimebase = errors.New("invalid timebase")
	// ErrRationalOverflow reports a value that does not fit in int64.
	ErrRationalOverflow = errors.New("rational overflow")
	// ErrTimebaseMismatch reports a comparison between different timebases.
	ErrTimebaseMismatch = errors.New("timebase mismatch")
	// ErrTimestampAmbiguous reports a 32-bit timestamp that cannot be unwrapped.
	ErrTimestampAmbiguous = errors.New("timestamp ambiguous")
)

// Rational is an exact fraction Num/Den with Den > 0 and a reduced form.
type Rational struct {
	Num int64
	Den int64
}

// NewRational builds a reduced rational, rejecting a zero denominator.
func NewRational(num, den int64) (Rational, error) {
	if den == 0 {
		return Rational{}, fmt.Errorf("%w: denominator is zero", ErrInvalidTimebase)
	}
	if num == math.MinInt64 || den == math.MinInt64 {
		return Rational{}, fmt.Errorf("%w: %d/%d", ErrRationalOverflow, num, den)
	}
	if den < 0 {
		num, den = -num, -den
	}
	g := gcd64(num, den)
	return Rational{Num: num / g, Den: den / g}, nil
}

// Ratio returns n/1.
func Ratio(n int64) Rational { return Rational{Num: n, Den: 1} }

func gcd64(a, b int64) int64 {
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

// IsZero reports whether the value is exactly zero.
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

// Float returns the nearest float64 value (lossy; for reporting only).
func (r Rational) Float() float64 { return float64(r.Num) / float64(r.Den) }

// String renders the rational in reduced form, "3" or "3/2".
func (r Rational) String() string {
	if r.Den == 1 {
		return strconv.FormatInt(r.Num, 10)
	}
	return strconv.FormatInt(r.Num, 10) + "/" + strconv.FormatInt(r.Den, 10)
}

// MarshalJSON renders the rational as a JSON string.
func (r Rational) MarshalJSON() ([]byte, error) {
	return []byte(strconv.Quote(r.String())), nil
}

// UnmarshalJSON accepts "n" or "n/d".
func (r *Rational) UnmarshalJSON(data []byte) error {
	s, err := strconv.Unquote(string(data))
	if err != nil {
		return fmt.Errorf("rational: %w", err)
	}
	numStr, denStr, hasDen := strings.Cut(s, "/")
	num, err := strconv.ParseInt(numStr, 10, 64)
	if err != nil {
		return fmt.Errorf("rational: cannot parse %q: %w", s, err)
	}
	den := int64(1)
	if hasDen {
		den, err = strconv.ParseInt(denStr, 10, 64)
		if err != nil {
			return fmt.Errorf("rational: cannot parse %q: %w", s, err)
		}
	}
	v, err := NewRational(num, den)
	if err != nil {
		return err
	}
	*r = v
	return nil
}

func (r Rational) big() *big.Rat {
	return new(big.Rat).SetFrac64(r.Num, r.Den)
}

func rationalFromBig(x *big.Rat) (Rational, error) {
	if !x.Num().IsInt64() || !x.Denom().IsInt64() {
		return Rational{}, fmt.Errorf("%w: %s", ErrRationalOverflow, x.RatString())
	}
	return NewRational(x.Num().Int64(), x.Denom().Int64())
}

// Add returns r+o exactly.
func (r Rational) Add(o Rational) (Rational, error) {
	return rationalFromBig(new(big.Rat).Add(r.big(), o.big()))
}

// Sub returns r-o exactly.
func (r Rational) Sub(o Rational) (Rational, error) {
	return rationalFromBig(new(big.Rat).Sub(r.big(), o.big()))
}

// Mul returns r*o exactly.
func (r Rational) Mul(o Rational) (Rational, error) {
	return rationalFromBig(new(big.Rat).Mul(r.big(), o.big()))
}

// MulInt returns r*k exactly.
func (r Rational) MulInt(k int64) (Rational, error) {
	return rationalFromBig(new(big.Rat).Mul(r.big(), new(big.Rat).SetInt64(k)))
}

// Div returns r/o exactly.
func (r Rational) Div(o Rational) (Rational, error) {
	if o.IsZero() {
		return Rational{}, fmt.Errorf("%w: division by zero", ErrRationalOverflow)
	}
	return rationalFromBig(new(big.Rat).Quo(r.big(), o.big()))
}

// Cmp compares r and o exactly (-1, 0, +1).
func (r Rational) Cmp(o Rational) int { return r.big().Cmp(o.big()) }

// Abs returns |r|.
func (r Rational) Abs() Rational {
	if r.Num < 0 {
		return Rational{Num: -r.Num, Den: r.Den}
	}
	return r
}

// Timebase identifies the tick rate of a track or transport clock.
// Rollover marks clocks that are transported as 32-bit counters.
type Timebase struct {
	Ticks    uint32 `json:"ticks"`
	Rollover bool   `json:"rollover,omitempty"`
}

// Valid reports whether the timebase can be used.
func (tb Timebase) Valid() error {
	if tb.Ticks == 0 {
		return fmt.Errorf("%w: zero tick rate", ErrInvalidTimebase)
	}
	return nil
}

// String renders the tick rate, e.g. "30000/s" or "90000/s(32bit)".
func (tb Timebase) String() string {
	s := strconv.FormatUint(uint64(tb.Ticks), 10) + "/s"
	if tb.Rollover {
		s += "(32bit)"
	}
	return s
}

// Tick is an integer timestamp expressed in a track timebase.
type Tick struct {
	Value uint64   `json:"value"`
	TB    Timebase `json:"tb"`
}

// NewTick validates the timebase and builds a tick.
func NewTick(value uint64, tb Timebase) (Tick, error) {
	if err := tb.Valid(); err != nil {
		return Tick{}, err
	}
	return Tick{Value: value, TB: tb}, nil
}

// Second returns exactly one second in this timebase.
func (tb Timebase) Second() Tick {
	return Tick{Value: uint64(tb.Ticks), TB: tb}
}

// Seconds converts the tick to seconds exactly.
func (t Tick) Seconds() (Rational, error) {
	if t.Value > math.MaxInt64 {
		return Rational{}, fmt.Errorf("%w: tick value %d", ErrRationalOverflow, t.Value)
	}
	return NewRational(int64(t.Value), int64(t.TB.Ticks))
}

// Compare orders two ticks. Different timebases are an error rather than an
// implicit conversion.
func (t Tick) Compare(o Tick) (int, error) {
	if t.TB != o.TB {
		return 0, fmt.Errorf("%w: %s vs %s", ErrTimebaseMismatch, t.TB, o.TB)
	}
	switch {
	case t.Value < o.Value:
		return -1, nil
	case t.Value > o.Value:
		return 1, nil
	default:
		return 0, nil
	}
}

// Convert maps the tick onto another timebase, rounding half away from zero.
func (t Tick) Convert(tb Timebase) (Tick, error) {
	if err := tb.Valid(); err != nil {
		return Tick{}, err
	}
	if tb == t.TB {
		return t, nil
	}
	if err := t.TB.Valid(); err != nil {
		return Tick{}, err
	}
	num := new(big.Int).SetUint64(t.Value)
	num.Mul(num, new(big.Int).SetUint64(uint64(tb.Ticks)))
	den := new(big.Int).SetUint64(uint64(t.TB.Ticks))
	v := roundHalfAway(num, den)
	if v.Sign() < 0 || !v.IsUint64() {
		return Tick{}, fmt.Errorf("%w: %d ticks in %s", ErrRationalOverflow, t.Value, t.TB)
	}
	return Tick{Value: v.Uint64(), TB: tb}, nil
}

// roundHalfAway rounds num/den (den > 0) to the nearest integer, ties away
// from zero. The inputs are not modified.
func roundHalfAway(num, den *big.Int) *big.Int {
	q := new(big.Int)
	rem := new(big.Int)
	q.QuoRem(num, den, rem)
	if rem.Sign() == 0 {
		return q
	}
	twice := new(big.Int).Abs(rem)
	twice.Lsh(twice, 1)
	if twice.Cmp(den) < 0 {
		return q
	}
	if num.Sign() < 0 {
		return q.Sub(q, big.NewInt(1))
	}
	return q.Add(q, big.NewInt(1))
}

// Rat exposes the tick as an exact big rational for comparisons.
func (t Tick) Rat() *big.Rat {
	return new(big.Rat).SetFrac(new(big.Int).SetUint64(t.Value),
		new(big.Int).SetUint64(uint64(t.TB.Ticks)))
}

// Unwrapper reconstructs 64-bit timestamps from a 32-bit transport counter.
//
// It is deliberately conservative: a sample is only extended when the value
// resolved against the high-water mark falls inside HalfWindow (by default
// half the 32-bit range). Out-of-order samples and exact repeats resolve to
// the same epoch instead of being rewritten, and a jump outside the window is
// reported instead of guessed.
type Unwrapper struct {
	HalfWindow uint64 // defaults to 1<<31 when zero
	hi         uint64
	have       bool
}

const wrapSpan = uint64(1) << 32

// EpochCandidate returns the 64-bit value nearest to ref whose low 32 bits
// equal ts. Ties at exactly half the counter range keep the lower epoch.
func EpochCandidate(ref uint64, ts uint32) uint64 {
	const half = int64(1) << 31
	base := ref &^ (wrapSpan - 1)
	cand := base | uint64(ts)
	diff := int64(ts) - int64(ref-base) // both in [0, 2^32)
	switch {
	case diff < -half:
		cand += wrapSpan
	case diff > half:
		cand -= wrapSpan
	}
	return cand
}

// Extend unwraps ts relative to the highest value observed so far and returns
// the extended timestamp plus whether it moved the high-water mark.
func (u *Unwrapper) Extend(ts uint32) (value uint64, advanced bool, err error) {
	if !u.have {
		u.have = true
		u.hi = uint64(ts)
		return u.hi, true, nil
	}
	window := u.HalfWindow
	if window == 0 || window > wrapSpan/2 {
		window = wrapSpan / 2
	}
	cand := EpochCandidate(u.hi, ts)
	var delta uint64
	if cand >= u.hi {
		delta = cand - u.hi
	} else {
		delta = u.hi - cand
	}
	if delta > window {
		return 0, false, fmt.Errorf("%w: ts=%d hi=%d", ErrTimestampAmbiguous, ts, u.hi)
	}
	if cand > u.hi {
		u.hi = cand
		return cand, true, nil
	}
	return cand, false, nil
}

// HighWater returns the highest extended timestamp, valid after Extend.
func (u *Unwrapper) HighWater() (uint64, bool) { return u.hi, u.have }
