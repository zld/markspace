package clock

import "testing"

func TestScaleToNanos(t *testing.T) {
	cases := []struct {
		units     int64
		timescale uint32
		want      int64
	}{
		{2000, 1000, 2_000_000_000},
		{1, 90000, 11111}, // rounded half-away-from-zero
		{45000, 90000, 500_000_000},
		{0, 48000, 0},
	}
	for _, tc := range cases {
		got, err := ScaleToNanos(tc.units, tc.timescale)
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if got != tc.want {
			t.Fatalf("ScaleToNanos(%d,%d)=%d want %d", tc.units, tc.timescale, got, tc.want)
		}
	}
	if _, err := ScaleToNanos(1, 0); err != ErrInvalidTimescale {
		t.Fatalf("want ErrInvalidTimescale, got %v", err)
	}
}

func TestConversions(t *testing.T) {
	if SecondsToNanos(2.5) != 2_500_000_000 {
		t.Fatal("SecondsToNanos mismatch")
	}
	if NanosToMillis(2_500_000) != 2 {
		t.Fatal("NanosToMillis mismatch")
	}
	if NanosToMillisFloat(1_500_000) != 1.5 {
		t.Fatal("NanosToMillisFloat mismatch")
	}
	if Abs(-7) != 7 || Abs(7) != 7 {
		t.Fatal("Abs mismatch")
	}
}
