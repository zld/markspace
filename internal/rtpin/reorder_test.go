package rtpin

import (
	"testing"

	"mediakernel/internal/fault"
)

func seg(offset, arrival uint64, body string) *Segment {
	raw := []byte(body)
	return &Segment{Offset: offset, Arrival: arrival, Raw: raw,
		Packet: samplePacket(uint16(offset), uint32(arrival), raw)}
}

func TestInOrderReassembly(t *testing.T) {
	rb := NewReorderBuffer(9, 100)
	for _, s := range []*Segment{seg(0, 0, "abc"), seg(3, 10, "def"), seg(6, 20, "ghi")} {
		if _, err := rb.Push(s); err != nil {
			t.Fatal(err)
		}
	}
	if !rb.Complete() {
		t.Fatal("expected complete")
	}
	out, err := rb.Reassemble()
	if err != nil || string(out) != "abcdefghi" {
		t.Fatalf("reassemble = %q, %v", out, err)
	}
}

func TestOutOfOrderReassembly(t *testing.T) {
	rb := NewReorderBuffer(9, 100)
	// Arrive out of order: 6, 0, 3.
	r1, _ := rb.Push(seg(6, 0, "ghi"))
	if len(r1.Committed) != 0 {
		t.Fatal("nothing contiguous should be released yet")
	}
	if r2, _ := rb.Push(seg(0, 1, "abc")); len(r2.Committed) != 1 {
		t.Fatalf("first segment released, got %d", len(r2.Committed))
	}
	r3, _ := rb.Push(seg(3, 2, "def"))
	if len(r3.Committed) != 2 {
		t.Fatalf("hole fill should release two, got %d", len(r3.Committed))
	}
	out, err := rb.Reassemble()
	if err != nil || string(out) != "abcdefghi" {
		t.Fatalf("reassemble = %q, %v", out, err)
	}
}

func TestDuplicateAcceptedOnce(t *testing.T) {
	rb := NewReorderBuffer(6, 100)
	first, _ := rb.Push(seg(0, 0, "abc"))
	dup, _ := rb.Push(seg(0, 5, "abc")) // retransmit of identical segment
	if !dup.Duplicate {
		t.Fatal("identical retransmit must be flagged duplicate")
	}
	if _, err := rb.Push(seg(3, 9, "def")); err != nil {
		t.Fatal(err)
	}
	out, _ := rb.Reassemble()
	if string(out) != "abcdef" || len(rb.released) != 2 {
		t.Fatalf("duplicate leaked into output: %q released=%d", out, len(rb.released))
	}
	if len(first.Committed) != 1 {
		t.Fatal("first push should commit once")
	}
}

func TestFirstMissingInterval(t *testing.T) {
	rb := NewReorderBuffer(9, 100)
	_, _ = rb.Push(seg(0, 0, "abc"))
	_, _ = rb.Push(seg(6, 1, "ghi")) // hole at [3,6)
	miss := rb.FirstMissing()
	if miss == nil || miss.Start != 3 || miss.End != 6 {
		t.Fatalf("missing = %+v, want [3,6)", miss)
	}
	if rb.Complete() {
		t.Fatal("must not be complete with a hole")
	}
	if _, err := rb.Reassemble(); fault.AsError(err).Code != fault.CodeMissingSegment {
		t.Fatalf("want missing-segment fault, got %v", err)
	}
}

func TestNoFabricationOnHole(t *testing.T) {
	rb := NewReorderBuffer(9, 100)
	_, _ = rb.Push(seg(0, 0, "abc"))
	_, _ = rb.Push(seg(6, 1, "ghi"))
	if rb.NextOffset() != 3 {
		t.Fatalf("next offset = %d, want 3", rb.NextOffset())
	}
	// Fill the hole via retransmission: output must then be exact.
	_, _ = rb.Push(seg(3, 2, "def"))
	out, err := rb.Reassemble()
	if err != nil || string(out) != "abcdefghi" {
		t.Fatalf("post-retransmit reassembly = %q, %v", out, err)
	}
}

func TestSegmentExceedsObject(t *testing.T) {
	rb := NewReorderBuffer(5, 100)
	_, err := rb.Push(seg(4, 0, "abc"))
	if fault.AsError(err).Code != fault.CodeBadArgument {
		t.Fatalf("want bounds fault, got %v", err)
	}
}

func TestPendingLimit(t *testing.T) {
	rb := NewReorderBuffer(0, 2)
	_, _ = rb.Push(seg(10, 0, "a"))
	_, _ = rb.Push(seg(20, 1, "b"))
	_, err := rb.Push(seg(30, 2, "c"))
	if fault.AsError(err).Code != fault.CodeLimitExceeded {
		t.Fatalf("want limit fault, got %v", err)
	}
}

func TestBandwidthWindowAdapts(t *testing.T) {
	rb := NewReorderBuffer(0, 100)
	// Fast arrivals: 1000 bytes every 1ms => 1 MB/s.
	for i := 0; i < 5; i++ {
		_, _ = rb.Push(seg(uint64(i*1000), uint64(i*1_000_000), string(make([]byte, 1))))
	}
	fast := rb.WindowNanos()
	if fast <= 0 || fast > maxWindowNanos {
		t.Fatalf("fast window out of bounds: %d", fast)
	}
	// Slow arrivals on a fresh buffer: 100 bytes every 100ms => 1 KB/s.
	slow := NewReorderBuffer(0, 100)
	for i := 0; i < 5; i++ {
		_, _ = slow.Push(seg(uint64(i*100), uint64(i*100_000_000), string(make([]byte, 1))))
	}
	if slow.WindowNanos() <= fast {
		t.Fatalf("slow window %d should exceed fast window %d", slow.WindowNanos(), fast)
	}
}

func TestWindowChangeKeepsCommitted(t *testing.T) {
	rb := NewReorderBuffer(6, 100)
	_, _ = rb.Push(seg(0, 0, "abc"))
	committedBefore := len(rb.released)
	// Arrivals at wildly different gaps move the window; committed data stays.
	_, _ = rb.Push(seg(3, 1_000_000, "def"))
	_, _ = rb.Push(seg(4, 500_000_000, "x"))
	out, err := rb.Reassemble()
	if err != nil {
		t.Fatal(err)
	}
	if len(rb.released) < committedBefore || string(out[:3]) != "abc" {
		t.Fatal("window adaptation disturbed committed data")
	}
}
