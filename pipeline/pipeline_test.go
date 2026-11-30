package pipeline

import (
	"path/filepath"
	"testing"

	"mediasync/model"
	"mediasync/store"
)

// runOnce is a small helper that processes one scenario end to end.
func runOnce(t *testing.T, dir string, sc Scenario, stateDir string) *JobReport {
	t.Helper()
	fs, err := GenerateFixtures(dir, 7)
	if err != nil {
		t.Fatal(err)
	}
	st, err := store.New(filepath.Join(stateDir, string(sc)))
	if err != nil {
		t.Fatal(err)
	}
	rep, err := Process(filepath.Join(dir, string(sc)), sc, fs.RTPOrder[sc], DefaultEngineConfig(), st)
	if err != nil {
		t.Fatal(err)
	}
	return rep
}

func TestNormalScenarioCommitsCleanly(t *testing.T) {
	dir, stateDir := t.TempDir(), t.TempDir()
	rep := runOnce(t, dir, ScenNormal, stateDir)
	if rep.Stage != store.StageCommitted {
		t.Fatalf("normal must COMMIT, got %s errors=%v", rep.Stage, rep.Errors)
	}
	if rep.SegmentCount != 3 || len(rep.Errors) != 0 || rep.VerificationOK != true {
		t.Fatalf("normal report wrong: %+v", rep)
	}
	if rep.DuplicateTotal != 0 {
		t.Fatalf("normal content must have no duplicates, got %d", rep.DuplicateTotal)
	}
}

func TestLateWrapTriggersReplayAndCommits(t *testing.T) {
	dir, stateDir := t.TempDir(), t.TempDir()
	rep := runOnce(t, dir, ScenLateWrap, stateDir)
	if rep.Stage != store.StageCommitted {
		t.Fatalf("late_wrap must COMMIT after replay, got %s errors=%v", rep.Stage, rep.Errors)
	}
	if rep.Replay == nil {
		t.Fatal("late_wrap must produce replay evidence")
	}
	// The late packet belongs to segment 2; replay starts at the finalized
	// segment 1 boundary and rebuilds only the two affected segments.
	if rep.Replay.RestartSegment != 1 || rep.Replay.Recomputed != 2 {
		t.Fatalf("replay position not minimal: %+v", rep.Replay)
	}
	if rep.NewDuplicates != 0 || rep.DuplicateTotal != 0 {
		t.Fatalf("replay must not manufacture duplicates: %+v", rep)
	}
	// The full state-machine path including REPLAYING must be in history.
	var sawReplay bool
	for _, tr := range rep.Transitions {
		if tr.To == store.StageReplaying {
			sawReplay = true
		}
	}
	if !sawReplay {
		t.Fatal("REPLAYING stage missing from history")
	}
}

func TestDuplicateDetectedButIdempotent(t *testing.T) {
	dir, stateDir := t.TempDir(), t.TempDir()
	first := runOnce(t, dir, ScenDuplicate, stateDir)
	if first.Stage != store.StageCommitted || first.DuplicateTotal == 0 {
		t.Fatalf("duplicate scenario must COMMIT with detected dups: %+v", first)
	}
	// Rerun against the same on-disk dedup state.
	st2, _ := store.New(filepath.Join(stateDir, "dup-rerun"))
	fs, _ := GenerateFixtures(dir, 7)
	second, err := Process(filepath.Join(dir, string(ScenDuplicate)), ScenDuplicate,
		fs.RTPOrder[ScenDuplicate], DefaultEngineConfig(), st2)
	if err != nil {
		t.Fatal(err)
	}
	if second.NewDuplicates != 0 {
		t.Fatalf("rerun added %d new duplicates, must be 0", second.NewDuplicates)
	}
}

func TestCorruptScenariosDoNotCommit(t *testing.T) {
	cases := []struct {
		sc      Scenario
		wantCat model.ErrorCategory
		wantOff bool
	}{
		{ScenTruncated, model.CatTruncatedMedia, true},
		{ScenMissing, model.CatMissingSegment, true},
	}
	for _, tc := range cases {
		dir, stateDir := t.TempDir(), t.TempDir()
		rep := runOnce(t, dir, tc.sc, stateDir)
		if rep.Stage == store.StageCommitted {
			t.Fatalf("%s must never commit", tc.sc)
		}
		if len(rep.Errors) != 1 || rep.Errors[0].Category != tc.wantCat {
			t.Fatalf("%s error category wrong: %+v", tc.sc, rep.Errors)
		}
		if tc.wantOff && rep.Errors[0].Offset < 0 {
			t.Fatalf("%s must annotate an input offset", tc.sc)
		}
	}
}
