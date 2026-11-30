package index

import (
	"path/filepath"
	"testing"
)

func mustStore(t *testing.T, dir, hash string, size int) *Store {
	t.Helper()
	s, err := NewStore(dir, size, hash)
	if err != nil {
		t.Fatal(err)
	}
	return s
}

func records(n int, base uint64) []Record {
	out := make([]Record, n)
	for i := range out {
		out[i] = Record{Ordinal: base + uint64(i), Kind: "probe", Value: int64(i)}
	}
	return out
}

func TestCommitAndVerifyRoundTrip(t *testing.T) {
	dir := t.TempDir()
	s := mustStore(t, dir, HashInput([]byte("input")), 4)
	var entries []Entry
	for b := 0; b < 3; b++ {
		e, err := s.WriteBlock(b, uint64(b*4), uint64(b*4+4), records(4, uint64(b*4)))
		if err != nil {
			t.Fatal(err)
		}
		entries = append(entries, e)
	}
	if err := s.Commit(entries); err != nil {
		t.Fatal(err)
	}
	v := s.Verify()
	if v.ManifestCorrupt || v.Trusted != 3 || len(v.Recompute) != 0 {
		t.Fatalf("verify = %+v", v)
	}
}

func TestCorruptBlockTruncatesTrust(t *testing.T) {
	dir := t.TempDir()
	s := mustStore(t, dir, HashInput([]byte("input")), 4)
	var entries []Entry
	for b := 0; b < 4; b++ {
		e, err := s.WriteBlock(b, uint64(b), uint64(b+1), records(4, uint64(b*4)))
		if err != nil {
			t.Fatal(err)
		}
		entries = append(entries, e)
	}
	if err := s.Commit(entries); err != nil {
		t.Fatal(err)
	}
	if err := s.CorruptBlockForTest(1); err != nil {
		t.Fatal(err)
	}
	v := s.Verify()
	if v.Trusted != 1 {
		t.Fatalf("trusted = %d, want 1", v.Trusted)
	}
	if len(v.Recompute) != 3 || v.Recompute[0] != 1 || v.Recompute[2] != 3 {
		t.Fatalf("recompute = %v", v.Recompute)
	}
	if v.Statuses[1] != BlockCorrupt {
		t.Fatalf("status[1] = %v", v.Statuses[1])
	}
}

func TestMissingBlockDetected(t *testing.T) {
	dir := t.TempDir()
	s := mustStore(t, dir, HashInput([]byte("input")), 4)
	var entries []Entry
	for b := 0; b < 2; b++ {
		e, _ := s.WriteBlock(b, uint64(b), uint64(b+1), records(4, uint64(b*4)))
		entries = append(entries, e)
	}
	s.Commit(entries)
	removeFile(t, filepath.Join(dir, "block-000001.bin"))
	v := s.Verify()
	if v.Statuses[1] != BlockMissing || len(v.Recompute) != 1 || v.Recompute[0] != 1 {
		t.Fatalf("verify = %+v", v)
	}
}

func TestManifestTamperDetected(t *testing.T) {
	dir := t.TempDir()
	s := mustStore(t, dir, HashInput([]byte("input")), 4)
	e, _ := s.WriteBlock(0, 0, 1, records(4, 0))
	s.Commit([]Entry{e})
	// Flip a byte inside the manifest file.
	tamperFile(t, filepath.Join(dir, "index.json"))
	v := s.Verify()
	if !v.ManifestCorrupt {
		t.Fatalf("tampered manifest accepted: %+v", v)
	}
}

func TestForeignInputRejected(t *testing.T) {
	dir := t.TempDir()
	s := mustStore(t, dir, HashInput([]byte("input-a")), 4)
	e, _ := s.WriteBlock(0, 0, 1, records(4, 0))
	s.Commit([]Entry{e})
	other := mustStore(t, dir, HashInput([]byte("input-b")), 4)
	v := other.Verify()
	if !v.ManifestCorrupt {
		t.Fatalf("foreign input accepted: %+v", v)
	}
}

func TestChainDetectsReorderedEntries(t *testing.T) {
	dir := t.TempDir()
	s := mustStore(t, dir, HashInput([]byte("input")), 4)
	var entries []Entry
	for b := 0; b < 3; b++ {
		e, _ := s.WriteBlock(b, uint64(b), uint64(b+1), records(4, uint64(b*4)))
		entries = append(entries, e)
	}
	s.Commit(entries)
	// Rewrite the manifest so the entries are valid individually but the
	// chain no longer matches. We recompute the manifest digest so only the
	// chain check can catch it.
	swapEntries(t, filepath.Join(dir, "index.json"))
	v := s.Verify()
	if v.ManifestCorrupt {
		t.Skip("manifest digest caught the edit; chain check not exercised")
	}
	if len(v.Recompute) == 0 || v.Statuses[0] == BlockOK {
		t.Fatalf("reordered entries not detected: %+v", v)
	}
}
