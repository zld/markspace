package archive

import (
	"crypto/sha256"
	"encoding/hex"
	"os"
	"path/filepath"
	"testing"
)

func TestWriteBlockAtomicAndIdempotent(t *testing.T) {
	dir := t.TempDir()
	payload := []byte("sample block payload")
	sum := sha256.Sum256(payload)
	digest := hex.EncodeToString(sum[:])

	path, n, err := WriteBlock(dir, digest, payload)
	if err != nil {
		t.Fatal(err)
	}
	if n != int64(len(payload)) {
		t.Fatalf("committed length %d, want %d", n, len(payload))
	}
	if _, err := os.Stat(path); err != nil {
		t.Fatalf("block not at final path: %v", err)
	}
	// No staging temp files may remain in the blocks directory.
	entries, _ := os.ReadDir(filepath.Join(dir, BlocksDir))
	for _, e := range entries {
		if filepath.Ext(e.Name()) == ".tmp" {
			t.Fatalf("staging temp leaked: %s", e.Name())
		}
	}
	// Re-writing the same digest reuses the file instead of failing.
	path2, _, err := WriteBlock(dir, digest, payload)
	if err != nil || path2 != path {
		t.Fatalf("resume must reuse block: %v", err)
	}

	// A payload that does not match the digest must be rejected and
	// must leave nothing behind.
	badDigest := sha256.Sum256([]byte("different"))
	if _, _, err := WriteBlock(dir, hex.EncodeToString(badDigest[:]), payload); err == nil {
		t.Fatal("digest mismatch must reject the commit")
	} else if be, ok := err.(*BlockError); !ok || be.Code != ErrBlockCorrupt {
		t.Fatalf("want %s, got %v", ErrBlockCorrupt, err)
	}
	if _, err := os.Stat(BlockPath(dir, hex.EncodeToString(badDigest[:]))); !os.IsNotExist(err) {
		t.Fatal("rejected block must not be present")
	}
}

func TestManifestRoundTripAndSelfHash(t *testing.T) {
	dir := t.TempDir()
	m := &Manifest{
		SampleID:    "sample-1",
		TotalFrames: 128,
		BlockFrames: 32,
		Format:      Format{SampleRate: 48000, Channels: 2, BitsPerSample: 16, FrameSize: 4},
		Blocks: []BlockEntry{
			{Index: 0, SHA256: "aa", StartSample: 0, EndSample: 32, Status: StatusCommitted, ArchiveOffset: 0, ArchiveLength: 128},
			{Index: 1, SHA256: "bb", StartSample: 32, EndSample: 64, Status: StatusCorrupt, FailureCode: ErrBlockCorrupt, FailureOffset: 40},
		},
	}
	if err := WriteManifest(dir, m); err != nil {
		t.Fatal(err)
	}
	got, err := ReadManifest(dir)
	if err != nil {
		t.Fatal(err)
	}
	if got.Version != CurrentManifestVersion || got.SampleID != "sample-1" || len(got.Blocks) != 2 {
		t.Fatalf("manifest round trip lost data: %+v", got)
	}
	if got.Blocks[1].FailureCode != ErrBlockCorrupt || got.Blocks[1].FailureOffset != 40 {
		t.Fatal("stable error location not preserved")
	}

	// Tampering with the on-disk JSON must invalidate the self-hash.
	raw, _ := os.ReadFile(filepath.Join(dir, ManifestName))
	raw[len(raw)-2] ^= 0x01
	if err := os.WriteFile(filepath.Join(dir, ManifestName), raw, 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := ReadManifest(dir); err == nil {
		t.Fatal("tampered manifest must fail self-hash verification")
	} else if be, ok := err.(*BlockError); !ok || be.Code != ErrManifest {
		t.Fatalf("want %s, got %v", ErrManifest, err)
	}
}
