package index

import (
	"path/filepath"
	"testing"

	"relayctl/internal/fault"
	"relayctl/internal/samplemedia"
	"relayctl/internal/scan"
	"relayctl/internal/timeline"
)

func buildFingerprint(t *testing.T, path string, data []byte, params map[string]string) Fingerprint {
	t.Helper()
	tree, err := scan.Scan(data, scan.Limits{})
	if err != nil {
		t.Fatal(err)
	}
	streams := samplemedia.BuildRTP(samplemedia.DefaultRTP(17))
	tl, err := timeline.Parse(streams, nil)
	if err != nil {
		t.Fatal(err)
	}
	return Fingerprint{
		Path:   path,
		Source: SourceDigest(data),
		Box:    BoxDigest(tree),
		Track:  TrackDigest(tl),
		Params: ParamsDigest(params),
	}
}

func TestSourceDigestDetectsReplacement(t *testing.T) {
	art := samplemedia.BuildMP4(samplemedia.MP4Spec{Seed: 17, PayloadBytes: 128})
	original := SourceDigest(art.Bytes)
	replaced := SourceDigest(samplemedia.ReplaceBytes(art.Bytes, art.Mdat.Offset+8, 99))
	if original == replaced {
		t.Fatal("same-path byte replacement must change source digest")
	}
	if SourceDigest(art.Bytes) != original {
		t.Fatal("digest must be deterministic")
	}
}

func TestBoxDigestSeparatesStructureFromPayload(t *testing.T) {
	artA := samplemedia.BuildMP4(samplemedia.MP4Spec{Seed: 17, PayloadBytes: 128})
	artB := samplemedia.BuildMP4(samplemedia.MP4Spec{Seed: 17, PayloadBytes: 256})
	treeA, _ := scan.Scan(artA.Bytes, scan.Limits{})
	treeB, _ := scan.Scan(artB.Bytes, scan.Limits{})
	if BoxDigest(treeA) == BoxDigest(treeB) {
		t.Fatal("different mdat layout must change the box digest")
	}
	// Same box layout, different payload bytes: box digest stays stable while
	// source digest flips, which is exactly the re-mux distinction.
	patch := samplemedia.ReplaceBytes(artA.Bytes, artA.Mdat.Offset+8, 99)
	treePatch, _ := scan.Scan(patch, scan.Limits{})
	if BoxDigest(treePatch) != BoxDigest(treeA) {
		t.Fatal("payload-only change must not move the box digest")
	}
	if SourceDigest(patch) == SourceDigest(artA.Bytes) {
		t.Fatal("payload change must move the source digest")
	}
}

func TestTrackAndParamsDigest(t *testing.T) {
	streams := samplemedia.BuildRTP(samplemedia.DefaultRTP(17))
	tl, _ := timeline.Parse(streams, nil)
	d1 := TrackDigest(tl)
	d2 := TrackDigest(tl)
	if d1 != d2 {
		t.Fatal("track digest must be deterministic")
	}
	if ParamsDigest(map[string]string{"b": "2", "a": "1"}) !=
		ParamsDigest(map[string]string{"a": "1", "b": "2"}) {
		t.Fatal("parameter ordering must not affect the digest")
	}
	if ParamsDigest(map[string]string{"a": "1"}) ==
		ParamsDigest(map[string]string{"a": "2"}) {
		t.Fatal("parameter value change must move the digest")
	}
}

func TestStoreLifecycleAndChangeDetection(t *testing.T) {
	path := filepath.Join(t.TempDir(), "idx.json")
	store, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	art := samplemedia.BuildMP4(samplemedia.MP4Spec{Seed: 17, PayloadBytes: 64})
	fp := buildFingerprint(t, "clip/opening.mp4", art.Bytes, map[string]string{"q": "high"})

	if _, err := store.Lookup(fp.Path); !fault.Is(err, fault.CodeMissingIndex) {
		t.Fatalf("want MISSING_INDEX, got %v", err)
	}
	changed, err := store.Changed(fp)
	if err != nil || !changed {
		t.Fatal("missing index must count as changed")
	}

	entry := Entry{Fingerprint: fp, AssetKey: fp.AssetKey(), SizeBytes: int64(len(art.Bytes))}
	if err := store.Upsert(entry); err != nil {
		t.Fatal(err)
	}
	// Reopen from disk to prove persistence.
	reloaded, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	got, err := reloaded.Lookup(fp.Path)
	if err != nil || got.AssetKey != entry.AssetKey {
		t.Fatalf("persisted entry wrong: %+v err=%v", got, err)
	}
	changed, _ = reloaded.Changed(fp)
	if changed {
		t.Fatal("unchanged fingerprint must report no change -> zero recompute")
	}

	// A same-path content replacement flips the changed flag.
	patched := samplemedia.ReplaceBytes(art.Bytes, art.Mdat.Offset+8, 99)
	fp2 := buildFingerprint(t, fp.Path, patched, map[string]string{"q": "high"})
	changed, _ = reloaded.Changed(fp2)
	if !changed {
		t.Fatal("replaced content must be detected as changed")
	}
}

func TestStoreMissingPath(t *testing.T) {
	store, err := Open(filepath.Join(t.TempDir(), "absent.json"))
	if err != nil {
		t.Fatal(err)
	}
	if store.Has("nope") || len(store.Entries()) != 0 {
		t.Fatal("fresh store must be empty")
	}
}
