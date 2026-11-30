package index

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"os"
	"path/filepath"
	"testing"
)

// dg builds a plausible 64-hex digest from a short label so JSON round-trips
// exercise the same validation as production digests.
func dg(label string) Digest {
	sum := sha256.Sum256([]byte(label))
	return Digest(hex.EncodeToString(sum[:]))
}

// staticScanner lets fingerprint tests describe regions without media code.
type staticScanner struct {
	regions Regions
	parse   Digest
	err     error
}

func (s staticScanner) Scan(string) (Regions, Digest, error) {
	return s.regions, s.parse, s.err
}

func write(t *testing.T, path string, data []byte) {
	t.Helper()
	if err := os.WriteFile(path, data, 0o644); err != nil {
		t.Fatal(err)
	}
}

func TestFingerprintSeparatesContainerFromMetadata(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "a.mp4")
	// Layout: 4 header bytes, 4 container bytes, 4 metadata bytes, 4 trailing.
	write(t, path, []byte("HDR!CONTMDA!TRLK"))
	sc := staticScanner{
		regions: Regions{
			Container: []Span{{Off: 0, Len: 8}},
			Metadata:  []Span{{Off: 8, Len: 4}},
		},
		parse: hashOf([]byte("parse-v1")),
	}
	before, err := FingerprintFile(path, sc)
	if err != nil {
		t.Fatal(err)
	}

	// Metadata-only edit: same size and container bytes.
	write(t, path, []byte("HDR!CONTMDA2TRLK"))
	after, err := FingerprintFile(path, sc)
	if err != nil {
		t.Fatal(err)
	}
	if !after.MetadataChanged(before) {
		t.Fatal("metadata edit must change the metadata digest")
	}
	if after.ContainerChanged(before) {
		t.Fatal("metadata edit must not change the container digest")
	}
	if after.SameContent(before) {
		t.Fatal("content digest must catch the edit")
	}

	// Container edit: same size, same metadata.
	write(t, path, []byte("HDR?CONTMDA2TRLK"))
	third, err := FingerprintFile(path, sc)
	if err != nil {
		t.Fatal(err)
	}
	if !third.ContainerChanged(after) {
		t.Fatal("container edit must be seen")
	}
}

func TestFingerprintRejectsOutOfRangeSpan(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "a.mp4")
	write(t, path, []byte("0123456789"))
	sc := staticScanner{regions: Regions{Container: []Span{{Off: 8, Len: 10}}}}
	if _, err := FingerprintFile(path, sc); err == nil {
		t.Fatal("want span error")
	}
	sc = staticScanner{regions: Regions{Container: []Span{{Off: 0, Len: 8}, {Off: 4, Len: 2}}}}
	if _, err := FingerprintFile(path, sc); err == nil {
		t.Fatal("want overlap error")
	}
}

func TestStoreReconcileDecisions(t *testing.T) {
	dir := t.TempDir()
	s, err := OpenStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	base := Fingerprint{Path: "a.mp4", Size: 10, Container: dg("c1"), Metadata: dg("m1"), Content: dg("x1"), ParseIndex: dg("p1")}
	if act, _, err := s.Reconcile(base); err != nil || act != ActionParse {
		t.Fatalf("missing record: %v %v", act, err)
	}
	if err := s.Put(SegmentRecord{Path: base.Path, Finger: base}); err != nil {
		t.Fatal(err)
	}
	if act, _, _ := s.Reconcile(base); act != ActionReused {
		t.Fatalf("identical: %v", act)
	}
	metaOnly := base
	metaOnly.Metadata = dg("m2")
	metaOnly.Content = dg("x2")
	if act, _, _ := s.Reconcile(metaOnly); act != ActionMetadataExpired {
		t.Fatalf("metadata-only: %v", act)
	}
	container := base
	container.Container = dg("c2")
	container.Content = dg("x3")
	if act, _, _ := s.Reconcile(container); act != ActionParse {
		t.Fatalf("container: %v", act)
	}
	sameSize := base
	sameSize.Content = dg("x4") // same size, different bytes, same regions
	if act, _, _ := s.Reconcile(sameSize); act != ActionParse {
		t.Fatalf("in-place replacement: %v", act)
	}
}

func TestStoreSurvivesTruncatedIndex(t *testing.T) {
	dir := t.TempDir()
	s, _ := OpenStore(dir)
	s.Put(SegmentRecord{Path: "a.mp4", Finger: Fingerprint{Path: "a.mp4"}})
	write(t, filepath.Join(dir, "segments.json"), []byte(`{"version":1,"files":`))
	if _, err := s.Get("a.mp4"); err == nil {
		t.Fatal("corrupt store must not silently return an empty index")
	}
}

func TestCacheKeyIsFingerprintSensitive(t *testing.T) {
	c := NewCache(0)
	fp := Fingerprint{Content: dg("x1"), Metadata: dg("m1")}
	c.Put("a.mp4", fp, []byte("events"))
	if _, ok := c.Get("a.mp4", fp); !ok {
		t.Fatal("exact fingerprint must hit")
	}
	fp2 := fp
	fp2.Metadata = dg("m2")
	if _, ok := c.Get("a.mp4", fp2); ok {
		t.Fatal("changed metadata must miss")
	}
	c.Invalidate("a.mp4")
	if c.Len() != 0 {
		t.Fatalf("invalidate left %d entries", c.Len())
	}
}

func TestCacheEvictsFIFO(t *testing.T) {
	c := NewCache(10)
	c.Put("a", Fingerprint{Content: dg("1")}, make([]byte, 4))
	c.Put("b", Fingerprint{Content: dg("2")}, make([]byte, 4))
	c.Put("c", Fingerprint{Content: dg("3")}, make([]byte, 4))
	if c.Len() != 2 || c.Evictions != 1 {
		t.Fatalf("len=%d evictions=%d", c.Len(), c.Evictions)
	}
	if _, ok := c.Get("a", Fingerprint{Content: dg("1")}); ok {
		t.Fatal("oldest entry should be evicted")
	}
}

func TestCheckpointResumeAndInputChange(t *testing.T) {
	dir := t.TempDir()
	cp, err := OpenCheckpoint(dir)
	if err != nil {
		t.Fatal(err)
	}
	in := Fingerprint{Path: "in.mp4", Size: 5, Container: dg("c"), Metadata: dg("m"), Content: dg("x"), ParseIndex: dg("p")}
	verify := func() ([]Fingerprint, error) { return []Fingerprint{in}, nil }

	n, _, err := cp.Start("job-1", []Fingerprint{in})
	if err != nil || n != 0 {
		t.Fatalf("fresh start: n=%d err=%v", n, err)
	}
	if err := cp.CommitChunk(0, []byte(`{"a":1}`), 1, verify); err != nil {
		t.Fatal(err)
	}
	if err := cp.CommitChunk(1, []byte(`{"b":2}`), 1, verify); err != nil {
		t.Fatal(err)
	}
	if err := cp.CommitChunk(3, []byte(`{}`), 0, verify); err == nil {
		t.Fatal("out-of-order chunk must be refused")
	}

	// Reopen: two chunks resume.
	cp2, _ := OpenCheckpoint(dir)
	n, changed, err := cp2.Start("job-1", []Fingerprint{in})
	if err != nil || n != 2 || len(changed) != 0 {
		t.Fatalf("resume: n=%d changed=%v err=%v", n, changed, err)
	}
	chunks, err := cp2.LoadChunks()
	if err != nil || len(chunks) != 2 || string(chunks[1].Payload) != `{"b":2}` {
		t.Fatalf("load chunks: %v %v", chunks, err)
	}

	// Input replaced at the same path: reset to zero and report it.
	replaced := in
	replaced.Content = dg("y")
	cp3, _ := OpenCheckpoint(dir)
	n, changed, err = cp3.Start("job-1", []Fingerprint{replaced})
	if err != nil || n != 0 || len(changed) != 1 || changed[0] != "in.mp4" {
		t.Fatalf("replacement: n=%d changed=%v err=%v", n, changed, err)
	}
	if _, err := os.Stat(chunkPath(dir, 0)); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("stale chunk payloads must be removed on reset")
	}
}

func TestCheckpointRefusesCommitWithChangedInput(t *testing.T) {
	dir := t.TempDir()
	cp, _ := OpenCheckpoint(dir)
	in := Fingerprint{Path: "in.mp4", Content: dg("x")}
	if _, _, err := cp.Start("j", []Fingerprint{in}); err != nil {
		t.Fatal(err)
	}
	changed := in
	changed.Content = dg("y")
	verify := func() ([]Fingerprint, error) { return []Fingerprint{changed}, nil }
	err := cp.CommitChunk(0, []byte("x"), 1, verify)
	if !errors.Is(err, ErrInputChanged) {
		t.Fatalf("want ErrInputChanged, got %v", err)
	}
}

func TestCheckpointDetectsTamperedChunk(t *testing.T) {
	dir := t.TempDir()
	cp, _ := OpenCheckpoint(dir)
	in := Fingerprint{Path: "in.mp4", Content: dg("x")}
	verify := func() ([]Fingerprint, error) { return []Fingerprint{in}, nil }
	cp.Start("j", []Fingerprint{in})
	cp.CommitChunk(0, []byte("good"), 1, verify)
	write(t, chunkPath(dir, 0), []byte("evil"))
	if _, err := cp.LoadChunks(); err == nil {
		t.Fatal("tampered chunk must be rejected")
	}
}
