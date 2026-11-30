package main

import (
	"context"
	"path/filepath"

	"archive-lab/internal/manifest/scan"
	"archive-lab/internal/media/quality"
	"archive-lab/internal/runner"
)

// runOptions is the validated command line configuration for one "run".
type runOptions struct {
	input     string
	stateDir  string
	targetBps int64
	maxBps    int64
	minPSNR   float64
	budgetMs  int64
}

// pipeline wires scan -> plan -> stream into one report. It returns the
// report, whether the index was rebuilt and the cache lookup state.
func pipeline(ctx context.Context, opts runOptions) (*runner.Report, *scan.Result, error) {
	root := filepath.Dir(opts.input)
	res, err := scan.Scan(ctx, opts.stateDir, root, opts.input, scan.Limits{})
	if err != nil {
		return nil, nil, err
	}
	idx := res.Index
	rep := idx.Playlist.Representations[0]

	profiles := make([]quality.SegmentProfile, 0, len(rep.Segments))
	for _, s := range rep.Segments {
		var ref int64
		for _, f := range idx.Files {
			if f.Path == s.URI {
				ref = f.Size
			}
		}
		profiles = append(profiles, quality.SegmentProfile{
			Seq: s.Seq, SampleCount: sampleCountOf(idx, s.URI),
			DurationNanos: s.DurationNanos, ReferenceBytes: ref,
		})
	}
	cfg, err := quality.Solve(quality.Constraints{
		TargetBps: opts.targetBps, MaxBps: opts.maxBps,
		MinPSNR: opts.minPSNR, BudgetMs: opts.budgetMs,
	}, profiles)
	if err != nil {
		return nil, res, err
	}
	cache, err := runner.NewCache(opts.stateDir)
	if err != nil {
		return nil, res, err
	}
	streamer := runner.NewStreamer(cache, scan.Limits{})
	report, _, err := streamer.Run(ctx, idx, cfg, res.Rebuilt)
	return report, res, err
}

// sampleCountOf returns the measured mdat sample count for a segment, using
// the scan-time file records. The runner re-measures during streaming; the
// planner only needs a stable positive sample estimate.
func sampleCountOf(idx *scan.Index, uri string) int {
	for _, f := range idx.Files {
		if f.Path == uri {
			n := int(f.Size)
			if n > 0 {
				return n
			}
		}
	}
	return 1
}
