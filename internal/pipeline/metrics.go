package pipeline

import (
	"context"

	"continuity/internal/clock"
	"continuity/internal/merge"
)

// finalizeMetrics aggregates per-segment render facts into the terminal
// report. Achieved bitrate is a size/duration aggregate; PSNR is the mean
// over recomputed segments; manifest timing error is the largest gap
// between an entry's exact rational position and its integer master
// tick, which is bounded by one master tick (about 0.011 ms).
func finalizeMetrics(
	cfg Config, r Renderer, ctx context.Context,
	segments []*Segment, outputs map[string]*renderOutput,
	manifest *merge.Manifest, manifestHash string,
	reused, recomputed int,
) (*Metrics, error) {

	var (
		totalBits    float64
		totalSeconds float64
		psnrSum      float64
		psnrCount    int
		outputHashes = map[string]string{}
		maxErrTicks  uint64
	)
	for _, seg := range segments {
		out := outputs[seg.ID]
		outputHashes[seg.RelName] = out.sha
		durationSec := segmentDurationSeconds(seg)
		totalSeconds += durationSec
		totalBits += float64(out.size) * 8

		// PSNR is a property of the source/output pair, so it is computed
		// on every run even when the output was reused from cache, keeping
		// the report complete and comparable across runs.
		db, err := r.PSNR(ctx, seg.SourcePath, out.path)
		if err != nil {
			return nil, err
		}
		psnrSum += db
		psnrCount++
	}

	for _, e := range manifest.Entries {
		exact, err := exactEntryTicks(segments, e)
		if err != nil {
			return nil, err
		}
		var diff uint64
		if exact > e.StartTicks {
			diff = exact - e.StartTicks
		} else {
			diff = e.StartTicks - exact
		}
		if diff > maxErrTicks {
			maxErrTicks = diff
		}
	}

	actualKbps := 0
	if totalSeconds > 0 {
		actualKbps = int(totalBits / totalSeconds / 1000.0)
	}
	errPct := 0.0
	if cfg.TargetKbps > 0 {
		errPct = float64(abs(actualKbps-cfg.TargetKbps)) * 100 / float64(cfg.TargetKbps)
	}
	psnr := 0.0
	if psnrCount > 0 {
		psnr = psnrSum / float64(psnrCount)
	}
	manifestErrorMs := float64(maxErrTicks) * 1000 / float64(clock.MasterTimescale)

	return &Metrics{
		TargetKbps:      cfg.TargetKbps,
		ActualKbps:      actualKbps,
		BitrateErrorPct: errPct,
		PSNRDB:          psnr,
		ManifestErrorMs: manifestErrorMs,
		ManifestSHA256:  manifestHash,
		Segments:        len(segments),
		ReusedFromCache: reused,
		Recomputed:      recomputed,
		OutputHashes:    outputHashes,
	}, nil
}

// exactEntryTicks computes the exact (unrounded) master-clock position
// of an entry by summing the rational sample durations that precede it
// within its segment, plus the segment anchor.
func exactEntryTicks(segments []*Segment, e merge.Entry) (uint64, error) {
	// Anchors are themselves whole-second rationals in this pipeline, so
	// they convert exactly; only per-sample rounding can introduce error.
	var ticks float64
	for _, seg := range segments {
		if seg.ID != e.SegmentID {
			d, err := segmentDurationTicks(seg)
			if err != nil {
				return 0, err
			}
			ticks += float64(d)
			continue
		}
		tr := seg.Probe.Tracks[0]
		var acc uint64
		for i := 0; i < e.SampleIdx && i < len(tr.Samples); i++ {
			r, err := clock.New(tr.Samples[i].Delta, int64(tr.Timescale))
			if err != nil {
				return 0, err
			}
			t, err := r.ToMaster()
			if err != nil {
				return 0, err
			}
			acc += t
		}
		return uint64(ticks) + acc, nil
	}
	return uint64(ticks), nil
}

func segmentDurationSeconds(seg *Segment) float64 {
	tr := seg.Probe.Tracks[0]
	return float64(tr.Duration) / float64(tr.Timescale)
}

func abs(v int) int {
	if v < 0 {
		return -v
	}
	return v
}
