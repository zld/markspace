package rtp

import (
	"testing"

	"github.com/pion/rtp"

	"rtrepair/internal/model"
)

func rec(seq uint16, off int64) *model.PacketRecord {
	return &model.PacketRecord{
		Offset: off,
		Source: "s",
		Header: rtp.Header{Version: 2, SequenceNumber: seq, Timestamp: uint32(seq) * 480},
	}
}

func TestInOrderPassThrough(t *testing.T) {
	r := NewReorderer(4)
	var got []uint16
	for i := uint16(100); i < 110; i++ {
		res := r.Push(rec(i, int64(i)))
		for _, p := range res.Emitted {
			got = append(got, p.Header.SequenceNumber)
		}
	}
	if len(got) != 10 || got[0] != 100 || got[9] != 109 {
		t.Fatalf("ordered output %v", got)
	}
}

func TestReorderWithinWindow(t *testing.T) {
	r := NewReorderer(4)
	if res := r.Push(rec(1, 0)); len(res.Emitted) != 1 {
		t.Fatal("first packet must emit")
	}
	if res := r.Push(rec(3, 1)); res.Outcome != OutcomeBuffered || len(res.Emitted) != 0 {
		t.Fatalf("hole at 2 must keep seq 3 buffered: %+v", res)
	}
	res := r.Push(rec(2, 2))
	if res.Outcome != OutcomeOrdered || len(res.Emitted) != 2 {
		t.Fatalf("expected 2 ordered emits, got %d", len(res.Emitted))
	}
	if res.Emitted[0].Header.SequenceNumber != 2 || res.Emitted[1].Header.SequenceNumber != 3 {
		t.Fatal("order not restored")
	}
}

func TestDuplicateCountedOnce(t *testing.T) {
	r := NewReorderer(4)
	r.Push(rec(5, 0))
	if res := r.Push(rec(5, 1)); res.Outcome != OutcomeDuplicate {
		t.Fatalf("got outcome %v", res.Outcome)
	}
	out, gaps := r.Flush()
	if len(out) != 0 || len(gaps) != 0 || r.Duplicates() != 1 {
		t.Fatalf("dup stats wrong: out=%d gaps=%d dup=%d", len(out), len(gaps), r.Duplicates())
	}
}

func TestDuplicateDetectedAfterRelease(t *testing.T) {
	r := NewReorderer(3)
	r.Push(rec(10, 0))
	r.Push(rec(11, 1))
	// 10 and 11 have already left the buffer; a repeat must still be flagged.
	if res := r.Push(rec(10, 2)); res.Outcome != OutcomeDuplicate {
		t.Fatalf("re-release duplicate = %v", res.Outcome)
	}
}

func TestGapFinalizedAtWindowThenLate(t *testing.T) {
	r := NewReorderer(3)
	r.Push(rec(0, 0))
	r.Push(rec(2, 1))        // buffer 2, waiting on 1
	r.Push(rec(3, 2))        // buffer 3
	res := r.Push(rec(5, 3)) // maxSeq=5, distance from missing 1 is 4 > window: gap ages, 2,3,5 emit
	if len(res.NewGaps) != 1 || res.NewGaps[0].ExtendedSeq != 1 {
		t.Fatalf("gaps = %+v", res.NewGaps)
	}
	if res.NewGaps[0].AtOffset != 3 {
		t.Fatal("gap must carry the aging packet offset")
	}
	if len(res.Emitted) != 2 {
		t.Fatalf("buffered packets should release after the gap: %d", len(res.Emitted))
	}
	// next is now 4; arriving 4 fills it and flushes 5 as well
	res4 := r.Push(rec(4, 4))
	if res4.Outcome != OutcomeOrdered || len(res4.Emitted) != 2 {
		t.Fatalf("filling next expected = %+v", res4)
	}
	if res := r.Push(rec(1, 5)); res.Outcome != OutcomeLate {
		t.Fatalf("late outcome = %v", res.Outcome)
	}
	if r.Gaps() != 1 || r.Late() != 1 {
		t.Fatalf("gaps=%d late=%d", r.Gaps(), r.Late())
	}
}

func TestFlushReportsRemainingGaps(t *testing.T) {
	r := NewReorderer(64)
	r.Push(rec(10, 0))
	r.Push(rec(12, 1))
	out, gaps := r.Flush()
	if len(out) != 1 || out[0].Header.SequenceNumber != 12 {
		t.Fatalf("flush output %v", out)
	}
	if len(gaps) != 1 || gaps[0].ExtendedSeq != 11 || gaps[0].AtOffset != -1 {
		t.Fatalf("flush gaps %+v", gaps)
	}
}

func TestWrapAround(t *testing.T) {
	r := NewReorderer(4)
	var order []uint16
	feed := func(seq uint16, off int64) {
		res := r.Push(rec(seq, off))
		if res.Wrap != nil {
			if res.Wrap.BeforeSeq != 0xffff || res.Wrap.AfterSeq != 0 || res.Wrap.Offset != 3 {
				t.Fatalf("wrap event %+v", res.Wrap)
			}
		}
		for _, p := range res.Emitted {
			order = append(order, p.Header.SequenceNumber)
		}
	}
	feed(0xfffd, 0)
	feed(0xfffe, 1)
	feed(0xffff, 2)
	feed(0, 3) // first packet of the new 16-bit cycle: rollover event
	feed(1, 4)
	if r.Wraps() != 1 {
		t.Fatalf("wraps = %d", r.Wraps())
	}
	want := []uint16{0xfffd, 0xfffe, 0xffff, 0, 1}
	if len(order) != len(want) {
		t.Fatalf("order len = %d, got %v", len(order), order)
	}
	for i := range want {
		if order[i] != want[i] {
			t.Fatalf("post-wrap order = %v want %v", order, want)
		}
	}
}

func TestWrapWrapEventOffset(t *testing.T) {
	r := NewReorderer(2)
	r.Push(rec(0xffff, 42))
	// A low-word distance beyond the signed midpoint is treated as rollover.
	res := r.Push(rec(0x8002, 99))
	if res.Wrap == nil || res.Wrap.Offset != 99 || r.Wraps() != 1 {
		t.Fatalf("wrap event not propagated: %+v", res.Wrap)
	}
}

func TestMemoryBounded(t *testing.T) {
	r := NewReorderer(8)
	r.Push(rec(0, 0))
	// fully contiguous arrival: nothing should remain buffered at all
	for s := uint16(1); s <= 50; s++ {
		r.Push(rec(s, int64(s)))
	}
	if r.Buffered() != 0 {
		t.Fatalf("contiguous stream left %d buffered", r.Buffered())
	}
	// with one hole, packets after it age out once the window distance passes
	r2 := NewReorderer(4)
	r2.Push(rec(100, 0))
	r2.Push(rec(102, 1)) // hole at 101; maxSeq must reach 106 (> next+window)
	for s := uint16(103); s <= 106; s++ {
		r2.Push(rec(s, int64(s)))
	}
	if r2.Gaps() != 1 {
		t.Fatalf("hole should be finalized as 1 gap, got %d", r2.Gaps())
	}
	if r2.Buffered() > r2.window {
		t.Fatalf("buffer grew to %d, window %d", r2.Buffered(), r2.window)
	}
}
