package manifest

import (
	"strings"
	"testing"

	"mediad/internal/errorsx"
)

func TestParseHLSBasic(t *testing.T) {
	src := "#EXTM3U\n#EXT-X-VERSION:7\n#EXT-X-TARGETDURATION:2\n" +
		"#EXT-X-MEDIA-SEQUENCE:100\n#EXTINF:2.0,\nseg100.m4s\n" +
		"#EXT-X-DISCONTINUITY\n#EXTINF:2.000,\nseg101.m4s\n" +
		"#EXT-X-BYTERANGE:128@256\n#EXTINF:1.5,\nseg102.m4s\n#EXT-X-ENDLIST\n"
	pl, err := ParseHLS(strings.NewReader(src), "in/master.m3u8", DefaultLimits())
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if pl.Kind != "hls" || pl.TargetBps != DefaultTargetBps {
		t.Fatalf("unexpected playlist header: %+v", pl)
	}
	rep := pl.Representations[0]
	if len(rep.Segments) != 3 {
		t.Fatalf("want 3 segments, got %d", len(rep.Segments))
	}
	if rep.Segments[0].Index != 100 || rep.Segments[2].Index != 102 {
		t.Fatalf("media sequence not honored: %+v", rep.Segments)
	}
	if !rep.Segments[1].Discontinuity {
		t.Fatal("discontinuity flag not propagated")
	}
	if rep.Segments[2].Range == nil || rep.Segments[2].Range.Offset != 256 ||
		rep.Segments[2].Range.Length != 128 {
		t.Fatalf("byte range not parsed: %+v", rep.Segments[2].Range)
	}
	wantStart := []int64{0, 2_000_000_000, 4_000_000_000}
	wantDur := []int64{2_000_000_000, 2_000_000_000, 1_500_000_000}
	for i, seg := range rep.Segments {
		if seg.StartNanos != wantStart[i] || seg.DurationNanos != wantDur[i] {
			t.Fatalf("segment %d timeline got start=%d dur=%d", i, seg.StartNanos, seg.DurationNanos)
		}
	}
}

func TestParseHLSStructuredErrors(t *testing.T) {
	cases := []struct {
		name string
		src  string
		cat  errorsx.Category
		seg  int
	}{
		{"invalid duration", "#EXTM3U\n#EXTINF:-1,\nseg1.m4s\n", errorsx.CatInvalidDuration, 0},
		{"missing header", "#EXTINF:2,\nseg1.m4s\n", errorsx.CatMalformed, -1},
		{"no segments", "#EXTM3U\n#EXT-X-ENDLIST\n", errorsx.CatMissingSegment, -1},
		{"duplicate media sequence",
			"#EXTM3U\n#EXT-X-MEDIA-SEQUENCE:5\n#EXT-X-MEDIA-SEQUENCE:7\n#EXTINF:2,\ns.m4s\n",
			errorsx.CatTimeRegress, 7},
		{"bad byte range", "#EXTM3U\n#EXT-X-BYTERANGE:0@10\n#EXTINF:2,\ns.m4s\n",
			errorsx.CatBoxBoundary, 0},
		{"uri without extinf", "#EXTM3U\norphan.m4s\n", errorsx.CatMalformed, 0},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_, err := ParseHLS(strings.NewReader(tc.src), "in/bad.m3u8", DefaultLimits())
			se, ok := errorsx.AsError(err)
			if !ok {
				t.Fatalf("want structured error, got %v", err)
			}
			if se.Category != tc.cat || se.Segment != tc.seg || se.Path != "in/bad.m3u8" {
				t.Fatalf("got cat=%s seg=%d path=%s, want %s/%d", se.Category, se.Segment, se.Path, tc.cat, tc.seg)
			}
		})
	}
}

func TestParseHLSDurationLimit(t *testing.T) {
	lim := DefaultLimits()
	lim.MaxSegmentNanos = 1_000_000_000
	_, err := ParseHLS(strings.NewReader("#EXTM3U\n#EXTINF:2.0,\nseg.m4s\n"),
		"in/long.m3u8", lim)
	if !errorsx.Is(err, errorsx.CatInvalidDuration) {
		t.Fatalf("want invalid_duration, got %v", err)
	}
}

func TestResolveLocalRejectsEscape(t *testing.T) {
	pl, err := ParseHLS(strings.NewReader("#EXTM3U\n#EXTINF:2.0,\n../../etc/passwd\n"),
		"work/in/m.m3u8", DefaultLimits())
	if err != nil {
		t.Fatalf("parse: %v", err)
	}
	if err := pl.ResolveLocal("work"); !errorsx.Is(err, errorsx.CatPathEscape) {
		t.Fatalf("want path_escape, got %v", err)
	}
	pl2, _ := ParseHLS(strings.NewReader("#EXTM3U\n#EXTINF:2.0,\nseg/ok.m4s\n"),
		"work/in/m.m3u8", DefaultLimits())
	if err := pl2.ResolveLocal("work"); err != nil {
		t.Fatalf("valid path rejected: %v", err)
	}
	if got := pl2.Representations[0].Segments[0].ResolvedPath; got != "work/in/seg/ok.m4s" {
		t.Fatalf("resolved path = %q", got)
	}
}
