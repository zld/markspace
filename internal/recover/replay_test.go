package recover

import (
	"errors"
	"os"
	"path/filepath"
	"testing"

	"mediasync/internal/fault"
	"mediasync/internal/store"
)

func open(t *testing.T, dir string) *store.Store {
	t.Helper()
	s, err := store.Open(dir, "demo-task")
	if err != nil {
		t.Fatal(err)
	}
	return s
}

func TestReplayCleanAndOrphan(t *testing.T) {
	dir := t.TempDir()
	s := open(t, dir)
	if err := s.Load(); err != nil {
		t.Fatal(err)
	}
	if _, _, err := s.Publish("video", []byte("frames")); err != nil {
		t.Fatal(err)
	}
	// Crash between artifact rename and journal commit on "audio".
	s.SetCrashAtPublish(2) // first publish in this store was "video"
	if _, _, err := s.Publish("audio", []byte("pcm")); !errors.Is(err, store.ErrCrash) {
		t.Fatalf("expected crash, got %v", err)
	}

	s2 := open(t, dir)
	rep, err := Replay(s2, []string{"audio", "video", "subs"})
	if err != nil {
		t.Fatal(err)
	}
	want := map[string]StageState{"video": StateComplete, "audio": StateOrphan, "subs": StateMissing}
	for _, st := range rep.Stages {
		if st.State != want[st.Stage] {
			t.Fatalf("stage %q state = %s, want %s", st.Stage, st.State, want[st.Stage])
		}
	}
	if rep.Reusable != 1 || rep.Adoptable != 1 || rep.Blocked != 0 {
		t.Fatalf("counts = %+v", rep)
	}
	if rep.Errors() != 0 {
		t.Fatalf("unexpected faults: %+v", rep.Faults.Faults)
	}
}

func TestReplayCorruptJournalBlocksAll(t *testing.T) {
	dir := t.TempDir()
	s := open(t, dir)
	if err := s.Load(); err != nil {
		t.Fatal(err)
	}
	if _, _, err := s.Publish("video", []byte("frames")); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, store.JournalFileName), []byte("garbage"), 0o644); err != nil {
		t.Fatal(err)
	}
	rep, err := Replay(open(t, dir), []string{"video", "audio"})
	if err == nil {
		t.Fatal("corrupt journal must return an error")
	}
	if rep.Blocked != 2 || rep.Errors() == 0 {
		t.Fatalf("corrupt journal did not block stages: %+v", rep)
	}
	if rep.Faults.Faults[0].Kind != fault.KindJournalCorrupt {
		t.Fatalf("wrong fault kind: %+v", rep.Faults.Faults)
	}
}

func TestReplayMismatchedArtifactBlocksStage(t *testing.T) {
	dir := t.TempDir()
	s := open(t, dir)
	if err := s.Load(); err != nil {
		t.Fatal(err)
	}
	e, _, err := s.Publish("video", []byte("frames"))
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, filepath.FromSlash(e.Artifact)), []byte("tampered"), 0o644); err != nil {
		t.Fatal(err)
	}
	rep, err := Replay(open(t, dir), []string{"video"})
	if err != nil {
		t.Fatal(err)
	}
	if rep.Stages[0].State != StateBlocked || rep.Blocked != 1 {
		t.Fatalf("tampered artifact not blocked: %+v", rep)
	}
	if rep.Faults.Faults[0].Kind != fault.KindArtifactMismatch {
		t.Fatalf("wrong fault: %+v", rep.Faults.Faults)
	}
}

func TestCountsDetectRepublish(t *testing.T) {
	rep := Report{Stages: []StageReport{
		{Stage: "a", State: StateComplete},
		{Stage: "b", State: StateComplete},
		{Stage: "c", State: StateMissing},
	}}
	c := Counts(rep, map[string]bool{"a": true, "c": true})
	if c.Reused != 2 || c.Republished != 1 || c.Missing != 1 {
		t.Fatalf("counts = %+v", c)
	}
}
