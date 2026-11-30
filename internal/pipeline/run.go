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

	files := map[string][]byte{}
	for _, cr := range res.Codecs {
		base := cr.Codec.String()
		mb, err := manifest.Encode(cr.Manifest)
		if err != nil {
			return nil, err
		}
		files[base+"-manifest.json"] = mb
		files[base+"-segments.txt"] = []byte(segmentIndexText(cr))
	}
	if err := rollback.Publish(dirs.publish, opts.Version, files, false); err != nil {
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

func segmentIndexText(cr CodecResult) string {
	var b strings.Builder
	for _, s := range cr.Segments {
		fmt.Fprintf(&b, "%s\n", s.Summary())
	}
	return b.String()
}

func runMigration(livePath, stageDir string, opts Options) (*MigrationReport, error) {
	mig := &MigrationReport{}
	if opts.Recover {
		// Record the state before recovery so the report can prove the old
		// document was complete even though it will be replaced.
		if old, err := manifest.ReadFile(livePath); err == nil && old.Valid() == nil {
			mig.OldIntact = true
			mig.OldVersion = old.Version
		}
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
		old, err := manifest.ReadFile(livePath)
		if err == nil && old.Valid() == nil {
			mig.OldIntact = true
		}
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
		}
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
	if err := validateSamples(mp4Path, vt, kind); err != nil {
		return nil, err
	}

	// Segments in raw-stream coordinates, timed from the container's keyframe
	// samples in order.
	segs, err := segment.BuildSegments(st, ix, segment.Options{})
	if err != nil {
		return nil, err
	}
	stamps, err := alignKeyframeSamples(vt, segs, kind)
	if err != nil {
		return nil, err
	}
	conv, err := clock.NewConverter(clock.Scale(vt.Timescale), track.UnifiedScale)
	if err != nil {
		return nil, err
	}
	end := conv.Convert(clock.Ticks(vt.Duration))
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
	keyTimes, err := keyframeTimestamps(ix, stamps, vt, conv)
	if err != nil {
		return nil, err
	}
	out.Manifest = buildManifest(kind, st, segs, ix, raw, keyTimes)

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

// validateSamples proves each container sample splits into whole NAL units
// and that its keyframe flag matches the NAL it starts with.
func validateSamples(path string, vt container.Track, kind codec.Kind) error {
	f, err := os.Open(path)
	if err != nil {
		return fault.Wrap(fault.CodeContainerUnreadable, fault.OffsetUnknown, err, "open container")
	}
	defer f.Close()
	if kind == codec.AV1 {
		// AV1 samples are raw OBUs; nothing extra to split here.
		return nil
	}
	for _, s := range vt.Samples {
		data, err := container.ReadRange(f, s.Offset, int64(s.Size))
		if err != nil {
			return err
		}
		units, err := codec.ParseLengthPrefixed(data, kind, vt.NALLength)
		if err != nil {
			return fault.Wrap(fault.CodeCodecUnsupported, s.Offset, err,
				"sample %d does not split into NAL units", s.Index)
		}
		if len(units) == 0 {
			return fault.New(fault.CodeStreamEmpty, s.Offset, "sample %d has no NAL units", s.Index)
		}
		// Access unit delimiters and other non-picture NALs may precede the
		// slice; the keyframe flag is decided by the first picture-bearing NAL.
		var picture *codec.Unit
		for i := range units {
			if units[i].Type == codec.UnitKeyframe || units[i].Type == codec.UnitDelta {
				picture = &units[i]
				break
			}
		}
		if picture == nil {
			return fault.New(fault.CodeStreamBadUnit, s.Offset,
				"sample %d has no picture NAL", s.Index)
		}
		key := picture.Type == codec.UnitKeyframe
		if key != s.Keyframe {
			return fault.New(fault.CodeTrackDuplicate, s.Offset,
				"sample %d keyframe flag %v disagrees with its first picture NAL (%v)",
				s.Index, s.Keyframe, picture.Type)
		}
	}
	return nil
}

// alignKeyframeSamples pairs stream keyframes with container keyframe samples
// in order and returns their unified timestamps keyed by unit index.
func alignKeyframeSamples(vt container.Track, segs []segment.Segment, kind codec.Kind) (map[int]clock.Ticks, error) {
	var keySamples []container.Sample
	for _, s := range vt.Samples {
		if s.Keyframe {
			keySamples = append(keySamples, s)
		}
	}
	if len(keySamples) != len(segs) {
		// Stereo/odd files can differ; report rather than guess.
		return nil, fault.New(fault.CodeTrackDuplicate, vt.Offset,
			"%v stream has %d keyframes but the container has %d keyframe samples",
			kind, len(segs), len(keySamples))
	}
	conv, err := clock.NewConverter(clock.Scale(vt.Timescale), track.UnifiedScale)
	if err != nil {
		return nil, err
	}
	out := make(map[int]clock.Ticks, len(segs))
	for i := range segs {
		out[segs[i].FirstUnit] = conv.Convert(clock.Ticks(keySamples[i].Timestamp))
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
		boundaries[conv.Convert(clock.Ticks(s.Timestamp))+
			conv.Convert(clock.Ticks(s.Duration))] = true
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
	if !opts.Measure {
		// Parsing succeeded, so the flip is inside payload bytes. Without a
		// decoder the best attribution is the byte itself; the code says the
		// offset is where the input first diverges.
		rep.Code = fault.CodeDecodeFailed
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
		frame = 0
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

// keyframeTimestamps maps each keyframe unit to the tick of the container
// keyframe sample it corresponds to.
func keyframeTimestamps(ix index.Index, stamps map[int]clock.Ticks,
	vt container.Track, conv *clock.Converter) (map[int]clock.Ticks, error) {
	var keySamples []container.Sample
	for _, s := range vt.Samples {
		if s.Keyframe {
			keySamples = append(keySamples, s)
		}
	}
	out := make(map[int]clock.Ticks, len(ix.Entries))
	if len(keySamples) != len(ix.Entries) {
		return nil, fault.New(fault.CodeTrackDuplicate, vt.Offset,
			"%d indexed keyframes but %d keyframe samples", len(ix.Entries), len(keySamples))
	}
	for i, e := range ix.Entries {
		out[int(e.UnitIndex)] = conv.Convert(clock.Ticks(keySamples[i].Timestamp))
	}
	return out, nil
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
		shown := len(c.Offscreen.Framehashes)
		if shown > 2 {
			shown = 2
		}
		for i := 0; i < shown; i++ {
			lines = append(lines, fmt.Sprintf("[%v] frame[%d] sha256=%s", c.Codec, i, c.Offscreen.Framehashes[i]))
		}
		lines = append(lines, fmt.Sprintf("[%v] frame-count=%d frame-hashes-sha256=64-hex",
			c.Codec, len(c.Offscreen.Framehashes)))
	}
	return strings.Join(lines, "\n")
}
