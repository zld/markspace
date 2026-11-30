package index

import (
	"path/filepath"
	"testing"

	"continuity/internal/fixture"
	"continuity/internal/probe"
)

func probeFP(t *testing.T, spec fixture.Spec) *probe.Fingerprint {
	t.Helper()
	fp, err := probe.Parse(fixture.Build(spec), "seg.m4s")
	if err != nil {
		t.Fatal(err)
	}
	return fp
}

func TestDigestDistinguishesContentAndPackaging(t *testing.T) {
	spec := fixture.Spec{SequenceNumber: 1, BaseMediaTime: 0, SampleDurations: []uint32{100}}
	original := fixture.Build(spec)
	remuxed := fixture.RemuxOnly(original)

	a, err := probe.Parse(original, "a.m4s")
	if err != nil {
		t.Fatal(err)
	}
	b, err := probe.Parse(remuxed, "b.m4s")
	if err != nil {
		t.Fatal(err)
	}
	d1 := Compute("seg.m4s", a, int64(len(original)), 10)
	d2 := Compute("seg.m4s", b, int64(len(remuxed)), 10)
	if d1.Equal(d2) {
		t.Fatal("re-mux must change the digest even when payload bytes match")
	}
	// identical probe => identical digest, stable hash
	d1Again := Compute("seg.m4s", a, int64(len(original)), 10)
	if !d1.Equal(d1Again) || d1.Hash() != d1Again.Hash() {
		t.Fatal("digest must be deterministic for identical input")
	}
}

func TestStoreReuseAndRecompute(t *testing.T) {
	dir := t.TempDir()
	s, err := OpenStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	fp := probeFP(t, fixture.Spec{SequenceNumber: 2, SampleDurations: []uint32{100, 200}})
	d := Compute("seg.m4s", fp, 123, 555)

	if _, ok := s.Lookup(d); ok {
		t.Fatal("empty store must report no hit")
	}
	s.Put(Result{Digest: d, Output: []byte("confirmed-output")})
	if err := s.Save(); err != nil {
		t.Fatal(err)
	}

	// reload from disk: same digest reuses the cached output
	reloaded, err := OpenStore(filepath.Join(dir))
	if err != nil {
		t.Fatal(err)
	}
	got, ok := reloaded.Lookup(d)
	if !ok || string(got.Output) != "confirmed-output" {
		t.Fatalf("reused result lost: %+v %v", got, ok)
	}

	// changed packaging must miss, forcing recomputation
	changed := Compute("seg.m4s", probeFP(t, fixture.Spec{
		SequenceNumber: 2, BaseMediaTime: 9, SampleDurations: []uint32{100, 200},
	}), 124, 556)
	if _, ok := reloaded.Lookup(changed); ok {
		t.Fatal("changed digest must not be treated as reusable")
	}
}

func TestStoreAtomicSaveLeavesNoTempFiles(t *testing.T) {
	dir := t.TempDir()
	s, _ := OpenStore(dir)
	fp := probeFP(t, fixture.Spec{SequenceNumber: 1, SampleDurations: []uint32{10}})
	s.Put(Result{Digest: Compute("x", fp, 1, 1), Output: []byte("o")})
	if err := s.Save(); err != nil {
		t.Fatal(err)
	}
	matches, _ := filepath.Glob(filepath.Join(dir, ".index-*.tmp"))
	if len(matches) != 0 {
		t.Fatalf("staging temp files left behind: %v", matches)
	}
}
