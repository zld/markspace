package app

import (
	"context"
	"path/filepath"

	"mediavault/internal/archive"
	"mediavault/internal/fixture"
	"mediavault/internal/pipeline"
	"mediavault/internal/verify"
)

// RunOutcome summarizes one orchestration step.
type RunOutcome struct {
	ExitCode   int
	Report     *verify.Report
	FirstError *StableError
	Resumed    bool
	Manifest   *archive.Manifest
}

// Run performs a full demo pipeline. corruptKind is empty for a
// healthy run or one of the fixture.Corrupt* constants.
func Run(cfg Config, spec fixture.Spec, corruptKind string) RunOutcome {
	wavPath, rtpPath, err := fixture.Generate(cfg.WorkDir, spec)
	if err != nil {
		return fatal(err)
	}
	if corruptKind != "" {
		if _, err := fixture.Corrupt(wavPath, corruptKind); err != nil {
			return fatal(err)
		}
	}
	return runFromInputs(cfg, spec.SampleID, wavPath, rtpPath, false)
}

// Resume continues a previously interrupted working directory.
func Resume(cfg Config, sampleID string) RunOutcome {
	in := filepath.Join(cfg.WorkDir, fixture.InputSubdir)
	return runFromInputs(cfg, sampleID,
		filepath.Join(in, fixture.SourceWAV),
		filepath.Join(in, fixture.EventsRTP), true)
}

func runFromInputs(cfg Config, sampleID, wavPath, rtpPath string, isResume bool) RunOutcome {
	if err := ensureDir(cfg.WorkDir); err != nil {
		return fatal(err)
	}
	// Boundary: every read must stay inside the explicit input
	// directory and every write under the working directory.
	if !assertRoot(cfg.WorkDir, wavPath) || !assertRoot(cfg.WorkDir, rtpPath) {
		return RunOutcome{ExitCode: ExitFatal,
			FirstError: &StableError{Code: ErrPathOutsideRoot, Offset: 0}}
	}
	fr, ix, _, mappings, firstErr := prepare(wavPath, rtpPath, cfg.BlockFrames)
	if fr == nil {
		return RunOutcome{ExitCode: ExitCorruptInput, FirstError: firstErr}
	}
	defer fr.Close()

	// Resume: honor the checkpoint; a missing checkpoint means a
	// fresh start from block zero.
	cp, found, err := archive.ReadCheckpoint(cfg.WorkDir)
	if err != nil {
		return fatal(err)
	}
	startIndex := 0
	if found {
		startIndex = cp.NextBlockIndex
		isResume = true
	}

	// Budget is the number of blocks this invocation may commit.
	limit := len(ix.Blocks)
	if cfg.BudgetBlocks > 0 && startIndex+cfg.BudgetBlocks < limit {
		limit = startIndex + cfg.BudgetBlocks
	}
	if cfg.InterruptAfter > 0 && startIndex+cfg.InterruptAfter < limit {
		limit = startIndex + cfg.InterruptAfter
	}

	jobs := make([]pipeline.Job, 0, limit-startIndex)
	// Archive offsets are assigned deterministically up front from the
	// cumulative byte length, so resumes reproduce identical offsets
	// without reading or reprocessing any block.
	offsets := make([]int64, len(ix.Blocks))
	var running int64
	for i := range ix.Blocks {
		offsets[i] = running
		running += ix.Blocks[i].Length
	}
	for i := startIndex; i < limit; i++ {
		jobs = append(jobs, pipeline.Job{Index: i, Tag: ix.Blocks[i].StartSample})
	}

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	merged, err := pipeline.Run(ctx, cfg.Workers, cfg.QueueCap, jobs,
		func(ctx context.Context, job pipeline.Job) pipeline.Result {
			tt := processBlock(cfg.WorkDir, sampleID, ix, fr, ix.Blocks[job.Index], offsets[job.Index])
			return pipeline.Result{Job: job, Payload: tt}
		})
	if err != nil {
		return fatal(err)
	}

	tasks := make([]blockTask, 0, len(merged))
	for _, r := range merged {
		tasks = append(tasks, r.Payload.(blockTask))
	}
	return finalize(cfg, sampleID, ix, mappings, tasks, limit, firstErr, isResume)
}
