package internal

import (
	"testing"

	"mediapack/internal/fixture"
)

func encFor(rep fixture.RepSpec, metaVer string) (Encapsulation, CacheKey, []byte) {
	enc := Encapsulation{
		Timescale: rep.Timescale,
		TfdtBytes: tfdtW(rep),
		TrackID:   rep.TrackID,
		Container: "cmaf",
	}
	b := fixture.Generate(1, 20, []fixture.RepSpec{rep}, nil)
	seg := b.Segments[0]
	key := CacheKey{
		Path: seg.Name, ContentFP: ContentFingerprint(seg.Data),
		Encapsulation: enc, MetadataVersion: metaVer,
	}
	return enc, key, seg.Data
}

func TestCacheHitAndMiss(t *testing.T) {
	rep := fixture.DefaultReps()[0]
	_, key, data := encFor(rep, "v1")
	cache := NewParseCache()
	if cache.Get(key) != nil {
		t.Fatal("empty cache returned an entry")
	}
	parsed, err := cache.GetOrParse(key, data)
	if err != nil {
		t.Fatalf("first parse: %v", err)
	}
	again, err := cache.GetOrParse(key, data)
	if err != nil {
		t.Fatalf("cached parse: %v", err)
	}
	if again != parsed {
		t.Error("cache did not return the stored parse result")
	}
	if cache.Len() != 1 {
		t.Errorf("cache len = %d, want 1", cache.Len())
	}
}

func TestCacheContentReplacementEvictsByPath(t *testing.T) {
	rep := fixture.DefaultReps()[0]
	enc, key, data := encFor(rep, "v1")
	cache := NewParseCache()
	if _, err := cache.GetOrParse(key, data); err != nil {
		t.Fatal(err)
	}
	// Same path, replaced bytes: flip a payload byte so the box structure stays
	// valid but the content fingerprint changes, forcing path-level eviction.
	replaced := append([]byte(nil), data...)
	replaced[len(replaced)-1] ^= 0xFF
	newKey := CacheKey{
		Path: key.Path, ContentFP: ContentFingerprint(replaced),
		Encapsulation: enc, MetadataVersion: "v1",
	}
	if n := cache.InvalidatePath(key.Path); n != 1 {
		t.Errorf("evicted %d entries, want 1", n)
	}
	if cache.Get(key) != nil {
		t.Error("stale entry survived content replacement")
	}
	if _, err := cache.GetOrParse(newKey, replaced); err != nil {
		t.Fatalf("reparse after replacement: %v", err)
	}
}

func TestCacheEncapsulationChangeScopedEviction(t *testing.T) {
	rep := fixture.DefaultReps()[0]
	enc, key, data := encFor(rep, "v1")
	cache := NewParseCache()
	if _, err := cache.GetOrParse(key, data); err != nil {
		t.Fatal(err)
	}
	changed := enc
	changed.Timescale = enc.Timescale + 1 // repackaging parameter change
	if n := cache.InvalidateEncapsulation(key.Path, changed); n != 1 {
		t.Errorf("evicted %d, want 1 for encapsulation change", n)
	}
	// Same encapsulation must evict nothing.
	if _, err := cache.GetOrParse(key, data); err != nil {
		t.Fatal(err)
	}
	if n := cache.InvalidateEncapsulation(key.Path, enc); n != 0 {
		t.Errorf("evicted %d, want 0 for unchanged encapsulation", n)
	}
}

func TestCacheMetadataVersionEviction(t *testing.T) {
	rep := fixture.DefaultReps()[0]
	_, key, data := encFor(rep, "v1")
	cache := NewParseCache()
	if _, err := cache.GetOrParse(key, data); err != nil {
		t.Fatal(err)
	}
	if n := cache.InvalidateMetadata(key.Path, "v2"); n != 1 {
		t.Errorf("evicted %d, want 1 for metadata update", n)
	}
	if cache.Get(key) != nil {
		t.Error("old metadata version still cached")
	}
}

func TestSegmentIndexLifecycleAndInvalidation(t *testing.T) {
	rep := fixture.DefaultReps()[1]
	enc, key, _ := encFor(rep, "v1")
	ix := NewSegmentIndex()
	entry := IndexEntry{
		Rep: rep.Name, Path: key.Path, Index: 0, Sequence: 1,
		State: StateVerified, ContentFP: key.ContentFP,
		Encapsulation: enc, MetadataVersion: "v1",
		StartTick: 300, EndTick: 2099,
	}
	ix.Upsert(entry)
	last := ix.LastVerified(rep.Name)
	if last == nil || last.Index != 0 {
		t.Fatal("verified boundary not retrievable")
	}
	// Content replacement at the same path drops the index entry outright.
	if n := ix.InvalidatePath(key.Path); n != 1 {
		t.Errorf("path invalidation removed %d, want 1", n)
	}
	if _, ok := ix.Get(rep.Name, key.Path); ok {
		t.Error("index still points at replaced content")
	}
}

func TestSegmentIndexStableOrdering(t *testing.T) {
	ix := NewSegmentIndex()
	for i := 2; i >= 0; i-- { // insert out of order on purpose
		ix.Upsert(IndexEntry{
			Rep: "low", Path: "low/seg", Index: i, State: StateIndexed,
		})
	}
	got := ix.RepEntries("low")
	for i, e := range got {
		if e.Index != i {
			t.Fatalf("entry %d has index %d, want sorted order", i, e.Index)
		}
	}
}
