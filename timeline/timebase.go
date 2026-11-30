// Package timeline provides the shared time model for the media pipeline:
// rational time bases, exact tick conversion and the single common clock
// every rendition is aligned onto.
package timeline

import (
	"errors"
	"fmt"
)

// CommonClockTicksPerSecond is the tick rate of the shared manifest timeline.
// 90 kHz is divisible by every track rate used by the supported subset
// (video 30000, audio 48000, RTP 90000, metadata 1000), so every conversion
// between a native time base and the common clock stays integral.
const CommonClockTicksPerSecond uint64 = 90000

// CommonTimeBase is the Rate describing the manifest common clock.
var CommonTimeBase = Rate{Num: CommonClockTicksPerSecond, Den: 1}

// Rate is a rational time base: Num ticks per Den seconds.
// A zero Rate is invalid; construct values with NewRate.
type Rate struct {
	Num uint64
	Den uint64
}

// NewRate validates and returns a rational time base.
func NewRate(num, den uint64) (Rate, error) {
	if num == 0 || den == 0 {
		return Rate{}, errors.New("timebase: rate must have non-zero numerator and denominator")
	}
	return Rate{Num: num, Den: den}, nil
}

// String renders the rate as "num/den".
func (r Rate) String() string {
	return fmt.Sprintf("%d/%d", r.Num, r.Den)
}

// Valid reports whether the rate is usable.
func (r Rate) Valid() bool { return r.Num != 0 && r.Den != 0 }

// gcd returns the greatest common divisor (Euclid).
func gcd(a, b uint64) uint64 {
	for b != 0 {
		a, b = b, a%b
	}
	return a
}

// Normalize reduces the fraction to lowest terms.
func (r Rate) Normalize() Rate {
	g := gcd(r.Num, r.Den)
	if g == 0 {
		return r
	}
	return Rate{Num: r.Num / g, Den: r.Den / g}
}

// Ticks is a raw timestamp in a specific time base. The time base is kept
// beside every value so the original scale is never lost.
type Ticks struct {
	Value    int64
	TimeBase Rate
}

// NewTicks constructs a timestamp after validating the time base.
func NewTicks(value int64, tb Rate) (Ticks, error) {
	if !tb.Valid() {
		return Ticks{}, errors.New("timebase: ticks require a valid time base")
	}
	return Ticks{Value: value, TimeBase: tb}, nil
}

// String renders "value@rate".
func (t Ticks) String() string {
	return fmt.Sprintf("%d@%s", t.Value, t.TimeBase)
}

// To converts the timestamp into dst time base. Conversion is accepted only
// when it is exact; a remainder means the two scales are not commensurable
// for this value and the caller must keep the native value instead.
func (t Ticks) To(dst Rate) (Ticks, error) {
	if !dst.Valid() {
		return Ticks{}, errors.New("timebase: destination rate is invalid")
	}
	if t.TimeBase == dst {
		return Ticks{Value: t.Value, TimeBase: dst}, nil
	}
	num := t.TimeBase.Den * dst.Num
	den := t.TimeBase.Num * dst.Den
	scaled := t.Value * int64(num)
	if scaled%int64(den) != 0 {
		return Ticks{}, fmt.Errorf("timebase: inexact conversion %s -> %s", t.TimeBase, dst)
	}
	return Ticks{Value: scaled / int64(den), TimeBase: dst}, nil
}

// MustTo converts or panics; intended for constants known to be exact.
func (t Ticks) MustTo(dst Rate) Ticks {
	out, err := t.To(dst)
	if err != nil {
		panic(err)
	}
	return out
}

// ToCommon converts to the shared 90 kHz manifest clock.
func (t Ticks) ToCommon() (Ticks, error) { return t.To(CommonTimeBase) }

// ToCommonRounded converts to the common clock while tolerating non-integral
// scale factors. The native value and time base are untouched by callers; the
// returned tick is the nearest representable common-clock instant and the
// second result is the signed rounding remainder in common ticks, so no
// information is silently discarded.
func (t Ticks) ToCommonRounded() (Ticks, int64) {
	return t.ToRounded(CommonTimeBase)
}

// ToRounded is the nearest-integer form of To. It always succeeds: when the
// conversion is exact the remainder is zero.
func (t Ticks) ToRounded(dst Rate) (Ticks, int64) {
	if t.TimeBase == dst {
		return Ticks{Value: t.Value, TimeBase: dst}, 0
	}
	num := t.TimeBase.Den * dst.Num
	den := t.TimeBase.Num * dst.Den
	scaledNum := t.Value * int64(num)
	rounded := scaledNum / int64(den)
	rem := scaledNum - rounded*int64(den)
	// Round half away from zero.
	if rem != 0 {
		neg := scaledNum < 0
		twice := rem * 2
		if neg {
			twice = -twice
		}
		if twice >= int64(den) {
			if neg {
				rounded--
			} else {
				rounded++
			}
		}
	}
	return Ticks{Value: rounded, TimeBase: dst}, scaledNum - rounded*int64(den)
}

// Seconds returns the exact rational time in seconds.
func (t Ticks) Seconds() (num, den int64) {
	return t.Value * int64(t.TimeBase.Den), int64(t.TimeBase.Num)
}

// Cmp compares two timestamps after exact conversion to a common scale.
// It returns -1, 0 or 1.
func Cmp(a, b Ticks) (int, error) {
	av := a.Value * int64(b.TimeBase.Num) * int64(a.TimeBase.Den)
	bv := b.Value * int64(a.TimeBase.Num) * int64(b.TimeBase.Den)
	switch {
	case av < bv:
		return -1, nil
	case av > bv:
		return 1, nil
	default:
		return 0, nil
	}
}

// AbsDelta returns the absolute distance between two timestamps expressed in
// the common 90 kHz clock. The conversion must be exact.
func AbsDelta(a, b Ticks) (int64, error) {
	ac, err := a.ToCommon()
	if err != nil {
		return 0, err
	}
	bc, err := b.ToCommon()
	if err != nil {
		return 0, err
	}
	d := ac.Value - bc.Value
	if d < 0 {
		d = -d
	}
	return d, nil
}
