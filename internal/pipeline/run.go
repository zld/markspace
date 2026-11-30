package pipeline

import (
	"context"
	"os"
	"path/filepath"
	"sort"

	"continuity/internal/cache"
	"continuity/internal/clock"
	"continuity/internal/fault"
	"continuity/internal/index"
	"continuity/internal/merge"
	"continuity/internal/plan"
	"continuity/internal/probe"
	"continuity/internal/store"
	"continuity/internal/worker"
)

// Metrics is the terminal report emitted by a successful run.
type Metrics struct {
	TargetKbps       int     `json:"target_kbps"`
	ActualKbps       int     `json:"actual_kbps"`
	BitrateErrorPct  float64 `json:"bitrate_error_pct"`
	PSNRDB           float64 `json:"psnr_db"`
	ManifestErrorMs  float64 `json:"manifest_error_ms"`
	ManifestSHA256   string  `json:"manifest_sha256"`
	Segments         int     `json:"segments"`
	ReusedFromCache  int     `json:"reused_from_cache"`
	Recomputed       int     `json:"recomputed"`
	OutputHashes     map[string]string `json:"output_hashes"`
}

// Run executes one full, resumable correction run.
func Run(ctx context.Context, cfg Config, r Renderer) (*Metrics, error) {
	if err := validate(cfg); err != nil {
		return nil, err
	}
	if cfg.Codec == "" {
		cfg.Codec = "h264"
	}
	if cfg.Overlap == "" {
		cfg.Overlap = merge.OverlapCrop
	}

	// Persistent subsystems live under the output directory.
	stateDir := filepath.Join(cfg.OutDir, ".continuity")
	journal, err := index.Open(stateDir)
	if err != nil {
		return nil, err
	}
	cch, err := cache.Open(filepath.Join(stateDir, "cache"))
	if err != nil {
		return nil, err
	}
	st, err := store.New(filepath.Join(stateDir, "store"))
	if err != nil {
		return nil, err
	}
	// Any temp left by an interrupted run is discarded up front.
	if _, err := st.Resume(); err != nil {
		return nil, err
	}

	paths, err := discover(cfg.InputDir)
	if err != nil {
		return nil, err
	}
	if len(paths) == 0 {
		return nil, fault.New(fault.CodeArg, "no .mp4/.mov segments in %s", cfg.InputDir)
	}
	fresh, err := fingerprintAll(paths)
	if err != nil {
		return nil, err
	}

	// Reconcile against the journal; content changes invalidate cache.
	contentStale, structuralStale, err := reconcile(journal, fresh, nil)
	if err != nil {
		return nil, err
	}
	staleSet := map[string]bool{}
	for _, id := range append(append([]string{}, contentStale...), structuralStale...) {
		staleSet[id] = true
	}
	for _, id := range contentStale {
		// Find the current path for this id and drop cached renders.
		for p := range fresh {
			if segmentID(p) == id {
				cch.InvalidatePath(p)
			}
		}
	}

	// Optional RTP switch record: its first timestamp anchors the first
	// backup (non-primary) segment on the unified timeline.
	switchRecord, err := loadSwitchRecord(cfg.InputDir)
	if err != nil {
		return nil, err
	}
	var rtpAnchor *clock.Rat
	if switchRecord != nil {
		num, den := switchRecord.AnchorSeconds()
		rtpAnchor, err = clock.New(int64(num), int64(den))
		if err != nil {
			return nil, err
		}
	}

	// Probe every segment (structural changes force a fresh probe).
	segments := make([]*Segment, 0, len(paths))
	for i, p := range paths {
		pf, perr := probe.Open(p)
		if perr != nil {
			return nil, perr // located error; includes truncated inputs
		}
		seg := &Segment{
			ID: segmentID(p), SourcePath: p, RelName: filepath.Base(p),
			Probe: pf, FP: fresh[p],
		}
		// The first segment is the primary source at time zero; every
		// later segment is a switched source anchored by the RTP record.
		if i > 0 && rtpAnchor != nil {
			seg.SwitchAnchor = rtpAnchor
		}
		segments = append(segments, seg)
	}
	// Stable segment order for determinism.
	sort.Slice(segments, func(i, j int) bool { return segments[i].ID < segments[j].ID })

	pHash := paramsHash(cfg)
	for _, seg := range segments {
		if _, ok := journal.Get(seg.ID); !ok || staleSet[seg.ID] {
			if err := journal.Upsert(index.Entry{
				ID: seg.ID, SourcePath: seg.SourcePath,
				Fingerprint: seg.FP, ParamsHash: pHash,
			}); err != nil {
				return nil, err
			}
		}
	}

	// Render each segment through the bounded pool.
	reused, recomputed, outputs, err := renderSegments(ctx, cfg, r, journal, cch, st, segments, pHash)
	if err != nil {
		return nil, err
	}

	// Build the deterministic manifest and metrics.
	manifest, err := buildManifest(segments, cfg.Overlap)
	if err != nil {
		return nil, err
	}
	manifestHash, err := manifest.SHA256()
	if err != nil {
		return nil, err
	}
	metrics, err := finalizeMetrics(cfg, r, ctx, segments, outputs, manifest, manifestHash, reused, recomputed)
	if err != nil {
		return nil, err
	}

	// Finalize durable stage state. A fully rendered segment moves
	// Rendered -> Committed only after the manifest and metrics are done.
	// A segment still Pending at this point means it was never processed
	// and is a state error rather than a skipped publish.
	for _, seg := range segments {
		entry, ok := journal.Get(seg.ID)
		if !ok {
			return nil, fault.New(fault.CodeState, "stage %q missing from journal", seg.ID)
		}
		switch entry.State {
		case plan.StateCommitted:
			continue
		case plan.StateRendered:
			if err := journal.Transition(seg.ID, plan.StateCommitted); err != nil {
				return nil, err
			}
		default:
			return nil, fault.New(fault.CodeState,
				"stage %q not rendered before commit (state=%s)", seg.ID, entry.State)
		}
	}
	return metrics, nil
}

// renderOutput records the rendered file and its facts.
type renderOutput struct {
	path       string
	sha        string
	size       int64
	durationMs float64
	actualKbps int
	fromCache  bool
}

func renderSegments(
	ctx context.Context, cfg Config, r Renderer,
	journal *index.Journal, cch *cache.Cache, st *store.Store,
	segments []*Segment, pHash string,
) (reused, recomputed int, outputs map[string]*renderOutput, err error) {

	outputs = map[string]*renderOutput{}
	type jobIn struct{ seg *Segment }
	jobs := make(chan worker.Job[jobIn, *renderOutput])

	go func() {
		defer close(jobs)
		for _, seg := range segments {
			jobs <- worker.Job[jobIn, *renderOutput]{
				ID:    seg.ID,
				Input: jobIn{seg: seg},
				Process: func(c context.Context, in jobIn) (*renderOutput, error) {
					return renderOne(c, cfg, r, journal, cch, st, in.seg, pHash)
				},
			}
		}
	}()

	err = worker.Run(ctx, worker.Config{Workers: cfg.Workers}, jobs,
		func(res worker.Result[jobIn, *renderOutput]) error {
			outputs[res.ID] = res.Output
			if res.Output.fromCache {
				reused++
			} else {
				recomputed++
			}
			return nil
		})
	if err != nil {
		return 0, 0, nil, err
	}
	return reused, recomputed, outputs, nil
}

// renderOne handles one segment: cache lookup, recovery verification, or
// a fresh render, recording durable state at each step.
func renderOne(
	ctx context.Context, cfg Config, r Renderer,
	journal *index.Journal, cch *cache.Cache, st *store.Store,
	seg *Segment, pHash string,
) (*renderOutput, error) {

	key := cache.Key(seg.FP, pHash)
	outName := seg.ID + ".mp4"

	// Fast path: a verified cache entry can be linked into the store.
	if entry, ok := cch.Get(key); ok {
		pub, perr := publishFromCache(st, cch, *entry, outName)
		if perr == nil {
			sum, size, _ := store.Digest(pub)
			// Bring the journal in line with the reused output so the
			// final commit step sees a Rendered stage. An already
			// Committed stage is left untouched.
			if e, ok := journal.Get(seg.ID); ok && e.State == plan.StatePending {
				if err := journal.Transition(seg.ID, plan.StateRunning); err != nil {
					return nil, err
				}
				if err := journal.RecordOutput(seg.ID, outName, sum, size); err != nil {
					return nil, err
				}
			}
			return &renderOutput{path: pub, sha: sum, size: size,
				durationMs: 0, actualKbps: 0, fromCache: true}, nil
		}
		// Corrupt cache: fall through and recompute.
		cch.InvalidateKey(key)
	}

	// Recovery path: a previously rendered-but-uncommitted output.
	if e, ok := journal.Get(seg.ID); ok && e.State == plan.StateRendered && e.OutputSHA256 != "" {
		if done, ok := recoverRendered(st, outName, e.OutputSHA256); ok {
			return done, nil
		}
		// Output missing/mismatched: reset to pending and redo.
		_ = journal.Transition(seg.ID, plan.StateFailed)
		_ = journal.Transition(seg.ID, plan.StatePending)
	}

	if err := journal.Transition(seg.ID, plan.StateRunning); err != nil {
		return nil, err
	}

	// Stage into a temp, then atomically commit.
	tmp, err := st.StagingPath(outName)
	if err != nil {
		return nil, err
	}
	outcome, err := r.Adjust(ctx, seg.SourcePath, tmp, cfg.TargetKbps, cfg.Codec)
	if err != nil {
		_ = os.Remove(tmp)
		_ = journal.Transition(seg.ID, plan.StateFailed)
		return nil, err
	}
	pub, err := st.Commit(tmp, outName)
	if err != nil {
		_ = journal.Transition(seg.ID, plan.StateFailed)
		return nil, err
	}
	sum, size, err := store.Digest(pub)
	if err != nil {
		return nil, err
	}
	if err := journal.RecordOutput(seg.ID, outName, sum, size); err != nil {
		return nil, err
	}
	// Populate the content cache for future same-input runs.
	if _, err := cch.Put(cache.Entry{
		Key: key, SourcePath: seg.SourcePath,
		Fingerprint: seg.FP, ParamsHash: pHash,
	}, pub); err != nil {
		return nil, err
	}
	return &renderOutput{
		path: pub, sha: sum, size: size,
		durationMs: outcome.DurationMs, actualKbps: outcome.ActualKbps,
		fromCache: false,
	}, nil
}

func publishFromCache(st *store.Store, cch *cache.Cache, e cache.Entry, name string) (string, error) {
	src := cch.BlobPath(e)
	dst, err := st.PublicPath(name)
	if err != nil {
		return "", err
	}
	data, err := os.ReadFile(src)
	if err != nil {
		return "", err
	}
	if err := os.WriteFile(dst, data, 0o644); err != nil {
		return "", fault.WithPath(err, dst)
	}
	return dst, nil
}

func recoverRendered(st *store.Store, name, wantSHA string) (*renderOutput, bool) {
	ok, err := st.Published(name, wantSHA)
	if err != nil || !ok {
		return nil, false
	}
	pub, _ := st.PublicPath(name)
	sum, size, err := store.Digest(pub)
	if err != nil || sum != wantSHA {
		return nil, false
	}
	return &renderOutput{path: pub, sha: sum, size: size, fromCache: true}, true
}

// buildManifest converts rendered segments into merge.Segment values.
func buildManifest(segments []*Segment, policy merge.OverlapPolicy) (*merge.Manifest, error) {
	msegs := make([]merge.Segment, 0, len(segments))
	for i, seg := range segments {
		// Anchor each segment after the previous one's duration (or at
		// its explicit RTP switch anchor) so ordering is deterministic.
		anchor, err := anchorFor(segments, i)
		if err != nil {
			return nil, err
		}
		durs, err := sampleDurations(seg)
		if err != nil {
			return nil, err
		}
		msegs = append(msegs, merge.Segment{
			ID: seg.ID, Anchor: anchor, Track: seg.Probe.Tracks[0].Index,
			SampleDurations: durs,
		})
	}
	return merge.Build(policy, msegs)
}

// anchorFor resolves the unified-timeline anchor of segment i. An
// explicit RTP-derived switch anchor wins when present; otherwise the
// segment is placed contiguously after the preceding duration so the
// default timeline stays gap-free.
func anchorFor(segments []*Segment, i int) (*clock.Rat, error) {
	if i == 0 {
		return clock.New(0, 1)
	}
	if segments[i].SwitchAnchor != nil {
		return segments[i].SwitchAnchor, nil
	}
	var ticks uint64
	for j := 0; j < i; j++ {
		d, err := segmentDurationTicks(segments[j])
		if err != nil {
			return nil, err
		}
		ticks += d
	}
	return clock.New(int64(ticks), int64(clock.MasterTimescale))
}

func segmentDurationTicks(seg *Segment) (uint64, error) {
	tr := seg.Probe.Tracks[0]
	r, err := clock.New(int64(tr.Duration), int64(tr.Timescale))
	if err != nil {
		return 0, err
	}
	return r.ToMaster()
}

func sampleDurations(seg *Segment) ([]*clock.Rat, error) {
	tr := seg.Probe.Tracks[0]
	out := make([]*clock.Rat, 0, len(tr.Samples))
	for _, s := range tr.Samples {
		r, err := clock.New(s.Delta, int64(tr.Timescale))
		if err != nil {
			return nil, fault.At(err, seg.SourcePath, tr.Index, s.DataOffset)
		}
		out = append(out, r)
	}
	return out, nil
}

func validate(cfg Config) error {
	if cfg.InputDir == "" || cfg.OutDir == "" {
		return fault.New(fault.CodeArg, "input and output directories are required")
	}
	if cfg.TargetKbps <= 0 || cfg.TargetKbps > 100000 {
		return fault.New(fault.CodeArg, "target_kbps out of range: %d", cfg.TargetKbps)
	}
	if cfg.Workers <= 0 {
		return fault.New(fault.CodeArg, "workers must be positive: %d", cfg.Workers)
	}
	if cfg.Workers > worker.MaxWorkers {
		return fault.New(fault.CodeLimit, "workers %d exceed max %d", cfg.Workers, worker.MaxWorkers)
	}
	return nil
}
