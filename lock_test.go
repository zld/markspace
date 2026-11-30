package archive

import (
	"errors"
	"os"
	"path/filepath"
	"testing"
)

func TestJobLockExcludesSecondWriter(t *testing.T) {
	dir := t.TempDir()
	first, err := acquireJobLock(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer first.release()
	_, err = acquireJobLock(dir)
	var se *StateError
	if !errors.As(err, &se) {
		t.Fatalf("second lock: %v", err)
	}
	first.release()
	second, err := acquireJobLock(dir)
	if err != nil {
		t.Fatalf("lock after release: %v", err)
	}
	second.release()
}

func TestNewJobRejectsEmptyDir(t *testing.T) {
	if _, err := NewJob(JobConfig{}, os.Stderr); err == nil {
		t.Fatal("empty directory accepted")
	}
}

func TestStateFilesLiveUnderScenarioDir(t *testing.T) {
	dir := t.TempDir()
	job, err := NewJob(JobConfig{Dir: dir, Seed: 1, Scenario: ScenarioNormal}, os.Stderr)
	if err != nil {
		t.Fatal(err)
	}
	if got := filepath.Base(job.Dir()); got != "seed1-normal" {
		t.Fatalf("dir=%q", got)
	}
}
