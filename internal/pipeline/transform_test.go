package pipeline

import (
	"os"
	"path/filepath"
	"testing"

	"continuity/internal/fixture"
)

// workspace builds a self-contained HLS tree with three CMAF segments.
func workspace(t *testing.T) string {
	t.Helper()
	root := t.TempDir()
	m3u8 := "#EXTM3U\n#EXT-X-VERSION:7\n#EXT-X-TARGETDURATION:2\n"
	names := []string{"seg0.m4s", "seg1.m4s", "seg2.m4s"}
	base := []uint64{0, 3000, 6000}
	for i, name := range names {
		seg := fixture.Build(fixture.Spec{
			SequenceNumber:  uint32(i),
			TrackID:         1,
			BaseMediaTime:   base[i],
			Timescale:       90000,
			SampleDurations: []uint32{3000, 3000},
		})
		if err := os.WriteFile(filepath.Join(root, name), seg, 0o644); err != nil {
			t.Fatal(err)
		}
		m3u8 += "#EXTINF:2.0,\n" + name + "\n"
	}
	m3u8 += "#EXT-X-ENDLIST\n"
	if err := os.WriteFile(filepath.Join(root, "index.m3u8"), []byte(m3u8), 0o644); err != nil {
		t.Fatal(err)
	}
	return root
}

func optsFor(root, stateDir, runID string) Options {
	return Options{
		Root: root, ManifestName: "index.m3u8",
		StateDir: stateDir, RunID: runID, FailAfter: -1,
	}
}

func TestRunAllRecomputedFirstTime(t *testing.T) {
	root := workspace(t)
	stateDir := filepath.Join(root, "state")
	rep, err := Run(optsFor(root, stateDir, "run-1"))
	if err != nil {
		t.Fatal(err)
	}
	if len(rep.Assets) != 3 {
		t.Fatalf("assets = %d, want 3", len(rep.Assets))
	}
	if rep.Recomputed != 3 || rep.Reused != 0 {
		t.Fatalf("recomputed=%d reused=%d, want 3/0", rep.Recomputed, rep.Reused)
	}
	if rep.SHA256 == "" || rep.ErrorOffset != -1 {
		t.Fatalf("report missing hash or spurious error offset: %+v", rep)
	}
}

func TestSecondRunReusesAllAndIsDeterministic(t *testing.T) {
	root := workspace(t)
	stateDir := filepath.Join(root, "state")
	first, err := Run(optsFor(root, stateDir, "run-1"))
	if err != nil {
		t.Fatal(err)
	}
	second, err := Run(optsFor(root, stateDir, "run-1"))
	if err != nil {
		t.Fatal(err)
	}
	if second.Reused != 3 || second.Recomputed != 0 {
		t.Fatalf("second run recomputed=%d reused=%d, want 0/3",
			second.Recomputed, second.Reused)
	}
	if first.SHA256 != second.SHA256 {
		t.Fatalf("determinism broken: %s vs %s", first.SHA256, second.SHA256)
	}
}

func TestChangedSegmentRecomputesOnlyOne(t *testing.T) {
	root := workspace(t)
	stateDir := filepath.Join(root, "state")
	if _, err := Run(optsFor(root, stateDir, "run-1")); err != nil {
		t.Fatal(err)
	}
	// replace the middle segment's content (shift base media time)
	changed := fixture.Build(fixture.Spec{
		SequenceNumber:  1,
		TrackID:         1,
		BaseMediaTime:   3500,
		Timescale:       90000,
		SampleDurations: []uint32{3000, 3000},
	})
	if err := os.WriteFile(filepath.Join(root, "seg1.m4s"), changed, 0o644); err != nil {
		t.Fatal(err)
	}
	rep, err := Run(optsFor(root, stateDir, "run-1"))
	if err != nil {
		t.Fatal(err)
	}
	if rep.Recomputed != 1 || rep.Reused != 2 {
		t.Fatalf("recomputed=%d reused=%d, want 1/2", rep.Recomputed, rep.Reused)
	}
}

func TestTruncatedSegmentReportsOffsetZero(t *testing.T) {
	root := workspace(t)
	stateDir := filepath.Join(root, "state")
	orig, err := os.ReadFile(filepath.Join(root, "seg2.m4s"))
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "seg2.m4s"),
		fixture.TruncateHeader(orig), 0o644); err != nil {
		t.Fatal(err)
	}
	rep, err := Run(optsFor(root, stateDir, "run-x"))
	if err != nil {
		t.Fatal(err)
	}
	if rep.ErrorOffset != 0 {
		t.Fatalf("error offset = %d, want 0", rep.ErrorOffset)
	}
	if len(rep.Errors) == 0 {
		t.Fatal("truncated segment must produce a recorded error")
	}
	// the two healthy assets were still processed
	if len(rep.Assets) != 2 {
		t.Fatalf("healthy assets = %d, want 2", len(rep.Assets))
	}
}

func TestResumeAfterInterruptionKeepsHash(t *testing.T) {
	root := workspace(t)
	stateDir := filepath.Join(root, "state")

	// uninterrupted reference run in its own state directory
	refState := filepath.Join(t.TempDir(), "ref")
	ref, err := Run(optsFor(root, refState, "ref"))
	if err != nil {
		t.Fatal(err)
	}

	// interrupted run: fail after the first recomputed asset
	interrupted := optsFor(root, stateDir, "run-resume")
	interrupted.FailAfter = 1
	if _, err := Run(interrupted); err == nil {
		t.Fatal("simulated interruption must surface an error")
	}

	// resume without the failure flag and finish the remaining assets
	resumed, err := Run(optsFor(root, stateDir, "run-resume"))
	if err != nil {
		t.Fatal(err)
	}
	if resumed.Reused < 1 {
		t.Fatalf("resume must reuse confirmed assets, reused=%d", resumed.Reused)
	}
	if resumed.SHA256 != ref.SHA256 {
		t.Fatalf("resumed hash %s != uninterrupted %s", resumed.SHA256, ref.SHA256)
	}
}

func TestVFRSegmentFlaggedAndTimedFromDeltas(t *testing.T) {
	root := t.TempDir()
	stateDir := filepath.Join(root, "state")
	vfr := fixture.Build(fixture.Spec{
		SequenceNumber:  0,
		BaseMediaTime:   0,
		Timescale:       90000,
		SampleDurations: []uint32{3000, 1500, 4500},
	})
	if err := os.WriteFile(filepath.Join(root, "vfr.m4s"), vfr, 0o644); err != nil {
		t.Fatal(err)
	}
	m3u8 := "#EXTM3U\n#EXTINF:0.1,\nvfr.m4s\n#EXT-X-ENDLIST\n"
	if err := os.WriteFile(filepath.Join(root, "index.m3u8"), []byte(m3u8), 0o644); err != nil {
		t.Fatal(err)
	}
	rep, err := Run(optsFor(root, stateDir, "vfr"))
	if err != nil {
		t.Fatal(err)
	}
	if !rep.Assets[0].VFR {
		t.Fatal("VFR segment must be flagged")
	}
	want := 9000.0 * 1000 / 90000 // summed deltas, not fixed frame interval
	if rep.Assets[0].DurationMs < want-0.01 || rep.Assets[0].DurationMs > want+0.01 {
		t.Fatalf("duration = %f, want %f", rep.Assets[0].DurationMs, want)
	}
	if rep.Validation == nil || len(rep.Validation.VFRAssets) != 1 {
		t.Fatalf("validation did not record VFR asset: %+v", rep.Validation)
	}
}
