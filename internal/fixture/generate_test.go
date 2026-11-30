package fixture

import (
	"os"
	"path/filepath"
	"testing"
)

func TestGenerateDeterministic(t *testing.T) {
	d1 := filepath.Join(t.TempDir(), "a")
	d2 := filepath.Join(t.TempDir(), "b")
	l1, err := Generate(Spec{Root: d1, Seed: 7})
	if err != nil {
		t.Fatal(err)
	}
	l2, err := Generate(Spec{Root: d2, Seed: 7})
	if err != nil {
		t.Fatal(err)
	}
	if len(l1.SegmentPaths) != 4 || l1.Segments != 4 {
		t.Fatalf("unexpected layout: %+v", l1)
	}
	for i := range l1.SegmentPaths {
		a, _ := os.ReadFile(l1.SegmentPaths[i])
		b, _ := os.ReadFile(l2.SegmentPaths[i])
		if string(a) != string(b) {
			t.Fatalf("segment %d not deterministic across seeds", i)
		}
	}
	h1, _ := os.ReadFile(l1.ManifestHLS)
	h2, _ := os.ReadFile(l2.ManifestHLS)
	if string(h1) != string(h2) {
		t.Fatal("HLS manifest not deterministic")
	}
	d3, _ := Generate(Spec{Root: filepath.Join(t.TempDir(), "c"), Seed: 9})
	c, _ := os.ReadFile(d3.SegmentPaths[0])
	a, _ := os.ReadFile(l1.SegmentPaths[0])
	if string(a) == string(c) {
		t.Fatal("different seeds unexpectedly produced identical bytes")
	}
}

func TestGenerateCorruptionCases(t *testing.T) {
	cases := []string{"truncated-box", "time-regress", "partial-manifest", "duplicate-rtp"}
	for _, name := range cases {
		t.Run(name, func(t *testing.T) {
			dir := filepath.Join(t.TempDir(), name)
			lay, err := Generate(Spec{Root: dir, Seed: 3, Case: name})
			if err != nil {
				t.Fatal(err)
			}
			if _, err := os.Stat(lay.ManifestHLS); err != nil {
				t.Fatalf("hls manifest missing: %v", err)
			}
			if _, err := os.Stat(lay.ManifestDASH); err != nil {
				t.Fatalf("dash manifest missing: %v", err)
			}
			if _, err := os.Stat(lay.RTPCapturePath); err != nil {
				t.Fatalf("rtp capture missing: %v", err)
			}
		})
	}
}

func TestPartialManifestDropsSegment(t *testing.T) {
	normal, _ := Generate(Spec{Root: filepath.Join(t.TempDir(), "n"), Seed: 1})
	partial, _ := Generate(Spec{Root: filepath.Join(t.TempDir(), "p"), Seed: 1, Case: "partial-manifest"})
	nHLS, _ := os.ReadFile(normal.ManifestHLS)
	pHLS, _ := os.ReadFile(partial.ManifestHLS)
	if len(pHLS) >= len(nHLS) {
		t.Fatal("partial manifest should be shorter than the normal one")
	}
	// The dropped segment file still exists on disk.
	if _, err := os.Stat(partial.SegmentPaths[len(partial.SegmentPaths)-1]); err != nil {
		t.Fatalf("tail segment must remain on disk for partial case: %v", err)
	}
}
