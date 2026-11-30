package media

import (
	"encoding/binary"
	"io"
	"os"

	"github.com/pion/rtp"

	"mediasync/model"
)

// RTPStream is a length-prefixed sequence of marshaled RTP packets stored
// alongside each MP4 segment. Each 2-byte big-endian length is followed by one
// complete RTP packet; the packet sequence carries the raw timestamps and
// sequence numbers that drive the unified timeline.
type RTPStream struct {
	Source  string
	Packets []*rtp.Packet
}

// WriteRTPStream serializes packets in their given (possibly out-of-order)
// delivery order.
func WriteRTPStream(path string, packets []*rtp.Packet) error {
	f, err := os.Create(path)
	if err != nil {
		return model.NewError(model.CatMalformedMedia, path, err.Error())
	}
	defer f.Close()
	return WriteRTPPackets(f, packets)
}

// WriteRTPPackets writes packets to any writer.
func WriteRTPPackets(w io.Writer, packets []*rtp.Packet) error {
	for _, pkt := range packets {
		raw, err := pkt.Marshal()
		if err != nil {
			return model.NewError(model.CatMalformedMedia, "", "rtp marshal: "+err.Error())
		}
		if len(raw) > 0xFFFF {
			return model.NewError(model.CatMalformedMedia, "", "rtp packet exceeds 64KiB")
		}
		var hdr [2]byte
		binary.BigEndian.PutUint16(hdr[:], uint16(len(raw)))
		if _, err := w.Write(hdr[:]); err != nil {
			return err
		}
		if _, err := w.Write(raw); err != nil {
			return err
		}
	}
	return nil
}

// ReadRTPStream parses a length-prefixed RTP file, preserving delivery order.
// Truncated framing is reported with the byte offset.
func ReadRTPStream(path string) (*RTPStream, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil, model.NewError(model.CatMissingSegment, path, err.Error())
	}
	stream := &RTPStream{Source: path}
	off := 0
	for off < len(raw) {
		if off+2 > len(raw) {
			return nil, model.NewError(model.CatTruncatedMedia, path,
				"truncated rtp length prefix").AtOffset(int64(off))
		}
		length := int(binary.BigEndian.Uint16(raw[off : off+2]))
		off += 2
		if off+length > len(raw) {
			return nil, model.NewError(model.CatTruncatedMedia, path,
				"truncated rtp packet payload").AtOffset(int64(off))
		}
		pkt := &rtp.Packet{}
		if err := pkt.Unmarshal(raw[off : off+length]); err != nil {
			return nil, model.NewError(model.CatMalformedMedia, path,
				"rtp unmarshal: "+err.Error()).AtOffset(int64(off))
		}
		stream.Packets = append(stream.Packets, pkt)
		off += length
	}
	return stream, nil
}
