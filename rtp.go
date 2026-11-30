package archive

import (
	"encoding/binary"
	"fmt"

	"github.com/pion/rtp"
)

// RTPFile is a deterministic local container for RTP packets: each packet is
// preceded by a 4-byte big-endian length. The format is intentionally simple so
// fixtures can be generated in-process and parsed without an external service.
type RTPFileHeader struct{}

// RTPPacket is the archived view of one received RTP packet.
type RTPPacket struct {
	SSRC      uint32 `json:"ssrc"`
	Seq       uint16 `json:"seq"`
	Timestamp uint32 `json:"timestamp"`
	Marker    bool   `json:"marker"`
	Payload   []byte `json:"-"`
	Offset    int64  `json:"offset"`
	HeaderLen int    `json:"header_len"`
}

// RTPResult contains the ordered stream plus transport-level accounting.
type RTPResult struct {
	Packets    int
	Duplicates int
	Reordered  int
	Missing    int
	Bursts     int
	Ordered    []RTPPacket
	Anomalies  []AnomalyError
	ClockRate  uint32
}

// ParseRTPFile parses length-prefixed RTP datagrams. A malformed length or an
// invalid RTP header is reported with its byte offset and parsing continues at
// the next length boundary; nothing is invented to fill the gap.
func ParseRTPFile(data []byte, part string, clockRate uint32) *RTPResult {
	res := &RTPResult{ClockRate: clockRate}
	if clockRate == 0 {
		res.ClockRate = 90000
	}
	off := 0
	for off+4 <= len(data) {
		n := int(binary.BigEndian.Uint32(data[off : off+4]))
		payloadOff := off + 4
		if n < 12 || n > len(data)-payloadOff {
			a := newAnomaly(CodeRTPMalformed, StageScan, part, int64(off), "rtp")
			a.Actual = fmt.Sprintf("length=%d available=%d", n, len(data)-payloadOff)
			a.Message = "invalid RTP record length; scanning stopped at last sound boundary"
			res.Anomalies = append(res.Anomalies, a)
			break
		}
		raw := data[payloadOff : payloadOff+n]
		var pkt rtp.Packet
		if err := pkt.Unmarshal(raw); err != nil {
			a := newAnomaly(CodeRTPMalformed, StageScan, part, int64(payloadOff), "rtp")
			a.Message = err.Error()
			res.Anomalies = append(res.Anomalies, a)
			off = payloadOff + n
			continue
		}
		res.Packets++
		res.Ordered = append(res.Ordered, RTPPacket{
			SSRC: pkt.SSRC, Seq: pkt.SequenceNumber, Timestamp: pkt.Timestamp,
			Marker: pkt.Marker, Payload: append([]byte(nil), pkt.Payload...),
			Offset: int64(payloadOff), HeaderLen: len(raw) - len(pkt.Payload),
		})
		off = payloadOff + n
	}
	if off < len(data) && len(data)-off > 0 {
		a := newAnomaly(CodeRTPMalformed, StageScan, part, int64(off), "rtp")
		a.Message = fmt.Sprintf("%d trailing bytes do not form a record", len(data)-off)
		res.Anomalies = append(res.Anomalies, a)
	}
	SortAnomalies(res.Anomalies)
	return res
}

// MediaTimeNs maps an RTP timestamp delta from base to nanoseconds. Timestamp
// wrap is handled by the caller via timestamp unwrapping; this helper only
// performs the scale conversion with overflow checks.
func MediaTimeNs(base, ts uint32, delta uint64, clockRate uint32) (int64, error) {
	if clockRate == 0 {
		return 0, fmt.Errorf("clock rate must be positive")
	}
	if delta > 1<<40 {
		return 0, ErrClockOverflow
	}
	ns := (delta * 1_000_000_000) / uint64(clockRate)
	if ns > 1<<63-1 {
		return 0, ErrClockOverflow
	}
	return int64(ns), nil
}
