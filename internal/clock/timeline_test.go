package clock

import (
	"testing"

	"avcheck/internal/fault"
)

func mustTimeline(t *testing.T, ts uint32) Timeline {
	t.Helper()
	tl, err := New(ts, 0)
	if err != nil {
		t.Fatalf("New(%d): %v", ts, err)
	}
	return tl
}

func TestZeroTimescaleRejected(t *testing.T) {
	_, err := New(0, 99)
	if err == nil {
		t.Fatal("expected error for zero timescale")
	}
	if _, ok := fault.ReasonOf(err); !ok {
		t.Fatal("missing fault metadata")
	}
	if off, ok := fault.OffsetOf(err); !ok || off != 99 {
		t.Fatalf("offset = %d, %v", off, ok)
	}
	if r, _ := fault.ReasonOf(err); r != fault.ReasonInvalidTimescale {
		t.Fatalf("reason = %q", r)
	}
}

func TestToNanosExact(t *testing.T) {
	cases := []struct {
		ts    uint32
		ticks int64
		want  int64
	}{
		{1_000_000_000, 1, 1},
		{90_000, 90_000, 1_000_000_000},
		{90_000, 45_000, 500_000_000},
		{48_000, 48_000, 1_000_000_000},
		{44100, 44100, 1_000_000_000},
		{90_000, 0, 0},
	}
	for _, c := range cases {
		got, err := mustTimeline(t, c.ts).ToNanos(c.ticks, 0)
		if err != nil {
			t.Fatalf("ts=%d ticks=%d: %v", c.ts, c.ticks, err)
		}
		if got != c.want {
			t.Fatalf("ts=%d ticks=%d: got %d want %d", c.ts, c.ticks, got, c.want)
		}
	}
}

func TestRoundTripIntegerNanos(t *testing.T) {
	for _, ts := range []uint32{1, 25, 48_000, 44_100, 90_000, 1_000_000_000} {
		tl := mustTimeline(t, ts)
		for _, tick := range []int64{0, 1, 12345, 1_000_000, 4_500_000_000} {
			ns, err := tl.ToNanos(tick, 0)
			if err != nil {
				t.Fatalf("ts=%d tick=%d: %v", ts, tick, err)
			}
			back, err := tl.FromNanos(ns, 0)
			if err != nil {
				t.Fatalf("ts=%d ns=%d: %v", ts, ns, err)
			}
			if back != tick {
				t.Fatalf("ts=%d tick=%d -> ns=%d -> %d", ts, tick, ns, back)
			}
		}
	}
}

func TestNoAccumulatedDrift(t *testing.T) {
	// Convert a large tick count directly rather than summing rounded
	// per-step values, so the result stays the exact rational value.
	tl := mustTimeline(t, 44100)
	const ticks = int64(46464)
	got, err := tl.ToNanos(ticks, 0)
	if err != nil {
		t.Fatal(err)
	}
	// round((46464 * 1e9) / 44100) computed by hand.
	const want = int64(1053605442)
	if got != want {
		t.Fatalf("ToNanos(%d) = %d, want %d", ticks, got, want)
	}
	// Splitting the same interval by subtracting two exact conversions must
	// not change the endpoint.
	start, _ := tl.ToNanos(0, 0)
	end, _ := tl.ToNanos(ticks, 0)
	if end-start != want {
		t.Fatalf("interval = %d", end-start)
	}
}

func TestOverflowRejected(t *testing.T) {
	tl := mustTimeline(t, 2)
	if _, err := tl.ToNanos(1<<62, 5); err == nil {
		t.Fatal("expected overflow error")
	} else if r, _ := fault.ReasonOf(err); r != fault.ReasonLengthOverflow {
		t.Fatalf("reason = %q", r)
	}
	big := mustTimeline(t, 1<<31)
	if _, err := big.FromNanos(1<<62, 5); err == nil {
		t.Fatal("expected overflow error")
	} else if r, _ := fault.ReasonOf(err); r != fault.ReasonLengthOverflow {
		t.Fatalf("reason = %q", r)
	}
}

func TestReduceAndRatios(t *testing.T) {
	if r := Reduce(60000, 48000); r != (Ratio{Num: 5, Den: 4}) {
		t.Fatalf("Reduce = %+v", r)
	}
	if r := ResampleRatio(44100, 48000); r != (Ratio{Num: 160, Den: 147}) {
		t.Fatalf("ResampleRatio = %+v", r)
	}
	if r := Reduce(7, 0); r != (Ratio{1, 1}) {
		t.Fatalf("zero denominator ratio = %+v", r)
	}
	if s := (Ratio{5, 4}).String(); s != "5/4" {
		t.Fatalf("String = %q", s)
	}
	tick, ratio := mustTimeline(t, 90_000).TickNanos()
	if tick != 11111 || ratio != (Ratio{100000, 9}) {
		t.Fatalf("tick = %d ratio = %+v", tick, ratio)
	}
}

func TestExactRoundTrip(t *testing.T) {
	if !mustTimeline(t, 90_000).ExactRoundTrip(90_000) {
		t.Fatal("90000:1 expected exact")
	}
	// 1/44100s is 22675.7...ns; rounding still maps back to the same tick.
	if !mustTimeline(t, 44100).ExactRoundTrip(1) {
		t.Fatal("44100:1 single tick should round trip through rounded ns")
	}
}

func TestZeroTimelineErrors(t *testing.T) {
	var tl Timeline
	if _, err := tl.ToNanos(1, 3); err == nil {
		t.Fatal("expected zero-timescale error")
	} else if r, _ := fault.ReasonOf(err); r != fault.ReasonInvalidTimescale {
		t.Fatalf("reason = %q", r)
	}
}
