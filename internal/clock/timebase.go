// Package clock defines the single canonical timebase used by every
// mediasync component and the drift model that maps a source clock onto it.
//
// All times are integer ticks. A Timebase fixes how many ticks make one
// second, so a conversion from a legal input time is exact whenever the input
// is an integer number of milliseconds (1 ms = 90 ticks at 90 kHz) or an exact
// frame duration of a supported rate. Conversions that are not exactly
// representable round to nearest and never deviate by more than one tick.
package clock

import (
	"errors"
	"math"
	"math/big"

	"mediasync/internal/mserr"
)

// Canonical is the timebase used by the pipeline: 90 kHz, exactly divisible
// by 24, 25, 30, 50 and 60 fps and by the NTSC 1001 rate.
var Canonical = Timebase{TicksPerSecond: 90000}

// tick rational arithmetic uses math/big for exactness; Convert returns a
// value rounded to nearest, so representable inputs are exact and every other
// legal input is within half a tick.

// Timebase is a positive number of integer ticks per second.
type Timebase struct {
	TicksPerSecond int64
}

// Validate reports whether the timebase is usable.
func (tb Timebase) Validate() error {
	if tb.TicksPerSecond <= 0 {
		return mserr.New(mserr.OutOfBounds, "clock.timebase", "ticks per second must be positive, got %d", tb.TicksPerSecond)
	}
	return nil
}

// Rate is an exact rational number of frames per second, e.g. 30000/1001.
type Rate struct {
	Num int64
	Den int64
}

// Common rates.
var (
	Rate24    = Rate{24, 1}
	Rate25    = Rate{25, 1}
	Rate30    = Rate{30, 1}
	Rate50    = Rate{50, 1}
	Rate60    = Rate{60, 1}
	Rate2997  = Rate{30000, 1001} // 29.97
	Rate23976 = Rate{24000, 1001} // 23.976
)

// Validate reports whether the rate is a positive rational.
func (r Rate) Validate() error {
	if r.Num <= 0 || r.Den <= 0 {
		return mserr.New(mserr.InvalidRange, "clock.rate", "frame rate must be positive, got %d/%d", r.Num, r.Den)
	}
	return nil
}

// Seconds returns the frame duration as seconds per frame: Den/Num.
func (r Rate) String() string {
	return big.NewRat(r.Num, r.Den).RatString()
}

// Approx returns Num/Den as a float, used only for display and comparisons
// that do not affect tick output.
func (r Rate) Approx() float64 { return float64(r.Num) / float64(r.Den) }

// fpt is a frame period expressed in ticks exactly as a rational.
type fpt struct{ num, den int64 }

func (r Rate) ticksPerFrame(tb Timebase) fpt {
	return fpt{num: tb.TicksPerSecond * r.Den, den: r.Num}
}

// FrameTick returns the canonical tick of a frame index (0 based) at rate r.
// It is exact for the supported rates in Canonical. An error is returned if
// any intermediate value overflows int64.
func (tb Timebase) FrameTick(frame int64, r Rate) (int64, error) {
	if err := tb.Validate(); err != nil {
		return 0, err
	}
	if err := r.Validate(); err != nil {
		return 0, err
	}
	if frame < 0 {
		return 0, mserr.New(mserr.InvalidTime, "clock.frame_tick", "negative frame index %d", frame).WithTick(frame)
	}
	// ticks = frame * r.Den * tb.TicksPerSecond / r.Num
	num := new(big.Int).Mul(big.NewInt(frame), big.NewInt(r.Den))
	num.Mul(num, big.NewInt(tb.TicksPerSecond))
	return roundDivInt(num, big.NewInt(r.Num))
}

// FrameDurationTicks returns the rounded ticks per frame. It is only used
// for bounds checks; timeline math uses exact rational periods.
func (tb Timebase) FrameDurationTicks(r Rate) (int64, error) {
	return tb.FrameTick(1, r)
}

// Convert maps num/den seconds to nearest ticks. den must be positive and num
// non-negative. The result differs from the exact rational value by at most
// half a tick.
func (tb Timebase) Convert(num, den int64) (int64, error) {
	if err := tb.Validate(); err != nil {
		return 0, err
	}
	if den <= 0 {
		return 0, mserr.New(mserr.InvalidRange, "clock.convert", "denominator must be positive, got %d", den)
	}
	if num < 0 {
		return 0, mserr.New(mserr.InvalidTime, "clock.convert", "negative time numerator %d", num)
	}
	// ticks = num * tps / den
	n := new(big.Int).Mul(big.NewInt(num), big.NewInt(tb.TicksPerSecond))
	return roundDivInt(n, big.NewInt(den))
}

// ConvertFloat maps seconds to nearest ticks, rejecting NaN, infinities and
// negative values. It exists for external integrations only; all internal
// parsers use exact integer or rational inputs.
func (tb Timebase) ConvertFloat(seconds float64) (int64, error) {
	if math.IsNaN(seconds) || math.IsInf(seconds, 0) {
		return 0, mserr.New(mserr.InvalidTime, "clock.convert_float", "non-finite seconds %v", seconds)
	}
	if seconds < 0 {
		return 0, mserr.New(mserr.InvalidTime, "clock.convert_float", "negative seconds %v", seconds)
	}
	if seconds > float64(math.MaxInt64)/float64(tb.TicksPerSecond) {
		return 0, mserr.New(mserr.OutOfBounds, "clock.convert_float", "seconds out of range %v", seconds)
	}
	num := int64(math.Round(seconds * float64(tb.TicksPerSecond)))
	return num, nil
}

// TicksToMillis converts a tick value to nearest milliseconds for display.
func (tb Timebase) TicksToMillis(tick int64) int64 {
	if tick <= 0 {
		return 0
	}
	return int64(math.Round(float64(tick) * 1000 / float64(tb.TicksPerSecond)))
}

// roundDivInt divides n/d (d>0) rounding half away from zero and reports an
// overflow as a structured error instead of wrapping.
func roundDivInt(n, d *big.Int) (int64, error) {
	if d.Sign() <= 0 {
		return 0, errors.New("clock: non-positive divisor")
	}
	q, r := new(big.Int).QuoRem(n, d, new(big.Int))
	// r is non-negative because n >= 0.
	r.Mul(r, big.NewInt(2))
	if r.Cmp(d) >= 0 {
		q.Add(q, big.NewInt(1))
	}
	if !q.IsInt64() {
		return 0, mserr.New(mserr.OutOfBounds, "clock.round", "time value %s overflows int64", q.String())
	}
	return q.Int64(), nil
}

// DriftSample pairs a source clock reading with the reference reading that
// should correspond to it, both in ticks.
type DriftSample struct {
	Source int64
	Ref    int64
}

// DriftModel is an exact affine correction source -> reference:
//
//	corrected = round(scale*source + offset)
//
// where scale and offset are rationals fitted by least squares. It records
// the resulting correction at the last sample so callers can report how much
// they moved the source clock.
type DriftModel struct {
	tb     Timebase
	scale  *big.Rat
	offset *big.Rat

	// The observed correction applied to the last reported sample, in ticks.
	lastCorrection int64
	haveLast       bool
	lastSource     int64
}

// NewDrift returns an identity model.
func NewDrift(tb Timebase) *DriftModel {
	return &DriftModel{tb: tb, scale: big.NewRat(1, 1), offset: big.NewRat(0, 1)}
}

// Fit computes the least squares affine correction from at least two samples
// with distinct source values. Samples must be non-negative and sorted by
// source is not required. A degenerate input (fewer than two distinct source
// points) returns an error instead of silently using identity.
func (m *DriftModel) Fit(samples []DriftSample) error {
	if len(samples) < 2 {
		return mserr.New(mserr.InvalidRange, "clock.drift_fit", "need at least two samples, got %d", len(samples))
	}
	// Least squares with exact rationals.
	var n int64
	sx := new(big.Rat)
	sy := new(big.Rat)
	sxx := new(big.Rat)
	sxy := new(big.Rat)
	minS, maxS := samples[0].Source, samples[0].Source
	for _, s := range samples {
		if s.Source < 0 || s.Ref < 0 {
			return mserr.New(mserr.InvalidTime, "clock.drift_fit", "negative sample source=%d ref=%d", s.Source, s.Ref)
		}
		if s.Source < minS {
			minS = s.Source
		}
		if s.Source > maxS {
			maxS = s.Source
		}
		x := new(big.Rat).SetInt64(s.Source)
		y := new(big.Rat).SetInt64(s.Ref)
		sx.Add(sx, x)
		sy.Add(sy, y)
		sxx.Add(sxx, new(big.Rat).Mul(x, x))
		sxy.Add(sxy, new(big.Rat).Mul(x, y))
		n++
	}
	if minS == maxS {
		return mserr.New(mserr.InvalidRange, "clock.drift_fit", "all samples share source %d", minS)
	}
	nf := new(big.Rat).SetInt64(n)
	// denom = n*sxx - sx*sx
	denom := new(big.Rat).Sub(new(big.Rat).Mul(nf, sxx), new(big.Rat).Mul(sx, sx))
	if denom.Sign() == 0 {
		return mserr.New(mserr.InvalidRange, "clock.drift_fit", "degenerate sample set")
	}
	// scale = (n*sxy - sx*sy) / denom
	num := new(big.Rat).Sub(new(big.Rat).Mul(nf, sxy), new(big.Rat).Mul(sx, sy))
	scale := new(big.Rat).Quo(num, denom)
	if scale.Sign() <= 0 {
		return mserr.New(mserr.InvalidRange, "clock.drift_fit", "fitted scale %s is not positive", scale.RatString())
	}
	// offset = mean(y) - scale*mean(x)
	meanY := new(big.Rat).Quo(sy, nf)
	meanX := new(big.Rat).Quo(sx, nf)
	offset := new(big.Rat).Sub(meanY, new(big.Rat).Mul(scale, meanX))
	m.scale, m.offset = scale, offset
	m.haveLast = false
	return nil
}

// Scale returns the fitted scale as a rational string.
func (m *DriftModel) Scale() string { return m.scale.RatString() }

// OffsetTicks returns the fitted tick offset rounded to nearest.
func (m *DriftModel) OffsetTicks() (int64, error) { return ratToInt(m.offset) }

// Correct maps a source tick to the reference tickbase.
func (m *DriftModel) Correct(source int64) (int64, error) {
	if source < 0 {
		return 0, mserr.New(mserr.InvalidTime, "clock.drift_correct", "negative source tick %d", source).WithTick(source)
	}
	v := new(big.Rat).Mul(m.scale, new(big.Rat).SetInt64(source))
	v.Add(v, m.offset)
	if v.Sign() < 0 {
		return 0, mserr.New(mserr.InvalidRange, "clock.drift_correct", "correction yields negative tick for source %d", source).WithTick(source)
	}
	out, err := ratToInt(v)
	if err != nil {
		return 0, err
	}
	m.lastSource, m.lastCorrection = source, out-source
	m.haveLast = true
	return out, nil
}

// LastCorrection returns the correction applied to the most recent
// Correct call, in ticks, and whether such a call happened.
func (m *DriftModel) LastCorrection() (int64, bool) {
	return m.lastCorrection, m.haveLast
}

// Apply maps every tick in src through the model, recording the summed
// absolute correction. The returned slice is new.
func (m *DriftModel) Apply(src []int64) ([]int64, int64, error) {
	out := make([]int64, len(src))
	var total int64
	for i, t := range src {
		v, err := m.Correct(t)
		if err != nil {
			return nil, 0, err
		}
		out[i] = v
		total += abs64(v - t)
	}
	return out, total, nil
}

// ratToInt rounds a rational to nearest integer, half away from zero.
func ratToInt(r *big.Rat) (int64, error) {
	num := new(big.Int).Set(r.Num())
	den := new(big.Int).Set(r.Denom())
	neg := num.Sign() < 0
	if neg {
		num.Neg(num)
	}
	// floor((2*num + den) / (2*den)) for non-negative, then restore sign.
	twice := new(big.Int).Lsh(num, 1)
	twice.Add(twice, den)
	div := new(big.Int).Lsh(den, 1)
	q := new(big.Int).Quo(twice, div)
	if neg {
		q.Neg(q)
	}
	if !q.IsInt64() {
		return 0, mserr.New(mserr.OutOfBounds, "clock.round", "value %s overflows int64", q.String())
	}
	return q.Int64(), nil
}

func abs64(v int64) int64 {
	if v < 0 {
		if v == math.MinInt64 {
			return math.MaxInt64
		}
		return -v
	}
	return v
}
