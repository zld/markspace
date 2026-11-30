package manifest

import (
	"os"
	"path/filepath"
	"testing"

	"mediapack/internal/audio"
	"mediapack/internal/fanout"
	"mediapack/internal/recovery"
	"mediapack/internal/render"
	"mediapack/internal/timeline"
)

func buildFixture(t *testing.T) (string, *Manifest) {
	t.Helper()
	dir := t.TempDir()
	frames := []timeline.FrameRef{
		{Seq: 0, Tick: 0, TrackID: 1},
		{Seq: 1, Tick: 3000, TrackID: 1},
		{Seq: 2, Tick: 6000, TrackID: 2},
		{Seq: 3, Tick: 9000, TrackID: 2},
	}
	metas, err := render.ExportRange(filepath.Join(dir, "frames"), 17, "d", frames, 0, 4)
	if err != nil {
		t.Fatal(err)
	}
	segDir := filepath.Join(dir, "segments", "low")
	if err := os.MkdirAll(segDir, 0o755); err != nil {
		t.Fatal(err)
	}
	segPayload := []byte("segment-zero")
	if err := os.WriteFile(filepath.Join(segDir, fanout.SegmentName(0)), segPayload, 0o644); err != nil {
		t.Fatal(err)
	}
	sum, err := render.HashFile(filepath.Join(segDir, fanout.SegmentName(0)))
	if err != nil {
		t.Fatal(err)
	}
	m := &Manifest{
		Version: 1, Seed: 17, PixelFormat: render.PixelFormat,
		Frames: metas,
		Segments: map[string][]fanout.SegmentMeta{
			"low": {{Layer: "low", Index: 0, FirstFrame: 0, LastFrame: 3, SHA256: sum}},
		},
		Audio: &audio.Report{TargetRate: audio.TargetRate, TargetLayout: audio.TargetLayout},
		Recovery: map[string]recovery.LayerCheckpoint{
			"low": {LastSegment: 0, LastFrame: 3},
		},
	}
	m.Finalize()
	if err := Write(dir, m); err != nil {
		t.Fatal(err)
	}
	return dir, m
}

func TestVerifyOK(t *testing.T) {
	dir, m := buildFixture(t)
	if diffs := Verify(dir, m); len(diffs) != 0 {
		t.Fatalf("diffs: %v", diffs)
	}
	back, err := Read(dir)
	if err != nil {
		t.Fatal(err)
	}
	if back.Digest != m.Digest {
		t.Fatalf("digest changed after round trip")
	}
}

func TestVerifyDetectsTampering(t *testing.T) {
	dir, m := buildFixture(t)
	path := filepath.Join(dir, "frames", render.Name(1))
	if err := os.WriteFile(path, []byte("tampered"), 0o644); err != nil {
		t.Fatal(err)
	}
	diffs := Verify(dir, m)
	if len(diffs) == 0 {
		t.Fatalf("tampered frame not detected")
	}
}

func TestVerifyDetectsDigestEdit(t *testing.T) {
	dir, m := buildFixture(t)
	m.Frames[0].SHA256 = "00"
	diffs := Verify(dir, m)
	if len(diffs) == 0 {
		t.Fatalf("edited manifest not detected")
	}
}
