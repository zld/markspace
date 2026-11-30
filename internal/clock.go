// Package internal contains the reusable CMAF/fMP4 packaging verification,
// caching and recovery library. The cmd package only orchestrates it.
package internal

import (
	"fmt"
	"math/big"
)

// SharedClockRate is the common RTP media clock (90 kHz, RFC 6184 §7.1) used
// to align every representation on one rational time base.
const SharedClockRate uint64 = 90000

// RoundDir records how a boundary that cannot be represented exactly in the
// shared clock was rounded. Input times are never rewritten silently: every
// conversion keeps the exact rational value and the rounding metadata.
type RoundDir string

const (
	RoundExact RoundDir = "exact"
	RoundDown  RoundDir = "down"
	RoundUp    RoundDir = "up"
)

// Rational is an exact media time value expressed as Num ticks of a clock
// running at Den ticks per second.
type Rational struct {
	Num uint64
	Den uint64
}

// String renders the exact fraction (no decimal loss).
func (r Rational) String() string {
	return fmt.Sprintf("%d/%d", r.Num, r.Den)
}

// ClockTick is a representation-independent instant on the shared 90 kHz
// clock. Ticks is the rounded integer value; Exact keeps the lossless value so
// rounding error can always be recomputed instead of being hidden.
type ClockTick struct {
	Ticks  uint64   `json:"ticks"`
	Exact  Rational `json:"exact"`
	Round  RoundDir `json:"round"`
	ErrPpm uint64   `json:"err_ppm"` // |exact - rounded| scaled to parts per million
	NegErr bool     `json:"neg_err"` // true when rounding lowered the exact value
}

// Clock converts media-time values of any representation timescale onto the
// shared rational clock. It is safe for concurrent use because it holds no
// mutable state.
type Clock struct {
	rate uint64
}

// NewClock returns a clock on the shared 90 kHz RTP time base.
func NewClock() *Clock { return &Clock{rate: SharedClockRate} }

// Rate returns the shared clock rate in ticks per second.
func (c *Clock) Rate() uint64 { return c.rate }

// ToShared converts value (measured in srcTimescale ticks per second) into an
// exact shared-clock rational. No rounding happens here.
func (c *Clock) ToShared(value, srcTimescale uint64) Rational {
	if srcTimescale == 0 {
		panic("internal: zero timescale")
	}
	return Rational{Num: value * c.rate, Den: srcTimescale}
}

// Quantize rounds an exact shared-clock rational onto integer ticks and
// records the rounding direction plus the exact residual error.
func (c *Clock) Quantize(r Rational, up bool) ClockTick {
	num := new(big.Int).SetUint64(r.Num)
	den := new(big.Int).SetUint64(r.Den)
	q, rem := new(big.Int), new(big.Int)
	q.QuoRem(num, den, rem)
	out := ClockTick{Exact: r, Ticks: q.Uint64()}
	if rem.Sign() == 0 {
		out.Round = RoundExact
		return out
	}
	// Error in parts per million: rem*1e6 / (den*exact-tick). The ppm value is
	// computed against one tick so callers can compare across boundaries.
	ppmNum := new(big.Int).Mul(rem, big.NewInt(1_000_000))
	ppm := new(big.Int).Div(ppmNum, den)
	out.ErrPpm = ppm.Uint64()
	if up {
		out.Ticks++
		out.Round = RoundUp
		out.NegErr = false
	} else {
		out.Round = RoundDown
		out.NegErr = true
	}
	return out
}

// Convert is the common path: exact conversion followed by floor quantization,
// preserving rounding metadata for the manifest.
func (c *Clock) Convert(value, srcTimescale uint64) ClockTick {
	return c.Quantize(c.ToShared(value, srcTimescale), false)
}

// Delta returns the absolute distance between two quantized boundaries in
// shared-clock ticks. RTP wrap-around is handled at uint32 width when the
// timestamps originate from RTP packets.
func (c *Clock) Delta(a, b uint64) uint64 {
	if a > b {
		return a - b
	}
	return b - a
}

// WrapDelta compares two RTP (uint32) timestamps using serial-number
// arithmetic (RFC 3550 §A.3) and returns the absolute difference in ticks.
func WrapDelta(a, b uint32) uint32 {
	d := a - b
	if d&0x80000000 != 0 {
		d = b - a
	}
	return d
}
