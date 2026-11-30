package manifest_test

import (
	"testing"

	"regress/internal"
	"regress/internal/fixture"
	fmp4 "regress/internal/mp4"
	"regress/internal/manifest"
)

func parseDefault(t *testing.T) (*manifest.Manifest, *fmp4.Segment) {
	t.Helper()
	m := fixture.DefaultManifest()
	mm, err := manifest.Parse(m)
	if err != nil {
		t.Fatalf("parse manifest: %v", err)
	}
	data, err := fixture.BuildMedia(fixture.DefaultMedia())
	if err != nil {
		t.Fatal(err)
	}
	seg, err := fmp4.Parse(data)
	if err != nil {
		t.Fatal(err)
	}
	return mm, seg
}

func TestParseDefaultManifest(t *testing.T) {
	mm, _ := parseDefault(t)
	if len(mm.Tracks) != 3 {
		t.Fatalf("tracks = %d", len(mm.Tracks))
	}
	if len(mm.Representations) != 2 {
		t.Fatalf("reps = %d", len(mm.Representations))
	}
	if v, ok := mm.TrackID("v1"); !ok || v.Kind != manifest.KindVideo || v.MediaTrackID != 1 {
		t.Fatalf("v1 = %+v, %v", v, ok)
	}
	if a, _ := mm.TrackID("a1"); a.Layout != "stereo" || a.SampleRate != 48000 {
		t.Fatalf("a1 = %+v", a)
	}
}

func TestParseRejectsMalformed(t *testing.T) {
	cases := map[string]string{
		"unknown field":   `{"version":1,"bogus":true}`,
		"bad version":     `{"version":9,"tracks":[]}`,
		"no tracks":       `{"version":1,"tracks":[],"representations":[]}`,
		"trailing data":   `{"version":1}{"x":1}`,
		"missing kind":    `{"version":1,"tracks":[{"id":"v","media_track_id":1,"timescale":90000}]}`,
	}
	for name, raw := range cases {
		if _, err := manifest.Parse([]byte(raw)); err == nil {
			t.Errorf("%s: expected error", name)
		}
	}
}

func TestParseNegativeDuration(t *testing.T) {
	raw := []byte(`{"version":1,
	"tracks":[{"id":"v1","media_track_id":1,"kind":"video","timescale":90000,"width":1920,"height":1080}],
	"representations":[{"id":"r","track":"v1","bandwidth_bps":100,
	  "segments":[{"index":0,"start_ticks":0,"duration_ticks":90000,"fragment":0,"keyframe":true},
	              {"index":1,"start_ticks":90000,"duration_ticks":-1,"fragment":1,"keyframe":true}]}]}`)
	_, err := manifest.Parse(raw)
	if core.CodeOf(err) != core.CodeNegativeDuration {
		t.Fatalf("code = %q, want %q", core.CodeOf(err), core.CodeNegativeDuration)
	}
}

func TestCompareGoodCaseIsExact(t *testing.T) {
	mm, seg := parseDefault(t)
	rep, err := manifest.Compare(mm, seg, manifest.DefaultTolerance())
	if err != nil {
		t.Fatal(err)
	}
	if len(rep.Findings) != 0 {
		t.Fatalf("unexpected findings: %v", rep.Findings)
	}
	if rep.BoundaryMatchRate() != 1 {
		t.Fatalf("boundary rate = %v", rep.BoundaryMatchRate())
	}
	if rep.KeyframeHitRate() != 1 {
		t.Fatalf("keyframe rate = %v", rep.KeyframeHitRate())
	}
	if rep.Segments != 6 { // two video reps x three fragments
		t.Fatalf("segments = %d", rep.Segments)
	}
}

func TestCompareDetectsBoundaryDeviation(t *testing.T) {
	mm, seg := parseDefault(t)
	// Shift the second segment of the 1080p rep by a full second.
	for i := range mm.Representations {
		if mm.Representations[i].Track == "v1" {
			mm.Representations[i].Segments[1].StartTicks += 90000
		}
	}
	rep, err := manifest.Compare(mm, seg, manifest.DefaultTolerance())
	if err != nil {
		t.Fatal(err)
	}
	found := false
	for _, f := range rep.Findings {
		if f.Code == core.CodeBoundaryDeviation {
			found = true
		}
	}
	if !found {
		t.Fatalf("expected boundary deviation, findings: %v", rep.Findings)
	}
	if rep.BoundaryMatchRate() == 1 {
		t.Fatal("boundary rate should be below 1")
	}
}

func TestCompareDetectsMissingKeyframe(t *testing.T) {
	mm, seg := parseDefault(t)
	// Declare a keyframe at the middle of a fragment, where no keyframe
	// sample exists (the fixture keyframes only the first sample).
	for i := range mm.Representations {
		if mm.Representations[i].Track == "v1" {
			s := &mm.Representations[i].Segments[1]
			s.StartTicks = 90000 + 45000
			s.Fragment = 2 // base of fragment 2 is 180000; declared keyframe at 135000 won't hit
		}
	}
	rep, err := manifest.Compare(mm, seg, manifest.DefaultTolerance())
	if err != nil {
		t.Fatal(err)
	}
	var boundary, keyframe bool
	for _, f := range rep.Findings {
		switch f.Code {
		case core.CodeBoundaryDeviation:
			boundary = true
		case core.CodeKeyframeMissing:
			keyframe = true
		}
	}
	if !keyframe {
		t.Fatalf("expected keyframe missing, findings: %v", rep.Findings)
	}
	_ = boundary
}

func TestCompareOutOfRangeFragment(t *testing.T) {
	mm, seg := parseDefault(t)
	mm.Representations[0].Segments[0].Fragment = 99
	rep, err := manifest.Compare(mm, seg, manifest.DefaultTolerance())
	if err != nil {
		t.Fatal(err)
	}
	found := false
	for _, f := range rep.Findings {
		if f.Code == core.CodeSampleOutOfRange {
			found = true
		}
	}
	if !found {
		t.Fatalf("expected out-of-range, findings: %v", rep.Findings)
	}
}

func TestCompareBoundaryEquality(t *testing.T) {
	// A segment whose declared start exactly equals a fragment base must
	// match even with a zero-tolerance comparison in ticks.
	mm, seg := parseDefault(t)
	rep, err := manifest.Compare(mm, seg, manifest.Tolerance{Ticks: 0})
	if err != nil {
		t.Fatal(err)
	}
	if rep.BoundaryMatchRate() != 1 {
		t.Fatalf("rate = %v, findings %v", rep.BoundaryMatchRate(), rep.Findings)
	}
}

func TestCompareDetectsEndBoundaryDeviation(t *testing.T) {
	mm, seg := parseDefault(t)
	// Keep the start but declare a shorter duration: the segment's end no
	// longer matches the fragment's real media end.
	for i := range mm.Representations {
		if mm.Representations[i].Track == "v1" {
			mm.Representations[i].Segments[1].DurationTicks -= 3000
		}
	}
	rep, err := manifest.Compare(mm, seg, manifest.DefaultTolerance())
	if err != nil {
		t.Fatal(err)
	}
	if rep.EndMismatches == 0 {
		t.Fatalf("expected an end mismatch, findings: %v", rep.Findings)
	}
	var seen bool
	for _, c := range rep.Checks {
		if c.Track == "v1" && c.Segment == 1 && !c.EndWithinTol {
			seen = true
		}
	}
	if !seen {
		t.Fatal("check did not record the end mismatch")
	}
}

func TestCompareGoodCaseEndBoundariesExact(t *testing.T) {
	mm, seg := parseDefault(t)
	rep, err := manifest.Compare(mm, seg, manifest.DefaultTolerance())
	if err != nil {
		t.Fatal(err)
	}
	if rep.EndMismatches != 0 {
		t.Fatalf("good case end mismatches = %d", rep.EndMismatches)
	}
	for _, c := range rep.Checks {
		if !c.EndWithinTol {
			t.Fatalf("end not within tolerance: %+v", c)
		}
		if c.EndActualNs-c.EndDeclaredNs != 0 {
			t.Fatalf("end delta = %d", c.EndActualNs-c.EndDeclaredNs)
		}
	}
}

func TestCompareDetectsAudioFormatConflict(t *testing.T) {
	mm, seg := parseDefault(t)
	// Declare a 5.1 layout on a stereo track and a mismatched sample rate.
	for i := range mm.Tracks {
		if mm.Tracks[i].ID == "a1" {
			mm.Tracks[i].Layout = "5.1"
			mm.Tracks[i].SampleRate = 44100
		}
	}
	rep, err := manifest.Compare(mm, seg, manifest.DefaultTolerance())
	if err != nil {
		t.Fatal(err)
	}
	var layout, rate bool
	for _, f := range rep.Findings {
		if f.Track != "a1" {
			continue
		}
		if f.Detail != "" && contains(f.Detail, "layout") {
			layout = true
		}
		if f.Detail != "" && contains(f.Detail, "sample rate") {
			rate = true
		}
	}
	if !layout || !rate {
		t.Fatalf("expected layout and rate conflicts, got %v", rep.Findings)
	}
}

func TestCompareDetectsColorConflict(t *testing.T) {
	mm, seg := parseDefault(t)
	for i := range mm.Tracks {
		if mm.Tracks[i].ID == "v1" && mm.Tracks[i].Color != nil {
			mm.Tracks[i].Color.Matrix = 9
		}
	}
	rep, err := manifest.Compare(mm, seg, manifest.DefaultTolerance())
	if err != nil {
		t.Fatal(err)
	}
	found := false
	for _, f := range rep.Findings {
		if f.Track == "v1" && contains(f.Detail, "conflicts") {
			found = true
		}
	}
	if !found {
		t.Fatalf("expected color conflict, got %v", rep.Findings)
	}
}

func contains(s, sub string) bool {
	for i := 0; i+len(sub) <= len(s); i++ {
		if s[i:i+len(sub)] == sub {
			return true
		}
	}
	return false
}
