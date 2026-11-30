package render

import (
	"path/filepath"
	"testing"

	"mediapack/internal/timeline"
)

func frames(n int) []timeline.FrameRef {
	out := make([]timeline.FrameRef, n)
	for i := range out {
		out[i] = timeline.FrameRef{Seq: uint32(i), Tick: uint64(i * 3000), TrackID: 1}
	}
	return out
}

func TestPixelsDeterministic(t *testing.T) {
	f := timeline.FrameRef{Seq: 3, Tick: 9000, TrackID: 2}
	a := Pixels(17, "digest", f)
	b := Pixels(17, "digest", f)
	if len(a) != FrameBytes {
		t.Fatalf("len = %d, want %d", len(a), FrameBytes)
	}
	if HashPixels(a) != HashPixels(b) {
		t.Fatalf("non-deterministic pixels")
	}
	c := Pixels(18, "digest", f)
	if HashPixels(a) == HashPixels(c) {
		t.Fatalf("seed must change pixels")
	}
	d := Pixels(17, "digest", timeline.FrameRef{Seq: 4, Tick: 12000, TrackID: 2})
	if HashPixels(a) == HashPixels(d) {
		t.Fatalf("frame position must change pixels")
	}
}

func TestExportRangeIdempotent(t *testing.T) {
	dir := t.TempDir()
	fs := frames(6)
	m1, err := ExportRange(dir, 17, "d", fs, 0, 6)
	if err != nil {
		t.Fatalf("ExportRange: %v", err)
	}
	if len(m1) != 6 {
		t.Fatalf("metas = %d, want 6", len(m1))
	}
	// Re-export the same range: hashes must be identical.
	m2, err := ExportRange(dir, 17, "d", fs, 0, 6)
	if err != nil {
		t.Fatalf("re-export: %v", err)
	}
	for i := range m1 {
		if m1[i].SHA256 != m2[i].SHA256 {
			t.Fatalf("frame %d hash changed", i)
		}
		got, err := HashFile(filepath.Join(dir, Name(m1[i].Seq)))
		if err != nil {
			t.Fatal(err)
		}
		if got != m1[i].SHA256 {
			t.Fatalf("stored hash mismatch for frame %d", i)
		}
	}
	// Partial re-export (resume) yields the same hashes for its range.
	m3, err := ExportRange(dir, 17, "d", fs, 4, 6)
	if err != nil {
		t.Fatalf("partial export: %v", err)
	}
	for i, m := range m3 {
		if m.SHA256 != m1[4+i].SHA256 {
			t.Fatalf("resumed frame %d hash mismatch", 4+i)
		}
	}
}
