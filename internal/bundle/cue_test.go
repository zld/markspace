package bundle

import (
	"testing"

	"medialint/internal/model"
)

// tb at 90 kHz keeps the test numbers readable as seconds/90000.
func testConfig(t *testing.T, sits ...Language) Config {
	t.Helper()
	tb, err := model.NewTimebase(90_000)
	if err != nil {
		t.Fatal(err)
	}
	return Config{
		Timebase: tb,
		Video: []VideoSegment{
			{Interval: model.Interval{Start: 0, End: 90_000}, Bytes: model.ByteRange{Start: 0, End: 1000}},
			{Interval: model.Interval{Start: 90_000, End: 180_000}, Bytes: model.ByteRange{Start: 1000, End: 2000}},
			{Interval: model.Interval{Start: 180_000, End: 270_000}, Bytes: model.ByteRange{Start: 2000, End: 3000}},
		},
		Languages: sits,
		Expectations: []CueExpectation{
			{Kind: TrackSubtitle, Video: model.Interval{Start: 0, End: 90_000}, Tolerance: 0},
			{Kind: TrackDialogue, Video: model.Interval{Start: 90_000, End: 180_000}, Tolerance: 100},
			{Kind: TrackSound, Video: model.Interval{Start: 180_000, End: 270_000}, Tolerance: 0},
		},
	}
}

func goodLanguage() Language {
	return Language{Tag: "en-US", Tracks: []Track{
		{Kind: TrackSubtitle, Cues: []model.Interval{{Start: 1000, End: 2000}}},
		{Kind: TrackDialogue, Cues: []model.Interval{{Start: 90_000, End: 95_000}}},
		{Kind: TrackSound, Cues: []model.Interval{{Start: 180_000, End: 181_000}}},
	}}
}

func codes(errs []*model.Error) map[model.Code]int {
	m := map[model.Code]int{}
	for _, e := range errs {
		m[e.Code]++
	}
	return m
}

func TestValidBundle(t *testing.T) {
	res, err := Validate(testConfig(t, goodLanguage()))
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Findings) != 0 {
		t.Fatalf("unexpected findings: %v", res.Findings)
	}
	if res.PerLanguage["en-US"][model.SeverityError] != 0 {
		t.Fatalf("per-language=%v", res.PerLanguage)
	}
}

func TestSubtitleDriftMapsToVideoBytes(t *testing.T) {
	lang := goodLanguage()
	lang.Tracks[0].Cues[0] = model.Interval{Start: 100_000, End: 101_000} // strays into segment 2
	res, err := Validate(testConfig(t, lang))
	if err != nil {
		t.Fatal(err)
	}
	if codes(res.Findings)[model.CodeCueSubtitleDrift] == 0 {
		t.Fatalf("expected subtitle drift: %v", res.Findings)
	}
	if len(res.Affected) != 1 || res.Affected[0] != (model.ByteRange{Start: 1000, End: 2000}) {
		t.Fatalf("affected=%v, want the second segment's bytes", res.Affected)
	}
	// Deviation is the cue's trailing excess past the expected end:
	// 101_000 - 90_000 = 11_000 ticks.
	for _, e := range res.Findings {
		if e.Code == model.CodeCueSubtitleDrift && e.TimeDeviation != 11_000 {
			t.Errorf("time deviation=%d want 11000", e.TimeDeviation)
		}
	}
}

func TestToleranceBoundary(t *testing.T) {
	lang := goodLanguage()
	// Dialogue expectation is [90000,180000) with tolerance 100.
	lang.Tracks[1].Cues[0] = model.Interval{Start: 180_050, End: 180_100}
	res, _ := Validate(testConfig(t, lang))
	if codes(res.Findings)[model.CodeCueDialogueDrift] != 0 {
		t.Fatalf("deviation at tolerance must pass: %v", res.Findings)
	}
	lang.Tracks[1].Cues[0] = model.Interval{Start: 180_101, End: 180_200}
	res, _ = Validate(testConfig(t, lang))
	if codes(res.Findings)[model.CodeCueDialogueDrift] == 0 {
		t.Fatalf("deviation past tolerance must fail: %v", res.Findings)
	}
}

func TestSoundDriftAndAffectedRange(t *testing.T) {
	lang := goodLanguage()
	// Move the sound cue back into the previous (video) segment so it is
	// in-timeline but far from its expected [180000,270000) interval.
	lang.Tracks[2].Cues[0] = model.Interval{Start: 100_000, End: 100_500}
	res, _ := Validate(testConfig(t, lang))
	if codes(res.Findings)[model.CodeCueSoundDrift] == 0 {
		t.Fatalf("expected sound drift: %v", res.Findings)
	}
	if len(res.Affected) == 0 {
		t.Fatal("sound drift must identify an affected range")
	}
}

func TestMissingTrack(t *testing.T) {
	lang := goodLanguage()
	lang.Tracks = lang.Tracks[:2] // drop sound
	res, _ := Validate(testConfig(t, lang))
	if codes(res.Findings)[model.CodeCueMissing] == 0 {
		t.Fatalf("expected missing track: %v", res.Findings)
	}
	// The missing sound track maps precisely to its expected segment.
	if len(res.Affected) != 1 || res.Affected[0] != (model.ByteRange{Start: 2000, End: 3000}) {
		t.Fatalf("missing track affected=%v, want third segment", res.Affected)
	}
}

func TestDuplicateTrackAndLanguage(t *testing.T) {
	lang := goodLanguage()
	lang.Tracks = append(lang.Tracks, Track{Kind: TrackSubtitle})
	cfg := testConfig(t, lang, goodLanguage())
	res, _ := Validate(cfg)
	if codes(res.Findings)[model.CodeCueDuplicate] == 0 {
		t.Fatalf("expected duplicate findings: %v", res.Findings)
	}
}

func TestOverlappingCues(t *testing.T) {
	lang := goodLanguage()
	lang.Tracks[0].Cues = []model.Interval{{Start: 1000, End: 5000}, {Start: 4000, End: 6000}}
	res, _ := Validate(testConfig(t, lang))
	if codes(res.Findings)[model.CodeCueOverlap] == 0 {
		t.Fatalf("expected overlap: %v", res.Findings)
	}
}

func TestInvalidAndOutOfTimelineCues(t *testing.T) {
	lang := goodLanguage()
	lang.Tracks[0].Cues = []model.Interval{{Start: 5000, End: 5000}, {Start: 270_000, End: 280_000}}
	res, _ := Validate(testConfig(t, lang))
	if codes(res.Findings)[model.CodeCueInvalidInterval] < 2 {
		t.Fatalf("expected two invalid intervals: %v", res.Findings)
	}
}

func TestConfigErrors(t *testing.T) {
	cfg := testConfig(t)
	if _, err := Validate(cfg); err != nil {
		t.Fatalf("empty language list should be valid: %v", err)
	}
	cfg.Video = nil
	if _, err := Validate(cfg); err == nil {
		t.Fatal("expected error for no video")
	}
	cfg = testConfig(t)
	cfg.Video[1].Interval.Start = 50_000 // overlap
	if _, err := Validate(cfg); err == nil {
		t.Fatal("expected overlap config error")
	}
	cfg = testConfig(t)
	cfg.Timebase = model.Timebase{}
	if _, err := Validate(cfg); err == nil {
		t.Fatal("expected missing timebase error")
	}
}

func TestDeterministicFindings(t *testing.T) {
	lang := goodLanguage()
	lang.Tracks[0].Cues = []model.Interval{{Start: 100_000, End: 101_000}, {Start: 50_000, End: 51_000}}
	cfg := testConfig(t, lang)
	a, _ := Validate(cfg)
	b, _ := Validate(cfg)
	if len(a.Findings) != len(b.Findings) {
		t.Fatal("finding count differs")
	}
	for i := range a.Findings {
		if a.Findings[i].Digest() != b.Findings[i].Digest() {
			t.Fatalf("digest %d unstable", i)
		}
	}
}
