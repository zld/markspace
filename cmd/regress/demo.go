package main

import (
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"

	"regress/internal"
	"regress/internal/batch"
	"regress/internal/fixture"
	"regress/internal/manifest"
	fmp4 "regress/internal/mp4"
)

// demoRoles maps the fixture SSRCs to track names and RTP clocks.
func demoRoles(spec fixture.StreamSpec) []role {
	videoRate, _ := core.NewRational(90000, 1)
	audioRate, _ := core.NewRational(int64(spec.AudioRate), 1)
	return []role{
		{Name: "video", SSRC: spec.VideoSSRC, Rate: videoRate},
		{Name: "audio", SSRC: spec.AudioSSRC, Rate: audioRate},
	}
}

// runDemo dispatches one demo case.
func runDemo(args []string, out, errOut io.Writer) error {
	fs := flag.NewFlagSet("demo", flag.ContinueOnError)
	c := fs.String("case", "", "demo case: good, damaged, resume")
	dir := fs.String("out", "", "output directory for fixtures and reports")
	interrupt := fs.Int("interrupt-after", 0, "stop the resume batch after N commits")
	window := fs.Int("window", 64, "reorder window in packets")
	if err := parseFlags(fs, args); err != nil {
		return err
	}
	if *dir == "" {
		return core.NewError(core.CodeParamInvalid, core.PhaseCLI, "--out is required")
	}
	switch *c {
	case "good":
		return demoGood(*dir, out, *window)
	case "damaged":
		return demoDamaged(*dir, out, *window)
	case "resume":
		return demoResume(*dir, out, *interrupt)
	case "":
		return core.NewError(core.CodeParamInvalid, core.PhaseCLI, "--case is required")
	default:
		return core.NewError(core.CodeParamInvalid, core.PhaseCLI,
			"unknown case %q (want good, damaged or resume)", *c)
	}
}

// demoGood generates consistent fixtures, runs the full pipeline and reports
// the round-trip rate, keyframe hit rate, fragment hashes and config summary.
func demoGood(dir string, out io.Writer, window int) error {
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return core.Wrap(core.CodeIO, core.PhaseCLI, err, "create output directory %q", dir)
	}
	spec := fixture.DefaultStream()
	mediaPath, manifestPath, err := fixture.WriteMedia(dir, fixture.DefaultMedia())
	if err != nil {
		return core.Wrap(core.CodeIO, core.PhaseCLI, err, "write media fixtures")
	}
	streamPath, err := fixture.WriteStream(dir, spec)
	if err != nil {
		return core.Wrap(core.CodeIO, core.PhaseCLI, err, "write stream fixture")
	}

	// Media and manifest.
	media, err := readLocal(mediaPath, "media")
	if err != nil {
		return err
	}
	seg, err := fmp4.Parse(media)
	if err != nil {
		return err
	}
	mf, err := manifest.ParseFile(manifestPath)
	if err != nil {
		return err
	}
	report, err := manifest.Compare(mf, seg, manifest.DefaultTolerance())
	if err != nil {
		return err
	}
	spans := fragmentSpans(media, seg)
	rt, rtProblems := roundTripRate(seg, spans)

	// Stream pipeline.
	an, err := analyzeStream(streamPath, demoRoles(spec), window)
	if err != nil {
		return err
	}
	if an.Timeline == nil {
		return core.NewError(core.CodeRTCPUnassociated, core.PhaseTimeline, "stream produced no timeline")
	}

	// Config derivation from the manifest.
	profile, err := buildConfig(mf, 85, configBudget())
	if err != nil {
		return err
	}

	fmt.Fprintf(out, "case=good\n")
	fmt.Fprintf(out, "roundtrip_rate=%.0f%%\n", rt*100)
	fmt.Fprintf(out, "keyframe_hit_rate=%.0f%%\n", report.KeyframeHitRate()*100)
	fmt.Fprintf(out, "boundary_match_rate=%.0f%%\n", report.BoundaryMatchRate()*100)
	fmt.Fprintf(out, "end_boundary_mismatches=%d\n", report.EndMismatches)
	fmt.Fprintf(out, "segments=%d keyframes=%d/%d\n", report.Segments, report.KeyframeMatches, report.KeyframeTotal)
	fmt.Fprintf(out, "stream_records=%d rtp=%d rtcp=%d duplicates=%d gaps=%d\n",
		an.Records, an.RTP, an.RTCP, an.Duplicate, an.Gaps)
	for _, tt := range an.Timeline.Tracks {
		fmt.Fprintf(out, "track=%s packets=%d duration_ns=%d gaps=%d\n",
			tt.Name, len(tt.Packets), tt.Duration, len(tt.Gaps))
	}
	fmt.Fprintf(out, "config estimated_bps=%d rules=%d unsatisfied=%d\n",
		profile.EstimatedBPS, len(profile.Rules), len(profile.Unsatisfied))
	for _, r := range profile.Rules {
		fmt.Fprintf(out, "rule=%s trigger=%q action=%q\n", r.ID, r.Trigger, r.Action)
	}
	fmt.Fprintf(out, "fragments:\n")
	frags := batchFragments(spans)
	sum, err := runBatchOnIndex(filepath.Join(dir, "index.db"), frags, 0)
	if err != nil {
		return err
	}
	for _, sp := range spans {
		fmt.Fprintf(out, "fragment=%d bytes=%d sha256=%s\n", sp.Index, sp.End-sp.Start, sp.SHA256)
	}
	fmt.Fprintf(out, "index_digest=%s\n", sum.Digest)
	for _, p := range rtProblems {
		fmt.Fprintf(out, "roundtrip_problem=%s\n", p)
	}
	fmt.Fprintf(out, "media:\n%s", summarizeMedia(seg))

	// Any error-severity finding is a business difference.
	if hasErrorFindings(report.Findings) || hasErrorFindings(an.Findings) || hasErrorFindings(profile.Unsatisfied) {
		return core.NewError(core.CodeIntegrityMismatch, core.PhaseCLI,
			"good case produced error findings")
	}
	if rt < 1 {
		return core.NewError(core.CodeIntegrityMismatch, core.PhaseCLI,
			"round-trip rate %.2f%% is below 100%%", rt*100)
	}
	if report.KeyframeHitRate() < 1 {
		return core.NewError(core.CodeKeyframeMissing, core.PhaseCLI,
			"keyframe hit rate %.2f%% is below 100%%", report.KeyframeHitRate()*100)
	}
	return nil
}

// demoDamaged generates a damaged stream, analyzes it and reports duplicate
// count, gap count, the first corrupt offset and the error code, exiting 2
// when the input is truncated.
func demoDamaged(dir string, out io.Writer, window int) error {
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return core.Wrap(core.CodeIO, core.PhaseCLI, err, "create output directory %q", dir)
	}
	damaged := fixture.DefaultDamaged()
	streamPath, err := fixture.WriteDamagedStream(dir)
	if err != nil {
		return core.Wrap(core.CodeIO, core.PhaseCLI, err, "write damaged fixture")
	}
	// Also write the clean case as a reference so the same directory can be
	// compared fragment by fragment.
	if _, _, err := fixture.WriteMedia(dir, fixture.DefaultMedia()); err != nil {
		return core.Wrap(core.CodeIO, core.PhaseCLI, err, "write media fixtures")
	}

	an, err := analyzeStream(streamPath, demoRoles(damaged.Spec), window)
	if err != nil {
		return err
	}
	fmt.Fprintf(out, "case=damaged\n")
	fmt.Fprintf(out, "stream_records=%d rtp=%d rtcp=%d\n", an.Records, an.RTP, an.RTCP)
	fmt.Fprintf(out, "duplicate_packets=%d\n", an.Duplicate)
	fmt.Fprintf(out, "late_packets=%d\n", an.Late)
	fmt.Fprintf(out, "gap_runs=%d gap_packets=%d\n", an.Gaps, an.GapPackets)
	if an.ReadErr != nil {
		fmt.Fprintf(out, "first_corrupt_offset=%d\n", an.FirstCorrupt)
		fmt.Fprintf(out, "error_code=%s\n", core.CodeOf(an.ReadErr))
	}
	for _, f := range an.Findings {
		fmt.Fprintf(out, "finding=%s\n", f)
	}
	// The damaged stream must show the injected damage.
	if an.Duplicate == 0 || an.Gaps == 0 || an.Late == 0 {
		return core.NewError(core.CodeIntegrityMismatch, core.PhaseCLI,
			"damaged stream did not exhibit expected damage (dup=%d gaps=%d late=%d)",
			an.Duplicate, an.Gaps, an.Late)
	}
	if an.ReadErr != nil {
		// Malformed input is a parameter-class failure: exit 2.
		return an.ReadErr
	}
	return nil
}

// demoResume runs the batch with an interruption, then reports the state so a
// second `resume` invocation can complete it.
func demoResume(dir string, out io.Writer, interruptAfter int) error {
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return core.Wrap(core.CodeIO, core.PhaseCLI, err, "create output directory %q", dir)
	}
	mediaPath, _, err := fixture.WriteMedia(dir, fixture.DefaultMedia())
	if err != nil {
		return core.Wrap(core.CodeIO, core.PhaseCLI, err, "write media fixtures")
	}
	media, err := readLocal(mediaPath, "media")
	if err != nil {
		return err
	}
	seg, err := fmp4.Parse(media)
	if err != nil {
		return err
	}
	spans := fragmentSpans(media, seg)
	indexPath := filepath.Join(dir, "index.db")
	sum, err := runBatchOnIndex(indexPath, batchFragments(spans), interruptAfter)
	if err != nil {
		return err
	}
	fmt.Fprintf(out, "case=resume\n")
	fmt.Fprintf(out, "interrupt_after=%d\n", interruptAfter)
	fmt.Fprintf(out, "index=%s\n", indexPath)
	fmt.Fprintf(out, "committed=%d resumed=%d recomputed=%d interrupted=%v\n",
		len(sum.Outcomes), sum.Resumed, sum.Recomputed, sum.Interrupted)
	fmt.Fprintf(out, "final_digest=%s\n", sum.Digest)
	fmt.Fprintf(out, "next: regress resume --index %s\n", indexPath)
	return nil
}

// runResume completes or reports the state of an existing checkpoint index.
func runResume(args []string, out, errOut io.Writer) error {
	fs := flag.NewFlagSet("resume", flag.ContinueOnError)
	indexPath := fs.String("index", "", "checkpoint index file")
	if err := parseFlags(fs, args); err != nil {
		return err
	}
	if *indexPath == "" {
		return core.NewError(core.CodeParamInvalid, core.PhaseCLI, "--index is required")
	}
	dir := filepath.Dir(*indexPath)
	mediaPath := filepath.Join(dir, "media.m4s")
	media, err := readLocal(mediaPath, "media")
	if err != nil {
		return err
	}
	seg, err := fmp4.Parse(media)
	if err != nil {
		return err
	}
	spans := fragmentSpans(media, seg)
	frags := batchFragments(spans)

	index, rebuilt, quarantine, err := batch.RecoverIndex(*indexPath)
	if err != nil {
		return err
	}
	sum, err := batch.Run(index, frags, computeFragment, batch.Options{})
	if err != nil {
		return err
	}
	fmt.Fprintf(out, "case=resume\n")
	fmt.Fprintf(out, "index=%s\n", *indexPath)
	if rebuilt {
		fmt.Fprintf(out, "index_rebuilt=true quarantine=%s\n", quarantine)
	}
	fmt.Fprintf(out, "resumed_fragments=%d\n", sum.Resumed)
	fmt.Fprintf(out, "recomputed_fragments=%d\n", sum.Recomputed)
	fmt.Fprintf(out, "final_digest=%s\n", sum.Digest)
	// The per-fragment hash reported here is the fragment's own SHA-256,
	// the same value the good case prints, so a resumed run can be compared
	// fragment by fragment.
	for _, o := range sum.Outcomes {
		fmt.Fprintf(out, "fragment=%d sha256=%s result_hash=%s resumed=%v recomputed=%v\n",
			o.Fragment, o.SourceHash, o.OutputHash, o.Resumed, o.Recomputed)
	}
	return nil
}

// runBatchOnIndex opens (or rebuilds) the index and runs the batch.
func runBatchOnIndex(path string, frags []batch.Fragment, interruptAfter int) (batch.Summary, error) {
	index, _, _, err := batch.RecoverIndex(path)
	if err != nil {
		return batch.Summary{}, err
	}
	return batch.Run(index, frags, computeFragment, batch.Options{InterruptAfter: interruptAfter})
}

// computeFragment is the deterministic per-fragment regression result: the
// fragment's SHA-256, so equal inputs always yield equal outputs.
func computeFragment(f batch.Fragment) ([]byte, error) {
	return []byte(batchHash(f)), nil
}

func batchHash(f batch.Fragment) string { return hashHex(f.Data) }

// hasErrorFindings reports whether any finding is error severity.
func hasErrorFindings(fs []core.Finding) bool {
	for _, f := range fs {
		if f.Severity == core.SeverityError {
			return true
		}
	}
	return false
}
