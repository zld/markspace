package task

import (
	"path/filepath"
	"testing"

	"mediad/internal/errorsx"
	"mediad/internal/fixture"
	"mediad/internal/index"
	"mediad/internal/manifest"
)

func runCfg(work string, lay *fixture.Layout, interrupt string) PipelineConfig {
	return PipelineConfig{
		WorkDir: work, ManifestPath: lay.ManifestHLS, Kind: "hls",
		RTPCapture: lay.RTPCapturePath, Timescale: lay.Timescale,
		TargetBps: lay.TargetBps,
		Params: index.ParamSignature{
			"target_bps": manifest.DefaultTargetBps, "format": "hls", "fixture_seed": int64(7),
		},
		ExpectedSegmentCount: lay.Segments,
		InterruptAfter:       interrupt,
	}
}

func TestPipelineHappyPathMetrics(t *testing.T) {
	work := filepath.Join(t.TempDir(), "w")
	lay, err := fixture.Generate(fixture.Spec{Root: work, Seed: 7})
	if err != nil {
		t.Fatal(err)
	}
	e, err := NewEngine(work)
	if err != nil {
		t.Fatal(err)
	}
	defer e.Close()

	out, err := e.Run(runCfg(work, lay, ""), lay)
	if err != nil {
		t.Fatalf("run: %v", err)
	}
	if out.TargetBps != 800000 {
		t.Fatalf("target bps = %d", out.TargetBps)
	}
	if pct := absF(out.DeviationPct); pct > 2.0 {
		t.Fatalf("deviation %f exceeds 2%%", out.DeviationPct)
	}
	if out.PSNRdB < 35 {
		t.Fatalf("psnr %f below 35dB", out.PSNRdB)
	}
	if out.AlignmentMs > 1 {
		t.Fatalf("alignment %f exceeds 1ms", out.AlignmentMs)
	}
	if len(out.ManifestSHA) != 64 || out.Recomputed == 0 {
		t.Fatalf("bad outcome: %+v", out)
	}

	// Second run: everything reused, nothing recomputed, same digest.
	out2, err := e.Run(runCfg(work, lay, ""), lay)
	if err != nil {
		t.Fatal(err)
	}
	if out2.Recomputed != 0 || out2.Reused == 0 {
		t.Fatalf("second run must reuse all: %+v", out2)
	}
	if out2.ManifestSHA != out.ManifestSHA {
		t.Fatal("manifest digest changed across identical runs")
	}
}

func TestPipelineCorruptionReachesTaskState(t *testing.T) {
	cases := []struct {
		name string
		want errorsx.Category
	}{
		{"truncated-box", errorsx.CatTruncatedBox},
		{"time-regress", errorsx.CatTimeRegress},
		{"partial-manifest", errorsx.CatMissingSegment},
		{"duplicate-rtp", errorsx.CatRTPSequence},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			work := filepath.Join(t.TempDir(), tc.name)
			lay, err := fixture.Generate(fixture.Spec{Root: work, Seed: 2, Case: tc.name})
			if err != nil {
				t.Fatal(err)
			}
			e, _ := NewEngine(work)
			defer e.Close()
			_, err = e.Run(runCfg(work, lay, ""), lay)
			if !errorsx.Is(err, tc.want) {
				t.Fatalf("want %s, got %v", tc.want, err)
			}
			se, _ := errorsx.AsError(err)
			if se.Path == "" {
				t.Fatal("structured error lost input path")
			}
			// The failure must be persisted in task state.
			keys, _ := e.Tasks.ListUnfinished()
			if len(keys) != 0 {
				t.Fatalf("failed task still listed as unfinished: %v", keys)
			}
			rec, gerr := e.Tasks.Get(keys0(e, t))
			_ = rec
			if gerr != nil {
				t.Fatalf("task row should persist: %v", gerr)
			}
		})
	}
}

func TestPipelineInterruptAndResumeDeterministic(t *testing.T) {
	work := filepath.Join(t.TempDir(), "w")
	lay, _ := fixture.Generate(fixture.Spec{Root: work, Seed: 5})
	e, _ := NewEngine(work)
	defer e.Close()

	_, err := e.Run(runCfg(work, lay, StageIndex), lay)
	if !errorsx.Is(err, errorsx.CatTask) {
		t.Fatalf("want simulated interruption, got %v", err)
	}
	rec, _ := e.Tasks.Get(anyKey(e, t))
	if rec.State != StateCheckpointed || rec.Stage != StageIndex {
		t.Fatalf("task not left checkpointed at index: %+v", rec)
	}

	// Resume with no interrupt: completes from the index checkpoint.
	out, err := e.Run(runCfg(work, lay, ""), lay)
	if err != nil {
		t.Fatalf("resume: %v", err)
	}
	if out.State != string(StateComplete) || len(out.ManifestSHA) != 64 {
		t.Fatalf("resume did not complete: %+v", out)
	}

	// Compare against an uninterrupted run over identical inputs.
	full := filepath.Join(t.TempDir(), "full")
	layFull, _ := fixture.Generate(fixture.Spec{Root: full, Seed: 5})
	eFull, _ := NewEngine(full)
	defer eFull.Close()
	outFull, err := eFull.Run(runCfg(full, layFull, ""), layFull)
	if err != nil {
		t.Fatal(err)
	}
	if out.ManifestSHA != outFull.ManifestSHA {
		t.Fatal("resumed manifest digest differs from uninterrupted run")
	}
	if out.PSNRdB != outFull.PSNRdB || out.ActualBps != outFull.ActualBps {
		t.Fatal("resumed metrics differ from uninterrupted run")
	}
}

func keys0(e *Engine, t *testing.T) string {
	t.Helper()
	// Failed tasks leave the row; fetch via the only task key by re-listing
	// all rows through a direct query helper exposed for tests.
	return e.mustOnlyTaskKey(t)
}

func anyKey(e *Engine, t *testing.T) string {
	t.Helper()
	return e.mustOnlyTaskKey(t)
}

func absF(v float64) float64 {
	if v < 0 {
		return -v
	}
	return v
}
