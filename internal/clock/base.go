// Package clock defines the canonical rational time base shared by every
// subsystem. Media time is always carried as an exact fraction so that no
// module performs its own rounding.
package clock

import (
	"math/big"
)

// Rat is an exact rational number (num/den, den > 0), stored reduced.
// All time values in the pipeline use this type: RTP clock units, sample
// counts and playback seconds are converted through Rat rather than float.
type Rat struct {
	num int64
	den int64
}

// New returns num/den reduced. den must be positive.
func New(num, den int64) Rat {
	if den <= 0 {
		panic("clock: denominator must be positive")
	}
	if num == 0 {
		return Rat{0, 1}
	}
	a := num
	if a < 0 {
		a = -a
	}
	g := gcd(a, den)
	return Rat{num / g, den / g}
}

// FromInt returns an integer time value.
func FromInt(v int64) Rat { return Rat{v, 1} }

// Zero is the origin of every repaired timeline.
func Zero() Rat { return Rat{0, 1} }

func gcd(a, b int64) int64 {
	for b != 0 {
		a, b = b, a%b
	}
	return a
}

// Num returns the reduced numerator.
func (r Rat) Num() int64 { return r.num }

// Den returns the reduced denominator (always positive).
func (r Rat) Den() int64 {
	if r.den == 0 {
		return 1
	}
	return r.den
}

// Add returns r+o as an exact fraction (big.Int intermediate avoids overflow).
func (r Rat) Add(o Rat) Rat {
	n := big.NewInt(r.num)
	d := big.NewInt(r.Den())
	on := big.NewInt(o.num)
	od := big.NewInt(o.Den())
	num := new(big.Int).Add(new(big.Int).Mul(n, od), new(big.Int).Mul(on, d))
	den := new(big.Int).Mul(d, od)
	return fromBig(num, den)
}

// Sub returns r-o.
func (r Rat) Sub(o Rat) Rat {
	n := big.NewInt(r.num)
	d := big.NewInt(r.Den())
	on := big.NewInt(o.num)
	od := big.NewInt(o.Den())
	num := new(big.Int).Sub(new(big.Int).Mul(n, od), new(big.Int).Mul(on, d))
	den := new(big.Int).Mul(d, od)
	return fromBig(num, den)
}

// MulInt scales r by an integer.
func (r Rat) MulInt(v int64) Rat {
	if v == 0 || r.num == 0 {
		return Zero()
	}
	return New(r.num*v, r.Den())
}

// Cmp returns -1, 0, 1 comparing r and o exactly.
func (r Rat) Cmp(o Rat) int {
	l := big.NewInt(r.num)
	l.Mul(l, big.NewInt(o.Den()))
	right := big.NewInt(o.num)
	right.Mul(right, big.NewInt(r.Den()))
	return l.Cmp(right)
}

// IsZero reports whether the value is exactly zero.
func (r Rat) IsZero() bool { return r.num == 0 }

// Floor returns the greatest integer <= r.
func (r Rat) Floor() int64 {
	q := r.num / r.Den()
	if r.num < 0 && r.num%r.Den() != 0 {
		q--
	}
	return q
}

// Float64 is used only for human-facing terminal output, never for logic.
func (r Rat) Float64() float64 {
	return float64(r.num) / float64(r.Den())
}

// String renders the exact fraction, or an integer when den == 1.
func (r Rat) String() string {
	if r.Den() == 1 {
		return itoa(r.num)
	}
	return itoa(r.num) + "/" + itoa(r.Den())
}

func fromBig(num, den *big.Int) Rat {
	if den.Sign() < 0 {
		num.Neg(num)
		den.Neg(den)
	}
	if num.Sign() == 0 {
		return Zero()
	}
	g := new(big.Int).GCD(nil, nil, new(big.Int).Abs(num), den)
	num.Quo(num, g)
	den.Quo(den, g)
	if !num.IsInt64() || !den.IsInt64() {
		panic("clock: rational overflow")
	}
	return Rat{num.Int64(), den.Int64()}
}

func itoa(v int64) string {
	if v == 0 {
		return "0"
	}
	neg := v < 0
	if neg {
		v = -v
	}
	var buf [20]byte
	i := len(buf)
	for v > 0 {
		i--
		buf[i] = byte('0' + v%10)
		v /= 10
	}
	if neg {
		i--
		buf[i] = '-'
	}
	return string(buf[i:])
}
