package clock

import (
	"errors"
	"testing"

	"mediacross/internal/report"
)

func TestRationalNormalises(t *testing.T) {
	r := MustRational(6, -8)
	if r.Num != -3 || r.Den != 4 {
		t.Fatalf("MustRational(6,-8) = %v", r)
	}
	if _, err := NewRational(1, 0); err == nil {
		t.Fatal("zero denominator must fail")
	} else if report.AsFault(err).Class != report.ClassInvalidTimestamp {
		t.Fatalf("class = %v", report.AsFault(err).Class)
	}
}

func TestRationalArithmeticIsExact(t *testing.T) {
	a := MustRational(1, 3)
	b := MustRational(1, 6)
	sum, err := a.Add(b)
	if err != nil {
		t.Fatal(err)
	}
	if sum != MustRational(1, 2) {
		t.Fatalf("1/3+1/6 = %v", sum)
	}
	if sum.Cmp(MustRational(1, 2)) != 0 || sum.Cmp(MustRational(2, 4)) != 0 {
		t.Fatal("comparison must be exact")
	}
	diff, _ := a.Sub(b)
	if diff != MustRational(1, 6) {
		t.Fatalf("1/3-1/6 = %v", diff)
	}
}

func TestRescaleRoundingAndExactness(t *testing.T) {
	// 1001/30000 s at 90000 Hz = 3003 ticks exactly.
	step := MustRational(1001, 30000)
	got, err := step.RescaleExact(90000)
	if err != nil || got != 3003 {
		t.Fatalf("RescaleExact = %d, %v", got, err)
	}
	if _, err := MustRational(1, 7).RescaleExact(90000); !errors.Is(err, ErrInexact) {
		t.Fatalf("expected ErrInexact, got %v", err)
	}
	// 1/2 tick rounds away from zero.
	if v, _ := MustRational(1, 2).RescaleRounded(1); v != 1 {
		t.Fatalf("half rounded to %d, want 1", v)
	}
	if v, _ := MustRational(-1, 2).RescaleRounded(1); v != -1 {
		t.Fatalf("negative half rounded to %d, want -1", v)
	}
}

func TestMicrosRounded(t *testing.T) {
	// NTSC frame duration 1001/30000 s = 33366.6... us rounds to 33367.
	if v, err := MustRational(1001, 30000).MicrosRounded(); err != nil || v != 33367 {
		t.Fatalf("MicrosRounded = %d, %v", v, err)
	}
}

func TestCommonScale(t *testing.T) {
	got, err := CommonScale([]uint32{90000, 48000, 1000})
	if err != nil {
		t.Fatal(err)
	}
	if got != 720000 {
		t.Fatalf("CommonScale = %d, want 720000", got)
	}
	if _, err := CommonScale(nil); err == nil {
		t.Fatal("empty scales must fail")
	}
	if _, err := CommonScale([]uint32{70000, 90000}); err != nil {
		t.Fatalf("non-dividing scales should still work: %v", err)
	}
}

func TestTimestampSingleConversion(t *testing.T) {
	// 90 kHz input, output at 48 kHz.
	ts, err := NewTimestamp(9001, 90000)
	if err != nil {
		t.Fatal(err)
	}
	out, err := ts.WithOutputScale(48000)
	if err != nil {
		t.Fatal(err)
	}
	// 9001/90000 s at 48 kHz = 4800.533... -> 4801.
	if out.OutTicks() != 4801 {
		t.Fatalf("OutTicks = %d, want 4801", out.OutTicks())
	}
	if ts.OutTicks() != 9001 {
		t.Fatalf("original timestamp mutated: %d", ts.OutTicks())
	}
	if out.Raw() != 9001 || out.Scale() != 90000 {
		t.Fatalf("provenance lost: raw=%d scale=%d", out.Raw(), out.Scale())
	}
}

func TestTimestampCorrection(t *testing.T) {
	ts, _ := NewTimestamp(1000, 1000)
	shifted, err := ts.WithCorrection(MustRational(5, 1), 1000)
	if err != nil {
		t.Fatal(err)
	}
	if shifted.OutTicks() != 6000 {
		t.Fatalf("corrected OutTicks = %d, want 6000", shifted.OutTicks())
	}
	if shifted.Correction() != MustRational(5, 1) {
		t.Fatalf("correction not recorded: %v", shifted.Correction())
	}
	if ts.OutTicks() != 1000 {
		t.Fatal("correction leaked into original")
	}
	if shifted.Raw() != 1000 || shifted.Fixed() != 1000 {
		t.Fatal("correction must not rewrite raw/fixed provenance")
	}
}

func TestTimestampRejectsNegative(t *testing.T) {
	if _, err := NewTimestamp(-1, 90000); err == nil {
		t.Fatal("negative raw must fail")
	} else if report.AsFault(err).Class != report.ClassInvalidTimestamp {
		t.Fatalf("class = %v", report.AsFault(err).Class)
	}
	if _, err := NewTimestamp(0, 0); err == nil {
		t.Fatal("zero scale must fail")
	}
}

func TestDurationWithinTolerance(t *testing.T) {
	a := MustRational(1000, 30000)
	b := MustRational(1000, 30000)
	near, _ := b.Add(MustRational(1, 4_000_000)) // +0.25 us
	if !DurationWithin(a, near, OneMicrosecond()) {
		t.Fatal("0.25 us is within 1 us")
	}
	if DurationWithin(MustRational(0, 1), MustRational(1, 1000), OneMicrosecond()) {
		t.Fatal("1 ms is not within 1 us")
	}
	// One tick at 30 kHz is 33.3 us, which exceeds the tolerance.
	if DurationWithin(MustRational(1000, 30000), MustRational(1001, 30000), OneMicrosecond()) {
		t.Fatal("one 30 kHz tick is not within 1 us")
	}
}

func TestDurationTo(t *testing.T) {
	a, _ := NewTimestamp(0, 90000)
	b, _ := NewTimestamp(3003, 90000)
	d, err := a.DurationTo(b)
	if err != nil {
		t.Fatal(err)
	}
	if d != MustRational(1001, 30000) {
		t.Fatalf("duration = %v", d)
	}
}
