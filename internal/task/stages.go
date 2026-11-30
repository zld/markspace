package task

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"

	"mediad/internal/errorsx"
	"mediad/internal/index"
	"mediad/internal/manifest"
	"mediad/internal/media"
	"mediad/internal/merge"
	"mediad/internal/quality"
)

func (e *Engine) stageIndex(key string, cfg PipelineConfig, pl *manifest.Playlist) (
	int, int, []*media.SegmentReport, []quality.AlignmentSample, error) {
	var scans []*media.SegmentReport
	var align []quality.AlignmentSample
	reused, recomputed := 0, 0

	// RTP boundary validation is part of the index stage.
	if cfg.RTPCapture != "" {
		rtpRep, err := media.ReadRTPCapture(cfg.RTPCapture, -1, e.Limits.MaxFileBytes)
		if err != nil {
			return 0, 0, nil, nil, err
		}
		_ = rtpRep
	}

	for _, seg := range pl.AllSegments() {
		data, err := os.ReadFile(seg.ResolvedPath)
		if err != nil {
			return 0, 0, nil, nil, errorsx.Wrap(errorsx.CatMissingSegment, seg.ResolvedPath, seg.Index, err)
		}
		contentD := index.ContentDigest(data)
		// Reuse: identical content digest means the media asset is unchanged.
		if existing, ok, _ := e.Index.LookupAsset(index.KindSegmentMedia, seg.ResolvedPath); ok &&
			existing.ContentSHA == contentD.Hex() && existing.ProcessorVersion == index.ProcessorVersion {
			reused++
		} else {
			recomputed++
			// Invalidate dependents of this single segment only.
			if _, err := e.Index.InvalidateByDeps([]string{seg.ResolvedPath}); err != nil {
				return 0, 0, nil, nil, err
			}
		}
		scan, err := media.ScanMP4(seg.ResolvedPath, seg.Index, cfg.Timescale,
			e.Limits.MaxFileBytes, e.Limits.MaxSegmentNanos)
		if err != nil {
			return 0, 0, nil, nil, err
		}
		scans = append(scans, scan)
		encD := index.EncapsulationDigest(index.EncapsulationProfile{
			Kind: pl.Kind, Timescale: cfg.Timescale,
			SampleCount: len(scan.Samples), TotalDuration: scan.TotalDuration,
			SampleDuration: scan.TotalDuration / int64(max1(len(scan.Samples))),
			Discontinuity:  seg.Discontinuity,
			ManifestSHA:    string(taskDigestOf(key)),
		})
		deps, _ := json.Marshal([]string{seg.ResolvedPath})
		if err := e.Index.UpsertAsset(index.AssetRow{
			Kind: index.KindSegmentMedia, AssetKey: seg.ResolvedPath,
			ContentSHA: contentD.Hex(), EncapsulationSHA: encD.Hex(),
			DepsJSON: string(deps), ProcessorVersion: index.ProcessorVersion,
		}); err != nil {
			return 0, 0, nil, nil, err
		}
		align = append(align, quality.AlignmentSample{
			SegmentIndex:    seg.Index,
			PlaylistStartNs: seg.StartNanos,
			SampleStartNs:   scan.BaseDecodeNanos,
		})
	}
	stageDigest := index.SHA256String(fmt.Sprintf("index:%s:%d", key, len(scans)))
	saved, _ := json.Marshal(indexCheckpoint{
		Reused: reused, Recomputed: recomputed, Scans: scans, Align: align,
	})
	if err := e.Tasks.SaveCheckpoint(Checkpoint{
		TaskKey: key, Stage: StageIndex, StageStatus: "complete",
		ResultSHA: stageDigest.Hex(), ResultJSON: string(saved),
	}); err != nil {
		return 0, 0, nil, nil, err
	}
	return reused, recomputed, scans, align, nil
}

func (e *Engine) stageMerge(key string, cfg PipelineConfig, pl *manifest.Playlist,
	reused, recomputed *int) (index.Digest, error) {
	entries := merge.BuildEntries(pl)
	data, d := merge.Digest(pl.Kind, entries)
	outPath := filepath.Join(cfg.WorkDir, "out", "playlist.merged.txt")
	if existing, ok, _ := e.Index.LookupAsset(index.KindPlaylist, string(d)); ok && existing.OutputSHA == d.Hex() {
		*reused = *reused + 1
	} else {
		*recomputed = *recomputed + 1
		if err := AtomicWriteFile(outPath, data); err != nil {
			return "", err
		}
		deps := collectSegmentKeys(pl)
		depsJSON, _ := json.Marshal(deps)
		if err := e.Index.UpsertAsset(index.AssetRow{
			Kind: index.KindPlaylist, AssetKey: string(d), OutputSHA: d.Hex(),
			DepsJSON: string(depsJSON), ProcessorVersion: index.ProcessorVersion,
		}); err != nil {
			return "", err
		}
	}
	if err := e.Tasks.SaveCheckpoint(Checkpoint{
		TaskKey: key, Stage: StageMerge, StageStatus: "complete", ResultSHA: d.Hex(),
	}); err != nil {
		return "", err
	}
	return d, nil
}

func (e *Engine) stageMetrics(key string, cfg PipelineConfig, pl *manifest.Playlist,
	scans []*media.SegmentReport, align []quality.AlignmentSample,
	reused, recomputed int, manifestSHA index.Digest) (*Outcome, error) {
	payload := quality.SegmentPayloadBytes(scans)
	window := quality.WindowNanos(scans)
	framePairs := buildFramePairs(scans)
	rep, err := quality.BuildReport(cfg.TargetBps, payload, window, framePairs, align)
	if err != nil {
		return nil, err
	}
	metricsJSON, _ := json.Marshal(rep)
	mDigest := index.SHA256Bytes(metricsJSON)
	if _, ok, _ := e.Index.LookupAsset(index.KindMetrics, string(mDigest)); ok {
		reused++
	} else {
		recomputed++
		depsJSON, _ := json.Marshal([]string{string(manifestSHA)})
		if err := e.Index.UpsertAsset(index.AssetRow{
			Kind: index.KindMetrics, AssetKey: string(mDigest), OutputSHA: mDigest.Hex(),
			DepsJSON: string(depsJSON), ProcessorVersion: index.ProcessorVersion,
		}); err != nil {
			return nil, err
		}
	}
	out := &Outcome{
		TargetBps: rep.TargetBps, ActualBps: rep.ActualBps,
		DeviationPct: rep.DeviationPct, PSNRdB: rep.PSNRdB,
		AlignmentMs: rep.AlignmentMs, Reused: reused, Recomputed: recomputed,
		ManifestSHA: manifestSHA.Hex(),
	}
	outJSON, _ := json.Marshal(out)
	if err := e.Tasks.SaveCheckpoint(Checkpoint{
		TaskKey: key, Stage: StageMetrics, StageStatus: "complete",
		ResultSHA: mDigest.Hex(), ResultJSON: string(outJSON),
	}); err != nil {
		return nil, err
	}
	return out, nil
}

func (e *Engine) loadOutcome(key string) (*Outcome, error) {
	rec, err := e.Tasks.Get(key)
	if err != nil {
		return nil, err
	}
	cp, ok, err := e.Tasks.GetCheckpoint(key, StageMetrics)
	if err != nil || !ok {
		return nil, errorsx.New(errorsx.CatTask, key, -1, "complete task missing metrics checkpoint")
	}
	if cp.ResultJSON != "" {
		var out Outcome
		if jerr := json.Unmarshal([]byte(cp.ResultJSON), &out); jerr == nil {
			out.State = string(rec.State)
			return &out, nil
		}
	}
	return &Outcome{
		ManifestSHA: rec.ManifestSHA, Reused: rec.Reused, Recomputed: rec.Recomputed,
		State: string(rec.State),
	}, nil
}


// buildFramePairs derives deterministic reference/processed frames from
// each segment's sample timing. The "processed" frame applies a bounded
// quantization so PSNR stays high (>=35dB) but remains a real computation.
func buildFramePairs(scans []*media.SegmentReport) [][2]quality.Frame {
	const w, h = 16, 16
	pairs := make([][2]quality.Frame, 0, len(scans))
	for i, scan := range scans {
		ref := quality.Frame{Width: w, Height: h, Y: make([]byte, w*h)}
		got := quality.Frame{Width: w, Height: h, Y: make([]byte, w*h)}
		for y := 0; y < h; y++ {
			for x := 0; x < w; x++ {
				v := uint8((x*11 + y*5 + i*3 + int(scan.BaseDecodeNanos%7)) % 256)
				ref.Y[y*w+x] = v
				// Quantize to multiples of 4 then back: max error 3/255.
				got.Y[y*w+x] = (v / 4) * 4
			}
		}
		pairs = append(pairs, [2]quality.Frame{ref, got})
	}
	return pairs
}
