package clock

import (
	"errors"
	"fmt"

	"mediacross/internal/report"
)

// ErrNoHistory is returned when a timestamp cannot be expanded because no
// earlier sample constrains the modular period. Callers seed the unwrapper
// with the first sample of a track.
var ErrNoHistory = errors.New("unwrap: no previous timestamp")

// Unwrapper expands modular presentation timestamps (RTP-style 32-bit clocks
// and any other fixed modulus) into a monotonic tick timeline.
//
// Repair is unique-only. The tolerance is required to be strictly less than
// half the modulus, so a forward step and a wrap can never both fit the
// observed distance. A backward or oversized jump is reported as an ambiguity
// rather than silently slid onto the timeline; only an explicit Switch marker
// is allowed to re-anchor the timeline.
type Unwrapper struct {
	modulus  uint64
	tol      uint64
	raw      uint64
	fixed    int64
	haveLast bool
	wraps    int64
}

// NewUnwrapper builds an unwrapper for the given modulus (typically 2^bits)
// and tolerance in ticks. The tolerance must be smaller than half the modulus;
// otherwise a jump and a wrap would be indistinguishable and no repair could
// be called unique.
func NewUnwrapper(modulus, tolerance uint64) (*Unwrapper, error) {
	if modulus < 2 {
		return nil, report.New(report.StageClock, report.ClassInvalidTimestamp,
			"modulus %d is too small", modulus)
	}
	if tolerance >= modulus/2 {
		return nil, report.New(report.StageClock, report.ClassTimebaseAmbiguity,
			"tolerance %d is not smaller than half modulus %d; expansion would be ambiguous",
			tolerance, modulus)
	}
	return &Unwrapper{modulus: modulus, tol: tolerance}, nil
}

// Modulus returns the configured modulus.
func (u *Unwrapper) Modulus() uint64 { return u.modulus }

// Tolerance returns the configured tolerance.
func (u *Unwrapper) Tolerance() uint64 { return u.tol }

// Seeded reports whether the unwrapper has an origin sample.
func (u *Unwrapper) Seeded() bool { return u.haveLast }

// Seed sets the starting timestamp and resets the wrap counter. Seeding is the
// caller's assertion that this raw value is the origin of the timeline.
func (u *Unwrapper) Seed(raw uint64) {
	u.raw = raw % u.modulus
	u.fixed = int64(u.raw)
	u.haveLast = true
	u.wraps = 0
}

// Result describes one repaired sample.
type Result struct {
	// Raw is the value exactly as it appeared in the input.
	Raw uint64
	// Fixed is the tick value after modular expansion.
	Fixed int64
	// Correction is Fixed-Raw expressed relative to the seeded origin, i.e. the
	// total number of ticks added so far (wraps and switches). It is always
	// non-negative for pure wrap repairs.
	Correction int64
	// Wraps is the cumulative number of forward wraps applied.
	Wraps int64
	// Wrapped reports that this particular sample crossed the modulus.
	Wrapped bool
}

// Repair expands raw against the previous sample. A forward step no larger
// than the configured tolerance is accepted; a step that crosses the modulus
// is counted as a wrap automatically. A backward step, or a forward step
// beyond the tolerance, yields a timebase fault rather than a silent shift.
func (u *Unwrapper) Repair(raw uint64) (Result, error) {
	if !u.haveLast {
		return Result{}, report.New(report.StageClock, report.ClassTimebaseAmbiguity,
			"cannot expand timestamp %d without a seeded sample", raw).Wrap(ErrNoHistory)
	}
	raw %= u.modulus
	d := shortestDelta(int64(raw), int64(u.raw), int64(u.modulus))
	if d < 0 {
		return Result{}, report.New(report.StageClock, report.ClassJumpAmbiguity,
			"timestamp %d moves %d ticks backward from %d without a switch marker",
			raw, -d, u.raw)
	}
	if uint64(d) > u.tol {
		return Result{}, report.New(report.StageClock, report.ClassJumpAmbiguity,
			"timestamp %d is %d ticks ahead of %d, beyond tolerance %d",
			raw, d, u.raw, u.tol)
	}
	wrapped := raw < u.raw
	if wrapped {
		u.wraps++
	}
	u.raw = raw
	u.fixed += d
	return Result{
		Raw:        raw,
		Fixed:      u.fixed,
		Correction: u.fixed - int64(raw),
		Wraps:      u.wraps,
		Wrapped:    wrapped,
	}, nil
}

// SwitchResult describes an explicit source switch.
type SwitchResult struct {
	// Raw is the new source's original timestamp.
	Raw uint64
	// Fixed is the position the new source occupies on the combined timeline.
	Fixed int64
	// Correction is Fixed-Raw: the offset recorded for traceability.
	Correction int64
	// Previous is the last combined position before the switch.
	Previous int64
	// Jump is Fixed-Previous: how far the timeline moved at the switch.
	Jump int64
}

// String renders the switch in a stable diagnostic form.
func (s SwitchResult) String() string {
	return fmt.Sprintf("switch raw=%d fixed=%d correction=%d jump=%d",
		s.Raw, s.Fixed, s.Correction, s.Jump)
}

// Switch re-anchors the unwrapper at raw, deliberately crossing a source
// boundary. target is the tick position the new source should occupy on the
// combined timeline (for a gapless continuation, the previous fixed position
// plus the expected inter-sample step). Both the original timestamp and the
// applied correction are reported.
func (u *Unwrapper) Switch(raw uint64, target int64) (SwitchResult, error) {
	if !u.haveLast {
		return SwitchResult{}, report.New(report.StageClock, report.ClassTimebaseAmbiguity,
			"cannot switch source without a seeded sample")
	}
	prev := u.fixed
	raw %= u.modulus
	if target < int64(raw) {
		return SwitchResult{}, report.New(report.StageClock, report.ClassTimebaseAmbiguity,
			"switch target %d precedes new source timestamp %d", target, raw)
	}
	u.raw = raw
	u.fixed = target
	u.haveLast = true
	return SwitchResult{
		Raw:        raw,
		Fixed:      target,
		Correction: target - int64(raw),
		Previous:   prev,
		Jump:       target - prev,
	}, nil
}

// shortestDelta returns a-b reduced into (-M/2, M/2].
func shortestDelta(a, b, modulus int64) int64 {
	d := a - b
	half := modulus / 2
	if d > half {
		d -= modulus
	} else if d < -half {
		d += modulus
	}
	return d
}
