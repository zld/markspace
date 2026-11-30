// Package clock provides the integer-tick media timebase shared by the MP4,
// frame-manifest and RTP subsystems. Conversions keep the rational
// numerator/denominator explicit and reject arithmetic overflow instead of
// wrapping silently.
package clock

import (
	"math/bits"

	"rtpregress/internal/fault"
)

// Timebase is a rational media timebase: seconds = ticks * Num / Den.
type Timebase struct {
	Num uint32 `json:"num"`
	Den uint32 `json:"den"`
}

// Validate rejects a zero numerator or denominator.
func (tb Timebase) Validate(stage, source string) error {
	if tb.Num == 0 || tb.Den == 0 {
		return fault.New(fault.CodeTimebase, stage, source, -1,
			"invalid timebase %d/%d", tb.Num, tb.Den)
	}
	return nil
}

// mulDiv returns a*b/c. ok is false when the exact result exceeds uint64.
func mulDiv(a, b, c uint64) (uint64, bool) {
	if c == 0 {
		return 0, false
	}
	hi, lo := bits.Mul64(a, b)
	if hi >= c { // quotient would not fit in 64 bits
		return 0, false
	}
	q, _ := bits.Div64(hi, lo, c)
	return q, true
}

// ToNanos converts ticks to nanoseconds, rejecting overflow.
func (tb Timebase) ToNanos(ticks uint64, stage, source string) (uint64, error) {
	if err := tb.Validate(stage, source); err != nil {
		return 0, err
	}
	ns, ok := mulDiv(ticks, uint64(tb.Num)*1e9, uint64(tb.Den))
	if !ok {
		return 0, fault.New(fault.CodeTimebase, stage, source, -1,
			"overflow converting %d ticks at %d/%d to nanoseconds", ticks, tb.Num, tb.Den)
	}
	return ns, nil
}

// Convert re-expresses ticks of tb in dst ticks, rejecting overflow.
func (tb Timebase) Convert(ticks uint64, dst Timebase, stage, source string) (uint64, error) {
	if err := tb.Validate(stage, source); err != nil {
		return 0, err
	}
	if err := dst.Validate(stage, source); err != nil {
		return 0, err
	}
	out, ok := mulDiv(ticks, uint64(tb.Num)*uint64(dst.Den), uint64(tb.Den)*uint64(dst.Num))
	if !ok {
		return 0, fault.New(fault.CodeTimebase, stage, source, -1,
			"overflow converting %d ticks from %d/%d to %d/%d",
			ticks, tb.Num, tb.Den, dst.Num, dst.Den)
	}
	return out, nil
}
