package manifest

import (
	"context"
	"errors"
	"testing"

	"archive-lab/internal/media"
)

const normalMPD = `<?xml version="1.0"?>
<MPD type="static" mediaPresentationDuration="PT8S">
  <Period duration="PT8S">
    <AdaptationSet mimeType="video/mp4" codecs="avc1.4d401f">
      <SegmentTemplate timescale="1000" media="seg/$Number$.m4s"
        initialization="init.mp4" startNumber="1">
        <SegmentTimeline>
          <S t="0" d="4000"/>
          <S d="4000"/>
        </SegmentTimeline>
      </SegmentTemplate>
      <Representation id="v0" bandwidth="800000"/>
    </AdaptationSet>
  </Period>
</MPD>`

func TestParseDASHTimeline(t *testing.T) {
	root := t.TempDir()
	path := writeFile(t, root, "normal.mpd", normalMPD)
	pl, err := ParseDASH(context.Background(), root, path)
	if err != nil {
		t.Fatal(err)
	}
	if pl.Kind != KindDASH || len(pl.Representations) != 1 {
		t.Fatalf("shape: %+v", pl)
	}
	rep := pl.Representations[0]
	if rep.Timescale != 1000 || rep.InitURI == "" || len(rep.Segments) != 2 {
		t.Fatalf("rep: %+v", rep)
	}
	if rep.Segments[0].URI != root+"/seg/1.m4s" {
		t.Fatalf("template expansion: %q", rep.Segments[0].URI)
	}
	for _, s := range rep.Segments {
		if s.DurationNanos != 4_000_000_000 || s.Loc.SegmentSeq == 0 {
			t.Fatalf("segment: %+v", s)
		}
	}
}

func TestParseDASHStartNumberZero(t *testing.T) {
	root := t.TempDir()
	mpd := `<MPD><Period duration="PT6S"><AdaptationSet>
<SegmentTemplate timescale="1000" media="s$Number$.m4s" startNumber="0">
<SegmentTimeline><S t="0" d="2000"/><S d="2000"/><S d="2000"/></SegmentTimeline>
</SegmentTemplate><Representation id="a"/></AdaptationSet></Period></MPD>`
	path := writeFile(t, root, "zero.mpd", mpd)
	pl, err := ParseDASH(context.Background(), root, path)
	if err != nil {
		t.Fatal(err)
	}
	segs := pl.Representations[0].Segments
	want := []string{root + "/s0.m4s", root + "/s1.m4s", root + "/s2.m4s"}
	for i, s := range segs {
		if s.URI != want[i] {
			t.Fatalf("segment %d URI %q want %q", i, s.URI, want[i])
		}
	}
}

func TestParseDASHFixedDuration(t *testing.T) {
	root := t.TempDir()
	mpd := `<MPD><Period duration="PT6S"><AdaptationSet>
<SegmentTemplate timescale="90000" duration="180000" media="s$Number$.m4s"/>
<Representation id="a" bandwidth="100000"/></AdaptationSet></Period></MPD>`
	path := writeFile(t, root, "fixed.mpd", mpd)
	pl, err := ParseDASH(context.Background(), root, path)
	if err != nil {
		t.Fatal(err)
	}
	segs := pl.Representations[0].Segments
	if len(segs) != 3 {
		t.Fatalf("want 3 segments, got %d", len(segs))
	}
}

func TestParseDASHBadInput(t *testing.T) {
	root := t.TempDir()
	cases := map[string]string{
		"malformed xml":     `<MPD><Period>`,
		"zero timescale":    `<MPD><Period duration="PT4S"><AdaptationSet><SegmentTemplate timescale="0" duration="100" media="x$Number$.m4s"/><Representation id="r"/></AdaptationSet></Period></MPD>`,
		"no period":         `<MPD></MPD>`,
		"no representation": `<MPD><Period><AdaptationSet/></Period></MPD>`,
		"bad duration":      `<MPD><Period duration="P1Y"><AdaptationSet><SegmentTemplate timescale="1000" duration="100" media="x$Number$.m4s"/><Representation id="r"/></AdaptationSet></Period></MPD>`,
		"bad timeline d":    `<MPD><Period><AdaptationSet><SegmentTemplate timescale="1000" media="x$Number$.m4s"><SegmentTimeline><S d="0"/></SegmentTimeline></SegmentTemplate><Representation id="r"/></AdaptationSet></Period></MPD>`,
		"missing media":     `<MPD><Period><AdaptationSet><SegmentTemplate timescale="1000" duration="100"/><Representation id="r"/></AdaptationSet></Period></MPD>`,
		"bad identifier":    `<MPD><Period duration="PT4S"><AdaptationSet><SegmentTemplate timescale="1000" duration="100" media="x$Bandwidth$.m4s"/><Representation id="r"/></AdaptationSet></Period></MPD>`,
	}
	for name, body := range cases {
		path := writeFile(t, root, name+".mpd", body)
		_, err := ParseDASH(context.Background(), root, path)
		var le *media.LocatableError
		if !errors.As(err, &le) {
			t.Fatalf("%s: expected locatable error, got %v", name, err)
		}
	}
	if _, err := ParseDASH(context.Background(), root, root+"/missing.mpd"); err == nil {
		t.Fatal("missing file accepted")
	}
}

func TestXSDuration(t *testing.T) {
	good := map[string]int64{
		"PT8S":      8_000_000_000,
		"PT1M30.5S": 90_500_000_000,
		"P1DT2H":    26 * 3600 * media.NanoPerSecond,
		"PT0.001S":  1_000_000,
	}
	for in, want := range good {
		got, err := parseXSDurationNanos(in)
		if err != nil || got != want {
			t.Fatalf("%s => %d, %v; want %d", in, got, err, want)
		}
	}
	for _, in := range []string{"", "8S", "P1Y", "PT", "P-1D", "PT12"} {
		if _, err := parseXSDurationNanos(in); !errors.Is(err, media.ErrInvalidDuration) {
			t.Fatalf("%s => %v", in, err)
		}
	}
}

func TestExpandTemplate(t *testing.T) {
	got, err := expandTemplate("r-$RepresentationID$-n$Number%05d$.m4s", "v0", 7, 0)
	if err != nil || got != "r-v0-n00007.m4s" {
		t.Fatalf("got %q, %v", got, err)
	}
	if _, err := expandTemplate("x$Foo$.m4s", "r", 1, 0); err == nil {
		t.Fatal("unknown identifier accepted")
	}
	if got, err := expandTemplate("a$$b", "", 0, 0); err != nil || got != "a$b" {
		t.Fatalf("escape: %q %v", got, err)
	}
}
