package manifest

import (
	"path/filepath"
	"testing"

	"streamcheck/timeline"
)

func TestWriteDeterministic(t *testing.T) {
	m, err := Build(buildRenditions(), alignReport(), DefaultPlanConfig(),
		timeline.Stats{FrameHash: "fh", SegmentHash: "sh", PixelMean: 12, AudioPeakDBFS: -1})
	if err != nil {
		t.Fatal(err)
	}
	dir1 := filepath.Join(t.TempDir(), "a")
	dir2 := filepath.Join(t.TempDir(), "b")
	p1, err := Write(dir1, m)
	if err != nil {
		t.Fatal(err)
	}
	p2, err := Write(dir2, m)
	if err != nil {
		t.Fatal(err)
	}
	b1 := readFile(t, p1)
	b2 := readFile(t, p2)
	if string(b1) != string(b2) {
		t.Fatal("manifest serialization is not deterministic")
	}
}

func readFile(t *testing.T, path string) []byte {
	t.Helper()
	data, err := readFileHelper(path)
	if err != nil {
		t.Fatal(err)
	}
	return data
}
