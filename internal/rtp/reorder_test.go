package ing

import (
	"testing"

	"regress/internal"
)

func pkt(ssrc uint32, seq uint16, ts uint32, off int64) Packet {
	return Packet{SSRC: ssrc, Seq: seq, RTPTS: ts, Offset: off}
}

func seqs(ps []Packet) []uint16 {
	out := make([]uint16, len(ps))
	for i, p := range ps {
		out[i] = p.Seq
	}
	return out
}

func equalSeqs(a, b []uint16) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

func TestReorderInWindowOutOfOrderIsPlaced(t *testing.T) {
	r, err := NewReorderer(16)
	if err != nil {
		t.Fatal(err)
	}
	var emitted []Packet
	for _, s := range []uint16{1, 3, 2, 5, 4} {
		ps, outcome := r.Push(pkt(7, s, 0, 0))
		if outcome != OutcomeOrdered {
			t.Fatalf("seq %d outcome %v", s, outcome)
		}
		emitted = append(emitted, ps...)
	}
	emitted = append(emitted, r.Flush()...)
	if !equalSeqs(seqs(emitted), []uint16{1, 2, 3, 4, 5}) {
		t.Fatalf("emitted %v", seqs(emitted))
	}
	st := r.Stats()[0]
	if st.Gaps != 0 || st.Duplicate != 0 || st.Ordered != 5 {
		t.Fatalf("stats %+v", st)
	}
}

func TestReorderDuplicateIsCountedNotEmitted(t *testing.T) {
	r, _ := NewReorderer(16)
	r.Push(pkt(1, 10, 0, 0))
	r.Push(pkt(1, 12, 0, 0))
	if _, o := r.Push(pkt(1, 10, 0, 0)); o != OutcomeDuplicate {
		t.Fatalf("late dup outcome %v", o)
	}
	if _, o := r.Push(pkt(1, 12, 0, 0)); o != OutcomeDuplicate {
		t.Fatalf("pending dup outcome %v", o)
	}
	if st := r.Stats()[0]; st.Duplicate != 2 {
		t.Fatalf("duplicate = %d", st.Duplicate)
	}
}

func TestReorderGapIsRecordedAndLaterPacketsContinue(t *testing.T) {
	r, _ := NewReorderer(8)
	r.Push(pkt(2, 1, 0, 0))
	r.Push(pkt(2, 2, 0, 0))
	// seq 3, 4 missing
	ps, o := r.Push(pkt(2, 5, 0, 0))
	if o != OutcomeOrdered {
		t.Fatalf("outcome %v", o)
	}
	// Nothing emits past the hole yet.
	if len(ps) != 0 {
		t.Fatalf("emitted %v before flush", seqs(ps))
	}
	// A packet far ahead forces the hole to become an unrecoverable gap.
	// Pending packets ahead of the hole (seq 5) are still emitted, and the
	// new packet is emitted after them.
	ps, o = r.Push(pkt(2, 20, 0, 0))
	if o != OutcomeJump {
		t.Fatalf("outcome %v, want jump", o)
	}
	if !equalSeqs(seqs(ps), []uint16{5, 20}) {
		t.Fatalf("jump emitted %v", seqs(ps))
	}
	gaps := r.Gaps(2)
	if len(gaps) != 2 {
		t.Fatalf("gaps = %+v", gaps)
	}
	// seq 5 was received, so the hole splits into 3..4 and 6..19.
	if gaps[0].Start != 3 || gaps[0].End != 4 || gaps[1].Start != 6 || gaps[1].End != 19 {
		t.Fatalf("gaps = %+v, want 3..4 and 6..19", gaps)
	}
	st := r.Stats()[0]
	if st.GapPackets != 16 || st.Gaps != 2 {
		t.Fatalf("stats %+v", st)
	}
	// Valid packet after the gap is still processed.
	if rest := r.Flush(); len(rest) != 0 {
		t.Fatalf("flush %v, want nothing", seqs(rest))
	}
}

func TestReorderLateOutsideWindowBecomesGap(t *testing.T) {
	r, _ := NewReorderer(4)
	var all []Packet
	for s := uint16(1); s <= 4; s++ {
		ps, _ := r.Push(pkt(3, s, 0, 0))
		all = append(all, ps...)
	}
	// seq 20 is beyond the window: 5..19 become an unrecoverable gap.
	ps, o := r.Push(pkt(3, 20, 0, 0))
	if o != OutcomeJump {
		t.Fatalf("outcome %v, want jump", o)
	}
	all = append(all, ps...)
	if !equalSeqs(seqs(all), []uint16{1, 2, 3, 4, 20}) {
		t.Fatalf("emitted %v", seqs(all))
	}
	// seq 8 arrives after its position was passed: late, inside the gap.
	if _, o := r.Push(pkt(3, 8, 0, 0)); o != OutcomeLate {
		t.Fatalf("outcome %v, want late", o)
	}
	gaps := r.Gaps(3)
	if len(gaps) != 1 || gaps[0].Start != 5 || gaps[0].End != 19 {
		t.Fatalf("gaps = %+v, want 5..19", gaps)
	}
	if gaps[0].Count() != 15 {
		t.Fatalf("gap count = %d, want 15", gaps[0].Count())
	}
	// The valid media was not fabricated: no packet for 5..19 exists.
	for _, p := range all {
		if p.Seq >= 5 && p.Seq <= 19 && p.Seq != 8 {
			t.Fatalf("fabricated packet %d", p.Seq)
		}
	}
	if st := r.Stats()[0]; st.Late != 1 || st.GapPackets != 15 {
		t.Fatalf("stats %+v", st)
	}
}

func TestReorderWraparound(t *testing.T) {
	r, _ := NewReorderer(16)
	var all []Packet
	seq := uint16(65533)
	for i := 0; i < 8; i++ {
		ps, o := r.Push(pkt(4, seq, uint32(i), 0))
		if o != OutcomeOrdered {
			t.Fatalf("seq %d outcome %v", seq, o)
		}
		all = append(all, ps...)
		seq++
	}
	all = append(all, r.Flush()...)
	want := []uint16{65533, 65534, 65535, 0, 1, 2, 3, 4}
	if !equalSeqs(seqs(all), want) {
		t.Fatalf("emitted %v, want %v", seqs(all), want)
	}
	// Extended sequence numbers increase across the wrap.
	for i := 1; i < len(all); i++ {
		if all[i].ExtSeq <= all[i-1].ExtSeq {
			t.Fatalf("ext seq not increasing: %d after %d", all[i].ExtSeq, all[i-1].ExtSeq)
		}
	}
	if st := r.Stats()[0]; st.Wraps != 1 {
		t.Fatalf("wraps = %d, want 1", st.Wraps)
	}
}

func TestReorderOutOfOrderAcrossWrap(t *testing.T) {
	r, _ := NewReorderer(16)
	var all []Packet
	for _, s := range []uint16{65534, 0, 65535, 1} {
		ps, _ := r.Push(pkt(5, s, 0, 0))
		all = append(all, ps...)
	}
	all = append(all, r.Flush()...)
	want := []uint16{65534, 65535, 0, 1}
	if !equalSeqs(seqs(all), want) {
		t.Fatalf("emitted %v, want %v", seqs(all), want)
	}
}

func TestReorderSSRCsAreIndependent(t *testing.T) {
	r, _ := NewReorderer(8)
	r.Push(pkt(100, 1, 0, 0))
	r.Push(pkt(200, 1, 0, 0))
	r.Push(pkt(100, 2, 0, 0))
	r.Push(pkt(200, 3, 0, 0))
	st := r.Stats()
	if len(st) != 2 || st[0].SSRC != 100 || st[1].SSRC != 200 {
		t.Fatalf("stats %+v", st)
	}
}

func TestReorderWindowBounds(t *testing.T) {
	if _, err := NewReorderer(-1); coreCode(err) != "PARAM_INVALID" {
		t.Fatalf("negative window code = %q", coreCode(err))
	}
	if _, err := NewReorderer(70000); coreCode(err) != "PARAM_INVALID" {
		t.Fatalf("oversize window code = %q", coreCode(err))
	}
	r, _ := NewReorderer(0)
	if r.Window() != DefaultWindow {
		t.Fatalf("window = %d", r.Window())
	}
}

// coreCode exposes the stable error code for assertions.
func coreCode(err error) string { return string(core.CodeOf(err)) }

func TestReorderMemoryIsBoundedByWindow(t *testing.T) {
	r, _ := NewReorderer(8)
	// Lose seq 1 by starting at 0 and then delivering 2..1000 in order.
	r.Push(pkt(9, 0, 0, 0))
	var emitted []Packet
	for s := uint16(2); s <= 1000; s++ {
		ps, _ := r.Push(pkt(9, s, 0, 0))
		emitted = append(emitted, ps...)
	}
	// Retention never exceeds the window: most packets must be emitted
	// before Flush rather than buffered behind the lost first packet.
	if len(emitted) < 900 {
		t.Fatalf("only %d packets emitted; retention is unbounded", len(emitted))
	}
	emitted = append(emitted, r.Flush()...)
	// No packet is fabricated for seq 1.
	for _, p := range emitted {
		if p.Seq == 1 {
			t.Fatal("fabricated the missing packet")
		}
	}
	var gaps uint64
	for _, st := range r.Stats() {
		gaps += st.GapPackets
	}
	if gaps != 1 {
		t.Fatalf("gaps = %d, want 1 (seq 1)", gaps)
	}
}
