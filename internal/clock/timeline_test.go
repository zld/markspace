package clock

import (
	"errors"
	"testing"
)

func mustRat(t *testing.T, num, den int64) Rational {
	t.Helper()
	r, err := NewRational(num, den)
	if err != nil {
		t.Fatalf("NewRational(%d,%d): %v", num, den, err)
	}
	return r
}

func TestNewRationalNormalizes(t *testing.T) {
	cases := []struct {
		num, den int64
		want     Rational
	}{
		{2, 4, Rational{1, 2}},
		{-2, -4, Rational{1, 2}},
		{6, -3, Rational{-2, 1}},
		{0, 5, Rational{0, 1}},
	}
	for _, c := range cases {
		got := mustRat(t, c.num, c.den)
		if got != c.want {
			t.Errorf("NewRational(%d,%d)=%v want %v", c.num, c.den, got, c.want)
		}
	}
	if _, err := NewRational(1, 0); err == nil {
		t.Fatal("zero denominator must fail")
	}
}

func TestRescaleExactAndRound(t *testing.T) {
	r, err := RescaleExact(1, 3, 1)
	if err != nil {
		t.Fatal(err)
	}
	if r != (Rational{Num: 1, Den: 3}) {
		t.Errorf("rescale must stay exact: %v", r)
	}
	if got, err := r.RoundInt(); err != nil || got != 0 {
		t.Errorf("round(1/3)=%d,%v want 0", got, err)
	}
	r, err = RescaleExact(2, 3, 1)
	if err != nil {
		t.Fatal(err)
	}
	if r != (Rational{Num: 2, Den: 3}) {
		t.Errorf("rescale = %v", r)
	}
	if got, err := r.RoundInt(); err != nil || got != 1 {
		t.Errorf("RoundInt=%d,%v want 1", got, err)
	}
	if got, err := (Rational{Num: -2, Den: 3}).RoundInt(); err != nil || got != -1 {
		t.Errorf("negative RoundInt=%d,%v want -1", got, err)
	}
	if got, err := (Rational{Num: -4, Den: 3}).FloorInt(); err != nil || got != -2 {
		t.Errorf("FloorInt=%d,%v want -2", got, err)
	}
	if _, err := RescaleExact(1, 0, 1); !errors.Is(err, ErrInvalidTimescale) {
		t.Errorf("want ErrInvalidTimescale, got %v", err)
	}
	if _, err := (Rational{Num: 1, Den: 0}).RoundInt(); err == nil {
		t.Error("zero denominator must be rejected")
	}
}

func TestRationalOverflow(t *testing.T) {
	max := int64(1<<63 - 1)
	min := int64(-1 << 63)
	if _, err := AddInt64(max, 1); !errors.Is(err, ErrOverflow) {
		t.Errorf("AddInt64 overflow: %v", err)
	}
	if _, err := AddInt64(min, -1); !errors.Is(err, ErrOverflow) {
		t.Errorf("AddInt64 underflow: %v", err)
	}
	if _, err := SubInt64(min, 1); !errors.Is(err, ErrOverflow) {
		t.Errorf("SubInt64 underflow: %v", err)
	}
	if _, err := SubInt64(5, min); !errors.Is(err, ErrOverflow) {
		t.Errorf("SubInt64 overflow: %v", err)
	}
	if _, err := NewRational(max, 1); err != nil {
		t.Fatalf("max fraction should fit: %v", err)
	}
	if _, err := RescaleExact(max, 1, 3); !errors.Is(err, ErrOverflow) {
		t.Errorf("rescale overflow should be detected, got %v", err)
	}
	if _, err := (Rational{Num: max, Den: 1}).AddInt(max); !errors.Is(err, ErrOverflow) {
		t.Errorf("rational add overflow should be detected, got %v", err)
	}
}

func TestRationalCompare(t *testing.T) {
	half := mustRat(t, 1, 2)
	third := mustRat(t, 1, 3)
	if half.Cmp(third) != 1 || third.Cmp(half) != -1 || half.Cmp(half) != 0 {
		t.Error("Cmp is inconsistent")
	}
	if CmpInt(0, third) != -1 || CmpInt(1, third) != 1 {
		t.Error("CmpInt is inconsistent")
	}
	sum, err := half.AddInt(2)
	if err != nil || sum != (Rational{Num: 5, Den: 2}) {
		t.Errorf("AddInt = %v, %v", sum, err)
	}
	delta, err := sum.SubInt(3)
	if err != nil || delta != (Rational{Num: -1, Den: 2}) {
		t.Errorf("SubInt = %v, %v", delta, err)
	}
	prod, err := half.Mul(third)
	if err != nil || prod != (Rational{Num: 1, Den: 6}) {
		t.Errorf("Mul = %v, %v", prod, err)
	}
	quot, err := half.Div(third)
	if err != nil || quot != (Rational{Num: 3, Den: 2}) {
		t.Errorf("Div = %v, %v", quot, err)
	}
}

func TestTimelineNoEdits(t *testing.T) {
	tl := Timeline{TrackID: 1, MovieTimescale: 1000, TrackTimescale: 30000}
	if err := tl.Validate(); err != nil {
		t.Fatal(err)
	}
	program, err := tl.MediaToProgram(1500)
	if err != nil {
		t.Fatal(err)
	}
	if program != (Rational{Num: 50, Den: 1}) {
		t.Errorf("media->program = %v, want 50", program)
	}
	if _, err := tl.ProgramToMedia(program); !errors.Is(err, ErrEmptyEdits) {
		t.Errorf("want ErrEmptyEdits, got %v", err)
	}
	if err := (Timeline{}).Validate(); !errors.Is(err, ErrInvalidTimescale) {
		t.Errorf("want ErrInvalidTimescale, got %v", err)
	}
}

func TestTimelineEditsWithEmptyAndNonZeroStart(t *testing.T) {
	// Program timeline: [0,500) empty, [500,10000) maps media [1000,286000).
	tl := Timeline{
		TrackID:        1,
		MovieTimescale: 1000,
		TrackTimescale: 30000,
		Edits: []EditSegment{
			{DurationMovieTicks: 500, MediaTimeTicks: -1, RateNum: 1, RateDen: 1},
			{DurationMovieTicks: 9500, MediaTimeTicks: 1000, RateNum: 1, RateDen: 1},
		},
	}
	if err := tl.Validate(); err != nil {
		t.Fatal(err)
	}
	total, err := tl.ProgramDuration()
	if err != nil || total != 10000 {
		t.Fatalf("ProgramDuration=%d,%v want 10000", total, err)
	}
	// Empty segment boundaries are preserved.
	if _, err := tl.ProgramToMedia(mustRat(t, 100, 1)); !errors.Is(err, ErrEmptySegment) {
		t.Errorf("empty segment: got %v", err)
	}
	media, err := tl.ProgramToMedia(mustRat(t, 500, 1))
	if err != nil {
		t.Fatal(err)
	}
	if media != (Rational{Num: 1000, Den: 1}) {
		t.Errorf("program 500 -> media %v want 1000", media)
	}
	// Round trip within one track tick for the whole active range.
	tick := mustRat(t, 1000, 30000) // one track tick in movie ticks
	for program := int64(500); program < 10000; program++ {
		p := mustRat(t, program, 1)
		back, err := tl.RoundTrip(p)
		if err != nil {
			t.Fatalf("roundtrip at %d: %v", program, err)
		}
		d, err := back.SubInt(program)
		if err != nil {
			t.Fatal(err)
		}
		abs := d
		if abs.Num < 0 {
			abs.Num = -abs.Num
		}
		if abs.Cmp(tick) > 0 {
			t.Fatalf("roundtrip error %v at %d exceeds one tick %v", d, program, tick)
		}
	}
	// Media time before the edit start is out of range, not clamped.
	if _, err := tl.MediaToProgram(0); !errors.Is(err, ErrOutOfRange) {
		t.Errorf("media 0: got %v", err)
	}
	if _, err := tl.MediaToProgram(286000); !errors.Is(err, ErrOutOfRange) {
		t.Errorf("media end is exclusive, got %v", err)
	}
	if _, err := tl.ProgramToMedia(mustRat(t, 10000, 1)); !errors.Is(err, ErrOutOfRange) {
		t.Errorf("program end is exclusive, got %v", err)
	}
}

func TestTimelineRateValidation(t *testing.T) {
	tl := Timeline{
		TrackID:        2,
		MovieTimescale: 1000,
		TrackTimescale: 1000,
		Edits:          []EditSegment{{DurationMovieTicks: 10, MediaTimeTicks: 0, RateNum: 1, RateDen: 2}},
	}
	if err := tl.Validate(); !errors.Is(err, ErrUnsupportedRate) {
		t.Errorf("want ErrUnsupportedRate, got %v", err)
	}
	tl.Edits[0].RateNum, tl.Edits[0].RateDen = 0, 0
	if err := tl.Validate(); err != nil {
		t.Errorf("zero rate means default 1: %v", err)
	}
}

func TestTimelineDurationOverflow(t *testing.T) {
	max := int64(1<<63 - 1)
	tl := Timeline{
		TrackID:        3,
		MovieTimescale: 1000,
		TrackTimescale: 1000,
		Edits: []EditSegment{
			{DurationMovieTicks: max, MediaTimeTicks: 0},
			{DurationMovieTicks: 1, MediaTimeTicks: 0},
		},
	}
	_, err := tl.ProgramDuration()
	if !errors.Is(err, ErrOverflow) {
		t.Fatalf("want overflow, got %v", err)
	}
	track, _, stage, ok := Fields(err)
	if !ok || track != 3 || stage != StageTimeline {
		t.Fatalf("error fields track=%d stage=%s ok=%v", track, stage, ok)
	}
}

func TestErrorModel(t *testing.T) {
	base := errors.New("boom")
	err := Wrap(7, 1234, StageParse, "stco", base)
	if !errors.Is(err, base) {
		t.Fatal("Wrap must preserve cause")
	}
	var target *Error
	if !errors.As(err, &target) {
		t.Fatal("Wrap must return *Error")
	}
	if target.TrackID != 7 || target.Offset != 1234 || target.Stage != StageParse {
		t.Fatalf("fields = %+v", target)
	}
	moved := WithOffset(err, 99)
	if _, offset, _, _ := Fields(moved); offset != 1234 {
		t.Errorf("WithOffset must not overwrite existing offset, got %d", offset)
	}
	if plain := WithOffset(base, 55); plain == nil {
		t.Fatal("WithOffset must wrap plain errors")
	} else if _, offset, _, ok := Fields(plain); !ok || offset != 55 {
		t.Errorf("plain wrap offset = %d ok=%v", offset, ok)
	}
	if _, _, _, ok := Fields(base); ok {
		t.Error("plain error must not report locatable fields")
	}
}
