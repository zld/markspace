package media

import (
	"errors"
	"math"
	"testing"
)

func TestConvertExactScales(t *testing.T) {
	cases := []struct {
		name     string
		ticks    int64
		from, to Rational
		want     int64
	}{
		{"90k to 1k", 90000, Timescale(90000), Timescale(1000), 1000},
		{"1k to 90k", 1000, Timescale(1000), Timescale(90000), 90000},
		{"48k to 1k", 48000, Timescale(48000), Timescale(1000), 1000},
		{"truncate", 1, Timescale(3), Timescale(2), 0},
		{"zero stays zero", 0, Timescale(90000), Timescale(1000), 0},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got, err := Convert(tc.ticks, tc.from, tc.to)
			if err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
			if got != tc.want {
				t.Fatalf("Convert(%d)=%d, want %d", tc.ticks, got, tc.want)
			}
		})
	}
}

func TestConvertOverflow(t *testing.T) {
	// Multiplying max int64 must be reported, not silently wrapped.
	_, err := Convert(math.MaxInt64, Timescale(1), Timescale(2))
	if err == nil || !errors.Is(err, ErrOverflow) {
		t.Fatalf("expected overflow error, got %v", err)
	}
	// Invalid time base.
	if _, err := Convert(1, Rational{Num: 1, Den: 0}, Timescale(2)); err == nil {
		t.Fatal("expected error for zero denominator")
	}
}

func TestConvertRangeHalfOpen(t *testing.T) {
	s, e, err := ConvertRange(0, 90000, Timescale(90000), Timescale(1000))
	if err != nil {
		t.Fatal(err)
	}
	if s != 0 || e != 1000 {
		t.Fatalf("got [%d,%d), want [0,1000)", s, e)
	}
}

func TestAdd64Overflow(t *testing.T) {
	if _, ok := Add64(math.MaxInt64, 1); !ok {
		t.Fatal("expected overflow")
	}
	if v, ok := Add64(math.MaxInt64, -1); ok || v != math.MaxInt64-1 {
		t.Fatalf("normal add broken: %d %v", v, ok)
	}
}

func TestSumDuration(t *testing.T) {
	// Large per-sample durations still sum exactly without float drift.
	vals := make([]uint32, 4)
	for i := range vals {
		vals[i] = math.MaxUint32
	}
	total, err := SumDuration(vals)
	if err != nil || total != 4*int64(math.MaxUint32) {
		t.Fatalf("got %d, %v", total, err)
	}
	total, err = SumDuration([]uint32{10, 20, 30})
	if err != nil || total != 60 {
		t.Fatalf("got %d, %v", total, err)
	}
}

func TestStructuredError(t *testing.T) {
	err := NewErrorAt(StageParse, CodeBadOffset, 7, 4096, "stco beyond mdat")
	me := AsError(err)
	if me == nil || me.Code != CodeBadOffset || me.TrackID != 7 || me.Offset != 4096 || me.Stage != StageParse {
		t.Fatalf("metadata lost: %+v", me)
	}
	if !errors.Is(err, err) {
		t.Fatal("identity Is failed")
	}
	wrapped := Wrap(StageVerify, CodeDigestMismatch, 0, 12, err)
	if got := AsError(wrapped); got.Code != CodeDigestMismatch {
		t.Fatalf("wrap code wrong: %s", got.Code)
	}
	if AsError(errors.New("plain")) != nil {
		t.Fatal("AsError should return nil for non-media errors")
	}
}

func TestByteRange(t *testing.T) {
	r := ByteRange{Start: 10, End: 20}
	if n, bad := r.Len(); bad || n != 10 {
		t.Fatalf("len=%d bad=%v", n, bad)
	}
	if !r.Contains(10) || r.Contains(20) || r.Contains(9) {
		t.Fatal("half-open containment broken")
	}
	if _, bad := (ByteRange{Start: 20, End: 10}).Len(); !bad {
		t.Fatal("inverted range not flagged")
	}
}
