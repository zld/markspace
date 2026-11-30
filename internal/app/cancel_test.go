package app

import (
	"context"
	"testing"

	"mediavault/internal/archive"
	"mediavault/internal/fixture"
)

// TestRunContextCancellationKeepsOnlyCommitted verifies the full
// read -> process -> merge -> write cancellation chain: when the
// context is already cancelled, only blocks that completed and were
// atomically committed survive, and a resumable checkpoint is written.
func TestRunContextCancellationKeepsOnlyCommitted(t *testing.T) {
	spec := fixture.DefaultSpec(7)
	dir := t.TempDir()
	ctx, cancel := context.WithCancel(context.Background())
	cancel() // cancel before any block is processed

	out := RunContext(ctx, testConfig(dir, 4), spec, "")
	if out.ExitCode != ExitInterrupted {
		t.Fatalf("cancelled run must exit %d, got %d", ExitInterrupted, out.ExitCode)
	}
	cp, ok, err := archive.ReadCheckpoint(dir)
	if err != nil || !ok {
		t.Fatalf("cancellation must persist a checkpoint: ok=%v err=%v", ok, err)
	}
	// Nothing beyond the checkpoint may be marked committed.
	if cp.NextBlockIndex < 0 || cp.NextBlockIndex > cp.TotalBlocks {
		t.Fatalf("checkpoint indices invalid: %+v", cp)
	}
	// The manifest must never reference a block that was not committed.
	for i, e := range out.Manifest.Blocks {
		if i >= cp.NextBlockIndex && e.Status == archive.StatusCommitted {
			t.Fatalf("block %d committed past the cancellation point", i)
		}
	}

	// Resuming the cancelled workdir completes it with the same digest
	// as an uninterrupted reference run and no duplicates.
	resumed := Resume(testConfig(dir, 4), spec.SampleID)
	if resumed.ExitCode != ExitOK {
		t.Fatalf("resume after cancel must complete, got %d", resumed.ExitCode)
	}
	refDir := t.TempDir()
	ref := Run(testConfig(refDir, 4), spec, "")
	if resumed.Manifest.ManifestSHA256 != ref.Manifest.ManifestSHA256 {
		t.Fatal("post-cancel resume must reproduce the full-run manifest digest")
	}
	healthy, failures, err := archive.Recover(dir, resumed.Manifest)
	if err != nil || len(failures) != 0 {
		t.Fatalf("post-cancel archive must be clean: failures=%d err=%v", len(failures), err)
	}
	if len(healthy) != len(ref.Manifest.Blocks) {
		t.Fatalf("recovered blocks %d != %d", len(healthy), len(ref.Manifest.Blocks))
	}
}
