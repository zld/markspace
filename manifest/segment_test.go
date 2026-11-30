package manifest

import (
	"testing"

	"streamcheck/timeline"
	"streamcheck/transform"
)

func ct(v int64) timeline.Ticks {
	return timeline.Ticks{Value: v, TimeBase: timeline.CommonTimeBase}
}

func buildRenditions() map[string]*timeline.Rendition {
	rends := map[string]*timeline.Rendition{}
	for _, id := range []string{"hi", "lo"} {
		r := &timeline.Rendition{ID: id, Kind: timeline.KindVideo, TimeBase: timeline.CommonTimeBase}
		for seg := 0; seg < 3; seg++ {
			start := int64(seg * 270000)
			r.Segments = append(r.Segments, &timeline.MediaFragment{
				Kind:        timeline.KindVideo,
				CommonStart: ct(start), CommonEnd: ct(start + 270000),
				Samples: []timeline.RawSample{{Keyframe: true}, {Keyframe: false}},
			})
		}
		rends[id] = r
	}
	return rends
}

func alignReport() transform.AlignmentReport {
	rep := transform.AlignmentReport{PerRendition: map[string][]transform.Boundary{}}
	for seg := 0; seg < 3; seg++ {
		start := int64(seg * 270000)
		b := transform.Boundary{Index: seg, CommonStart: start, CommonEnd: start + 270000}
		rep.Boundaries = append(rep.Boundaries, b)
		for _, id := range []string{"hi", "lo"} {
			rep.PerRendition[id] = append(rep.PerRendition[id], b)
		}
	}
	return rep
}

func TestBuildThreeSegmentsTwoRenditions(t *testing.T) {
	m, err := Build(buildRenditions(), alignReport(), DefaultPlanConfig(), timeline.Stats{})
	if err != nil {
		t.Fatal(err)
	}
	if m.SegmentCount != 3 || len(m.RenditionIDs) != 2 {
		t.Fatalf("segments=%d renditions=%d", m.SegmentCount, len(m.RenditionIDs))
	}
	for _, s := range m.Segments {
		if len(s.Files) != 2 {
			t.Fatalf("segment %d files=%d, want 2", s.Index, len(s.Files))
		}
		if !s.Files["hi"].Keyframe {
			t.Fatal("manifest admitted a non-keyframe cut")
		}
	}
}

func TestBuildRejectsWhenAlignmentRejected(t *testing.T) {
	bad := alignReport()
	bad.Rejected = true
	bad.RejectReason = "test failure"
	if _, err := Build(buildRenditions(), bad, DefaultPlanConfig(), timeline.Stats{}); err == nil {
		t.Fatal("rejected alignment must not produce a manifest")
	}
}

func TestSummaryFieldOrderAndValues(t *testing.T) {
	m, _ := Build(buildRenditions(), alignReport(), DefaultPlanConfig(), timeline.Stats{
		FrameHash: "abc", SegmentHash: "def", PixelMean: 100.5, AudioPeakDBFS: -3.25,
	})
	s := Summary(m)
	wantKeys := []string{
		"segment_count=3", "renditions=2", "alignment_error_ticks=0",
		"frame_hash=abc", "segment_hash=def", "pixel_mean=100.5000",
		"audio_peak_dbfs=-3.2500",
	}
	for _, k := range wantKeys {
		if !containsLine(s, k) {
			t.Fatalf("summary missing %q\n%s", k, s)
		}
	}
}

func containsLine(text, line string) bool {
	for _, l := range splitLines(text) {
		if l == line {
			return true
		}
	}
	return false
}

func splitLines(text string) []string {
	var out []string
	cur := ""
	for _, r := range text {
		if r == '\n' {
			out = append(out, cur)
			cur = ""
		} else {
			cur += string(r)
		}
	}
	return out
}
