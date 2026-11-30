package manifest

import (
	"strings"
	"testing"

	"mediad/internal/errorsx"
)

const dashOK = `<?xml version="1.0" encoding="UTF-8"?>
<MPD xmlns="urn:mpeg:dash:schema:mpd:2011">
  <Period id="0">
    <AdaptationSet contentType="video">
      <Representation id="video-800" bandwidth="800000">
        <SegmentTemplate timescale="1000" startNumber="1" media="$RepresentationID$/seg-$Number$.m4s">
          <SegmentTimeline>
            <S t="0" d="2000" r="2"/>
            <S d="1500"/>
          </SegmentTimeline>
        </SegmentTemplate>
      </Representation>
    </AdaptationSet>
  </Period>
</MPD>`

func TestParseDASHTemplate(t *testing.T) {
	pl, err := ParseDASH(strings.NewReader(dashOK), "in/master.mpd", DefaultLimits())
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if pl.Kind != "dash" || pl.TargetBps != 800_000 {
		t.Fatalf("unexpected header: %+v", pl)
	}
	rep := pl.Representations[0]
	if rep.Timescale != 1000 || rep.ID != "video-800" {
		t.Fatalf("representation header wrong: %+v", rep)
	}
	if len(rep.Segments) != 4 {
		t.Fatalf("want 4 segments (r=2 means 3 repeats), got %d", len(rep.Segments))
	}
	first := rep.Segments[0]
	if first.Index != 1 || first.URI != "video-800/seg-1.m4s" {
		t.Fatalf("template expansion wrong: %+v", first)
	}
	wantStart := []int64{0, 2_000_000_000, 4_000_000_000, 6_000_000_000}
	wantDur := []int64{2_000_000_000, 2_000_000_000, 2_000_000_000, 1_500_000_000}
	for i, seg := range rep.Segments {
		if seg.StartNanos != wantStart[i] || seg.DurationNanos != wantDur[i] {
			t.Fatalf("seg %d: got start=%d dur=%d", i, seg.StartNanos, seg.DurationNanos)
		}
	}
}

const dashList = `<?xml version="1.0"?>
<MPD xmlns="urn:mpeg:dash:schema:mpd:2011">
  <Period>
    <AdaptationSet>
      <Representation id="r0" bandwidth="800000">
        <SegmentList timescale="1000" startNumber="10">
          <SegmentURL media="a.m4s" mediaRange="0-999"/>
          <SegmentURL media="b.m4s"/>
        </SegmentList>
      </Representation>
    </AdaptationSet>
  </Period>
</MPD>`

func TestParseDASHList(t *testing.T) {
	pl, err := ParseDASH(strings.NewReader(dashList), "in/m.mpd", DefaultLimits())
	if err != nil {
		t.Fatalf("unexpected: %v", err)
	}
	segs := pl.Representations[0].Segments
	if len(segs) != 2 || segs[0].Index != 10 || segs[1].Index != 11 {
		t.Fatalf("list sequence wrong: %+v", segs)
	}
	if segs[0].Range == nil || segs[0].Range.Length != 1000 || segs[0].Range.Offset != 0 {
		t.Fatalf("mediaRange wrong: %+v", segs[0].Range)
	}
}

func TestParseDASHErrors(t *testing.T) {
	wrap := func(body string) string {
		return `<MPD xmlns="urn:mpeg:dash:schema:mpd:2011"><Period><AdaptationSet>` +
			`<Representation id="r" bandwidth="800000">` + body +
			`</Representation></AdaptationSet></Period></MPD>`
	}
	cases := []struct {
		name string
		mpd  string
		cat  errorsx.Category
	}{
		{"bad xml", "<MPD>", errorsx.CatMalformed},
		{"regression", wrap(`<SegmentTemplate timescale="1000" media="s$Number$.m4s"><SegmentTimeline><S t="100" d="2000"/><S t="50" d="2000"/></SegmentTimeline></SegmentTemplate>`),
			errorsx.CatTimeRegress},
		{"bad duration", wrap(`<SegmentTemplate timescale="1000" media="s$Number$.m4s"><SegmentTimeline><S d="0"/></SegmentTimeline></SegmentTemplate>`),
			errorsx.CatInvalidDuration},
		{"no timeline", wrap(`<SegmentTemplate timescale="1000" media="s$Number$.m4s"></SegmentTemplate>`),
			errorsx.CatMalformed},
		{"bad range", wrap(`<SegmentList timescale="1000"><SegmentURL media="a" mediaRange="9-3"/></SegmentList>`),
			errorsx.CatBoxBoundary},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_, err := ParseDASH(strings.NewReader(tc.mpd), "in/bad.mpd", DefaultLimits())
			if !errorsx.Is(err, tc.cat) {
				t.Fatalf("want %s, got %v", tc.cat, err)
			}
			se, _ := errorsx.AsError(err)
			if se.Path != "in/bad.mpd" || se.Segment < -1 {
				t.Fatalf("error positioning wrong: %+v", se)
			}
		})
	}
}

func TestParseDASHEmptyPeriod(t *testing.T) {
	_, err := ParseDASH(strings.NewReader(`<MPD xmlns="urn:mpeg:dash:schema:mpd:2011"/>`),
		"in/e.mpd", DefaultLimits())
	if !errorsx.Is(err, errorsx.CatMalformed) {
		t.Fatalf("want malformed, got %v", err)
	}
}
