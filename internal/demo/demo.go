// Package demo wires the mediasync subsystems into one reproducible run:
// generate a seeded asset set, scan it, verify the keyframe index, bind cues
// and audio to a track graph, render offscreen statistics, and publish every
// stage through the idempotent store.
package demo

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"

	"mediasync/internal/audio"
	"mediasync/internal/bitstream"
	"mediasync/internal/fault"
	"mediasync/internal/fixture"
	"mediasync/internal/index"
	"mediasync/internal/pipeline"
	"mediasync/internal/recover"
	"mediasync/internal/render"
	"mediasync/internal/store"
	"mediasync/internal/subtitle"
)

// Stage keys, in publish order.
const (
	StageScan     = "bitstream-scan"
	StageIndex    = "keyframe-index"
	StageSubtitle = "subtitle-bind"
	StageAudio    = "pcm-stats"
	StageRender   = "frame-render"
	StageReport   = "report"
	StageManifest = "artifact-manifest"
)

// StageKeys is the full candidate list used by recovery replay.
var StageKeys = []string{StageScan, StageIndex, StageSubtitle, StageAudio, StageRender, StageReport, StageManifest}

// Options configures a demo run.
type Options struct {
	Seed       int64
	Work       string
	Corrupt    []string
	CrashAfter string
	// Regenerate forces fresh fixtures even if the work directory has them.
	Regenerate bool
	// ToleranceTicks is the allowed alignment error; zero uses 1.
	ToleranceTicks int64
}

// WorkDirNames are the subdirectories a run creates under --work.
const (
	InputDir    = "input"
	ArtifactDir = "out"
	Tolerance   = 1
)

// Summary is the machine-readable outcome printed by the command.
type Summary struct {
	Task                  string         `json:"task"`
	Seed                  int64          `json:"seed"`
	Corruptions           []string       `json:"corruptions"`
	Frames                int            `json:"frames"`
	Keyframes             int            `json:"keyframes"`
	KeyframeIntervalTicks int64          `json:"keyframe_interval_ticks"`
	KeyframeByteSpread    int64          `json:"keyframe_byte_spread"`
	ScannedBytes          int64          `json:"scanned_bytes"`
	DamagedFrom           int64          `json:"damaged_from"`
	SHA256                string         `json:"sha256"`
	PixelMean             float64        `json:"pixel_mean"`
	PixelMin              float64        `json:"pixel_min"`
	PixelMax              float64        `json:"pixel_max"`
	PeakDBFS              float64        `json:"peak_dbfs"`
	RMSDBFS               float64        `json:"rms_dbfs"`
	AlignmentError        int64          `json:"alignment_error_ticks"`
	DialogueFrames        int            `json:"dialogue_packets"`
	RTPMaxGap             int64          `json:"rtp_max_gap_ticks"`
	Errors                int            `json:"errors"`
	Warnings              int            `json:"warnings"`
	Faults                []fault.Fault  `json:"faults"`
	Store                 store.Stats    `json:"store"`
	Recovery              recover.Report `json:"recovery"`
	Reused                int            `json:"reused"`
	Republished           int            `json:"republished"`
	Unrecorded            int            `json:"unrecorded"`
	OutputDir             string         `json:"output_dir"`
	ExitKind              string         `json:"exit_kind"`
}

// Run executes the demo and returns its summary. The returned exit code is
// 0 for success, 2 when the asset has defects, and 3 when persistence or
// recovery state is inconsistent.
func Run(ctx context.Context, opts Options) (Summary, int) {
	if opts.ToleranceTicks <= 0 {
		opts.ToleranceTicks = Tolerance
	}
	sum := Summary{Seed: opts.Seed, Corruptions: opts.Corrupt}
	outDir := filepath.Join(opts.Work, ArtifactDir)
	fail := func(code int) (Summary, int) {
		sum.ExitKind = exitKind(code)
		return sum, code
	}

	spec := fixture.DefaultSpec(opts.Seed)
	inputDir := filepath.Join(opts.Work, InputDir)
	if opts.Regenerate || !fixturesPresent(inputDir) {
		if _, err := fixture.Generate(inputDir, spec); err != nil {
			sum.Store.Unrecorded++
			sum.Errors++
			sum.Faults = append(sum.Faults, fault.Fault{Stage: "fixture", Kind: fault.KindStageStopped, Detail: err.Error()})
			return fail(3)
		}
	}
	manifest, err := fixture.ReadManifest(inputDir)
	if err != nil {
		sum.Errors++
		sum.Faults = append(sum.Faults, fault.Fault{Stage: "fixture", Kind: fault.KindArtifactMismatch, Detail: err.Error()})
		return fail(3)
	}
	if len(opts.Corrupt) > 0 {
		applied, err := fixture.Corrupt(inputDir, opts.Corrupt)
		if err != nil {
			sum.Errors++
			sum.Faults = append(sum.Faults, fault.Fault{Stage: "fixture", Kind: fault.KindStageStopped, Detail: err.Error()})
			return fail(3)
		}
		sum.Corruptions = applied
	}
	sum.Task = taskKey(opts.Seed, sum.Corruptions)

	st, err := store.Open(outDir, sum.Task)
	if err != nil {
		sum.Errors++
		sum.Faults = append(sum.Faults, fault.Fault{Stage: "store", Kind: fault.KindStageStopped, Detail: err.Error()})
		return fail(3)
	}
	sum.OutputDir = outDir
	if opts.CrashAfter != "" {
		st.SetCrashAtPublish(crashPublishIndex(opts.CrashAfter))
	}

	// Recovery replay first: classify every candidate stage.
	replay, replayErr := recover.Replay(st, StageKeys)
	sum.Recovery = replay
	if replayErr != nil {
		for _, f := range replay.Faults.Faults {
			sum.Faults = append(sum.Faults, f)
		}
		sum.Errors = replay.Errors()
		sum.SHA256 = ""
		return fail(3)
	}
	if rep := st.ValidateArtifacts(); rep.HasErrors() {
		for _, f := range rep.Faults {
			sum.Faults = append(sum.Faults, f)
		}
		sum.Errors = rep.Errors()
		return fail(3)
	}

	return execute(ctx, opts, manifest, spec, inputDir, st, sum)
}

// execute runs the pipeline and assembles the summary.
func execute(ctx context.Context, opts Options, manifest fixture.Manifest, spec fixture.Spec,
	inputDir string, st *store.Store, sum Summary) (Summary, int) {
	var collected fault.Report
	collect := func(r fault.Report) {
		for _, f := range r.Faults {
			if f.Severity == 0 {
				f.Severity = fault.SevError
			}
			collected.Faults = append(collected.Faults, f)
		}
	}
	fail := func(detail string) (Summary, int) {
		sum.Errors++
		sum.Faults = append(sum.Faults, fault.Fault{Stage: "fixture", Kind: fault.KindArtifactMismatch, Detail: detail})
		sum.ExitKind = exitKind(3)
		return sum, 3
	}
	readInput := func(name string) ([]byte, error) {
		return os.ReadFile(filepath.Join(inputDir, name))
	}
	video, err := readInput(fixture.VideoFile)
	if err != nil {
		return fail(err.Error())
	}
	idxBytes, err := readInput(fixture.IndexFile)
	if err != nil {
		return fail(err.Error())
	}
	srtBytes, err := readInput(fixture.SubtitleFile)
	if err != nil {
		return fail(err.Error())
	}
	pcmBytes, err := readInput(fixture.PCMFile)
	if err != nil {
		return fail(err.Error())
	}
	rtpBytes, err := readInput(fixture.RTPFile)
	if err != nil {
		return fail(err.Error())
	}
	mp4Bytes, err := readInput(fixture.MP4File)
	if err != nil {
		return fail(err.Error())
	}

	scan, _ := bitstream.Scan(spec.Codec, video, manifest.VideoBytes)
	sum.Frames = scan.Frames
	sum.Keyframes = scan.Keyframes
	sum.ScannedBytes = scan.Scanned
	sum.DamagedFrom = scan.DamagedFrom
	sum.SHA256 = sha256Hex(video)

	idx, _ := index.Parse(bytesReader(idxBytes), fixture.VideoTicksPerSecond)
	indexRep := index.Check(idx, scan, 0, 0)

	doc, _ := subtitle.ParseSRT(bytesReader(srtBytes), fixture.TrackSubtitle)
	graph := buildGraph(manifest)
	subRep := doc.Bind(graph)

	pcmFormat := audio.Format{SampleRate: manifest.SampleRate, Channels: manifest.Channels, BitsPerSample: manifest.BitsPerSample}
	pcmStats, pcmRep := audio.Analyze(pcmBytes, pcmFormat)
	sum.PeakDBFS = pcmStats.PeakDBFS
	sum.RMSDBFS = pcmStats.RMSDBFS

	rtpRep := checkDialogue(rtpBytes, manifest, &sum)

	renderStats, hashes, renderRep := render.Render(scan, video, manifest.Width, manifest.Height)
	sum.PixelMean = renderStats.MeanLuma
	sum.PixelMin = renderStats.MinLuma
	sum.PixelMax = renderStats.MaxLuma

	anchorRep, alignErr := checkAlignment(graph, manifest, doc, pcmStats, pcmFormat, opts.ToleranceTicks)
	sum.AlignmentError = alignErr
	sum.KeyframeIntervalTicks = medianKeyframePTS(idx)
	sum.KeyframeByteSpread = intervalDeviation(scan)

	container, mp4Rep := probeMP4(mp4Bytes)
	_ = container

	// Stage artifacts.
	scanArtifact := jsonArtifact(map[string]any{
		"codec": string(spec.Codec), "frames": scan.Frames, "keyframes": scan.Keyframes,
		"scanned_bytes": scan.Scanned, "damaged_from": scan.DamagedFrom,
		"faults": scan.Faults.Sorted(),
	})
	indexArtifact := jsonArtifact(map[string]any{
		"entries": len(idx.Entries), "faults": indexRep.Sorted(),
	})
	subArtifact := jsonArtifact(map[string]any{
		"cues": len(doc.Cues), "faults": subRep.Sorted(),
	})
	audioArtifact := jsonArtifact(map[string]any{
		"frames": pcmStats.Frames, "peak": pcmStats.Peak, "max_abs": pcmStats.MaxAbs,
		"peak_dbfs": pcmStats.PeakDBFS, "rms_dbfs": pcmStats.RMSDBFS,
		"alignment_faults": append(pcmRep.Sorted(), anchorRep.Sorted()...),
	})
	renderArtifact := jsonArtifact(map[string]any{
		"stats": renderStats, "frames": hashes, "sequence_sha256": render.SequenceHash(hashes),
	})

	stages := []pipeline.Stage{
		{Key: StageScan, Track: fixture.TrackVideo, Produce: scanArtifact},
		{Key: StageIndex, Track: fixture.TrackVideo, Produce: indexArtifact},
		{Key: StageSubtitle, Track: fixture.TrackSubtitle, Produce: subArtifact},
		{Key: StageAudio, Track: fixture.TrackAudio, Produce: audioArtifact},
		{Key: StageRender, Track: fixture.TrackVideo, Produce: renderArtifact},
	}
	run := pipeline.Run(ctx, graph, st, stages, pipeline.Options{ContinueOnError: true})
	crashInjected := false
	stateIssue := false
	for _, s := range run.Stages {
		collect(s.Faults)
		if s.Err == "" {
			continue
		}
		switch {
		case errors.Is(s.ErrReal, store.ErrCrash):
			// A simulated exit is not an asset defect: stop with the
			// state-inconsistent status and let the rerun recover.
			crashInjected = true
		case isStateError(s.ErrReal):
			stateIssue = true
			sum.Faults = append(sum.Faults, fault.Fault{Stage: s.Key, Kind: fault.KindStageStopped, Detail: s.Err})
		default:
			sum.Faults = append(sum.Faults, fault.Fault{Stage: s.Key, Kind: fault.KindStageStopped, Detail: s.Err})
		}
	}
	if crashInjected || stateIssue {
		sum.Store = st.Stats()
		sum.Faults = collected.Sorted()
		sum.Errors = collected.Errors()
		sum.Warnings = collected.Warnings()
		sum.Unrecorded = sum.Store.Unrecorded
		sum.ExitKind = exitKind(3)
		return sum, 3
	}
	collect(run.Faults)
	collect(scan.Faults)
	collect(indexRep)
	collect(subRep)
	collect(pcmRep)
	collect(renderRep)
	collect(rtpRep)
	collect(anchorRep)
	collect(mp4Rep)

	// Publish the aggregate report last so it covers every other stage.
	reportArtifact := jsonArtifact(map[string]any{
		"seed": opts.Seed, "frames": scan.Frames, "keyframes": scan.Keyframes,
		"faults": collected.Sorted(), "alignment_error_ticks": alignErr,
	})
	if content, err := reportArtifact(context.Background()); err == nil {
		if _, _, err := st.Publish(StageReport, content); err != nil {
			collect(fault.Report{Faults: []fault.Fault{{Stage: StageReport, Kind: fault.KindStageStopped, Detail: err.Error()}}})
		}
	}

	// Manifest artifact. It excludes itself so its hash is stable across runs.
	if _, _, err := st.Publish(StageManifest, st.ManifestExcluding(StageManifest)); err != nil {
		collect(fault.Report{Faults: []fault.Fault{{Stage: "manifest", Kind: fault.KindStageStopped, Detail: err.Error()}}})
	}

	sum.Store = st.Stats()
	sum.Faults = collected.Sorted()
	sum.Errors = collected.Errors()
	sum.Warnings = collected.Warnings()

	published := map[string]bool{}
	for _, r := range run.Stages {
		if r.Action == store.ActionPublished {
			published[r.Key] = true
		}
	}
	counts := recover.Counts(sum.Recovery, published)
	sum.Reused = counts.Reused
	sum.Republished = counts.Republished
	sum.Unrecorded = sum.Store.Unrecorded

	code := 0
	if sum.Errors > 0 {
		code = 2
	}
	if sum.Store.Duplicates > 0 || sum.Republished > 0 {
		code = 3
	}
	sum.ExitKind = exitKind(code)
	return sum, code
}

func jsonArtifact(v any) func(context.Context) ([]byte, error) {
	return func(context.Context) ([]byte, error) {
		b, err := json.MarshalIndent(v, "", "  ")
		if err != nil {
			return nil, err
		}
		return append(b, '\n'), nil
	}
}

// isStateError reports whether a stage failure is a persistence problem rather
// than a media defect.
func isStateError(err error) bool {
	return errors.Is(err, store.ErrPublishConflict) || errors.Is(err, store.ErrArtifactMismatch) ||
		errors.Is(err, store.ErrCorruptJournal) || errors.Is(err, store.ErrCorruptJournal)
}

func exitKind(code int) string {
	switch code {
	case 0:
		return "ok"
	case 2:
		return "asset-errors"
	default:
		return "state-inconsistent"
	}
}

func taskKey(seed int64, corruptions []string) string {
	key := fmt.Sprintf("seed-%d", seed)
	cs := append([]string(nil), corruptions...)
	sort.Strings(cs)
	for _, c := range cs {
		key += "-" + c
	}
	return key
}

// crashPublishIndex maps the --crash value to a publish ordinal.
func crashPublishIndex(after string) int {
	switch after {
	case "after-artifact":
		return 2 // the first stage publishes, the second dies after its artifact
	default:
		return 0
	}
}

func fixturesPresent(dir string) bool {
	_, err := os.Stat(filepath.Join(dir, fixture.ManifestFile))
	return err == nil
}

func sha256Hex(b []byte) string {
	return fmt.Sprintf("%x", sha256sum(b))
}
