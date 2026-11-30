// Package model defines the integer-nanosecond time basis and the stable
// ordering keys shared by every avpipe subsystem.
package model

import (
	"errors"
	"fmt"
	"math/bits"
)

// NanoPerSecond is the single time unit used across the pipeline.
const NanoPerSecond int64 = 1_000_000_000

// MaxSampleTicks bounds a raw clock reading so tick->nanosecond conversion can
// never overflow int64.
const MaxSampleTicks int64 = 1 << 40

var (
	// ErrInvalidTimescale reports a zero or absurd clock rate.
	ErrInvalidTimescale = errors.New("invalid timescale")
	// ErrTimeOverflow reports a raw timestamp outside the supported range.
	ErrTimeOverflow = errors.New("timestamp overflows nanosecond range")
	// ErrNegativeTime reports a timestamp below the track epoch.
	ErrNegativeTime = errors.New("timestamp precedes track epoch")
)

// SourceClock names the clock a timestamp came from.
type SourceClock string

const (
	ClockMP4  SourceClock = "mp4"
	ClockRTP  SourceClock = "rtp"
	ClockWall SourceClock = "wall"
)

// Valid reports whether c is a clock understood by the repair subsystem.
func (c SourceClock) Valid() bool {
	switch c {
	case ClockMP4, ClockRTP, ClockWall:
		return true
	}
	return false
}

// TicksToNS converts clock ticks to integer nanoseconds with round-half-up.
// ticks must be non-negative and timescale must be non-zero.
func TicksToNS(ticks int64, timescale uint32) (int64, error) {
	if timescale == 0 {
		return 0, ErrInvalidTimescale
	}
	if ticks < 0 {
		return 0, ErrNegativeTime
	}
	if ticks > MaxSampleTicks {
		return 0, ErrTimeOverflow
	}
	hi, lo := bits.Mul64(uint64(ticks), uint64(NanoPerSecond))
	if hi != 0 {
		return 0, ErrTimeOverflow
	}
	q, r := bits.Div64(0, lo, uint64(timescale))
	if 2*r >= uint64(timescale) {
		q++
	}
	if q > uint64(1<<62) {
		return 0, ErrTimeOverflow
	}
	return int64(q), nil
}

// NSToTicks converts integer nanoseconds back to clock ticks, rounding down.
func NSToTicks(ns int64, timescale uint32) (int64, error) {
	if timescale == 0 {
		return 0, ErrInvalidTimescale
	}
	if ns < 0 {
		return 0, ErrNegativeTime
	}
	hi, lo := bits.Mul64(uint64(ns), uint64(timescale))
	if hi != 0 {
		return 0, ErrTimeOverflow
	}
	q, _ := bits.Div64(0, lo, uint64(NanoPerSecond))
	return int64(q), nil
}

// WrapSpanTicks is one full 32-bit clock revolution.
const WrapSpanTicks int64 = 1 << 32

// WrapSpanNS returns one 32-bit revolution expressed in nanoseconds for the
// given timescale.
func WrapSpanNS(timescale uint32) (int64, error) {
	return TicksToNS(WrapSpanTicks, timescale)
}

// Timestamp carries a clock reading and its mapped position on the output
// timeline. Raw = Corrected + Offset always holds for repaired samples.
type Timestamp struct {
	Clock       SourceClock
	Timescale   uint32
	RawTicks    int64
	RawNS       int64
	CorrectedNS int64
	OffsetNS    int64
	Wrapped     bool
}

// SortKey implements requirement 1: corrected timestamp first, then track
// number, then sample index so ties are stable and deterministic.
type SortKey struct {
	CorrectedNS int64
	TrackID     int
	SampleIndex int
}

// Less orders sort keys ascending on every component.
func (k SortKey) Less(other SortKey) bool {
	if k.CorrectedNS != other.CorrectedNS {
		return k.CorrectedNS < other.CorrectedNS
	}
	if k.TrackID != other.TrackID {
		return k.TrackID < other.TrackID
	}
	return k.SampleIndex < other.SampleIndex
}

// SampleKey is the stable identity of an input sample. It is used both for
// output de-duplication and for deterministic sorting assertions.
type SampleKey struct {
	TrackID     int   `json:"track"`
	SampleIndex int   `json:"sample"`
	RawNS       int64 `json:"raw_ns"`
	InputOffset int64 `json:"input_offset"`
}

// String renders the key in the on-disk form.
func (k SampleKey) String() string {
	return fmt.Sprintf("%d:%d:%d:%d", k.TrackID, k.SampleIndex, k.RawNS, k.InputOffset)
}
