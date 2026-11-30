package index

import (
	"path/filepath"
	"testing"
)

func TestStoreUpsertAndLookup(t *testing.T) {
	s := openTestStore(t)
	row := AssetRow{
		Kind: KindSegmentMedia, AssetKey: "seg/1",
		ContentSHA: "c1", EncapsulationSHA: "e1", OutputSHA: "o1",
		DepsJSON: `["manifest/m1"]`, ProcessorVersion: ProcessorVersion,
	}
	if err := s.UpsertAsset(row); err != nil {
		t.Fatal(err)
	}
	got, ok, err := s.LookupAsset(KindSegmentMedia, "seg/1")
	if err != nil || !ok {
		t.Fatalf("lookup: ok=%v err=%v", ok, err)
	}
	if got.OutputSHA != "o1" || got.ProcessorVersion != ProcessorVersion {
		t.Fatalf("row mismatch: %+v", got)
	}
	row.OutputSHA = "o2"
	if err := s.UpsertAsset(row); err != nil {
		t.Fatal(err)
	}
	got, _, _ = s.LookupAsset(KindSegmentMedia, "seg/1")
	if got.OutputSHA != "o2" {
		t.Fatal("upsert did not replace row")
	}
	if n, _ := s.CountAssets(); n != 1 {
		t.Fatalf("want 1 row, got %d", n)
	}
}

func TestStoreSelectiveInvalidation(t *testing.T) {
	s := openTestStore(t)
	rows := []AssetRow{
		{Kind: KindSegmentMedia, AssetKey: "seg/1", ContentSHA: "c1",
			EncapsulationSHA: "e1", DepsJSON: `["manifest/m1"]`, ProcessorVersion: ProcessorVersion},
		{Kind: KindSegmentMedia, AssetKey: "seg/2", ContentSHA: "c2",
			EncapsulationSHA: "e2", DepsJSON: `["manifest/m1"]`, ProcessorVersion: ProcessorVersion},
		{Kind: KindPlaylist, AssetKey: "pl/1", OutputSHA: "p1",
			DepsJSON: `["seg/1","seg/2"]`, ProcessorVersion: ProcessorVersion},
		{Kind: KindMetrics, AssetKey: "mx/1", OutputSHA: "x1",
			DepsJSON: `["pl/1"]`, ProcessorVersion: ProcessorVersion},
	}
	for _, r := range rows {
		if err := s.UpsertAsset(r); err != nil {
			t.Fatal(err)
		}
	}
	// Only seg/1 content changes: seg/2 survives; pl and metrics are
	// dependents and must be invalidated.
	removed, err := s.InvalidateByDeps([]string{"seg/1"})
	if err != nil {
		t.Fatal(err)
	}
	if removed != 2 {
		t.Fatalf("want 2 dependents removed, got %d", removed)
	}
	if _, ok, _ := s.LookupAsset(KindSegmentMedia, "seg/2"); !ok {
		t.Fatal("unrelated segment was invalidated")
	}
	if _, ok, _ := s.LookupAsset(KindPlaylist, "pl/1"); ok {
		t.Fatal("dependent playlist survived invalidation")
	}
	if _, ok, _ := s.LookupAsset(KindMetrics, "mx/1"); ok {
		t.Fatal("dependent metrics survived invalidation")
	}
}

func TestStorePersistsAcrossReopen(t *testing.T) {
	dsn := filepath.Join(t.TempDir(), "index.db")
	s, err := Open(dsn)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.UpsertAsset(AssetRow{Kind: KindManifest, AssetKey: "m1",
		ContentSHA: "c", EncapsulationSHA: "e", ProcessorVersion: ProcessorVersion}); err != nil {
		t.Fatal(err)
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	s2, err := Open(dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer s2.Close()
	if _, ok, err := s2.LookupAsset(KindManifest, "m1"); err != nil || !ok {
		t.Fatalf("row did not persist: ok=%v err=%v", ok, err)
	}
}

func openTestStore(t *testing.T) *Store {
	t.Helper()
	s, err := Open(filepath.Join(t.TempDir(), "test.db"))
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	t.Cleanup(func() { _ = s.Close() })
	return s
}
