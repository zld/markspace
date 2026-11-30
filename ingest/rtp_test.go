package ingest

import (
	"encoding/binary"
	"testing"

	"github.com/pion/rtp"

	"streamcheck/timeline"
)

// buildRTPBits serializes packets in the length-prefixed on-disk form.
func buildRTPBits(t *testing.T, pkts []*rtp.Packet) []byte {
	t.Helper()
	var out []byte
	for _, p := range pkts {
		raw, err := p.Marshal()
		if err != nil {
			t.Fatal(err)
		}
		var l [4]byte
		binary.BigEndian.PutUint32(l[:], uint32(len(raw)))
		out = append(out, l[:]...)
		out = append(out, raw...)
	}
	return out
}

func mkPkt(seq uint16, ts uint32) *rtp.Packet {
	return &rtp.Packet{
		Header: rtp.Header{
			Version: 2, PayloadType: 96, SequenceNumber: seq,
			Timestamp: ts, SSRC: 42, Marker: true,
		},
		Payload: []byte{byte(seq >> 8), byte(seq)},
	}
}

func TestParseRTPInOrder(t *testing.T) {
	var pkts []*rtp.Packet
	for s := uint16(100); s < 110; s++ {
		pkts = append(pkts, mkPkt(s, uint32(s)*3000))
	}
	bag := &timeline.ErrorBag{}
	res := ParseRTP(RTPSource{
		Track: "t", TimeBase: timeline.Rate{Num: 90000, Den: 1},
		Data: buildRTPBits(t, pkts), Window: 8,
	}, bag)
	if bag.Count() != 0 {
		t.Fatalf("clean stream produced errors: %d", bag.Count())
	}
	if len(res.Packets) != 10 {
		t.Fatalf("packets=%d, want 10", len(res.Packets))
	}
	for i, p := range res.Packets {
		if p.Sequence != uint16(100+i) {
			t.Fatalf("packet %d sequence=%d, want %d", i, p.Sequence, 100+i)
		}
	}
	if len(res.Gaps) != 0 || res.Dupes != 0 {
		t.Fatal("clean stream reported gaps or dupes")
	}
}

func TestParseRTPDedupAndReorder(t *testing.T) {
	// 0..9 with a duplicate and an in-window swap.
	order := []uint16{0, 1, 2, 3, 4, 6, 5, 7, 8, 9, 5}
	var pkts []*rtp.Packet
	for _, s := range order {
		pkts = append(pkts, mkPkt(s, uint32(s)*3000))
	}
	bag := &timeline.ErrorBag{}
	res := ParseRTP(RTPSource{
		Track: "t", TimeBase: timeline.Rate{Num: 90000, Den: 1},
		Data: buildRTPBits(t, pkts), Window: 8,
	}, bag)
	if res.Dupes != 1 {
		t.Fatalf("dupes=%d, want 1", res.Dupes)
	}
	// Output must be monotonic despite the swapped 5/6 arrival.
	for i := 1; i < len(res.Packets); i++ {
		if res.Packets[i].UnwrappedSeq <= res.Packets[i-1].UnwrappedSeq {
			t.Fatalf("packets not reordered monotonically at %d", i)
		}
	}
}

func TestParseRTPOutOfWindowGap(t *testing.T) {
	// Drop sequences 20,21,22 by emitting 0..19 then 23..30.
	var pkts []*rtp.Packet
	for s := uint16(0); s < 20; s++ {
		pkts = append(pkts, mkPkt(s, uint32(s)*3000))
	}
	for s := uint16(23); s < 31; s++ {
		pkts = append(pkts, mkPkt(s, uint32(s)*3000))
	}
	bag := &timeline.ErrorBag{}
	res := ParseRTP(RTPSource{
		Track: "t", TimeBase: timeline.Rate{Num: 90000, Den: 1},
		Data: buildRTPBits(t, pkts), Window: 2,
	}, bag)
	if len(res.Gaps) == 0 {
		t.Fatal("expected at least one gap record")
	}
	totalMissing := 0
	for _, g := range res.Gaps {
		totalMissing += g.Count
		if g.ByteOffset < 0 {
			t.Fatal("gap missing source offset")
		}
	}
	if totalMissing < 3 {
		t.Fatalf("missing=%d, want >= 3", totalMissing)
	}
	// No media invented: emitted packet count equals input minus nothing extra.
	if len(res.Packets) > 28 {
		t.Fatalf("recovered packets %d exceed real packets 28", len(res.Packets))
	}
}
