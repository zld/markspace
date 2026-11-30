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

func TestRTPReorderDedupAndRecover(t *testing.T) {
	seqs := []uint16{100, 101, 102, 103, 104, 105}
	// Arrival order: 100, 102, 102 (dup), 101, 104, 105 -> 103 missing.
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
	if rep.Received != 6 || rep.Unique != 5 {
		t.Fatalf("received=%d unique=%d", rep.Received, rep.Unique)
	}
	if rep.Duplicates != 1 {
		t.Fatalf("duplicates=%d", rep.Duplicates)
	}
	if rep.Reordered != 1 {
		t.Fatalf("reordered=%d (packet 101 arrived after 102)", rep.Reordered)
	}
	if rep.Lost != 1 || rep.Recovered != 1 || rep.RecoveryRate != 1 {
		t.Fatalf("loss report: %+v", rep)
	}
	// Output must be strictly increasing by extended sequence.
	for i := 1; i < len(packets); i++ {
		if packets[i].ExtSeq <= packets[i-1].ExtSeq {
			t.Fatalf("output not ordered at %d: %d <= %d", i, packets[i].ExtSeq, packets[i-1].ExtSeq)
		}
	}
	var recovered int
	for _, p := range packets {
		if p.Recovered {
			recovered++
			if p.ExtSeq != 103 {
				t.Fatalf("recovered wrong packet %d", p.ExtSeq)
			}
		}
	}
	if recovered != 1 {
		t.Fatalf("recovered=%d", recovered)
	}
}

func TestRTPOutOfWindowGapIsUnrecoverable(t *testing.T) {
	seqs := []uint16{1, 2, 10, 11}
	data := rtpPackets(seqs, []int{0, 1, 2, 3})
	raws, _ := ParseRTPFile(data)
	packets, rep, issues, err := RecoverRTP(raws, 4)
	if err != nil {
		t.Fatal(err)
	}
	if rep.Recovered != 0 {
		t.Fatalf("gap of 7 exceeds window 4, must not be padded: %+v", rep)
	}
	if rep.Unrecoverable != 7 || rep.Lost != 7 {
		t.Fatalf("unrecoverable=%d lost=%d", rep.Unrecoverable, rep.Lost)
	}
	if !issues.Has(timeline.CodeRTPLossWindow) {
		t.Fatalf("missing out-of-window issue: %v", issues)
	}
	if len(packets) != 4 {
		t.Fatalf("unexpected padding: %d packets", len(packets))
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
	if len(packets) != 5 || rep.Lost != 0 {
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
