// Package clock implements the integer rational time base used to unify
// tracks that declare different MP4 timescales. Every value is an exact
// fraction; no floating-point arithmetic is ever performed on timeline
// positions. All operations reject overflow instead of wrapping.
package clock

import (
	"math"
	"math/bits"
	"strings"

	"continuity/internal/fault"
)

// MasterTimescale is the common RTP-compatible clock (ticks per second)
// to which every track time is converted before merging.
const MasterTimescale uint64 = 90000

// Rat is an exact signed rational number with a positive denominator.
type Rat struct {
	num int64
	den int64 // always > 0
}

// New creates a rational numerator/denominator and normalizes it.
func New(num, den int64) (*Rat, error) {
	if den == 0 {
		return nil, fault.New(fault.CodeArg, "rational denominator must not be zero")
	}
	if den < 0 {
		num, den = -num, -den
	}
	if num == 0 {
		return &Rat{num: 0, den: 1}, nil
	}
	g := gcd64(abs64(num), uint64(den))
	return &Rat{num: num / int64(g), den: den / int64(g)}, nil
}

// MustNew is New that panics on error; use only for compile-time
// constants.
func MustNew(num, den int64) Rat {
	r, err := New(num, den)
	if err != nil {
		panic(err)
	}
	return *r
}

// FromTrack converts ticks counted in a track-local timescale into the
// rational time base (seconds). Zero timescales are rejected.
func FromTrack(ticks, timescale uint64) (*Rat, error) {
	if timescale == 0 {
		return nil, fault.New(fault.CodeBadContainer, "track timescale is zero")
	}
	if ticks >= uint64(1<<63) {
		return nil, fault.New(fault.CodeOverflow, "track ticks %d overflow int64", ticks)
	}
	return New(int64(ticks), int64(timescale))
}

// Num returns the numerator.
func (r Rat) Num() int64 { return r.num }

// Den returns the denominator, always positive.
func (r Rat) Den() int64 { return r.den }

// IsZero reports whether the value equals zero.
func (r Rat) IsZero() bool { return r.num == 0 }

// Add returns r+o, rejecting overflow.
func (r Rat) Add(o Rat) (*Rat, error) {
	// a/b + c/d = (a*d + c*b) / (b*d)
	ad, err := mulSigned(r.num, o.den)
	if err != nil {
		return nil, err
	}
	cb, err := mulSigned(o.num, r.den)
	if err != nil {
		return nil, err
	}
	num, err := addSigned(ad, cb)
	if err != nil {
		return nil, err
	}
	den, err := mulSigned(r.den, o.den)
	if err != nil {
		return nil, err
	}
	return New(num, den)
}

// Sub returns r-o, rejecting overflow.
func (r Rat) Sub(o Rat) (*Rat, error) {
	if o.num == math.MinInt64 {
		return nil, fault.New(fault.CodeOverflow, "cannot negate MinInt64 numerator")
	}
	neg := Rat{num: -o.num, den: o.den}
	return r.Add(neg)
}

// Cmp compares two rationals: -1, 0 or 1.
func (r Rat) Cmp(o Rat) int {
	// Compare a/b and c/d via a*d vs c*b. Denominators are positive,
	// so only the numerator signs differ; a 128-bit unsigned product
	// (bits.Mul64) cannot overflow for two uint64 operands.
	if (r.num < 0) != (o.num < 0) {
		if r.num < 0 {
			return -1
		}
		return 1
	}
	a, c := abs64(r.num), abs64(o.num)
	hi1, lo1 := bits.Mul64(a, uint64(o.den))
	hi2, lo2 := bits.Mul64(c, uint64(r.den))
	sign := 1
	if r.num < 0 {
		sign = -1 // both negative: order flips
	}
	switch {
	case hi1 != hi2:
		if hi1 < hi2 {
			return -sign
		}
		return sign
	case lo1 != lo2:
		if lo1 < lo2 {
			return -sign
		}
		return sign
	default:
		return 0
	}
}

// Scale multiplies the rational by an integer factor.
func (r Rat) Scale(f int64) (*Rat, error) {
	num, err := mulSigned(r.num, f)
	if err != nil {
		return nil, err
	}
	return New(num, r.den)
}

// ToTicks converts the rational into ticks of the given timescale using
// truncation toward zero. Overflow is rejected.
func (r Rat) ToTicks(timescale uint64) (int64, error) {
	if timescale == 0 {
		return 0, fault.New(fault.CodeArg, "target timescale is zero")
	}
	prod, err := mulSigned(r.num, int64(timescale))
	if err != nil {
		return 0, err
	}
	return prod / r.den, nil
}

// ToMaster converts to master-clock ticks, rounding to the nearest tick.
func (r Rat) ToMaster() (uint64, error) {
	prod, err := mulSigned(r.num, int64(MasterTimescale))
	if err != nil {
		return 0, err
	}
	q := prod / r.den
	rem := abs64(prod % r.den)
	if rem*2 >= uint64(r.den) {
		if prod >= 0 {
			q++
		} else {
			q--
		}
	}
	if q < 0 {
		return 0, fault.New(fault.CodeOverflow, "negative master time %d", q)
	}
	return uint64(q), nil
}

// Floor returns the integer floor of the rational.
func (r Rat) Floor() int64 {
	q := r.num / r.den
	if r.num < 0 && r.num%r.den != 0 {
		q--
	}
	return q
}

// String renders the value as "num/den" (or an integer when den == 1).
func (r Rat) String() string {
	var b strings.Builder
	writeInt64(&b, r.num)
	if r.den != 1 {
		b.WriteByte('/')
		writeInt64(&b, r.den)
	}
	return b.String()
}

// Equal reports exact equality.
func (r Rat) Equal(o Rat) bool { return r.Cmp(o) == 0 }

// ---- checked integer helpers ---------------------------------------

func mulSigned(a, b int64) (int64, error) {
	// Full 128-bit unsigned product, then correct for sign extension
	// of each negative operand (classic signed multiply correction).
	hi, lo := bits.Mul64(uint64(a), uint64(b))
	if a < 0 {
		hi -= uint64(b)
	}
	if b < 0 {
		hi -= uint64(a)
	}
	// The 128-bit result fits int64 only if the high word is a pure
	// sign extension and bit 63 of the low word matches that sign.
	negative := hi == ^uint64(0)
	if hi != 0 && !negative {
		return 0, overflow(a, b)
	}
	signBit := lo >= uint64(1<<63)
	if negative != signBit {
		return 0, overflow(a, b)
	}
	// MinInt64 is representable in int64 but cannot be safely negated
	// by Sub; reject it as a policy to keep the arithmetic total.
	if negative && lo == uint64(1<<63) {
		return 0, overflow(a, b)
	}
	return int64(lo), nil
}

func addSigned(a, b int64) (int64, error) {
	sum := a + b
	if (a > 0 && b > 0 && sum < 0) || (a < 0 && b < 0 && sum > 0) {
		return 0, fault.New(fault.CodeOverflow, "signed addition overflow: %d+%d", a, b)
	}
	return sum, nil
}

func overflow(a, b int64) error {
	return fault.New(fault.CodeOverflow, "signed multiplication overflow: %d*%d", a, b)
}

func gcd64(a, b uint64) uint64 {
	for b != 0 {
		a, b = b, a%b
	}
	if a == 0 {
		return 1
	}
	return a
}

func abs64(v int64) uint64 {
	if v < 0 {
		return uint64(-(v + 1)) + 1
	}
	return uint64(v)
}

func writeInt64(b *strings.Builder, v int64) {
	if v == 0 {
		b.WriteByte('0')
		return
	}
	neg := v < 0
	u := abs64(v)
	var buf [20]byte
	i := len(buf)
	for u > 0 {
		i--
		buf[i] = byte('0' + u%10)
		u /= 10
	}
	if neg {
		i--
		buf[i] = '-'
	}
	b.Write(buf[i:])
}
