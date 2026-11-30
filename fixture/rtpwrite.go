package fixture

import (
	"encoding/binary"

	"github.com/pion/rtp"
)

// MaxRTPPayload is the MTU-sized payload limit used by the packetizer.
const MaxRTPPayload = 1200

// RTPPacket is one generated packet with the sequence context used by the
// damage injector.
type RTPPacket struct {
	Seq       uint16
	Timestamp uint32
	SSRC      uint32
	Marker    bool
	PT        uint8
	Payload   []byte
	Raw       []byte // length-prefixed wire form written to .rtp files
}

// Packetizer turns frame/audio payloads into a deterministic RTP stream.
type Packetizer struct {
	ssrc    uint32
	pt      uint8
	seq     uint16
	haveSeq bool
	ts      uint32
	haveTS  bool
}

// NewPacketizer creates a packetizer with fixed SSRC/PT and modular start
// values so wrap behavior is reproducible.
func NewPacketizer(ssrc, pt uint8, startSeq uint16, startTS uint32) *Packetizer {
	return &Packetizer{ssrc: uint32(ssrc), pt: pt, seq: startSeq, haveSeq: true, ts: startTS, haveTS: true}
}

// Push emits the RTP packets carrying one access unit at the given RTP
// timestamp. The last packet of the unit sets the marker bit.
func (p *Packetizer) Push(payload []byte, ts uint32) ([]RTPPacket, error) {
	var out []RTPPacket
	for off := 0; off < len(payload); {
		end := off + MaxRTPPayload
		if end > len(payload) {
			end = len(payload)
		}
		chunk := payload[off:end]
		last := end == len(payload)
		pkt := &rtp.Packet{
			Header: rtp.Header{
				Version:        2,
				PayloadType:    p.pt,
				SequenceNumber: p.seq,
				Timestamp:      ts,
				SSRC:           p.ssrc,
				Marker:         last,
			},
			Payload: append([]byte(nil), chunk...),
		}
		raw, err := pkt.Marshal()
		if err != nil {
			return nil, err
		}
		frame := make([]byte, 4+len(raw))
		binary.BigEndian.PutUint32(frame, uint32(len(raw)))
		copy(frame[4:], raw)
		out = append(out, RTPPacket{
			Seq: p.seq, Timestamp: ts, SSRC: p.ssrc,
			Marker: last, PT: p.pt, Payload: pkt.Payload, Raw: frame,
		})
		p.seq++
		off = end
	}
	return out, nil
}

// ConcatRaw concatenates length-prefixed packet frames for .rtp files.
func ConcatRaw(pkts []RTPPacket) []byte {
	n := 0
	for _, p := range pkts {
		n += len(p.Raw)
	}
	out := make([]byte, 0, n)
	for _, p := range pkts {
		out = append(out, p.Raw...)
	}
	return out
}

// Swap reorders two packets by index (in-window jitter simulation).
func Swap(pkts []RTPPacket, i, j int) {
	pkts[i], pkts[j] = pkts[j], pkts[i]
}

// Drop removes the packets in the given index set (out-of-window loss).
func Drop(pkts []RTPPacket, dropIdx map[int]bool) []RTPPacket {
	out := make([]RTPPacket, 0, len(pkts))
	for i, p := range pkts {
		if dropIdx[i] {
			continue
		}
		out = append(out, p)
	}
	return out
}

// Duplicate appends a copy of an existing packet right after it.
func Duplicate(pkts []RTPPacket, idx int) []RTPPacket {
	out := make([]RTPPacket, 0, len(pkts)+1)
	for i, p := range pkts {
		out = append(out, p)
		if i == idx {
			out = append(out, p)
		}
	}
	return out
}
