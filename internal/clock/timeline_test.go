package clock

import (
	"testing"

	"mediakernel/internal/fault"
)

func TestNewTimelineRejectsZero(t *testing.T) {
	if _, err := New(0); err == nil {
		t.Fatal("expected error for zero timescale")
	}
}

func TestNewRatRejectsBadDenominator(t *testing.T) {
	_, err := NewRat(1, 0)
	if fault.AsError(err).Code != fault.CodeBadArgument {
		t.Fatalf("want structured bad-argument fault, got %v", err)
	}
}

func TestSecondsRoundTrip(t *testing.T) {
	tl, _ := New(90000)
	sec, err := tl.ToSeconds(45000)
	if err != nil {
		t.Fatal(err)
	}
	if got := sec.String(); got != "1/2" {
		t.Fatalf("ToSeconds = %s, want 1/2", got)
	}
	ticks, err := tl.FromSeconds(sec)
	if err != nil || ticks != 45000 {
		t.Fatalf("FromSeconds = %d, %v; want 45000", ticks, err)
	}
}

func TestConvertExact(t *testing.T) {
	video, _ := New(90000)
	audio, _ := New(48000)
	// 1 video second -> 48000 audio ticks
	got, err := Convert(90000, video, audio)
	if err != nil || got != 48000 {
		t.Fatalf("Convert = %d, %v", got, err)
	}
}

func TestConvertUnrepresentable(t *testing.T) {
	from, _ := New(3)
	to, _ := New(2)
	_, err := Convert(1, from, to) // 2/3 not integral
	fe := fault.AsError(err)
	if fe == nil || fe.Code != fault.CodeUnrepresentable {
		t.Fatalf("want E_UNREPRESENTABLE_TIME, got %v", err)
	}
}

func TestMulDivOverflow(t *testing.T) {
	_, err := MulDiv(1<<62, 4, 1)
	fe := fault.AsError(err)
	if fe == nil || fe.Code != fault.CodeUnrepresentable {
		t.Fatalf("want overflow fault, got %v", err)
	}
}

func TestMulDivZeroDivisor(t *testing.T) {
	if _, err := MulDiv(1, 1, 0); fault.AsError(err).Code != fault.CodeBadArgument {
		t.Fatalf("want bad argument, got %v", err)
	}
}

func TestRatArithmetic(t *testing.T) {
	a, _ := NewRat(1, 3)
	b, _ := NewRat(1, 6)
	if got := a.Add(b).String(); got != "1/2" {
		t.Fatalf("add = %s", got)
	}
	if got := a.Sub(b).String(); got != "1/6" {
		t.Fatalf("sub = %s", got)
	}
	if got := a.Mul(b).String(); got != "1/18" {
		t.Fatalf("mul = %s", got)
	}
	if a.Cmp(b) <= 0 {
		t.Fatal("1/3 should exceed 1/6")
	}
}
