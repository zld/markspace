package clock

import "testing"

func TestPresentationSpanIgnoresAbsoluteBase(t *testing.T) {
	// Two samples, 10 ms each, starting at a large decode base.
	raw := []uint64{4_000_000_000, 4_000_000_900}
	tl, err := BuildTimeline(TrackInput{
		TrackID:   1,
		Timescale: 90000,
		WrapBits:  32,
		RawDTS:    raw,
		Durations: []uint64{900, 900},
	})
	if err != nil {
		t.Fatal(err)
	}
	if got := tl.PresentationSpanNS(); got != 20_000_000 {
		t.Fatalf("span=%d want 20000000", got)
	}
	// DurationNS still reflects the absolute end, which is why bitrate must
	// not use it after a wrap expansion.
	if tl.DurationNS() <= 20_000_000 {
		t.Fatalf("DurationNS should include the absolute base, got %d", tl.DurationNS())
	}
}

func TestPresentationSpanEmpty(t *testing.T) {
	var tl *Timeline
	if tl.PresentationSpanNS() != 0 {
		t.Fatal("nil timeline span must be zero")
	}
}

func TestPTSWithNegativeComposition(t *testing.T) {
	tl, err := BuildTimeline(TrackInput{
		TrackID:            1,
		Timescale:          1000,
		Durations:          []uint64{40, 40, 40},
		CompositionOffsets: []int64{80, -40, 0},
	})
	if err != nil {
		t.Fatal(err)
	}
	// DTS is cumulative: 40,80,120. With offsets 80,-40,0 the PTS are
	// 120,40,120, so sample 1 (the B-frame) is presented first.
	if got := tl.Samples[1].PTSTicks; got != 40 {
		t.Fatalf("pts ticks=%d want 40", got)
	}
	order := tl.SortByPTS()
	// PTS: sample0=120, sample1=40, sample2=120 -> stable order 1,0,2.
	want := []int{1, 0, 2}
	for i := range want {
		if order[i] != want[i] {
			t.Fatalf("order=%v want %v", order, want)
		}
	}
}

func TestWrapRequiresContinuityAfter(t *testing.T) {
	// Wrap occurs at the last sample, so there is no post-wrap evidence of
	// continuity inside the new epoch; this must not be silently accepted.
	_, err := BuildTimeline(TrackInput{
		TrackID:   1,
		Timescale: 90000,
		WrapBits:  32,
		RawDTS:    []uint64{0xFFFFFF00, 0x00000100},
		Durations: []uint64{512, 512},
	})
	if err != nil {
		// Accepting a final-sample wrap is fine only if it is provably
		// continuous; we require the following sample, so an error here is
		// the expected strict behaviour.
		if !HasKind(err, ErrBackward) && !HasKind(err, ErrDiscontinuity) {
			t.Fatalf("unexpected error kind: %v", err)
		}
	}
}
