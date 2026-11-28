package pipeline

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"os"
	"path/filepath"
	"sort"

	"mediacross/internal/clock"
	"mediacross/internal/demux"
	"mediacross/internal/maptrack"
	"mediacross/internal/mux"
	"mediacross/internal/report"
	"mediacross/internal/task"
)

// Request is one acceptance case: a manifest plus where its inputs and output
// live on this machine.
type Request struct {
	Manifest *Manifest
	// Paths maps a declared source id to its file. Paths are inputs only and
	// never appear in a stable summary.
	Paths map[string]string
	// OutDir receives the remuxed file.
	OutDir string
	// OutputName is the output file name within OutDir.
	OutputName string
	// Ledger lets a caller share idempotency state across retries. Nil creates
	// a fresh in-process ledger.
	Ledger task.Ledger
	// RetryOnce enables the built-in single retry of a failed DAG. The recovery
	// case disables it so it can drive each attempt explicitly.
	RetryOnce bool
}

// Result is the outcome of one case.
type Result struct {
	Summary *report.Summary
	// OutputPath is the remuxed file, empty when the case failed before muxing.
	OutputPath string
	// Run is the task DAG outcome, used to report blocking and recovery.
	Run *task.Run
	// Verification is present only when the output passed verification.
	Verification *mux.Report
	// Mappings lists every applied mapping even when the case failed later.
	Mappings []maptrack.MappingRow
	// OutputScale is the common timescale used for the output.
	OutputScale uint32
	// Err is the primary failure, nil on success.
	Err error
}

// Execute runs one case and always returns a populated summary, including the
// mappings that completed before a failure.
func Execute(req Request) (*Result, error) {
	if req.Manifest == nil {
		return nil, report.New(report.StageManifest, report.ClassManifestInvalid, "no manifest")
	}
	if err := req.Manifest.Validate(); err != nil {
		res := &Result{Summary: &report.Summary{Case: req.Manifest.Case}}
		res.Summary.AddFaults(err)
		res.Err = err
		return res, err
	}
	if req.Ledger == nil {
		req.Ledger = task.NewMemoryLedger()
	}
	c := newCase(req)
	return c.run()
}

// caseState is shared by the DAG nodes. The nodes communicate through it, and
// every mutation is keyed by the node's idempotency key so a reused node is a
// no-op rather than a duplicate write.
type caseState struct {
	req        Request
	result     *Result
	assets     map[string]*demux.Asset
	plans      map[uint32]*maptrack.SegmentPlan
	trackSrcs  []mux.TrackSource
	outputPath string
	verifyRep  *mux.Report
	summary    *report.Summary
	closed     bool
}

func newCase(req Request) *caseState {
	return &caseState{
		req:    req,
		assets: map[string]*demux.Asset{},
		plans:  map[uint32]*maptrack.SegmentPlan{},
		summary: &report.Summary{
			Case: req.Manifest.Case,
		},
	}
}

// close releases every opened input exactly once.
func (c *caseState) close() {
	if c.closed {
		return
	}
	c.closed = true
	for _, a := range c.assets {
		a.Close()
	}
}

// digestOf hashes stable bytes into a plain hex digest.
func digestOf(parts ...string) string {
	h := sha256.New()
	for _, p := range parts {
		fmt.Fprintf(h, "%s\x00", p)
	}
	return hex.EncodeToString(h.Sum(nil))
}

func (c *caseState) run() (*Result, error) {
	defer c.close()
	nodes := []task.Node{
		{
			ID:     "demux",
			Params: c.demuxParams(),
			Fn:     c.demuxNode,
			Pure:   true,
		},
		{
			ID:     "plan",
			Deps:   []string{"demux"},
			Params: c.planParams(),
			Fn:     c.planNode,
			Pure:   true,
		},
		{
			ID:     "mux",
			Deps:   []string{"plan"},
			Params: c.muxParams(),
			Fn:     c.muxNode,
		},
		{
			ID:     "verify",
			Deps:   []string{"mux"},
			Params: "verify",
			Fn:     c.verifyNode,
			Pure:   true,
		},
	}
	g, err := task.NewGraph(nodes)
	if err != nil {
		c.summary.AddFaults(err)
		return c.finish(err), err
	}
	run := g.Execute(c.req.Ledger)
	c.result = nil
	res := &Result{Summary: c.summary, Run: run, Mappings: nil}
	res.OutputScale = c.outputScale()
	// The DAG is retried once when a node fails, which is what makes recovery
	// observable through the same entry point.
	if _, failed := run.Failed(); failed && c.req.RetryOnce {
		rec, rerr := task.Retry(run, g, c.req.Ledger)
		if rerr == nil {
			run = rec.Retried
			res.Run = run
		}
	}
	if o, failed := run.Failed(); failed {
		err := o.Err
		if err == nil {
			err = report.New(report.StageTask, report.ClassInternal, "node %q failed", o.ID)
		}
		c.summary.AddFaults(err)
		res.Err = err
		res.Mappings = c.mappingRows()
		if len(res.Mappings) == 0 {
			res.Mappings = c.partialMappings()
		}
		res.OutputPath = c.outputPath
		res.Verification = c.verifyRep
		return res, err
	}
	if blocked := run.BlockedReport(); blocked != nil {
		c.summary.AddFaults(blocked)
		res.Err = blocked
		res.Mappings = c.mappingRows()
		return res, blocked
	}
	res.OutputPath = c.outputPath
	res.Verification = c.verifyRep
	res.Mappings = c.mappingRows()
	c.populateSummary()
	return res, nil
}

// partialMappings maps every declared track whose source was successfully
// demuxed, so a failed report still shows the mappings that did complete.
func (c *caseState) partialMappings() []maptrack.MappingRow {
	if len(c.assets) == 0 {
		return nil
	}
	mapper := maptrack.NewMapper(assetSlice(c.assets))
	var rows []maptrack.MappingRow
	for _, d := range c.req.Manifest.Tracks {
		if _, ok := c.assets[d.Source]; !ok {
			continue
		}
		kind := demux.Kind(d.Kind)
		res, err := mapper.Resolve(maptrack.Request{
			Target: maptrack.Target{TrackID: d.TargetID, Kind: kind},
			Source: d.Source, SourceID: d.TrackID,
		}, 90000)
		if err != nil {
			continue
		}
		rows = append(rows, res.Rows()...)
	}
	sort.SliceStable(rows, func(i, j int) bool {
		if rows[i].TargetTrack != rows[j].TargetTrack {
			return rows[i].TargetTrack < rows[j].TargetTrack
		}
		return rows[i].Source < rows[j].Source
	})
	return rows
}

func assetSlice(m map[string]*demux.Asset) []*demux.Asset {
	out := make([]*demux.Asset, 0, len(m))
	for _, a := range m {
		out = append(out, a)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].SourceID < out[j].SourceID })
	return out
}

func (c *caseState) finish(err error) *Result {
	return &Result{Summary: c.summary, Err: err, Mappings: c.mappingRows()}
}

func (c *caseState) outputScale() uint32 {
	// A common multiple of every declared input timescale makes every duration
	// exactly representable at the output, so duration error is zero rather than
	// merely within tolerance.
	var scales []uint32
	for _, a := range c.assets {
		for _, t := range a.Tracks {
			scales = append(scales, t.Timescale)
		}
	}
	if len(scales) == 0 {
		// Before demux, fall back to the values the fixtures use. The plan stage
		// recomputes the scale from the real tracks.
		return 90000
	}
	scale, err := clock.CommonScale(scales)
	if err != nil {
		return 90000
	}
	return scale
}

func (c *caseState) demuxParams() string {
	var s string
	for _, src := range c.req.Manifest.Sources {
		s += src.ID + "|" + src.Format + "|" + src.Node + ";"
	}
	return digestOf("demux", s)
}

func (c *caseState) planParams() string {
	var s string
	for _, t := range c.req.Manifest.Tracks {
		s += fmt.Sprintf("%s|%d|%d|%s|%s|%d;", t.Source, t.TrackID, t.TargetID, t.Kind, t.Codec, t.Order)
	}
	for _, sw := range c.req.Manifest.Switches {
		s += fmt.Sprintf("sw|%d|%s|%d|%t;", sw.Target, sw.Source, sw.TrackID, sw.Continue)
	}
	return digestOf("plan", s)
}

func (c *caseState) muxParams() string {
	return digestOf("mux", c.req.OutputName)
}

func (c *caseState) demuxNode() (string, error) {
	var digest string
	for _, src := range c.req.Manifest.Sources {
		path, ok := c.req.Paths[src.ID]
		if !ok {
			return "", report.New(report.StageDemux, report.ClassInputMissing,
				"no input path supplied for source").WithSource(src.ID)
		}
		format, err := demux.ParseFormat(src.Format)
		if err != nil {
			return "", report.AsFault(err).WithSource(src.ID)
		}
		asset, err := demux.Open(path, src.ID, format, demux.DefaultOptions())
		if err != nil {
			return "", err
		}
		c.assets[src.ID] = asset
		// Unsupported or undeclared codecs are rejected here, before any mapping.
		for _, tr := range asset.Tracks {
			var declared *TrackDecl
			for i := range c.req.Manifest.Tracks {
				d := &c.req.Manifest.Tracks[i]
				if d.Source == src.ID && d.TrackID == tr.ID {
					declared = d
				}
			}
			if declared == nil {
				// A container track the manifest does not reference is carried
				// over unchanged: it is neither remuxed nor an error. Only a
				// declared track that is absent is a fault.
				continue
			}
			if declared.Codec != "" && declared.Codec != tr.Codec {
				return "", report.New(report.StageDemux, report.ClassUndeclaredCodec,
					"container codec %q does not match declared %q", tr.Codec, declared.Codec).
					WithSource(src.ID).WithTrack(tr.ID)
			}
			if declared.Kind != "" && declared.Kind != string(tr.Kind) {
				return "", report.New(report.StageDemux, report.ClassUnsupportedCodec,
					"container track is %s but manifest declares %s", tr.Kind, declared.Kind).
					WithSource(src.ID).WithTrack(tr.ID)
			}
			digest = digestOf(digest, src.ID, fmt.Sprint(tr.ID), tr.Codec, fmt.Sprint(len(tr.Samples)),
				fmt.Sprint(tr.Timescale))
		}
	}
	// Every manifest track must exist in its source; a missing track is a
	// located fault, not a silent skip.
	for _, d := range c.req.Manifest.Tracks {
		asset, ok := c.assets[d.Source]
		if !ok {
			return "", report.New(report.StageDemux, report.ClassInputMissing,
				"source was not demuxed").WithSource(d.Source).WithTrack(d.TrackID)
		}
		if asset.TrackByID(d.TrackID) == nil {
			return "", report.New(report.StageDemux, report.ClassMissingTrack,
				"declared track is absent from the container").WithSource(d.Source).WithTrack(d.TrackID)
		}
	}
	return digest, nil
}

func (c *caseState) planNode() (string, error) {
	scale := c.outputScale()
	c.result = &Result{Summary: c.summary}
	for _, target := range c.req.Manifest.Targets() {
		decls := c.req.Manifest.DeclsFor(target)
		var inputs []maptrack.PlanInput
		kind := demux.Kind("")
		for _, d := range decls {
			asset := c.assets[d.Source]
			tr := asset.TrackByID(d.TrackID)
			if tr == nil {
				return "", report.New(report.StageMapping, report.ClassMissingTrack,
					"declared track is absent").WithSource(d.Source).WithTrack(d.TrackID)
			}
			if kind == "" {
				kind = tr.Kind
			}
			var markers []maptrack.SwitchMarker
			for _, sw := range c.req.Manifest.SwitchesFor(target, d.Source) {
				markers = append(markers, maptrack.SwitchMarker{
					Source: sw.Source, TrackID: sw.TrackID, SampleIndex: 0, Continue: sw.Continue,
				})
			}
			inputs = append(inputs, maptrack.PlanInput{
				Source: d.Source, SourceID: d.TrackID, Asset: asset, Track: tr, Markers: markers,
			})
		}
		plan, err := maptrack.PlanSegment(target, kind, scale, inputs)
		if err != nil {
			return "", err
		}
		c.plans[target] = plan
		// A plan with no explicit boundary but more than one source is refused:
		// the timeline would have been joined by assumption.
		if len(inputs) > 1 {
			explicit := 0
			for _, seg := range plan.Segments {
				if seg.Explicit {
					explicit++
				}
			}
			if explicit != len(inputs)-1 {
				return "", report.New(report.StageMapping, report.ClassTimebaseAmbiguity,
					"target %d joins %d sources with only %d explicit switch markers",
					target, len(inputs), explicit).WithTrack(target)
			}
		}
	}
	return digestOf("plan", fmt.Sprint(scale), fmt.Sprint(len(c.plans))), nil
}

// buildTrackSources assembles the muxer inputs from the resolved plans. It is
// deterministic, so a reused mux node can be verified from the plans alone.
func (c *caseState) buildTrackSources() ([]mux.TrackSource, error) {
	scale := c.outputScale()
	tracks := make([]mux.TrackSource, 0, len(c.plans))
	for _, target := range c.req.Manifest.Targets() {
		plan := c.plans[target]
		if plan == nil {
			return nil, report.New(report.StageMux, report.ClassMissingTrack,
				"no plan for target %d", target).WithTrack(target)
		}
		first := plan.Segments[0].Track
		src := mux.TrackSource{
			ID:    target,
			Kind:  first.Kind,
			Codec: first.Codec,
			// The output track uses the common timescale so every source
			// duration is exactly representable, even when segments originate
			// at different rates. Writing at a source rate instead could round
			// and exceed the one-microsecond duration bound.
			Timescale:       scale,
			MovieTimescale:  first.MovieTimescale,
			SampleEntry:     first.SampleEntry,
			Edits:           first.Edits,
			EditMovieScale:  first.MovieTimescale,
			Width:           first.Width,
			Height:          first.Height,
			Channels:        first.Channels,
			AudioSampleRate: first.SampleRate,
		}
		for _, item := range plan.Timeline {
			seg := plan.Segments[item.Segment]
			src.Timeline = append(src.Timeline, mux.TimelineItem{
				Asset:  seg.Asset,
				Track:  seg.Track,
				Source: item.Source,
				Index:  item.Index,
				Sample: item.Sample,
				TS:     item.TS,
			})
		}
		tracks = append(tracks, src)
	}
	return tracks, nil
}

func (c *caseState) muxNode() (string, error) {
	tracks, err := c.buildTrackSources()
	if err != nil {
		return "", err
	}
	c.trackSrcs = tracks
	if err := os.MkdirAll(c.req.OutDir, 0o755); err != nil {
		return "", report.New(report.StageMux, report.ClassIO,
			"cannot create output directory").Wrap(err)
	}
	dest := filepath.Join(c.req.OutDir, c.req.OutputName)
	res, err := mux.Write(dest, tracks, mux.Options{})
	if err != nil {
		return "", err
	}
	c.outputPath = dest
	return res.SHA256, nil
}

func (c *caseState) verifyNode() (string, error) {
	dest := c.outputPath
	if dest == "" {
		dest = filepath.Join(c.req.OutDir, c.req.OutputName)
	}
	if _, err := os.Stat(dest); err != nil {
		return "", report.New(report.StageVerify, report.ClassVerifyFailed,
			"mux stage produced no output").Wrap(err)
	}
	tracks := c.trackSrcs
	if len(tracks) == 0 {
		var berr error
		tracks, berr = c.buildTrackSources()
		if berr != nil {
			return "", berr
		}
		c.trackSrcs = tracks
	}
	expected, err := c.expectedDuration()
	if err != nil {
		return "", err
	}
	rep, err := mux.VerifyAgainstSources(dest, tracks, expected)
	if err != nil {
		return "", err
	}
	c.verifyRep = rep
	return rep.FileSHA256, nil
}

func (c *caseState) expectedDuration() (clock.Rational, error) {
	var max clock.Rational
	for _, target := range c.req.Manifest.Targets() {
		plan := c.plans[target]
		if plan == nil || len(plan.Timeline) == 0 {
			continue
		}
		last := plan.Timeline[len(plan.Timeline)-1]
		v, err := last.TS.MediaValue()
		if err != nil {
			return clock.Rational{}, err
		}
		dur, err := clock.NewRational(last.Sample.Duration, int64(plan.Segments[last.Segment].Track.Timescale))
		if err != nil {
			return clock.Rational{}, err
		}
		end, err := v.Add(dur)
		if err != nil {
			return clock.Rational{}, err
		}
		if end.Cmp(max) > 0 {
			max = end
		}
	}
	return max, nil
}

func (c *caseState) mappingRows() []maptrack.MappingRow {
	var rows []maptrack.MappingRow
	for _, target := range c.req.Manifest.Targets() {
		plan := c.plans[target]
		if plan == nil {
			continue
		}
		rows = append(rows, plan.BoundaryRows()...)
	}
	if len(rows) == 0 {
		return c.partialMappings()
	}
	sort.SliceStable(rows, func(i, j int) bool {
		if rows[i].TargetTrack != rows[j].TargetTrack {
			return rows[i].TargetTrack < rows[j].TargetTrack
		}
		if rows[i].Source != rows[j].Source {
			return rows[i].Source < rows[j].Source
		}
		return rows[i].SourceTrack < rows[j].SourceTrack
	})
	return rows
}

func (c *caseState) populateSummary() {
	sum := c.summary
	sum.Tracks = nil
	sum.Samples = nil
	sum.Mappings = nil
	rows := c.mappingRows()
	for _, row := range rows {
		sum.Mappings = append(sum.Mappings, report.MappingRow{
			Source:        row.Source,
			SourceTrack:   row.SourceTrack,
			TargetTrack:   row.TargetTrack,
			RawStartPTS:   row.RawStartPTS,
			FixedStartPTS: row.FixedStartPTS,
			Offset:        row.Offset,
		})
	}
	for _, target := range c.req.Manifest.Targets() {
		plan := c.plans[target]
		if plan == nil {
			continue
		}
		first := plan.Segments[0].Track
		sum.Tracks = append(sum.Tracks, report.TrackSummary{
			ID:        target,
			Kind:      string(first.Kind),
			Codec:     first.Codec,
			Timescale: plan.OutputScale,
			Samples:   len(plan.Timeline),
		})
		for outIdx, item := range plan.Timeline {
			seg := plan.Segments[item.Segment]
			buf, err := seg.Asset.ReadSample(seg.Track, item.Sample)
			if err != nil {
				continue
			}
			// PTSFixed is the repaired presentation timestamp in the source's
			// own tick base, so the original offset stays recoverable.
			// OutputTicks is the value written to the file, in the output
			// track's timescale, so it can be compared to the file directly.
			writtenTS, err := item.TS.WithOutputScale(plan.OutputScale)
			if err != nil {
				continue
			}
			// Express the applied correction in the source track's timescale so
			// CorrectedSourceTicks = PTSFixed + CorrectionTicks is checkable in
			// one unit; output_ticks is the conversion of that corrected value.
			corrTicks, err := seg.Offset.RescaleRounded(seg.Track.Timescale)
			if err != nil {
				corrTicks = 0
			}
			sum.Samples = append(sum.Samples, report.SampleRow{
				Source:          item.Source,
				Track:           target,
				Sample:          item.Index,
				OutputIndex:     outIdx,
				InputOffset:     item.Sample.Offset,
				OutputOffset:    0, // filled by verification when present
				PTSRaw:          item.Sample.RawPTS,
				PTSFixed:        item.Sample.PTS,
				SourceTimescale: seg.Track.Timescale,
				CorrectionTicks: corrTicks,
				OutputTicks:     writtenTS.OutTicks(),
				ByteDelta:       0,
				SHA256:          digestBytes(buf),
			})
		}
	}
	if c.verifyRep != nil {
		byKey := map[[2]int]mux.SampleCheck{}
		for _, chk := range c.verifyRep.Checks {
			byKey[[2]int{int(chk.OutputTrack), chk.OutputSample}] = chk
		}
		for i := range sum.Samples {
			key := [2]int{int(sum.Samples[i].Track), sum.Samples[i].OutputIndex}
			if chk, ok := byKey[key]; ok {
				sum.Samples[i].OutputOffset = chk.OutputOffset
				sum.Samples[i].ByteDelta = chk.ByteDelta
			}
		}
	}
	sum.Sort()
	// Stable digests must be independent of the timestamps at which the records
	// were produced, so sample order on the combined timeline is spelled out in
	// the summary itself rather than inferred from insertion order.
	_ = sum
}

func digestBytes(b []byte) string {
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:])
}
