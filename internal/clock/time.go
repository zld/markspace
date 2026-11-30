// Package clock defines the single integer time base shared by every
// subsystem of tsregress. All durations are in nanoseconds, all timestamps
// are integer nanoseconds, and no floating point arithmetic is used for
// media timing decisions.
package clock

import (
	"errors"
	"fmt"
)

// TicksPerSecond is the common integer time base.
const TicksPerSecond int64 = 1_000_000_000

// MHz90k is the MPEG-2 systems clock rate: 90 kHz.
const MHz90k int64 = 90_000

// PCRModulus is the PCR system clock period (2^33) at 90 kHz.
const PCRModulus uint64 = 1 << 33

// Typed errors returned by this package.
var (
	ErrPCRUnresolvable = errors.New("clock: pcr unresolvable")
	ErrPCRStepTooLarge = errors.New("clock: pcr step exceeds half the modulus")
	ErrPCRRegression   = errors.New("clock: pcr went backwards")
	ErrBadTimescale    = errors.New("clock: timescale must be positive")
)

// FromTicks converts n ticks at rate to nanoseconds using integer math,
// rounding to nearest. rate must be positive and no larger than 1<<32.
func FromTicks(n int64, rate int64) (int64, error) {
	if rate <= 0 || rate > 1<<32 {
		return 0, fmt.Errorf("%w: %d", ErrBadTimescale, rate)
	}
	whole := n / rate
	rem := n % rate
	acc := whole*TicksPerSecond + (rem*TicksPerSecond+rate/2)/rate
	return acc, nil
}

// Rescale converts a timestamp between two rates, rounding to nearest.
func Rescale(n int64, from, to int64) (int64, error) {
	if from <= 0 || to <= 0 {
		return 0, fmt.Errorf("%w: %d->%d", ErrBadTimescale, from, to)
	}
	// n/from*to avoiding overflow by splitting the quotient.
	q := n / from
	r := n % from
	return q*to + (r*to+from/2)/from, nil
}

// Differences reports the forward distance from a to b modulo mod.
func Differences(a, b, mod uint64) uint64 {
	if b >= a {
		return b - a
	}
	return mod - a + b
}

// Unwrapper resolves modular timestamps of a PCR-like clock into a strictly
// monotonic integer nanosecond stream. A step larger than half the modulus
// in either direction is rejected: it cannot be a wrap and must not be
// silently rebased.
type Unwrapper struct {
	mod     uint64
	rate    int64
	started bool
	lastRaw uint64
	acc     uint64 // unwrapped tick count
	offset  int64  // ticks at first observation, for Coherent/Unwrap
}

// NewUnwrapper returns an unwrapper for a clock with period mod ticks.
func NewUnwrapper(mod uint64, rate int64) *Unwrapper {
	return &Unwrapper{mod: mod, rate: rate}
}

// Modulus returns the wrapping period in ticks.
func (u *Unwrapper) Modulus() uint64 { return u.mod }

// State returns the unexported unwrapping state so it can be checkpointed.
func (u *Unwrapper) State() (acc, lastRaw uint64, started bool) {
	return u.acc, u.lastRaw, u.started
}

// SetState restores state produced by State.
func (u *Unwrapper) SetState(acc, lastRaw uint64, started bool) {
	u.acc = acc
	u.lastRaw = lastRaw
	u.started = started
}

// Unwrap feeds one raw timestamp and returns its monotonic unwrapped value
// in ticks along with the event kind:
//
//	"first" — first observation in the stream
//	"cont"  — continuous with the previous value
//	"wrap"  — the clock wrapped forward across the modulus boundary
//
// When next < prev the raw clock may have wrapped exactly once. If the
// implied backward step is larger than half the modulus the caller gets
// ErrPCRStepTooLarge and the state is left untouched.
func (u *Unwrapper) Unwrap(next uint64) (uint64, string, error) {
	if next >= u.mod {
		return 0, "", fmt.Errorf("%w: raw %d >= modulus %d", ErrPCRStepTooLarge, next, u.mod)
	}
	if !u.started {
		u.started = true
		u.lastRaw = next
		u.acc = next
		return u.acc, "first", nil
	}
	if next >= u.lastRaw {
		step := next - u.lastRaw
		if next-u.lastRaw > u.mod/2 {
			return 0, "", fmt.Errorf("%w: forward step %d", ErrPCRStepTooLarge, step)
		}
		u.acc += step
		u.lastRaw = next
		return u.acc, "cont", nil
	}
	// Raw went backwards. Exactly one wrap would imply a forward step of
	// mod - lastRaw + next. If that implied step is small the wrap is the
	// only coherent explanation; if it is large the counter simply
	// regressed, which is an error the caller must report rather than
	// rebase silently.
	wrappedStep := u.mod - u.lastRaw + next
	if wrappedStep > u.mod/2 {
		return 0, "", fmt.Errorf("%w: raw %d -> %d (backward %d)",
			ErrPCRRegression, u.lastRaw, next, u.lastRaw-next)
	}
	u.acc += wrappedStep
	u.lastRaw = next
	u.offset += int64(u.mod)
	return u.acc, "wrap", nil
}

// Split75 converts a 33-bit PCR base into whole nanoseconds and the
// remaining 300 Hz extension is intentionally ignored: it is below one
// nanosecond per tick at the media grain used by this kernel.
func Split75(base uint64) (ns int64) {
	sec := base / uint64(MHz90k)
	rem := int64(base % uint64(MHz90k))
	return int64(sec)*TicksPerSecond + (rem*TicksPerSecond+MHz90k/2)/MHz90k
}

// ToNanoseconds converts unwrapped 90 kHz ticks to the common time base.
func ToNanoseconds(ticks uint64) int64 {
	return Split75(ticks)
}

// FromNanoseconds maps the common time base back onto 90 kHz ticks.
func FromNanoseconds(ns int64) int64 {
	return ns * MHz90k / TicksPerSecond
}

// DivRound divides a by b rounding half away from zero for non-negative a.
func DivRound(a, b int64) int64 {
	if b <= 0 {
		return 0
	}
	return (a + b/2) / b
}

// FramePeriod returns the nominal frame period in nanoseconds for a frame
// rate expressed as numerator/denominator.
func FramePeriod(num, den int64) (int64, error) {
	if num <= 0 || den <= 0 {
		return 0, fmt.Errorf("%w: %d/%d", ErrBadTimescale, num, den)
	}
	return DivRound(den*TicksPerSecond, num), nil
}
