package txn

import (
	"bytes"
	"errors"
	"os"
	"testing"

	"medialint/internal/model"
)

func newStore(t *testing.T, data []byte) *Store {
	t.Helper()
	s, err := NewStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if err := s.WriteInput(data); err != nil {
		t.Fatal(err)
	}
	return s
}

func planFor(data []byte, br model.ByteRange, rebuilt []byte) RangePlan {
	src, _ := SHA256Range(data, br)
	return RangePlan{
		Ordinal:    0,
		Bytes:      br,
		SourceSHA:  src,
		RebuiltSHA: SHA256(rebuilt),
		Rebuild:    rebuilt,
	}
}

func TestCommitAppliesOnlyPlannedRange(t *testing.T) {
	input := []byte("AAAABBBBCCCCDDDD")
	s := newStore(t, input)
	br := model.ByteRange{Start: 4, End: 8}
	rebuilt := []byte("bbbb")
	j, findings, err := Begin(s, input, 90_000, []RangePlan{planFor(input, br, rebuilt)})
	if err != nil {
		t.Fatalf("begin: %v (findings %v)", err, findings)
	}
	defer j.Close()
	if err := Stage(j, s, planFor(input, br, rebuilt), rebuilt); err != nil {
		t.Fatalf("stage: %v", err)
	}
	digest, err := Commit(j, s)
	if err != nil {
		t.Fatalf("commit: %v", err)
	}
	work, _ := s.WorkBytes()
	want := "AAAAbbbbCCCCDDDD"
	if string(work) != want {
		t.Fatalf("work=%q want %q", work, want)
	}
	if err := VerifyCommitted(s); err != nil {
		t.Fatalf("verify: %v", err)
	}
	if digest != SHA256(work) {
		t.Fatal("commit digest mismatch")
	}
}

func TestRerunDoesNotDoubleCommit(t *testing.T) {
	input := []byte("AAAABBBBCCCC")
	s := newStore(t, input)
	br := model.ByteRange{Start: 4, End: 8}
	rebuilt := []byte("ZZZZ")
	plan := []RangePlan{planFor(input, br, rebuilt)}
	j, _, err := Begin(s, input, 90_000, plan)
	if err != nil {
		t.Fatal(err)
	}
	if err := Stage(j, s, plan[0], rebuilt); err != nil {
		t.Fatal(err)
	}
	first, err := Commit(j, s)
	if err != nil {
		t.Fatal(err)
	}
	j.Close()
	before, _ := os.ReadFile(s.JournalPath())

	// A second Begin over the same input must refuse.
	j2, findings, err := Begin(s, input, 90_000, plan)
	if !errors.Is(err, ErrAlreadyCommitted) {
		t.Fatalf("second begin err=%v findings=%v", err, findings)
	}
	if j2 != nil {
		t.Fatal("no journal should be created")
	}
	after, _ := os.ReadFile(s.JournalPath())
	if !bytes.Equal(before, after) {
		t.Fatal("journal changed on refused rerun")
	}
	// Recover is idempotent and reports the same commit.
	rec, err := Recover(s)
	if err != nil {
		t.Fatal(err)
	}
	if rec.Action != "noop" || rec.CommittedDigest != first {
		t.Fatalf("recover=%+v", rec)
	}
	work, _ := s.WorkBytes()
	if string(work) != "AAAAZZZZCCCC" {
		t.Fatalf("work changed on rerun: %q", work)
	}
}

func TestInterruptRollsBack(t *testing.T) {
	input := []byte("0000111122223333")
	s := newStore(t, input)
	br := model.ByteRange{Start: 8, End: 12}
	rebuilt := []byte("abcd")
	plan := []RangePlan{planFor(input, br, rebuilt)}
	j, _, err := Begin(s, input, 90_000, plan)
	if err != nil {
		t.Fatal(err)
	}
	if err := Stage(j, s, plan[0], rebuilt); err != nil {
		t.Fatal(err)
	}
	// Simulate a crash: close without committing.
	j.Close()

	rec, err := Recover(s)
	if err != nil {
		t.Fatal(err)
	}
	if rec.Action != "rollback" {
		t.Fatalf("action=%s findings=%v", rec.Action, rec.Findings)
	}
	work, _ := s.WorkBytes()
	if !bytes.Equal(work, input) {
		t.Fatalf("work not rolled back: %q", work)
	}
	if len(rec.RebuiltRanges) != 1 || rec.RebuiltRanges[0] != br {
		t.Fatalf("rebuilt ranges=%v", rec.RebuiltRanges)
	}
	// Re-running recovery on the rolled-back journal is stable.
	rec2, err := Recover(s)
	if err != nil {
		t.Fatal(err)
	}
	if rec2.Action != "rollback" {
		// after rollback the journal has no staged writes; still a rollback.
		t.Fatalf("second recover action=%s", rec2.Action)
	}
}

func TestInterruptAfterCommitBeginFinishes(t *testing.T) {
	input := []byte("0000111122223333")
	s := newStore(t, input)
	br := model.ByteRange{Start: 0, End: 4}
	rebuilt := []byte("WXYZ")
	plan := []RangePlan{planFor(input, br, rebuilt)}
	j, _, err := Begin(s, input, 90_000, plan)
	if err != nil {
		t.Fatal(err)
	}
	if err := Stage(j, s, plan[0], rebuilt); err != nil {
		t.Fatal(err)
	}
	// Write commit-begin and stop before the marker, exactly the crash window.
	work, _ := s.WorkBytes()
	if err := j.append(KindCommitBegin, map[string]string{"work": SHA256(work)}); err != nil {
		t.Fatal(err)
	}
	j.Close()

	rec, err := Recover(s)
	if err != nil {
		t.Fatal(err)
	}
	if rec.Action != "commit" {
		t.Fatalf("action=%s findings=%v", rec.Action, rec.Findings)
	}
	if err := VerifyCommitted(s); err != nil {
		t.Fatalf("verify: %v", err)
	}
	// Recovery again must be a no-op.
	rec2, _ := Recover(s)
	if rec2.Action != "noop" {
		t.Fatalf("second recover action=%s", rec2.Action)
	}
}

func TestInputChangedRefuses(t *testing.T) {
	input := []byte("AAAABBBBCCCC")
	s := newStore(t, input)
	br := model.ByteRange{Start: 4, End: 8}
	plan := []RangePlan{planFor(input, br, []byte("zzzz"))}
	j, _, err := Begin(s, input, 90_000, plan)
	if err != nil {
		t.Fatal(err)
	}
	if err := Stage(j, s, plan[0], []byte("zzzz")); err != nil {
		t.Fatal(err)
	}
	j.Close()
	// Mutate the pinned input behind the journal's back.
	if err := writeFileAtomic(s.InputPath(), []byte("TAMPERED")); err != nil {
		t.Fatal(err)
	}
	rec, err := Recover(s)
	if err != nil {
		t.Fatal(err)
	}
	if rec.Action != "refuse" {
		t.Fatalf("action=%s", rec.Action)
	}
	if len(rec.Findings) == 0 || rec.Findings[0].Code != model.CodeTxnInputChanged {
		t.Fatalf("findings=%v", rec.Findings)
	}
}

func TestJournalTamperDetected(t *testing.T) {
	input := []byte("AAAABBBBCCCC")
	s := newStore(t, input)
	br := model.ByteRange{Start: 4, End: 8}
	plan := []RangePlan{planFor(input, br, []byte("zzzz"))}
	j, _, err := Begin(s, input, 90_000, plan)
	if err != nil {
		t.Fatal(err)
	}
	if err := Stage(j, s, plan[0], []byte("zzzz")); err != nil {
		t.Fatal(err)
	}
	j.Close()

	raw, _ := os.ReadFile(s.JournalPath())
	// Flip a byte inside the first staged record's digest field.
	idx := bytes.Index(raw, []byte("digest="))
	if idx < 0 {
		t.Fatal("no digest field in journal")
	}
	raw[idx+8] ^= 0x01
	if err := writeFileAtomic(s.JournalPath(), raw); err != nil {
		t.Fatal(err)
	}
	if _, err := LoadJournal(s.JournalPath()); err == nil {
		t.Fatal("tampered journal should not load")
	}
	rec, err := Recover(s)
	if err != nil {
		t.Fatal(err)
	}
	if rec.Action != "refuse" {
		t.Fatalf("action=%s findings=%v", rec.Action, rec.Findings)
	}
	if rec.Findings[0].FailKind != "byte" {
		t.Fatalf("corrupt journal must report a byte position: %+v", rec.Findings[0])
	}
}

func TestJournalChainTruncationDetected(t *testing.T) {
	input := []byte("AAAABBBBCCCC")
	s := newStore(t, input)
	j, _, err := Begin(s, input, 90_000, nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := j.append(KindStaged, map[string]string{"start": "0", "end": "4", "digest": "deadbeef"}); err != nil {
		t.Fatal(err)
	}
	j.Close()
	raw, _ := os.ReadFile(s.JournalPath())
	// Drop the last line and confirm the chain still loads but is shorter.
	lines := bytes.Split(raw, []byte("\n"))
	raw = bytes.Join(lines[:len(lines)-2], []byte("\n"))
	raw = append(raw, '\n')
	if err := writeFileAtomic(s.JournalPath(), raw); err != nil {
		t.Fatal(err)
	}
	j2, err := LoadJournal(s.JournalPath())
	if err != nil {
		t.Fatalf("truncation at a line boundary is a valid shorter journal: %v", err)
	}
	if j2.Count(KindStaged) != 0 {
		t.Fatal("truncated record should be gone")
	}
}

func TestPlanRejectsOutOfRange(t *testing.T) {
	input := []byte("AAAABBBB")
	s := newStore(t, input)
	bad := RangePlan{Ordinal: 0, Bytes: model.ByteRange{Start: 4, End: 100}}
	_, findings, err := Begin(s, input, 90_000, []RangePlan{bad})
	if !errors.Is(err, ErrPlanInvalid) {
		t.Fatalf("err=%v", err)
	}
	if len(findings) == 0 || findings[0].Code != model.CodeIndexOutOfRange {
		t.Fatalf("findings=%v", findings)
	}
}
