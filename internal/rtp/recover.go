package rtp

import (
	"encoding/binary"
	"sort"

	"github.com/pion/rtp"

	"mediapipeline/internal/model"
)

// PayloadTypeRed marks redundancy packets in the fixture format.
const PayloadTypeRed uint8 = 99

// RedCopy is one primary packet carried inside a redundancy packet.
type RedCopy struct {
	Seq     uint16
	TS      uint32
	Payload []byte
}

// EncodeRed serializes redundant copies: count, then per copy
// seq(2) ts(4) len(2) payload.
func EncodeRed(copies []RedCopy) []byte {
	out := []byte{byte(len(copies))}
	for _, c := range copies {
		hdr := make([]byte, 8)
		binary.BigEndian.PutUint16(hdr[0:2], c.Seq)
		binary.BigEndian.PutUint32(hdr[2:6], c.TS)
		binary.BigEndian.PutUint16(hdr[6:8], uint16(len(c.Payload)))
		out = append(out, hdr...)
		out = append(out, c.Payload...)
	}
	return out
}

// DecodeRed parses the fixture redundancy payload, reporting truncation as a
// stable transport error at the given arrival position.
func DecodeRed(payload []byte, pos int) ([]RedCopy, *model.MediaError) {
	if len(payload) < 1 {
		return nil, model.NewError(model.CodeMP4BadBox, "", int64(pos), "empty redundancy payload")
	}
	out := make([]RedCopy, 0, payload[0])
	posb := 1
	for i := 0; i < int(payload[0]); i++ {
		if posb+8 > len(payload) {
			return nil, model.NewError(model.CodeRTPLossUnrecovered, "", int64(pos),
				"truncated redundancy header at copy %d", i)
		}
		c := RedCopy{
			Seq: binary.BigEndian.Uint16(payload[posb : posb+2]),
			TS:  binary.BigEndian.Uint32(payload[posb+2 : posb+6]),
		}
		n := int(binary.BigEndian.Uint16(payload[posb+6 : posb+8]))
		posb += 8
		if posb+n > len(payload) {
			return nil, model.NewError(model.CodeRTPLossUnrecovered, "", int64(pos),
				"truncated redundancy payload for seq %d", c.Seq)
		}
		c.Payload = append([]byte(nil), payload[posb:posb+n]...)
		posb += n
		out = append(out, c)
	}
	return out, nil
}

// RecoverResult describes one rendition's stream after redundancy fill.
type RecoverResult struct {
	Packets        []*rtp.Packet
	OriginalGaps   int
	Filled         int
	Missing        []uint16
	RecoveryRate   float64
	ConflictErrors []*model.MediaError
	Err            *model.MediaError
}

// Recover reorders the primary stream, computes its sequence gaps and fills
// them from redundancy packets. Gaps that no redundancy copy covers stay
// missing and fail with CodeRTPLossUnrecovered. A stream with no gaps has a
// 100% recovery rate.
func Recover(main, red []Arrival) *RecoverResult {
	ordered := Reorder(main)
	primaries := ordered.Packets
	res := &RecoverResult{ConflictErrors: ordered.ConflictErrors}
	if len(primaries) == 0 {
		res.Err = model.NewError(model.CodeRTPLossUnrecovered, "", -1, "empty primary stream")
		return res
	}

	have := map[uint16]bool{}
	for _, p := range primaries {
		have[p.SequenceNumber] = true
	}
	min, max := primaries[0].SequenceNumber, primaries[len(primaries)-1].SequenceNumber
	// Ring distance handles a sequence window crossing the 16-bit edge.
	count := int(int16(max-min)) + 1
	var gaps []uint16
	for i := 0; i < count; i++ {
		seq := min + uint16(i)
		if !have[seq] {
			gaps = append(gaps, seq)
		}
	}
	res.OriginalGaps = len(gaps)

	// Index redundant copies; the first copy for a sequence wins.
	copies := map[uint16]RedCopy{}
	for _, a := range red {
		dec, err := DecodeRed(a.Pkt.Payload, a.Pos)
		if err != nil {
			res.Err = err
			return res
		}
		for _, c := range dec {
			if _, ok := copies[c.Seq]; !ok {
				copies[c.Seq] = c
			}
		}
	}

	synth := map[uint16]*rtp.Packet{}
	for _, seq := range gaps {
		c, ok := copies[seq]
		if !ok {
			res.Missing = append(res.Missing, seq)
			continue
		}
		res.Filled++
		synth[seq] = BuildPacket(primaries[0].SSRC, seq, c.TS,
			primaries[0].PayloadType, c.Payload)
	}

	all := append([]*rtp.Packet(nil), primaries...)
	for _, p := range synth {
		all = append(all, p)
	}
	base := min
	sort.SliceStable(all, func(i, j int) bool {
		return int16(all[i].SequenceNumber-base) < int16(all[j].SequenceNumber-base)
	})
	res.Packets = all

	switch {
	case res.OriginalGaps == 0:
		res.RecoveryRate = 1
	case len(res.Missing) == 0:
		res.RecoveryRate = 1
	default:
		res.RecoveryRate = float64(res.Filled) / float64(res.OriginalGaps)
		res.Err = model.NewError(model.CodeRTPLossUnrecovered, "", int64(res.Missing[0]),
			"%d of %d gaps unrecovered, first missing seq=%d",
			len(res.Missing), res.OriginalGaps, res.Missing[0])
	}
	return res
}
