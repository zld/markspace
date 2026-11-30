package rtp

import (
	"testing"

	"github.com/pion/rtp"

	"mediapipeline/internal/model"
)

func arrivals(ps ...*rtp.Packet) []Arrival {
	out := make([]Arrival, len(ps))
	for i, p := range ps {
		out[i] = Arrival{Pos: i, Pkt: p}
	}
	return out
}

func TestReorderSortsAndDedups(t *testing.T) {
	p1 := BuildPacket(1, 10, 1000, 96, []byte("a"))
	p2 := BuildPacket(1, 11, 2000, 96, []byte("b"))
	p3 := BuildPacket(1, 12, 3000, 96, []byte("c"))
	// Arrival order 11, 10, 12 plus an exact duplicate of 11.
	res := Reorder(arrivals(p2, p1, p3, BuildPacket(1, 11, 2000, 96, []byte("b"))))
	if len(res.Packets) != 3 {
		t.Fatalf("want 3 packets after dedup, got %d", len(res.Packets))
	}
	if res.Duplicates != 1 {
		t.Fatalf("want 1 duplicate, got %d", res.Duplicates)
	}
	for i, want := range []uint16{10, 11, 12} {
		if res.Packets[i].SequenceNumber != want {
			t.Fatalf("position %d = seq %d, want %d", i, res.Packets[i].SequenceNumber, want)
		}
	}
}

func TestReorderAcrossSeqWrap(t *testing.T) {
	// Sequence window 65534 -> 1 crosses the 16-bit edge.
	ps := []*rtp.Packet{
		BuildPacket(1, 0, 100, 96, []byte("z")),
		BuildPacket(1, 65534, 300, 96, []byte("x")),
		BuildPacket(1, 65535, 200, 96, []byte("y")),
	}
	res := Reorder(arrivals(ps...))
	got := []uint16{res.Packets[0].SequenceNumber, res.Packets[1].SequenceNumber, res.Packets[2].SequenceNumber}
	want := []uint16{65534, 65535, 0}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("wrap order = %v, want %v", got, want)
		}
	}
}

func TestConflictingDuplicateIsolated(t *testing.T) {
	good := BuildPacket(1, 5, 1000, 96, []byte("orig"))
	conflict := BuildPacket(1, 5, 9999, 96, []byte("evil"))
	res := Reorder(arrivals(good, conflict))
	if len(res.Packets) != 1 || string(res.Packets[0].Payload) != "orig" {
		t.Fatalf("conflict must be isolated, got %v", res.Packets)
	}
	if len(res.ConflictErrors) != 1 || res.ConflictErrors[0].Code != model.CodeRTPConflictDup {
		t.Fatalf("want conflict error, got %v", res.ConflictErrors)
	}
	if res.ConflictErrors[0].Offset != 1 {
		t.Fatalf("error must retain arrival position, got offset %d", res.ConflictErrors[0].Offset)
	}
}

func TestReorderSeparatesSSRC(t *testing.T) {
	a1 := BuildPacket(10, 2, 200, 96, []byte("a"))
	b1 := BuildPacket(20, 1, 100, 97, []byte("b"))
	res := Reorder(arrivals(b1, a1))
	if len(res.Packets) != 2 {
		t.Fatalf("want 2 packets across SSRCs, got %d", len(res.Packets))
	}
	if res.Packets[0].SSRC != 20 || res.Packets[1].SSRC != 10 {
		t.Fatalf("SSRC grouping order wrong: %d, %d", res.Packets[0].SSRC, res.Packets[1].SSRC)
	}
}

func TestRecoverFillsAllGaps(t *testing.T) {
	main := arrivals(
		BuildPacket(7, 0, 0, 96, []byte("p0")),
		BuildPacket(7, 2, 200, 96, []byte("p2")),
		BuildPacket(7, 3, 300, 96, []byte("p3")),
	)
	red := arrivals(BuildPacket(7, 100, 0, PayloadTypeRed, EncodeRed([]RedCopy{
		{Seq: 1, TS: 100, Payload: []byte("p1")},
	})))
	res := Recover(main, red)
	if res.Err != nil {
		t.Fatalf("unexpected error: %v", res.Err)
	}
	if res.OriginalGaps != 1 || res.Filled != 1 || res.RecoveryRate != 1 {
		t.Fatalf("want full recovery, got %+v", res)
	}
	if len(res.Packets) != 4 || res.Packets[1].SequenceNumber != 1 ||
		string(res.Packets[1].Payload) != "p1" {
		t.Fatalf("filled packet not placed in order: %+v", res.Packets)
	}
}

func TestRecoverUnrecoveredGapFails(t *testing.T) {
	main := arrivals(
		BuildPacket(7, 0, 0, 96, []byte("p0")),
		BuildPacket(7, 3, 300, 96, []byte("p3")),
	)
	res := Recover(main, nil)
	if res.Err == nil || res.Err.Code != model.CodeRTPLossUnrecovered {
		t.Fatalf("want unrecovered error, got %v", res.Err)
	}
	if res.RecoveryRate != 0 || len(res.Missing) != 2 {
		t.Fatalf("want 0%% recovery with 2 missing, got rate=%f missing=%v", res.RecoveryRate, res.Missing)
	}
}

func TestRecoverNoGapsIsPerfect(t *testing.T) {
	main := arrivals(
		BuildPacket(7, 0, 0, 96, []byte("p0")),
		BuildPacket(7, 1, 100, 96, []byte("p1")),
	)
	res := Recover(main, nil)
	if res.Err != nil || res.RecoveryRate != 1 {
		t.Fatalf("clean stream must be 100%%: %+v", res)
	}
}

func TestRedRoundTrip(t *testing.T) {
	in := []RedCopy{{Seq: 9, TS: 900, Payload: []byte("xy")}}
	out, err := DecodeRed(EncodeRed(in), 0)
	if err != nil || len(out) != 1 || out[0].Seq != 9 || string(out[0].Payload) != "xy" {
		t.Fatalf("red round trip failed: %+v err=%v", out, err)
	}
}
