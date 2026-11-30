package rtp

import (
	"testing"

	"mediasync/internal/clock"
	"mediasync/internal/mserr"
)

func TestUnwrapMonotonic(t *testing.T) {
	u := NewTimestampUnwrapper("audio:64k")
	var prev int64 = -1
	for i := 0; i < 100; i++ {
		v, err := u.Unwrap(uint32(i * 960))
		if err != nil {
			t.Fatal(err)
		}
		if v <= prev {
			t.Fatalf("not monotonic at %d: %d <= %d", i, v, prev)
		}
		prev = v
	}
}

func TestUnwrapAcrossWrap(t *testing.T) {
	u := NewTimestampUnwrapper("audio:64k")
	start := uint32(0xfffff000)
	if _, err := u.Unwrap(start); err != nil {
		t.Fatal(err)
	}
	// 0x1000 units forward crosses 0xffffffff -> 0x00000000.
	v, err := u.Unwrap(start + 0x1000)
	if err != nil {
		t.Fatalf("wrap should not error: %v", err)
	}
	if v != int64(start)+0x1000 {
		t.Fatalf("extended=%d want %d", v, int64(start)+0x1000)
	}
	// Continue forward a little.
	v2, err := u.Unwrap(start + 0x1000 + 960)
	if err != nil {
		t.Fatal(err)
	}
	if v2 != v+960 {
		t.Fatalf("after wrap extended=%d want %d", v2, v+960)
	}
}

func TestUnwrapReordering(t *testing.T) {
	u := NewTimestampUnwrapper("v")
	if _, err := u.Unwrap(10000); err != nil {
		t.Fatal(err)
	}
	// A small backwards step (one packet earlier) is a reorder, not a reset.
	if _, err := u.Unwrap(9000); err != nil {
		t.Fatalf("reorder should be accepted: %v", err)
	}
}

func TestUnwrapRejectsReset(t *testing.T) {
	u := NewTimestampUnwrapper("v")
	if _, err := u.Unwrap(0x80000000); err != nil {
		t.Fatal(err)
	}
	// Jump far backwards: only explicable as a reset.
	_, err := u.Unwrap(0)
	if !mserr.HasCode(err, mserr.InvalidTime) {
		t.Fatalf("expected InvalidTime, got %v", err)
	}
}

func TestOffset(t *testing.T) {
	u := NewTimestampUnwrapper("audio")
	start, _ := u.Unwrap(48000)
	v, _ := u.Unwrap(48000 * 2)
	off, err := u.Offset(clock.Canonical, 48000, v)
	if err != nil {
		t.Fatal(err)
	}
	// One second of 48 kHz media is 90000 canonical ticks.
	if off != 90000 {
		t.Fatalf("offset=%d want 90000", off)
	}
	_ = start
}
