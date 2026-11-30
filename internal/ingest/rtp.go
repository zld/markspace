package ingest

import (
	"encoding/binary"
	"fmt"

	"github.com/pion/rtp"
)

// RTPMagic prefixes the self-generated RTP capture stream.
var RTPMagic = [4]byte{'R', 'T', 'P', '1'}

// RTPResult is the recovered RTP capture plus damage records.
type RTPResult struct {
	Records []RTPRecord
	Damage  []Damage
}

// ParseRTP reads an RTP1 stream consisting of [u32 length][RTP packet] frames.
// A bad length or undecodable packet is recorded with its byte offset and the
// scan resumes at the next length prefix.
func ParseRTP(data []byte) (*RTPResult, error) {
	if len(data) > MaxFileSize {
		return nil, NewError(CodeLengthOutOfRange, 0, "rtp file %d exceeds %d", len(data), MaxFileSize)
	}
	res := &RTPResult{}
	if len(data) < 4 {
		res.Damage = append(res.Damage, Damage{CodeTruncated, 0, "stream shorter than magic"})
		return res, nil
	}
	var magic [4]byte
	copy(magic[:], data[:4])
	if magic != RTPMagic {
		return nil, NewError(CodeBadRTP, 0, "bad magic %q", magic)
	}
	pos := 4
	idx := 0
	for pos < len(data) {
		if len(data)-pos < 4 {
			res.Damage = append(res.Damage, Damage{CodeTruncated, int64(pos), "dangling length prefix"})
			break
		}
		frameLen := int(binary.BigEndian.Uint32(data[pos : pos+4]))
		if frameLen <= 0 || frameLen > MaxFileSize {
			res.Damage = append(res.Damage, Damage{CodeLengthOutOfRange, int64(pos),
				fmt.Sprintf("frame length %d", frameLen)})
			next := rtpResync(data, pos+4)
			if next <= pos {
				break
			}
			pos = next
			continue
		}
		frameOff := pos + 4
		if len(data)-frameOff < frameLen {
			res.Damage = append(res.Damage, Damage{CodeTruncated, int64(pos),
				fmt.Sprintf("frame wants %d bytes, have %d", frameLen, len(data)-frameOff)})
			break
		}
		pkt := &rtp.Packet{}
		if err := pkt.Unmarshal(data[frameOff : frameOff+frameLen]); err != nil {
			res.Damage = append(res.Damage, Damage{CodeBadRTP, int64(pos), err.Error()})
			pos = frameOff + frameLen // framing is length-delimited, skip just this frame
			continue
		}
		res.Records = append(res.Records, RTPRecord{
			Offset: int64(pos),
			Index:  idx,
			Seq:    pkt.SequenceNumber,
			TS:     pkt.Timestamp,
			SSRC:   pkt.SSRC,
			Bytes:  frameLen,
		})
		idx++
		pos = frameOff + frameLen
		if len(res.Records) > MaxRTPRecords {
			return nil, NewError(CodeLengthOutOfRange, int64(pos), "more than %d rtp records", MaxRTPRecords)
		}
	}
	return res, nil
}

// rtpResync cannot know where a damaged frame ends, so it scans for the next
// position where a u32 length is followed by a byte that looks like an RTP
// version-2 header (top two bits set). Returns len(data) when nothing matches.
func rtpResync(data []byte, pos int) int {
	for i := pos; i+5 <= len(data); i++ {
		n := int(binary.BigEndian.Uint32(data[i : i+4]))
		if n < 12 || n > 1400 || i+4+n > len(data) {
			continue
		}
		if data[i+4]&0xc0 == 0x80 { // RTP version 2
			return i
		}
	}
	return len(data)
}

// WriteRTPFrame wraps an RTP packet in the length-prefixed capture framing.
func WriteRTPFrame(packet []byte) []byte {
	out := make([]byte, 4+len(packet))
	binary.BigEndian.PutUint32(out, uint32(len(packet)))
	copy(out[4:], packet)
	return out
}

// WriteRTPStream prefixes frames with the RTP1 magic.
func WriteRTPStream(frames ...[]byte) []byte {
	out := append([]byte{}, RTPMagic[:]...)
	for _, f := range frames {
		out = append(out, f...)
	}
	return out
}

// MarshalRTP builds an RTP packet for a fixture.
func MarshalRTP(seq uint16, ts uint32, ssrc uint32, payload []byte) ([]byte, error) {
	pkt := &rtp.Packet{
		Header: rtp.Header{
			Version:        2,
			PayloadType:    96,
			SequenceNumber: seq,
			Timestamp:      ts,
			SSRC:           ssrc,
		},
		Payload: payload,
	}
	return pkt.Marshal()
}
