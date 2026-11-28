package checkpoint

import (
	"os"
	"path/filepath"
	"testing"

	"archivectl/internal/clock"
)

func newStore(t *testing.T) *Store {
	t.Helper()
	now := int64(1000)
	s, err := Open(Options{Dir: filepath.Join(t.TempDir(), "ckpt"), Now: func() int64 { now++; return now }})
	if err != nil {
		t.Fatal(err)
	}
	return s
}

func TestSaveLoadRoundTrip(t *testing.T) {
	s := newStore(t)
	st := NewState("run1", "/work", 1)
	if err := st.BeginStage(StageDiscover, "fp1", 2); err != nil {
		t.Fatal(err)
	}
	st.CompleteStage(StageDiscover, "d1", []string{"a"}, []string{"k1"}, nil, 3)
	if err := s.Save(st); err != nil {
		t.Fatal(err)
	}
	got, err := s.Load("run1")
	if err != nil {
		t.Fatal(err)
	}
	if got.Stages[StageDiscover].Status != "complete" || got.Stages[StageDiscover].OutputDigest != "d1" {
		t.Fatalf("stages=%+v", got.Stages)
	}
	if got.LastComplete() != StageDiscover || got.FirstIncomplete() != StageIndex {
		t.Fatalf("complete=%s incomplete=%s", got.LastComplete(), got.FirstIncomplete())
	}
}

func TestCorruptCheckpointDetected(t *testing.T) {
	s := newStore(t)
	st := NewState("run2", "/work", 1)
	if err := s.Save(st); err != nil {
		t.Fatal(err)
	}
	data, _ := os.ReadFile(s.Path("run2"))
	// Flip one byte inside the body to break the checksum.
	idx := len(data) / 2
	data[idx] ^= 0xff
	os.WriteFile(s.Path("run2"), data, 0o644)
	if _, err := s.Load("run2"); clock.CodeOf(err) != clock.CodeCheckpoint {
		t.Fatalf("code=%s", clock.CodeOf(err))
	}
}

func TestInjectedInterruptionLeavesStaging(t *testing.T) {
	s := newStore(t)
	st := NewState("run3", "/work", 1)
	s.FailAfter = true
	if err := s.Save(st); clock.CodeOf(err) != clock.CodeInterrupted {
		t.Fatalf("err=%v", err)
	}
	staging := s.FindStaging()
	if len(staging) != 1 {
		t.Fatalf("staging=%v", staging)
	}
	if _, err := s.Load("run3"); err == nil {
		t.Fatal("interrupted save must not produce a loadable checkpoint")
	}
	n, err := s.CleanupStaging()
	if err != nil || n != 1 {
		t.Fatalf("cleanup n=%d err=%v", n, err)
	}
	if len(s.FindStaging()) != 0 {
		t.Fatal("staging should be gone")
	}
}

func TestNeedsStageAndInvalidateFrom(t *testing.T) {
	st := NewState("r", "/w", 1)
	if !st.NeedsStage(StageIndex, "fp") {
		t.Fatal("missing stage should be needed")
	}
	_ = st.BeginStage(StageIndex, "fp", 2)
	st.CompleteStage(StageIndex, "d", nil, nil, nil, 2)
	if st.NeedsStage(StageIndex, "fp") {
		t.Fatal("matching stage should be reused")
	}
	if !st.NeedsStage(StageIndex, "changed") {
		t.Fatal("input fingerprint change must re-run")
	}
	st.CompleteStage(StageSubtitle, "d2", nil, nil, nil, 3)
	dropped := st.InvalidateFrom(StageSubtitle)
	if len(dropped) != 1 || dropped[0] != StageSubtitle {
		t.Fatalf("dropped=%v", dropped)
	}
	if _, ok := st.Stages[StageIndex]; !ok {
		t.Fatal("earlier stage must survive")
	}
}

func TestPlanRecovery(t *testing.T) {
	st := NewState("r", "/w", 1)
	st.CompleteStage(StageDiscover, "d1", nil, nil, nil, 2)
	st.CompleteStage(StageIndex, "d2", nil, nil, nil, 3)
	st.FailStage(StageSubtitle, "boom", 4)
	rec := PlanRecovery(st)
	if rec.LastComplete != StageIndex {
		t.Fatalf("last=%s", rec.LastComplete)
	}
	if rec.ResumeFrom != StageSubtitle {
		t.Fatalf("resume=%s", rec.ResumeFrom)
	}
	if len(rec.Skipped) != 2 {
		t.Fatalf("skipped=%v", rec.Skipped)
	}
	if len(rec.PartialStages) != 1 || rec.PartialStages[0] != StageSubtitle {
		t.Fatalf("partial=%v", rec.PartialStages)
	}
}

func TestAffectedStages(t *testing.T) {
	got := AffectedStages([]string{"container-index", "content"})
	if len(got) != 1 || got[0] != StageIndex {
		t.Fatalf("affected=%v", got)
	}
	got = AffectedStages([]string{"metadata-index", "subtitle-parse"})
	if len(got) != 2 || got[0] != StageIndex || got[1] != StageSubtitle {
		t.Fatalf("affected=%v", got)
	}
}

func TestRollbackRestoresSnapshot(t *testing.T) {
	s := newStore(t)
	st := NewState("run", "/w", 1)
	st.CompleteStage(StageDiscover, "d1", nil, nil, nil, 2)
	st.Manifest = "man1"
	st.SnapshotPrev()
	// Simulate the next run overwriting state and failing mid-stage.
	st.Manifest = "man2"
	st.Stages = map[string]StageState{}
	st.CompleteStage(StageDiscover, "d2", nil, nil, nil, 3)
	partialPath := filepath.Join(t.TempDir(), "partial.bin")
	os.WriteFile(partialPath, []byte("partial"), 0o644)
	st.Staging = []string{partialPath}

	rb, err := s.RollbackToPrev(st, "injected failure")
	if err != nil {
		t.Fatal(err)
	}
	if !rb.Success || rb.FromManifest != "man2" || rb.ToManifest != "man1" {
		t.Fatalf("rollback=%+v", rb)
	}
	if st.Manifest != "man1" || st.Stages[StageDiscover].OutputDigest != "d1" {
		t.Fatalf("state not restored: %+v", st)
	}
	if _, err := os.Stat(partialPath); err == nil {
		t.Fatal("staging artifact should be removed")
	}
	// Rollback is persisted.
	loaded, err := s.Load("run")
	if err != nil {
		t.Fatal(err)
	}
	if len(loaded.Rollbacks) != 1 || !loaded.Rollbacks[0].Success {
		t.Fatalf("rollbacks=%+v", loaded.Rollbacks)
	}
}

func TestRollbackWithoutSnapshotFails(t *testing.T) {
	s := newStore(t)
	st := NewState("run", "/w", 1)
	if _, err := s.RollbackToPrev(st, "no snapshot"); clock.CodeOf(err) != clock.CodeRollback {
		t.Fatalf("code=%s", clock.CodeOf(err))
	}
	if len(st.Rollbacks) != 1 || st.Rollbacks[0].Success {
		t.Fatalf("rollbacks=%+v", st.Rollbacks)
	}
}
