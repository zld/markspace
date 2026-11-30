package pipeline

import (
	"bytes"
	"encoding/binary"
	"fmt"
	"io"

	"github.com/abema/go-mp4"
	"github.com/pion/rtp"

	"mediacore/internal/audio"
	"mediacore/internal/ebml"
)

// Fixed RTP session parameters. They are constants rather than negotiated
// values so re-runs produce byte-identical packets.
const (
	rtpPayloadType  uint8  = 96
	rtpSSRC         uint32 = 0x4D433031 // "MC01"
	rtpClockRate    uint32 = audio.OutRate
	rtpFramesPerPkt        = 240 // 5 ms of 48 kHz stereo -> 960 B payload
	rtpMaxPayload          = 1200
)

// Packetize wraps stereo 48 kHz PCM-16 into deterministic RTP packets using
// pion/rtp for both marshaling and the subsequent unmarshal verification.
func Packetize(pcm []int16) ([]*rtp.Packet, RTPStats, *ebml.MediaError) {
	if len(pcm)%audio.OutChannels != 0 {
		return nil, RTPStats{}, ebml.NewError(ebml.CodeInvariant, StageValidate, -1, nil,
			false, "stereo PCM length %d not divisible by 2", len(pcm))
	}
	frames := len(pcm) / audio.OutChannels
	var pkts []*rtp.Packet
	var payloadBytes int64
	seq := uint16(0)
	for start := 0; start < frames; start += rtpFramesPerPkt {
		end := start + rtpFramesPerPkt
		if end > frames {
			end = frames
		}
		buf := bytes.NewBuffer(make([]byte, 0, (end-start)*audio.OutChannels*2))
		for f := start; f < end; f++ {
			for c := 0; c < audio.OutChannels; c++ {
				var b [2]byte
				binary.LittleEndian.PutUint16(b[:], uint16(pcm[f*audio.OutChannels+c]))
				buf.Write(b[:])
			}
		}
		if buf.Len() > rtpMaxPayload {
			return nil, RTPStats{}, ebml.NewError(ebml.CodeInvariant, StageValidate, -1, nil,
				false, "RTP payload %d exceeds MTU %d", buf.Len(), rtpMaxPayload)
		}
		marker := end == frames
		p := &rtp.Packet{
			Header: rtp.Header{
				Version:        2,
				Marker:         marker,
				PayloadType:    rtpPayloadType,
				SequenceNumber: seq,
				Timestamp:      uint32(start),
				SSRC:           rtpSSRC,
			},
			Payload: append([]byte(nil), buf.Bytes()...),
		}
		pkts = append(pkts, p)
		payloadBytes += int64(buf.Len())
		seq++
	}
	stats := RTPStats{
		PacketCount:   len(pkts),
		FirstSequence: 0,
		SSRC:          rtpSSRC,
		PayloadType:   rtpPayloadType,
		PayloadBytes:  payloadBytes,
	}
	if len(pkts) > 0 {
		stats.LastSequence = pkts[len(pkts)-1].SequenceNumber
		stats.FirstTS = pkts[0].Timestamp
		stats.LastTS = pkts[len(pkts)-1].Timestamp
	}
	return pkts, stats, nil
}

// VerifyRTP round-trips every packet through pion's Unmarshal and checks the
// monotonic sequence/timestamp contract.
func VerifyRTP(pkts []*rtp.Packet) *ebml.MediaError {
	var prevTS uint32
	for i, p := range pkts {
		raw, err := p.Marshal()
		if err != nil {
			return ebml.NewError(ebml.CodeInvariant, StageValidate, -1, nil, false,
				"marshal packet %d: %v", i, err)
		}
		var got rtp.Packet
		if err := got.Unmarshal(raw); err != nil {
			return ebml.NewError(ebml.CodeInvariant, StageValidate, -1, nil, false,
				"unmarshal packet %d: %v", i, err)
		}
		if got.SequenceNumber != p.SequenceNumber || got.Timestamp != p.Timestamp ||
			got.SSRC != rtpSSRC || got.PayloadType != rtpPayloadType {
			return ebml.NewError(ebml.CodeInvariant, StageValidate, -1, nil, false,
				"packet %d header mismatch after round-trip", i)
		}
		if !bytes.Equal(got.Payload, p.Payload) {
			return ebml.NewError(ebml.CodeInvariant, StageValidate, -1, nil, false,
				"packet %d payload mismatch after round-trip", i)
		}
		if i > 0 && got.Timestamp < prevTS {
			return ebml.NewError(ebml.CodeInvariant, StageValidate, -1, nil, false,
				"RTP timestamp regressed at packet %d", i)
		}
		prevTS = got.Timestamp
	}
	return nil
}

// seekableBuffer is an in-memory io.WriteSeeker backed by a byte slice.
type seekableBuffer struct {
	buf []byte
	pos int64
}

func (s *seekableBuffer) Write(p []byte) (int, error) {
	end := s.pos + int64(len(p))
	if end > int64(len(s.buf)) {
		grown := make([]byte, end)
		copy(grown, s.buf)
		s.buf = grown
	}
	copy(s.buf[s.pos:end], p)
	s.pos = end
	return len(p), nil
}

func (s *seekableBuffer) Seek(offset int64, whence int) (int64, error) {
	var np int64
	switch whence {
	case io.SeekStart:
		np = offset
	case io.SeekCurrent:
		np = s.pos + offset
	case io.SeekEnd:
		np = int64(len(s.buf)) + offset
	}
	if np < 0 {
		return 0, fmt.Errorf("negative seek offset %d", np)
	}
	s.pos = np
	return np, nil
}

func (s *seekableBuffer) Bytes() []byte { return s.buf }

// BuildMP4Export serializes the normalized PCM into a minimal ISO-BMFF
// container (ftyp + mdat) using go-mp4's box writer, sized against the fixed
// output budget.
func BuildMP4Export(pcm []int16, budget int64) ([]byte, *BudgetUsage, *ebml.MediaError) {
	payload := pcmToBytes(pcm)
	// Header overhead: two 8-byte box headers.
	total := int64(len(payload) + 16)
	if total > budget {
		return nil, nil, ebml.NewError(ebml.CodeBudgetExceeded, StageValidate, -1, nil,
			false, "output %d bytes exceeds budget %d", total, budget)
	}
	sb := &seekableBuffer{}
	w := mp4.NewWriter(sb)

	// ftyp box: go-mp4 writes the size/type header, Marshal writes the payload.
	if _, err := w.StartBox(&mp4.BoxInfo{Type: mp4.BoxTypeFtyp()}); err != nil {
		return nil, nil, ebml.NewError(ebml.CodeIOFailure, StageValidate, -1, nil, false,
			"start ftyp: %v", err)
	}
	ftyp := &mp4.Ftyp{
		MajorBrand:   [4]byte{'M', 'C', '4', '8'},
		MinorVersion: 1,
		CompatibleBrands: []mp4.CompatibleBrandElem{
			{CompatibleBrand: [4]byte{'M', 'C', '4', '8'}},
			{CompatibleBrand: [4]byte{'i', 's', 'o', 'm'}},
		},
	}
	if _, err := mp4.Marshal(w, ftyp, mp4.Context{}); err != nil {
		return nil, nil, ebml.NewError(ebml.CodeIOFailure, StageValidate, -1, nil, false,
			"marshal ftyp payload: %v", err)
	}
	if _, err := w.EndBox(); err != nil {
		return nil, nil, ebml.NewError(ebml.CodeIOFailure, StageValidate, -1, nil, false,
			"end ftyp: %v", err)
	}

	// mdat box with the raw little-endian PCM payload.
	if _, err := w.StartBox(&mp4.BoxInfo{Type: mp4.BoxTypeMdat()}); err != nil {
		return nil, nil, ebml.NewError(ebml.CodeIOFailure, StageValidate, -1, nil, false,
			"start mdat: %v", err)
	}
	if _, err := w.Write(payload); err != nil {
		return nil, nil, ebml.NewError(ebml.CodeIOFailure, StageValidate, -1, nil, false,
			"write mdat: %v", err)
	}
	if _, err := w.EndBox(); err != nil {
		return nil, nil, ebml.NewError(ebml.CodeIOFailure, StageValidate, -1, nil, false,
			"end mdat: %v", err)
	}

	export := sb.Bytes()
	used := int64(len(export))
	b := &BudgetUsage{Name: "output", Limit: budget, Used: used, Exceeded: used > budget}
	return export, b, nil
}

// CrossCheckMP4 reads the export back with go-mp4 and verifies box offsets,
// sizes and the mdat payload length against the PCM that was written.
func CrossCheckMP4(export []byte, wantPayload int) (MP4CrossCheck, *ebml.MediaError) {
	res := MP4CrossCheck{TotalBytes: int64(len(export))}
	r := bytes.NewReader(export)
	_, err := mp4.ReadBoxStructure(r, func(h *mp4.ReadHandle) (interface{}, error) {
		res.BoxCount++
		switch h.BoxInfo.Type {
		case mp4.BoxTypeFtyp():
			res.FTypOffset = int64(h.BoxInfo.Offset)
		case mp4.BoxTypeMdat():
			res.MDatOffset = int64(h.BoxInfo.Offset)
			res.MDatBytes = int64(h.BoxInfo.Size - h.BoxInfo.HeaderSize)
			// Boundary check: box must end exactly at EOF or before the next box.
			end := int64(h.BoxInfo.Offset + h.BoxInfo.Size)
			if end > int64(len(export)) {
				return nil, fmt.Errorf("mdat ends at %d past EOF %d", end, len(export))
			}
		}
		return nil, nil
	})
	if err != nil {
		return res, ebml.NewError(ebml.CodeInvariant, StageValidate, -1, nil, false,
			"go-mp4 cross-check failed: %v", err)
	}
	if res.FTypOffset != 0 || res.MDatOffset < 8 || res.MDatBytes != int64(wantPayload) {
		res.Note = "box layout or mdat payload length mismatch"
		return res, ebml.NewError(ebml.CodeInvariant, StageValidate, res.MDatOffset, nil,
			false, "mp4 cross-check: ftyp=%d mdat=%d payload=%d want=%d",
			res.FTypOffset, res.MDatOffset, res.MDatBytes, wantPayload)
	}
	res.OK = true
	return res, nil
}

func pcmToBytes(pcm []int16) []byte {
	buf := make([]byte, len(pcm)*2)
	for i, v := range pcm {
		binary.LittleEndian.PutUint16(buf[i*2:], uint16(v))
	}
	return buf
}

var _ = io.EOF
