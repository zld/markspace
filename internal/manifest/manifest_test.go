package manifest

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func write(t *testing.T, dir, name, content string) string {
	t.Helper()
	p := filepath.Join(dir, name)
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
	return p
}

func TestParseHLS(t *testing.T) {
	dir := t.TempDir()
	write(t, dir, "seg0.ts", "x")
	write(t, dir, "seg1.ts", "x")
	m := write(t, dir, "index.m3u8", `#EXTM3U
#EXT-X-MEDIA-SEQUENCE:7
#EXTINF:6.006,
seg0.ts
#EXT-X-DISCONTINUITY
#EXTINF:4.0,
seg1.ts
`)
	pl, err := Parse(dir, m)
	if err != nil {
		t.Fatal(err)
	}
	if pl.MediaSequence != 7 {
		t.Fatalf("media sequence=%d, want 7", pl.MediaSequence)
	}
	if len(pl.Segments) != 2 {
		t.Fatalf("segments=%d, want 2", len(pl.Segments))
	}
	s0 := pl.Segments[0]
	if s0.Duration.Ticks != 6006 || s0.Duration.Base.Den != 1000 {
		t.Fatalf("EXTINF parsed as %v", s0.Duration)
	}
	if s0.Line != 4 {
		t.Fatalf("line=%d, want 4", s0.Line)
	}
	if !pl.Segments[1].Discontinuity {
		t.Fatal("discontinuity not tracked")
	}
}

func TestHLSMissingSegment(t *testing.T) {
	dir := t.TempDir()
	m := write(t, dir, "index.m3u8", "#EXTM3U\n#EXTINF:1.0,\ngone.ts\n")
	_, err := Parse(dir, m)
	if err == nil || !strings.Contains(err.Error(), "gone.ts") || !strings.Contains(err.Error(), "offset=3") {
		t.Fatalf("want missing-segment error with line, got %v", err)
	}
}

func TestHLSEscapeRoot(t *testing.T) {
	dir := t.TempDir()
	write(t, dir, "sub/seg.ts", "x")
	m := write(t, dir, "sub/index.m3u8", "#EXTM3U\n#EXTINF:1.0,\n../seg.ts\n")
	write(t, dir, "seg.ts", "x")
	// ../seg.ts from sub/ resolves inside root: allowed.
	if _, err := Parse(dir, m); err != nil {
		t.Fatalf("in-root parent ref should pass: %v", err)
	}
	bad := write(t, dir, "sub/evil.m3u8", "#EXTM3U\n#EXTINF:1.0,\n../../etc/passwd\n")
	if _, err := Parse(dir, bad); err == nil || !strings.Contains(err.Error(), "escapes") {
		t.Fatalf("want escape rejection, got %v", err)
	}
	remote := write(t, dir, "sub/remote.m3u8", "#EXTM3U\n#EXTINF:1.0,\nhttps://x/y.ts\n")
	if _, err := Parse(dir, remote); err == nil {
		t.Fatal("remote URI should be rejected")
	}
}

func TestParseDASH(t *testing.T) {
	dir := t.TempDir()
	write(t, dir, "v1-1.m4s", "x")
	write(t, dir, "v1-2.m4s", "x")
	write(t, dir, "v2-1.m4s", "x")
	write(t, dir, "v2-2.m4s", "x")
	m := write(t, dir, "index.mpd", `<?xml version="1.0"?>
<MPD type="static">
  <Period>
    <AdaptationSet>
      <Representation id="v1">
        <SegmentTemplate timescale="90000" media="$RepresentationID$-$Number$.m4s" startNumber="1">
          <SegmentTimeline>
            <S t="0" d="180000" r="1"/>
          </SegmentTimeline>
        </SegmentTemplate>
      </Representation>
      <Representation id="v2">
        <SegmentTemplate timescale="90000" media="$RepresentationID$-$Number$.m4s" startNumber="1">
          <SegmentTimeline>
            <S t="0" d="180000"/>
            <S d="180000"/>
          </SegmentTimeline>
        </SegmentTemplate>
      </Representation>
    </AdaptationSet>
  </Period>
</MPD>`)
	pl, err := Parse(dir, m)
	if err != nil {
		t.Fatal(err)
	}
	if len(pl.Segments) != 4 {
		t.Fatalf("segments=%d, want 4", len(pl.Segments))
	}
	if pl.Segments[0].Track != "v1" || pl.Segments[2].Track != "v2" {
		t.Fatalf("tracks wrong: %+v", pl.Segments)
	}
	if pl.Segments[0].Duration.Ticks != 180000 || pl.Segments[0].Duration.Base.Den != 90000 {
		t.Fatalf("duration=%v", pl.Segments[0].Duration)
	}
	if pl.Segments[0].XMLPath != "/MPD/Period[0]/AdaptationSet[0]/Representation[0]" {
		t.Fatalf("xpath=%s", pl.Segments[0].XMLPath)
	}
}

func TestDASHMissingSegment(t *testing.T) {
	dir := t.TempDir()
	m := write(t, dir, "index.mpd", `<MPD type="static"><Period><AdaptationSet>
<Representation id="v1"><SegmentTemplate timescale="90000" media="$RepresentationID$-$Number$.m4s">
<SegmentTimeline><S t="0" d="100"/></SegmentTimeline></SegmentTemplate></Representation>
</AdaptationSet></Period></MPD>`)
	_, err := Parse(dir, m)
	if err == nil || !strings.Contains(err.Error(), "Representation[0]") {
		t.Fatalf("want XML path in error, got %v", err)
	}
}

func TestParseDecimal(t *testing.T) {
	d, err := parseDecimal("6.006")
	if err != nil {
		t.Fatal(err)
	}
	if d.Ticks != 6006 || d.Base.Den != 1000 {
		t.Fatalf("got %v", d)
	}
	if _, err := parseDecimal("1.2.3"); err == nil {
		t.Fatal("bad decimal accepted")
	}
}
