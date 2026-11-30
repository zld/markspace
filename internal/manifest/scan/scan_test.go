package scan

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func writeAll(t *testing.T, root string, files map[string]string) string {
	t.Helper()
	for name, body := range files {
		p := filepath.Join(root, name)
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	return filepath.Join(root, "normal.m3u8")
}

func fixtureFiles(segA, segB string) map[string]string {
	return map[string]string{
		"normal.m3u8": "#EXTM3U\n#EXT-X-TARGETDURATION:4\n#EXTINF:4.0,\na.m4s\n#EXTINF:4.0,\nb.m4s\n#EXT-X-ENDLIST\n",
		"a.m4s":       segA,
		"b.m4s":       segB,
	}
}

func TestScanReuseAndRebuild(t *testing.T) {
	root := t.TempDir()
	state := filepath.Join(root, ".state")
	manifest := writeAll(t, root, fixtureFiles("AAAA", "BBBB"))
	ctx := context.Background()

	first, err := Scan(ctx, state, root, manifest, Limits{})
	if err != nil {
		t.Fatal(err)
	}
	if !first.Rebuilt || first.Index.InputDigest == "" {
		t.Fatalf("first scan must rebuild: %+v", first)
	}
	digest1 := first.Index.InputDigest

	second, err := Scan(ctx, state, root, manifest, Limits{})
	if err != nil {
		t.Fatal(err)
	}
	if second.Rebuilt || second.Index.InputDigest != digest1 {
		t.Fatalf("unchanged input must reuse index: %+v", second)
	}

	// Same path, different segment content while the manifest keeps the
	// exact same bytes: segment-only replacement must still be detected.
	if err := os.WriteFile(filepath.Join(root, "a.m4s"), []byte("CCCC-modified"), 0o644); err != nil {
		t.Fatal(err)
	}
	third, err := Scan(ctx, state, root, manifest, Limits{})
	if err != nil {
		t.Fatal(err)
	}
	if !third.Rebuilt || third.Index.InputDigest == digest1 {
		t.Fatalf("replaced segment must rebuild with new digest: %+v", third)
	}

	// A manifest-only metadata update (same segment bytes) likewise rebuilds.
	if err := os.WriteFile(manifest,
		[]byte("#EXTM3U\n#EXT-X-TARGETDURATION:4\n#EXTINF:4.0,\na.m4s\n#EXTINF:4.0,\nb.m4s\n#EXT-X-ENDLIST\n# v2\n"),
		0o644); err != nil {
		t.Fatal(err)
	}
	fourth, err := Scan(ctx, state, root, manifest, Limits{})
	if err != nil || !fourth.Rebuilt {
		t.Fatalf("metadata update must rebuild: %v %+v", err, fourth)
	}
}

func TestScanCorruptIndexFallsBack(t *testing.T) {
	root := t.TempDir()
	state := filepath.Join(root, ".state")
	manifest := writeAll(t, root, fixtureFiles("AAAA", "BBBB"))
	ctx := context.Background()

	res, err := Scan(ctx, state, root, manifest, Limits{})
	if err != nil {
		t.Fatal(err)
	}
	digest, err := ManifestDigest(manifest, 0)
	if err != nil {
		t.Fatal(err)
	}
	idxPath := IndexPath(state, digest)
	if err := os.WriteFile(idxPath, []byte("{not json"), 0o644); err != nil {
		t.Fatal(err)
	}
	recovered, err := Scan(ctx, state, root, manifest, Limits{})
	if err != nil {
		t.Fatalf("corrupt index must fall back to full scan: %v", err)
	}
	if !recovered.Rebuilt || recovered.Index.InputDigest != res.Index.InputDigest {
		t.Fatal("fallback scan produced different index")
	}
}

func TestScanMissingIndexFallsBack(t *testing.T) {
	root := t.TempDir()
	state := filepath.Join(root, ".state")
	manifest := writeAll(t, root, fixtureFiles("AAAA", "BBBB"))
	if _, err := Scan(context.Background(), state, root, manifest, Limits{}); err != nil {
		t.Fatal(err)
	}
	digest, err := ManifestDigest(manifest, 0)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(IndexPath(state, digest)); err != nil {
		t.Fatal(err)
	}
	again, err := Scan(context.Background(), state, root, manifest, Limits{})
	if err != nil || !again.Rebuilt {
		t.Fatalf("missing index must trigger rebuild: %v %+v", err, again)
	}
}

func TestScanLocationIndependentReuse(t *testing.T) {
	base := t.TempDir()
	state := filepath.Join(base, ".state")
	rootA := filepath.Join(base, "a")
	manifestA := writeAll(t, rootA, fixtureFiles("AAAA", "BBBB"))
	first, err := Scan(context.Background(), state, rootA, manifestA, Limits{})
	if err != nil {
		t.Fatal(err)
	}
	if !first.Rebuilt {
		t.Fatal("first scan must rebuild")
	}

	// Copy the identical tree into a different absolute directory.
	rootB := filepath.Join(base, "b")
	if err := os.MkdirAll(rootB, 0o755); err != nil {
		t.Fatal(err)
	}
	for name, body := range fixtureFiles("AAAA", "BBBB") {
		p := filepath.Join(rootB, name)
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	manifestB := filepath.Join(rootB, "normal.m3u8")
	second, err := Scan(context.Background(), state, rootB, manifestB, Limits{})
	if err != nil {
		t.Fatal(err)
	}
	if second.Rebuilt {
		t.Fatal("identical content at a new path must reuse the content-addressed index")
	}
	if second.Index.InputDigest != first.Index.InputDigest {
		t.Fatal("input digest must be path independent")
	}
	// In-memory paths must be absolute under the new root, ready for reading.
	for _, f := range second.Index.Files {
		if !filepath.IsAbs(f.Path) || !strings.HasPrefix(f.Path, rootB) {
			t.Fatalf("rebased path not absolute under new root: %q", f.Path)
		}
	}
}

func TestScanRejectsOversizedSegment(t *testing.T) {
	root := t.TempDir()
	manifest := writeAll(t, root, fixtureFiles("AAAA", "BBBB"))
	_, err := Scan(context.Background(), filepath.Join(root, ".state"), root, manifest,
		Limits{MaxSegmentBytes: 2})
	if err == nil {
		t.Fatal("oversized segment accepted")
	}
}

func TestHashFileRejectsEmpty(t *testing.T) {
	root := t.TempDir()
	p := filepath.Join(root, "empty")
	if err := os.WriteFile(p, nil, 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := HashFile(p, 1024); err == nil {
		t.Fatal("empty file accepted")
	}
}
