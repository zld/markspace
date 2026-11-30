package clock

import (
	"math"
	"testing"

	"rtpregress/internal/fault"
)

func TestToNanos(t *testing.T) {
	tb := Timebase{Num: 1, Den: 90000}
	ns, err := tb.ToNanos(90000, "test", "")
	if err != nil || ns != 1e9 {
		t.Fatalf("90000 ticks @1/90000 = %d ns, err=%v", ns, err)
	}
}

func TestConvertKeepsRational(t *testing.T) {
	src := Timebase{Num: 1, Den: 90000}
	dst := Timebase{Num: 1, Den: 1000}
	out, err := src.Convert(90000, dst, "test", "")
	if err != nil || out != 1000 {
		t.Fatalf("convert = %d, err=%v", out, err)
	}
}

func TestOverflowRejected(t *testing.T) {
	tb := Timebase{Num: 1, Den: 1}
	_, err := tb.ToNanos(math.MaxUint64, "test", "")
	fe, ok := err.(*fault.Error)
	if !ok || fe.Code != fault.CodeTimebase {
		t.Fatalf("expected timebase overflow fault, got %v", err)
	}
	_, err = tb.Convert(math.MaxUint64, Timebase{Num: 1, Den: 3}, "test", "")
	if fe, ok = err.(*fault.Error); !ok || fe.Code != fault.CodeTimebase {
		t.Fatalf("expected convert overflow fault, got %v", err)
	}
}

func TestZeroTimebaseRejected(t *testing.T) {
	if _, err := (Timebase{Num: 0, Den: 1}).ToNanos(1, "test", ""); err == nil {
		t.Fatal("zero numerator must be rejected")
	}
	if _, err := (Timebase{Num: 1, Den: 0}).ToNanos(1, "test", ""); err == nil {
		t.Fatal("zero denominator must be rejected")
	}
}
