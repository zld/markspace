package fixture

import (
	"bytes"
	"encoding/binary"

	"github.com/pion/rtp"

	mediartp "mediarc/internal/rtp"
)

// RTPSpec configures a synthetic RTP capture.
type RTPSpec struct {
	SSRC        uint32
	PayloadType uint8
	ClockRate   uint32
	PacketCount int
	TStep       uint32 // constant timestamp increment per packet
	PayloadLen  int
	// Disorder swaps nearby packets after generation.
	Disorder int
	// Duplicates repeats this many existing packets (same seq/ts).
	Duplicates int
	// BurstLoss removes this many consecutive packets from the stream.
	BurstLoss int
	// BurstAt is the sequence index where the burst hole starts.
	BurstAt int
}

// RTPResult holds the capture bytes and ground-truth counts.
type RTPResult struct {
	Data            []byte
	SentSequences   []uint16 // sequence numbers actually written (post-loss)
	LogicalCount    int      // packets before loss/duplication
	RemovedSeqs     []uint16 // burst-loss sequence numbers
	DuplicateSeqs   []uint16
}

// BuildRTPCapture deterministically builds a length-prefixed RTP capture with
// the requested disorders, duplicates and a single burst-loss hole.
func BuildRTPCapture(spec RTPSpec, seed uint64) (*RTPResult, error) {
	r := newRNG(seed)
	logical := make([]*rtp.Packet, spec.PacketCount)
	for i := 0; i < spec.PacketCount; i++ {
		logical[i] = &rtp.Packet{
			Header: rtp.Header{
				Version:        2,
				PayloadType:    spec.PayloadType,
				SequenceNumber: uint16(i),
				Timestamp:      uint32(i) * spec.TStep,
				SSRC:           spec.SSRC,
				Marker:         i == spec.PacketCount-1,
			},
			Payload: r.bytes(spec.PayloadLen),
		}
	}

	// Record and remove the burst-loss window (half-open).
	var removed []uint16
	stream := logical
	if spec.BurstLoss > 0 {
		start := spec.BurstAt
		if start < 0 {
			start = 0
		}
		if start+spec.BurstLoss > spec.PacketCount {
			start = spec.PacketCount - spec.BurstLoss
		}
		kept := make([]*rtp.Packet, 0, spec.PacketCount-spec.BurstLoss)
		for i, p := range logical {
			if i >= start && i < start+spec.BurstLoss {
				removed = append(removed, p.SequenceNumber)
				continue
			}
			kept = append(kept, p)
		}
		stream = kept
	}

	// Deterministic local swaps to create reordering without touching the hole.
	for d := 0; d < spec.Disorder; d++ {
		if len(stream) < 3 {
			break
		}
		i := int(r.n(uint64(len(stream) - 2)))
		stream[i], stream[i+1] = stream[i+1], stream[i]
	}

	// Duplicate existing packets by inserting a copy immediately after the
	// original in arrival order, so the duplicate still falls inside the live
	// reorder window and is classified as a duplicate rather than as late.
	var dupSeqs []uint16
	if spec.Duplicates > 0 && len(stream) > 0 {
		// Choose distinct target indices deterministically.
		targets := make(map[int]bool)
		for len(targets) < spec.Duplicates && len(targets) < len(stream) {
			targets[int(r.n(uint64(len(stream))))] = true
		}
		withDups := make([]*rtp.Packet, 0, len(stream)+len(targets))
		for idx, p := range stream {
			withDups = append(withDups, p)
			if targets[idx] {
				cp := *p
				cp.Payload = append([]byte(nil), p.Payload...)
				withDups = append(withDups, &cp)
				dupSeqs = append(dupSeqs, p.SequenceNumber)
			}
		}
		stream = withDups
	}

	var out bytes.Buffer
	out.WriteString(mediartp.CaptureMagic)
	sent := make([]uint16, 0, len(stream))
	for _, p := range stream {
		raw, err := p.Marshal()
		if err != nil {
			return nil, err
		}
		var l [4]byte
		binary.BigEndian.PutUint32(l[:], uint32(len(raw)))
		out.Write(l[:])
		out.Write(raw)
		sent = append(sent, p.SequenceNumber)
	}
	return &RTPResult{
		Data:          out.Bytes(),
		SentSequences: sent,
		LogicalCount:  spec.PacketCount,
		RemovedSeqs:   removed,
		DuplicateSeqs: dupSeqs,
	}, nil
}
