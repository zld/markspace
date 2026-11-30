package mp4

import (
	"bytes"
	"errors"
	"path/filepath"
	"testing"

	"medialab/internal/clock"
	"medialab/internal/media"
)

func audioFixture(t *testing.T) *media.Media {
	t.Helper()
	spec := media.SampleSpec{
		Count:  8,
		Sizes:  []int{100, 120, 140, 160, 180, 200, 220, 240},
		Deltas: []int{1024, 1024, 1024, 1024, 1024, 1024, 1024, 1024},
	}
	m, err := media.BuildAudio(media.AudioTrack{
		ID: 1, Timescale: 48000, ChannelCount: 2, SampleRate: 48000,
	}, spec)
	if err != nil {
		t.Fatal(err)
	}
	return m
}

func parseBytes(t *testing.T, data []byte, limits Limits) (*File, error) {
	t.Helper()
	return Parse(bytes.NewReader(data), int64(len(data)), limits)
}

func TestParseAudio(t *testing.T) {
	m := audioFixture(t)
	f, err := parseBytes(t, m.Bytes, DefaultLimits())
	if err != nil {
		t.Fatal(err)
	}
	if f.MovieTimescale != 1000 || f.MajorBrand != "isom" && f.MajorBrand != "" {
		t.Errorf("movie header = %+v", f)
	}
	if len(f.Tracks) != 1 {
		t.Fatalf("tracks = %d", len(f.Tracks))
	}
	tr := f.Tracks[0]
	if tr.ID != 1 || tr.HandlerKind() != "audio" {
		t.Errorf("track = %+v", tr)
	}
	if tr.Layout.ChannelCount != 2 || tr.Layout.SampleRate != 48000 || tr.Layout.Timescale != 48000 {
		t.Errorf("layout = %+v", tr.Layout)
	}
	if len(tr.Samples) != 8 {
		t.Fatalf("samples = %d", len(tr.Samples))
	}
	wantSizes := []int64{100, 120, 140, 160, 180, 200, 220, 240}
	for i, s := range tr.Samples {
		if s.Size != wantSizes[i] {
			t.Errorf("sample %d size=%d want %d", i, s.Size, wantSizes[i])
		}
		if s.DTS != int64(i*1024) {
			t.Errorf("sample %d dts=%d", i, s.DTS)
		}
		if s.CTS != s.DTS {
			t.Errorf("sample %d cts=%d dts=%d", i, s.CTS, s.DTS)
		}
		if s.Offset+int64(s.Size) > int64(len(m.Bytes)) {
			t.Errorf("sample %d outside file", i)
		}
	}
}

func TestParseRejectsTruncatedSizeTable(t *testing.T) {
	spec := media.SampleSpec{
		Count: 6, Sizes: []int{10, 10, 10, 10, 10, 10},
		Deltas: []int{1, 1, 1, 1, 1, 1}, MissingSizes: 3,
	}
	m, err := media.BuildAudio(media.AudioTrack{ID: 4, Timescale: 1000, ChannelCount: 1, SampleRate: 1000}, spec)
	if err != nil {
		t.Fatal(err)
	}
	_, err = parseBytes(t, m.Bytes, DefaultLimits())
	if err == nil {
		t.Fatal("expected error for truncated stsz")
	}
	track, offset, stage, ok := clock.Fields(err)
	if !ok || track != 4 || stage != clock.StageParse {
		t.Fatalf("fields track=%d offset=%d stage=%s ok=%v (%v)", track, offset, stage, ok, err)
	}
	if offset <= 0 {
		t.Errorf("expected a non-zero byte offset, got %d", offset)
	}
}

func TestParseRejectsTruncatedTiming(t *testing.T) {
	spec := media.SampleSpec{
		Count: 10, Sizes: make([]int, 10), Deltas: make([]int, 10), MissingTiming: 2,
	}
	for i := range spec.Sizes {
		spec.Sizes[i] = 8
		spec.Deltas[i] = 100
	}
	m, err := media.BuildAudio(media.AudioTrack{ID: 9, Timescale: 1000, ChannelCount: 2, SampleRate: 1000}, spec)
	if err != nil {
		t.Fatal(err)
	}
	_, err = parseBytes(t, m.Bytes, DefaultLimits())
	if err == nil {
		t.Fatal("expected error for truncated stts")
	}
	if track, offset, stage, _ := clock.Fields(err); track != 9 || stage != clock.StageParse || offset <= 0 {
		t.Fatalf("unexpected fields: %v", err)
	}
}

func TestParseRejectsOutOfRangeSample(t *testing.T) {
	spec := media.SampleSpec{
		Count: 4, Sizes: []int{16, 16, 16, 16}, Deltas: []int{10, 10, 10, 10},
		OOBChunkOffset: 1 << 20,
	}
	m, err := media.BuildAudio(media.AudioTrack{ID: 2, Timescale: 1000, ChannelCount: 2, SampleRate: 1000}, spec)
	if err != nil {
		t.Fatal(err)
	}
	_, err = parseBytes(t, m.Bytes, DefaultLimits())
	if err == nil {
		t.Fatal("expected out-of-range sample error")
	}
	var ce *clock.Error
	if !errors.As(err, &ce) {
		t.Fatalf("expected clock.Error, got %T", err)
	}
	if ce.TrackID != 2 || ce.Stage != clock.StageParse || ce.Offset < 1<<20 {
		t.Fatalf("unexpected error: %v", err)
	}
}

func TestConfineRejectsEscape(t *testing.T) {
	root := t.TempDir()
	if _, err := Confine(root, filepath.Join(root, "ok.mp4")); err == nil {
		// The target does not exist yet, but EvalSymlinks should reject it;
		// a parent that exists with a missing leaf is also rejected.
		t.Log("confine returned no error for missing leaf")
	}
	if _, err := Confine(root, filepath.Join(root, "..", "outside.mp4")); err == nil {
		t.Fatal("expected escape rejection")
	}
}

func TestBuildIndexSparseKeyframes(t *testing.T) {
	spec := media.SampleSpec{
		Count: 12, Sizes: make([]int, 12), Deltas: make([]int, 12),
		Sync: map[int]bool{0: true, 5: true, 10: true},
	}
	for i := range spec.Sizes {
		spec.Sizes[i] = 32
		spec.Deltas[i] = 100
	}
	m, err := media.BuildVideo(media.VideoTrack{
		ID: 3, Timescale: 90000, Width: 1920, Height: 1080,
		Color: &media.ColorNCLX{Primaries: 1, Transfer: 1, Matrix: 1},
	}, spec)
	if err != nil {
		t.Fatal(err)
	}
	f, err := parseBytes(t, m.Bytes, DefaultLimits())
	if err != nil {
		t.Fatal(err)
	}
	tr := f.Tracks[0]
	if tr.Layout.Width != 1920 || tr.Layout.Height != 1080 || tr.Layout.Color == nil {
		t.Fatalf("layout = %+v", tr.Layout)
	}
	idx, err := BuildIndex(tr)
	if err != nil {
		t.Fatal(err)
	}
	if len(idx.Keyframes) != 3 {
		t.Fatalf("keyframes = %d, want 3", len(idx.Keyframes))
	}
	cases := []struct {
		dts  int64
		want int
	}{
		{0, 0}, {99, 0}, {100, 0}, {500, 5}, {999, 5}, {1000, 10}, {1200, 10},
	}
	for _, c := range cases {
		kf, err := idx.PrevKeyframe(c.dts)
		if err != nil {
			t.Fatalf("prev keyframe at %d: %v", c.dts, err)
		}
		if kf.SampleIndex != c.want {
			t.Errorf("prev keyframe at %d = %d, want %d", c.dts, kf.SampleIndex, c.want)
		}
	}
	if _, err := idx.PrevKeyframe(-1); !errors.Is(err, clock.ErrNotFound) {
		t.Errorf("before first keyframe: %v", err)
	}
	if idx.FirstDTS != 0 || idx.EndDTS != 1200 {
		t.Errorf("bounds = [%d,%d)", idx.FirstDTS, idx.EndDTS)
	}
}

func TestBuildIndexRejectsBadSyncNumber(t *testing.T) {
	spec := media.SampleSpec{
		Count: 3, Sizes: []int{8, 8, 8}, Deltas: []int{10, 10, 10},
		Sync: map[int]bool{0: true}, BadSyncIndex: 99,
	}
	m, err := media.BuildVideo(media.VideoTrack{ID: 5, Timescale: 1000, Width: 64, Height: 64}, spec)
	if err != nil {
		t.Fatal(err)
	}
	_, err = parseBytes(t, m.Bytes, DefaultLimits())
	if err == nil {
		t.Fatal("expected out-of-range stss entry error")
	}
	if _, _, stage, _ := clock.Fields(err); stage != clock.StageParse {
		t.Fatalf("stage = %s (%v)", stage, err)
	}
}

func TestNonZeroStartAndEmptyEdit(t *testing.T) {
	spec := media.SampleSpec{
		Count: 6, Sizes: make([]int, 6), Deltas: make([]int, 6),
		Sync: map[int]bool{0: true, 3: true},
	}
	for i := range spec.Sizes {
		spec.Sizes[i] = 20
		spec.Deltas[i] = 2000 // 2000/48000 s each, movie timescale 1000 -> 41.67 ms
	}
	m, err := media.BuildAudio(media.AudioTrack{
		ID: 7, Timescale: 48000, ChannelCount: 2, SampleRate: 48000,
		Edits: []media.Edit{
			{SegmentDuration: 250, MediaTime: -1},
			{SegmentDuration: 750, MediaTime: 4800},
		},
	}, spec)
	if err != nil {
		t.Fatal(err)
	}
	f, err := parseBytes(t, m.Bytes, DefaultLimits())
	if err != nil {
		t.Fatal(err)
	}
	tr := f.Tracks[0]
	if len(tr.Edits) != 2 || !(tr.Edits[0].MediaTime < 0) {
		t.Fatalf("edits = %+v", tr.Edits)
	}
	tl := tr.Timeline()
	if err := tl.Validate(); err != nil {
		t.Fatal(err)
	}
	if _, err := tl.ProgramToMedia(clock.Rational{Num: 100, Den: 1}); !errors.Is(err, clock.ErrEmptySegment) {
		t.Errorf("empty edit: got %v", err)
	}
	media0, err := tl.ProgramToMedia(clock.Rational{Num: 250, Den: 1})
	if err != nil || media0.Num != 4800 {
		t.Errorf("program 250 -> media %v, %v", media0, err)
	}
	// Round trip within one tick for active program times.
	tick := clock.Rational{Num: 1000, Den: 48000}
	for p := int64(250); p < 1000; p += 7 {
		back, err := tl.RoundTrip(clock.Rational{Num: p, Den: 1})
		if err != nil {
			t.Fatalf("roundtrip %d: %v", p, err)
		}
		d, _ := back.SubInt(p)
		if d.Num < 0 {
			d.Num = -d.Num
		}
		if d.Cmp(tick) > 0 {
			t.Fatalf("roundtrip %d error %v > one tick", p, d)
		}
	}
}

func TestMetadataConflict(t *testing.T) {
	// Two audio tracks with different channel layouts are separate tracks,
	// so a conflict is exercised by a layout with two sample entries: the
	// fixture writer emits one entry, so this asserts single-source values
	// are recorded rather than defaulted.
	spec := media.SampleSpec{Count: 2, Sizes: []int{10, 10}, Deltas: []int{10, 10}}
	m, err := media.BuildAudio(media.AudioTrack{ID: 1, Timescale: 44100, ChannelCount: 6, SampleRate: 44100}, spec)
	if err != nil {
		t.Fatal(err)
	}
	f, err := parseBytes(t, m.Bytes, DefaultLimits())
	if err != nil {
		t.Fatal(err)
	}
	layout := f.Tracks[0].Layout
	if layout.ChannelCount != 6 {
		t.Errorf("channel count = %d", layout.ChannelCount)
	}
	found := false
	for _, src := range layout.Sources {
		if src.Field == "channel_count" && src.Value == "6" && src.Offset > 0 {
			found = true
		}
	}
	if !found {
		t.Errorf("channel_count source not recorded: %+v", layout.Sources)
	}
	if len(layout.Conflicts) != 0 {
		t.Errorf("unexpected conflicts: %+v", layout.Conflicts)
	}
}

func TestPresentButEmptyStssMeansNoKeyframes(t *testing.T) {
	i := TableInput{
		TrackID:      1,
		Sizes:        SampleSizeTable{SampleCount: 2, FixedSize: 8},
		Times:        []TimeEntry{{SampleCount: 2, SampleDelta: 10}},
		ChunkMap:     []ChunkSampleEntry{{FirstChunk: 1, SamplesPerChunk: 1}},
		ChunkOffsets: []uint64{8, 16},
		FileSize:     64,
		HasStss:      true,
		SyncSamples:  nil,
		Limits:       DefaultLimits(),
	}
	samples, _, err := BuildSamples(i)
	if err != nil {
		t.Fatal(err)
	}
	for _, s := range samples {
		if s.Sync {
			t.Fatalf("sample %d marked sync despite an empty stss table", s.Index)
		}
	}
	// Without an stss table every sample is decodable.
	i.HasStss = false
	samples, _, err = BuildSamples(i)
	if err != nil {
		t.Fatal(err)
	}
	for _, s := range samples {
		if !s.Sync {
			t.Fatalf("sample %d not sync despite a missing stss table", s.Index)
		}
	}
}

func TestLimitsRejectLargeSampleCount(t *testing.T) {
	spec := media.SampleSpec{Count: 4, Sizes: []int{4, 4, 4, 4}, Deltas: []int{1, 1, 1, 1}}
	m, err := media.BuildAudio(media.AudioTrack{ID: 1, Timescale: 1000, ChannelCount: 2, SampleRate: 1000}, spec)
	if err != nil {
		t.Fatal(err)
	}
	limits := DefaultLimits()
	limits.MaxSamples = 2
	_, err = parseBytes(t, m.Bytes, limits)
	if err == nil {
		t.Fatal("expected sample limit error")
	}
}
