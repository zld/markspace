package manifest

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"mediasync/model"
)

func writeFile(t *testing.T, path, content string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
}

func TestParseHLSValidAndDurations(t *testing.T) {
	dir := t.TempDir()
	writeFile(t, filepath.Join(dir, "seg0.m4s"), "x")
	writeFile(t, filepath.Join(dir, "seg1.m4s"), "x")
	playlist := "#EXTM3U\n#EXT-X-TARGETDURATION:2\n#EXTINF:2.0,\nseg0.m4s\n#EXTINF:1.5,\nseg1.m4s\n#EXT-X-ENDLIST\n"
	mp := filepath.Join(dir, "index.m3u8")
	writeFile(t, mp, playlist)

	pl, err := ParseHLS(mp)
	if err != nil {
		t.Fatal(err)
	}
	if pl.Kind != KindHLS || len(pl.References) != 2 {
		t.Fatalf("unexpected playlist: %+v", pl)
	}
	if pl.References[0].DurationNS != 2_000_000_000 ||
		pl.References[1].StartNS != 2_000_000_000 ||
		pl.References[1].DurationNS != 1_500_000_000 {
		t.Fatalf("timeline math wrong: %+v", pl.References)
	}
}

func TestParseHLSRejectsTraversal(t *testing.T) {
	dir := t.TempDir()
	playlist := "#EXTM3U\n#EXTINF:2.0,\n../escape.m4s\n#EXT-X-ENDLIST\n"
	mp := filepath.Join(dir, "index.m3u8")
	writeFile(t, mp, playlist)

	_, err := ParseHLS(mp)
	me := model.AsMediaError(err)
	if me == nil || me.Category != model.CatPathTraversal {
		t.Fatalf("want PATH_TRAVERSAL, got %v", err)
	}
	if me.Offset < 1 {
		t.Fatal("source line not annotated")
	}
}

func TestParseHLSInvalidDuration(t *testing.T) {
	dir := t.TempDir()
	playlist := "#EXTM3U\n#EXTINF:0,\nseg0.m4s\n#EXT-X-ENDLIST\n"
	mp := filepath.Join(dir, "index.m3u8")
	writeFile(t, mp, playlist)
	if _, err := ParseHLS(mp); model.AsMediaError(err) == nil ||
		model.AsMediaError(err).Category != model.CatInvalidDuration {
		t.Fatalf("want INVALID_DURATION, got %v", err)
	}
}

func TestParseDASHSegmentTimeline(t *testing.T) {
	dir := t.TempDir()
	// chunk-$Number$.m4s: numbers 1..3 with one repeat on the second S entry.
	for _, n := range []string{"1", "2", "3"} {
		writeFile(t, filepath.Join(dir, "chunk-"+n+".m4s"), "x")
	}
	mpd := `<MPD xmlns="urn:mpeg:dash:schema:mpd:2011">
<Period><SegmentTemplate media="chunk-$Number$.m4s" timescale="1000" startNumber="1">
<SegmentTimeline>
<S t="0" d="1000"/>
<S d="2000" r="1"/>
</SegmentTimeline>
</SegmentTemplate></Period></MPD>`
	mp := filepath.Join(dir, "manifest.mpd")
	writeFile(t, mp, mpd)

	pl, err := ParseDASH(mp)
	if err != nil {
		t.Fatal(err)
	}
	if pl.Timescale != 1000 || len(pl.References) != 3 {
		t.Fatalf("unexpected refs: %+v", pl.References)
	}
	wantStart := []int64{0, 1_000_000_000, 3_000_000_000}
	wantDur := []int64{1_000_000_000, 2_000_000_000, 2_000_000_000}
	for i, ref := range pl.References {
		if ref.StartNS != wantStart[i] || ref.DurationNS != wantDur[i] {
			t.Fatalf("ref %d got start=%d dur=%d", i, ref.StartNS, ref.DurationNS)
		}
	}
}

func TestParseDASHRejectsTraversalAndBadDuration(t *testing.T) {
	dir := t.TempDir()
	mpd := `<MPD xmlns="urn:mpeg:dash:schema:mpd:2011">
<Period><SegmentTemplate media="../$Number$.m4s" timescale="1000">
<SegmentTimeline><S t="0" d="1000"/></SegmentTimeline>
</SegmentTemplate></Period></MPD>`
	mp := filepath.Join(dir, "manifest.mpd")
	writeFile(t, mp, mpd)
	if _, err := ParseDASH(mp); model.AsMediaError(err) == nil ||
		model.AsMediaError(err).Category != model.CatPathTraversal {
		t.Fatalf("want PATH_TRAVERSAL, got %v", err)
	}

	mpd2 := strings.ReplaceAll(mpd, "../$Number$.m4s", "ok-$Number$.m4s")
	mpd2 = strings.ReplaceAll(mpd2, `d="1000"`, `d="0"`)
	writeFile(t, mp, mpd2)
	if _, err := ParseDASH(mp); model.AsMediaError(err) == nil ||
		model.AsMediaError(err).Category != model.CatInvalidDuration {
		t.Fatalf("want INVALID_DURATION, got %v", err)
	}
}
