package timeline

import (
	"errors"
	"testing"
)

func TestRationalReducesAndComparesExactly(t *testing.T) {
	a, err := NewRational(1, 3)
	if err != nil {
		t.Fatal(err)
	}
	if a.String() != "1/3" {
		t.Fatalf("want 1/3, got %s", a)
	}
	b, _ := NewRational(333333, 1000000)
	if a.Cmp(b) == 0 {
		t.Fatal("1/3 and 0.333333 must not compare equal")
	}
	if a.Cmp(b) != 1 {
		t.Fatalf("1/3 > 333333/1000000, got %d", a.Cmp(b))
	}
	if _, err := NewRational(1, 0); !errors.Is(err, ErrInvalidTimebase) {
		t.Fatalf("want ErrInvalidTimebase, got %v", err)
	}
	sum, err := a.Add(b)
	if err != nil {
		t.Fatal(err)
	}
	want, _ := NewRational(1999999, 3000000)
	if sum != want {
		t.Fatalf("sum %s want %s", sum, want)
	}
}

func TestTickConvertRoundsHalfAway(t *testing.T) {
	ntsc := Timebase{Ticks: 30000}
	ms := Timebase{Ticks: 1000}
	cases := []struct{ in, want uint64 }{
		{0, 0},
		{1001, 33}, // 33.36 -> 33
		{30000, 1000},
		{15, 1}, // 0.5 exactly -> 1
		{45, 2}, // 1.5 exactly -> 2
	}
	for _, c := range cases {
		got, err := Tick{Value: c.in, TB: ntsc}.Convert(ms)
		if err != nil {
			t.Fatal(err)
		}
		if got.Value != c.want {
			t.Fatalf("convert %d ntsc -> %d ms, want %d", c.in, got.Value, c.want)
		}
	}
	if _, err := (Tick{Value: 5, TB: ntsc}).Compare(Tick{Value: 5, TB: ms}); !errors.Is(err, ErrTimebaseMismatch) {
		t.Fatalf("want mismatch, got %v", err)
	}
}

func TestUnwrapAround32BitRollover(t *testing.T) {
	u := &Unwrapper{}
	steps := []uint32{0xFFFFFFF0, 0xFFFFFFF5, 0x00000002, 0x0000000A, 0x00000010}
	var last uint64
	for n, ts := range steps {
		v, _, err := u.Extend(ts)
		if err != nil {
			t.Fatalf("step %d: %v", n, err)
		}
		last = v
		if n > 0 && v <= uint64(0xFFFFFFF0) {
			t.Fatalf("step %d did not cross the wrap: %#x", n, v)
		}
	}
	if last != 0x100000010 {
		t.Fatalf("final extended ts %#x", last)
	}
}

func TestUnwrapDuplicateAndReordered(t *testing.T) {
	u := &Unwrapper{}
	got, _, _ := u.Extend(9000)
	if got != 9000 {
		t.Fatal(got)
	}
	dup, advanced, err := u.Extend(9000)
	if err != nil || advanced || dup != 9000 {
		t.Fatalf("duplicate must not advance: %d %v %v", dup, advanced, err)
	}
	early, advanced, err := u.Extend(8990)
	if err != nil || advanced || early != 8990 {
		t.Fatalf("reordered packet must be kept, not rewritten: %d %v %v", early, advanced, err)
	}
	if hi, ok := u.HighWater(); !ok || hi != 9000 {
		t.Fatalf("high water %d %v", hi, ok)
	}
}

func TestUnwrapAmbiguousJumpIsReported(t *testing.T) {
	u := &Unwrapper{HalfWindow: 1000}
	u.Extend(5000)
	if _, _, err := u.Extend(5000 + 5000); !errors.Is(err, ErrTimestampAmbiguous) {
		t.Fatalf("want ambiguity, got %v", err)
	}
	// A jump just inside the window is accepted.
	if _, _, err := u.Extend(5000 + 900); err != nil {
		t.Fatalf("in-window jump: %v", err)
	}
}

func TestSortEventsIsTotalAcrossTimebases(t *testing.T) {
	ms := Timebase{Ticks: 1000}
	ntsc := Timebase{Ticks: 30000}
	mk := func(v uint64, tb Timebase, track string) Event {
		return Event{Kind: KindEMSG, Track: track, Start: Tick{Value: v, TB: tb}, Key: "k"}
	}
	// 1s in each timebase is a tie and must break on track, not on value.
	events := []Event{
		mk(30000, ntsc, "b"),
		mk(2000, ms, "late"),
		mk(1000, ms, "a"),
		mk(1000, ntsc, "z"),
	}
	if err := SortEvents(events); err != nil {
		t.Fatal(err)
	}
	order := []string{"z", "a", "b", "late"}
	for i, want := range order {
		if events[i].Track != want {
			t.Fatalf("position %d: got %s want %s", i, events[i].Track, want)
		}
	}
	if err := SortEvents([]Event{{Start: Tick{Value: 1, TB: Timebase{}}}}); err == nil {
		t.Fatal("zero timebase must fail sorting")
	}
}

func TestDedupKeepsFirstAndReportsOriginal(t *testing.T) {
	d := NewDeduper()
	tb := Timebase{Ticks: 1000}
	first := Event{Kind: KindEMSG, Track: TrackID3, Start: Tick{Value: 10, TB: tb}, Key: "evt", Source: SourceLoc{Path: "a.mp4", Offset: 4}}
	repeat := first
	repeat.Source = SourceLoc{Path: "a.mp4", Offset: 900}
	if ok, _ := d.Observe(first); !ok {
		t.Fatal("first must be kept")
	}
	ok, orig := d.Observe(repeat)
	if ok || orig.Offset != 4 {
		t.Fatalf("repeat must reference first offset: %v %s", ok, orig)
	}
	other := first
	other.Start.Value = 11
	if ok, _ := d.Observe(other); !ok {
		t.Fatal("different start is not a duplicate")
	}
}

func TestUnwrap16BitSequenceNumbers(t *testing.T) {
	u := &Unwrapper{Bits: 16}
	seqs := []uint64{65534, 65535, 0, 1, 7}
	var last uint64
	for i, s := range seqs {
		v, _, err := u.ExtendWide(s)
		if err != nil {
			t.Fatalf("seq %d: %v", i, err)
		}
		last = v
	}
	if last != 65543 {
		t.Fatalf("extended 16-bit seq %d", last)
	}
}

func TestEpochCandidateBoundaries(t *testing.T) {
	cases := []struct {
		ref  uint64
		ts   uint32
		want uint64
	}{
		{0, 0, 0},
		{5, 0xFFFFFFFF, 0xFFFFFFFF},  // just below zero: stay in epoch 0
		{0xFFFFFFFF, 0, 0x100000000}, // just past the rollover: next epoch
		{0x80000000, 0x80000000, 0x80000000},
		{0x100000005, 0xFFFFFFFE, 0xFFFFFFFE}, // back across the first rollover
		{0x100000005, 1, 0x100000001},
	}
	for _, c := range cases {
		if got := EpochCandidate(c.ref, c.ts); got != c.want {
			t.Errorf("ref=%#x ts=%#x: got %#x want %#x", c.ref, c.ts, got, c.want)
		}
	}
}
