package mp4

import (
	"os"
	"path/filepath"
	"testing"

	"archivectl/internal/clock"
	"archivectl/internal/fixture"
)

func TestIndexSyntheticMP4(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "a.mp4")
	if err := fixture.WriteMP4(path, fixture.VideoSpec{Width: 640, Height: 360, FPS: clock.Rate25, Frames: 50, Timescale: 25000, SampleSize: 400}); err != nil {
		t.Fatal(err)
	}
	idx, err := IndexFile(path, Options{})
	if err != nil {
		t.Fatal(err)
	}
	if idx.Truncated {
		t.Fatalf("unexpected truncation: %v", idx.Issues)
	}
	if !idx.HasMoov || !idx.HasMdat {
		t.Fatalf("moov=%v mdat=%v", idx.HasMoov, idx.HasMdat)
	}
	if len(idx.Tracks) != 1 {
		t.Fatalf("tracks=%d", len(idx.Tracks))
	}
	tr := idx.Tracks[0]
	if tr.SampleCount != 50 {
		t.Fatalf("samples=%d", tr.SampleCount)
	}
	if tr.DurationNs != 2*clock.Second {
		t.Fatalf("durationNs=%d", tr.DurationNs)
	}
	if tr.Codec != "avc1" || tr.Handler != "vide" {
		t.Fatalf("codec=%s handler=%s", tr.Codec, tr.Handler)
	}
	if idx.DurationNs != 2*clock.Second {
		t.Fatalf("movie duration=%d", idx.DurationNs)
	}
	if idx.ContentDigest == "" || idx.ContainerDigest == "" || idx.MetadataDigest == "" {
		t.Fatal("digests must be set")
	}
}

func TestIndexTruncatedMdat(t *testing.T) {
	dir := t.TempDir()
	full := filepath.Join(dir, "full.mp4")
	if err := fixture.WriteMP4(full, fixture.VideoSpec{FPS: clock.Rate25, Frames: 10, SampleSize: 200}); err != nil {
		t.Fatal(err)
	}
	st, _ := os.Stat(full)
	cut := st.Size() - 500
	path := filepath.Join(dir, "cut.mp4")
	if err := fixture.WriteMP4(path, fixture.VideoSpec{FPS: clock.Rate25, Frames: 10, SampleSize: 200, TruncateAt: cut}); err != nil {
		t.Fatal(err)
	}
	idx, err := IndexFile(path, Options{})
	if err != nil {
		t.Fatal(err)
	}
	if !idx.Truncated {
		t.Fatal("expected truncation to be detected")
	}
	if len(idx.Issues) == 0 {
		t.Fatal("expected an issue")
	}
	found := false
	for _, is := range idx.Issues {
		if is.Code == clock.CodeMP4Structure || is.Code == clock.CodeTruncated || is.Code == clock.CodeMP4Box {
			found = true
		}
		if is.Offset < 0 {
			t.Fatalf("offset must be non-negative: %+v", is)
		}
	}
	if !found {
		t.Fatalf("no structural issue: %v", idx.Issues)
	}
}
