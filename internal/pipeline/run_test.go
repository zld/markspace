package pipeline

import (
	"path/filepath"
	"testing"

	"rtpregress/internal/fixture"
)

func genFixtures(t *testing.T) string {
	t.Helper()
	root := filepath.Join(t.TempDir(), "fixtures")
	if err := fixture.Generate(root); err != nil {
		t.Fatal(err)
	}
	return root
}

func runOpts(input, base string) Options {
	return Options{
		InputDir:      input,
		CacheDir:      filepath.Join(base, "cache"),
		CheckpointDir: filepath.Join(base, "ckpt"),
	}
}

func TestGoodRunAndDeterminism(t *testing.T) {
	root := genFixtures(t)
	good := filepath.Join(root, "good")

	res1, code1 := Run(runOpts(good, filepath.Join(t.TempDir())))
	if code1 != 0 || !res1.OK || res1.Frames != 8 || res1.Lost != 0 {
		t.Fatalf("first run: code=%d %+v", code1, res1)
	}
	// Repeated run with a fresh checkpoint dir must produce identical output.
	res2, code2 := Run(runOpts(good, filepath.Join(t.TempDir())))
	if code2 != 0 || res2.OutputSHA256 != res1.OutputSHA256 {
		t.Fatalf("rerun diverged: %s vs %s", res2.OutputSHA256, res1.OutputSHA256)
	}
	if res1.Duplicates != 1 || res1.Reordered != 1 {
		t.Fatalf("expected 1 duplicate and 1 reorder, got %+v", res1)
	}
}

func TestCorruptLocatedExactly(t *testing.T) {
	root := genFixtures(t)
	res, code := Run(runOpts(filepath.Join(root, "corrupt"), filepath.Join(t.TempDir())))
	if code != 2 || res.OK {
		t.Fatalf("corrupt input must exit 2, got %d", code)
	}
	if res.ErrorCode == 0 || res.ErrorOffset <= 0 {
		t.Fatalf("expected located error, got %+v", res)
	}
}

func TestBoundaryTruncationAndWrap(t *testing.T) {
	root := genFixtures(t)
	res, code := Run(runOpts(filepath.Join(root, "boundary"), filepath.Join(t.TempDir())))
	if code != 2 {
		t.Fatalf("boundary input must exit 2, got %d", code)
	}
	if res.ErrorOffset <= 0 {
		t.Fatalf("truncation must be located, got %+v", res)
	}
	if res.Reordered != 0 {
		t.Fatalf("sequence wrap must not count as reorder: %+v", res)
	}
}

func TestStopAfterAndResume(t *testing.T) {
	root := genFixtures(t)
	good := filepath.Join(root, "good")
	base := t.TempDir()

	opts := runOpts(good, base)
	opts.StopAfter = "reassemble"
	res, code := Run(opts)
	if code != ExitStopAfter || res.StoppedAfter != "reassemble" {
		t.Fatalf("stop-after: code=%d %+v", code, res)
	}

	// Reference output from an uninterrupted run.
	ref, code := Run(runOpts(good, filepath.Join(t.TempDir())))
	if code != 0 {
		t.Fatalf("reference run failed: %d", code)
	}

	opts.StopAfter = ""
	opts.Resume = true
	res2, code := Run(opts)
	if code != 0 || !res2.Resumed {
		t.Fatalf("resume: code=%d %+v", code, res2)
	}
	if res2.OutputSHA256 != ref.OutputSHA256 {
		t.Fatalf("resumed output diverged: %s vs %s", res2.OutputSHA256, ref.OutputSHA256)
	}
	if res2.RecoveryMs >= 5000 {
		t.Fatalf("recovery too slow: %d ms", res2.RecoveryMs)
	}
}

func TestCheckpointInvalidatedByInputChange(t *testing.T) {
	root := genFixtures(t)
	good := filepath.Join(root, "good")
	base := t.TempDir()

	opts := runOpts(good, base)
	opts.StopAfter = "parse"
	if _, code := Run(opts); code != ExitStopAfter {
		t.Fatalf("stop-after parse failed: %d", code)
	}
	// Swap in the corrupt input under the same checkpoint dir: the parse
	// checkpoint's input digest no longer matches, so reuse is impossible
	// and the run must detect the corruption itself.
	opts.InputDir = filepath.Join(root, "corrupt")
	opts.StopAfter = ""
	opts.Resume = true
	res, code := Run(opts)
	if code != 2 || res.OK {
		t.Fatalf("changed input must be revalidated, got code=%d %+v", code, res)
	}
}
