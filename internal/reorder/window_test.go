package reorder

import (
	"testing"

	"github.com/pion/rtp"
)

func pkt(seq uint16, offset int64) *Packet {
	return &Packet{
		RTP:    &rtp.Packet{Header: rtp.Header{SequenceNumber: seq, SSRC: 7}},
		Raw:    []byte{byte(seq)},
		Offset: offset,
		SSRC:   7,
	}
}

// collect inserts all packets and flushes, returning the ordered kinds.
func collect(t *testing.T, w *Window, pkts []*Packet) []Event {
	t.Helper()
	var evs []Event
	var dups int
	for _, p := range pkts {
		ev, dup, err := w.Insert(p)
		if err != nil {
			t.Fatalf("insert seq=%d: %v", p.RTP.SequenceNumber, err)
		}
		if dup {
			dups++
		}
		evs = append(evs, ev...)
	}
	evs = append(evs, w.Flush()...)
	t.Logf("duplicates observed: %d", dups)
	return evs
}

func TestInOrder(t *testing.T) {
	w := NewWindow(4)
	var evs []Event
	for i := uint16(0); i < 10; i++ {
		ev, dup, err := w.Insert(pkt(i, int64(i)*100))
		if err != nil || dup {
			t.Fatalf("seq %d: dup=%v err=%v", i, dup, err)
		}
		evs = append(evs, ev...)
	}
	evs = append(evs, w.Flush()...)
	pk, gaps := count(evs)
	if pk != 10 || gaps != 0 {
		t.Fatalf("want 10 packets 0 gaps, got %d packets %d gaps", pk, gaps)
	}
	// Expanded sequence must be continuous and ordered.
	want := int64(0)
	for _, e := range evs {
		if e.Kind != EventPacket {
			continue
		}
		if e.Packet.ExpandedSeq != want {
			t.Fatalf("expanded seq out of order: %d want %d", e.Packet.ExpandedSeq, want)
		}
		want++
	}
}

func TestDisorderThenInOrder(t *testing.T) {
	// Sequence 1 arrives before 0; both fit inside the window, so no gap.
	w := NewWindow(8)
	pkts := []*Packet{pkt(1, 10), pkt(0, 20), pkt(2, 30), pkt(3, 40)}
	evs := collect(t, w, pkts)
	pk, gaps := count(evs)
	if pk != 4 || gaps != 0 {
		t.Fatalf("want 4 packets 0 gaps, got %d packets %d gaps", pk, gaps)
	}
	if evs[0].Kind != EventPacket || evs[0].Packet.RTP.SequenceNumber != 0 {
		t.Fatalf("first release should be seq 0, got %+v", evs[0])
	}
}

func TestGapClosedAtWindowLimit(t *testing.T) {
	// maxReorder=4 tolerates a span of 4. seq 5 forces seq 0 out while
	// seq 1 stays open; seq 6 makes the span from seq 1 equal 5 and
	// closes seq 1 as a gap.
	w := NewWindow(4)
	var evs []Event
	for _, s := range []struct {
		seq uint16
		off int64
	}{{0, 0}, {5, 500}, {6, 600}} {
		ev, _, err := w.Insert(pkt(s.seq, s.off))
		if err != nil {
			t.Fatal(err)
		}
		evs = append(evs, ev...)
	}
	// seq 1 is now a closed gap (expanded 1..1).
	foundGap := false
	for _, e := range evs {
		if e.Kind == EventGap {
			foundGap = true
			if e.GapStart != 1 || e.GapEnd != 1 {
				t.Fatalf("gap range = %d..%d, want 1..1", e.GapStart, e.GapEnd)
			}
		}
	}
	if !foundGap {
		t.Fatal("expected a gap event after window closure")
	}
	// Late arrival of seq 1 must now be treated as duplicate (already lost).
	_, dup, err := w.Insert(pkt(1, 999))
	if err != nil || !dup {
		t.Fatalf("late packet after closure: dup=%v err=%v", dup, err)
	}
}

func TestDuplicateCountedOnce(t *testing.T) {
	w := NewWindow(4)
	evs := collect(t, w, []*Packet{pkt(0, 0), pkt(0, 50), pkt(0, 99)})
	pk, _ := count(evs)
	if pk != 1 {
		t.Fatalf("duplicate sequence counted %d times, want 1", pk)
	}
}

func TestSequenceWrapExpansion(t *testing.T) {
	// Wrap from 65535 to 0 must remain continuous.
	w := NewWindow(4)
	evs := collect(t, w, []*Packet{
		pkt(65534, 0), pkt(65535, 10), pkt(0, 20), pkt(1, 30),
	})
	pk, gaps := count(evs)
	if pk != 4 || gaps != 0 {
		t.Fatalf("want 4 packets 0 gaps across wrap, got %d packets %d gaps", pk, gaps)
	}
	want := []int64{0, 1, 2, 3}
	got := make([]int64, 0, 4)
	for _, e := range evs {
		if e.Kind == EventPacket {
			got = append(got, e.Packet.ExpandedSeq)
		}
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("expanded seqs = %v, want %v", got, want)
		}
	}
}

func TestFlushReportsTerminalGaps(t *testing.T) {
	// 0, then 3: missing 1..2 reported only at flush because the window
	// never closes naturally.
	w := NewWindow(64)
	evs := collect(t, w, []*Packet{pkt(0, 0), pkt(3, 300)})
	pk, gaps := count(evs)
	if pk != 2 || gaps != 1 {
		t.Fatalf("want 2 packets 1 terminal gap, got %d packets %d gaps", pk, gaps)
	}
	for _, e := range evs {
		if e.Kind == EventGap && (e.GapStart != 1 || e.GapEnd != 2) {
			t.Fatalf("terminal gap = %d..%d, want 1..2", e.GapStart, e.GapEnd)
		}
	}
}

func TestNilPacketRejected(t *testing.T) {
	w := NewWindow(4)
	if _, _, err := w.Insert(nil); err == nil {
		t.Fatal("nil packet must be a structured error")
	}
}

func count(evs []Event) (packets, gaps int) {
	for _, e := range evs {
		switch e.Kind {
		case EventPacket:
			packets++
		case EventGap:
			gaps++
		}
	}
	return
}
