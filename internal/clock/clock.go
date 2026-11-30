// Package clock converts the different media time bases (MP4 timescale units,
// RTP 90kHz stamps, event milliseconds) into one int64 nanosecond clock.
package clock

import "math"

// Clock describes a media clock: a tick rate in Hz and the tick value of the
// session time origin. Epoch is expressed in the clock's own units so that
// tracks with a non-zero base offset can be aligned to the session clock.
type Clock struct {
	RateHz uint32
	Epoch  int64 // tick value that maps to session time zero
}

// Common rates used by the generated fixtures.
const (
	RateMillis = 1_000
	RateRTP90k = 90_000
)

// ToNanos maps a raw tick on this clock onto the shared nanosecond clock.
// Conversion uses integer scaling with round-to-nearest; float math is only
// used inside scaleNanos where no tick rate is available.
func (c Clock) ToNanos(ticks int64) int64 {
	if c.RateHz == 0 {
		return 0
	}
	rel := ticks - c.Epoch
	// rel * 1e9 may reach ~9.2e18 for extreme inputs; bound the multiplication
	// by splitting when necessary to avoid silent int64 overflow.
	return mulDiv(rel, 1_000_000_000, int64(c.RateHz))
}

// FromNanos is the inverse mapping, used when planning output byte budgets.
func (c Clock) FromNanos(nanos int64) int64 {
	if c.RateHz == 0 {
		return 0
	}
	return mulDiv(nanos, int64(c.RateHz), 1_000_000_000) + c.Epoch
}

// ScaleNanos rescales a duration expressed in srcHz ticks into nanoseconds.
// It is the stateless variant of ToNanos for clocks without an epoch.
func ScaleNanos(ticks int64, srcHz uint32) int64 {
	if srcHz == 0 {
		return 0
	}
	return mulDiv(ticks, 1_000_000_000, int64(srcHz))
}

// mulDiv computes round(a*b/m) handling overflow via math/big-free splitting.
// m must be positive. Inputs from bounded fixture files stay well within
// int64, but the guard keeps malformed lengths from wrapping silently.
func mulDiv(a, b, m int64) int64 {
	if m <= 0 {
		return 0
	}
	sign := int64(1)
	if a < 0 {
		sign = -1
		a = -a
	}
	if b < 0 {
		sign = -sign
		b = -b
	}
	// Split a = hi*m + lo so (a*b)/m = hi*b + (lo*b)/m without overflow when
	// the individual products fit; fall back to float for pathological sizes.
	hi, lo := a/m, a%m
	prod := hi * b
	if hi != 0 && prod/hi != b {
		return sign * int64(math.Round(float64(a)*float64(b)/float64(m)))
	}
	rem := mulDivSmall(lo, b, m)
	return sign * (prod + rem)
}

// mulDivSmall assumes lo < m so lo*b still risks overflow only for huge b.
func mulDivSmall(lo, b, m int64) int64 {
	if lo == 0 || b == 0 {
		return 0
	}
	if lo > (1<<63-1)/b {
		return int64(math.Round(float64(lo) * float64(b) / float64(m)))
	}
	p := lo * b
	q := p / m
	if (p%m)*2 >= m { // round half up
		q++
	}
	return q
}
