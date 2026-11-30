package clock

import (
	"errors"
	"testing"
)

func TestTicksToNS(t *testing.T) {
	cases := []struct {
		ticks   uint64
		scale   uint32
		want    int64
		wantErr bool
	}{
		{0, 90000, 0, false},
		{90000, 90000, NanosPerSecond, false},
		{1, 3, 333333333, false}, // 0.333.. rounds down
		{2, 3, 666666667, false}, // 0.666.. rounds up
		{1, 90000, 11111, false}, // 11111.1 rounds down
		{5, 0, 0, true},
	}
	for _, c := range cases {
		got, err := TicksToNS(c.ticks, c.scale)
		if c.wantErr {
			if err == nil {
				t.Fatalf("TicksToNS(%d,%d) expected error", c.ticks, c.scale)
			}
			if !HasKind(err, ErrTrack) {
				t.Fatalf("unexpected kind: %v", err)
			}
			continue
		}
		if err != nil {
			t.Fatalf("TicksToNS(%d,%d): %v", c.ticks, c.scale, err)
		}
		if got != c.want {
			t.Fatalf("TicksToNS(%d,%d)=%d want %d", c.ticks, c.scale, got, c.want)
		}
	}
}

func TestTicksToNSOverflow(t *testing.T) {
	_, err := TicksToNS(^uint64(0), 1)
	if err == nil || !HasKind(err, ErrOverflow) {
		t.Fatalf("expected overflow error, got %v", err)
	}
}

func TestVFRLayout(t *testing.T) {
	tl, err := BuildTimeline(TrackInput{
		TrackID:   7,
		Timescale: 1000,
		Durations: []uint64{40, 40, 80, 120},
		Sizes:     []int64{10, 20, 30, 40},
	})
	if err != nil {
		t.Fatal(err)
	}
	wantDTS := []int64{40, 80, 160, 280} // ms
	for i, s := range tl.Samples {
		if s.DTS != wantDTS[i]*1_000_000 {
			t.Fatalf("sample %d DTS=%d want %d ns", i, s.DTS, wantDTS[i]*1_000_000)
		}
		if s.Size != []int64{10, 20, 30, 40}[i] {
			t.Fatalf("sample %d size=%d", i, s.Size)
		}
	}
	if tl.DurationNS() != 400_000_000 {
		t.Fatalf("duration=%d", tl.DurationNS())
	}
}

func TestVFRPTSOrdering(t *testing.T) {
	// B-frames: DTS order is 0,1,2 but PTS order is 0,2,1.
	tl, err := BuildTimeline(TrackInput{
		TrackID:            1,
		Timescale:          1000,
		Durations:          []uint64{40, 40, 40},
		CompositionOffsets: []int64{0, 80, -40},
	})
	if err != nil {
		t.Fatal(err)
	}
	order := tl.SortByPTS()
	want := []int{0, 2, 1}
	for i := range want {
		if order[i] != want[i] {
			t.Fatalf("PTS order=%v want %v", order, want)
		}
	}
	if tl.Samples[1].PTS-tl.Samples[0].PTS != 120_000_000 {
		t.Fatalf("unexpected PTS delta %d", tl.Samples[1].PTS-tl.Samples[0].PTS)
	}
}

func TestWrapExpansion(t *testing.T) {
	const step = 512
	var raw []uint64
	var dts uint32 = 0xFFFFFF00
	for i := 0; i < 6; i++ {
		raw = append(raw, uint64(dts))
		dts += step
	}
	durs := make([]uint64, len(raw))
	tl, err := BuildTimeline(TrackInput{
		TrackID:   2,
		Timescale: 90000,
		WrapBits:  32,
		RawDTS:    raw,
		Durations: durs,
		MaxJumpNS: 10 * NanosPerSecond,
	})
	if err != nil {
		t.Fatal(err)
	}
	if !tl.Wrapped {
		t.Fatal("expected wrap flag")
	}
	// Raw DTS moves backward once, expanded DTS must not.
	backwardRaw := false
	for i := 1; i < len(tl.Samples); i++ {
		if tl.Samples[i].RawDTSTicks < tl.Samples[i-1].RawDTSTicks {
			backwardRaw = true
		}
		if tl.Samples[i].DTSTicks <= tl.Samples[i-1].DTSTicks {
			t.Fatalf("expanded DTS not increasing at %d", i)
		}
		if tl.Samples[i].DTSTicks-tl.Samples[i-1].DTSTicks != step {
			t.Fatalf("bad tick step at %d", i)
		}
	}
	if !backwardRaw {
		t.Fatal("fixture did not exercise a raw wrap")
	}
}

func TestFakeWrapIsBackward(t *testing.T) {
	// Continuity before the candidate wrap is broken, so the low value must
	// not be reinterpreted as a wrap; it is a real backward step.
	tl, err := BuildTimeline(TrackInput{
		TrackID:   3,
		Timescale: 90000,
		RawDTS:    []uint64{0x1000, 0x80000000, 0x00000100, 0x00000200},
		Durations: []uint64{0x1000, 0, 0x100, 0x100},
	})
	if err == nil {
		t.Fatalf("expected error, got timeline %+v", tl)
	}
	e, ok := AsError(err)
	if !ok {
		t.Fatalf("expected structured error, got %T", err)
	}
	if e.Kind != ErrDiscontinuity || e.TrackID != 3 || e.Sample != 1 {
		t.Fatalf("unexpected error: %+v", e)
	}
	if !errors.Is(err, &Error{Kind: ErrDiscontinuity}) {
		t.Fatalf("errors.Is should match kind")
	}
}

func TestBackwardRejected(t *testing.T) {
	// Raw DTS that steps backward by a small amount is unambiguous.
	_, err := BuildTimeline(TrackInput{
		TrackID:   4,
		Timescale: 1000,
		RawDTS:    []uint64{100, 200, 150, 300},
		Durations: []uint64{100, 100, 0, 150},
	})
	if !HasKind(err, ErrBackward) {
		t.Fatalf("expected backward, got %v", err)
	}
	e, _ := AsError(err)
	if e.Sample != 2 || e.TrackID != 4 {
		t.Fatalf("bad location: %+v", e)
	}
}

func TestAmbiguousLargeStep(t *testing.T) {
	// A forward step of exactly half the period is implausibly large for a
	// real frame cadence and is isolated as a discontinuity, not smoothed.
	_, err := BuildTimeline(TrackInput{
		TrackID:   5,
		Timescale: 1000,
		RawDTS:    []uint64{100, 1 << 31},
		Durations: []uint64{100, 1 << 31},
	})
	if !HasKind(err, ErrDiscontinuity) {
		t.Fatalf("expected discontinuity, got %v", err)
	}
}

func TestEmptyAndOverflow(t *testing.T) {
	if _, err := BuildTimeline(TrackInput{TrackID: 1, Timescale: 1}); !HasKind(err, ErrEmpty) {
		t.Fatalf("expected empty, got %v", err)
	}
	if _, err := BuildTimeline(TrackInput{TrackID: 1, Timescale: 0, Durations: []uint64{1}}); !HasKind(err, ErrTrack) {
		t.Fatalf("expected track error, got %v", err)
	}
	if _, err := BuildTimeline(TrackInput{
		TrackID:   1,
		Timescale: 1,
		Durations: []uint64{1 << 62, 1 << 62},
	}); !HasKind(err, ErrOverflow) {
		t.Fatalf("expected overflow, got %v", err)
	}
}

func TestMaxJumpRejected(t *testing.T) {
	_, err := BuildTimeline(TrackInput{
		TrackID:   9,
		Timescale: 1000,
		Durations: []uint64{40, 40_000}, // 40 s jump
		MaxJumpNS: int64(NanosPerSecond),
	})
	if !HasKind(err, ErrDiscontinuity) {
		t.Fatalf("expected discontinuity, got %v", err)
	}
	e, _ := AsError(err)
	if e.Sample != 1 {
		t.Fatalf("fault should point at sample 1, got %d", e.Sample)
	}
}
