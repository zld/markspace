// Package scenario assembles the mediasync pipeline for the demo command and
// the end-to-end tests.
//
// Every scenario generates its own inputs under the output directory, runs the
// relevant stages and returns a JSON-friendly result. All inputs are produced
// locally from a seed, so a seed fully determines the bytes, the digests and
// the reported timings on any machine.
package scenario

import (
	"os"
	"sort"
	"time"

	"mediasync/internal/mserr"
)

// Kind selects a demo sample.
type Kind string

const (
	// KindNormal is a clean multi-rendition sample with subtitles and RTP.
	KindNormal Kind = "normal"
	// KindLoss is a packet-loss sample containing recoverable packets.
	KindLoss Kind = "loss"
	// KindCorrupt is a truncated MP4 sample that must not yield segments.
	KindCorrupt Kind = "corrupt"
	// KindOverlap is a subtitle sample with overlapping cues.
	KindOverlap Kind = "overlap"
	// KindDrift is a sample whose renditions drift apart unless corrected.
	KindDrift Kind = "drift"
	// KindNoKeyframe is a sample whose renditions share no keyframe.
	KindNoKeyframe Kind = "no-keyframe"
	// KindVFR is a sample with a variable frame cadence.
	KindVFR Kind = "vfr"
)

// AllKinds lists every individually selectable sample, in reporting order.
func AllKinds() []Kind {
	return []Kind{KindNormal, KindLoss, KindCorrupt, KindOverlap, KindDrift, KindNoKeyframe, KindVFR}
}

// Options configures a demo run.
type Options struct {
	Seed   int64
	OutDir string
	// Resume replays the run from its checkpoint.
	Resume bool
	// Iterations, when positive, repeats the run for the p95 measurement.
	Iterations int
	// CrashAfterSegments, when positive, simulates an interruption by
	// failing the run after committing that many segments. The checkpoint
	// stays on disk so a resumed run continues from there.
	CrashAfterSegments int
}

// Result is the JSON record printed by the demo command. The fields named in
// the acceptance record (sync_error_tic, loss_recovery_rate, p95_ms,
// manifest_sha256, recovered_packets, errors) are always present.
type Result struct {
	// Scenario names the sample, or "demo" for the combined acceptance run.
	Scenario string `json:"scenario"`
	// SyncErrorTic is the largest start/end disagreement between renditions
	// for any planned segment, in ticks.
	SyncErrorTic int64 `json:"sync_error_tic"`
	// LossRecoveryRate is recovered/missing for the RTP sample; 1.0 when no
	// packet was removed.
	LossRecoveryRate float64 `json:"loss_recovery_rate"`
	// P95Ms is the 95th percentile wall time of one full run, in ms.
	P95Ms float64 `json:"p95_ms"`
	// ManifestSHA256 is the digest of the manifest bytes.
	ManifestSHA256 string `json:"manifest_sha256"`
	// RecoveredPackets counts packets the window placed back in sequence.
	RecoveredPackets int `json:"recovered_packets"`
	// DuplicateSegments counts segments re-committed on a resume; a correct
	// resume reports zero.
	DuplicateSegments int `json:"duplicate_segments"`
	// Errors lists structured error strings, sorted. Empty means the run
	// was clean and segments were produced.
	Errors []string `json:"errors"`
	// Segments is the number of planned segments.
	Segments int `json:"segments"`
	// DriftTicks is the summed absolute clock correction over all tracks.
	DriftTicks int64 `json:"drift_tic"`
	// Cues counts parsed subtitle cues.
	Cues int `json:"cues"`
	// Packets counts RTP packets delivered to the window.
	Packets int `json:"packets"`
	// MissingPackets counts RTP packets the fixture removed.
	MissingPackets int `json:"missing_packets"`
	// OutDir is where artifacts were written.
	OutDir string `json:"out_dir"`
	// ResumedSegments is how many segments a resumed run reused from the
	// checkpoint without rebuilding.
	ResumedSegments int `json:"resumed_segments"`
	// CacheRepairs is how many committed segments a resumed run found
	// polluted and recomputed.
	CacheRepairs int `json:"cache_repairs"`
}

// Demo runs the combined acceptance sample: a clean multi-rendition alignment
// with subtitles, a packet-loss recovery pass and a drift-corrected alignment,
// all committed through the resumable pipeline. It returns one Result carrying
// the acceptance fields and an error when any part of the sample fails.
func Demo(opts Options) (*Result, error) {
	if opts.OutDir == "" {
		return nil, mserr.New(mserr.OutOfBounds, "scenario.demo", "empty output directory")
	}
	if err := os.MkdirAll(opts.OutDir, 0o755); err != nil {
		return nil, mserr.New(mserr.CacheCorrupt, "scenario.demo", "create out dir: %v", err)
	}
	iters := opts.Iterations
	if iters <= 0 {
		iters = 1
	}
	times := make([]time.Duration, 0, iters)
	var last *Result
	var lastErr error
	for i := 0; i < iters; i++ {
		t0 := time.Now()
		last, lastErr = runDemo(opts)
		times = append(times, time.Since(t0))
	}
	if last != nil {
		last.P95Ms = roundMS(percentile(times, 0.95))
	}
	return last, lastErr
}

// AlignDir returns the subdirectory the demo uses for the clean alignment.
func AlignDir(out string) string { return subdir(out, "align") }

// ParseKind maps a scenario name to its Kind.
func ParseKind(name string) (Kind, error) {
	for _, k := range AllKinds() {
		if string(k) == name {
			return k, nil
		}
	}
	return "", mserr.New(mserr.Unsupported, "scenario.kind", "unknown scenario %q", name)
}

// ResumeAlign re-runs only the clean alignment from the checkpoint in
// opts.OutDir (which must be the alignment subdirectory) and returns a result
// carrying the manifest digest and duplicate count.
func ResumeAlign(opts Options) (*Result, error) {
	if opts.OutDir == "" {
		return nil, mserr.New(mserr.OutOfBounds, "scenario.resume", "empty output directory")
	}
	r := &run{opts: opts, res: &Result{Scenario: "demo", OutDir: opts.OutDir}}
	r.opts.Resume = true
	if err := r.normal(0, 0); err != nil {
		r.finish()
		return r.res, err
	}
	r.finish()
	return r.res, nil
}

// ResumeDemo resumes the full combined acceptance sample: it resumes the
// alignment from its checkpoint and re-runs the (stateless) loss recovery, so
// the returned record carries every acceptance field. The manifest digest must
// equal the first run's, and duplicate_segments must be zero.
func ResumeDemo(opts Options) (*Result, error) {
	if opts.OutDir == "" {
		return nil, mserr.New(mserr.OutOfBounds, "scenario.resume", "empty output directory")
	}
	r := &run{opts: opts, res: &Result{Scenario: "demo", OutDir: opts.OutDir}}
	alignOpts := opts
	alignOpts.OutDir = subdir(opts.OutDir, "align")
	alignOpts.Resume = true
	ar := &run{opts: alignOpts, res: r.res}
	if err := ar.normal(0, 0); err != nil {
		ar.finish()
		return r.res, err
	}
	ar.finish()
	lossOpts := opts
	lossOpts.OutDir = subdir(opts.OutDir, "loss")
	if err := os.MkdirAll(lossOpts.OutDir, 0o755); err != nil {
		return nil, mserr.New(mserr.CacheCorrupt, "scenario.resume", "create dir: %v", err)
	}
	lr := &run{opts: lossOpts, res: r.res}
	if err := lr.loss(); err != nil {
		lr.finish()
		return r.res, err
	}
	lr.finish()
	r.errs.Add(ar.errs.Err())
	r.errs.Add(lr.errs.Err())
	r.finish()
	return r.res, nil
}

// runDemo performs one combined pass.
func runDemo(opts Options) (*Result, error) {
	r := &run{opts: opts, res: &Result{Scenario: "demo", OutDir: opts.OutDir}}
	// The clean alignment uses its own subdirectory so its checkpoint does
	// not collide with the loss sample's artifacts.
	alignOpts := opts
	alignOpts.OutDir = subdir(opts.OutDir, "align")
	if err := os.MkdirAll(alignOpts.OutDir, 0o755); err != nil {
		return nil, mserr.New(mserr.CacheCorrupt, "scenario.demo", "create dir: %v", err)
	}
	ar := &run{opts: alignOpts, res: r.res}
	if err := ar.normal(0, 0); err != nil {
		r.errs.Add(err)
	}
	lossOpts := opts
	lossOpts.OutDir = subdir(opts.OutDir, "loss")
	if err := os.MkdirAll(lossOpts.OutDir, 0o755); err != nil {
		return nil, mserr.New(mserr.CacheCorrupt, "scenario.demo", "create dir: %v", err)
	}
	lr := &run{opts: lossOpts, res: r.res}
	if err := lr.loss(); err != nil {
		r.errs.Add(err)
	}
	// Recover the manifest digest and duplicate count from the alignment
	// sub-run, which owns the committed manifest.
	ar.finish()
	lr.finish()
	r.errs.Add(ar.errs.Err())
	r.errs.Add(lr.errs.Err())
	r.finish()
	switch {
	case ar.fatal != nil:
		return r.res, ar.fatal
	case lr.fatal != nil:
		return r.res, lr.fatal
	}
	return r.res, nil
}

// Run executes one individually selected scenario opts.Iterations times
// (default 1) and fills P95Ms from the timings. A non-nil error means the run
// failed; Result.Errors carries the structured diagnostics either way.
func Run(kind Kind, opts Options) (*Result, error) {
	if opts.OutDir == "" {
		return nil, mserr.New(mserr.OutOfBounds, "scenario.run", "empty output directory")
	}
	if err := os.MkdirAll(opts.OutDir, 0o755); err != nil {
		return nil, mserr.New(mserr.CacheCorrupt, "scenario.run", "create out dir: %v", err)
	}
	iters := opts.Iterations
	if iters <= 0 {
		iters = 1
	}
	times := make([]time.Duration, 0, iters)
	var last *Result
	var lastErr error
	for i := 0; i < iters; i++ {
		t0 := time.Now()
		last, lastErr = runOnce(kind, opts)
		times = append(times, time.Since(t0))
	}
	if last != nil {
		last.P95Ms = roundMS(percentile(times, 0.95))
	}
	return last, lastErr
}

func runOnce(kind Kind, opts Options) (*Result, error) {
	r := &run{opts: opts, res: &Result{Scenario: string(kind), OutDir: opts.OutDir}}
	var err error
	switch kind {
	case KindNormal:
		err = r.normal(0, 0)
	case KindDrift:
		err = r.normal(driftShift, driftScale)
	case KindVFR:
		err = r.normalMedia(0, 0, true)
	case KindNoKeyframe:
		err = r.noKeyframe()
	case KindLoss:
		err = r.loss()
	case KindCorrupt:
		err = r.corrupt()
	case KindOverlap:
		err = r.overlap()
	default:
		return r.res, mserr.New(mserr.Unsupported, "scenario.run", "unknown scenario %q", kind)
	}
	r.finish()
	if err != nil {
		return r.res, err
	}
	if len(r.res.Errors) > 0 {
		return r.res, mserr.New(mserr.Internal, "scenario.run", "run recorded %d errors", len(r.res.Errors))
	}
	return r.res, nil
}

// JoinErrors flattens errors into sorted strings, exported for the CLI.
func JoinErrors(errs ...error) []string {
	var list mserr.List
	for _, e := range errs {
		list.Add(e)
	}
	out := make([]string, 0, list.Len())
	for _, e := range list.Sorted() {
		out = append(out, e.Error())
	}
	return out
}

// joinErrors is the internal form of JoinErrors.
func joinErrors(errs ...error) []string { return JoinErrors(errs...) }

func roundMS(d time.Duration) float64 {
	ms := float64(d) / float64(time.Millisecond)
	return float64(int64(ms*1000+0.5)) / 1000
}

// percentile returns the q-quantile (0..1) of durations using nearest-rank.
func percentile(d []time.Duration, q float64) time.Duration {
	if len(d) == 0 {
		return 0
	}
	sorted := append([]time.Duration(nil), d...)
	sort.Slice(sorted, func(i, j int) bool { return sorted[i] < sorted[j] })
	idx := int(q*float64(len(sorted))+0.999999) - 1
	if idx < 0 {
		idx = 0
	}
	if idx >= len(sorted) {
		idx = len(sorted) - 1
	}
	return sorted[idx]
}
