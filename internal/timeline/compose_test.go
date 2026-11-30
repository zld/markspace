package timeline

import (
	"testing"

	"mediapack/internal/ingest"
)

func videoTrack(idx int, id uint32, timescale uint32, delta, count uint32) *ingest.TrackMeta {
	return &ingest.TrackMeta{
		TrackIndex: idx, TrackID: id, Kind: ingest.KindVideo,
		Timescale: timescale, Width: 320, Height: 180,
		Timing: []ingest.SampleTiming{{Delta: delta, Count: count}},
	}
}

func TestComposeStableOrder(t *testing.T) {
	// Both tracks produce a boundary at tick 0; ties resolve by track index.
	tracks := []*ingest.TrackMeta{
		videoTrack(0, 7, 90000, 3000, 3),
		videoTrack(1, 3, 90000, 3000, 3),
	}
	c, err := Compose(tracks)
	if err != nil {
		t.Fatalf("Compose: %v", err)
	}
	if len(c.Frames) != 6 {
		t.Fatalf("frames = %d, want 6", len(c.Frames))
	}
	for i, f := range c.Frames {
		if f.Seq != uint32(i) {
			t.Fatalf("seq not reassigned: %+v", f)
		}
	}
	if c.Frames[0].TrackID != 7 || c.Frames[1].TrackID != 3 {
		t.Fatalf("tie order: %+v %+v", c.Frames[0], c.Frames[1])
	}
	if c.Frames[2].Tick != 3000 || c.Frames[3].Tick != 3000 {
		t.Fatalf("tick order: %+v %+v", c.Frames[2], c.Frames[3])
	}
}

func TestComposeAlignmentError(t *testing.T) {
	// 1024 units at 44100 Hz never lands on a whole tick.
	tracks := []*ingest.TrackMeta{
		videoTrack(0, 1, 44100, 1024, 8),
	}
	c, err := Compose(tracks)
	if err != nil {
		t.Fatalf("Compose: %v", err)
	}
	if c.MaxAlignErr.Scale == 0 || c.MaxAlignErr.Rem == 0 {
		t.Fatalf("expected non-zero alignment error: %+v", c.MaxAlignErr)
	}
	if c.MaxAlignErr.Permille() >= 1000 {
		t.Fatalf("alignment error >= 1 tick: %+v", c.MaxAlignErr)
	}
	// Determinism: same input, same plan.
	c2, _ := Compose(tracks)
	if c.EndTick != c2.EndTick || c.MaxAlignErr != c2.MaxAlignErr {
		t.Fatalf("non-deterministic compose")
	}
}

func TestComposeRejectsOversize(t *testing.T) {
	tr := videoTrack(0, 1, 90000, 3000, 1)
	tr.Width = MaxDimension + 1
	if _, err := Compose([]*ingest.TrackMeta{tr}); err == nil {
		t.Fatalf("want error for oversize input")
	}
}
