// Package fanout splits composed frames into bitrate representation
// layers. Segments travel as RTP packets over a simulated link that
// duplicates, reorders and drops packets; the receiver deduplicates,
// reorders and records missing ranges as gaps without fabricating media.
package fanout

import (
	"fmt"
	"math/rand"
	"regexp"
	"sort"

	"github.com/pion/rtp"

	"mediapack/internal/model"
)

// MaxPayload is the RTP payload chunk size in bytes.
const MaxPayload = 96

// Layer is one bitrate representation.
type Layer struct {
	Name    string `json:"name"`
	Bitrate uint32 `json:"bitrate"`
}

var layerName = regexp.MustCompile(`^[a-z0-9-]+$`)

// Valid rejects layer names that are unsafe in file paths.
func (l Layer) Valid() error {
	if !layerName.MatchString(l.Name) {
		return model.New(model.CodeUnsupported, "fanout:layer", -1,
			"unsafe layer name %q", l.Name)
	}
	return nil
}

// Gap is a missing RTP sequence range inside a segment.
type Gap struct {
	From uint16 `json:"from"`
	To   uint16 `json:"to"`
}

// SegmentMeta records one reassembled segment.
type SegmentMeta struct {
	Layer      string `json:"layer"`
	Index      uint32 `json:"index"`
	FirstFrame uint32 `json:"firstFrame"`
	LastFrame  uint32 `json:"lastFrame"`
	StartTick  uint64 `json:"startTick"`
	EndTick    uint64 `json:"endTick"`
	Packets    int    `json:"packets"`
	Duplicates int    `json:"duplicates"`
	Gaps       []Gap  `json:"gaps,omitempty"`
	SHA256     string `json:"sha256"`
}

// Transfer packetizes payload into RTP packets stamped with the shared
// tick clock, simulates link loss/duplication/reordering with the given
// deterministic rng, and reassembles the payload. Missing packets are
// reported as gaps; their bytes are never invented.
func Transfer(layer Layer, segIndex uint32, clock uint64, payload []byte, rng *rand.Rand, lossRate float64) (reassembled []byte, dups int, gaps []Gap, packets int, err error) {
	if err := layer.Valid(); err != nil {
		return nil, 0, nil, 0, err
	}
	ssrc := uint32(0x4D5000) + uint32(len(layer.Name))
	baseSeq := uint16(rng.Intn(4096)) // low base: no wraparound for segment sizes
	var wire [][]byte
	for off := 0; off < len(payload); off += MaxPayload {
		end := off + MaxPayload
		if end > len(payload) {
			end = len(payload)
		}
		pkt := rtp.Packet{
			Header: rtp.Header{
				Version:        2,
				PayloadType:    96,
				SequenceNumber: baseSeq + uint16(off/MaxPayload),
				Timestamp:      uint32(clock),
				SSRC:           ssrc,
			},
			Payload: payload[off:end],
		}
		raw, err := pkt.Marshal()
		if err != nil {
			return nil, 0, nil, 0, model.New(model.CodeIO, "fanout:rtp", -1, "marshal: %v", err)
		}
		if rng.Float64() < lossRate {
			continue // lost on the link
		}
		wire = append(wire, raw)
		if rng.Float64() < 0.2 {
			wire = append(wire, raw) // duplicated on the link
		}
	}
	// Reorder within small windows.
	for i := 0; i+1 < len(wire); i += 3 {
		j := i + rng.Intn(min(3, len(wire)-i))
		wire[i], wire[j] = wire[j], wire[i]
	}
	// Receive: deduplicate by sequence number.
	bySeq := map[uint16][]byte{}
	for _, raw := range wire {
		var pkt rtp.Packet
		if err := pkt.Unmarshal(raw); err != nil {
			return nil, 0, nil, 0, model.New(model.CodeCorrupt, "fanout:rtp", -1, "unmarshal: %v", err)
		}
		if _, seen := bySeq[pkt.SequenceNumber]; seen {
			dups++
			continue
		}
		bySeq[pkt.SequenceNumber] = pkt.Payload
	}
	seqs := make([]int, 0, len(bySeq))
	for s := range bySeq {
		seqs = append(seqs, int(s))
	}
	sort.Ints(seqs)
	packets = len(seqs)
	for i, s := range seqs {
		if i > 0 && s > seqs[i-1]+1 {
			gaps = append(gaps, Gap{From: uint16(seqs[i-1] + 1), To: uint16(s - 1)})
		}
		reassembled = append(reassembled, bySeq[uint16(s)]...)
	}
	return reassembled, dups, gaps, packets, nil
}

func min(a, b int) int {
	if a < b {
		return a
	}
	return b
}

// SegmentName returns the file name of a segment.
func SegmentName(index uint32) string {
	return fmt.Sprintf("seg-%06d.bin", index)
}
