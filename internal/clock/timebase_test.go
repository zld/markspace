package clock

import (
	"testing"

	"relayctl/internal/fault"
)

func TestTicksToNanos(t *testing.T) {
	cases := []struct {
		name  string
		ticks int64
		rate  Rate
		want  string
	}{
		{"90kHz one tick", 1, Rate90kHz, "100000/9ns"},
		{"90kHz 90 ticks", 90, Rate90kHz, "1000000ns"},
		{"48kHz 48 ticks", 48, Rate48kHz, "1000000ns"},
		{"ntsc rate exact", 30000, Rate{Num: 30000, Den: 1001}, "1001000000000ns"},
		{"zero ticks", 0, Rate90kHz, "0ns"},
		{"negative ticks", -90, Rate90kHz, "-1000000ns"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got, err := TicksToNanos(tc.ticks, tc.rate)
			if err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
			if got.String() != tc.want {
				t.Fatalf("got %s, want %s", got.String(), tc.want)
			}
		})
	}
}

func TestTicksToNanosInvalidRate(t *testing.T) {
	if _, err := TicksToNanos(1, Rate{Num: 0, Den: 1}); !fault.Is(err, fault.CodeInvalidTimebase) {
		t.Fatalf("want INVALID_TIMEBASE, got %v", err)
	}
	if _, err := TicksToNanos(1, Rate{Num: 1, Den: 0}); !fault.Is(err, fault.CodeInvalidTimebase) {
		t.Fatalf("want INVALID_TIMEBASE, got %v", err)
	}
}

func TestTicksToNanosOverflow(t *testing.T) {
	// A rate below one tick per second with a huge tick count pushes the
	// nanosecond numerator beyond the int64 range.
	_, err := TicksToNanos(1<<62, Rate{Num: 1, Den: 1_000_000_000})
	if !fault.Is(err, fault.CodeUnconvertibleTS) {
		t.Fatalf("want UNCONVERTIBLE_TIMESTAMP on overflow, got %v", err)
	}
}

func TestFractionArithmetic(t *testing.T) {
	a, _ := TicksToNanos(90, Rate90kHz) // 1ms
	b, _ := TicksToNanos(48, Rate48kHz) // 1ms
	sum, err := a.Add(b)
	if err != nil {
		t.Fatal(err)
	}
	if sum.String() != "2000000ns" {
		t.Fatalf("add = %s", sum.String())
	}
	diff, err := a.Sub(b)
	if err != nil {
		t.Fatal(err)
	}
	if diff.Sign() != 0 {
		t.Fatalf("diff should be zero, got %s", diff.String())
	}
	mul, err := a.Multiply(3, 2)
	if err != nil {
		t.Fatal(err)
	}
	if mul.String() != "1500000ns" {
		t.Fatalf("multiply = %s", mul.String())
	}
	if a.Cmp(b) != 0 || a.Cmp(mul) >= 0 {
		t.Fatal("comparison broken")
	}
}

func TestRoundAndIntegral(t *testing.T) {
	f, _ := TicksToNanos(1, Rate90kHz) // 11111.11... ns
	if f.Round() != 11111 {
		t.Fatalf("round = %d, want 11111", f.Round())
	}
	if _, err := f.Int64(); !fault.Is(err, fault.CodeUnconvertibleTS) {
		t.Fatalf("fractional value must reject Int64, got %v", err)
	}
	g, _ := TicksToNanos(90, Rate90kHz)
	v, err := g.Int64()
	if err != nil || v != 1_000_000 {
		t.Fatalf("integral conversion = %d, %v", v, err)
	}
}
