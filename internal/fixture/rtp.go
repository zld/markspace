package fixture

import (
	"bytes"
	"encoding/binary"
	"fmt"
	"os"

	"github.com/pion/rtp"

	"avpipe/internal/model"
)

const (
	rtpPayloadType = 96
	rtpBaseSeq     = 65530 // wraps inside a short run, exercising sequence rollover
)

// writeRTP emits one length-prefixed RTP packet per sample. A source switch is
// represented by an SSRC change; the payload carries the stable input key.
func writeRTP(path string, t model.PlanTrack, plan model.Plan, samples []sample, f fault) error {
	var file bytes.Buffer
	seq := rtp.NewFixedSequencer(rtpBaseSeq)
	for i, s := range samples {
		if f.truncateAt >= 0 && i > f.truncateAt {
			break
		}
		ssrc := uint32(0x1000 + t.ID)
		if f.switchAtSample >= 0 && i >= f.switchAtSample {
			ssrc = uint32(0x2000 + t.ID)
		}
		pkt := &rtp.Packet{
			Header: rtp.Header{
				Version:        2,
				PayloadType:    rtpPayloadType,
				SequenceNumber: seq.NextSequenceNumber(),
				Timestamp:      rawTicks(s, plan, f),
				SSRC:           ssrc,
				Marker:         true,
			},
			Payload: make([]byte, 16),
		}
		binary.BigEndian.PutUint32(pkt.Payload[0:4], uint32(t.ID))
		binary.BigEndian.PutUint32(pkt.Payload[4:8], uint32(i))
		binary.BigEndian.PutUint32(pkt.Payload[8:12], uint32(s.size))
		raw, err := pkt.Marshal()
		if err != nil {
			return fmt.Errorf("fixture: marshal rtp: %w", err)
		}
		var lenBuf [2]byte
		binary.BigEndian.PutUint16(lenBuf[:], uint16(len(raw)))
		file.Write(lenBuf[:])
		file.Write(raw)
	}
	if err := os.WriteFile(path, file.Bytes(), 0o644); err != nil {
		return fmt.Errorf("fixture: write rtp %s: %w", path, err)
	}
	return nil
}
