package clock

import "testing"

func TestToNanosBasicRates(t *testing.T) {
	cases := []struct {
		name  string
		clock Clock
		ticks int64
		want  int64
	}{
		{"millis origin", Clock{RateHz: RateMillis}, 0, 0},
		{"millis one", Clock{RateHz: RateMillis}, 1, 1_000_000},
		{"rtp 90k one", Clock{RateHz: RateRTP90k}, 1, 11111}, // rounded 1e9/9e4
		{"rtp 90k 90 ticks", Clock{RateHz: RateRTP90k}, 90, 1_000_000},
		{"with epoch", Clock{RateHz: RateMillis, Epoch: 5}, 7, 2_000_000},
		{"zero rate", Clock{RateHz: 0}, 123, 0},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := tc.clock.ToNanos(tc.ticks); got != tc.want {
				t.Fatalf("ToNanos(%d) = %d, want %d", tc.ticks, got, tc.want)
			}
		})
	}
}

func TestRoundTrip(t *testing.T) {
	c := Clock{RateHz: RateRTP90k, Epoch: 42}
	for _, ticks := range []int64{0, 1, 90, 90000, 1234567} {
		nanos := c.ToNanos(ticks)
		back := c.FromNanos(nanos)
		if back != ticks {
			t.Fatalf("round trip ticks %d -> %d ns -> %d", ticks, nanos, back)
		}
	}
}

func TestScaleNanos(t *testing.T) {
	if got := ScaleNanos(1000, RateMillis); got != 1_000_000_000 {
		t.Fatalf("ScaleNanos millis = %d", got)
	}
	if got := ScaleNanos(90000, RateRTP90k); got != 1_000_000_000 {
		t.Fatalf("ScaleNanos rtp = %d", got)
	}
}

func TestNoOverflowOnLargeInput(t *testing.T) {
	// Values near int64 limits must not wrap to a negative result.
	c := Clock{RateHz: 1}
	got := c.ToNanos(1 << 40)
	if got <= 0 {
		t.Fatalf("expected positive scaled value, got %d", got)
	}
	// Negative ticks relative to epoch stay negative.
	c2 := Clock{RateHz: RateMillis, Epoch: 10}
	if got := c2.ToNanos(5); got != -5_000_000 {
		t.Fatalf("negative relative time = %d", got)
	}
}
