// Package rtptrace parses offline RTP packet traces and reassembles frames
// with dedup, in-window reordering and gap accounting per SSRC.
package rtptrace

import (
	"encoding/binary"
	"os"

	"github.com/pion/rtp"

	"rtpregress/internal/fault"
)

// StageReassemble is the pipeline stage that owns RTP reorder/reassembly.
const StageReassemble = "reassemble"

// Record is one parsed RTP packet and its raw offset in the trace file.
type Record struct {
	Offset int64 // byte offset of this record's length prefix
	Packet *rtp.Packet
}

// ReadTrace parses a trace of [uint16 BE length][RTP packet] records.
func ReadTrace(path string) ([]Record, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, fault.New(fault.CodeInternal, StageReassemble, path, -1, "read trace: %v", err)
	}
	var recs []Record
	off := int64(0)
	for off < int64(len(data)) {
		if int64(len(data))-off < 2 {
			return nil, fault.New(fault.CodeRTP, StageReassemble, path, off,
				"truncated record length at trace end")
		}
		n := int64(binary.BigEndian.Uint16(data[off:]))
		if n == 0 || off+2+n > int64(len(data)) {
			return nil, fault.New(fault.CodeRTP, StageReassemble, path, off,
				"record length %d overruns trace (%d bytes left)", n, int64(len(data))-off-2)
		}
		pkt := &rtp.Packet{}
		if err := pkt.Unmarshal(data[off+2 : off+2+n]); err != nil {
			return nil, fault.New(fault.CodeRTP, StageReassemble, path, off+2,
				"rtp unmarshal: %v", err)
		}
		recs = append(recs, Record{Offset: off, Packet: pkt})
		off += 2 + n
	}
	return recs, nil
}

// PayloadHeader prefixes every RTP payload: which frame and which fragment
// of it this packet carries.
type PayloadHeader struct {
	FrameIndex uint32
	FragIndex  uint16
	FragCount  uint16
}

// PayloadHeaderLen is the wire size of PayloadHeader.
const PayloadHeaderLen = 8

// EncodePayload builds an RTP payload for one fragment.
func EncodePayload(h PayloadHeader, frag []byte) []byte {
	out := make([]byte, PayloadHeaderLen+len(frag))
	binary.BigEndian.PutUint32(out[0:], h.FrameIndex)
	binary.BigEndian.PutUint16(out[4:], h.FragIndex)
	binary.BigEndian.PutUint16(out[6:], h.FragCount)
	copy(out[PayloadHeaderLen:], frag)
	return out
}

// DecodePayload splits an RTP payload into its header and fragment bytes.
func DecodePayload(path string, off int64, payload []byte) (PayloadHeader, []byte, error) {
	if len(payload) < PayloadHeaderLen {
		return PayloadHeader{}, nil, fault.New(fault.CodeFragment, StageReassemble, path, off,
			"payload of %d bytes smaller than header %d", len(payload), PayloadHeaderLen)
	}
	h := PayloadHeader{
		FrameIndex: binary.BigEndian.Uint32(payload[0:]),
		FragIndex:  binary.BigEndian.Uint16(payload[4:]),
		FragCount:  binary.BigEndian.Uint16(payload[6:]),
	}
	if h.FragCount == 0 || h.FragIndex >= h.FragCount {
		return PayloadHeader{}, nil, fault.New(fault.CodeFragment, StageReassemble, path, off,
			"invalid fragment index %d of %d", h.FragIndex, h.FragCount)
	}
	return h, payload[PayloadHeaderLen:], nil
}
