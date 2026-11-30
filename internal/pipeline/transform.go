// Package pipeline orchestrates the staged parse → transform → validate
// flow. Each asset is digested, either reused from the local index when
// unchanged or recomputed, with a checkpoint written before the transform
// and only marked done after the output commit. Repeated runs produce the
// same deterministic output summary and SHA-256.
package pipeline

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sort"

	"continuity/internal/checkpoint"
	"continuity/internal/clock"
	"continuity/internal/fault"
	"continuity/internal/index"
	"continuity/internal/manifest"
	"continuity/internal/probe"
)

// AssetOutcome is the per-asset line of the continuity output.
type AssetOutcome struct {
	Path         string  `json:"path"`
	Recomputed   bool    `json:"recomputed"`
	Reused       bool    `json:"reused"`
	Sequence     uint32  `json:"sequence"`
	BaseMediaTS  uint64  `json:"base_media_time"`
	Timescale    uint32  `json:"timescale"`
	SampleCount  int     `json:"sample_count"`
	VFR          bool    `json:"vfr"`
	PayloadHash  string  `json:"payload_hash"`
	StructHash   string  `json:"structure_hash"`
	StartMs      float64 `json:"start_ms"`
	DurationMs   float64 `json:"duration_ms"`
}

// Report is the deterministic run-level output.
type Report struct {
	RunID        string          `json:"run_id"`
	Manifest     string          `json:"manifest"`
	Assets       []AssetOutcome  `json:"assets"`
	Recomputed   int             `json:"recomputed"`
	Reused       int             `json:"reused"`
	ErrorOffset  int64           `json:"error_offset"`
	Errors       []string        `json:"errors"`
	Timeline     *clock.Timeline `json:"timeline"`
	Validation   *Validation     `json:"validation"`
	SHA256       string          `json:"sha256"`
}

// Options configures a pipeline run.
type Options struct {
	Root         string
	ManifestName string
	StateDir     string // local directory for index, checkpoint and output
	RunID        string
	// FailAfter, when >= 0, simulates an interruption after that many
	// recomputed assets (used by resume tests).
	FailAfter int
}

// Run executes the staged pipeline and returns the report. Asset failures
// are collected, not fatal: confirmed assets stay confirmed and the first
// original error offset is surfaced on the report.
func Run(opts Options) (*Report, error) {
	pl, err := manifest.Parse(opts.Root, opts.ManifestName)
	if err != nil {
		return nil, err
	}
	store, err := index.OpenStore(opts.StateDir)
	if err != nil {
		return nil, err
	}
	state, err := checkpoint.Open(opts.StateDir, opts.RunID)
	if err != nil {
		return nil, err
	}

	report := &Report{
		RunID:       opts.RunID,
		Manifest:    opts.ManifestName,
		ErrorOffset: -1,
	}
	var marks []clock.Mark
	var errs []error
	recomputedThisRun := 0

	// deterministic processing order = manifest order
	for i := range pl.Segments {
		ref := &pl.Segments[i]
		relPath, err := filepath.Rel(opts.Root, ref.AbsPath)
		if err != nil {
			relPath = ref.URI
		}
		outcome, mark, perr := processAsset(opts, store, state, relPath, ref,
			&recomputedThisRun)
		if perr != nil {
			// a simulated interruption aborts the run but keeps every
			// already-confirmed checkpoint and index entry on disk
			var fe *fault.Error
			if asFault(perr, &fe) && fe.Kind == fault.KindCheckpoint &&
				opts.FailAfter >= 0 {
				_ = store.Save()
				_ = state.Save()
				return nil, perr
			}
			errs = append(errs, perr)
			state.MarkFailed(relPath)
			if outcome != nil {
				report.Assets = append(report.Assets, *outcome)
			}
			continue
		}
		report.Assets = append(report.Assets, *outcome)
		marks = append(marks, *mark)
	}

	timeline, tlErrs := clock.Build(marks)
	errs = append(errs, tlErrs...)
	report.Timeline = timeline
	report.Validation = Validate(timeline, report.Assets)

	if err := store.Save(); err != nil {
		return nil, err
	}
	if err := state.Save(); err != nil {
		return nil, err
	}

	report.Recomputed, report.Reused = tally(report.Assets)
	report.ErrorOffset = fault.FirstOffset(errs)
	report.Errors = errorStrings(errs)
	report.SHA256 = hashReport(report)
	return report, nil
}

// processAsset handles one segment: probe, digest, reuse or recompute,
// checkpoint transition and output commit.
func processAsset(opts Options, store *index.Store, state *checkpoint.State,
	relPath string, ref *manifest.SegmentRef, recomputed *int) (
	*AssetOutcome, *clock.Mark, error) {
	info, err := os.Stat(ref.AbsPath)
	if err != nil {
		return nil, nil, fault.New(fault.KindMissing, ref.AbsPath, -1, "pipeline", err)
	}
	fp, err := probe.Probe(ref.AbsPath)
	if err != nil {
		return nil, nil, err
	}
	d := index.Compute(relPath, fp, info.Size(), info.ModTime().UnixNano())

	// resume / repeat-run path: a confirmed asset whose digest still
	// matches is reused and never recomputed
	if state.IsDone(relPath) {
		if cached, ok := store.Lookup(d); ok {
			outcome := decodeOutcome(cached.Output)
			outcome.Reused, outcome.Recomputed = true, false
			mark := markFromOutcome(relPath, fp, &outcome)
			return &outcome, &mark, nil
		}
	}

	// checkpoint BEFORE the transform
	outputPath := filepath.Join(opts.StateDir, "output", filepath.Base(relPath)+".out")
	state.MarkPending(relPath, d.Hash(), outputPath)
	if err := state.Save(); err != nil {
		return nil, nil, err
	}

	// simulated interruption for resume testing
	if opts.FailAfter >= 0 && *recomputed >= opts.FailAfter {
		return nil, nil, fault.New(fault.KindCheckpoint, relPath, -1, "pipeline",
			fmt.Errorf("simulated interruption after %d recompute(s)", *recomputed))
	}

	outcome := buildOutcome(relPath, fp)
	mark := markFromOutcome(relPath, fp, &outcome)
	encoded, err := json.Marshal(outcome)
	if err != nil {
		return nil, nil, fault.New(fault.KindDigest, relPath, -1, "pipeline", err)
	}

	// commit output, then mark done
	if err := commitOutput(outputPath, encoded); err != nil {
		return nil, nil, err
	}
	store.Put(index.Result{Digest: d, Output: encoded})
	if err := state.MarkDone(relPath); err != nil {
		return nil, nil, err
	}
	*recomputed++
	return &outcome, &mark, nil
}

func buildOutcome(relPath string, fp *probe.Fingerprint) AssetOutcome {
	distinct := map[uint32]struct{}{}
	var durSum uint64
	for _, d := range fp.Sample.Durations {
		distinct[d] = struct{}{}
		durSum += uint64(d)
	}
	scale := fp.Sample.Timescale
	return AssetOutcome{
		Path:        relPath,
		Recomputed:  true,
		Sequence:    fp.Sample.SequenceNumber,
		BaseMediaTS: fp.Sample.BaseMediaTime,
		Timescale:   scale,
		SampleCount: fp.Sample.Count,
		VFR:         len(distinct) > 1,
		PayloadHash: fp.Payload,
		StructHash:  fp.Structure,
		StartMs:     ticksMs(fp.Sample.BaseMediaTime, scale),
		DurationMs:  ticksMs(durSum, scale),
	}
}

func markFromOutcome(relPath string, fp *probe.Fingerprint, o *AssetOutcome) clock.Mark {
	return clock.Mark{
		Segment:         relPath,
		RawSeq:          uint16(o.Sequence),
		RawBaseTS:       uint32(o.BaseMediaTS),
		Timescale:       o.Timescale,
		SampleDurations: append([]uint32(nil), fp.Sample.Durations...),
	}
}

func ticksMs(ticks uint64, scale uint32) float64 {
	if scale == 0 {
		return 0
	}
	return float64(ticks) * 1000 / float64(scale)
}

func commitOutput(path string, data []byte) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return fault.New(fault.KindCheckpoint, path, -1, "pipeline", err)
	}
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, data, 0o644); err != nil {
		return fault.New(fault.KindCheckpoint, path, -1, "pipeline", err)
	}
	if err := os.Rename(tmp, path); err != nil {
		return fault.New(fault.KindCheckpoint, path, -1, "pipeline", err)
	}
	return nil
}

func decodeOutcome(b []byte) AssetOutcome {
	var o AssetOutcome
	if err := json.Unmarshal(b, &o); err != nil {
		return AssetOutcome{}
	}
	return o
}

func tally(assets []AssetOutcome) (recomputed, reused int) {
	for _, a := range assets {
		if a.Reused {
			reused++
		} else {
			recomputed++
		}
	}
	return
}

func errorStrings(errs []error) []string {
	out := make([]string, 0, len(errs))
	for _, e := range errs {
		out = append(out, e.Error())
	}
	sort.Strings(out)
	return out
}

// asFault unwraps to a *fault.Error, mirroring errors.As without the
// import cycle of a target interface declaration at each call site.
func asFault(err error, target **fault.Error) bool {
	for err != nil {
		if fe, ok := err.(*fault.Error); ok {
			*target = fe
			return true
		}
		u, ok := err.(interface{ Unwrap() error })
		if !ok {
			return false
		}
		err = u.Unwrap()
	}
	return false
}

// hashReport hashes the stable per-asset outcomes. Run-relative flags
// (recomputed/reused), run id, error strings and the timeline are excluded
// so identical asset processing always yields the same SHA-256, including
// across resumes and first-run versus repeat-run executions.
func hashReport(r *Report) string {
	type stableAsset struct {
		Path        string  `json:"path"`
		Sequence    uint32  `json:"sequence"`
		BaseMediaTS uint64  `json:"base_media_time"`
		Timescale   uint32  `json:"timescale"`
		SampleCount int     `json:"sample_count"`
		VFR         bool    `json:"vfr"`
		PayloadHash string  `json:"payload_hash"`
		StructHash  string  `json:"structure_hash"`
		StartMs     float64 `json:"start_ms"`
		DurationMs  float64 `json:"duration_ms"`
	}
	stable := struct {
		Assets []stableAsset `json:"assets"`
	}{Assets: make([]stableAsset, 0, len(r.Assets))}
	for _, a := range r.Assets {
		stable.Assets = append(stable.Assets, stableAsset{
			Path: a.Path, Sequence: a.Sequence, BaseMediaTS: a.BaseMediaTS,
			Timescale: a.Timescale, SampleCount: a.SampleCount, VFR: a.VFR,
			PayloadHash: a.PayloadHash, StructHash: a.StructHash,
			StartMs: a.StartMs, DurationMs: a.DurationMs,
		})
	}
	b, _ := json.Marshal(stable)
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:])
}
