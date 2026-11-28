package mp4

import (
	"path/filepath"
	"testing"

	"archivectl/internal/asset"
	"archivectl/internal/clock"
	"archivectl/internal/fixture"
)

func indexSpec(t *testing.T, dir, name string, spec fixture.VideoSpec) *Index {
	t.Helper()
	path := filepath.Join(dir, name)
	if err := fixture.WriteMP4(path, spec); err != nil {
		t.Fatal(err)
	}
	idx, err := IndexFile(path, Options{})
	if err != nil {
		t.Fatal(err)
	}
	if idx.Truncated {
		t.Fatalf("%s unexpectedly truncated: %v", name, idx.Issues)
	}
	return idx
}

func TestRewrapPreservesContentChangesContainer(t *testing.T) {
	dir := t.TempDir()
	base := fixture.VideoSpec{FPS: clock.Rate25, Frames: 25, Timescale: 25000, SampleSize: 512}
	a := indexSpec(t, dir, "a.mp4", base)
	// Reorder moov after mdat: essence bytes unchanged, layout differs.
	spec := base
	spec.ReorderMoovAfterMdat = true
	b := indexSpec(t, dir, "b.mp4", spec)

	if a.ContentDigest != b.ContentDigest {
		t.Fatalf("content digest changed on rewrap: %s vs %s", a.ContentDigest, b.ContentDigest)
	}
	if a.MetadataDigest != b.MetadataDigest {
		t.Fatalf("metadata digest changed on rewrap")
	}
	if a.ContainerDigest == b.ContainerDigest {
		t.Fatal("container digest should change when layout changes")
	}
	fa := a.Fingerprint("raw-a")
	fb := b.Fingerprint("raw-b")
	cs := fb.Classify(fa)
	if cs.Content || cs.Metadata {
		t.Fatalf("rewrap must not change content/metadata: %+v", cs)
	}
	if !cs.Container {
		t.Fatalf("rewrap must change container: %+v", cs)
	}
}

func TestMetadataOnlyChange(t *testing.T) {
	dir := t.TempDir()
	base := fixture.VideoSpec{FPS: clock.Rate25, Frames: 10, Timescale: 25000, SampleSize: 256}
	a := indexSpec(t, dir, "a.mp4", base)
	spec := base
	spec.UdtaTag = "title=restored master"
	b := indexSpec(t, dir, "b.mp4", spec)

	if a.ContentDigest != b.ContentDigest {
		t.Fatal("metadata edit must not change content digest")
	}
	if a.ContainerDigest != b.ContainerDigest {
		t.Fatal("metadata edit must not change container digest")
	}
	if a.MetadataDigest == b.MetadataDigest {
		t.Fatal("metadata edit must change metadata digest")
	}
	cs := b.Fingerprint("raw-b").Classify(a.Fingerprint("raw-a"))
	if cs.Content || cs.Container || !cs.Metadata {
		t.Fatalf("metadata changeset=%+v", cs)
	}
	// The metadata index is the only invalidation.
	inv := cs.Invalidations()
	if len(inv) != 1 || inv[0] != "metadata-index" {
		t.Fatalf("invalidations=%v", inv)
	}
}

func TestContentReplacementChangesEverything(t *testing.T) {
	dir := t.TempDir()
	base := fixture.VideoSpec{FPS: clock.Rate25, Frames: 10, Timescale: 25000, SampleSize: 256}
	a := indexSpec(t, dir, "a.mp4", base)
	spec := base
	spec.SampleSize = 384 // different essence bytes
	b := indexSpec(t, dir, "b.mp4", spec)
	cs := b.Fingerprint("raw-b").Classify(a.Fingerprint("raw-a"))
	if !cs.Content || !cs.Container {
		t.Fatalf("replacement changeset=%+v", cs)
	}
	if got := cs.Invalidations(); len(got) != 3 {
		t.Fatalf("invalidations=%v", got)
	}
}

func TestFingerprintIncludesProcessor(t *testing.T) {
	dir := t.TempDir()
	idx := indexSpec(t, dir, "a.mp4", fixture.VideoSpec{FPS: clock.Rate24, Frames: 5})
	fp := idx.Fingerprint("raw")
	if fp.Processor != asset.ProcessorVersion {
		t.Fatalf("processor=%q", fp.Processor)
	}
}

func TestPaddingIsLayoutNeutral(t *testing.T) {
	dir := t.TempDir()
	base := fixture.VideoSpec{FPS: clock.Rate25, Frames: 10, Timescale: 25000, SampleSize: 256}
	a := indexSpec(t, dir, "a.mp4", base)
	spec := base
	spec.ExtraFreeBytes = 64
	b := indexSpec(t, dir, "b.mp4", spec)
	if a.ContentDigest != b.ContentDigest {
		t.Fatal("padding must not change the content digest")
	}
	if a.MetadataDigest != b.MetadataDigest {
		t.Fatal("padding must not change the metadata digest")
	}
	if a.ContainerDigest != b.ContainerDigest {
		t.Fatal("padding must not change the container digest")
	}
}
