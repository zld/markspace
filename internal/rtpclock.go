package internal

import (
	"github.com/pion/rtp"
)

// RTPClockAdapter bridges RTP packet timestamps (uint32, modular 2^32) and the
// library's shared rational clock. It exists so every representation, whether
// its input arrives as fMP4 or as RTP packets, is aligned on the same 90 kHz
// base using pion/rtp's canonical header marshalling.
type RTPClockAdapter struct {
	clock     *Clock
	ssrc      uint32
	firstTS   uint32
	haveFirst bool
	lastTS    uint32
}

// NewRTPClockAdapter binds an adapter to one synchronization source.
func NewRTPClockAdapter(ssrc uint32) *RTPClockAdapter {
	return &RTPClockAdapter{clock: NewClock(), ssrc: ssrc}
}

// Observe registers a packet's timestamp using serial-number arithmetic so
// wrap-around produces a monotonically increasing relative tick count.
func (a *RTPClockAdapter) Observe(pkt *rtp.Packet) (uint32, error) {
	if pkt.SSRC != a.ssrc {
		return 0, NewTraceError(ErrUnsupported,
			"rtp ssrc mismatch: packet belongs to a different source")
	}
	if !a.haveFirst {
		a.haveFirst = true
		a.firstTS = pkt.Timestamp
		a.lastTS = pkt.Timestamp
		return 0, nil
	}
	delta := WrapDelta(pkt.Timestamp, a.lastTS)
	a.lastTS = pkt.Timestamp
	return delta, nil
}

// RelativeTicks returns a packet's offset from the first observed packet in
// shared-clock ticks. RTP video already runs at 90 kHz, so for the shared
// clock the value is exact; other payload rates use the clock conversion.
func (a *RTPClockAdapter) RelativeTicks(pkt *rtp.Packet, payloadRate uint32) (ClockTick, error) {
	if !a.haveFirst {
		return ClockTick{}, NewTraceError(ErrUnsupported,
			"rtp adapter has no reference packet")
	}
	rel := pkt.Timestamp - a.firstTS // modular subtraction is intentional
	if payloadRate == 0 || payloadRate == uint32(a.clock.Rate()) {
		return ClockTick{
			Ticks: uint64(rel),
			Exact: Rational{Num: uint64(rel), Den: a.clock.Rate()},
			Round: RoundExact,
		}, nil
	}
	return a.clock.Convert(uint64(rel), uint64(payloadRate)), nil
}

// MarshalPacket renders a packet through pion/rtp, proving the timestamp that
// gets aligned is the exact on-wire value rather than a recomputed copy.
func (a *RTPClockAdapter) MarshalPacket(pkt *rtp.Packet) ([]byte, error) {
	return pkt.Marshal()
}

// AlignRTPToSegment expresses an RTP-derived shared tick at a representation's
// timescale, mirroring the fixture's grid conversion for cross-checking fMP4
// and RTP inputs against one another.
func (a *RTPClockAdapter) AlignRTPToSegment(tick uint64, timescale uint32) uint64 {
	return tick * uint64(timescale) / a.clock.Rate()
}

// SSRC returns the bound synchronization source.
func (a *RTPClockAdapter) SSRC() uint32 { return a.ssrc }
