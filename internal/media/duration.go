// Package media converts codec framing into exact rational durations. This is
// the single place where packet durations are derived; every other stage
// consumes the returned clock.Rat without further rounding.
package media

import (
	"rtrepair/internal/clock"
)

// opusFrameTenthMs maps an Opus TOC config (top 5 bits, values 0..31) to
// frame duration in tenths of a millisecond per RFC 6716 section 3.1. A
// packet may carry 1 or 2 equal-sized frames (TOC code 2/3); the multiplier
// is applied separately. The tenths unit keeps the 2.5 ms CELT mode exact.
var opusFrameTenthMs = [32]uint32{
	// SILK-only, NB/MB
	100, 100, 100, 100, // 0..3  (10 ms)
	200, 200, 200, 200, // 4..7  (20 ms)
	400, 400, 400, 400, // 8..11 (40 ms)
	// Hybrid, WB
	100, 100, 200, 200, // 12..15
	// CELT-only, FB
	25, 25, 25, 25, // 16..19 (2.5 ms)
	50, 50, 50, 50, // 20..23 (5 ms)
	100, 100, 100, 100, // 24..27
	200, 200, 200, 200, // 28..31
}

// OpusPacketDuration returns the exact total duration of an Opus RTP payload
// given its TOC byte. Code 2/3 packets contain two frames of equal duration.
func OpusPacketDuration(toc byte) clock.Rat {
	config := toc >> 3
	frames := uint32(1)
	if code := toc & 0x03; code == 2 || code == 3 {
		frames = 2
	}
	tenths := opusFrameTenthMs[config] * frames
	return clock.New(int64(tenths), 10000)
}

// AACFrameDuration returns the exact duration of an AAC frame from its sample
// count (1024 for AAC LC) and the stream clock rate in Hz.
func AACFrameDuration(samplesPerFrame, clockRate uint32) clock.Rat {
	if clockRate == 0 {
		panic("media: AAC clock rate must be non-zero")
	}
	return clock.New(int64(samplesPerFrame), int64(clockRate))
}

// Ticks converts an exact duration to RTP timestamp ticks at the given clock
// rate. Fixture data is generated so the result is integral; a non-integral
// result indicates inconsistent input and is reported via (value, false).
func Ticks(d clock.Rat, rate uint32) (int64, bool) {
	num := d.Num() * int64(rate)
	den := d.Den()
	if num%den != 0 {
		return 0, false
	}
	return num / den, true
}
