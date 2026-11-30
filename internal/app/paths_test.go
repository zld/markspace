package app

import (
	"path/filepath"
	"testing"

	"mediavault/internal/fixture"
)

func TestPathContainment(t *testing.T) {
	root := t.TempDir()
	inside := filepath.Join(root, "input", "source.wav")
	if !WithinRoot(root, inside) {
		t.Fatal("nested input path must be inside root")
	}
	// Sibling directory must not match despite a shared prefix.
	sibling := filepath.Join(filepath.Dir(root), "other", "x.wav")
	if WithinRoot(root, sibling) {
		t.Fatal("sibling path must be treated as outside root")
	}
	// A traversal attempt is rejected after cleaning.
	if WithinRoot(root, filepath.Join(root, "..", "escape.wav")) {
		t.Fatal("parent traversal must escape the root and be rejected")
	}
}

func TestVolumeOvershootReportedTruthfully(t *testing.T) {
	spec := fixture.DefaultSpec(7)
	dir := t.TempDir()
	cfg := testConfig(dir, 2)
	// An impossibly small target: quality gates still commit every
	// block, and the overshoot is reported rather than hidden.
	cfg.VolumeTargetBytes = 1
	out := Run(cfg, spec, "")
	if out.ExitCode != ExitOK {
		t.Fatalf("overshoot must not fail the run, got %d", out.ExitCode)
	}
	if !out.Report.VolumeOver || out.Report.VolumeBytes <= 1 {
		t.Fatalf("overshoot must be reported: bytes=%d over=%t",
			out.Report.VolumeBytes, out.Report.VolumeOver)
	}
	if out.Report.Checked != len(out.Manifest.Blocks) {
		t.Fatal("no block may be dropped to satisfy a volume target")
	}
}
