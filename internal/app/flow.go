package app

import (
	"context"
	"path/filepath"
	"sort"

	"mediavault/internal/archive"
	"mediavault/internal/fixture"
	"mediavault/internal/index"
	"mediavault/internal/pipeline"
	"mediavault/internal/verify"
	"mediavault/internal/wav"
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
	return RunContext(context.Background(), cfg, spec, corruptKind)
}

// RunContext is Run with an explicit cancellation context. On
// cancellation only blocks already validated and atomically committed
// are retained, and a resumable checkpoint is written.
func RunContext(ctx context.Context, cfg Config, spec fixture.Spec, corruptKind string) RunOutcome {
	wavPath, rtpPath, err := fixture.Generate(cfg.WorkDir, spec)
	if err != nil {
		return fatal(err)
	}
	if corruptKind != "" {
		if _, err := fixture.Corrupt(wavPath, corruptKind); err != nil {
			return fatal(err)
		}
	}
	return runFromInputs(ctx, cfg, spec.SampleID, wavPath, rtpPath, false)
}

// Resume continues a previously interrupted working directory.
func Resume(cfg Config, sampleID string) RunOutcome {
	return ResumeContext(context.Background(), cfg, sampleID)
}

// ResumeContext is Resume with an explicit cancellation context.
func ResumeContext(ctx context.Context, cfg Config, sampleID string) RunOutcome {
	in := filepath.Join(cfg.WorkDir, fixture.InputSubdir)
	return runFromInputs(ctx, cfg, sampleID,
		filepath.Join(in, fixture.SourceWAV),
		filepath.Join(in, fixture.EventsRTP), true)
}

func runFromInputs(parent context.Context, cfg Config, sampleID, wavPath, rtpPath string, isResume bool) RunOutcome {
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

	// Budget and explicit interrupt limits bound how far this run goes.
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

	ctx, cancel := context.WithCancel(parent)
	defer cancel()
	tasks, cancelled, perr := drainPool(ctx, cfg, sampleID, ix, fr, jobs, offsets)
	if perr != nil && !cancelled {
		return fatal(perr)
	}
	// On cancellation keep only blocks that fully completed; the
	// effective limit is the smallest unprocessed index.
	effectiveLimit := limit
	if cancelled {
		if max := maxProcessedIndex(tasks) + 1; max < effectiveLimit {
			effectiveLimit = max
		}
		if effectiveLimit < startIndex {
			effectiveLimit = startIndex
		}
	}
	out := finalize(cfg, sampleID, ix, mappings, tasks, effectiveLimit, firstErr, isResume)
	if cancelled {
		// Cancellation always yields the resumable-interruption code,
		// even if every queued block happened to finish first.
		out.ExitCode = ExitInterrupted
	}
	return out
}

// drainPool runs the bounded pool and returns the tasks that finished.
// On cancellation it returns the partial set with cancelled=true.
func drainPool(ctx context.Context, cfg Config, sampleID string, ix *index.Index,
	fr *wav.Reader, jobs []pipeline.Job, offsets []int64) (tasks []blockTask, cancelled bool, err error) {

	pool, err := pipeline.NewPool(cfg.Workers, cfg.QueueCap,
		func(ctx context.Context, job pipeline.Job) pipeline.Result {
			tt := processBlock(cfg.WorkDir, sampleID, ix, fr, ix.Blocks[job.Index], offsets[job.Index])
			return pipeline.Result{Job: job, Payload: tt}
		})
	if err != nil {
		return nil, false, err
	}
	queue := make(chan pipeline.Job, cfg.QueueCap)
	results := pool.Run(ctx, queue)

	go func() {
		defer close(queue)
		for _, job := range jobs {
			select {
			case <-ctx.Done():
				return
			case queue <- job:
			}
		}
	}()

	merged, derr := pipeline.Drain(ctx, results)
	cancelled = derr != nil
	sort.SliceStable(merged, func(i, j int) bool {
		return merged[i].Job.Index < merged[j].Job.Index
	})
	tasks = make([]blockTask, 0, len(merged))
	for _, r := range merged {
		tasks = append(tasks, r.Payload.(blockTask))
	}
	return tasks, cancelled, nil
}

func maxProcessedIndex(tasks []blockTask) int {
	max := -1
	for _, t := range tasks {
		if t.block.Index > max {
			max = t.block.Index
		}
	}
	return max
}
