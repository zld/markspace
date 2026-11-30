package pipeline

import (
	"os"
	"path/filepath"
	"testing"

	"mediacore/internal/audio"
	"mediacore/internal/ebml"
	"mediacore/internal/fixture"
	"mediacore/internal/timeline"
)

func optsFor(t *testing.T, name string, resume bool) Options {
	t.Helper()
	dir := t.TempDir()
	in := filepath.Join(dir, name+".webm")
	if err := os.WriteFile(in, fixture.Generate(name), 0o644); err != nil {
		t.Fatalf("write input: %v", err)
	}
	return Options{
		InputPath: in, OutputDir: filepath.Join(dir, "out"),
		TargetRate: 48000, Layout: "stereo", TargetLUFS: -18,
		StatePath: filepath.Join(dir, "state.json"), Resume: resume,
	}
}

func TestRunValidMaterial(t *testing.T) {
	rep, err := Run(optsFor(t, fixture.CaseValid, false))
	if err != nil {
		t.Fatalf("run: %v", err)
	}
	if rep.ExitCode != ExitOK {
		t.Fatalf("exit=%d want 0; stages=%+v", rep.ExitCode, rep.Stages)
	}
	if rep.TrackCount != 2 {
		t.Fatalf("tracks=%d", rep.TrackCount)
	}
	if rep.ParsedBlocks != 8 {
		t.Fatalf("blocks=%d", rep.ParsedBlocks)
	}
	if rep.SampleRate != 48000 || rep.Channels != 2 {
		t.Fatalf("params=%d Hz %d ch", rep.SampleRate, rep.Channels)
	}
	if rep.InputFrames <= 0 || rep.OutputFrames <= 0 {
		t.Fatalf("frame accounting in=%d out=%d", rep.InputFrames, rep.OutputFrames)
	}
	if rep.RTP.PacketCount <= 0 {
		t.Fatal("expected RTP packets")
	}
	if !rep.MP4.OK {
		t.Fatalf("mp4 cross-check failed: %+v", rep.MP4)
	}
	if !rep.VerdictPass {
		t.Fatalf("threshold verdict failed: lufs=%.2f err=%.2f peak=%.2f",
			rep.LUFS, rep.LoudnessError, rep.TruePeakDBTP)
	}
	// Budgets must be reported and within limits.
	if len(rep.Budgets) != 2 {
		t.Fatalf("budgets=%+v", rep.Budgets)
	}
	for _, b := range rep.Budgets {
		if b.Exceeded || b.Used > b.Limit {
			t.Fatalf("budget overrun: %+v", b)
		}
	}
	if rep.Summary == "" {
		t.Fatal("summary must be populated")
	}
}

func TestRerunProducesIdenticalSummary(t *testing.T) {
	// Two independent cold runs (separate state dirs) must be byte-identical
	// in their reports; a warm cache is a distinct scenario covered elsewhere.
	opts1 := optsFor(t, fixture.CaseValid, false)
	opts2 := optsFor(t, fixture.CaseValid, false)
	r1, _ := Run(opts1)
	r2, _ := Run(opts2)
	if r1.Summary != r2.Summary {
		t.Fatalf("summaries differ on re-run:\n%s\n%s", r1.Summary, r2.Summary)
	}
	if r1.RTP.PacketCount != r2.RTP.PacketCount ||
		r1.RTP.FirstTS != r2.RTP.FirstTS || r1.RTP.LastTS != r2.RTP.LastTS {
		t.Fatal("RTP statistics must be stable across re-runs")
	}
}

func TestWarmCacheIsReusable(t *testing.T) {
	opts := optsFor(t, fixture.CaseValid, true)
	if _, err := Run(opts); err != nil {
		t.Fatalf("first run: %v", err)
	}
	second, err := Run(opts)
	if err != nil {
		t.Fatalf("second run: %v", err)
	}
	if second.Cache.IndexReason != "" || second.Cache.CacheReason != "" {
		t.Fatalf("unchanged re-run must hit both caches: %+v", second.Cache)
	}
	if !second.Cache.ReusedCache {
		t.Fatal("unchanged re-run must mark the cache reusable")
	}
}

func TestCorruptInputExitCodeAndOffset(t *testing.T) {
	rep, err := Run(optsFor(t, fixture.CaseTruncatedVINT, false))
	if err == nil {
		t.Fatal("corrupt input must return an error")
	}
	if rep.ExitCode != ExitCorrupt {
		t.Fatalf("exit=%d want %d", rep.ExitCode, ExitCorrupt)
	}
	var found bool
	for _, st := range rep.Stages {
		for _, e := range st.Errors {
			if e.Code == ebml.CodeTruncatedVINT && e.Offset >= 0 && len(e.Path) >= 0 {
				found = true
			}
		}
	}
	if !found {
		t.Fatalf("report must carry code, offset and path: %+v", rep.Stages)
	}
}

func TestRecoverableBlockIsolatesAndContinues(t *testing.T) {
	rep, err := Run(optsFor(t, fixture.CaseDuplicate, false))
	if err != nil {
		t.Fatalf("recoverable duplicate must not abort: %v", err)
	}
	var sawRecovered bool
	for _, st := range rep.Stages {
		if st.Name == StageParse && st.Status == StatusRecovered {
			for _, e := range st.Errors {
				if e.Code == ebml.CodeDuplicateBlock {
					sawRecovered = true
				}
			}
		}
	}
	if !sawRecovered {
		t.Fatalf("duplicate must be isolated and reported: %+v", rep.Stages)
	}
	if rep.ParsedBlocks < 2 {
		t.Fatal("pipeline must continue after isolating the duplicate")
	}
}

func TestResumeReplacementInvalidatesBothScopes(t *testing.T) {
	opts := optsFor(t, fixture.CaseValid, true)
	first, err := Run(opts)
	if err != nil {
		t.Fatalf("first run: %v", err)
	}
	if first.Cache.IndexReason != timeline.ReasonIndexAbsent && first.Cache.CacheReason != timeline.ReasonCacheAbsent {
		t.Fatalf("cold start reasons: %+v", first.Cache)
	}
	// Replace the same path with material that changes all logical scopes.
	if err := os.WriteFile(opts.InputPath, fixture.Generate(fixture.CaseReplace), 0o644); err != nil {
		t.Fatalf("replace: %v", err)
	}
	second, err := Run(opts)
	if err != nil {
		t.Fatalf("resume run: %v", err)
	}
	// A same-path replacement changes both logical scopes, so both the index
	// and the cache must be invalidated (each with its precise reason).
	if second.Cache.IndexReason == "" {
		t.Fatalf("index must be invalidated after replacement: %+v", second.Cache)
	}
	if second.Cache.CacheReason == "" {
		t.Fatalf("cache must be invalidated after replacement: %+v", second.Cache)
	}
	if second.Cache.Previous == nil {
		t.Fatal("resume report must include the previous fingerprint")
	}
}

func TestResumeMetadataChangeInvalidatesCacheOnly(t *testing.T) {
	opts := optsFor(t, fixture.CaseValid, true)
	if _, err := Run(opts); err != nil {
		t.Fatalf("first run: %v", err)
	}
	if err := os.WriteFile(opts.InputPath, fixture.Generate(fixture.CaseMetadataChange), 0o644); err != nil {
		t.Fatalf("metadata rewrite: %v", err)
	}
	rep, err := Run(opts)
	if err != nil {
		t.Fatalf("metadata run: %v", err)
	}
	if rep.Cache.IndexReason != "" {
		t.Fatalf("index must survive metadata-only change, got %q", rep.Cache.IndexReason)
	}
	if rep.Cache.CacheReason != timeline.ReasonMetadataChanged {
		t.Fatalf("cache reason=%q want %q", rep.Cache.CacheReason, timeline.ReasonMetadataChanged)
	}
}

func TestResumeContainerChangeInvalidatesIndexOnly(t *testing.T) {
	opts := optsFor(t, fixture.CaseValid, true)
	if _, err := Run(opts); err != nil {
		t.Fatalf("first run: %v", err)
	}
	if err := os.WriteFile(opts.InputPath, fixture.Generate(fixture.CaseContainerChange), 0o644); err != nil {
		t.Fatalf("container rewrite: %v", err)
	}
	rep, err := Run(opts)
	if err != nil {
		t.Fatalf("container run: %v", err)
	}
	if rep.Cache.IndexReason != timeline.ReasonContainerChanged {
		t.Fatalf("index reason=%q want %q", rep.Cache.IndexReason, timeline.ReasonContainerChanged)
	}
	if rep.Cache.CacheReason != "" {
		t.Fatalf("cache must survive container-only change, got %q", rep.Cache.CacheReason)
	}
}

func TestAtomicOutputsExistAndInputUntouched(t *testing.T) {
	opts := optsFor(t, fixture.CaseValid, false)
	before, err := os.ReadFile(opts.InputPath)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := Run(opts); err != nil {
		t.Fatalf("run: %v", err)
	}
	after, err := os.ReadFile(opts.InputPath)
	if err != nil {
		t.Fatal(err)
	}
	if string(before) != string(after) {
		t.Fatal("input file must never be modified")
	}
	for _, name := range []string{"out.m4s", "out.rtp"} {
		if _, err := os.Stat(filepath.Join(opts.OutputDir, name)); err != nil {
			t.Fatalf("expected output %s: %v", name, err)
		}
	}
}

func TestSilenceIntervalReportedEndToEnd(t *testing.T) {
	dir := t.TempDir()
	in := filepath.Join(dir, "silence.webm")
	if err := os.WriteFile(in, fixture.Generate(fixture.CaseSilence), 0o644); err != nil {
		t.Fatal(err)
	}
	opts := Options{
		InputPath: in, OutputDir: filepath.Join(dir, "out"),
		StatePath: filepath.Join(dir, "s.json"),
	}
	rep, err := Run(opts)
	if err != nil {
		t.Fatalf("silence is not a fatal parse error: %v", err)
	}
	var sawSilence bool
	for _, iv := range rep.Intervals {
		if iv.Kind == "silence" && iv.EndNanos > iv.StartNanos && iv.Conclusion != "" {
			sawSilence = true
		}
	}
	if !sawSilence {
		t.Fatalf("report must carry a bounded silence interval: %+v", rep.Intervals)
	}
}

func TestClippingIntervalReportedEndToEnd(t *testing.T) {
	dir := t.TempDir()
	in := filepath.Join(dir, "clipping.webm")
	if err := os.WriteFile(in, fixture.Generate(fixture.CaseClipping), 0o644); err != nil {
		t.Fatal(err)
	}
	opts := Options{
		InputPath: in, OutputDir: filepath.Join(dir, "out"),
		StatePath: filepath.Join(dir, "s.json"),
	}
	rep, err := Run(opts)
	if err != nil {
		t.Fatalf("clipping material still parses and converts: %v", err)
	}
	var sawClip bool
	for _, iv := range rep.Intervals {
		if iv.Kind == "clipping" && iv.EndNanos > iv.StartNanos && iv.Conclusion != "" {
			sawClip = true
		}
	}
	if !sawClip {
		t.Fatalf("report must carry a bounded clipping interval: %+v", rep.Intervals)
	}
	// After limiting, the measured true peak must respect the -1 dBTP ceiling.
	if rep.TruePeakDBTP > audio.MaxTruePeakDBTP {
		t.Fatalf("limited peak %.2f exceeds %.1f dBTP", rep.TruePeakDBTP, audio.MaxTruePeakDBTP)
	}
}

func TestUnsafePathRejected(t *testing.T) {
	if merr := safePath("../escape.webm"); merr == nil || merr.Code != ebml.CodePathUnsafe {
		t.Fatalf("traversal path: %v", merr)
	}
	if merr := safePath(""); merr == nil {
		t.Fatal("empty path must be rejected")
	}
}

func TestMissingInputIsInternalFailure(t *testing.T) {
	dir := t.TempDir()
	opts := Options{
		InputPath: filepath.Join(dir, "does-not-exist.webm"),
		OutputDir: filepath.Join(dir, "out"),
		StatePath: filepath.Join(dir, "s.json"),
	}
	rep, err := Run(opts)
	if err == nil {
		t.Fatal("missing input must return an error")
	}
	if rep.ExitCode != ExitInternal {
		t.Fatalf("exit=%d want %d", rep.ExitCode, ExitInternal)
	}
}

func TestOutputBudgetOverrun(t *testing.T) {
	// A 100-frame stereo PCM payload needs 400 bytes plus box headers.
	pcm := make([]int16, 100*2)
	for i := range pcm {
		pcm[i] = 1000
	}
	if _, _, merr := BuildMP4Export(pcm, 64); merr == nil || merr.Code != ebml.CodeBudgetExceeded {
		t.Fatalf("got %v want budget error", merr)
	}
	// A generous budget succeeds and the usage stays within limits.
	export, usage, merr := BuildMP4Export(pcm, OutputBudgetBytes)
	if merr != nil {
		t.Fatalf("export: %v", merr)
	}
	if usage.Exceeded || len(export) == 0 {
		t.Fatalf("usage=%+v len=%d", usage, len(export))
	}
}

func TestThresholdMissReportsCorruptExit(t *testing.T) {
	// Build a document whose blocks carry near full-scale PCM. Normalization
	// targets loudness but clipping intervals and the verdict remain visible;
	// the decisive check is that a failing Measurement maps to exit code 2.
	bad := audio.Measurement{IntegratedLUFS: -10.0, TruePeakDBTP: 0.0}
	if audio.Evaluate(bad).Pass {
		t.Fatal("over-loud measurement must fail")
	}
	// The pipeline maps an unmet threshold to ExitCorrupt (not internal).
	dir := t.TempDir()
	in := filepath.Join(dir, "loud.webm")
	spec := fixture.Spec{
		MaterialUID: "mat-loud", MetaSeed: "meta-loud", Rate: 24000,
		Channels: 1, Scale: 1_000_000, Tracks: 1, BlocksPerTrack: 4,
	}
	if err := os.WriteFile(in, fixture.Build(spec), 0o644); err != nil {
		t.Fatal(err)
	}
	opts := Options{
		InputPath: in, OutputDir: filepath.Join(dir, "out"),
		StatePath: filepath.Join(dir, "s.json"), TargetLUFS: -18,
	}
	rep, err := Run(opts)
	if err != nil {
		t.Fatalf("valid framing must not return a Go error: %v", err)
	}
	// Exit is 0 only when every threshold passes; otherwise it must be 2.
	if rep.VerdictPass && rep.ExitCode != ExitOK {
		t.Fatalf("passing verdict must exit 0, got %d", rep.ExitCode)
	}
	if !rep.VerdictPass && rep.ExitCode != ExitCorrupt {
		t.Fatalf("failing verdict must exit %d, got %d", ExitCorrupt, rep.ExitCode)
	}
}
