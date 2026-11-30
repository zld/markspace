// Package clock provides a single integer time base for every subsystem.
//
// Times are carried as Ticks at an explicit Scale (ticks per second). All
// conversions are integer-only and round toward negative infinity. A
// conversion records the residual alignment error so callers can prove that
// the error never reaches one full destination tick.
package clock

import (
	"fmt"
	"math/bits"
)

// Ticks is an integer count on a Scale.
type Ticks int64

// Scale is the number of ticks in one second. Zero is invalid.
type Scale uint32

// MicroTicks is an alignment error expressed in millionths of a destination
// tick. Floor rounding always leaves an error below 1_000_000.
type MicroTicks int64

// MicroTicksPerTick is the fixed denominator used when reporting alignment
// error.
const MicroTicksPerTick = 1_000_000

// MaxScale is the largest accepted tick rate. Keeps scale arithmetic well
// inside 64 bits.
const MaxScale = 1_000_000_000

// Rescale converts v from one scale to another, rounding down. It returns the
// converted value and the residual error in microticks of the destination
// scale. The residual is always in [0, MicroTicksPerTick).
func Rescale(v Ticks, from, to Scale) (Ticks, MicroTicks, error) {
	if from == 0 || to == 0 {
		return 0, 0, fmt.Errorf("clock: zero timescale (from=%d to=%d)", from, to)
	}
	if uint64(from) > MaxScale || uint64(to) > MaxScale {
		return 0, 0, fmt.Errorf("clock: timescale exceeds %d (from=%d to=%d)", MaxScale, from, to)
	}
	neg := v < 0
	a := uint64(v)
	if neg {
		a = uint64(-v)
	}
	hi, lo := bits.Mul64(a, uint64(to))
	if hi >= uint64(from) {
		return 0, 0, fmt.Errorf("clock: rescale overflow v=%d from=%d to=%d", v, from, to)
	}
	q, r := bits.Div64(hi, lo, uint64(from))
	// bits.Div64 panics if q does not fit; hi < from guarantees it fits.
	if q > 1<<63-1 {
		return 0, 0, fmt.Errorf("clock: rescale overflow v=%d from=%d to=%d", v, from, to)
	}
	out := Ticks(q)
	// The exact value is q + r/from. Flooring for negative numbers requires
	// one more step down whenever there is a remainder.
	if neg && r != 0 {
		out = -out - 1
	} else if neg {
		out = -out
	}
	// Error = out - exact. For positive values the floor error is r/from.
	// For negative values the floor takes the error to (from-r)/from.
	rem := r
	if neg && r != 0 {
		rem = uint64(from) - r
	}
	// rem < from <= MaxScale, so rem*1e6 can still exceed 64 bits when
	// from > 18446744073709; guard with 128-bit division through a helper.
	micro := mulDivMicro(rem, uint64(from))
	if micro >= MicroTicksPerTick {
		micro = MicroTicksPerTick - 1
	}
	return out, MicroTicks(micro), nil
}

func mulDivMicro(rem, den uint64) uint64 {
	hi, lo := bits.Mul64(rem, MicroTicksPerTick)
	if hi >= den {
		// Cannot happen for rem < den and micro<1e6, but keep the helper
		// total instead of letting bits.Div64 panic.
		return MicroTicksPerTick - 1
	}
	q, _ := bits.Div64(hi, lo, den)
	if q >= MicroTicksPerTick {
		return MicroTicksPerTick - 1
	}
	return q
}

// Duration is a span on a fixed Scale.
type Duration struct {
	Value Ticks
	Scale Scale
}

// Seconds returns the duration as a float. Used for reporting only; all
// validation math stays integer.
func (d Duration) Seconds() float64 {
	if d.Scale == 0 {
		return 0
	}
	return float64(d.Value) / float64(d.Scale)
}

// Converter rescales values between two fixed scales and tracks the largest
// observed alignment error.
type Converter struct {
	from, to Scale
	maxErr   MicroTicks
	count    int64
}

// NewConverter validates the pair of scales.
func NewConverter(from, to Scale) (*Converter, error) {
	if from == 0 || to == 0 {
		return nil, fmt.Errorf("clock: zero timescale")
	}
	if uint64(from) > MaxScale || uint64(to) > MaxScale {
		return nil, fmt.Errorf("clock: timescale exceeds %d", MaxScale)
	}
	return &Converter{from: from, to: to}, nil
}

// From and To expose the configured scales.
func (c *Converter) From() Scale { return c.from }
func (c *Converter) To() Scale   { return c.to }

// Convert converts one value and records its alignment error.
func (c *Converter) Convert(v Ticks) Ticks {
	out, err, convErr := Rescale(v, c.from, c.to)
	if convErr != nil {
		return 0
	}
	if err > c.maxErr {
		c.maxErr = err
	}
	c.count++
	return out
}

// MaxAlignmentError is the largest error seen so far, in microticks of the
// destination scale.
func (c *Converter) MaxAlignmentError() MicroTicks { return c.maxErr }

// Conversions is the number of values converted.
func (c *Converter) Conversions() int64 { return c.count }

// WithinOneTick reports whether every conversion so far stayed below one
// destination tick.
func (c *Converter) WithinOneTick() bool { return c.maxErr < MicroTicksPerTick }
