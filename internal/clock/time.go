// Package clock defines the single nanosecond time base shared by the
// manifest parser, media scanner, index store and quality metrics.
//
// All durations in the system are represented as int64 nanoseconds. Media
// timestamps expressed in timescale units (e.g. fMP4 baseMediaDecodeTime)
// are converted through ScaleToNanos so that every subsystem compares the
// same unit.
package clock

import (
	"errors"
	"math"
)

// NanosPerSecond is the number of nanoseconds in one second.
const NanosPerSecond int64 = 1_000_000_000

// NanosPerMilli is the number of nanoseconds in one millisecond.
const NanosPerMilli int64 = 1_000_000

// Tolerance is the maximum representable rounding error when converting
// timescale units to nanoseconds (one nanosecond).
const Tolerance int64 = 1

// ErrInvalidTimescale is returned when a zero or negative timescale is used
// in a conversion.
var ErrInvalidTimescale = errors.New("clock: timescale must be greater than zero")

// ScaleToNanos converts a media timestamp expressed in units of the given
// timescale (units per second) to nanoseconds.
func ScaleToNanos(units int64, timescale uint32) (int64, error) {
	if timescale == 0 {
		return 0, ErrInvalidTimescale
	}
	unitsPerSecond := int64(timescale)
	q := math.Round(float64(units) * float64(NanosPerSecond) / float64(unitsPerSecond))
	return int64(q), nil
}

// NanosToMillis truncates nanoseconds to whole milliseconds.
func NanosToMillis(nanos int64) int64 {
	return nanos / NanosPerMilli
}

// NanosToMillisFloat returns the millisecond value as a float, preserving
// sub-millisecond precision for metric reporting.
func NanosToMillisFloat(nanos int64) float64 {
	return float64(nanos) / float64(NanosPerMilli)
}

// SecondsToNanos converts a floating point duration in seconds to
// nanoseconds, rounding half-away-from-zero.
func SecondsToNanos(seconds float64) int64 {
	return int64(math.Round(seconds * float64(NanosPerSecond)))
}

// Abs returns the absolute value of a nanosecond duration.
func Abs(nanos int64) int64 {
	if nanos < 0 {
		return -nanos
	}
	return nanos
}
