package merge

import (
	"testing"

	"mediad/internal/manifest"
)

func TestBuildAndRenderDeterministic(t *testing.T) {
	pl := &manifest.Playlist{Kind: "hls", Path: "m.m3u8", TargetBps: 800000,
		Representations: []*manifest.Representation{{
			ID: "z", Segments: []*manifest.Segment{
				{Index: 2, URI: "b.m4s", StartNanos: 2, DurationNanos: 1},
				{Index: 1, URI: "a.m4s", StartNanos: 0, DurationNanos: 2, Discontinuity: true},
			},
		}, {
			ID: "a", Segments: []*manifest.Segment{
				{Index: 1, URI: "c.m4s", StartNanos: 0, DurationNanos: 1},
			},
		}},
	}
	entries := BuildEntries(pl)
	data1, d1 := Digest("hls", entries)
	// Shuffle source order and rebuild: output must be identical.
	pl.Representations[0].Segments[0], pl.Representations[0].Segments[1] =
		pl.Representations[0].Segments[1], pl.Representations[0].Segments[0]
	entries2 := BuildEntries(pl)
	data2, d2 := Digest("hls", entries2)
	if d1 != d2 || string(data1) != string(data2) {
		t.Fatal("playlist output not deterministic under reordering")
	}
	if len(d1.Hex()) != 64 {
		t.Fatalf("digest wrong length: %d", len(d1.Hex()))
	}
	// Representation "a" must render before "z"; segments ascending.
	text := string(data1)
	posA := indexOf(text, "rep=a")
	posZ1 := indexOf(text, "rep=z\tseq=1")
	posZ2 := indexOf(text, "rep=z\tseq=2")
	if !(posA < posZ1 && posZ1 < posZ2) {
		t.Fatalf("stable ordering broken:\n%s", text)
	}
	if !contains(text, "disc=1") {
		t.Fatal("discontinuity flag missing from render")
	}
}

func TestRenderEmpty(t *testing.T) {
	data, d := Digest("dash", nil)
	if len(data) == 0 || len(d.Hex()) != 64 {
		t.Fatal("empty playlist must still render a header and digest")
	}
}

func indexOf(s, sub string) int {
	for i := 0; i+len(sub) <= len(s); i++ {
		if s[i:i+len(sub)] == sub {
			return i
		}
	}
	return -1
}

func contains(s, sub string) bool { return indexOf(s, sub) >= 0 }
