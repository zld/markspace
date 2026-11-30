package model_test

import (
	"path/filepath"
	"testing"

	"mediakernel/internal/fixture"
	"mediakernel/internal/model"
)

func buildManifestFixture(t *testing.T) (*model.Manifest, map[string]string, *model.MappingSpec) {
	t.Helper()
	paths := generateFixtures(t)
	tracks, sum, err := model.Demux(paths[fixture.GoodFile])
	if err != nil {
		t.Fatal(err)
	}
	spec, _ := model.LoadMapping(paths[fixture.MapFile])
	mapped, err := model.ValidateMapping(spec, tracks)
	if err != nil {
		t.Fatal(err)
	}
	outDir := t.TempDir()
	outPath := filepath.Join(outDir, "product.mov")
	res, err := model.Remux(paths[fixture.GoodFile], mapped, spec, outPath)
	if err != nil {
		t.Fatal(err)
	}
	key := model.DerivedKey(*sum, spec.Rules, struct {
		Timescale uint32 `json:"target_timescale"`
	}{spec.TargetTimescale})
	m := model.BuildManifest(key, "product.mov", *sum, spec, res)
	return m, paths, spec
}

func TestManifestDeterministicAndSelfDigest(t *testing.T) {
	m1, _, _ := buildManifestFixture(t)
	m2, _, _ := buildManifestFixture(t)
	if m1.DerivedKey != m2.DerivedKey || m1.ManifestSHA256 != m2.ManifestSHA256 {
		t.Fatal("manifest digest/key must be deterministic")
	}
	if m1.ByteError != 0 || m1.TimeErrorTicks != 0 {
		t.Fatalf("clean fixture must report zero errors: %+v", m1)
	}
	if len(m1.Samples) != 8 || len(m1.Tracks) != 2 {
		t.Fatalf("manifest must enumerate every sample: %+v", m1)
	}
}

func TestManifestWriteLoadRoundTrip(t *testing.T) {
	m, _, _ := buildManifestFixture(t)
	dir := t.TempDir()
	path, err := model.WriteManifest(dir, m)
	if err != nil {
		t.Fatal(err)
	}
	if filepath.Base(path) != model.ManifestName {
		t.Fatalf("unexpected manifest path %s", path)
	}
	loaded, err := model.LoadManifest(path)
	if err != nil {
		t.Fatalf("load: %+v", err)
	}
	if loaded.ManifestSHA256 != m.ManifestSHA256 || loaded.DerivedKey != m.DerivedKey {
		t.Fatal("round-trip changed the manifest identity")
	}
}

func TestManifestTamperDetection(t *testing.T) {
	m, _, _ := buildManifestFixture(t)
	dir := t.TempDir()
	path, _ := model.WriteManifest(dir, m)
	// flip a byte in the output digest field on disk
	b := readBytes(t, path)
	b = flipDigestByte(b)
	if err := writeFile(path, b); err != nil {
		t.Fatal(err)
	}
	if _, err := model.LoadManifest(path); err == nil ||
		model.AsFault(err).Code != model.CodeManifestMismatch {
		t.Fatalf("tampered manifest must fail self-digest, got %v", err)
	}
}

func TestLoadMissingManifest(t *testing.T) {
	_, err := model.LoadManifest(filepath.Join(t.TempDir(), "nope.json"))
	if model.AsFault(err) == nil || model.AsFault(err).Code != model.CodeIO {
		t.Fatalf("want E_IO, got %v", err)
	}
}
