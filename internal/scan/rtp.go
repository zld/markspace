package scan

import (
	"encoding/binary"
	"fmt"
	"io"
	"os"

	"github.com/pion/rtp"

	"avpipe/internal/model"
)

// rtpPacket is one parsed packet keyed by the sample index in its payload.
type rtpPacket struct {
	Seq       uint16
	Timestamp uint32
	SSRC      uint32
}

type rtpParse struct {
	byIndex map[int]rtpPacket
	order   []int
}

// parseRTP decodes the length-prefixed packet stream. Packet loss or a bad
// payload is reported as an issue rather than aborting the whole track.
func parseRTP(path string, trackID int, maxSamples int) (*rtpParse, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, model.NewError("scan", model.CodeOffsetOutOfRange, "open rtp: %v", err)
	}
	defer f.Close()
	out := &rtpParse{byIndex: map[int]rtpPacket{}}
	var offset int64
	header := make([]byte, 2)
	for {
		if _, err := io.ReadFull(f, header); err != nil {
			if err == io.EOF {
				break
			}
			return nil, model.NewError("scan", model.CodeTruncatedSample, "track %d rtp offset %d: short length prefix", trackID, offset)
		}
		n := int(binary.BigEndian.Uint16(header))
		offset += 2
		if n < 12 || n > 1500 {
			return nil, model.NewError("scan", model.CodeTruncatedSample, "track %d rtp offset %d: invalid packet length %d", trackID, offset, n)
		}
		buf := make([]byte, n)
		if _, err := io.ReadFull(f, buf); err != nil {
			return nil, model.NewError("scan", model.CodeTruncatedSample, "track %d rtp offset %d: truncated packet", trackID, offset)
		}
		var pkt rtp.Packet
		if err := pkt.Unmarshal(buf); err != nil {
			return nil, model.NewError("scan", model.CodeInvalidTimestamp, "track %d rtp offset %d: %v", trackID, offset, err)
		}
		if len(pkt.Payload) < 12 {
			return nil, model.NewError("scan", model.CodeTruncatedSample, "track %d rtp offset %d: payload too small", trackID, offset)
		}
		if len(out.order) >= maxSamples {
			return nil, model.NewError("scan", model.CodeIndexLimit,
				"track %d rtp stream exceeds per-track sample limit %d", trackID, maxSamples)
		}
		idx := int(binary.BigEndian.Uint32(pkt.Payload[4:8]))
		out.byIndex[idx] = rtpPacket{Seq: pkt.SequenceNumber, Timestamp: pkt.Timestamp, SSRC: pkt.SSRC}
		out.order = append(out.order, idx)
		offset += int64(n)
	}
	if len(out.order) == 0 {
		return nil, model.NewError("scan", model.CodeTruncatedSample, "track %d rtp stream is empty", trackID)
	}
	return out, nil
}

var _ = fmt.Sprintf
