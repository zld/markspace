package app

import (
	"os"
	"path/filepath"
	"testing"

	"mediavault/internal/archive"
	"mediavault/internal/fixture"
)

func testConfig(work string, workers int) Config {
	return Config{
		WorkDir: work, Workers: workers, QueueCap: 4,
		BudgetBlocks: 0, InterruptAfter: 0, BlockFrames: 1024,
	}
}

func TestRunCompleteAndSummaryStable(t *testing.T) {
	spec := fixture.DefaultSpec(7)
	dir := t.TempDir()
	out := Run(testConfig(dir, 3), spec, "")
	if out.ExitCode != ExitOK {
		t.Fatalf("want exit 0, got %d (%+v)", out.ExitCode, out.FirstError)
	}
	if out.Report.EventMappings != spec.EventCount {
		t.Fatalf("mappings %d != events %d", out.Report.EventMappings, spec.EventCount)
	}
	if out.Report.ZeroErrorMaps != spec.EventCount {
		t.Fatal("every aligned event must have zero time error")
	}
	if out.Report.Failures != 0 {
		t.Fatalf("healthy run must have no failures, got %d", out.Report.Failures)
	}
	// A rerun in a fresh directory yields the same summary digest.
	dir2 := t.TempDir()
	out2 := Run(testConfig(dir2, 1), spec, "")
	if out2.Report.Summary != out.Report.Summary {
		t.Fatal("rerun summary digest must be identical regardless of workers")
	}
	// The receipt must exist and verify against the manifest.
	if _, err := os.Stat(filepath.Join(dir, archive.ReceiptName)); err != nil {
		t.Fatalf("receipt missing: %v", err)
	}
	if err := archive.VerifyReceipt(dir, out.Manifest); err != nil {
		t.Fatalf("receipt verification: %v", err)
	}
}

func TestResumeMatchesFullRunWithNoDuplicates(t *testing.T) {
	spec := fixture.DefaultSpec(7)

	// Interrupted first run.
	interruptDir := t.TempDir()
	cfg := testConfig(interruptDir, 2)
	cfg.BudgetBlocks = 2
	cfg.InterruptAfter = 2
	first := Run(cfg, spec, "")
	if first.ExitCode != ExitInterrupted {
		t.Fatalf("want exit 3, got %d", first.ExitCode)
	}
	if _, ok, err := archive.ReadCheckpoint(interruptDir); err != nil || !ok {
		t.Fatalf("checkpoint must be saved: ok=%v err=%v", ok, err)
	}
	committedFirst := countFiles(t, filepath.Join(interruptDir, archive.BlocksDir))
	if committedFirst != 2 {
		t.Fatalf("want 2 committed block files, got %d", committedFirst)
	}

	// Resume to completion.
	resCfg := testConfig(interruptDir, 3)
	resumed := Resume(resCfg, spec.SampleID)
	if resumed.ExitCode != ExitOK {
		t.Fatalf("resume want exit 0, got %d", resumed.ExitCode)
	}
	committedAfter := countFiles(t, filepath.Join(interruptDir, archive.BlocksDir))

	// Reference full run.
	fullDir := t.TempDir()
	full := Run(testConfig(fullDir, 3), spec, "")
	fullBlocks := countFiles(t, filepath.Join(fullDir, archive.BlocksDir))

	if committedAfter != fullBlocks {
		t.Fatalf("resumed block count %d != full run %d", committedAfter, fullBlocks)
	}
	if resumed.Manifest.ManifestSHA256 != full.Manifest.ManifestSHA256 {
		t.Fatal("resumed manifest digest must equal full run digest")
	}
	// No checkpoint or duplicate may remain.
	if _, ok, _ := archive.ReadCheckpoint(interruptDir); ok {
		t.Fatal("checkpoint must be cleared on completion")
	}
	if len(resumed.Manifest.Blocks) != len(full.Manifest.Blocks) {
		t.Fatal("manifest block count mismatch")
	}
}

func TestCorruptInputExitsTwoButKeepsBlocks(t *testing.T) {
	spec := fixture.DefaultSpec(7)
	dir := t.TempDir()
	out := Run(testConfig(dir, 2), spec, fixture.CorruptPartialFrame)
	if out.ExitCode != ExitCorruptInput {
		t.Fatalf("want exit 2, got %d", out.ExitCode)
	}
	if out.FirstError == nil || out.FirstError.Offset <= 0 {
		t.Fatal("first corrupt offset must be reported")
	}
	// Healthy blocks are still readable despite the damaged tail.
	healthy, failures, err := archive.Recover(dir, out.Manifest)
	if err != nil {
		t.Fatal(err)
	}
	if len(healthy) == 0 {
		t.Fatal("salvageable blocks must remain recoverable")
	}
	if len(failures) != 0 {
		t.Fatalf("partial-frame tail must not corrupt whole blocks, got %d", len(failures))
	}

	// A structurally truncated header is unrecoverable input.
	dir2 := t.TempDir()
	bad := Run(testConfig(dir2, 2), spec, fixture.CorruptTruncHeader)
	if bad.ExitCode != ExitCorruptInput || bad.FirstError == nil {
		t.Fatalf("truncated header must be exit 2 with an error, got %+v", bad)
	}
}

func countFiles(t *testing.T, dir string) int {
	t.Helper()
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	n := 0
	for _, e := range entries {
		if filepath.Ext(e.Name()) == ".blk" {
			n++
		}
	}
	return n
}
