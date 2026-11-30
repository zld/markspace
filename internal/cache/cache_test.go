package cache

import (
	"os"
	"path/filepath"
	"testing"

	"continuity/internal/fingerprint"
)

func sampleFP(content string) fingerprint.Fingerprint {
	return fingerprint.Fingerprint{
		Path:          "mem://seg.mp4",
		Size:          int64(len(content)),
		WholeHash:     "whole-" + content,
		ContentHash:   "content-" + content,
		ContainerHash: "container-" + content,
		MetadataHash:  "meta-" + content,
	}
}

func writeFile(t *testing.T, dir, name, body string) string {
	t.Helper()
	p := filepath.Join(dir, name)
	if err := os.WriteFile(p, []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
	return p
}

func TestPutGetRoundTrip(t *testing.T) {
	root := t.TempDir()
	c, err := Open(root)
	if err != nil {
		t.Fatal(err)
	}
	src := writeFile(t, root, "in.mp4", "render-bytes")
	fp := sampleFP("v1")
	key := Key(fp, "params-1")
	entry, err := c.Put(Entry{
		Key: key, SourcePath: "mem://seg.mp4",
		Fingerprint: fp, ParamsHash: "params-1",
	}, src)
	if err != nil {
		t.Fatal(err)
	}
	got, ok := c.Get(key)
	if !ok || got.OutputSHA256 != entry.OutputSHA256 {
		t.Fatalf("verified get failed: ok=%v", ok)
	}
	// Reopening must reconstruct the same index.
	c2, err := Open(root)
	if err != nil || c2.Len() != 1 {
		t.Fatalf("persistence failed: %v len=%d", err, c2.Len())
	}
	if _, ok := c2.Get(key); !ok {
		t.Fatal("entry missing after reopen")
	}
}

func TestTamperedBlobBecomesMiss(t *testing.T) {
	root := t.TempDir()
	c, _ := Open(root)
	src := writeFile(t, root, "in.mp4", "original")
	fp := sampleFP("v1")
	key := Key(fp, "p")
	entry, err := c.Put(Entry{Key: key, SourcePath: fp.Path, Fingerprint: fp, ParamsHash: "p"}, src)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(c.BlobPath(*entry), []byte("tampered!!!"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, ok := c.Get(key); ok {
		t.Fatal("tampered blob must be treated as miss and evicted")
	}
	if c.Len() != 0 {
		t.Fatal("stale entry must be removed")
	}
}

func TestSamePathReplacementChangesKey(t *testing.T) {
	root := t.TempDir()
	c, _ := Open(root)
	path := "mem://seg.mp4"

	src1 := writeFile(t, root, "a.mp4", "v1-bytes")
	fp1 := sampleFP("v1")
	key1 := Key(fp1, "p")
	if _, err := c.Put(Entry{Key: key1, SourcePath: path, Fingerprint: fp1, ParamsHash: "p"}, src1); err != nil {
		t.Fatal(err)
	}

	// Same logical path, new content -> new fingerprint -> new key.
	src2 := writeFile(t, root, "b.mp4", "v2-bytes-different")
	fp2 := sampleFP("v2")
	key2 := Key(fp2, "p")
	if key1 == key2 {
		t.Fatal("replacement must produce a different key")
	}
	if _, err := c.Put(Entry{Key: key2, SourcePath: path, Fingerprint: fp2, ParamsHash: "p"}, src2); err != nil {
		t.Fatal(err)
	}
	if c.Len() != 2 {
		t.Fatalf("both entries should exist before invalidation: %d", c.Len())
	}
	if n := c.InvalidatePath(path); n != 2 {
		t.Fatalf("invalidate removed %d entries, want 2", n)
	}
	if _, ok := c.Get(key1); ok || c.Len() != 0 {
		t.Fatal("path invalidation must drop both generations")
	}
}

func TestParameterChangeMisses(t *testing.T) {
	root := t.TempDir()
	c, _ := Open(root)
	src := writeFile(t, root, "in.mp4", "x")
	fp := sampleFP("v1")
	k1 := Key(fp, "target-800")
	if _, err := c.Put(Entry{Key: k1, SourcePath: fp.Path, Fingerprint: fp, ParamsHash: "target-800"}, src); err != nil {
		t.Fatal(err)
	}
	if _, ok := c.Get(Key(fp, "target-1200")); ok {
		t.Fatal("different parameters must miss")
	}
}

func TestDeterministicIndexOrder(t *testing.T) {
	root := t.TempDir()
	c, _ := Open(root)
	for _, v := range []string{"a", "b", "c"} {
		src := writeFile(t, root, v+".mp4", v)
		fp := sampleFP(v)
		k := Key(fp, "p")
		if _, err := c.Put(Entry{Key: k, SourcePath: fp.Path, Fingerprint: fp, ParamsHash: "p"}, src); err != nil {
			t.Fatal(err)
		}
	}
	raw1, _ := os.ReadFile(filepath.Join(root, indexFile))
	// Rewriting with the same set must produce byte-identical JSON.
	if err := c.persist(); err != nil {
		t.Fatal(err)
	}
	raw2, _ := os.ReadFile(filepath.Join(root, indexFile))
	if string(raw1) != string(raw2) {
		t.Fatal("persist must be deterministic for the same entries")
	}
	if !jsonKeysSorted(raw1) {
		t.Fatal("index.json keys must be deterministically ordered")
	}
}

func jsonKeysSorted(raw []byte) bool {
	// Extract top-level map keys in their textual order: each entry key
	// is indented by two spaces and quoted at line start.
	var keys []string
	s := string(raw)
	for i := 0; i+2 < len(s); i++ {
		if (i == 0 || s[i-1] == '\n') && s[i] == ' ' && s[i+1] == ' ' && s[i+2] == '"' {
			j := i + 3
			for j < len(s) && s[j] != '"' {
				j++
			}
			keys = append(keys, s[i+3:j])
		}
	}
	for i := 1; i < len(keys); i++ {
		if keys[i-1] > keys[i] {
			return false
		}
	}
	return len(keys) >= 3
}
