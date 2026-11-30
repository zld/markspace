package task

import (
	"os"
	"path/filepath"
	"testing"
)

func TestCheckpointThenResume(t *testing.T) {
	ss := openState(t)
	cs := NewCheckpointStore(ss)
	_, _, _ = ss.Enqueue(RunRecord{TaskKey: "tk", InputSHA: "in", ParamsCanonical: "{}"})
	if err := cs.MarkRunning("tk"); err != nil {
		t.Fatal(err)
	}
	if err := cs.SaveCheckpoint(Checkpoint{
		TaskKey: "tk", Stage: StageIndex, StageStatus: "complete",
		ResultSHA: "abc", Reason: "first-run",
	}); err != nil {
		t.Fatal(err)
	}
	rec, _ := ss.Get("tk")
	if rec.State != StateCheckpointed || rec.Stage != StageIndex {
		t.Fatalf("state not checkpointed: %+v", rec)
	}
	cp, ok, err := cs.GetCheckpoint("tk", StageIndex)
	if err != nil || !ok || cp.ResultSHA != "abc" {
		t.Fatalf("checkpoint readback failed: %+v ok=%v err=%v", cp, ok, err)
	}
	if _, ok, _ := cs.GetCheckpoint("tk", StageMerge); ok {
		t.Fatal("future stage must not appear checkpointed")
	}
	// Resume: back to running for the next stage, index stage stays done.
	if err := cs.MarkRunning("tk"); err != nil {
		t.Fatal(err)
	}
	rec, _ = ss.Get("tk")
	if rec.State != StateRunning {
		t.Fatalf("resume state = %s", rec.State)
	}
	if err := cs.Complete("tk", "manifest-sha", 3, 1); err != nil {
		t.Fatal(err)
	}
	rec, _ = ss.Get("tk")
	if rec.State != StateComplete || rec.Reused != 3 || rec.ManifestSHA != "manifest-sha" {
		t.Fatalf("completion wrong: %+v", rec)
	}
}

func TestAtomicWriteFile(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "out", "playlist.txt")
	if err := AtomicWriteFile(path, []byte("deterministic\n")); err != nil {
		t.Fatal(err)
	}
	got, err := os.ReadFile(path)
	if err != nil || string(got) != "deterministic\n" {
		t.Fatalf("atomic write content wrong: %q err=%v", got, err)
	}
	entries, _ := os.ReadDir(filepath.Dir(path))
	for _, e := range entries {
		if e.Name()[0] == '.' {
			t.Fatalf("temp file leaked: %s", e.Name())
		}
	}
}
