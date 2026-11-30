package manifest

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"

	"archive-lab/internal/media"
)

func writeFile(t *testing.T, root, name, body string) string {
	t.Helper()
	p := filepath.Join(root, name)
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
	return p
}

func TestParseHLSMediaPlaylist(t *testing.T) {
	root := t.TempDir()
	for _, seg := range []string{"a.m4s", "b.m4s", "init.mp4"} {
		writeFile(t, root, seg, "payload")
	}
	body := "#EXTM3U\n#EXT-X-VERSION:7\n#EXT-X-TARGETDURATION:4\n" +
		"#EXT-X-MEDIA-SEQUENCE:10\n#EXT-X-MAP:URI=\"init.mp4\"\n" +
		"#EXTINF:4.0,\na.m4s\n#EXTINF:3.5,\nb.m4s\n#EXT-X-ENDLIST\n"
	path := writeFile(t, root, "normal.m3u8", body)

	pl, err := ParseHLS(context.Background(), root, path)
	if err != nil {
		t.Fatal(err)
	}
	if pl.Kind != KindHLS || len(pl.Representations) != 1 {
		t.Fatalf("playlist shape: %+v", pl)
	}
	rep := pl.Representations[0]
	if rep.MediaSequence != 10 || len(rep.Segments) != 2 {
		t.Fatalf("representation: %+v", rep)
	}
	want := []int64{4_000_000_000, 3_500_000_000}
	for i, s := range rep.Segments {
		if s.DurationNanos != want[i] || s.InitURI == "" || s.Loc.Line == 0 {
			t.Fatalf("segment %d: %+v", i, s)
		}
	}
}

func TestParseHLSMaster(t *testing.T) {
	root := t.TempDir()
	writeFile(t, root, "v/a.m4s", "x")
	writeFile(t, root, "v/b.m4s", "x")
	mediaBody := "#EXTM3U\n#EXT-X-TARGETDURATION:2\n#EXTINF:2.0,\na.m4s\n#EXTINF:2.0,\nb.m4s\n#EXT-X-ENDLIST\n"
	child := writeFile(t, root, "v/high.m3u8", mediaBody)
	master := "#EXTM3U\n#EXT-X-STREAM-INF:BANDWIDTH=900000\nv/high.m3u8\n"
	path := writeFile(t, root, "master.m3u8", master)

	pl, err := ParseHLS(context.Background(), root, path)
	if err != nil {
		t.Fatal(err)
	}
	if len(pl.Representations) != 1 || pl.Representations[0].Loc.Path != child {
		t.Fatalf("master expansion failed: %+v", pl.Representations)
	}
	if len(pl.ReferencedFiles) != 3 { // child playlist + 2 segments
		t.Fatalf("refs: %v", pl.ReferencedFiles)
	}
}

func TestParseHLSRejectsBadInput(t *testing.T) {
	root := t.TempDir()
	cases := map[string]string{
		"no header":            "nothing here\n",
		"bad extinf":           "#EXTM3U\n#EXT-X-TARGETDURATION:4\n#EXTINF:nope,\na.m4s\n",
		"missing endlist":      "#EXTM3U\n#EXT-X-TARGETDURATION:4\n#EXTINF:4.0,\na.m4s\n",
		"uri without extinf":   "#EXTM3U\n#EXT-X-TARGETDURATION:4\na.m4s\n#EXT-X-ENDLIST\n",
		"zero duration":        "#EXTM3U\n#EXT-X-TARGETDURATION:4\n#EXTINF:0,\na.m4s\n#EXT-X-ENDLIST\n",
		"target duration gone": "#EXTM3U\n#EXTINF:4.0,\na.m4s\n#EXT-X-ENDLIST\n",
		"path escape":          "#EXTM3U\n#EXT-X-TARGETDURATION:4\n#EXTINF:4.0,\n../escape.m4s\n#EXT-X-ENDLIST\n",
	}
	for name, body := range cases {
		path := writeFile(t, root, name+".m3u8", body)
		_, err := ParseHLS(context.Background(), root, path)
		var le *media.LocatableError
		if !errors.As(err, &le) {
			t.Fatalf("%s: expected locatable error, got %v", name, err)
		}
		if le.Loc.Path == "" {
			t.Fatalf("%s: error lacks location: %v", name, err)
		}
	}
}

func TestResolveUnderRoot(t *testing.T) {
	root := filepath.Clean(t.TempDir())
	manifest := filepath.Join(root, "sub", "pl.m3u8")
	got, err := ResolveUnderRoot(root, manifest, "seg/a.m4s")
	if err != nil || got != filepath.Join(root, "sub", "seg", "a.m4s") {
		t.Fatalf("relative resolve: %v %v", got, err)
	}
	if _, err := ResolveUnderRoot(root, manifest, "https://host/x.m4s"); err == nil {
		t.Fatal("remote URI accepted")
	}
	if _, err := ResolveUnderRoot(root, manifest, "../../etc/passwd"); err == nil {
		t.Fatal("traversal accepted")
	}
}
