package clock

import (
	"math"
	"testing"
)

func TestRescaleExact(t *testing.T) {
	cases := []struct {
		v        Ticks
		from, to Scale
		want     Ticks
		wantErr  MicroTicks
	}{
		{0, 90000, 1000, 0, 0},
		{90000, 90000, 1000, 1000, 0},
		{1, 1000, 1000, 1, 0},
		{44100, 44100, 1000, 1000, 0},
		{5, 30, 30, 5, 0},
	}
	for _, tc := range cases {
		got, errMicro, err := Rescale(tc.v, tc.from, tc.to)
		if err != nil {
			t.Fatalf("Rescale(%d,%d,%d): %v", tc.v, tc.from, tc.to, err)
		}
		if got != tc.want || errMicro != tc.wantErr {
			t.Fatalf("Rescale(%d,%d,%d) = (%d,%d), want (%d,%d)",
				tc.v, tc.from, tc.to, got, errMicro, tc.want, tc.wantErr)
		}
	}
}

func TestRescaleFloors(t *testing.T) {
	// 1 tick at 30fps is 33.333...ms -> 33 ticks at 1000Hz, error 333333
	got, errMicro, err := Rescale(1, 30, 1000)
	if err != nil {
		t.Fatal(err)
	}
	if got != 33 {
		t.Fatalf("got %d, want 33", got)
	}
	if errMicro != 333333 {
		t.Fatalf("error %d, want 333333", errMicro)
	}
	// Negative value must floor downward: -1/30s -> -34ms.
	neg, negErr, err := Rescale(-1, 30, 1000)
	if err != nil {
		t.Fatal(err)
	}
	if neg != -34 {
		t.Fatalf("negative floor: got %d, want -34", neg)
	}
	if negErr != 666666 {
		t.Fatalf("negative error: got %d, want 666666", negErr)
	}
}

func TestRescaleErrorBelowOneTick(t *testing.T) {
	for from := Scale(1); from < 2000; from++ {
		for _, to := range []Scale{30000, 90000, 1000, 48000} {
			conv, err := NewConverter(from, to)
			if err != nil {
				t.Fatal(err)
			}
			for v := Ticks(0); v < 4000; v++ {
				conv.Convert(v)
			}
			if !conv.WithinOneTick() {
				t.Fatalf("from=%d to=%d max=%d", from, to, conv.MaxAlignmentError())
			}
		}
	}
}

func TestRescaleRejectsBadScales(t *testing.T) {
	if _, _, err := Rescale(1, 0, 1); err == nil {
		t.Fatal("expected zero scale error")
	}
	if _, _, err := Rescale(1, 1, Scale(MaxScale)+1); err == nil {
		t.Fatal("expected oversize scale error")
	}
}

func TestRescaleOverflow(t *testing.T) {
	_, _, err := Rescale(math.MaxInt64, 1, MaxScale)
	if err == nil {
		t.Fatal("expected overflow error")
	}
}

func TestDurationSeconds(t *testing.T) {
	d := Duration{Value: 90000, Scale: 90000}
	if math.Abs(d.Seconds()-1.0) > 1e-9 {
		t.Fatalf("Seconds()=%v", d.Seconds())
	}
	if (Duration{Scale: 0}).Seconds() != 0 {
		t.Fatal("zero scale must report 0")
	}
}
