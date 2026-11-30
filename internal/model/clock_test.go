package model

import (
	"errors"
	"testing"
)

func TestRescaleExactAndRounded(t *testing.T) {
	cases := []struct {
		name                   string
		value                  int64
		src, dst               uint32
		want                   int64
	}{
		{"same timescale", 1000, 90000, 90000, 1000},
		{"90k to 48k exact", 3000, 90000, 48000, 1600},
		{"90k to 48k rounded up", 1, 90000, 48000, 1}, // 0.533 -> 1
		{"half rounds up", 1, 2, 1, 1},
		{"negative offset", -3000, 90000, 48000, -1600},
		{"negative rounded", -1, 90000, 48000, -1},
		{"zero stays zero", 0, 44100, 48000, 0},
		{"large but in range", 1 << 40, 1000, 1000, 1 << 40},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got, err := Rescale(tc.value, tc.src, tc.dst)
			if err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
			if got != tc.want {
				t.Fatalf("Rescale(%d,%d,%d)=%d want %d", tc.value, tc.src, tc.dst, got, tc.want)
			}
		})
	}
}

func TestRescaleOverflow(t *testing.T) {
	if _, err := Rescale(1<<62, 1, 1000000); err == nil || AsFault(err).Code != CodeTimescaleOverflow {
		t.Fatalf("expected overflow fault, got %v", err)
	}
	if _, err := Rescale(1, 0, 1000); err == nil || AsFault(err).Code != CodeTimescaleOverflow {
		t.Fatalf("expected zero-timescale fault, got %v", err)
	}
	if _, err := RescaleUint(1<<63, 1, 2); err == nil {
		t.Fatal("expected uint64 overflow")
	}
}

func TestRescaleDurationNonZeroClamp(t *testing.T) {
	out, err := RescaleDuration(1, 1_000_000_000, 1)
	if err != nil || out != 1 {
		t.Fatalf("non-zero duration must clamp to 1 tick, got %d err %v", out, err)
	}
	out, err = RescaleDuration(0, 1000, 1000)
	if err != nil || out != 0 {
		t.Fatalf("zero duration stays zero, got %d", out)
	}
}

func TestRescaleNoFloatDrift(t *testing.T) {
	// Repeated round trips across mismatched timescales must stay bounded:
	// every individual conversion is an exact rational, so the error of a
	// single rescale is at most one destination tick.
	for _, v := range []int64{0, 1, 7, 333, 4096, 123456789} {
		out, err := Rescale(v, 90000, 44100)
		if err != nil {
			t.Fatal(err)
		}
		back, err := Rescale(out, 44100, 90000)
		if err != nil {
			t.Fatal(err)
		}
		diff := back - v
		if diff < 0 {
			diff = -diff
		}
		if diff > 1 {
			t.Fatalf("round-trip drift %d for value %d", diff, v)
		}
	}
}

func TestRationalCompare(t *testing.T) {
	if RationalCompare(1, 3, 2, 6) != 0 {
		t.Fatal("1/3 != 2/6")
	}
	if RationalCompare(1, 3, 1, 2) >= 0 {
		t.Fatal("1/3 must be less than 1/2")
	}
}

func TestFault(t *testing.T) {
	f := NewFault(CodeTruncatedBox, StageDemux, 42, "box ends at EOF").WithTrack(3)
	if f.Error() == "" || f.Code != CodeTruncatedBox || f.Offset != 42 || f.TrackID != 3 {
		t.Fatalf("bad fault: %+v", f)
	}
	var err error = f
	if AsFault(err) != f {
		t.Fatal("AsFault should unwrap pointer")
	}
	if AsFault(nil) != nil {
		t.Fatal("nil should map to nil")
	}
	if AsFault(errors.New("plain")) != nil {
		t.Fatal("plain error must not be a Fault")
	}
}
