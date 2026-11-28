package pipeline

import (
	"testing"

	"mediacross/internal/fixture"
)

// TestNoEditListNonZeroStart proves a track without an edit list and a non-zero
// first PTS still remuxes and verifies: the origin is recorded as a correction.
func TestNoEditListNonZeroStart(t *testing.T) {
	dir := t.TempDir()
	path, err := WriteFixtures(dir, "x.mp4", fixture.MP4NoEdit())
	if err != nil {
		t.Fatal(err)
	}
	m := &Manifest{
		Case:    "noedit",
		Sources: []SourceDecl{{ID: "s", Format: "mp4", Node: "n"}},
		Tracks: []TrackDecl{
			{Source: "s", TrackID: 1, TargetID: 1, Kind: "video", Codec: "avc1"},
			{Source: "s", TrackID: 2, TargetID: 2, Kind: "audio", Codec: "mp4a"},
		},
	}
	res, err := Execute(Request{Manifest: m, Paths: map[string]string{"s": path},
		OutDir: dir, OutputName: "o.mp4"})
	if err != nil {
		t.Fatalf("no-edit remux: %v", err)
	}
	if res.Verification == nil {
		t.Fatal("no verification")
	}
	// The video track's first sample is at PTS 1500 with no edit list; its
	// presented timeline must begin at zero via a recorded correction.
	var sawCorrection bool
	for _, s := range res.Summary.Samples {
		if s.Track == 1 && s.Sample == 0 {
			if s.PTSRaw != 1500 {
				t.Fatalf("raw PTS = %d", s.PTSRaw)
			}
			if s.CorrectionTicks != 0 {
				sawCorrection = true
			}
			if s.OutputTicks != 0 {
				t.Fatalf("first output tick = %d, want 0", s.OutputTicks)
			}
		}
	}
	if !sawCorrection {
		t.Fatal("non-zero start without an edit list must record a correction")
	}
}
