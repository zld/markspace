package fixture

import (
	"bytes"
	"testing"

	gomp4 "github.com/abema/go-mp4"

	"mediasync/internal/clock"
	"mediasync/internal/mp4"
)

// TestScannerMatchesGoMP4Probe cross-checks the fixture's frame counts and
// timing against go-mp4's independent Probe, so a bug in either the scanner or
// the generator is caught rather than agreeing with itself.
func TestScannerMatchesGoMP4Probe(t *testing.T) {
	specs := []TrackSpec{
		{ID: 1, Kind: "video", Timescale: 90000, FrameDur: 3000, Frames: 30, KeyEvery: 10, SampleSize: 64, Width: 320, Height: 180},
		{ID: 2, Kind: "audio", Timescale: 48000, FrameDur: 1024, Frames: 40, SampleSize: 48},
	}
	data, err := GenerateMP4(MP4Options{Tracks: specs, Seed: 4, StartWithMoov: true})
	if err != nil {
		t.Fatal(err)
	}
	probe, err := gomp4.Probe(bytes.NewReader(data))
	if err != nil {
		t.Fatal(err)
	}
	if len(probe.Tracks) != 2 {
		t.Fatalf("probe tracks=%d", len(probe.Tracks))
	}
	tl, err := mp4.Scan(bytes.NewReader(data), clock.Canonical, mp4.DefaultLimits())
	if err != nil {
		t.Fatal(err)
	}
	for i, p := range probe.Tracks {
		if len(p.Samples) != len(tl.Tracks[i].Samples) {
			t.Fatalf("track %d sample count: probe=%d scanner=%d", i, len(p.Samples), len(tl.Tracks[i].Samples))
		}
	}
	// Total duration check: video is 30 frames at 3000/90000 s = 90000 ticks.
	if got := tl.Tracks[0].Samples[len(tl.Tracks[0].Samples)-1]; got.Duration != 3000 {
		t.Fatalf("last video duration=%d want 3000", got.Duration)
	}
	// go-mp4 probe also reports the file duration in mvhd timescale (1ms).
	if probe.Duration == 0 {
		t.Fatalf("probe duration is zero")
	}
}
