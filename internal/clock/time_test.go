package clock

import (
	"math"
	"testing"

	"continuity/internal/fault"
)

func TestNewNormalizesAndRejectsZeroDen(t *testing.T) {
	r, err := New(6, -4)
	if err != nil {
		t.Fatal(err)
	}
	if r.Num() != -3 || r.Den() != 2 {
		t.Fatalf("normalize sign failed: %v", r)
	}
	z, err := New(0, -7)
	if err != nil || z.Num() != 0 || z.Den() != 1 {
		t.Fatalf("zero normalization failed: %v %v", z, err)
	}
	if _, err := New(1, 0); err == nil || fault.CodeOf(err) != fault.CodeArg {
		t.Fatalf("zero denominator must be rejected, got %v", err)
	}
}

func TestFromTrack(t *testing.T) {
	r, err := FromTrack(44100, 44100)
	if err != nil || !r.Equal(MustNew(1, 1)) {
		t.Fatalf("one second conversion failed: %v", r)
	}
	if _, err := FromTrack(1, 0); fault.CodeOf(err) != fault.CodeBadContainer {
		t.Fatalf("zero timescale expected bad_container, got %v", err)
	}
	if _, err := FromTrack(uint64(math.MaxInt64)+1, 1); fault.CodeOf(err) != fault.CodeOverflow {
		t.Fatal("huge ticks must overflow")
	}
}

func TestArithmetic(t *testing.T) {
	a := MustNew(1, 3)
	b := MustNew(1, 6)
	s, err := a.Add(b)
	if err != nil || !s.Equal(MustNew(1, 2)) {
		t.Fatalf("add failed: %v", s)
	}
	d, err := a.Sub(b)
	if err != nil || !d.Equal(MustNew(1, 6)) {
		t.Fatalf("sub failed: %v err=%v", d, err)
	}
	sc, err := a.Scale(9)
	if err != nil || !sc.Equal(MustNew(3, 1)) {
		t.Fatalf("scale failed: %v", sc)
	}
}

func TestCmpOrdering(t *testing.T) {
	cases := []struct {
		an, ad, bn, bd int64
		want           int
	}{
		{1, 3, 1, 2, -1},
		{2, 3, 4, 6, 0},
		{5, 4, 1, 1, 1},
		{-1, 3, 1, 3, -1},
		{-2, 3, -1, 3, -1}, // negatives: -0.666 < -0.333
		{math.MaxInt64, 1, math.MaxInt64 - 1, 1, 1},
	}
	for _, c := range cases {
		got := MustNew(c.an, c.ad).Cmp(MustNew(c.bn, c.bd))
		if got != c.want {
			t.Fatalf("Cmp(%d/%d,%d/%d)=%d want %d", c.an, c.ad, c.bn, c.bd, got, c.want)
		}
	}
}

func TestToMasterAndTicks(t *testing.T) {
	// 1/90000 s -> exactly one master tick
	one, err := New(1, int64(MasterTimescale))
	if err != nil {
		t.Fatal(err)
	}
	ticks, err := one.ToMaster()
	if err != nil || ticks != 1 {
		t.Fatalf("master tick failed: %d %v", ticks, err)
	}
	// Rounding: 1.5 ticks at master scale must round to 2.
	half := MustNew(3, int64(MasterTimescale)*2)
	ticks, err = half.ToMaster()
	if err != nil || ticks != 2 {
		t.Fatalf("rounding failed: %d %v", ticks, err)
	}
	// 48 kHz track, one second of media -> 90000 master ticks
	sec, err := FromTrack(48000, 48000)
	if err != nil {
		t.Fatal(err)
	}
	ticks, err = sec.ToMaster()
	if err != nil || ticks != MasterTimescale {
		t.Fatalf("second in master ticks: %d", ticks)
	}
	trunc, err := MustNew(7, 3).ToTicks(1)
	if err != nil || trunc != 2 {
		t.Fatalf("truncation failed: %d", trunc)
	}
}

func TestOverflowRejected(t *testing.T) {
	big := MustNew(math.MaxInt64, 1)
	if _, err := big.Add(big); fault.CodeOf(err) != fault.CodeOverflow {
		t.Fatalf("add overflow expected, got %v", err)
	}
	if _, err := big.Scale(2); fault.CodeOf(err) != fault.CodeOverflow {
		t.Fatalf("scale overflow expected, got %v", err)
	}
	neg := MustNew(math.MinInt64, 1)
	if _, err := neg.ToMaster(); fault.CodeOf(err) != fault.CodeOverflow {
		t.Fatalf("negative master time expected overflow, got %v", err)
	}
}

func TestStringAndFloor(t *testing.T) {
	if MustNew(3, 1).String() != "3" {
		t.Fatal("integer string wrong")
	}
	if MustNew(-7, 2).String() != "-7/2" {
		t.Fatal("fraction string wrong")
	}
	if MustNew(-7, 2).Floor() != -4 || MustNew(7, 2).Floor() != 3 {
		t.Fatal("floor wrong")
	}
}
