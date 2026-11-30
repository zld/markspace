package core

import (
	"errors"
	"math"
	"testing"
)

func TestRationalToNanosBasic(t *testing.T) {
	cases := []struct {
		num, den int64
		ticks    int64
		want     int64
	}{
		{90000, 1, 90000, 1_000_000_000},
		{90000, 1, 4500, 50_000_000},
		{48000, 1, 48000, 1_000_000_000},
		{44100, 1, 44100, 1_000_000_000},
		{44100, 1, 1024, 23_219_955}, // 1024/44100 s = 23.21995465 ms, rounded up
		{1000, 1, 1, 1_000_000},
		{1, 1, 1, 1_000_000_000},
		{90000, 1, 0, 0},
		{90000, 1, -90000, -1_000_000_000},
	}
	for _, c := range cases {
		r, err := NewRational(c.num, c.den)
		if err != nil {
			t.Fatalf("NewRational(%d,%d): %v", c.num, c.den, err)
		}
		got, err := r.ToNanos(c.ticks)
		if err != nil {
			t.Fatalf("ToNanos(%d) at %d/%d: %v", c.ticks, c.num, c.den, err)
		}
		if got != c.want {
			t.Errorf("ToNanos(%d) at %d/%d = %d, want %d", c.ticks, c.num, c.den, got, c.want)
		}
	}
}

func TestRationalReduced(t *testing.T) {
	r, _ := NewRational(48000, 2)
	if got := r.Reduced(); got.Num != 24000 || got.Den != 1 {
		t.Fatalf("Reduced = %v, want 24000/1", got)
	}
	if s := r.Reduced().String(); s != "24000" {
		t.Fatalf("String = %q", s)
	}
	r2, _ := NewRational(44100, 90000)
	if s := r2.Reduced().String(); s != "49/100" {
		t.Fatalf("String = %q, want 49/100", s)
	}
}

func TestRationalRejectsInvalid(t *testing.T) {
	for _, c := range []struct{ num, den int64 }{
		{0, 1}, {-90000, 1}, {90000, 0}, {90000, -1}, {1, math.MaxInt64},
	} {
		if _, err := NewRational(c.num, c.den); CodeOf(err) != CodeTimebaseInvalid {
			t.Errorf("NewRational(%d,%d) code = %q, want %q", c.num, c.den, CodeOf(err), CodeTimebaseInvalid)
		}
	}
}

func TestRationalOverflowIsReported(t *testing.T) {
	r, _ := NewRational(90000, 1)
	if _, err := r.ToNanos(math.MaxInt64); CodeOf(err) != CodeTimeOverflow {
		t.Fatalf("code = %q, want %q", CodeOf(err), CodeTimeOverflow)
	}
	// 3 MHz clock: one tick is 1/3 ms; 2^62 ticks would be ~1.5e12 s.
	big, _ := NewRational(3_000_000, 1)
	if _, err := big.ToNanos(1 << 62); CodeOf(err) != CodeTimeOverflow {
		t.Fatalf("code = %q, want %q", CodeOf(err), CodeTimeOverflow)
	}
}

func TestRationalUnsignedOverflow(t *testing.T) {
	r, _ := NewRational(90000, 1)
	if _, err := r.ToNanosUnsigned(1 << 63); CodeOf(err) != CodeTimeOverflow {
		t.Fatalf("code = %q, want %q", CodeOf(err), CodeTimeOverflow)
	}
	got, err := r.ToNanosUnsigned(90000)
	if err != nil || got != 1_000_000_000 {
		t.Fatalf("got %d, %v", got, err)
	}
}

func TestRationalRoundTripFromNanos(t *testing.T) {
	// A nanosecond instant truncates to the nearest tick at or below it, so
	// the round trip is exact whenever the source value is a whole tick.
	for _, rate := range [][2]int64{{90000, 1}, {48000, 1}, {44100, 1}, {1000, 1}} {
		r, _ := NewRational(rate[0], rate[1])
		for _, ticks := range []int64{0, 1, 1024, 44100, 90000, 123456789} {
			ns, err := r.ToNanos(ticks)
			if err != nil {
				t.Fatalf("%v ToNanos(%d): %v", r, ticks, err)
			}
			back, err := r.FromNanos(ns)
			if err != nil {
				t.Fatalf("%v FromNanos(%d): %v", r, ns, err)
			}
			if back != ticks {
				// One tick is wider than 1 ns below ~1 GHz rates, so allow
				// a one-tick difference from the half-up rounding.
				if back-ticks > 1 || ticks-back > 1 {
					t.Errorf("%v round trip %d -> %d ns -> %d ticks", r, ticks, ns, back)
				}
			}
		}
	}
}

func TestMediaClockOrigin(t *testing.T) {
	c, err := NewMediaClock(90000, 1, 5_000_000_000)
	if err != nil {
		t.Fatal(err)
	}
	ns, err := c.ToNanos(180000)
	if err != nil {
		t.Fatal(err)
	}
	if ns != 7_000_000_000 {
		t.Fatalf("ns = %d, want 7e9", ns)
	}
	if _, err := (MediaClock{}).ToNanos(1); CodeOf(err) != CodeTimebaseInvalid {
		t.Fatalf("invalid clock code = %q", CodeOf(err))
	}
}

func TestMediaClockOriginOverflow(t *testing.T) {
	c, _ := NewMediaClock(90000, 1, math.MaxInt64-1)
	if _, err := c.ToNanos(90000); CodeOf(err) != CodeTimeOverflow {
		t.Fatalf("code = %q, want %q", CodeOf(err), CodeTimeOverflow)
	}
}

func TestSafeAdd(t *testing.T) {
	if _, ok := SafeAdd(math.MaxInt64, 1); ok {
		t.Fatal("expected overflow")
	}
	if _, ok := SafeAdd(math.MinInt64, -1); ok {
		t.Fatal("expected underflow")
	}
	if v, ok := SafeAdd(10, -3); !ok || v != 7 {
		t.Fatalf("SafeAdd(10,-3) = %d,%v", v, ok)
	}
}

func TestErrorsMatchByCode(t *testing.T) {
	err := Wrap(CodeRecordTruncatedHeader, PhaseRecord, errors.New("eof"), "short header").
		WithTrack("v").WithOffset(42)
	if !errors.Is(err, &Error{Code: CodeRecordTruncatedHeader}) {
		t.Fatal("errors.Is should match code")
	}
	if errors.Is(err, &Error{Code: CodeRecordLengthInvalid}) {
		t.Fatal("errors.Is matched wrong code")
	}
	if OffsetOf(err) != 42 {
		t.Fatalf("offset = %d", OffsetOf(err))
	}
	if got := ExitCode(err); got != 2 {
		t.Fatalf("exit code = %d, want 2", got)
	}
	if ExitCode(nil) != 0 {
		t.Fatal("nil error should exit 0")
	}
	if ExitCode(NewError(CodeBoundaryDeviation, PhaseManifest, "x")) != 1 {
		t.Fatal("business difference should exit 1")
	}
}

func TestSortFindingsDeterministic(t *testing.T) {
	fs := []Finding{
		NewFinding(CodeKeyframeMissing, PhaseFragment, SeverityError, "b").WithTrack("v1"),
		NewFinding(CodeBoundaryDeviation, PhaseManifest, SeverityWarn, "a").WithTrack("v1"),
		NewFinding(CodeKeyframeMissing, PhaseFragment, SeverityError, "a").WithTrack("v0"),
	}
	SortFindings(fs)
	want := []string{"BOUNDARY_DEVIATION", "KEYFRAME_MISSING", "KEYFRAME_MISSING"}
	for i, w := range want {
		if string(fs[i].Code) != w {
			t.Fatalf("position %d = %s, want %s", i, fs[i].Code, w)
		}
	}
	if fs[1].Track != "v0" || fs[2].Track != "v1" {
		t.Fatalf("track order = %s,%s", fs[1].Track, fs[2].Track)
	}
}
