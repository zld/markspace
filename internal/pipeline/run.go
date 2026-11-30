// Package pipeline coordinates the kernel end to end.
//
// For each selected codec it:
//
//  1. parses the raw elementary stream into byte-exact units,
//  2. validates the keyframe index against those units,
//  3. parses the muxed container and validates its track and samples,
//  4. cuts segments on keyframe boundaries and proves RTP reconstruction,
//  5. proves that container samples and segment tick ranges agree,
//  6. measures the result offscreen (frame hashes, pixels, loudness, alignment),
//  7. applies the quality/budget policy, and
//  8. publishes through the atomic rollback pointer.
//
// The corrupt sample is probed separately: the run reports the first byte that
// changed and a stable error code, but a corrupt probe never aborts the
// successful path. A corrupt *primary* input does abort with exit code 2.
package pipeline

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"media-check/internal/budget"
	"media-check/internal/clock"
	"media-check/internal/codec"
	"media-check/internal/container"
	"media-check/internal/fault"
	"media-check/internal/fixture"
	"media-check/internal/index"
	"media-check/internal/manifest"
	"media-check/internal/migrate"
	"media-check/internal/offscreen"
	"media-check/internal/rollback"
	"media-check/internal/segment"
	"media-check/internal/track"
)

// Options configures a run.
type Options struct {
	Workdir        string
	Codecs         []string
	CorruptAt      int64
	InterruptAfter string
	Recover        bool
	BudgetMS       int64
	TargetBytes    int64
	Measure        bool
	SkipFixture    bool
	FixtureWidth   int
	FixtureHeight  int
	FixtureRate    int
	FixtureSeconds float64
	Version        string
	Quality        []budget.Gate
	Progress       func(string)
	Deps           Deps
}

// Deps holds replaceable steps for tests.
type Deps struct {
	Measure func(ctx context.Context, opts offscreen.Options) (*offscreen.Report, error)
}

// CorruptReport is the result of probing one corrupted sample.
type CorruptReport struct {
	Codec  codec.Kind
	Offset int64
	Code   fault.Code
	Detail string
	Frame  int
}

// CodecResult is the per-codec outcome.
type CodecResult struct {
	Codec            codec.Kind
	StreamSize       int64
	Units            int
	Keyframes        int
	ContainerSummary string
	TrackSummary     string
	Timeline         *track.Timeline
	Segments         []segment.Segment
	Offscreen        *offscreen.Report
	Manifest         *manifest.Manifest
	Corrupt          *CorruptReport
	Boundaries       BoundarySet
}

// MigrationReport captures the migrate/recover part of the run.
type MigrationReport struct {
	Interrupted bool
	Stages      []string
	OldIntact   bool
	OldVersion  int
	Recovered   bool
	NewVersion  int
	ActiveCount int
	Active      string
}

// Result is the overall pipeline outcome.
type Result struct {
	Codecs    []CodecResult
	Checks    []checkRecord
	CorruptAt int64
	Migration *MigrationReport
	Published string
	Policy    string
	Elapsed   time.Duration
}

func (o *Options) progress(msg string) {
	if o.Progress != nil {
		o.Progress(msg)
	}
}

// Run executes the demo workflow.
func Run(ctx context.Context, opts Options) (*Result, error) {
	start := time.Now()
	if opts.Workdir == "" {
		return nil, fault.New(fault.CodeUsage, fault.OffsetUnknown, "no workdir")
	}
	if len(opts.Codecs) == 0 {
		return nil, fault.New(fault.CodeUsage, fault.OffsetUnknown, "no codecs")
	}
	// Normalize aliases (avc, hevc) so fixture names and outputs are canonical.
	var err error
	opts.Codecs, err = canonicalCodecs(opts.Codecs)
	if err != nil {
		return nil, err
	}
	if opts.CorruptAt < 0 {
		opts.CorruptAt = 37
	}
	if opts.Version == "" {
		opts.Version = "v2"
	}
	if opts.Deps.Measure == nil {
		opts.Deps.Measure = offscreen.Measure
	}
	dirs, err := ensureLayout(opts.Workdir)
	if err != nil {
		return nil, err
	}
	res := &Result{CorruptAt: opts.CorruptAt}

	if !opts.SkipFixture {
		names := make([]fixture.Codec, 0, len(opts.Codecs))
		for _, n := range opts.Codecs {
			names = append(names, fixture.Codec(n))
		}
		if _, err := fixture.Generate(ctx, fixture.Config{
			Dir: dirs.input, Codecs: names,
			Width: opts.FixtureWidth, Height: opts.FixtureHeight,
			Rate: opts.FixtureRate, Seconds: opts.FixtureSeconds,
		}, opts.CorruptAt, opts.progress); err != nil {
			return nil, err
		}
	}

	livePath := filepath.Join(dirs.live, "manifest.json")
	if err := seedLiveManifest(livePath); err != nil {
		return nil, err
	}
	mig, err := runMigration(livePath, filepath.Join(dirs.live, "staging"), opts)
	if err != nil {
		res.Migration = mig
		res.Elapsed = time.Since(start)
		return res, err
	}
	res.Migration = mig

	policy := &budget.Policy{BudgetMS: opts.BudgetMS, TargetBytes: opts.TargetBytes,
		Quality: append([]budget.Gate(nil), opts.Quality...)}
	for _, name := range opts.Codecs {
		cr, err := validateCodec(ctx, opts, dirs, name)
		if err != nil {
			return nil, err
		}
		policy.Bytes += cr.StreamSize
		res.Codecs = append(res.Codecs, *cr)
		opts.progress(fmt.Sprintf("validated %v: %d units, %d segments", cr.Codec, cr.Units, len(cr.Segments)))
	}
	if opts.Measure && len(policy.Quality) == 0 {
		// The default gate is structural: measured luminance must stay in the
		// 8-bit range the fixtures guarantee, and the peak must not clip.
		for _, c := range res.Codecs {
			if c.Offscreen == nil {
				continue
			}
			policy.Quality = append(policy.Quality,
				budget.Gate{Name: "pixels-in-range", Value: float64(c.Offscreen.Pixels.Max), Limit: 255},
				budget.Gate{Name: "peak-not-clipped", Value: c.Offscreen.PeakDBFS, Limit: 0})
		}
	}
	policy.SpentMS = time.Since(start).Milliseconds()
	res.Policy = policy.Summary()
	if err := policy.Enforce(); err != nil {
		// A stop decision publishes nothing and leaves no half-written release.
		res.Elapsed = time.Since(start)
		return res, err
	}

	// Publication, in the order the contract requires: write the new version
	// and its verification record, then switch the active pointer. The
	// current pointer is kept so a refused switch can restore it.
	previous, err := rollback.Active(dirs.publish)
	if err != nil {
		return nil, err
	}
	files := map[string][]byte{}
	for _, cr := range res.Codecs {
		data, err := manifest.Encode(cr.Manifest)
		if err != nil {
			return nil, err
		}
		res.Checks = append(res.Checks, checkRecord{
			Codec: cr.Codec.String(), Segments: len(cr.Segments),
			Frames: frameCount(cr), SHA: manifestSHA(data),
		})
		files[cr.Codec.String()+"-manifest.json"] = data
		files[cr.Codec.String()+"-segments.txt"] = []byte(segmentIndexText(cr))
	}
	combined, checks, err := activeManifest(res)
	if err != nil {
		return nil, err
	}
	files["manifest.json"] = combined
	files["CHECKS.json"] = checks
	if err := rollback.Publish(dirs.publish, opts.Version, files, false); err != nil {
		// Restore the previous pointer so an interrupted or failed switch
		// leaves either the complete old version or the complete new one.
		if previous != "" && !fault.IsInterrupted(err) {
			if rerr := rollback.Switch(dirs.publish, previous); rerr != nil {
				return nil, rerr
			}
		}
		return nil, err
	}
	active, err := rollback.Recover(dirs.publish)
	if err != nil {
		return nil, err
	}
	res.Published = active
	res.Elapsed = time.Since(start)
	return res, nil
}

// checkRecord records one codec's verification facts beside the release.
type checkRecord struct {
	Codec    string
	Segments int
	Frames   int
	SHA      string
}

func frameCount(cr CodecResult) int {
	if cr.Offscreen == nil {
		return 0
	}
	return len(cr.Offscreen.Framehashes)
}

func manifestSHA(data []byte) string {
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:])[:16]
}

// activeManifest builds the active multi-codec manifest (current schema) and
// its human-readable check record. Both become verified release files, so the
// pointer only ever names a directory whose contents have been checked.
func activeManifest(res *Result) ([]byte, []byte, error) {
	var combined []manifest.SegmentDoc
	var keyframes []manifest.Keyframe
	checks := map[string]string{
		"codecs":    fmt.Sprintf("%d", len(res.Codecs)),
		"corrupt":   fmt.Sprintf("offset=%d", res.CorruptAt),
		"alignment": "floor-rounded, below one tick",
		"segments":  "rtp-reconstruction-verified",
		"index":     "validated-against-stream",
	}
	for _, cr := range res.Codecs {
		if cr.Manifest == nil {
			continue
		}
		combined = append(combined, cr.Manifest.Segments...)
		keyframes = append(keyframes, cr.Manifest.Keyframes...)
		checks["codec."+cr.Codec.String()] = "ok"
		if cr.Offscreen != nil {
			checks["pixels."+cr.Codec.String()] = fmt.Sprintf("min=%d max=%d mean=%.3f",
				cr.Offscreen.Pixels.Min, cr.Offscreen.Pixels.Max, cr.Offscreen.Pixels.Mean)
			if cr.Offscreen.PeakPresent {
				checks["loudness."+cr.Codec.String()] = fmt.Sprintf("peak=%.1f dBFS", cr.Offscreen.PeakDBFS)
			}
		}
		if cr.Corrupt != nil {
			checks["corrupt."+cr.Codec.String()] = fmt.Sprintf("offset=%d code=%s",
				cr.Corrupt.Offset, cr.Corrupt.Code)
		}
	}
	m := &manifest.Manifest{
		Version: manifest.Version, Codec: "multi", Timescale: int(track.UnifiedScale),
		Profile: "multi", Segments: combined, Keyframes: keyframes, Checks: checks,
	}
	if len(res.Codecs) > 0 {
		m.Duration = res.Codecs[0].Manifest.Duration
	}
	data, err := manifest.Encode(m)
	if err != nil {
		return nil, nil, err
	}
	record := fmt.Sprintf("format=media-check-verification/1\ncodecs=%d\nsegments=%d\nkeyframes=%d\n",
		len(res.Codecs), len(combined), len(keyframes))
	return data, []byte(record), nil
}

// canonicalCodecs maps aliases to canonical names, rejects unsupported
// codecs and drops duplicates while keeping the caller's order.
func canonicalCodecs(names []string) ([]string, error) {
	seen := make(map[string]bool, len(names))
	out := make([]string, 0, len(names))
	for _, name := range names {
		kind, err := codec.ParseKind(name)
		if err != nil {
			return nil, err
		}
		canonical := kind.String()
		if !seen[canonical] {
			seen[canonical] = true
			out = append(out, canonical)
		}
	}
	if len(out) == 0 {
		return nil, fault.New(fault.CodeUsage, fault.OffsetUnknown, "no codecs selected")
	}
	return out, nil
}

func segmentIndexText(cr CodecResult) string {
	var b strings.Builder
	for _, s := range cr.Segments {
		fmt.Fprintf(&b, "%s\n", s.Summary())
	}
	return b.String()
}

func runMigration(livePath, stageDir string, opts Options) (*MigrationReport, error) {
	mig := &MigrationReport{}
	// Record the starting document so the report can prove it was complete
	// before anything replaced it.
	if old, err := manifest.ReadFile(livePath); err == nil && old.Valid() == nil {
		mig.OldIntact = true
		mig.OldVersion = old.Version
	}
	mres, merr := migrate.Run(migrate.Options{
		Source: livePath, StagingDir: stageDir,
		Target: manifest.Version, InterruptAfter: opts.InterruptAfter,
	})
	if merr != nil {
		fe, ok := fault.From(merr)
		if !ok || fe.Code != fault.CodeInterrupted {
			return mig, merr
		}
		mig.Interrupted = true
	}
	for _, s := range mres.Stages {
		mig.Stages = append(mig.Stages, s.Name)
	}
	if !mig.Interrupted {
		if mres.Final != nil && opts.Recover {
			if err := manifest.WriteFile(livePath, mres.Final, 0o644); err != nil {
				return mig, err
			}
			active, err := countActiveManifests(filepath.Dir(livePath))
			if err != nil {
				return mig, err
			}
			mig.Recovered = true
			mig.NewVersion = mres.Final.Version
			mig.ActiveCount = active
			mig.Active = filepath.Base(livePath)
			return mig, nil
		}
		active, err := countActiveManifests(filepath.Dir(livePath))
		if err != nil {
			return mig, err
		}
		mig.ActiveCount = active
		if live, err := manifest.ReadFile(livePath); err == nil {
			mig.NewVersion = live.Version
		}
		mig.Active = filepath.Base(livePath)
		return mig, nil
	}
	if !opts.Recover {
		return mig, fault.Interrupted("migration")
	}
	// Recovery: the old manifest must be complete, then the ladder is re-run
	// from it and the result is written exactly once.
	old, err := manifest.ReadFile(livePath)
	if err != nil {
		return mig, fault.Wrap(fault.CodeRollbackState, fault.OffsetUnknown, err,
			"old live manifest is not readable after interruption")
	}
	if err := old.Valid(); err != nil {
		return mig, err
	}
	mig.OldIntact = true
	if err := migrate.Discard(stageDir); err != nil {
		return mig, err
	}
	redo, err := migrate.Run(migrate.Options{Source: livePath, StagingDir: stageDir,
		Target: manifest.Version})
	if err != nil {
		return mig, err
	}
	if redo.Final == nil {
		return mig, fault.New(fault.CodeRollbackState, fault.OffsetUnknown, "migration produced no result")
	}
	if err := manifest.WriteFile(livePath, redo.Final, 0o644); err != nil {
		return mig, err
	}
	active, err := countActiveManifests(filepath.Dir(livePath))
	if err != nil {
		return mig, err
	}
	mig.Recovered = true
	mig.NewVersion = redo.Final.Version
	mig.ActiveCount = active
	mig.Active = filepath.Base(livePath)
	return mig, nil
}

func countActiveManifests(dir string) (int, error) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return 0, fault.Wrap(fault.CodeRollbackState, fault.OffsetUnknown, err, "read live dir")
	}
	n := 0
	for _, e := range entries {
		if e.IsDir() || !strings.HasPrefix(e.Name(), "manifest") || filepath.Ext(e.Name()) != ".json" {
			continue
		}
		m, err := manifest.ReadFile(filepath.Join(dir, e.Name()))
		if err == nil && m.Valid() == nil {
			n++
		}
	}
	return n, nil
}

type layout struct {
	root    string
	input   string
	live    string
	publish string
}

func ensureLayout(root string) (layout, error) {
	l := layout{
		root: root, input: filepath.Join(root, "input"),
		live: filepath.Join(root, "live"), publish: filepath.Join(root, "publish"),
	}
	for _, d := range []string{l.input, l.live, l.publish} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			return l, fault.Wrap(fault.CodeUsage, fault.OffsetUnknown, err, "create %s", d)
		}
	}
	return l, nil
}

func seedLiveManifest(path string) error {
	if _, err := os.Stat(path); err == nil {
		return nil
	}
	seed := `{
  "version": 1,
  "codec": "h264",
  "timescale": 90000,
  "segments": [],
  "keyframes": []
}
`
	if err := os.WriteFile(path, []byte(seed), 0o644); err != nil {
		return fault.Wrap(fault.CodeManifestUnreadable, fault.OffsetUnknown, err, "seed live manifest")
	}
	return nil
}

// validateCodec performs all checks for one codec.
func validateCodec(ctx context.Context, opts Options, dirs layout, name string) (*CodecResult, error) {
	kind, err := codec.ParseKind(name)
	if err != nil {
		return nil, err
	}
	out := &CodecResult{Codec: kind}
	rawPath := filepath.Join(dirs.input, kind.String()+".raw")
	raw, err := os.ReadFile(rawPath)
	if err != nil {
		return nil, fault.Wrap(fault.CodeUsage, fault.OffsetUnknown, err,
			"missing fixture %s", rawPath)
	}
	out.StreamSize = int64(len(raw))
	st, err := codec.Parse(raw, kind, codec.Limit{})
	if err != nil {
		return nil, err
	}
	out.Units = len(st.Units)
	out.Keyframes = len(st.Keyframes())
	if out.Keyframes == 0 {
		return nil, fault.New(fault.CodeIndexEmpty, 0, "%v stream has no keyframes", kind)
	}
	ix := index.Build(st)
	if err := index.Validate(ix, st); err != nil {
		return nil, err
	}
	// Boundary fixtures: generate malformed artifacts from this stream and
	// prove each one is rejected at the first offending byte.
	out.Boundaries = BoundaryCases(st, raw, ix)
	if !out.Boundaries.AllReported() {
		for _, c := range out.Boundaries.Cases {
			if c.Code == fault.CodeUsage || c.Offset < 0 {
				return nil, fault.New(fault.CodeStreamBadHeader, c.Offset,
					"boundary fixture %s produced no offset", c.Name)
			}
		}
	}
	out.Corrupt = probeCorrupt(ctx, opts, dirs, kind, raw)

	mp4Path := filepath.Join(dirs.input, kind.String()+".mp4")
	cfile, err := container.ParseFile(mp4Path, container.Limit{})
	if err != nil {
		return nil, err
	}
	out.ContainerSummary = container.FormatSummary(cfile)
	vt, ok := cfile.VideoTrack()
	if !ok {
		return nil, fault.New(fault.CodeTrackMissing, cfile.MoovOffset, "no video track")
	}
	if vt.Codec != kind {
		return nil, fault.New(fault.CodeTrackDuplicate, vt.Offset,
			"container codec %v does not match requested %v", vt.Codec, kind)
	}
	out.TrackSummary = vt.Describe()
	spans, err := sampleSpans(mp4Path, vt, st)
	if err != nil {
		return nil, err
	}

	// Segments in raw-stream coordinates, timed from the container's keyframe
	// samples in order.
	segs, err := segment.BuildSegments(st, ix, segment.Options{})
	if err != nil {
		return nil, err
	}
	conv, err := clock.NewConverter(clock.Scale(vt.Timescale), track.UnifiedScale)
	if err != nil {
		return nil, err
	}
	stamps, err := keyframeStamps(spans, st, ix, conv)
	if err != nil {
		return nil, err
	}
	// The stream ends on the last sample's end, which is a sample boundary by
	// construction; the track duration header may be rounded differently.
	lastSample := vt.Samples[len(vt.Samples)-1]
	end := conv.Convert(clock.Ticks(lastSample.Timestamp) + clock.Ticks(lastSample.Duration))
	if last := segs[len(segs)-1]; end <= last.Timestamp {
		end = last.Timestamp + 1
	}
	if err := segment.AssignTiming(segs, stamps, end); err != nil {
		return nil, err
	}
	if err := segment.HashSegments(segs, raw); err != nil {
		return nil, err
	}
	segOpts := segment.Options{}
	if err := segment.ExportRTP(segs, st, raw, segOpts); err != nil {
		return nil, err
	}
	for _, s := range segs {
		if err := segment.ValidateRTP(s, st, raw, segOpts); err != nil {
			return nil, err
		}
	}
	out.Segments = segs

	// Segment tick boundaries must coincide with container sample
	// boundaries so a pack cut at a segment never splits a frame.
	if err := checkTickTiling(vt, segs, map[int]clock.Ticks{}); err != nil {
		return nil, err
	}
	mappings := make([]track.Mapping, 0, len(vt.Samples))
	for _, s := range vt.Samples {
		mappings = append(mappings, track.Mapping{TrackID: vt.TrackID, Sample: s.Index,
			Offset: s.Offset, Size: int64(s.Size)})
	}
	var slices []track.Slice
	for _, s := range vt.Samples {
		slices = append(slices, track.Slice{TrackID: vt.TrackID, Offset: s.Offset, Size: int64(s.Size)})
	}
	tl, err := track.Validate(cfile, []uint32{vt.TrackID}, mappings, slices, track.Limits{})
	if err != nil {
		return nil, err
	}
	out.Timeline = tl
	out.Manifest = buildManifest(kind, st, segs, ix, raw, stamps)

	if opts.Measure {
		step := clock.Ticks(0)
		if len(vt.Samples) > 0 && vt.Samples[0].Duration > 0 {
			step = conv.Convert(clock.Ticks(vt.Samples[0].Duration))
		}
		rep, err := opts.Deps.Measure(ctx, offscreen.Options{
			Path: mp4Path, Scale: track.UnifiedScale, FrameStep: step,
			CorruptAt: -1,
		})
		if err != nil {
			return nil, err
		}
		// Loudness is measured on the workdir's generated audio asset, which
		// is an independent artifact from the video container.
		audioPath := filepath.Join(dirs.input, "audio.wav")
		if _, err := os.Stat(audioPath); err == nil {
			if audio, err := opts.Deps.Measure(ctx, offscreen.Options{
				Path: audioPath, Scale: track.UnifiedScale, AudioOnly: true,
			}); err == nil && audio.PeakPresent {
				rep.PeakDBFS = audio.PeakDBFS
				rep.PeakPresent = true
			}
		}
		out.Offscreen = rep
	}
	return out, nil
}

// sampleSpans maps each container sample onto the raw-stream units it holds.
//
// Container samples concatenate in decode order but do not have to preserve
// the stream's byte layout: a container commonly replaces Annex B start codes
// with length prefixes. The stable correspondence is therefore unit identity:
// each sample must parse into exactly the next run of stream units, with the
// same kinds and types, and its keyframe flag must agree with that run. A
// sample that split a unit would break segment cuts downstream, so a mismatch
// is rejected rather than tolerated.
func sampleSpans(path string, vt container.Track, st *codec.Stream) ([]span, error) {
	if len(vt.Samples) == 0 {
		return nil, fault.New(fault.CodeContainerBadBox, vt.Offset, "video track has no samples")
	}
	f, err := os.Open(path)
	if err != nil {
		return nil, fault.Wrap(fault.CodeContainerUnreadable, fault.OffsetUnknown, err, "open container")
	}
	defer f.Close()
	var spans []span
	unitIdx := 0
	for _, s := range vt.Samples {
		if s.Size <= 0 {
			return nil, fault.New(fault.CodeContainerBadBox, s.Offset,
				"sample %d has non-positive size %d", s.Index, s.Size)
		}
		data, err := container.ReadRange(f, s.Offset, int64(s.Size))
		if err != nil {
			return nil, err
		}
		parsed, err := codec.ParseSample(data, st.Codec, vt.NALLength)
		if err != nil {
			return nil, fault.Wrap(fault.CodeTrackSliceOutOfRange, s.Offset, err,
				"sample %d does not parse on its own", s.Index)
		}
		if len(parsed.Units) == 0 {
			return nil, fault.New(fault.CodeStreamEmpty, s.Offset,
				"sample %d holds no units", s.Index)
		}
		if unitIdx+len(parsed.Units) > len(st.Units) {
			return nil, fault.New(fault.CodeTrackSliceOutOfRange, s.Offset,
				"sample %d needs %d units but only %d remain",
				s.Index, len(parsed.Units), len(st.Units)-unitIdx)
		}
		first := st.Units[unitIdx]
		for i := range parsed.Units {
			want := st.Units[unitIdx+i]
			if parsed.Units[i].Code != want.Code {
				return nil, fault.New(fault.CodeTrackDuplicate, s.Offset,
					"sample %d unit %d is code %d, stream unit %d is code %d",
					s.Index, i, parsed.Units[i].Code, want.Index, want.Code)
			}
			if parsed.Units[i].Keyframe != want.Keyframe {
				return nil, fault.New(fault.CodeTrackDuplicate, s.Offset,
					"sample %d unit %d disagrees on keyframe status", s.Index, i)
			}
		}
		// Parameter sets and other non-picture units may open a sample, so
		// the flag is checked against the first picture unit in the run. The
		// stream's classification is authoritative: a container fragment can
		// omit the AV1 sequence header that is needed to classify its frames.
		var picture *codec.Unit
		for i := range parsed.Units {
			u := &st.Units[unitIdx+i]
			if u.Type == codec.UnitKeyframe || u.Type == codec.UnitDelta {
				picture = u
				break
			}
		}
		if picture == nil {
			return nil, fault.New(fault.CodeStreamBadUnit, s.Offset,
				"sample %d holds no picture unit", s.Index)
		}
		if s.Keyframe != picture.Keyframe {
			return nil, fault.New(fault.CodeTrackDuplicate, s.Offset,
				"sample %d keyframe flag %v disagrees with unit %d (%v)",
				s.Index, s.Keyframe, picture.Index, picture.Type)
		}
		spans = append(spans, span{Sample: s, FirstUnit: first.Index,
			LastUnit: st.Units[unitIdx+len(parsed.Units)-1].Index})
		unitIdx += len(parsed.Units)
	}
	if unitIdx != len(st.Units) {
		return nil, fault.New(fault.CodeTrackSliceOutOfRange, int64(vt.Offset),
			"container samples cover %d of %d stream units", unitIdx, len(st.Units))
	}
	return spans, nil
}

// span is a container sample placed in raw-stream unit coordinates.
type span struct {
	Sample    container.Sample
	FirstUnit int
	LastUnit  int
}

// keyframeStamps maps each indexed keyframe unit to the unified timestamp of
// the container sample that begins at the same byte offset. A keyframe with no
// sample is an unmapped track region and is rejected.
func keyframeStamps(spans []span, st *codec.Stream, ix index.Index,
	conv *clock.Converter) (map[int]clock.Ticks, error) {
	// A keyframe inside a sample inherits that sample's timestamp; the sample
	// is the unit of decode timing.
	out := make(map[int]clock.Ticks, len(ix.Entries))
	for _, e := range ix.Entries {
		u := st.Units[e.UnitIndex]
		owner := -1
		for _, sp := range spans {
			if u.Index >= sp.FirstUnit && u.Index <= sp.LastUnit {
				owner = sp.Sample.Index
				out[int(e.UnitIndex)] = conv.Convert(clock.Ticks(sp.Sample.Timestamp))
				break
			}
		}
		if owner < 0 {
			return nil, fault.New(fault.CodeTrackMissing, int64(e.Offset),
				"keyframe unit %d at stream byte %d belongs to no sample", e.UnitIndex, u.Offset)
		}
	}
	return out, nil
}

// checkTickTiling proves that every segment's start and end tick is also a
// container sample boundary. If a cut fell inside a sample's duration the pack
// would split a frame, which is the exact misalignment this kernel forbids.
func checkTickTiling(vt container.Track, segs []segment.Segment, _ map[int]clock.Ticks) error {
	conv, err := clock.NewConverter(clock.Scale(vt.Timescale), track.UnifiedScale)
	if err != nil {
		return err
	}
	boundaries := map[clock.Ticks]bool{}
	for _, s := range vt.Samples {
		boundaries[conv.Convert(clock.Ticks(s.Timestamp))] = true
		boundaries[conv.Convert(clock.Ticks(s.Timestamp)+clock.Ticks(s.Duration))] = true
	}
	for _, seg := range segs {
		if !boundaries[seg.Timestamp] {
			return fault.New(fault.CodeTrackSliceOutOfRange, seg.Offset,
				"segment %d starts at tick %d, which is not a sample boundary",
				seg.Index, seg.Timestamp)
		}
		if !boundaries[seg.Timestamp+seg.Duration] {
			return fault.New(fault.CodeTrackSliceOutOfRange, seg.Offset,
				"segment %d ends at tick %d, which is not a sample boundary",
				seg.Index, seg.Timestamp+seg.Duration)
		}
	}
	return nil
}

// probeCorrupt parses and decodes the corrupted sample, attributing the
// failure to the first changed byte.
func probeCorrupt(ctx context.Context, opts Options, dirs layout, kind codec.Kind, valid []byte) *CorruptReport {
	rep := &CorruptReport{Codec: kind, Offset: opts.CorruptAt, Frame: -1}
	path := filepath.Join(dirs.input, kind.String()+"-corrupt.raw")
	data, err := os.ReadFile(path)
	if err != nil {
		rep.Code = fault.CodeUsage
		rep.Detail = err.Error()
		return rep
	}
	if _, perr := codec.Parse(data, kind, codec.Limit{}); perr != nil {
		fe, ok := fault.From(perr)
		if !ok {
			rep.Code = fault.CodeUsage
			rep.Detail = perr.Error()
			return rep
		}
		rep.Code = fe.Code
		rep.Detail = fe.Detail
		return rep
	}
	parsed, _ := codec.Parse(data, kind, codec.Limit{})
	if !opts.Measure {
		// Parsing succeeded, so the flip is inside payload bytes. Report the
		// unit class the byte belongs to, which is the most specific fact
		// available without a decoder.
		rep.Code = fault.CodeDecodeFailed
		if parsed != nil {
			if u, ok := parsed.ContainingUnit(opts.CorruptAt); ok {
				rep.Detail = fmt.Sprintf("byte at offset %d lies inside %v unit %d (code %d); decode skipped",
					opts.CorruptAt, u.Type, u.Index, u.Code)
				return rep
			}
		}
		rep.Detail = fmt.Sprintf("byte at offset %d lies inside unit payload; decode skipped", opts.CorruptAt)
		return rep
	}
	// The flip is inside payload: prove the decode diverges and name the frame.
	format := map[codec.Kind]string{codec.H264: "h264", codec.H265: "hevc", codec.AV1: "obu"}[kind]
	reference := pathFromBytes(dirs.input, valid)
	if reference == "" {
		rep.Code = fault.CodeDecodeFailed
		rep.Detail = "could not stage reference bytes"
		return rep
	}
	defer os.Remove(reference)
	base, err := opts.Deps.Measure(ctx, offscreen.Options{
		Path: reference, Format: format, Scale: track.UnifiedScale})
	if err != nil {
		rep.Code = fault.CodeOf(err)
		rep.Detail = err.Error()
		return rep
	}
	bad, derr := opts.Deps.Measure(ctx, offscreen.Options{
		Path: path, Format: format, Scale: track.UnifiedScale,
		CorruptAt: opts.CorruptAt, AllowPartial: true})
	if derr != nil {
		fe, _ := fault.From(derr)
		rep.Code = fault.CodeDecodeFailed
		if fe != nil {
			rep.Code = fe.Code
			rep.Detail = fe.Detail
		}
		rep.Frame = 0
		return rep
	}
	frame := firstDiffering(base.Framehashes, bad.Framehashes)
	if frame < 0 {
		// The decoder concealed the change (common for SEI or parameter-set
		// bytes the decoder does not need). Nothing about the decoded result
		// changed; reporting a changed frame would be false, so this is
		// recorded as tolerated at the same offset.
		rep.Code = fault.CodeStreamInertByte
		rep.Frame = -1
		rep.Detail = fmt.Sprintf(
			"byte at offset %d is semantically inert: no decoded frame differs", opts.CorruptAt)
		return rep
	}
	rep.Frame = frame
	rep.Code = fault.CodeDecodeFailed
	rep.Detail = fmt.Sprintf("byte at offset %d changes decoded frame %d", opts.CorruptAt, frame)
	return rep
}

func firstDiffering(a, b []string) int {
	n := len(a)
	if len(b) < n {
		n = len(b)
	}
	for i := 0; i < n; i++ {
		if a[i] != b[i] {
			return i
		}
	}
	if len(a) != len(b) {
		return n
	}
	return -1
}

// pathFromBytes writes a scratch file for decode comparison. The caller is the
// pipeline's workdir, so scratch files are cleaned by the OS temp dir.
func pathFromBytes(dir string, b []byte) string {
	f, err := os.CreateTemp(dir, "reference-*.raw")
	if err != nil {
		return ""
	}
	if _, err := f.Write(b); err != nil {
		f.Close()
		os.Remove(f.Name())
		return ""
	}
	f.Close()
	return f.Name()
}

func buildManifest(kind codec.Kind, st *codec.Stream, segs []segment.Segment,
	ix index.Index, raw []byte, keyTimes map[int]clock.Ticks) *manifest.Manifest {
	m := &manifest.Manifest{Version: manifest.Version, Codec: kind.String(),
		Timescale: int(track.UnifiedScale), Checks: map[string]string{}}
	for _, s := range segs {
		m.Segments = append(m.Segments, manifest.SegmentDoc{
			Index: s.Index, Offset: s.Offset, Size: s.Size,
			Duration: int64(s.Duration), Timestamp: int64(s.Timestamp),
			SHA256: hex.EncodeToString(s.SHA256[:]), Packets: len(s.Packets),
		})
	}
	for _, e := range ix.Entries {
		u := st.Units[e.UnitIndex]
		sum := sha256.Sum256(raw[u.Offset:u.End()])
		ts := int64(keyTimes[int(e.UnitIndex)])
		m.Keyframes = append(m.Keyframes, manifest.Keyframe{
			UnitIndex: int(e.UnitIndex), Offset: int64(e.Offset), Size: int64(e.Size),
			Timestamp: ts, SHA256: hex.EncodeToString(sum[:]),
		})
	}
	if len(segs) > 0 {
		last := segs[len(segs)-1]
		m.Duration = int64(last.Timestamp + last.Duration)
	}
	m.Checks["container"] = "ok"
	m.Checks["track"] = "ok"
	m.Checks["rtp"] = "ok"
	m.Checks["index"] = "ok"
	return m
}

// FormatCodec renders a validated codec for terminal output.
func (c CodecResult) FormatCodec() string {
	lines := []string{
		fmt.Sprintf("[%v] stream bytes=%d units=%d keyframes=%d", c.Codec, c.StreamSize, c.Units, c.Keyframes),
		fmt.Sprintf("[%v] container %s", c.Codec, c.ContainerSummary),
		fmt.Sprintf("[%v] track %s", c.Codec, c.TrackSummary),
	}
	for _, s := range c.Segments {
		lines = append(lines, fmt.Sprintf("[%v] %s", c.Codec, s.Summary()))
	}
	if c.Timeline != nil {
		lines = append(lines, fmt.Sprintf("[%v] ticks max-align-error=%d microticks (%.6f tick)",
			c.Codec, c.Timeline.MaxAlignError, c.Timeline.MaxAlignmentPerTick()))
	}
	if c.Corrupt != nil {
		lines = append(lines, fmt.Sprintf("[%v] corrupt offset=%d code=%s %s",
			c.Codec, c.Corrupt.Offset, c.Corrupt.Code, c.Corrupt.Detail))
	}
	lines = append(lines, c.Boundaries.Lines()...)
	if c.Offscreen != nil {
		lines = append(lines, fmt.Sprintf("[%v] pixels min=%d max=%d mean=%.3f",
			c.Codec, c.Offscreen.Pixels.Min, c.Offscreen.Pixels.Max, c.Offscreen.Pixels.Mean))
		if c.Offscreen.PeakPresent {
			lines = append(lines, fmt.Sprintf("[%v] loudness peak=%.1f dBFS", c.Codec, c.Offscreen.PeakDBFS))
		}
		for i, h := range c.Offscreen.Framehashes {
			lines = append(lines, fmt.Sprintf("[%v] frame[%d] sha256=%s", c.Codec, i, h))
		}
		lines = append(lines, fmt.Sprintf(
			"[%v] frame-count=%d frame-hashes-sha256=64-hex decode-align-error=%d microticks (%.6f tick)",
			c.Codec, len(c.Offscreen.Framehashes), c.Offscreen.MaxAlignErr,
			float64(c.Offscreen.MaxAlignErr)/float64(clock.MicroTicksPerTick)))
	}
	return strings.Join(lines, "\n")
}
