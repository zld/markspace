// Package clock unifies the event time base, the RTP clock and the
// sample time base. Event instants are exact rational numbers; mapping
// them to discrete sample indices is rounded to the nearest sample, so
// the residual error never exceeds half a sample period.
package clock

import (
	"fmt"
	"math/big"
)

// Stable error codes shared by event decoding and range indexing.
const (
	ErrOutOfRange  = "CLOCK_OUT_OF_RANGE"
	ErrBadRational = "CLOCK_BAD_RATIONAL"
)

// Error identifies the first event that failed a mapping or validation.
type Error struct {
	Code      string
	EventID   string
	EventSeq  int
	Offset    int64 // byte offset inside the event record, when known
	Message   string
}

func (e *Error) Error() string {
	return fmt.Sprintf("%s for event %q (seq=%d): %s", e.Code, e.EventID, e.EventSeq, e.Message)
}

// Rational is an exact non-negative time value in seconds.
type Rational struct {
	Num uint64
	Den uint64
}

// String renders the reduced fraction, e.g. 1/48000 -> "1/48000".
func (r Rational) String() string {
	if r.Den == 0 {
		return fmt.Sprintf("%d/0", r.Num)
	}
	g := new(big.Int).GCD(nil, nil, new(big.Int).SetUint64(r.Num), new(big.Int).SetUint64(r.Den)).Uint64()
	return fmt.Sprintf("%d/%d", r.Num/g, r.Den/g)
}

// Mapper converts seconds into sample indices against a fixed rate.
type Mapper struct {
	SampleRate uint64
	// TotalFrames is the exclusive upper bound of valid sample indices.
	TotalFrames int64
}

// Mapping is the resolved location of one event on the sample axis.
type Mapping struct {
	EventID      string
	EventSeq     int
	Time         Rational
	Sample       int64
	// ErrorSamples is the signed residual (sample - time*rate) in
	// fractional samples, expressed as an exact fraction.
	ErrorSamples Rational
}

// MapTime rounds an exact rational time to the nearest sample index.
// The rounding residual is strictly bounded by one half sample.
func (m *Mapper) MapTime(t Rational) (sample int64, errSamples Rational, err error) {
	if t.Den == 0 {
		return 0, Rational{}, &Error{Code: ErrBadRational, Message: "rational denominator is zero"}
	}
	// sample = floor((Num*rate + Den/2) / Den)  (nearest, halves round up)
	num := new(big.Int).Mul(new(big.Int).SetUint64(t.Num), new(big.Int).SetUint64(m.SampleRate))
	den := new(big.Int).SetUint64(t.Den)
	numScaled := new(big.Int).Set(num)
	half := new(big.Int).Quo(den, big.NewInt(2))
	q := new(big.Int).Quo(new(big.Int).Add(numScaled, half), den)
	if !q.IsInt64() {
		return 0, Rational{}, &Error{Code: ErrOutOfRange, Message: "mapped sample index overflows int64"}
	}
	sample = q.Int64()
	if sample < 0 || sample >= m.TotalFrames {
		return sample, Rational{}, &Error{Code: ErrOutOfRange, Message: fmt.Sprintf("sample %d outside material bounds", sample)}
	}
	// residual = sample - Num*rate/Den = (sample*Den - Num*rate)/Den.
	resNum := new(big.Int).Sub(new(big.Int).Mul(q, den), num)
	res := absBig(resNum)
	g := new(big.Int).GCD(nil, nil, new(big.Int).SetUint64(res), new(big.Int).SetUint64(t.Den)).Uint64()
	if g == 0 {
		g = 1
	}
	errSamples = Rational{Num: res / g, Den: t.Den / g}
	return sample, errSamples, nil
}

// MapEvent maps one event and enforces the material bounds, reporting
// the first failing event identity on the returned Error.
func (m *Mapper) MapEvent(eventID string, seq int, offset int64, t Rational) (Mapping, error) {
	sample, residual, err := m.MapTime(t)
	if err != nil {
		ce := err.(*Error)
		ce.EventID, ce.EventSeq, ce.Offset = eventID, seq, offset
		return Mapping{}, ce
	}
	if sample < 0 || sample >= m.TotalFrames {
		return Mapping{}, &Error{
			Code:     ErrOutOfRange,
			EventID:  eventID,
			EventSeq: seq,
			Offset:   offset,
			Message:  fmt.Sprintf("sample %d outside [0,%d)", sample, m.TotalFrames),
		}
	}
	return Mapping{EventID: eventID, EventSeq: seq, Time: t, Sample: sample, ErrorSamples: residual}, nil
}

// WithinHalfSample reports whether a residual fraction is <= 1/2.
func WithinHalfSample(r Rational) bool {
	if r.Den == 0 {
		return false
	}
	// Num/Den <= 1/2  <=>  2*Num <= Den
	return r.Num*2 <= r.Den
}

func absBig(x *big.Int) uint64 {
	if x.Sign() < 0 {
		x = new(big.Int).Neg(x)
	}
	return x.Uint64()
}
