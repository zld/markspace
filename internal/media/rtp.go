package media

import (
	"encoding/binary"
	"fmt"
	"os"

	"github.com/pion/rtp"

	"mediad/internal/errorsx"
)

// rtpMagic prefixes every local RTP capture file: "RTP1".
var rtpMagic = [4]byte{'R', 'T', 'P', '1'}

// RTPReport summarizes a validated RTP capture.
type RTPReport struct {
	Path         string
	PacketCount  int
	FirstSeq     uint16
	LastSeq      uint16
	ClockRate    uint32
	FirstTS      uint32
	LastTS       uint32
	PayloadBytes int64
}

// ReadRTPCapture parses a local capture file made of a 12-byte header
// (magic "RTP1", uint32 clock rate, uint32 packet count) followed by
// length-prefixed RTP packets (uint16 length, RFC 3550 packet bytes).
//
// Every packet is unmarshalled through pion/rtp and the stream is checked
// for strictly incrementing 16-bit sequence numbers and non-regressing
// RTP timestamps. Duplicate or backwards sequence numbers fail with
// CatRTPSequence positioned on the packet's owning segment index.
func ReadRTPCapture(path string, segmentIndex int, maxFileBytes int64) (*RTPReport, error) {
	info, err := os.Stat(path)
	if err != nil {
		return nil, errorsx.Wrap(errorsx.CatMissingSegment, path, segmentIndex, err)
	}
	if info.Size() > maxFileBytes {
		return nil, errorsx.New(errorsx.CatLimitExceeded, path, segmentIndex,
			fmt.Sprintf("RTP capture %d bytes exceeds limit %d", info.Size(), maxFileBytes))
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, errorsx.Wrap(errorsx.CatStorage, path, segmentIndex, err)
	}
	if len(data) < 12 {
		return nil, errorsx.New(errorsx.CatTruncatedBox, path, segmentIndex,
			"RTP capture shorter than 12-byte header")
	}
	var magic [4]byte
	copy(magic[:], data[:4])
	if magic != rtpMagic {
		return nil, errorsx.New(errorsx.CatMalformed, path, segmentIndex,
			"not an RTP1 capture file")
	}
	clockRate := binary.BigEndian.Uint32(data[4:8])
	declared := binary.BigEndian.Uint32(data[8:12])
	if clockRate == 0 {
		return nil, errorsx.New(errorsx.CatMalformed, path, segmentIndex,
			"RTP capture declares zero clock rate")
	}
	rep := &RTPReport{Path: path, ClockRate: clockRate}

	pos := 12
	var havePrev bool
	var prevSeq uint16
	var prevTS uint32
	for packetNo := uint32(0); packetNo < declared; packetNo++ {
		if pos+2 > len(data) {
			return nil, errorsx.New(errorsx.CatTruncatedBox, path, segmentIndex,
				fmt.Sprintf("packet %d length prefix missing", packetNo))
		}
		pktLen := int(binary.BigEndian.Uint16(data[pos : pos+2]))
		pos += 2
		if pktLen == 0 || pos+pktLen > len(data) {
			return nil, errorsx.New(errorsx.CatTruncatedBox, path, segmentIndex,
				fmt.Sprintf("packet %d declares %d bytes but capture ends", packetNo, pktLen))
		}
		pkt := &rtp.Packet{}
		if err := pkt.Unmarshal(data[pos : pos+pktLen]); err != nil {
			return nil, errorsx.New(errorsx.CatMalformed, path, segmentIndex,
				"packet "+fmt.Sprint(packetNo)+": "+err.Error())
		}
		pos += pktLen

		if havePrev {
			want := prevSeq + 1
			if pkt.SequenceNumber != want {
				cat := errorsx.CatRTPSequence
				detail := fmt.Sprintf("packet %d: sequence %d, expected %d",
					packetNo, pkt.SequenceNumber, want)
				return nil, errorsx.New(cat, path, segmentIndex, detail)
			}
			// Timestamps must not regress (equal timestamps are legal for
			// packets belonging to the same media frame).
			if diff := int32(pkt.Timestamp - prevTS); diff < 0 {
				return nil, errorsx.New(errorsx.CatTimeRegress, path, segmentIndex,
					fmt.Sprintf("packet %d: RTP timestamp %d regresses from %d",
						packetNo, pkt.Timestamp, prevTS))
			}
		} else {
			rep.FirstSeq = pkt.SequenceNumber
			rep.FirstTS = pkt.Timestamp
		}
		rep.LastSeq = pkt.SequenceNumber
		rep.LastTS = pkt.Timestamp
		rep.PayloadBytes += int64(len(pkt.Payload))
		prevSeq, prevTS = pkt.SequenceNumber, pkt.Timestamp
		havePrev = true
	}
	if pos != len(data) {
		return nil, errorsx.New(errorsx.CatBoxBoundary, path, segmentIndex,
			fmt.Sprintf("%d trailing bytes after declared packets", len(data)-pos))
	}
	rep.PacketCount = int(declared)
	if rep.PacketCount == 0 {
		return nil, errorsx.New(errorsx.CatMalformed, path, segmentIndex, "capture has no packets")
	}
	return rep, nil
}

// WriteRTPCapture builds an RTP1 capture from raw packets for fixtures.
func WriteRTPCapture(clockRate uint32, packets []*rtp.Packet) ([]byte, error) {
	out := make([]byte, 0, 12)
	out = append(out, rtpMagic[:]...)
	var hdr [8]byte
	binary.BigEndian.PutUint32(hdr[:4], clockRate)
	binary.BigEndian.PutUint32(hdr[4:], uint32(len(packets)))
	out = append(out, hdr[:]...)
	for _, pkt := range packets {
		raw, err := pkt.Marshal()
		if err != nil {
			return nil, err
		}
		var lenHdr [2]byte
		binary.BigEndian.PutUint16(lenHdr[:], uint16(len(raw)))
		out = append(out, lenHdr[:]...)
		out = append(out, raw...)
	}
	return out, nil
}
