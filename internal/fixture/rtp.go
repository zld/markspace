package fixture

import (
	"encoding/binary"

	pionrtp "github.com/pion/rtp"
)

// RTPPackets builds a clean packet sequence starting at sequence 1.
func RTPPackets(count int, clockRate uint32, step uint32) [][]byte {
	out := make([][]byte, 0, count)
	for i := 0; i < count; i++ {
		p := &pionrtp.Packet{
			Header: pionrtp.Header{
				Version:        2,
				PayloadType:    96,
				SequenceNumber: uint16(1 + i),
				Timestamp:      uint32(i) * step,
				SSRC:           0x0BADCAFE,
				Marker:         i == count-1,
			},
			Payload: []byte{byte(i), byte(i + 1), byte(i + 2)},
		}
		out = append(out, mustMarshal(p))
	}
	return out
}

// PackRTP writes the length-prefixed packet file the pipeline consumes.
func PackRTP(packets [][]byte) []byte {
	var out []byte
	for _, p := range packets {
		var hdr [4]byte
		binary.BigEndian.PutUint32(hdr[:], uint32(len(p)))
		out = append(out, hdr[:]...)
		out = append(out, p...)
	}
	return out
}

func mustMarshal(p *pionrtp.Packet) []byte {
	b, err := p.Marshal()
	if err != nil {
		panic(err)
	}
	return b
}
