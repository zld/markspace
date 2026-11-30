package pipeline

import (
	"os"
	"path/filepath"
	"testing"

	"mediasync/internal/mserr"
)

func plan(n int) []CommittedSegment {
	out := make([]CommittedSegment, n)
	for i := 0; i < n; i++ {
		out[i] = CommittedSegment{Number: i + 1, Start: int64(i) * 90000, End: int64(i+1) * 90000}
	}
	return out
}

func TestFirstRunResumeState(t *testing.T) {
	st, err := Resume(nil, plan(3))
	if err != nil {
		t.Fatal(err)
	}
	if st.Committed != 0 || st.NextSegment != 1 {
		t.Fatalf("state=%+v", st)
	}
}

func TestSaveLoadRoundTrip(t *testing.T) {
	dir := t.TempDir()
	st, err := OpenCheckpoint(filepath.Join(dir, "ck.json"))
	if err != nil {
		t.Fatal(err)
	}
	cp := &Checkpoint{Job: "job-1", PlanDigest: "p"}
	for _, s := range plan(2) {
		s.CacheKey = "k"
		s.Digest = "d"
		if err := cp.Append(s); err != nil {
			t.Fatal(err)
		}
	}
	if err := st.Save(cp); err != nil {
		t.Fatal(err)
	}
	loaded, err := st.Load("job-1")
	if err != nil {
		t.Fatal(err)
	}
	if loaded == nil || len(loaded.Committed) != 2 || loaded.Version != checkpointVersion {
		t.Fatalf("loaded=%+v", loaded)
	}
	rs, err := Resume(loaded, plan(3))
	if err != nil {
		t.Fatal(err)
	}
	if rs.Committed != 2 || rs.NextSegment != 3 {
		t.Fatalf("resume=%+v", rs)
	}
}

func TestLoadMissingIsNil(t *testing.T) {
	dir := t.TempDir()
	st, _ := OpenCheckpoint(filepath.Join(dir, "none.json"))
	cp, err := st.Load("job")
	if err != nil || cp != nil {
		t.Fatalf("cp=%+v err=%v", cp, err)
	}
}

func TestLoadRejectsWrongJob(t *testing.T) {
	dir := t.TempDir()
	st, _ := OpenCheckpoint(filepath.Join(dir, "ck.json"))
	cp := &Checkpoint{Job: "job-a"}
	cp.Append(CommittedSegment{Number: 1, Start: 0, End: 10})
	st.Save(cp)
	if _, err := st.Load("job-b"); !mserr.HasCode(err, mserr.CheckpointInvalid) {
		t.Fatalf("expected CheckpointInvalid, got %v", err)
	}
}

func TestAppendRejectsDuplicate(t *testing.T) {
	cp := &Checkpoint{Job: "j"}
	seg := CommittedSegment{Number: 1, Start: 0, End: 10}
	if err := cp.Append(seg); err != nil {
		t.Fatal(err)
	}
	if err := cp.Append(seg); !mserr.HasCode(err, mserr.DuplicateSegment) {
		t.Fatalf("expected DuplicateSegment, got %v", err)
	}
}

func TestAppendRejectsGap(t *testing.T) {
	cp := &Checkpoint{Job: "j"}
	cp.Append(CommittedSegment{Number: 1, Start: 0, End: 10})
	if err := cp.Append(CommittedSegment{Number: 3, Start: 10, End: 20}); !mserr.HasCode(err, mserr.CheckpointInvalid) {
		t.Fatalf("expected CheckpointInvalid, got %v", err)
	}
}

func TestAppendRejectsOverlap(t *testing.T) {
	cp := &Checkpoint{Job: "j"}
	cp.Append(CommittedSegment{Number: 1, Start: 0, End: 10})
	if err := cp.Append(CommittedSegment{Number: 2, Start: 5, End: 20}); !mserr.HasCode(err, mserr.CheckpointInvalid) {
		t.Fatalf("expected CheckpointInvalid, got %v", err)
	}
}

func TestAppendRejectsFirstNotOne(t *testing.T) {
	cp := &Checkpoint{Job: "j"}
	if err := cp.Append(CommittedSegment{Number: 2, Start: 0, End: 10}); !mserr.HasCode(err, mserr.CheckpointInvalid) {
		t.Fatalf("expected CheckpointInvalid, got %v", err)
	}
}

func TestResumeRejectsPlanMismatch(t *testing.T) {
	cp := &Checkpoint{Job: "j"}
	cp.Append(CommittedSegment{Number: 1, Start: 0, End: 10})
	// Plan's first segment differs.
	alt := []CommittedSegment{{Number: 1, Start: 0, End: 20}}
	if _, err := Resume(cp, alt); !mserr.HasCode(err, mserr.CheckpointInvalid) {
		t.Fatalf("expected CheckpointInvalid, got %v", err)
	}
	// Checkpoint longer than the plan.
	if _, err := Resume(cp, nil); !mserr.HasCode(err, mserr.CheckpointInvalid) {
		t.Fatalf("expected CheckpointInvalid, got %v", err)
	}
}

func TestPlanDigestStable(t *testing.T) {
	a := PlanDigest(plan(3))
	b := PlanDigest(plan(3))
	if a != b {
		t.Fatalf("digest not stable")
	}
	c := PlanDigest(plan(2))
	if a == c {
		t.Fatalf("digest should differ for different plans")
	}
}

func TestSaveAtomicLeavesNoTemp(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "ck.json")
	st, _ := OpenCheckpoint(path)
	cp := &Checkpoint{Job: "j"}
	cp.Append(CommittedSegment{Number: 1, Start: 0, End: 10})
	st.Save(cp)
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range entries {
		if filepath.Ext(e.Name()) == ".tmp" {
			t.Fatalf("temp file left behind: %s", e.Name())
		}
	}
}

func TestOpenCheckpointRejectsEmpty(t *testing.T) {
	if _, err := OpenCheckpoint(""); !mserr.HasCode(err, mserr.OutOfBounds) {
		t.Fatalf("expected OutOfBounds, got %v", err)
	}
}
