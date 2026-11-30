package recovery

import (
	"errors"
	"testing"
)

func frags() []Fragment {
	return []Fragment{
		{Index: 0, InputStart: 0, InputEnd: 100, SeqStart: 0, SeqEnd: 9,
			Payloads: [][]byte{[]byte("frag0-data")}, StoredChecksum: "good", Corrupt: false},
		{Index: 1, InputStart: 100, InputEnd: 200, SeqStart: 10, SeqEnd: 19,
			Payloads: [][]byte{[]byte("frag1-data")}, StoredChecksum: "bad", Corrupt: true},
		{Index: 2, InputStart: 200, InputEnd: 300, SeqStart: 20, SeqEnd: 29,
			Payloads: [][]byte{[]byte("partial")}, Missing: 3, StoredChecksum: "x", Corrupt: true},
	}
}

func TestRecoverOnlyCorruptAndNeverRecoversLoss(t *testing.T) {
	r := NewRestorer(NewStore(t.TempDir()))
	sum, err := r.Recover(frags(), false)
	if err != nil {
		t.Fatal(err)
	}
	if len(sum.Planned) != 3 {
		t.Fatalf("first run plans all 3 fragments, got %d", len(sum.Planned))
	}
	// Only fragment 1 is corrupt and loss-free -> recovered.
	if sum.RecoveredCount != 1 {
		t.Fatalf("recovered count = %d, want 1", sum.RecoveredCount)
	}
	if sum.LossUnrecovered != 1 {
		t.Fatalf("loss-unrecovered = %d, want 1", sum.LossUnrecovered)
	}
	if rng := sum.RecoveredRanges; len(rng) != 1 || rng[0] != [2]int64{100, 200} {
		t.Fatalf("recovered range wrong: %v", rng)
	}
	// The loss fragment must be Done (verified) but flagged, not recovered.
	out := sum.Outputs[2]
	if !out.HasLoss || out.Recovered {
		t.Fatalf("loss fragment mislabeled: %+v", out)
	}
}

func TestResumeSkipsConfirmedAndIsChecksumStable(t *testing.T) {
	store := NewStore(t.TempDir())
	r := NewRestorer(store)
	first, err := r.Recover(frags(), false)
	if err != nil {
		t.Fatal(err)
	}
	// A second pass must reprocess nothing confirmed.
	second, err := r.Recover(frags(), true)
	if err != nil {
		t.Fatal(err)
	}
	if len(second.Planned) != 0 {
		t.Fatalf("resume planned %d fragments, want 0", len(second.Planned))
	}
	if second.SkippedConfirmed != 3 {
		t.Fatalf("skipped confirmed = %d, want 3", second.SkippedConfirmed)
	}
	if second.RecoveredCount != 0 {
		t.Fatal("resume must not re-count recovered fragments")
	}
	if second.FullChecksum != first.FullChecksum {
		t.Fatalf("full checksum differs across resume:\n first=%s\nsecond=%s",
			first.FullChecksum, second.FullChecksum)
	}
	// Checkpoint still exists and validates.
	cp, err := store.Load()
	if err != nil || cp.DoneCount != 3 {
		t.Fatalf("checkpoint state wrong: %+v err=%v", cp, err)
	}
}

func TestFailedPassKeepsPreviousCheckpoint(t *testing.T) {
	store := NewStore(t.TempDir())
	all := frags()

	// Seed the state of a run that crashed after committing fragments 0..1
	// but before fragment 2 completed.
	seed := &Checkpoint{
		CaseID: "recovery",
		Fragments: []FragState{
			{Index: 0, InputStart: 0, InputEnd: 100, SeqStart: 0, SeqEnd: 9,
				Done: true, Checksum: "c0"},
			{Index: 1, InputStart: 100, InputEnd: 200, SeqStart: 10, SeqEnd: 19,
				Done: true, Checksum: "c1"},
			{Index: 2, InputStart: 200, InputEnd: 300, SeqStart: 20, SeqEnd: 29,
				Done: false},
		},
	}
	if err := store.Save(seed); err != nil {
		t.Fatal(err)
	}
	cpBefore, _ := store.Load()

	// Resume: fragments 0..1 are confirmed and skipped, and an injected
	// failure on fragment 2 must not move the checkpoint.
	bad := NewRestorer(store)
	bad.FailIndex = 2
	_, err := bad.Recover(all, true)
	if !errors.Is(err, ErrInjectedFailure) {
		t.Fatalf("want injected failure, got %v", err)
	}
	cpAfter, err := store.Load()
	if err != nil {
		t.Fatalf("previous checkpoint must survive: %v", err)
	}
	if cpAfter.DoneCount != cpBefore.DoneCount {
		t.Fatalf("checkpoint regressed: %d -> %d", cpBefore.DoneCount, cpAfter.DoneCount)
	}
	if cpAfter.Fragments[0].Checksum != "c0" || !cpAfter.Fragments[0].Done {
		t.Fatal("confirmed fragment lost from surviving checkpoint")
	}
	if cpAfter.Fragments[2].Done {
		t.Fatal("failed fragment must not be marked done")
	}

	// A clean resume now finishes only the remaining fragment.
	finisher := NewRestorer(store)
	sum, err := finisher.Recover(all, true)
	if err != nil {
		t.Fatal(err)
	}
	if len(sum.Planned) != 1 || sum.Planned[0].Index != 2 {
		t.Fatalf("clean resume should plan only fragment 2, got %+v", sum.Planned)
	}
	if sum.SkippedConfirmed != 2 {
		t.Fatalf("confirmed fragments skipped = %d, want 2", sum.SkippedConfirmed)
	}
}

func TestChecksumDeterministic(t *testing.T) {
	a, _ := rebuild(frags()[1])
	b, _ := rebuild(frags()[1])
	if a.Checksum != b.Checksum || a.Checksum == "" {
		t.Fatal("fragment checksum must be deterministic")
	}
	if a.HasLoss {
		t.Fatal("fragment 1 has no loss")
	}
}

func TestCheckpointValidation(t *testing.T) {
	cp := &Checkpoint{
		Fragments: []FragState{
			{Index: 0, InputStart: 100, InputEnd: 50, Done: true, Checksum: "c"},
		},
	}
	if err := cp.Validate(); err == nil {
		t.Fatal("inverted interval must fail validation")
	}
	cp2 := &Checkpoint{
		Fragments: []FragState{
			{Index: 1, InputStart: 0, InputEnd: 10},
		},
	}
	if err := cp2.Validate(); err == nil {
		t.Fatal("non-contiguous indices must fail validation")
	}
	cp3 := &Checkpoint{
		Fragments: []FragState{
			{Index: 0, InputStart: 0, InputEnd: 10, Done: true, Checksum: ""},
		},
	}
	if err := cp3.Validate(); err == nil {
		t.Fatal("done fragment without checksum must fail validation")
	}

	// A stale persisted done count is repaired by recomputation, not rejected.
	cp4 := &Checkpoint{
		DoneCount: 99,
		Fragments: []FragState{
			{Index: 0, InputStart: 0, InputEnd: 10, Done: true, Checksum: "a"},
			{Index: 1, InputStart: 10, InputEnd: 20, Done: false},
		},
	}
	if err := cp4.Validate(); err != nil || cp4.DoneCount != 1 {
		t.Fatalf("stale done count should be recomputed: cp=%+v err=%v", cp4, err)
	}
}

func TestMissingCheckpointOnResume(t *testing.T) {
	r := NewRestorer(NewStore(t.TempDir()))
	plan, cp, err := r.Plan(frags(), true)
	if err != nil {
		t.Fatal(err)
	}
	if len(plan) != 3 || cp == nil {
		t.Fatal("resume without checkpoint should fall back to a full plan")
	}
}
