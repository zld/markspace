package archive

import (
	"crypto/sha256"
	"encoding/hex"
	"os"
	"testing"
)

func payloadDigest(p []byte) string {
	sum := sha256.Sum256(p)
	return hex.EncodeToString(sum[:])
}

func TestRecoverIsolatesCorruption(t *testing.T) {
	dir := t.TempDir()
	good := []byte("good block bytes")
	corrupt := []byte("corrupt block bytes")
	dGood := payloadDigest(good)
	dCorrupt := payloadDigest(corrupt)

	if _, _, err := WriteBlock(dir, dGood, good); err != nil {
		t.Fatal(err)
	}
	if _, _, err := WriteBlock(dir, dCorrupt, corrupt); err != nil {
		t.Fatal(err)
	}
	// Corrupt the second payload in place while keeping its name.
	path := BlockPath(dir, dCorrupt)
	if err := os.WriteFile(path, []byte("tampered"), 0o644); err != nil {
		t.Fatal(err)
	}

	m := &Manifest{
		Blocks: []BlockEntry{
			{Index: 0, SHA256: dGood, Status: StatusCommitted, ArchiveOffset: 0, ArchiveLength: int64(len(good))},
			{Index: 1, SHA256: dCorrupt, Status: StatusCommitted, ArchiveOffset: 128, ArchiveLength: int64(len(corrupt))},
			{Index: 2, SHA256: "missing", Status: StatusCommitted, ArchiveOffset: 256, ArchiveLength: 8},
			{Index: 3, SHA256: "never", Status: StatusPending, ArchiveOffset: 384},
		},
	}
	healthy, failures, err := Recover(dir, m)
	if err != nil {
		t.Fatal(err)
	}
	if len(healthy) != 1 || healthy[0].Entry.SHA256 != dGood {
		t.Fatalf("only the intact block must recover: %+v", healthy)
	}
	if len(failures) != 3 {
		t.Fatalf("want 3 isolated failures, got %d: %+v", len(failures), failures)
	}
	codes := map[string]bool{}
	for _, f := range failures {
		codes[f.Code] = true
	}
	if !codes[ErrBlockCorrupt] || !codes[ErrBlockMissing] {
		t.Fatalf("failure codes incomplete: %v", codes)
	}
	// The corrupt block's failure must carry its archive offset.
	for _, f := range failures {
		if f.Code == ErrBlockCorrupt && f.Offset != 128 {
			t.Fatalf("stable failure offset lost: %+v", f)
		}
	}

	if dst, err := Quarantine(dir, dCorrupt); err != nil || dst == "" {
		t.Fatalf("quarantine failed: %v", err)
	}
	if _, err := os.Stat(BlockPath(dir, dCorrupt)); !os.IsNotExist(err) {
		t.Fatal("quarantined block must leave its committed path")
	}
}

func TestCheckpointResumeSemantics(t *testing.T) {
	dir := t.TempDir()
	cp := &Checkpoint{
		SampleID:         "sample-1",
		NextBlockIndex:   2,
		TotalBlocks:      5,
		BudgetBlocks:     2,
		CommittedDigests: []string{"d0", "d1"},
		Interrupted:      true,
	}
	if err := SaveCheckpoint(dir, cp); err != nil {
		t.Fatal(err)
	}
	got, ok, err := ReadCheckpoint(dir)
	if err != nil || !ok {
		t.Fatalf("checkpoint must reload: %v", err)
	}
	if got.NextBlockIndex != 2 || got.TotalBlocks != 5 || !got.Interrupted {
		t.Fatalf("checkpoint content lost: %+v", got)
	}
	pending := PendingIndices(got, 5)
	want := []int{2, 3, 4}
	if len(pending) != len(want) {
		t.Fatalf("pending = %v, want %v", pending, want)
	}
	for i := range want {
		if pending[i] != want[i] {
			t.Fatalf("pending = %v, want %v", pending, want)
		}
	}
	// Fresh directory: no checkpoint means everything is pending.
	if pending := PendingIndices(nil, 3); len(pending) != 3 || pending[0] != 0 {
		t.Fatalf("nil checkpoint should start from zero, got %v", pending)
	}
}
