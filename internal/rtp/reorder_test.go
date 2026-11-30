package rtp

import (
	"testing"

	"tsregress/internal/fault"
)

func mk(seq uint16, ord uint64) *Packet {
	return &Packet{Seq: seq, Ordinal: ord, Offset: int64(ord) * 188, Payload: []byte{byte(seq)}}
}

func collect(outs []Output) []uint16 {
	got := make([]uint16, len(outs))
	for i, o := range outs {
		got[i] = o.Seq
	}
	return got
}

func equalSeq(a, b []uint16) bool {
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

func TestInOrderPassesThrough(t *testing.T) {
	r := New(Options{})
	var out []Output
	for i := 0; i < 10; i++ {
		out = append(out, r.Push(mk(uint16(i), uint64(i)))...)
	}
	out = append(out, r.Flush()...)
	want := []uint16{0, 1, 2, 3, 4, 5, 6, 7, 8, 9}
	if got := collect(out); !equalSeq(got, want) {
		t.Fatalf("order = %v, want %v", got, want)
	}
	st := r.Stats()
	if st.Duplicates != 0 || st.Reordered != 0 || st.Lost != 0 {
		t.Fatalf("unexpected stats %+v", st)
	}
}

func TestReordersWithinWindow(t *testing.T) {
	r := New(Options{MinWindow: 8, NominalWindow: 8, MaxWindow: 8})
	// 0,2,1 style inversion must commit 0,1,2.
	var out []Output
	for _, s := range []uint16{0, 2, 1, 4, 3, 5} {
		out = append(out, r.Push(mk(s, uint64(s)))...)
	}
	out = append(out, r.Flush()...)
	want := []uint16{0, 1, 2, 3, 4, 5}
	if got := collect(out); !equalSeq(got, want) {
		t.Fatalf("order = %v, want %v", got, want)
	}
	if r.Stats().Reordered != 2 || r.Stats().Lost != 0 {
		t.Fatalf("stats = %+v", r.Stats())
	}
}

func TestDuplicateCountedOnce(t *testing.T) {
	r := New(Options{})
	var out []Output
	for _, s := range []uint16{0, 1, 1, 2, 0, 3} {
		out = append(out, r.Push(mk(s, uint64(s)))...)
	}
	out = append(out, r.Flush()...)
	want := []uint16{0, 1, 2, 3}
	if got := collect(out); !equalSeq(got, want) {
		t.Fatalf("order = %v, want %v", got, want)
	}
	if st := r.Stats(); st.Duplicates != 2 || st.Committed != 4 {
		t.Fatalf("stats = %+v", st)
	}
}

func TestGapReportedNoSynthesis(t *testing.T) {
	r := New(Options{MinWindow: 4, NominalWindow: 4, MaxWindow: 4})
	var out []Output
	for _, s := range []uint16{0, 1, 5, 6} {
		out = append(out, r.Push(mk(s, uint64(s)))...)
	}
	out = append(out, r.Flush()...)
	want := []uint16{0, 1, 5, 6}
	if got := collect(out); !equalSeq(got, want) {
		t.Fatalf("order = %v, want %v", got, want)
	}
	st := r.Stats()
	if st.Lost != 3 {
		t.Fatalf("lost = %d, want 3", st.Lost)
	}
	if out[2].GapBefore != 3 {
		t.Fatalf("GapBefore = %d, want 3", out[2].GapBefore)
	}
	found := false
	for _, e := range r.Events() {
		if e.Code == fault.CodeRTPGap {
			found = true
			if e.Span.Empty() {
				t.Fatal("gap event has empty span")
			}
		}
	}
	if !found {
		t.Fatal("no gap event recorded")
	}
}

func TestLatePacketOutsideWindowCountedNotReordered(t *testing.T) {
	r := New(Options{MinWindow: 4, NominalWindow: 4, MaxWindow: 4})
	// 2..4 fall outside the wait window and are declared lost.
	for _, s := range []uint16{0, 1, 5, 6, 7, 8} {
		r.Push(mk(s, uint64(s)))
	}
	r.Flush()
	// Sequence 3 arrives only now: it was already declared lost.
	got := r.Push(mk(3, 10))
	if len(got) != 0 {
		t.Fatalf("late packet produced output: %v", collect(got))
	}
	st := r.Stats()
	if st.Late != 1 || st.Duplicates != 0 {
		t.Fatalf("stats = %+v", st)
	}
	// A retransmission of an already committed packet is a duplicate.
	r.Push(mk(1, 11))
	if st := r.Stats(); st.Duplicates != 1 || st.Late != 1 {
		t.Fatalf("stats = %+v", st)
	}
}

func TestAdaptiveWindowTracksBandwidth(t *testing.T) {
	r := New(Options{MinWindow: 8, MaxWindow: 64, NominalWindow: 32,
		LowBandwidthBPS: 100_000, HighBandwidthBPS: 10_000_000})
	p := mk(0, 0)
	p.BitrateBPS = 10_000_000
	r.Push(p)
	high := r.Window()
	p2 := mk(1, 1)
	p2.BitrateBPS = 100_000
	r.Push(p2)
	low := r.Window()
	if !(high < low) {
		t.Fatalf("window did not grow on low bandwidth: high=%d low=%d", high, low)
	}
	if high < 8 || low > 64 {
		t.Fatalf("window out of bounds high=%d low=%d", high, low)
	}
}

func TestParseMalformed(t *testing.T) {
	if _, ev := Parse(3, 99, []byte{0x80}); ev == nil {
		t.Fatal("expected an event for a truncated RTP packet")
	} else if ev.Code != fault.CodeRTPBadPacket || ev.PIDKnown {
		t.Fatalf("event = %+v", ev)
	}
}

func TestCommittedOrderStableUnderBurst(t *testing.T) {
	// Burst loss followed by a late duplicate must not change committed data.
	r := New(Options{MinWindow: 4, NominalWindow: 4, MaxWindow: 4})
	var got []uint16
	for _, s := range []uint16{0, 1, 2, 9, 10, 3, 11} {
		got = append(got, collect(r.Push(mk(s, uint64(s))))...)
	}
	got = append(got, collect(r.Flush())...)
	want := []uint16{0, 1, 2, 9, 10, 11}
	if !equalSeq(got, want) {
		t.Fatalf("order = %v, want %v", got, want)
	}
}
