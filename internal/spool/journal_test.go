package spool

import (
	"crypto/sha256"
	"encoding/hex"
	"os"
	"path/filepath"
	"testing"

	"github.com/pion/rtp"

	"mediakernel/internal/fault"
	"mediakernel/internal/rtpin"
)

func writeSeg(t *testing.T, s *Spool, off uint64, body string) {
	t.Helper()
	raw := []byte(body)
	seg := &rtpin.Segment{
		Offset: off,
		Raw:    raw,
		Packet: &rtp.Packet{Header: rtp.Header{Version: 2, SequenceNumber: uint16(off)}, Payload: raw},
	}
	if err := s.Write(seg); err != nil {
		t.Fatalf("write at %d: %v", off, err)
	}
}

func TestWriteAndReopen(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "spool")
	s, err := Open(dir, 9)
	if err != nil {
		t.Fatal(err)
	}
	writeSeg(t, s, 0, "abc")
	writeSeg(t, s, 3, "def")
	writeSeg(t, s, 6, "ghi")
	if s.Watermark() != 9 || len(s.Intervals()) != 1 {
		t.Fatalf("watermark=%d intervals=%v", s.Watermark(), s.Intervals())
	}
	cp, err := s.Checkpoint()
	if err != nil {
		t.Fatal(err)
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}

	// Reopen: journal replay must rebuild identical state.
	s2, err := Open(dir, 9)
	if err != nil {
		t.Fatal(err)
	}
	defer s2.Close()
	if s2.Watermark() != 9 || len(s2.Intervals()) != 1 {
		t.Fatalf("after reopen watermark=%d intervals=%v", s2.Watermark(), s2.Intervals())
	}
	got, err := s2.Bytes()
	if err != nil || string(got) != "abcdefghi" {
		t.Fatalf("bytes = %q, %v", got, err)
	}
	wantSum := sha256.Sum256([]byte("abcdefghi"))
	if cp.SHA256 != hex.EncodeToString(wantSum[:]) {
		t.Fatalf("checkpoint sum %s, want %x", cp.SHA256, wantSum)
	}
}

func TestIdempotentRewrite(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "spool")
	s, _ := Open(dir, 6)
	writeSeg(t, s, 0, "abc")
	writeSeg(t, s, 0, "abc") // duplicate range: must be skipped
	writeSeg(t, s, 3, "def")
	if s.Watermark() != 6 {
		t.Fatalf("watermark = %d", s.Watermark())
	}
	journalBytes, _ := os.ReadFile(filepath.Join(dir, journalName))
	if lines := countLines(journalBytes); lines != 2 {
		t.Fatalf("journal lines = %d, want 2", lines)
	}
	got, _ := s.Bytes()
	if string(got) != "abcdef" {
		t.Fatalf("bytes = %q", got)
	}
}

func TestIntervalsMerge(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "spool")
	s, _ := Open(dir, 0)
	defer s.Close()
	writeSeg(t, s, 6, "ghi") // gap, not contiguous from zero
	if s.Watermark() != 0 {
		t.Fatalf("watermark with hole = %d", s.Watermark())
	}
	writeSeg(t, s, 0, "abc")
	writeSeg(t, s, 3, "def") // fills hole, everything merges
	if s.Watermark() != 9 || len(s.Intervals()) != 1 {
		t.Fatalf("watermark=%d intervals=%v", s.Watermark(), s.Intervals())
	}
}

func TestInterruptedResumeMatchesFullRun(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "spool")
	full := filepath.Join(t.TempDir(), "full")

	push := func(d string, off uint64, body string) {
		sp, err := Open(d, 9)
		if err != nil {
			t.Fatal(err)
		}
		writeSeg(t, sp, off, body)
		if _, err := sp.Checkpoint(); err != nil {
			t.Fatal(err)
		}
		if err := sp.Close(); err != nil {
			t.Fatal(err)
		}
	}
	// Interrupted run: two segments, process dies, resume with the third.
	push(dir, 0, "abc")
	push(dir, 3, "def")
	push(dir, 6, "ghi")
	// Full run in one open.
	sp, _ := Open(full, 9)
	writeSeg(t, sp, 0, "abc")
	writeSeg(t, sp, 3, "def")
	writeSeg(t, sp, 6, "ghi")
	sp.Close()

	interrupted, _ := Open(dir, 9)
	defer interrupted.Close()
	whole, _ := Open(full, 9)
	defer whole.Close()
	b1, _ := interrupted.Bytes()
	b2, _ := whole.Bytes()
	if sha256.Sum256(b1) != sha256.Sum256(b2) {
		t.Fatal("resumed output differs from full run")
	}
}

func TestJournalCorruptionDetected(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "spool")
	s, _ := Open(dir, 6)
	writeSeg(t, s, 0, "abc")
	writeSeg(t, s, 3, "def")
	s.Close()

	// Corrupt the data file: replay checksum must fail with the byte offset.
	dataPath := filepath.Join(dir, dataName)
	buf, _ := os.ReadFile(dataPath)
	buf[1] = 'X'
	os.WriteFile(dataPath, buf, filePerm)
	_, err := Open(dir, 6)
	fe := fault.AsError(err)
	if fe == nil || fe.Code != fault.CodeChecksumMismatch {
		t.Fatalf("want checksum mismatch, got %v", err)
	}
	if fe.Offset != 0 {
		t.Fatalf("offset = %d, want 0", fe.Offset)
	}
}

func TestTruncatedJournalDetected(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "spool")
	s, _ := Open(dir, 3)
	writeSeg(t, s, 0, "abc")
	s.Close()
	jp := filepath.Join(dir, journalName)
	buf, _ := os.ReadFile(jp)
	os.WriteFile(jp, buf[:len(buf)-5], filePerm) // cut the last record
	_, err := Open(dir, 3)
	if fault.AsError(err).Code != fault.CodeJournalCorrupt {
		t.Fatalf("want journal corrupt, got %v", err)
	}
}

func TestWriteBeyondTotalRejected(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "spool")
	s, _ := Open(dir, 3)
	defer s.Close()
	err := s.Write(&rtpin.Segment{Offset: 2, Raw: []byte("xx")})
	if fault.AsError(err).Code != fault.CodeLimitExceeded {
		t.Fatalf("want limit fault, got %v", err)
	}
}

func countLines(b []byte) int {
	n := 0
	for _, c := range b {
		if c == '\n' {
			n++
		}
	}
	return n
}
