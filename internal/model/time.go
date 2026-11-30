// Package model defines the rational media timebase shared by all
// subsystems and the provenance-carrying error model. All arithmetic is
// integer/rational; floating point is never used for time accumulation.
package model

import (
	"fmt"
	"math/big"
)

// Timebase is a rational number of seconds per tick: Num/Den.
type Timebase struct {
	Num int64
	Den int64
}

// Validate rejects non-positive or zero components.
func (b Timebase) Validate() error {
	if b.Num <= 0 || b.Den <= 0 {
		return fmt.Errorf("invalid timebase %d/%d: numerator and denominator must be positive", b.Num, b.Den)
	}
	return nil
}

func (b Timebase) String() string { return fmt.Sprintf("%d/%d", b.Num, b.Den) }

// Instant is a timestamp expressed as integer Ticks of a Timebase.
type Instant struct {
	Ticks int64
	Base  Timebase
}

func (i Instant) String() string { return fmt.Sprintf("%d@%s", i.Ticks, i.Base) }

// rat returns the exact value of the instant in seconds as a rational.
func (i Instant) rat() *big.Rat {
	r := new(big.Rat).SetInt64(i.Ticks)
	r.Mul(r, new(big.Rat).SetInt64(i.Base.Num))
	r.Quo(r, new(big.Rat).SetInt64(i.Base.Den))
	return r
}

// Seconds returns the exact value of the instant in seconds. The base must
// be valid.
func (i Instant) Seconds() (*big.Rat, error) {
	if err := i.Base.Validate(); err != nil {
		return nil, err
	}
	return i.rat(), nil
}

// FromSeconds converts an exact rational number of seconds into the target
// base. The value must be exactly representable and fit in int64.
func FromSeconds(r *big.Rat, target Timebase) (Instant, error) {
	if err := target.Validate(); err != nil {
		return Instant{}, err
	}
	scaled := new(big.Rat).Mul(r, new(big.Rat).SetInt64(target.Den))
	scaled.Quo(scaled, new(big.Rat).SetInt64(target.Num))
	if !scaled.IsInt() {
		return Instant{}, fmt.Errorf("value %s not representable in base %s", r.RatString(), target)
	}
	q := scaled.Num()
	if !q.IsInt64() {
		return Instant{}, fmt.Errorf("value %s overflows int64 in base %s", r.RatString(), target)
	}
	return Instant{Ticks: q.Int64(), Base: target}, nil
}

// Convert re-expresses the instant in the target base. The conversion must
// be exact and fit in int64, otherwise an error is returned.
func (i Instant) Convert(target Timebase) (Instant, error) {
	if err := i.Base.Validate(); err != nil {
		return Instant{}, err
	}
	if err := target.Validate(); err != nil {
		return Instant{}, err
	}
	if i.Base == target {
		return i, nil
	}
	// ticks * base.Num * target.Den / (base.Den * target.Num)
	num := new(big.Int).SetInt64(i.Ticks)
	num.Mul(num, big.NewInt(i.Base.Num))
	num.Mul(num, big.NewInt(target.Den))
	den := new(big.Int).SetInt64(i.Base.Den)
	den.Mul(den, big.NewInt(target.Num))
	q, rem := new(big.Int).QuoRem(num, den, new(big.Int))
	if rem.Sign() != 0 {
		return Instant{}, fmt.Errorf("time %s not representable in base %s", i, target)
	}
	if !q.IsInt64() {
		return Instant{}, fmt.Errorf("time %s overflows int64 in base %s", i, target)
	}
	return Instant{Ticks: q.Int64(), Base: target}, nil
}

// Compare returns -1, 0 or 1. Bases must be valid.
func Compare(a, b Instant) (int, error) {
	if err := a.Base.Validate(); err != nil {
		return 0, err
	}
	if err := b.Base.Validate(); err != nil {
		return 0, err
	}
	return a.rat().Cmp(b.rat()), nil
}

// Add sums two instants; they must share a timebase.
func Add(a, b Instant) (Instant, error) {
	if a.Base != b.Base {
		return Instant{}, fmt.Errorf("cannot add %s and %s: different timebases", a, b)
	}
	r := new(big.Int).Add(big.NewInt(a.Ticks), big.NewInt(b.Ticks))
	if !r.IsInt64() {
		return Instant{}, fmt.Errorf("time overflow adding %s and %s", a, b)
	}
	return Instant{Ticks: r.Int64(), Base: a.Base}, nil
}

// Sub returns a-b; they must share a timebase.
func Sub(a, b Instant) (Instant, error) {
	if a.Base != b.Base {
		return Instant{}, fmt.Errorf("cannot subtract %s and %s: different timebases", a, b)
	}
	r := new(big.Int).Sub(big.NewInt(a.Ticks), big.NewInt(b.Ticks))
	if !r.IsInt64() {
		return Instant{}, fmt.Errorf("time overflow subtracting %s and %s", a, b)
	}
	return Instant{Ticks: r.Int64(), Base: a.Base}, nil
}

// Stage identifies one of the four fixed pipeline stages.
type Stage string

const (
	StageParse     Stage = "parse"
	StageTransform Stage = "transform"
	StageValidate  Stage = "validate"
	StageCommit    Stage = "commit"
)

// Stages lists the stages in their only legal order.
var Stages = []Stage{StageParse, StageTransform, StageValidate, StageCommit}

// Error carries full provenance for a processing failure: the pipeline
// stage, source file, track, and the original byte or sample offset. It
// never reports only corrected time values.
type Error struct {
	Stage  Stage
	File   string
	Track  string
	Offset int64 // byte offset or sample index in the source
	Reason string
	Err    error
}

func (e *Error) Error() string {
	s := fmt.Sprintf("stage=%s file=%s", e.Stage, e.File)
	if e.Track != "" {
		s += " track=" + e.Track
	}
	s += fmt.Sprintf(" offset=%d: %s", e.Offset, e.Reason)
	if e.Err != nil {
		s += ": " + e.Err.Error()
	}
	return s
}

func (e *Error) Unwrap() error { return e.Err }
