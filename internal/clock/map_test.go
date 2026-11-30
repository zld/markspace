package clock

import "testing"

func TestExactRationalMapping(t *testing.T) {
	m := Mapper{SampleRate: 48000, TotalFrames: 48000}
	cases := []struct {
		t    Rational
		want int64
	}{
		{Rational{0, 1}, 0},
		{Rational{1, 48000}, 1},
		{Rational{1, 2}, 24000},
		{Rational{100, 48000}, 100},
	}
	for _, c := range cases {
		got, res, err := m.MapTime(c.t)
		if err != nil {
			t.Fatalf("%v: %v", c.t, err)
		}
		if got != c.want {
			t.Fatalf("%v: sample %d, want %d", c.t, got, c.want)
		}
		if res.Num != 0 {
			t.Fatalf("%v: exact mapping must have zero residual, got %v", c.t, res)
		}
	}
}

func TestNearestRoundingWithinHalfSample(t *testing.T) {
	m := Mapper{SampleRate: 10, TotalFrames: 1000}
	// 0.15 s -> 1.5 samples, rounds up to 2, residual exactly 1/2.
	s, res, err := m.MapTime(Rational{15, 100})
	if err != nil || s != 2 {
		t.Fatalf("half-sample rounding: s=%d err=%v", s, err)
	}
	if res.Num != 1 || res.Den != 2 || !WithinHalfSample(res) {
		t.Fatalf("residual must be exactly 1/2, got %v", res)
	}
	// 0.14 s -> 1.4 samples, rounds down to 1, residual 4/10.
	s, res, _ = m.MapTime(Rational{14, 100})
	if s != 1 || !WithinHalfSample(res) {
		t.Fatalf("nearest-down: s=%d res=%v", s, res)
	}
	// Stress: arbitrary fractions within the material bounds must
	// always stay within half a sample. Rate 10, num/den seconds < 100 s.
	for num := uint64(1); num < 1000; num += 7 {
		for _, den := range []uint64{3, 7, 13, 101, 1000} {
			if num*10 >= den*1000 {
				continue // would map outside TotalFrames
			}
			s, res, err := m.MapTime(Rational{num, den})
			if err != nil {
				t.Fatalf("num=%d den=%d: %v", num, den, err)
			}
			if !WithinHalfSample(res) {
				t.Fatalf("num=%d den=%d s=%d residual %v exceeds half sample", num, den, s, res)
			}
		}
	}
}

func TestOutOfRangeReportsFirstEvent(t *testing.T) {
	m := Mapper{SampleRate: 48000, TotalFrames: 100}
	// 10 s maps to sample 480000, beyond the 100-frame material.
	_, err := m.MapEvent("evt-7", 3, 42, Rational{10, 1})
	ce, ok := err.(*Error)
	if !ok || ce.Code != ErrOutOfRange {
		t.Fatalf("want %s, got %v", ErrOutOfRange, err)
	}
	if ce.EventID != "evt-7" || ce.EventSeq != 3 || ce.Offset != 42 {
		t.Fatalf("first failing event identity lost: %+v", ce)
	}
	// Boundary: last valid index is TotalFrames-1; TotalFrames itself fails.
	if _, err := m.MapEvent("edge", 0, 0, Rational{99, 48000}); err != nil {
		t.Fatalf("sample 99 must be valid, got %v", err)
	}
	if _, err := m.MapEvent("edge", 1, 0, Rational{100, 48000}); err == nil {
		t.Fatal("sample 100 must be rejected")
	}
}

func TestBadRationalAndString(t *testing.T) {
	m := Mapper{SampleRate: 48000, TotalFrames: 10}
	if _, _, err := m.MapTime(Rational{1, 0}); err == nil {
		t.Fatal("zero denominator must fail")
	}
	if got := (Rational{2, 4}).String(); got != "1/2" {
		t.Fatalf("reduced String = %q", got)
	}
	if WithinHalfSample(Rational{3, 4}) {
		t.Fatal("3/4 exceeds half sample")
	}
}
