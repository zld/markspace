// Package rtp handles transport-plane recovery: jitter reordering, duplicate
// suppression, conflicting-duplicate isolation and redundancy-based loss
// recovery. Parsing uses github.com/pion/rtp; all ordering follows the 16-bit
// RTP sequence number ring.
package rtp

import (
	"sort"

	"github.com/pion/rtp"

	"mediapipeline/internal/model"
)

// Arrival is one packet together with its 0-based position in the arrival
// stream. Positions are retained so errors can point at the exact input slot.
type Arrival struct {
	Pos int
	Pkt *rtp.Packet
}

// ReorderResult is the de-jittered view of one arrival stream.
type ReorderResult struct {
	// Packets holds accepted packets in per-SSRC sequence order, with
	// duplicates removed so repeats never advance the timeline.
	Packets        []*rtp.Packet
	Duplicates     int
	ConflictErrors []*model.MediaError
}

// Reorder groups arrivals by SSRC, sorts each group on the sequence ring and
// suppresses duplicates. A repeated sequence number with a different payload
// or timestamp is a conflicting duplicate: it is isolated (never emitted) and
// reported with its arrival position.
func Reorder(in []Arrival) *ReorderResult {
	res := &ReorderResult{}
	groups := map[uint32][]*rtp.Packet{}
	seen := map[uint32]map[uint16]*rtp.Packet{}
	var ssrcOrder []uint32

	for _, a := range in {
		p := a.Pkt
		if _, ok := groups[p.SSRC]; !ok {
			groups[p.SSRC] = nil
			seen[p.SSRC] = map[uint16]*rtp.Packet{}
			ssrcOrder = append(ssrcOrder, p.SSRC)
		}
		if prev, ok := seen[p.SSRC][p.SequenceNumber]; ok {
			if samePacket(prev, p) {
				res.Duplicates++
				continue
			}
			res.ConflictErrors = append(res.ConflictErrors, model.NewError(
				model.CodeRTPConflictDup, "", int64(a.Pos),
				"ssrc=%d seq=%d conflicts with earlier packet (ts=%d vs %d)",
				p.SSRC, p.SequenceNumber, prev.Timestamp, p.Timestamp))
			continue
		}
		seen[p.SSRC][p.SequenceNumber] = p
		groups[p.SSRC] = append(groups[p.SSRC], p)
	}

	for _, ssrc := range ssrcOrder {
		ps := groups[ssrc]
		base := ps[0].SequenceNumber
		sort.SliceStable(ps, func(i, j int) bool {
			return int16(ps[i].SequenceNumber-base) < int16(ps[j].SequenceNumber-base)
		})
		res.Packets = append(res.Packets, ps...)
	}
	return res
}

func samePacket(a, b *rtp.Packet) bool {
	return a.Timestamp == b.Timestamp &&
		a.PayloadType == b.PayloadType &&
		string(a.Payload) == string(b.Payload)
}

// BuildPacket is a fixture helper for a minimal RTP packet.
func BuildPacket(ssrc uint32, seq uint16, ts uint32, payloadType uint8, payload []byte) *rtp.Packet {
	return &rtp.Packet{
		Header: rtp.Header{
			Version:        2,
			PayloadType:    payloadType,
			SequenceNumber: seq,
			Timestamp:      ts,
			SSRC:           ssrc,
			Marker:         true,
		},
		Payload: append([]byte(nil), payload...),
	}
}

// MarshalAll serializes packets for tests that want wire bytes.
func MarshalAll(ps []*rtp.Packet) ([][]byte, error) {
	out := make([][]byte, 0, len(ps))
	for _, p := range ps {
		b, err := p.Marshal()
		if err != nil {
			return nil, err
		}
		out = append(out, b)
	}
	return out, nil
}
