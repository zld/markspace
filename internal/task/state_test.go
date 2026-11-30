package task

import (
	"path/filepath"
	"testing"

	"mediad/internal/errorsx"
)

func openState(t *testing.T) *StateStore {
	t.Helper()
	s, err := OpenState(filepath.Join(t.TempDir(), "task.db"))
	if err != nil {
		t.Fatalf("open: %v", err)
	}
	t.Cleanup(func() { _ = s.Close() })
	return s
}

func TestEnqueueIdempotent(t *testing.T) {
	s := openState(t)
	rec := RunRecord{TaskKey: "k1", InputSHA: "in", ParamsCanonical: "{}"}
	got, created, err := s.Enqueue(rec)
	if err != nil || !created || got.State != StateQueued {
		t.Fatalf("first enqueue: created=%v rec=%+v err=%v", created, got, err)
	}
	_, created2, err := s.Enqueue(rec)
	if err != nil || created2 {
		t.Fatalf("second enqueue must be no-op, created=%v err=%v", created2, err)
	}
}

func TestLegalAndIllegalTransitions(t *testing.T) {
	s := openState(t)
	if _, _, err := s.Enqueue(RunRecord{TaskKey: "k"}); err != nil {
		t.Fatal(err)
	}
	if err := s.Transition("k", StateQueued, StateRunning); err != nil {
		t.Fatal(err)
	}
	if err := s.Transition("k", StateRunning, StateCheckpointed); err != nil {
		t.Fatal(err)
	}
	if err := s.Transition("k", StateCheckpointed, StateRunning); err != nil {
		t.Fatal(err)
	}
	if err := s.Transition("k", StateRunning, StateComplete); err != nil {
		t.Fatal(err)
	}
	// Terminal state cannot leave.
	err := s.Transition("k", StateComplete, StateRunning)
	if !errorsx.Is(err, errorsx.CatTask) {
		t.Fatalf("want task error, got %v", err)
	}
}

func TestTransitionGuardsConcurrentChange(t *testing.T) {
	s := openState(t)
	_, _, _ = s.Enqueue(RunRecord{TaskKey: "k"})
	_ = s.Transition("k", StateQueued, StateRunning)
	// Stale from-state must not match anymore.
	err := s.Transition("k", StateQueued, StateRunning)
	if !errorsx.Is(err, errorsx.CatTask) {
		t.Fatalf("want guarded transition failure, got %v", err)
	}
}

func TestListUnfinishedAndFailure(t *testing.T) {
	s := openState(t)
	_, _, _ = s.Enqueue(RunRecord{TaskKey: "a"})
	_, _, _ = s.Enqueue(RunRecord{TaskKey: "b"})
	keys, err := s.ListUnfinished()
	if err != nil || len(keys) != 2 || keys[0] != "a" || keys[1] != "b" {
		t.Fatalf("unfinished list wrong: %v err=%v", keys, err)
	}
	if err := s.Transition("a", StateQueued, StateRunning); err != nil {
		t.Fatal(err)
	}
	cs := NewCheckpointStore(s)
	if err := cs.Fail("a", errorsx.New(errorsx.CatTruncatedBox, "f.m4s", 2, "cut")); err != nil {
		t.Fatal(err)
	}
	rec, _ := s.Get("a")
	if rec.State != StateFailed || rec.LastError == "" {
		t.Fatalf("failure not recorded: %+v", rec)
	}
	keys, _ = s.ListUnfinished()
	if len(keys) != 1 || keys[0] != "b" {
		t.Fatalf("failed task must leave unfinished set: %v", keys)
	}
}
