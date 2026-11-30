package index

import (
	"os"
	"path/filepath"
	"testing"

	merrors "rtrepair/internal/errors"
)

func sampleEntries(n int, base uint32) []Entry {
	out := make([]Entry, n)
	for i := range out {
		out[i] = Entry{
			OrderIndex:     base + uint32(i),
			ExtendedSeq:    uint64(base) + uint64(i),
			RTPTimestamp:   1000 + base + uint32(i)*960,
			Source:         "src-a",
			Codec:          "opus",
			ClockRate:      48000,
			EventOffset:    int64(100 + i*55),
			EventLine:      int32(10 + i),
			PlayStartNum:   int64(i) * 20,
			PlayStartDen:   1000,
			PlayDurNum:     20,
			PlayDurDen:     1000,
			BoundaryReason: "",
			GapBefore:      0,
			Payload:        []byte{0x20, byte(i)},
			MP4MoofOffset:  int64(i * 200),
		}
	}
	return out
}

func TestChunkRoundTripAndTraceback(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "index.bin")
	s, err := Create(path, 4)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.WriteChunk(sampleEntries(4, 0)); err != nil {
		t.Fatal(err)
	}
	if _, err := s.WriteChunk(sampleEntries(3, 4)); err != nil {
		t.Fatal(err)
	}
	if s.TotalEntries() != 7 || s.CommittedChunks() != 2 {
		t.Fatalf("total=%d chunks=%d", s.TotalEntries(), s.CommittedChunks())
	}

	// Random access lands on the right entry and keeps original offsets.
	e, chunk, err := s.LookupByOrder(5)
	if err != nil {
		t.Fatal(err)
	}
	if chunk != 1 || e.OrderIndex != 5 || e.EventOffset != 100+1*55 || e.MP4MoofOffset != 200 {
		t.Fatalf("lookup traceback wrong: %+v chunk=%d", e, chunk)
	}
	if _, _, err := s.LookupByOrder(99); err == nil {
		t.Fatal("out-of-range lookup must error")
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
}

func TestResumeVerifiesCommittedChunks(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "index.bin")
	s, _ := Create(path, 2)
	m0, _ := s.WriteChunk(sampleEntries(2, 0))
	m1, _ := s.WriteChunk(sampleEntries(2, 2))
	hashBefore := s.ContentHash()
	s.Close()

	// Reopen and verify: both committed chunks must validate.
	r, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	ver, err := r.VerifyCommitted()
	if err != nil {
		t.Fatal(err)
	}
	if len(ver) != 2 || !ver[0].OK || !ver[1].OK {
		t.Fatalf("verification = %+v", ver)
	}
	if m0.SHA256 == m1.SHA256 {
		t.Fatal("distinct chunks must have distinct hashes")
	}
	if r.ContentHash() != hashBefore {
		t.Fatal("content hash must survive restart")
	}
	if r.CommittedChunks() != 2 {
		t.Fatalf("resumed chunks = %d", r.CommittedChunks())
	}
	r.Close()
}

func TestCorruptChunkFailsVerification(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "index.bin")
	s, _ := Create(path, 2)
	s.WriteChunk(sampleEntries(2, 0))
	s.WriteChunk(sampleEntries(2, 2))
	s.Close()

	// Flip a payload byte inside the second chunk frame.
	data, _ := os.ReadFile(path)
	for i := frameHeaderSize; i < len(data); i++ {
		if data[i] == 0x20 {
			data[i] ^= 0xff
			break
		}
	}
	if err := os.WriteFile(path, data, 0o644); err != nil {
		t.Fatal(err)
	}
	r, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer r.Close()
	ver, err := r.VerifyCommitted()
	if err != nil {
		t.Fatal(err)
	}
	bad := 0
	for _, v := range ver {
		if !v.OK {
			bad++
		}
	}
	if bad == 0 {
		t.Fatal("corruption was not detected")
	}
}

func TestTruncateDiscardsTailAndAllowsRecompute(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "index.bin")
	s, _ := Create(path, 2)
	s.WriteChunk(sampleEntries(2, 0))
	s.WriteChunk(sampleEntries(2, 2))
	s.WriteChunk(sampleEntries(2, 4))
	hash3 := s.ContentHash()

	// Simulate restart discovering chunk 3 is bad: keep 0..1, recompute 2.
	if err := s.TruncateToChunks(2); err != nil {
		t.Fatal(err)
	}
	if s.CommittedChunks() != 2 || s.TotalEntries() != 4 {
		t.Fatalf("after truncate chunks=%d total=%d", s.CommittedChunks(), s.TotalEntries())
	}
	s.WriteChunk(sampleEntries(2, 4))
	if s.CommittedChunks() != 3 || s.ContentHash() != hash3 {
		t.Fatalf("recomputed run must reproduce the same hash: %s vs %s", s.ContentHash(), hash3)
	}
	s.Close()
}

func TestDeterministicContentHashAcrossRuns(t *testing.T) {
	build := func(dir string) string {
		path := filepath.Join(dir, "index.bin")
		s, _ := Create(path, 3)
		s.WriteChunk(sampleEntries(3, 0))
		s.WriteChunk(sampleEntries(3, 3))
		h := s.ContentHash()
		s.Close()
		return h
	}
	if build(t.TempDir()) != build(t.TempDir()) {
		t.Fatal("identical input must yield identical content hash")
	}
}

func TestErrorsAreStructured(t *testing.T) {
	dir := t.TempDir()
	s, err := Create(filepath.Join(dir, "i.bin"), 1)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.WriteChunk(nil); err == nil {
		t.Fatal("empty chunk must be rejected")
	} else if me, ok := err.(*merrors.Error); !ok || me.Stage != merrors.StageIndex {
		t.Fatalf("not a structured index error: %v", err)
	}
	s.Close()
}
