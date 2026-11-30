package rtp

import (
	"testing"

	"mediasync/internal/clock"
	"mediasync/internal/mserr"
)

func newWindow(t *testing.T, first uint16, depth int) *Window {
	t.Helper()
	lim := DefaultLimits()
	lim.ReorderDepth = depth
	w, err := New("audio:64k", clock.Canonical, 48000, first, lim)
	if err != nil {
		t.Fatal(err)
	}
	if err := w.SetPacketPeriod(20); err != nil {
		t.Fatal(err)
	}
	return w
}

func pk(seq uint16, ts uint32) Packet {
	return Packet{Seq: seq, Timestamp: ts, Payload: []byte{byte(seq)}}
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

func TestInOrder(t *testing.T) {
	w := newWindow(t, 100, 4)
	for i := 0; i < 10; i++ {
		if err := w.Push(pk(uint16(100+i), uint32(i))); err != nil {
			t.Fatal(err)
		}
	}
	out, gaps := w.Flush()
	if len(gaps) != 0 {
		t.Fatalf("unexpected gaps %v", gaps)
	}
	want := []uint16{100, 101, 102, 103, 104, 105, 106, 107, 108, 109}
	if !equalSeqs(seqs(out), want) {
		t.Fatalf("got %v want %v", seqs(out), want)
	}
}

func TestReorderWithinDepth(t *testing.T) {
	w := newWindow(t, 1, 8)
	// Deliver 1,3,2,4: 2 arrives late but inside depth.
	for _, s := range []uint16{1, 3, 2, 4} {
		if err := w.Push(pk(s, uint32(s))); err != nil {
			t.Fatal(err)
		}
	}
	out, gaps := w.Drain(false)
	// After pushing 4: buffer has {3,2} after 1 emitted; pending at first
	// hole is 2 (3 and 4? no, 4 not pushed yet). Wait: we pushed 4 too.
	want := []uint16{1, 2, 3, 4}
	if !equalSeqs(seqs(out), want) {
		t.Fatalf("got %v want %v", seqs(out), want)
	}
	if len(gaps) != 0 {
		t.Fatalf("unexpected gaps %v", gaps)
	}
}

func TestReorderTooLateBecomesGap(t *testing.T) {
	w := newWindow(t, 1, 2)
	// Push 1, then 4,5,6 so two packets are pending past hole 2, forcing
	// the window past 2 and 3.
	for _, s := range []uint16{1, 4, 5, 6} {
		if err := w.Push(pk(s, uint32(s))); err != nil {
			t.Fatal(err)
		}
	}
	out, gaps := w.Drain(false)
	// 1 is emitted, the hole 2..3 is forced, then 4,5,6 follow in order.
	if !equalSeqs(seqs(out), []uint16{1, 4, 5, 6}) {
		t.Fatalf("got %v", seqs(out))
	}
	if len(gaps) != 1 {
		t.Fatalf("want 1 gap, got %v", gaps)
	}
	g := gaps[0]
	if g.FirstSeq != 2 || g.LastSeq != 3 || g.Count != 2 {
		t.Fatalf("gap=%+v", g)
	}
	// A late packet for the lost range is now a duplicate/late drop.
	if err := w.Push(pk(2, 2)); err != nil {
		t.Fatal(err)
	}
	if w.Stats().Duplicates != 1 {
		t.Fatalf("stats=%+v", w.Stats())
	}
	_, more := w.Flush()
	if len(more) != 0 {
		t.Fatalf("late packet should not create a new gap: %v", more)
	}
	all := w.Gaps()
	if len(all) != 1 {
		t.Fatalf("gaps=%v", all)
	}
}

func TestDuplicatesDropped(t *testing.T) {
	w := newWindow(t, 1, 4)
	for _, s := range []uint16{1, 1, 2, 2, 3} {
		if err := w.Push(pk(s, uint32(s))); err != nil {
			t.Fatal(err)
		}
	}
	out, _ := w.Flush()
	if !equalSeqs(seqs(out), []uint16{1, 2, 3}) {
		t.Fatalf("got %v", seqs(out))
	}
	if w.Stats().Duplicates != 2 {
		t.Fatalf("stats=%+v", w.Stats())
	}
}

func TestSequenceWrap(t *testing.T) {
	w := newWindow(t, 65534, 4)
	for _, s := range []uint16{65534, 65535, 0, 1, 2} {
		if err := w.Push(pk(s, uint32(s))); err != nil {
			t.Fatal(err)
		}
	}
	out, gaps := w.Flush()
	if len(gaps) != 0 {
		t.Fatalf("unexpected gaps %v", gaps)
	}
	if !equalSeqs(seqs(out), []uint16{65534, 65535, 0, 1, 2}) {
		t.Fatalf("got %v", seqs(out))
	}
}

func TestWrapGap(t *testing.T) {
	w := newWindow(t, 65534, 1)
	for _, s := range []uint16{65534, 0, 1} {
		if err := w.Push(pk(s, uint32(s))); err != nil {
			t.Fatal(err)
		}
	}
	out, gaps := w.Drain(false)
	if !equalSeqs(seqs(out), []uint16{65534, 0, 1}) {
		t.Fatalf("got %v", seqs(out))
	}
	if len(gaps) != 1 || gaps[0].FirstSeq != 65535 || gaps[0].LastSeq != 65535 {
		t.Fatalf("gaps=%v", gaps)
	}
}

func TestGapTimeRangeAnchoredOnFollower(t *testing.T) {
	w := newWindow(t, 1, 0)
	// 1 then 4: missing 2,3. Packet 4 has offset 60 ms.
	p1 := pk(1, 0)
	p1.Offset = 0
	p4 := pk(4, 3)
	p4.Offset = 60 * 90 // 60 ms in 90 kHz
	_ = w.Push(p1)
	_ = w.Push(p4)
	_, gaps := w.Drain(false)
	if len(gaps) != 1 {
		t.Fatalf("gaps=%v", gaps)
	}
	g := gaps[0]
	// period 20ms=1800 ticks; first missing precedes follower by 2 periods.
	if g.EndTime != 5400 || g.StartTime != 5400-3600 {
		t.Fatalf("gap time [%d,%d) want [1800,5400)", g.StartTime, g.EndTime)
	}
}

func TestPushRejectsOversizePayload(t *testing.T) {
	w := newWindow(t, 1, 4)
	big := Packet{Seq: 1, Payload: make([]byte, 2000)}
	if err := w.Push(big); !mserr.HasCode(err, mserr.OutOfBounds) {
		t.Fatalf("expected OutOfBounds, got %v", err)
	}
}

func TestWindowOverflow(t *testing.T) {
	lim := DefaultLimits()
	lim.MaxWindow = 2
	lim.ReorderDepth = 2
	w, err := New("audio", clock.Canonical, 48000, 1, lim)
	if err != nil {
		t.Fatal(err)
	}
	_ = w.Push(pk(1, 0))
	_ = w.Push(pk(3, 0))
	_ = w.Push(pk(4, 0))
	if err := w.Push(pk(5, 0)); !mserr.HasCode(err, mserr.OutOfBounds) {
		t.Fatalf("expected overflow, got %v", err)
	}
}

func TestNewRejectsBadParams(t *testing.T) {
	if _, err := New("x", clock.Canonical, 0, 1, DefaultLimits()); !mserr.HasCode(err, mserr.OutOfBounds) {
		t.Fatalf("expected rate error, got %v", err)
	}
	lim := DefaultLimits()
	lim.ReorderDepth = lim.MaxWindow + 1
	if _, err := New("x", clock.Canonical, 48000, 1, lim); !mserr.HasCode(err, mserr.OutOfBounds) {
		t.Fatalf("expected depth error, got %v", err)
	}
}
