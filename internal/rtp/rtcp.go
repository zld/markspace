package ing

import (
	"github.com/pion/rtcp"

	"regress/internal"
)

// NTPEpochUnixSeconds is the number of seconds between the NTP epoch
// (1900-01-01) and the Unix epoch (1970-01-01).
const NTPEpochUnixSeconds = 2208988800

// SenderInfo is the synchronization information carried by one Sender Report.
// NTPTime is the 64-bit NTP fixed-point timestamp exactly as received; the
// nanosecond form is derived only through NTPToNanos.
type SenderInfo struct {
	SSRC    uint32
	NTPTime uint64
	RTPTime uint32
	Offset  int64 // input record offset
}

// RTCPReport is a parsed compound: sender reports plus a reference timestamp
// for replay sources that carry one.
type RTCPReport struct {
	Offset   int64
	Senders  []SenderInfo
	RefTimes []SenderInfo
}

// ParseRTCP parses raw RTCP bytes into sender reports and reference times.
// Malformed RTCP is a stable CodeRTCPInvalid error.
func ParseRTCP(raw []byte, offset int64) (RTCPReport, error) {
	rep := RTCPReport{Offset: offset}
	packets, err := rtcp.Unmarshal(raw)
	if err != nil {
		return rep, core.Wrap(core.CodeRTCPInvalid, core.PhaseRTCP, err,
			"parse RTCP at offset %d", offset).WithOffset(offset)
	}
	for _, p := range packets {
		switch v := p.(type) {
		case *rtcp.SenderReport:
			rep.Senders = append(rep.Senders, SenderInfo{
				SSRC: v.SSRC, NTPTime: v.NTPTime, RTPTime: v.RTPTime, Offset: offset,
			})
		case *rtcp.CompoundPacket:
			for _, inner := range *v {
				if sr, ok := inner.(*rtcp.SenderReport); ok {
					rep.Senders = append(rep.Senders, SenderInfo{
						SSRC: sr.SSRC, NTPTime: sr.NTPTime, RTPTime: sr.RTPTime, Offset: offset,
					})
				}
			}
		default:
			// Non-sender packets carry no clock mapping; ignore them.
		}
	}
	if len(rep.Senders) == 0 && len(rep.RefTimes) == 0 {
		return rep, core.NewError(core.CodeRTCPUnassociated, core.PhaseRTCP,
			"RTCP at offset %d carries no sender report", offset).WithOffset(offset)
	}
	return rep, nil
}

// NTPToNanos converts a 64-bit NTP timestamp to nanoseconds since the Unix
// epoch. The upper 32 bits are seconds, the lower 32 bits are fractional
// seconds. Values before 1970 are reported rather than wrapped.
func NTPToNanos(ntp uint64) (int64, error) {
	sec := int64(ntp >> 32)
	frac := uint64(ntp & 0xffffffff)
	unix := sec - NTPEpochUnixSeconds
	// The seconds word is 32 bits, so |unix| < 2^32 and unix*1e9 cannot
	// overflow int64; this check documents the invariant.
	if unix > (1<<62)/1_000_000_000 || unix < -((1<<62)/1_000_000_000) {
		return 0, core.NewError(core.CodeTimeOverflow, core.PhaseRTCP,
			"NTP timestamp %d is out of representable range", ntp)
	}
	// frac * 1e9 >> 32, computed by splitting to avoid uint64 overflow.
	ns := unix * 1_000_000_000
	fracNs := (frac * 1_000_000_000) >> 32
	return ns + int64(fracNs), nil
}

// NanosToNTP is the inverse of NTPToNanos for fixture construction.
func NanosToNTP(ns int64) uint64 {
	sec := ns / 1_000_000_000
	rem := ns % 1_000_000_000
	if rem < 0 {
		sec--
		rem += 1_000_000_000
	}
	frac := (uint64(rem) << 32) / 1_000_000_000
	return uint64(sec+NTPEpochUnixSeconds)<<32 | frac
}

// ClockMapping is a per-track RTP-to-shared-timeline mapping derived from an
// RTCP sender report and the RTP timestamp stream. OriginNanos is the shared
// nanosecond instant corresponding to RTPTime.
type ClockMapping struct {
	SSRC        uint32
	Rate        core.Rational
	OriginNanos int64
	Source      SenderInfo
}

// Calibrate maps a sender report onto the shared timeline. rtpRate is the
// track's RTP clock rate. Two reports for the same SSRC should agree; the
// caller decides how to treat disagreement.
func Calibrate(sr SenderInfo, rtpRate core.Rational) (ClockMapping, error) {
	if !rtpRate.Valid() {
		return ClockMapping{}, core.NewError(core.CodeTimebaseInvalid, core.PhaseRTCP,
			"RTCP calibration for SSRC %d has an invalid clock rate", sr.SSRC)
	}
	if sr.NTPTime == 0 {
		return ClockMapping{}, core.NewError(core.CodeRTCPInvalid, core.PhaseRTCP,
			"RTCP sender report for SSRC %d has a zero NTP timestamp", sr.SSRC)
	}
	ns, err := NTPToNanos(sr.NTPTime)
	if err != nil {
		return ClockMapping{}, err
	}
	if ns < 0 {
		return ClockMapping{}, core.NewError(core.CodeTimebaseInvalid, core.PhaseRTCP,
			"RTCP sender report for SSRC %d predates the Unix epoch", sr.SSRC)
	}
	return ClockMapping{
		SSRC:        sr.SSRC,
		Rate:        rtpRate,
		OriginNanos: ns,
		Source:      sr,
	}, nil
}

// RTPToNanos maps an RTP timestamp to the shared timeline by unwrapping the
// 32-bit timestamp around the sender report's RTPTime. It returns the nearest
// instant to the report anchor, so wraparound at 2^32 is handled.
func (m ClockMapping) RTPToNanos(ts uint32) (int64, error) {
	tick := int64(int32(ts - m.Source.RTPTime))
	ns, err := m.Rate.ToNanos(tick)
	if err != nil {
		return 0, err
	}
	sum, ok := core.SafeAdd(m.OriginNanos, ns)
	if !ok {
		return 0, core.NewError(core.CodeTimeOverflow, core.PhaseRTCP,
			"RTP timestamp %d maps outside int64", ts)
	}
	return sum, nil
}

// Unwrap32 extends a 32-bit RTP timestamp to 64 bits relative to a reference,
// following signed-distance arithmetic so 2^32 wraparound is handled once.
func Unwrap32(ts uint32, ref uint64) uint64 {
	base := ref &^ 0xffffffff
	cand := base + uint64(ts)
	best, bestD := cand, dist64(cand, ref)
	if base >= 0x100000000 {
		prev := base - 0x100000000 + uint64(ts)
		if d := dist64(prev, ref); d < bestD {
			best = prev
		}
	}
	next := base + 0x100000000 + uint64(ts)
	if d := dist64(next, ref); d < bestD {
		best = next
	}
	return best
}

func dist64(a, b uint64) uint64 {
	if a > b {
		return a - b
	}
	return b - a
}
