package clock

import (
	"testing"

	"mediapipeline/internal/model"
)

func TestFromTicks(t *testing.T) {
	if got := FromTicks(1, 1000); got != 1_000_000 {
		t.Fatalf("1 tick @1000 = %d ns, want 1ms", got)
	}
	if got := FromTicks(30, 90000); got != 333333 {
		t.Fatalf("30 ticks @90kHz = %d ns, want 333333", got)
	}
	if got := FromTicks(5, 0); got != 0 {
		t.Fatalf("zero timescale = %d, want 0", got)
	}
	if ToTicks(1_000_000, 1000) != 1 {
		t.Fatal("round trip ticks failed")
	}
}

func TestUnwrapperMonotonic(t *testing.T) {
	u := &Unwrapper{}
	seq := []uint32{1000, 1040, 1080, 1080, 1120}
	want := []uint64{1000, 1040, 1080, 1080, 1120}
	for i, raw := range seq {
		got, err := u.Expand(raw)
		if err != nil {
			t.Fatalf("Expand(%d): %v", raw, err)
		}
		if got != want[i] {
			t.Fatalf("Expand(%d) = %d, want %d", raw, got, want[i])
		}
	}
}

func TestUnwrapperWrap(t *testing.T) {
	u := &Unwrapper{}
	cases := []struct {
		raw  uint32
		want uint64
	}{
		{0xfffffff0, 0xfffffff0},
		{0x00000010, 0x100000010}, // valid upward wrap, jump of 32
		{0x00000050, 0x100000050},
	}
	for _, c := range cases {
		got, err := u.Expand(c.raw)
		if err != nil {
			t.Fatalf("Expand(%#x): %v", c.raw, err)
		}
		if got != c.want {
			t.Fatalf("Expand(%#x) = %#x, want %#x", c.raw, got, c.want)
		}
	}
}

func TestUnwrapperBrokenContinuity(t *testing.T) {
	u := &Unwrapper{}
	if _, err := u.Expand(1000); err != nil {
		t.Fatal(err)
	}
	// A backward jump reaching half the range cannot be a valid wrap.
	var base uint32 = 1000
	raw := base - uint32(halfRange32)
	_, err := u.Expand(raw)
	if err == nil || err.Code != model.CodeTimestampWrapBroken {
		t.Fatalf("want %s, got %v", model.CodeTimestampWrapBroken, err)
	}
}

func TestUnwrapperForwardBroken(t *testing.T) {
	u := &Unwrapper{}
	if _, err := u.Expand(1000); err != nil {
		t.Fatal(err)
	}
	// A forward jump reaching half the range means the sender wrapped
	// without us seeing the edge, so continuity cannot be established.
	var base uint32 = 1000
	raw := base + uint32(halfRange32)
	_, err := u.Expand(raw)
	if err == nil || err.Code != model.CodeTimestampWrapBroken {
		t.Fatalf("want %s, got %v", model.CodeTimestampWrapBroken, err)
	}
}

func TestRTPToNS(t *testing.T) {
	if got := RTPToNS(90, 90000); got != 1_000_000 {
		t.Fatalf("90 ticks @90kHz = %d ns, want 1ms", got)
	}
}

func TestSharedCutpoints(t *testing.T) {
	c := NewClock(0, 3, 2_000_000)
	if len(c.Cutpoints) != 3 || c.Cutpoints[2].At != 4_000_000 {
		t.Fatalf("cutpoints = %+v", c.Cutpoints)
	}
	if c.Map(500) != 500 {
		t.Fatal("Map failed")
	}
}
