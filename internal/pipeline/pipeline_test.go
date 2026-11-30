package pipeline

import (
	"path/filepath"
	"testing"

	"relayctl/internal/fault"
	"relayctl/internal/plan"
	"relayctl/internal/samplemedia"
	"relayctl/internal/scan"
)

func newInput(t *testing.T, seed uint64) Input {
	t.Helper()
	art := samplemedia.BuildMP4(samplemedia.MP4Spec{Seed: seed, PayloadBytes: 128})
	return Input{
		Path:   "clip/opening.mp4",
		Bytes:  art.Bytes,
		Params: map[string]string{"q": "high"},
	}
}

func defaultConstraints() plan.Constraints {
	return plan.Constraints{MinQuality: 4, Budget: 100, MaxSize: 1 << 20}
}

func defaultLimits() scan.Limits { return scan.Limits{} }

func TestRunHappyPathThenZeroRecompute(t *testing.T) {
	dir := t.TempDir()
	in := newInput(t, 17)
	streams := samplemedia.BuildRTP(samplemedia.DefaultRTP(17))

	first, err := Run(filepath.Join(dir, "run"), in, streams, defaultLimits(), defaultConstraints(), nil)
	if err != nil {
		t.Fatalf("first run failed: %v", err)
	}
	if first.DeliverableCount() != 3 {
		t.Fatalf("deliverable assets = %d, want 3", first.DeliverableCount())
	}
	if first.Recomputed != 6 {
		t.Fatalf("first run recomputed = %d, want all 6 nodes", first.Recomputed)
	}
	if first.RootSHA == "" {
		t.Fatal("root checksum missing")
	}

	// Unchanged rerun against the same root: zero recompute, same checksum.
	second, err := Run(filepath.Join(dir, "run"), in, streams, defaultLimits(), defaultConstraints(), nil)
	if err != nil {
		t.Fatal(err)
	}
	if second.Recomputed != 0 {
		t.Fatalf("unchanged rerun recomputed = %d, want 0", second.Recomputed)
	}
	if second.DeliverableCount() != 3 {
		t.Fatalf("rerun still reports %d deliverable assets", second.DeliverableCount())
	}
	if second.RootSHA != first.RootSHA {
		t.Fatal("rerun sha256 must be identical for identical inputs")
	}
}

func TestRunDetectsContentReplacement(t *testing.T) {
	dir := t.TempDir()
	in := newInput(t, 17)
	streams := samplemedia.BuildRTP(samplemedia.DefaultRTP(17))
	root := filepath.Join(dir, "run")
	first, err := Run(root, in, streams, defaultLimits(), defaultConstraints(), nil)
	if err != nil {
		t.Fatal(err)
	}
	// Same path, changed bytes: the index must force a full recompute.
	art := samplemedia.BuildMP4(samplemedia.MP4Spec{Seed: 17, PayloadBytes: 128})
	in.Bytes = samplemedia.ReplaceBytes(art.Bytes, art.Mdat.Offset+8, 99)
	second, err := Run(root, in, streams, defaultLimits(), defaultConstraints(), nil)
	if err != nil {
		t.Fatal(err)
	}
	if second.Recomputed == 0 {
		t.Fatal("content replacement must trigger recomputation")
	}
	if second.RootSHA == first.RootSHA {
		t.Fatal("changed content must move the root checksum")
	}
}

func TestRunTruncatedInputReportsOffset(t *testing.T) {
	dir := t.TempDir()
	art := samplemedia.BuildMP4(samplemedia.MP4Spec{Seed: 17, PayloadBytes: 128})
	cut, inj := samplemedia.TruncateInsideBox(art, "mdat", 40)
	in := Input{Path: "clip/x.mp4", Bytes: cut, Params: map[string]string{}}
	streams := samplemedia.BuildRTP(samplemedia.DefaultRTP(17))
	rep, err := Run(filepath.Join(dir, "bad"), in, streams, defaultLimits(), defaultConstraints(), nil)
	if !fault.Is(err, fault.CodeTruncatedBox) {
		t.Fatalf("want TRUNCATED_BOX, got %v", err)
	}
	if delta := rep.FaultOffset - inj.Offset; delta < -1 || delta > 1 {
		t.Fatalf("fault_offset %d not within 1 byte of injection %d", rep.FaultOffset, inj.Offset)
	}
	if !rep.Undeliverable {
		t.Fatal("corrupt input must be marked undeliverable")
	}
}

func TestRunBadLengthReportsOffset(t *testing.T) {
	dir := t.TempDir()
	art := samplemedia.BuildMP4(samplemedia.MP4Spec{Seed: 17, PayloadBytes: 128})
	bad, inj := samplemedia.CorruptBoxLength(art, "stco")
	in := Input{Path: "clip/x.mp4", Bytes: bad, Params: map[string]string{}}
	streams := samplemedia.BuildRTP(samplemedia.DefaultRTP(17))
	rep, err := Run(filepath.Join(dir, "badlen"), in, streams, defaultLimits(), defaultConstraints(), nil)
	if !fault.Is(err, fault.CodeBadLength) {
		t.Fatalf("want BAD_LENGTH_FIELD, got %v", err)
	}
	if rep.FaultOffset != inj.Offset {
		t.Fatalf("fault_offset = %d, want %d", rep.FaultOffset, inj.Offset)
	}
}

func TestRunInterruptionResumes(t *testing.T) {
	dir := t.TempDir()
	root := filepath.Join(dir, "resume")
	in := newInput(t, 17)
	streams := samplemedia.BuildRTP(samplemedia.DefaultRTP(17))

	// First run hard-fails at encode-a; earlier nodes stay checkpointed.
	rep1, err := Run(root, in, streams, defaultLimits(), defaultConstraints(),
		map[string]bool{nodeEncodeA: true})
	if !fault.Is(err, fault.CodeTaskFailed) {
		t.Fatalf("want injected TASK_FAILED, got %v", err)
	}
	if rep1.BlockedBy == "" {
		t.Fatal("dependents must report a blocking dependency")
	}

	// Resume without injection: digest matches reuse the completed prefix.
	rep2, err := Run(root, in, streams, defaultLimits(), defaultConstraints(), nil)
	if err != nil {
		t.Fatalf("resume failed: %v", err)
	}
	if rep2.ReusedCount() < 2 {
		t.Fatalf("resume reused %d nodes, want at least 2", rep2.ReusedCount())
	}
	if rep2.ResumeMS < 0 || rep2.ResumeMS >= 5000 {
		t.Fatalf("resume_ms = %d, want [0,5000)", rep2.ResumeMS)
	}
	if rep2.DeliverableCount() != 3 {
		t.Fatalf("resumed deliverables = %d, want 3", rep2.DeliverableCount())
	}

	// A final unchanged rerun recomputes nothing and keeps the checksum.
	rep3, err := Run(root, in, streams, defaultLimits(), defaultConstraints(), nil)
	if err != nil {
		t.Fatal(err)
	}
	if rep3.Recomputed != 0 || rep3.RootSHA != rep2.RootSHA {
		t.Fatalf("post-resume rerun not stable: recomputed=%d sha match=%v",
			rep3.Recomputed, rep3.RootSHA == rep2.RootSHA)
	}
}

func TestRunInfeasibleConstraint(t *testing.T) {
	dir := t.TempDir()
	in := newInput(t, 17)
	streams := samplemedia.BuildRTP(samplemedia.DefaultRTP(17))
	_, err := Run(filepath.Join(dir, "tight"), in, streams, defaultLimits(),
		plan.Constraints{MinQuality: 10, Budget: 100}, nil)
	if !fault.Is(err, fault.CodeConstraint) {
		t.Fatalf("want NO_FEASIBLE_PLAN, got %v", err)
	}
}
