package mp4

import (
	"bytes"
	"testing"

	"medialab/internal/clock"
	"medialab/internal/media"
)

func buildIdxFixture(t *testing.T) (*Track, *Index) {
	t.Helper()
	spec := media.SampleSpec{
		Count: 10, Sizes: make([]int, 10), Deltas: make([]int, 10),
		Sync: map[int]bool{0: true, 4: true, 8: true},
	}
	for i := range spec.Sizes {
		spec.Sizes[i] = 16
		spec.Deltas[i] = 100
	}
	m, err := media.BuildVideo(media.VideoTrack{
		ID: 1, Timescale: 1000, Width: 64, Height: 64,
		Edits: []media.Edit{{SegmentDuration: 1000, MediaTime: -1}, {SegmentDuration: 1000, MediaTime: 0}},
	}, spec)
	if err != nil {
		t.Fatal(err)
	}
	f, err := Parse(bytes.NewReader(m.Bytes), int64(len(m.Bytes)), DefaultLimits())
	if err != nil {
		t.Fatal(err)
	}
	idx, err := BuildIndex(f.Tracks[0])
	if err != nil {
		t.Fatal(err)
	}
	return f.Tracks[0], idx
}

func TestKeyframeForProgram(t *testing.T) {
	_, idx := buildIdxFixture(t)
	// Program time [0,1000) is an empty edit; media [0,1000) maps to
	// program [1000,2000).
	want := map[int64]int{1000: 0, 1399: 0, 1400: 4, 1800: 8}
	for p, sample := range want {
		kf, err := idx.KeyframeForProgram(clock.Rational{Num: p, Den: 1})
		if err != nil {
			t.Fatalf("program %d: %v", p, err)
		}
		if kf.SampleIndex != sample {
			t.Errorf("program %d -> sample %d, want %d", p, kf.SampleIndex, sample)
		}
	}
	if _, err := idx.KeyframeForProgram(clock.Rational{Num: 999, Den: 1}); err == nil {
		t.Error("before first keyframe must fail")
	}
}

func TestSampleAtOffset(t *testing.T) {
	tr, idx := buildIdxFixture(t)
	for _, s := range tr.Samples {
		got, err := idx.SampleAtOffset(tr, s.Offset+1)
		if err != nil {
			t.Fatalf("offset %d: %v", s.Offset+1, err)
		}
		if got.Index != s.Index {
			t.Errorf("offset %d -> sample %d, want %d", s.Offset+1, got.Index, s.Index)
		}
	}
	if _, err := idx.SampleAtOffset(tr, 1); err == nil {
		t.Error("offset before first sample must fail")
	}
}

func TestKeyframeForProgramSkipsUnmappedKeyframes(t *testing.T) {
	idx := &Index{
		TrackID: 1, Timescale: 1000,
		Keyframes: []Keyframe{
			{SampleIndex: 0, DTS: 0, HasProgram: false},
			{SampleIndex: 4, DTS: 400, ProgramStart: clock.Rational{Num: 1400, Den: 1}, HasProgram: true},
			{SampleIndex: 8, DTS: 800, ProgramStart: clock.Rational{Num: 1800, Den: 1}, HasProgram: true},
		},
	}
	// A program time before every mapped keyframe must not return the
	// unmapped keyframe 0 with its zero-value program start.
	if _, err := idx.KeyframeForProgram(clock.Rational{Num: 1000, Den: 1}); err == nil {
		t.Fatal("expected ErrNotFound, got an unmapped keyframe")
	}
	kf, err := idx.KeyframeForProgram(clock.Rational{Num: 1500, Den: 1})
	if err != nil || kf.SampleIndex != 4 {
		t.Fatalf("kf=%+v err=%v", kf, err)
	}
	// Break monotonicity: a later decode-order keyframe with an earlier
	// program start must not be missed.
	idx.Keyframes[2].ProgramStart = clock.Rational{Num: 1000, Den: 1}
	kf, err = idx.KeyframeForProgram(clock.Rational{Num: 1500, Den: 1})
	if err != nil || kf.SampleIndex != 4 {
		t.Fatalf("non-monotone program start: kf=%+v err=%v", kf, err)
	}
}
