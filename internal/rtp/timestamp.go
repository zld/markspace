package rtp

import (
	"mediasync/internal/clock"
	"mediasync/internal/mserr"
)

// TimestampUnwrapper extends a 32-bit RTP media timestamp into a monotonic
// 64-bit value per track.
//
// RTP timestamps are 32 bits and wrap after roughly 26.5 hours at 48 kHz or
// 13.2 hours at 90 kHz. Alignment and gap reporting must not treat a wrap as a
// huge backwards jump, so every packet's timestamp is rebased onto a
// per-track running epoch. Like the sequence window, the comparison uses the
// half-range rule, so a genuine backwards step larger than 2^31 units is
// rejected rather than silently reinterpreted.
type TimestampUnwrapper struct {
	track string
	// base is the extended timestamp of the first packet.
	base int64
	// last is the most recent extended timestamp.
	last int64
	// have reports whether a timestamp has been seen.
	have bool
}

// NewTimestampUnwrapper creates an unwrapper for one track.
func NewTimestampUnwrapper(track string) *TimestampUnwrapper {
	return &TimestampUnwrapper{track: track}
}

// Unwrap returns the extended timestamp for a 32-bit RTP timestamp. The first
// call establishes the origin and returns 0-based extension. A step that moves
// backwards by more than 2^31 units is a structured error: it cannot be a
// wrap and would corrupt the timeline.
func (u *TimestampUnwrapper) Unwrap(ts uint32) (int64, error) {
	if !u.have {
		u.base = int64(ts)
		u.last = u.base
		u.have = true
		return u.base, nil
	}
	// Signed 32-bit delta from the last timestamp, applying the half-range
	// rule: the modular difference folds a wrap into the correct sign, so a
	// forward step across 0xffffffff appears as a small positive delta.
	delta := int32(ts - uint32(u.last))
	next := u.last + int64(delta)
	if next < 0 {
		return 0, mserr.New(mserr.InvalidTime, "rtp.unwrap",
			"timestamp wrapped below zero: last=%d delta=%d", u.last, delta).WithTrack(u.track)
	}
	// A wrap always folds to a positive delta, so a large negative delta can
	// only be a stream reset (SSRC reuse) rather than a reorder. Reject it
	// instead of mapping it to a bogus earlier time.
	if delta < 0 && -int64(delta) > 1<<30 {
		return 0, mserr.New(mserr.InvalidTime, "rtp.unwrap",
			"timestamp moved backwards by %d units", -int64(delta)).WithTrack(u.track)
	}
	u.last = next
	return next, nil
}

// Offset converts an extended timestamp to canonical ticks given the track's
// RTP clock rate. The result is the media offset from the first packet.
func (u *TimestampUnwrapper) Offset(tb clock.Timebase, clockRate uint32, extended int64) (int64, error) {
	if clockRate == 0 {
		return 0, mserr.New(mserr.OutOfBounds, "rtp.offset", "zero clock rate").WithTrack(u.track)
	}
	delta := extended - u.base
	if delta < 0 {
		return 0, mserr.New(mserr.InvalidTime, "rtp.offset", "negative media delta %d", delta).WithTrack(u.track)
	}
	return tb.Convert(delta, int64(clockRate))
}

// Last returns the most recent extended timestamp and whether one was seen.
func (u *TimestampUnwrapper) Last() (int64, bool) { return u.last, u.have }
