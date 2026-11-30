// Package clock provides the single integer-tick time base shared by all
// subsystems. Media timestamps in arbitrary track timescales are converted
// to ticks by floor division; the discarded sub-tick remainder is tracked
// so the composition layer can report the maximum alignment error.
package clock

// TicksPerSecond is the global time base (90 kHz, the MPEG clock rate).
const TicksPerSecond uint64 = 90000

// ToTicks converts units expressed in the given timescale to integer ticks.
// The conversion floors; rem is the leftover numerator such that the exact
// value is ticks + rem/timescale ticks (always 0 <= rem < timescale, so the
// alignment error is strictly below one tick).
func ToTicks(units uint64, timescale uint32) (ticks uint64, rem uint64) {
	if timescale == 0 {
		return 0, 0
	}
	num := units * TicksPerSecond
	return num / uint64(timescale), num % uint64(timescale)
}

// AlignError is a sub-tick alignment error expressed as the rational
// Rem/Scale ticks. It is always in [0, 1).
type AlignError struct {
	Rem   uint64 `json:"rem"`
	Scale uint64 `json:"scale"`
}

// Less compares two rational errors without floating point.
func (a AlignError) Less(b AlignError) bool {
	return a.Rem*b.Scale < b.Rem*a.Scale
}

// Permille returns the error in thousandths of a tick (floored).
func (a AlignError) Permille() uint64 {
	if a.Scale == 0 {
		return 0
	}
	return a.Rem * 1000 / a.Scale
}

// MaxAlign accumulates the largest AlignError seen.
type MaxAlign struct {
	cur AlignError
}

// Observe records one conversion remainder.
func (m *MaxAlign) Observe(rem, scale uint64) {
	e := AlignError{Rem: rem, Scale: scale}
	if m.cur.Scale == 0 || m.cur.Less(e) {
		m.cur = e
	}
}

// Value returns the largest error observed so far.
func (m *MaxAlign) Value() AlignError { return m.cur }
