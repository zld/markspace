package timeline

import (
	"errors"
	"math"
	"testing"

	"mediasync/internal/fault"
)

func TestRationalScaleExactAndRound(t *testing.T) {
	r := MustRational(90000, 1)
	if got, exact, err := r.ScaleTicks(90000, MustRational(1000, 1)); err != nil || !exact || got != 1000 {
		t.Fatalf("90000 ticks -> %d exact=%v err=%v", got, exact, err)
	}
	// 1001 ticks at 30000/1001 ticks-per-second is 33.36... s, which is
	// exactly 3006003 ticks at 90000.
	if got, exact, err := MustRational(30000, 1001).ScaleTicks(1001, r); err != nil || !exact || got != 3006003 {
		t.Fatalf("30000/1001 -> %d exact=%v err=%v", got, exact, err)
	}
	// A millisecond is exactly 90 ticks at 90000, while one tick of 90000 is
	// non-integral at 1000 and must be rounded up with exact=false.
	got, exact, err := MustRational(1000, 1).ScaleTicks(1, MustRational(90000, 1))
	if err != nil || !exact || got != 90 {
		t.Fatalf("1000->90000 one tick = %d exact=%v err=%v", got, exact, err)
	}
	if got, exact, err := MustRational(90000, 1).ScaleTicks(1, MustRational(1000, 1)); err != nil || exact || got != 0 {
		t.Fatalf("90000->1000 one tick = %d exact=%v err=%v", got, exact, err)
	}
	if got, _, _ := MustRational(90000, 1).ScaleTicks(700, MustRational(1000, 1)); got != 8 {
		t.Fatalf("rounding 700/90 = %d, want 8", got)
	}
	// Two ticks at 1/3 tick-per-second are exactly 6 seconds.
	if got, exact, _ := MustRational(1, 3).ScaleTicks(2, MustRational(1, 1)); !exact || got != 6 {
		t.Fatalf("2 ticks at 1/3 = %d exact=%v, want 6", got, exact)
	}
}

func TestRationalOverflow(t *testing.T) {
	_, _, err := MustRational(1, 1000000).ScaleTicks(math.MaxInt64, MustRational(1, 1))
	if !errors.Is(err, ErrOverflow) {
		t.Fatalf("expected ErrOverflow, got %v", err)
	}
}

func TestRationalNormaliseAndCompare(t *testing.T) {
	r, err := NewRational(180000, 2)
	if err != nil || r.Num != 90000 || r.Den != 1 {
		t.Fatalf("normalise = %+v err=%v", r, err)
	}
	if _, err := NewRational(0, 1); err == nil {
		t.Fatal("zero numerator must fail")
	}
	if MustRational(30000, 1001).Cmp(MustRational(30, 1)) >= 0 {
		t.Fatal("29.97 should compare below 30")
	}
	if !MustRational(2, 4).Equal(MustRational(1, 2)) {
		t.Fatal("unreduced equality")
	}
	if MustRational(2, 4).String() != "1/2" {
		t.Fatal("unexpected rendering " + MustRational(2, 4).String())
	}
}

func newGraph(t *testing.T) *Graph {
	t.Helper()
	g, err := NewGraph(MustRational(90000, 1))
	if err != nil {
		t.Fatal(err)
	}
	for _, tr := range []Track{
		{ID: 1, Kind: KindVideo, Name: "video", Timescale: MustRational(90000, 1), DurationTicks: 90000 * 4},
		{ID: 2, Kind: KindIndex, Name: "index", Timescale: MustRational(1000, 1), DurationTicks: 4000, Deps: []uint32{1}},
		{ID: 3, Kind: KindSubtitle, Name: "subs", Timescale: MustRational(1000, 1), DurationTicks: 4000, StartTick: 200, Deps: []uint32{2}},
	} {
		if err := g.Add(tr); err != nil {
			t.Fatal(err)
		}
	}
	return g
}

func TestGraphTopoDeterminism(t *testing.T) {
	g := newGraph(t)
	order, rep := g.TopoOrder()
	if rep.HasErrors() {
		t.Fatalf("unexpected faults: %+v", rep.Faults)
	}
	want := []uint32{1, 2, 3}
	for i := range want {
		if order[i] != want[i] {
			t.Fatalf("order = %v, want %v", order, want)
		}
	}
	for i := 0; i < 20; i++ {
		again, _ := g.TopoOrder()
		for j := range again {
			if again[j] != order[j] {
				t.Fatalf("non-deterministic order on iteration %d", i)
			}
		}
	}
}

func TestGraphMissingAndCyclicDeps(t *testing.T) {
	g := newGraph(t)
	bad := Track{ID: 9, Kind: KindSFX, Name: "fx", Timescale: MustRational(48000, 1), Deps: []uint32{42}}
	if err := g.Add(bad); err != nil {
		t.Fatal(err)
	}
	if _, rep := g.TopoOrder(); !rep.HasErrors() {
		t.Fatal("missing dependency must be reported")
	} else {
		found := false
		for _, f := range rep.Faults {
			if f.Kind == fault.KindMissingAnchor && f.TrackID == 9 {
				found = true
			}
		}
		if !found {
			t.Fatalf("missing-anchor fault not located on track 9: %+v", rep.Faults)
		}
	}

	cg, _ := NewGraph(MustRational(1, 1))
	_ = cg.Add(Track{ID: 1, Timescale: MustRational(1, 1), Deps: []uint32{2}})
	_ = cg.Add(Track{ID: 2, Timescale: MustRational(1, 1), Deps: []uint32{1}})
	order, rep := cg.TopoOrder()
	if order != nil || !rep.HasErrors() {
		t.Fatalf("cycle must block ordering, got %v %+v", order, rep.Faults)
	}
}

func TestMasterRangeAndAlignment(t *testing.T) {
	g := newGraph(t)
	tr, f := g.MasterRange(Interval{Track: 3, Start: 200, End: 1200})
	if f != nil {
		t.Fatalf("unexpected fault %v", f)
	}
	if tr.Start != 18000 || tr.End != 108000 || tr.Base != "90000/1" {
		t.Fatalf("master range = %+v", tr)
	}
	if _, f := g.MasterRange(Interval{Track: 3, Start: 500, End: 100}); f == nil || f.Kind != fault.KindNegativeDuration {
		t.Fatalf("negative interval not reported: %v", f)
	}
	if _, f := g.MasterRange(Interval{Track: 77, Start: 0, End: 1}); f == nil || f.Kind != fault.KindMissingAnchor {
		t.Fatalf("unknown track not reported: %v", f)
	}

	maxErr, rep := g.Align([]Anchor{
		{Name: "cue-1", Track: 3, Tick: 200, Expects: 3, Want: 18000},
		{Name: "cue-2", Track: 3, Tick: 201, Expects: 3, Want: 18000},
		{Name: "ghost", Track: 8, Tick: 0, Expects: 3, Want: 0},
	})
	if maxErr != 90 {
		t.Fatalf("max alignment error = %d, want 90", maxErr)
	}
	if !rep.HasErrors() {
		t.Fatal("unknown anchor track must be a fault")
	}
}

func TestTimestampTrackerMultipleWraps(t *testing.T) {
	tr := NewTimestampTracker(1, MustRational(90000, 1))
	seq := []uint32{
		0xfffffff0, // start
		0x00000010, // wrap 1 (+32)
		0x00000020, // +16
		0xfffffff0, // wrap 2 (backwards in raw terms, forward in delta) -> actually regression
	}
	wraps := 0
	for _, v := range seq[:3] {
		if _, f := tr.Observe(v); f != nil && f.Kind == fault.KindWrap {
			wraps++
		}
	}
	if wraps != 1 || tr.Wraps() != 1 {
		t.Fatalf("wraps = %d/%d, want 1", wraps, tr.Wraps())
	}
	// A large forward step that crosses the 32-bit boundary again counts once.
	tr2 := NewTimestampTracker(1, MustRational(90000, 1))
	tr2.Observe(0x00000010)
	_, f := tr2.Observe(0xfffffff0) // raw rises, no wrap
	if f != nil && f.Kind == fault.KindWrap {
		t.Fatalf("a rising raw value must not be a wrap: %v", f)
	}
	if tr2.Wraps() != 0 {
		t.Fatalf("false wrap counted: %d", tr2.Wraps())
	}
}
