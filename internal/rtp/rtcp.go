package ing

import (
	"encoding/binary"

	"regress/internal"
)

// RTCP packet types handled here. A sender report is the only packet that
// carries a clock mapping, so other packet types are skipped by length.
const (
	rtcpTypeSR   = 200
	rtcpHeaderLen = 4   // version/count, type, length
	rtcpSRFixed   = 24  // SSRC + NTP + RTP + packet/octet counts
	rtcpReportLen = 24  // one reception report block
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

// ParseRTCP walks a compound RTCP datagram and extracts every sender report.
// It validates each packet's header, length and version; malformed input is a
// stable CodeRTCPInvalid error. Non-sender packets are skipped by length, so
// a receiver report or SDES block before the sender report still parses.
func ParseRTCP(raw []byte, offset int64) (RTCPReport, error) {
	rep := RTCPReport{Offset: offset}
	pos := 0
	for pos < len(raw) {
		if len(raw)-pos < rtcpHeaderLen {
			return rep, core.NewError(core.CodeRTCPInvalid, core.PhaseRTCP,
				"RTCP at offset %d has a truncated packet header", offset).WithOffset(offset)
		}
		version := raw[pos] >> 6
		if version != 2 {
			return rep, core.NewError(core.CodeRTCPInvalid, core.PhaseRTCP,
				"RTCP at offset %d has packet version %d, want 2", offset, version).WithOffset(offset)
		}
		count := int(raw[pos] & 0x1f)
		ptype := raw[pos+1]
		lengthWords := int(binary.BigEndian.Uint16(raw[pos+2:]))
		packetLen := (lengthWords + 1) * 4
		if packetLen < rtcpHeaderLen || packetLen > len(raw)-pos {
			return rep, core.NewError(core.CodeRTCPInvalid, core.PhaseRTCP,
				"RTCP packet type %d at offset %d declares %d bytes, %d remain",
				ptype, offset+int64(pos), packetLen, len(raw)-pos).WithOffset(offset)
		}
		if ptype == rtcpTypeSR {
			body := raw[pos+rtcpHeaderLen : pos+packetLen]
			if len(body) < rtcpSRFixed {
				return rep, core.NewError(core.CodeRTCPInvalid, core.PhaseRTCP,
					"RTCP sender report at offset %d is too short", offset+int64(pos)).WithOffset(offset)
			}
			rep.Senders = append(rep.Senders, SenderInfo{
				SSRC:    binary.BigEndian.Uint32(body[0:4]),
				NTPTime: binary.BigEndian.Uint64(body[4:12]),
				RTPTime: binary.BigEndian.Uint32(body[12:16]),
				Offset:  offset,
			})
			if rtcpSRFixed+count*rtcpReportLen > len(body) {
				return rep, core.NewError(core.CodeRTCPInvalid, core.PhaseRTCP,
					"RTCP sender report at offset %d declares %d report blocks, too few bytes",
					offset+int64(pos), count).WithOffset(offset)
			}
		}
		pos += packetLen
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
