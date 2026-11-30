package store

import (
	"testing"

	"mediasync/model"
)

func TestStageLifecycle(t *testing.T) {
	s, err := New(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	st, err := s.Init("job1")
	if err != nil {
		t.Fatal(err)
	}
	// Legal path NEW -> INDEXED -> RUNNING -> PAUSED -> REPLAYING -> RUNNING -> COMMITTED.
	for _, to := range []Stage{StageIndexed, StageRunning, StagePaused, StageReplaying, StageRunning, StageCommitted} {
		if err := s.Transition(st, to, ""); err != nil {
			t.Fatalf("transition to %s failed: %v", to, err)
		}
	}
	if st.Stage != StageCommitted || len(st.History) != 7 {
		t.Fatalf("unexpected end state: %+v", st)
	}
	// COMMITTED is terminal.
	if err := s.Transition(st, StageRunning, ""); err == nil {
		t.Fatal("expected terminal-state rejection")
	}
}

func TestIllegalTransitionRejected(t *testing.T) {
	s, _ := New(t.TempDir())
	st, _ := s.Init("job2")
	// NEW cannot jump straight to COMMITTED.
	err := s.Transition(st, StageCommitted, "")
	if me := model.AsMediaError(err); me == nil || me.Category != model.CatCheckpoint {
		t.Fatalf("want checkpoint error, got %v", err)
	}
	if st.Stage != StageNew {
		t.Fatal("state must not change on rejected transition")
	}
}

func TestCheckpointAndFailureRecovery(t *testing.T) {
	dir := t.TempDir()
	s, _ := New(dir)
	st, _ := s.Init("job3")
	if err := s.Transition(st, StageIndexed, ""); err != nil {
		t.Fatal(err)
	}
	if err := s.Transition(st, StageRunning, ""); err != nil {
		t.Fatal(err)
	}
	if err := s.AddCheckpoint(st, Checkpoint{SegmentIndex: 0, EventIndex: 0, UnifiedNS: 0}); err != nil {
		t.Fatal(err)
	}
	if err := s.AddCheckpoint(st, Checkpoint{SegmentIndex: 1, EventIndex: 12, UnifiedNS: 5000}); err != nil {
		t.Fatal(err)
	}
	if err := s.RecordFailure(st, FailureRecord{
		Category: string(model.CatLateEvent), Source: "seg1.m4s",
		Offset: 40, Sample: 7, SegmentIndex: 1, EventIndex: 19,
	}); err != nil {
		t.Fatal(err)
	}
	if st.Stage != StagePaused || st.Failure == nil || st.Failure.EventIndex != 19 {
		t.Fatalf("failure position not retained: %+v", st)
	}

	// Reload from disk: the recovery position must survive.
	reloaded, err := s.Load("job3")
	if err != nil {
		t.Fatal(err)
	}
	if reloaded.Stage != StagePaused || len(reloaded.Checkpoints) != 2 {
		t.Fatalf("persisted state wrong: %+v", reloaded)
	}
	if reloaded.Checkpoints[1].UnifiedNS != 5000 {
		t.Fatal("checkpoint ordering/content lost across reload")
	}
	if err := s.Transition(reloaded, StageReplaying, "resume"); err != nil {
		t.Fatal(err)
	}
	if err := s.ClearFailure(reloaded); err != nil {
		t.Fatal(err)
	}
	if reloaded.Failure != nil {
		t.Fatal("failure record should clear after recovery")
	}
}

func TestResetForRerunClearsStageButKeepsJob(t *testing.T) {
	dir := t.TempDir()
	s, _ := New(dir)
	st, _ := s.Init("job4")
	_ = s.Transition(st, StageIndexed, "")
	_ = s.Transition(st, StageRunning, "")
	_ = s.AddCheckpoint(st, Checkpoint{SegmentIndex: 0, EventIndex: 8, UnifiedNS: 1000})

	reset, err := s.ResetForRerun("job4")
	if err != nil {
		t.Fatal(err)
	}
	if reset.Stage != StageNew || len(reset.Checkpoints) != 0 || len(reset.History) != 1 {
		t.Fatalf("rerun state not reset: %+v", reset)
	}
	// The same job id is still loadable after reset (no "already exists").
	again, err := s.LoadOrInit("job4")
	if err != nil || again.Stage != StageNew {
		t.Fatalf("resumable reload failed: %+v err=%v", again, err)
	}
	// A brand-new job still initializes normally.
	fresh, err := s.LoadOrInit("job5")
	if err != nil || fresh.Stage != StageNew {
		t.Fatalf("fresh init failed: %v", err)
	}
}
