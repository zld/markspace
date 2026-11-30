package model

import (
	"testing"
)

func TestTimebaseExactConversion(t *testing.T) {
	tb, err := NewTimebase(90_000)
	if err != nil {
		t.Fatal(err)
	}
	cases := []struct {
		ms   int64
		want Tick
	}{
		{0, 0},
		{1, 90},
		{1000, 90_000},
		{1500, 135_000},
		{-1, -90},
	}
	for _, c := range cases {
		got, err := tb.Millis(c.ms)
		if err != nil {
			t.Fatalf("Millis(%d): %v", c.ms, err)
		}
		if got != c.want {
			t.Errorf("Millis(%d)=%d want %d", c.ms, got, c.want)
		}
	}
	if got := tb.ToMillis(45_000); got != 500 {
		t.Errorf("ToMillis(45000)=%d want 500", got)
	}
}

func TestTimebaseRoundingIsHalfAway(t *testing.T) {
	tb, _ := NewTimebase(1000)
	if got, _ := tb.Millis(1); got != 1 {
		t.Errorf("1ms at 1kHz = %d, want 1", got)
	}
	tb2, _ := NewTimebase(3)
	// 1ms at 3 ticks/s = 0.003 ticks -> rounds to 0; 500ms -> 1.5 -> 2.
	if got, _ := tb2.Millis(500); got != 2 {
		t.Errorf("500ms at 3Hz = %d, want 2 (round half away)", got)
	}
	if got, _ := tb2.Millis(-500); got != -2 {
		t.Errorf("-500ms at 3Hz = %d, want -2", got)
	}
}

func TestTimebaseRejectsBadInput(t *testing.T) {
	if _, err := NewTimebase(0); err == nil {
		t.Fatal("expected error for zero timescale")
	}
	tb, _ := NewTimebase(90_000)
	if _, err := tb.Millis(1 << 62); err == nil {
		t.Fatal("expected overflow error")
	}
	var zero Timebase
	if _, err := zero.Micros(1); err == nil {
		t.Fatal("expected uninitialised error")
	}
}

func TestIntervalHelpers(t *testing.T) {
	a := Interval{Start: 10, End: 20}
	b := Interval{Start: 15, End: 30}
	if !a.Overlaps(b) {
		t.Fatal("expected overlap")
	}
	iv, ok := a.Intersection(b)
	if !ok || iv != (Interval{Start: 15, End: 20}) {
		t.Fatalf("intersection=%v ok=%v", iv, ok)
	}
	twenty := Interval{Start: 10, End: 20}
	if d := twenty.Deviation(Interval{Start: 12, End: 26}); d != 6 {
		t.Errorf("deviation=%d want 6", d)
	}
	if d := twenty.PointDeviation(25); d != 5 {
		t.Errorf("point deviation=%d want 5", d)
	}
	if d := twenty.PointDeviation(4); d != -6 {
		t.Errorf("point deviation=%d want -6", d)
	}
	if _, ok := (Interval{Start: 0, End: 5}).Intersection(Interval{Start: 5, End: 10}); ok {
		t.Error("adjacent intervals must not intersect")
	}
}

func TestMergeIntervals(t *testing.T) {
	in := []Interval{{30, 40}, {0, 10}, {5, 15}, {50, 60}, {60, 61}}
	got := MergeIntervals(in)
	want := []Interval{{0, 15}, {30, 40}, {50, 61}}
	if len(got) != len(want) {
		t.Fatalf("got %v want %v", got, want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("got %v want %v", got, want)
		}
	}
}

func TestMergeByteRangesDropsEmpty(t *testing.T) {
	got := MergeByteRanges([]ByteRange{{10, 20}, {5, 5}, {20, 30}, {40, 35}})
	if len(got) != 1 || got[0] != (ByteRange{10, 30}) {
		t.Fatalf("got %v", got)
	}
	if (ByteRange{0, 10}).Overlaps(ByteRange{10, 20}) {
		t.Error("adjacent byte ranges must not overlap")
	}
}

func TestErrorDigestStableAndDetailIndependent(t *testing.T) {
	a := NewError(CodeScanTruncated, "scan", "video")
	a.WithBytes(ByteRange{100, 200}).WithFailByte(180).WithDeviations(0, 20)
	b := NewError(CodeScanTruncated, "scan", "video")
	b.WithBytes(ByteRange{100, 200}).WithFailByte(180).WithDeviations(0, 20).WithDetail("different wording")
	if a.Digest() != b.Digest() {
		t.Fatal("detail must not affect digest")
	}
	c := NewError(CodeScanTruncated, "scan", "video")
	c.WithBytes(ByteRange{100, 200}).WithFailByte(181).WithDeviations(0, 20)
	if a.Digest() == c.Digest() {
		t.Fatal("fail offset must affect digest")
	}
	if len(a.Digest()) != 64 {
		t.Fatalf("digest length %d", len(a.Digest()))
	}
}

func TestSeverityAndSort(t *testing.T) {
	if SeverityFor(CodeScanTruncated) != SeverityError {
		t.Fatal("truncated must be an error")
	}
	if SeverityFor(CodeTxnRollback) != SeverityInfo {
		t.Fatal("rollback must be info")
	}
	errs := []*Error{
		NewError(CodeIndexOrder, "index", "b").WithBytes(ByteRange{5, 6}),
		NewError(CodeIndexOrder, "index", "a").WithBytes(ByteRange{5, 6}),
		NewError(CodeScanNoUnit, "scan", "v"),
	}
	SortErrors(errs)
	if errs[0].Stage != "index" || errs[0].Subject != "a" {
		t.Fatalf("unexpected order: %v", errs)
	}
	if !HasError(errs) {
		t.Fatal("expected HasError")
	}
	counts := CountBySeverity(errs)
	if counts[SeverityError] != 3 {
		t.Fatalf("counts=%v", counts)
	}
}
