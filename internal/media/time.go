// Package media provides the shared time base and error model used by every
// media processing subsystem. No float arithmetic is ever accumulated: all
// time math is performed on integer ticks with explicit numerator/denominator
// conversion and overflow detection.
package media

import "fmt"

// Rational is an explicit numerator/denominator time scale. Denominator is
// always strictly positive for a valid Rational.
type Rational struct {
	Num int64
	Den int64
}

// Timescale returns a Rational representing one unit per `hz` ticks, i.e. 1/hz.
func Timescale(hz uint32) Rational {
	return Rational{Num: 1, Den: int64(hz)}
}

// Valid reports whether the rational has a positive denominator.
func (r Rational) Valid() bool { return r.Den > 0 }

// Mul64 returns a*b and reports whether the multiplication overflowed int64.
func Mul64(a, b int64) (int64, bool) {
	if a == 0 || b == 0 {
		return 0, false
	}
	r := a * b
	if r/b != a {
		return 0, true
	}
	return r, false
}

// Add64 returns a+b and reports whether the addition overflowed int64.
func Add64(a, b int64) (int64, bool) {
	r := a + b
	if (b > 0 && r < a) || (b < 0 && r > a) {
		return 0, true
	}
	return r, false
}

// Convert rescales `ticks` measured in `from` ticks-per-unit into the `to`
// time base, truncating toward zero. It returns an error instead of wrapping
// on any intermediate 64-bit overflow or invalid time base.
func Convert(ticks int64, from, to Rational) (int64, error) {
	if !from.Valid() || !to.Valid() || from.Num <= 0 || to.Num <= 0 {
		return 0, fmt.Errorf("%w: invalid time base %v -> %v", ErrOverflow, from, to)
	}
	// ticks * (from.Num/to.Den) / (to.Num/from.Den)
	scaled, overflow := Mul64(ticks, from.Num)
	if overflow {
		return 0, fmt.Errorf("%w: ticks*num %d*%d", ErrOverflow, ticks, from.Num)
	}
	scaled, overflow = Mul64(scaled, to.Den)
	if overflow {
		return 0, fmt.Errorf("%w: scale numerator", ErrOverflow)
	}
	div, overflow := Mul64(to.Num, from.Den)
	if overflow {
		return 0, fmt.Errorf("%w: scale divisor", ErrOverflow)
	}
	if div == 0 {
		return 0, fmt.Errorf("%w: zero divisor", ErrOverflow)
	}
	return scaled / div, nil
}

// ConvertRange converts a half-open [start,end) interval and verifies the
// result stays half-open (start < end).
func ConvertRange(start, end int64, from, to Rational) (int64, int64, error) {
	s, err := Convert(start, from, to)
	if err != nil {
		return 0, 0, err
	}
	e, err := Convert(end, from, to)
	if err != nil {
		return 0, 0, err
	}
	if e < s {
		return 0, 0, fmt.Errorf("%w: inverted interval after conversion", ErrOverflow)
	}
	return s, e, nil
}

// SumDuration totals per-sample durations, refusing to overflow.
func SumDuration(durations []uint32) (int64, error) {
	var total int64
	for _, d := range durations {
		next, overflow := Add64(total, int64(d))
		if overflow {
			return 0, fmt.Errorf("%w: duration sum", ErrOverflow)
		}
		total = next
	}
	return total, nil
}
