// Package clock converts media tick counts to integer nanoseconds and back.
//
// Every conversion is exact rational arithmetic on int64 values; no
// floating point accumulation is used anywhere in the pipeline. Timescales
// are validated up front and overflow is reported as a fault carrying the
// stage and byte offset of the offending field.
package clock

import (
	"math"
	"strconv"

	"avcheck/internal/fault"
)

// NanosPerSecond is the common media time base used by the whole library.
const NanosPerSecond = int64(1_000_000_000)

// Timeline is a media clock expressed in ticks per second.
type Timeline struct {
	Timescale uint32
}

// New validates a timescale and returns a timeline for it.
func New(timescale uint32, offset int64) (Timeline, error) {
	if timescale == 0 {
		return Timeline{}, fault.New(fault.StageParse, fault.ReasonInvalidTimescale, offset,
			"timescale must be greater than zero")
	}
	return Timeline{Timescale: timescale}, nil
}

// Ratio is a reduced rational number.
type Ratio struct {
	Num int64
	Den int64
}

// String renders the ratio as "num/den".
func (r Ratio) String() string {
	return strconv.FormatInt(r.Num, 10) + "/" + strconv.FormatInt(r.Den, 10)
}

// Reduce returns the reduced ratio num/den. A zero denominator yields 1/1.
func Reduce(num, den uint64) Ratio {
	if den == 0 {
		return Ratio{Num: 1, Den: 1}
	}
	g := gcd(num, den)
	return Ratio{Num: int64(num / g), Den: int64(den / g)}
}

func gcd(a, b uint64) uint64 {
	for b != 0 {
		a, b = b, a%b
	}
	if a == 0 {
		return 1
	}
	return a
}

func (t Timeline) valid(offset int64) error {
	if t.Timescale == 0 {
		return fault.New(fault.StageNormalize, fault.ReasonInvalidTimescale, offset,
			"timeline has zero timescale")
	}
	return nil
}

func mulFrac(whole, rem, numerator, denominator int64, offset int64) (int64, error) {
	if denominator <= 0 || numerator <= 0 || rem <= -denominator || rem >= denominator ||
		whole > math.MaxInt64/numerator || whole < math.MinInt64/numerator {
		return 0, fault.New(fault.StageNormalize, fault.ReasonLengthOverflow, offset,
			"value overflows conversion")
	}
	base := whole * numerator
	frac := (abs64(rem)*numerator + denominator/2) / denominator
	if whole < 0 {
		return base - frac, nil
	}
	if frac > math.MaxInt64 || base > math.MaxInt64-frac {
		return 0, fault.New(fault.StageNormalize, fault.ReasonLengthOverflow, offset,
			"value overflows conversion")
	}
	return base + frac, nil
}

// ToNanos converts ticks to nanoseconds using round-half-up on the
// remainder. The result is deterministic and independent of call order.
func (t Timeline) ToNanos(ticks int64, offset int64) (int64, error) {
	if err := t.valid(offset); err != nil {
		return 0, err
	}
	ts := int64(t.Timescale)
	return mulFrac(ticks/ts, ticks%ts, NanosPerSecond, ts, offset)
}

// FromNanos converts nanoseconds back to ticks with round-half-up.
func (t Timeline) FromNanos(nanos int64, offset int64) (int64, error) {
	if err := t.valid(offset); err != nil {
		return 0, err
	}
	ts := int64(t.Timescale)
	return mulFrac(nanos/NanosPerSecond, nanos%NanosPerSecond, ts, NanosPerSecond, offset)
}

// TickNanos returns the duration of one tick in nanoseconds, rounded to the
// nearest integer, plus the exact reduced ratio ns/tick.
func (t Timeline) TickNanos() (int64, Ratio) {
	if t.Timescale == 0 {
		return 0, Ratio{}
	}
	r := Reduce(uint64(NanosPerSecond), uint64(t.Timescale))
	return (NanosPerSecond + int64(t.Timescale)/2) / int64(t.Timescale), r
}

// ExactRoundTrip reports whether ticks -> nanos -> ticks reproduces ticks.
func (t Timeline) ExactRoundTrip(ticks int64) bool {
	ns, err := t.ToNanos(ticks, 0)
	if err != nil {
		return false
	}
	got, err := t.FromNanos(ns, 0)
	return err == nil && got == ticks
}

// ResampleRatio returns the reduced rational ratio needed to convert a
// clock at fromHz to one at toHz.
func ResampleRatio(fromHz, toHz uint32) Ratio {
	return Reduce(uint64(toHz), uint64(fromHz))
}

func abs64(v int64) int64 {
	if v < 0 {
		return -v
	}
	return v
}
