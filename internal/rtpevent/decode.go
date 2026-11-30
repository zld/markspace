// Package rtpevent decodes event records carried as RTP packets. The
// first packet in a record stream is the timing anchor; later packets
// express their instant as a wrap-aware RTP timestamp delta from it.
package rtpevent

import (
	"encoding/binary"
	"fmt"
	"os"

	"github.com/pion/rtp"

	"mediavault/internal/clock"
)

// Stable error codes for event record decoding.
const (
	ErrEmptyRecord   = "RTP_EMPTY_RECORD"
	ErrBadPacket     = "RTP_BAD_PACKET"
	ErrBadPayload    = "RTP_BAD_PAYLOAD"
	ErrClockMismatch = "RTP_CLOCK_MISMATCH"
	ErrAnchorMissing = "RTP_ANCHOR_MISSING"
)

// payloadLen is the fixed event payload: event sequence (u32),
// RTP clock rate (u32), reserved flags (u32) and an ASCII event ID
// padded with NUL bytes.
const payloadLen = 32

// Event is one decoded timing anchor.
type Event struct {
	ID        string
	Seq       int
	ClockRate uint32
	// Offset is the byte offset of the RTP packet in the record file.
	Offset int64
	// Time is the exact instant relative to the anchor, in seconds.
	Time clock.Rational
}

// ReadFile parses a length-prefixed RTP event record. Each record is
// a 4-byte big-endian packet length followed by one RTP packet.
func ReadFile(path string) ([]Event, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	if len(raw) == 0 {
		return nil, &clock.Error{Code: ErrEmptyRecord, Message: "event record file is empty"}
	}
	pkt := &rtp.Packet{}
	var (
		events        []Event
		off           int64
		anchorTS      uint32
		anchorClock   uint32
		anchorID      string
	)
	for len(raw) > 0 {
		if len(raw) < 4 {
			return nil, &clock.Error{Code: ErrBadPacket, Offset: off, Message: "truncated length prefix"}
		}
		n := int64(binary.BigEndian.Uint32(raw[:4]))
		raw = raw[4:]
		off += 4
		if n <= 0 || int(n) > len(raw) {
			return nil, &clock.Error{Code: ErrBadPacket, Offset: off, Message: "declared packet length exceeds record"}
		}
		pktOff := off
		if err := pkt.Unmarshal(raw[:n]); err != nil {
			return nil, &clock.Error{Code: ErrBadPacket, Offset: pktOff, Message: err.Error()}
		}
		ev, perr := parsePayload(pkt.Payload, pktOff)
		if perr != nil {
			return nil, perr
		}
		if len(events) == 0 {
			anchorTS, anchorClock, anchorID = pkt.Timestamp, ev.ClockRate, ev.ID
			ev.Time = clock.Rational{Num: 0, Den: uint64(anchorClock)}
		} else {
			if ev.ClockRate != anchorClock {
				return nil, &clock.Error{
					Code: ErrClockMismatch, EventID: ev.ID, EventSeq: ev.Seq, Offset: pktOff,
					Message: fmt.Sprintf("clock rate %d differs from anchor %s rate %d", ev.ClockRate, anchorID, anchorClock),
				}
			}
			// Signed 32-bit subtraction makes the delta wrap-safe for
			// forward jumps of less than 2^31 ticks.
			delta := int32(pkt.Timestamp - anchorTS)
			if delta < 0 {
				return nil, &clock.Error{
					Code: ErrBadPacket, EventID: ev.ID, EventSeq: ev.Seq, Offset: pktOff,
					Message: "event timestamp precedes the anchor",
				}
			}
			ev.Time = clock.Rational{Num: uint64(delta), Den: uint64(anchorClock)}
		}
		events = append(events, ev)
		raw = raw[n:]
		off += n
	}
	if len(events) == 0 {
		return nil, &clock.Error{Code: ErrAnchorMissing, Message: "no RTP packet decoded from record"}
	}
	return events, nil
}

func parsePayload(payload []byte, off int64) (Event, error) {
	if len(payload) != payloadLen {
		return Event{}, &clock.Error{Code: ErrBadPayload, Offset: off,
			Message: fmt.Sprintf("event payload must be %d bytes, got %d", payloadLen, len(payload))}
	}
	seq := binary.LittleEndian.Uint32(payload[0:4])
	rate := binary.LittleEndian.Uint32(payload[4:8])
	if rate == 0 {
		return Event{}, &clock.Error{Code: ErrClockMismatch, Offset: off, Message: "zero RTP clock rate"}
	}
	id := cstr(payload[12:])
	if id == "" {
		return Event{}, &clock.Error{Code: ErrBadPayload, Offset: off, Message: "empty event id"}
	}
	return Event{ID: id, Seq: int(seq), ClockRate: rate, Offset: off}, nil
}

func cstr(b []byte) string {
	for i, c := range b {
		if c == 0 {
			return string(b[:i])
		}
	}
	return string(b)
}

// EncodePacket builds the fixed-length event payload carried by a packet.
func EncodePacket(seq uint32, rate uint32, id string, rtpTS uint32, ssrc uint32) ([]byte, error) {
	payload := make([]byte, payloadLen)
	binary.LittleEndian.PutUint32(payload[0:4], seq)
	binary.LittleEndian.PutUint32(payload[4:8], rate)
	if len(id) > payloadLen-12 {
		return nil, fmt.Errorf("event id longer than %d bytes", payloadLen-12)
	}
	copy(payload[12:], id)
	pkt := &rtp.Packet{
		Header:  rtp.Header{SequenceNumber: uint16(seq), Timestamp: rtpTS, SSRC: ssrc, PayloadType: 96},
		Payload: payload,
	}
	return pkt.Marshal()
}
