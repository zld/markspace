package pipeline

import (
	"os"
	"path/filepath"
	"testing"

	"continuity/internal/testmp4"
)

// writeSegments creates two valid, timestamped MP4 segments in dir.
func writeSegments(t *testing.T, dir string) {
	t.Helper()
	mk := func(name string, deltas, sizes []uint32, scale uint32) {
		b := testmp4.New()
		if err := b.AddTrack(testmp4.TrackSpec{
			Timescale: scale, Handler: "vide", Deltas: deltas, Sizes: sizes,
		}); err != nil {
			t.Fatal(err)
		}
		raw, err := b.Build()
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, name), raw, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	// Six 100 ms samples each, distinct payload so hashes differ.
	mk("seg-001.mp4",
		[]uint32{100, 100, 100, 100, 100, 100},
		[]uint32{120, 130, 140, 150, 160, 170}, 1000)
	mk("seg-002.mp4",
		[]uint32{100, 100, 100, 100, 100, 100},
		[]uint32{210, 220, 230, 240, 250, 260}, 1000)
}
