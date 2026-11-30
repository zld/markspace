package manifest

import (
	"os"
	"path/filepath"
	"testing"

	"continuity/internal/fault"
)

const hlsDoc = `#EXTM3U
#EXT-X-VERSION:7
#EXT-X-TARGETDURATION:2
#EXT-X-MEDIA-SEQUENCE:0
#EXTINF:2.0,
seg0.m4s
#EXTINF:2.0,
nested/seg1.m4s
#EXT-X-ENDLIST
`

const dashDoc = `<?xml version="1.0" encoding="UTF-8"?>
<MPD xmlns="urn:mpeg:dash:schema:mpd:2011" type="static">
  <Period>
    <AdaptationSet mimeType="video/mp4">
      <Representation id="r0" bandwidth="1000000">
        <SegmentTemplate media="chunk-$Number%05d$.m4s" timescale="90000" startNumber="10">
          <SegmentTimeline>
            <S t="0" d="180000" r="1"/>
            <S t="360000" d="90000"/>
          </SegmentTimeline>
        </SegmentTemplate>
      </Representation>
    </AdaptationSet>
  </Period>
</MPD>`

func writeTree(t *testing.T, files map[string]string) string {
	t.Helper()
	root := t.TempDir()
	for name, body := range files {
		full := filepath.Join(root, name)
		if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(full, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	return root
}

func TestParseHLSAndCheckSegments(t *testing.T) {
	root := writeTree(t, map[string]string{
		"index.m3u8":     hlsDoc,
		"seg0.m4s":       "x",
		"nested/seg1.m4s": "y",
	})
	p, err := Parse(root, "index.m3u8")
	if err != nil {
		t.Fatal(err)
	}
	if p.Kind != "hls" || len(p.Segments) != 2 {
		t.Fatalf("playlist = %+v", p)
	}
	if p.Segments[0].Line != 6 || p.Segments[1].Line != 8 {
		t.Fatalf("manifest line positions lost: %+v", p.Segments)
	}
	if errs := CheckSegments(p); len(errs) != 0 {
		t.Fatalf("existing segments reported missing: %v", errs)
	}

	// remove one segment: error must preserve the manifest position
	if err := os.Remove(filepath.Join(root, "nested/seg1.m4s")); err != nil {
		t.Fatal(err)
	}
	errs := CheckSegments(p)
	if len(errs) != 1 {
		t.Fatalf("expected one missing error, got %v", errs)
	}
	var fe *fault.Error
	if !asFault(errs[0], &fe) || fe.Kind != fault.KindMissing {
		t.Fatalf("missing-segment error wrong: %v", errs[0])
	}
}

func TestParseDASHSegmentTemplateTimeline(t *testing.T) {
	root := writeTree(t, map[string]string{"vod.mpd": dashDoc})
	p, err := Parse(root, "vod.mpd")
	if err != nil {
		t.Fatal(err)
	}
	if len(p.Segments) != 3 {
		t.Fatalf("segments = %d (r=1 means two S entries plus one): %+v",
			len(p.Segments), p.Segments)
	}
	want := []string{"chunk-00010.m4s", "chunk-00011.m4s", "chunk-00012.m4s"}
	for i, w := range want {
		if p.Segments[i].URI != w {
			t.Fatalf("seg %d = %q, want %q", i, p.Segments[i].URI, w)
		}
		if p.Segments[i].Timescale != 90000 {
			t.Fatalf("timescale not propagated: %+v", p.Segments[i])
		}
	}
	if p.Segments[0].Line != 1 || p.Segments[2].Line != 2 {
		t.Fatalf("S element ordinals wrong: %+v", p.Segments)
	}
}

func TestRejectsEscapingAndAbsoluteReferences(t *testing.T) {
	root := writeTree(t, map[string]string{"evil.m3u8": "#EXTM3U\n#EXTINF:1,\n../../etc/passwd\n"})
	if _, err := Parse(root, "evil.m3u8"); err == nil {
		t.Fatal("parent traversal must be rejected")
	} else if !isKind(err, fault.KindInvalidPath) {
		t.Fatalf("err = %v, want KindInvalidPath", err)
	}
	root2 := writeTree(t, map[string]string{"abs.m3u8": "#EXTM3U\n#EXTINF:1,\n/tmp/abs.m4s\n"})
	if _, err := Parse(root2, "abs.m3u8"); !isKind(err, fault.KindInvalidPath) {
		t.Fatalf("absolute ref err = %v", err)
	}
}

func TestRejectsMalformedPlaylist(t *testing.T) {
	root := writeTree(t, map[string]string{"bad.m3u8": "seg0.m4s\n"})
	if _, err := Parse(root, "bad.m3u8"); !isKind(err, fault.KindManifest) {
		t.Fatalf("missing header err = %v", err)
	}
	root2 := writeTree(t, map[string]string{"empty.m3u8": "#EXTM3U\n"})
	if _, err := Parse(root2, "empty.m3u8"); !isKind(err, fault.KindManifest) {
		t.Fatalf("empty playlist err = %v", err)
	}
}

func asFault(err error, target **fault.Error) bool {
	for err != nil {
		if fe, ok := err.(*fault.Error); ok {
			*target = fe
			return true
		}
		type unwrapper interface{ Unwrap() error }
		u, ok := err.(unwrapper)
		if !ok {
			return false
		}
		err = u.Unwrap()
	}
	return false
}

func isKind(err error, kind fault.Kind) bool {
	var fe *fault.Error
	return asFault(err, &fe) && fe.Kind == kind
}
