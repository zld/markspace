package media

import (
	"testing"

	"github.com/pion/rtp"

	"mediad/timeline"
)

// rtpPackets builds a stream with the given sequence numbers and a monotonic
// timestamp derived from the sequence, then serialises them with the 4-byte
// length framing used by ParseRTPFile.
func rtpPackets(seqs []uint16, order []int) []byte {
	pkts := make([][]byte, len(seqs))
	for i, s := range seqs {
		p := &rtp.Packet{
			Header: rtp.Header{
				Version:        2,
				SequenceNumber: s,
				Timestamp:      uint32(90000 + int(i)*3000),
				Marker:         i == len(seqs)-1,
				SSRC:           0x1234,
			},
			Payload: []byte{byte(i), 0xAA, 0xBB},
		}
		b, err := p.Marshal()
		if err != nil {
			panic(err)
		}
		pkts[i] = b
	}
	var out []byte
	for _, idx := range order {
		n := len(pkts[idx])
		out = append(out, byte(n>>24), byte(n>>16), byte(n>>8), byte(n))
		out = append(out, pkts[idx]...)
	}
	return out
}

func TestRTPReorderDedupAndHoleAccounting(t *testing.T) {
	seqs := []uint16{100, 101, 102, 103, 104, 105}
	// Arrival order: 100, 102, 102 (dup), 101, 104, 105 -> 103 never arrives.
	data := rtpPackets(seqs, []int{0, 2, 2, 1, 4, 5})
	raws, err := ParseRTPFile(data)
	if err != nil {
		t.Fatal(err)
	}
	packets, rep, issues, err := RecoverRTP(raws, 16)
	if err != nil {
		t.Fatal(err)
	}
	if issues.Fatal() {
		t.Fatalf("unexpected fatal issues: %v", issues.Err())
	}
	if rep.Received != 6 || rep.Unique != 5 || rep.Duplicates != 1 {
		t.Fatalf("received=%d unique=%d dup=%d", rep.Received, rep.Unique, rep.Duplicates)
	}
	// 101 arrived below the high-water (102), so it is a real recovery.
	if rep.Reordered != 1 || rep.Recovered != 1 {
		t.Fatalf("reorder/recovered: %+v", rep)
	}
	if rep.Lost != 1 || len(rep.Gaps) != 1 || rep.Gaps[0].After != 102 || rep.Gaps[0].Count != 1 {
		t.Fatalf("hole accounting: %+v", rep)
	}
	if rep.RecoveryRate != 0.5 {
		t.Fatalf("recovery rate %f want 0.5", rep.RecoveryRate)
	}
	// Output is strictly increasing and contains only real packets: 103 is a
	// hole, not a fabricated packet.
	if len(packets) != 5 {
		t.Fatalf("packets=%d, must not synthesise the hole", len(packets))
	}
	for i := 1; i < len(packets); i++ {
		if packets[i].ExtSeq <= packets[i-1].ExtSeq {
			t.Fatalf("output not ordered at %d", i)
		}
	}
	for _, p := range packets {
		if p.ExtSeq == 103 {
			t.Fatal("hole must not be fabricated")
		}
	}
}

func TestRTPOutOfWindowLatePacketIsUnrecoverableNotLost(t *testing.T) {
	// 3 arrives only after 10, far behind the high-water mark. Its bytes
	// exist, so it is not "lost", but a live playout could not have used it:
	// it is counted as unrecoverable and reported.
	seqs := []uint16{1, 2, 4, 5, 6, 7, 8, 9, 10, 3}
	data := rtpPackets(seqs, []int{0, 1, 2, 3, 4, 5, 6, 7, 8, 9})
	raws, _ := ParseRTPFile(data)
	packets, rep, issues, err := RecoverRTP(raws, 2)
	if err != nil {
		t.Fatal(err)
	}
	if rep.Recovered != 0 {
		t.Fatalf("late packet outside window must not count as recovered: %+v", rep)
	}
	if rep.Unrecoverable != 1 || rep.Lost != 0 {
		t.Fatalf("late-but-present packet: %+v", rep)
	}
	if !issues.Has(timeline.CodeRTPLossWindow) {
		t.Fatalf("late arrival must be reported: %v", issues)
	}
	if len(packets) != 10 {
		t.Fatalf("packets=%d", len(packets))
	}
}

func TestRTPSequenceWrapAndTimestampWrap(t *testing.T) {
	seqs := []uint16{65534, 65535, 0, 1, 2}
	data := rtpPackets(seqs, []int{0, 1, 2, 3, 4})
	raws, _ := ParseRTPFile(data)
	packets, rep, issues, err := RecoverRTP(raws, 8)
	if err != nil {
		t.Fatal(err)
	}
	if issues.Fatal() {
		t.Fatalf("wrap must not be fatal: %v", issues.Err())
	}
	if len(packets) != 5 || rep.Lost != 0 || rep.RecoveryRate != 1 {
		t.Fatalf("wrap introduced loss: %+v", rep)
	}
	if packets[0].ExtSeq != 65534 || packets[4].ExtSeq != 65538 {
		t.Fatalf("seq not unwrapped: %d..%d", packets[0].ExtSeq, packets[4].ExtSeq)
	}
}

func TestRTPAmbiguousDuplicateTimestampIsFatal(t *testing.T) {
	p := &rtp.Packet{Header: rtp.Header{Version: 2, SequenceNumber: 5, Timestamp: 1000}, Payload: []byte{1}}
	first, _ := p.Marshal()
	p.Timestamp = 2000
	second, _ := p.Marshal()
	raws, err := ParseRTPFile(framePackets(first, second))
	if err != nil {
		t.Fatal(err)
	}
	_, _, issues, _ := RecoverRTP(raws, 8)
	if !issues.Fatal() {
		t.Fatal("same sequence with a different timestamp is a transport defect")
	}
}

func framePackets(pkts ...[]byte) []byte {
	var out []byte
	for _, p := range pkts {
		n := len(p)
		out = append(out, byte(n>>24), byte(n>>16), byte(n>>8), byte(n))
		out = append(out, p...)
	}
	return out
}

func TestParseRTPFileRejectsTruncation(t *testing.T) {
	data := framePackets([]byte{0x80, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 1})
	if _, err := ParseRTPFile(data[:len(data)-2]); err == nil {
		t.Fatal("truncated capture must fail")
	}
	if _, err := ParseRTPFile([]byte{0, 0, 0}); err == nil {
		t.Fatal("short framing must fail")
	}
	if _, _, _, err := RecoverRTP(nil, 8); err != ErrNoPackets {
		t.Fatalf("empty stream: %v", err)
	}
}

// TestRTPHolesBelowFirstArrivalAreCounted: arrival order 101 then 95 with
// 96..100 missing. The first arrival is 101; tracking only that as FirstSeq
// hid the five-packet hole and reported a perfect recovery rate.
func TestRTPHolesBelowFirstArrivalAreCounted(t *testing.T) {
	// Build packets 95..101, deliver 101 first then 95.
	seqs := []uint16{95, 96, 97, 98, 99, 100, 101}
	data := rtpPackets(seqs, []int{6, 0})
	raws, err := ParseRTPFile(data)
	if err != nil {
		t.Fatal(err)
	}
	_, rep, _, err := RecoverRTP(raws, 64)
	if err != nil {
		t.Fatal(err)
	}
	if rep.FirstSeq != 95 || rep.LastSeq != 101 {
		t.Fatalf("range %d..%d", rep.FirstSeq, rep.LastSeq)
	}
	if rep.Lost != 5 {
		t.Fatalf("want 5 missing packets, got %+v", rep)
	}
	if rep.RecoveryRate >= 0.999 {
		t.Fatalf("five holes must not yield a perfect recovery rate: %+v", rep)
	}
}
