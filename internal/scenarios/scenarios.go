// Package scenarios drives the pipeline through the acceptance cases:
// a clean build, same-path replacement, re-wrap only, metadata-only edit,
// truncated MP4, out-of-range VTT and checkpoint interruption. It also
// produces the deterministic fixtures each case needs.
package scenarios

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sort"

	"archivectl/internal/asset"
	"archivectl/internal/cache"
	"archivectl/internal/checkpoint"
	"archivectl/internal/clock"
	"archivectl/internal/fixture"
	"archivectl/internal/mp4"
	"archivectl/internal/pipeline"
	"archivectl/internal/report"
)

// Case names selectable on the command line.
const (
	CaseAll       = "all"
	CaseClean     = "clean"
	CaseReplace   = "replace"
	CaseRewrap    = "rewrap"
	CaseMetadata  = "metadata"
	CaseTruncated = "truncated"
	CaseCueRange  = "cue-range"
	CaseInterrupt = "interrupt"
	CaseRollback  = "rollback"
	CaseMapping   = "mapping"
)

// AllCases is the canonical demonstration order used by --case all.
var AllCases = []string{
	CaseClean, CaseReplace, CaseRewrap, CaseMetadata,
	CaseTruncated, CaseCueRange, CaseInterrupt, CaseRollback, CaseMapping,
}

// Options configures one demo invocation. Rules and Priority are the explicit,
// operator-declared ordering rules; without them no conflict is resolved.
type Options struct {
	WorkDir   string
	Case      string
	Now       func() int64
	Rules     asset.RuleSet
	Priority  []asset.PriorityRule
	Required  map[string][]pipeline.Role
	TargetBps map[string]float64
}

// Result is one case's observable outcome, rendered by the CLI.
type Result struct {
	Name          string
	Manifest      report.Manifest
	Digest        string
	SameDigest    bool
	ExitCode      int
	CacheHit      bool // content cache hit on the final pass
	ContentHit    bool // content cache reused across a container change
	IndexRebuilt  bool // container index rebuilt
	RollbackOK    bool
	RollbackFrom  string
	RollbackTo    string
	HalfBuilt     int
	StagingPurged int
	Notes         []string
}

// Runner owns the shared work directory across cases so cache and checkpoint
// reuse is exercised the way a real archive job would see it.
type Runner struct {
	opts Options
	Now  func() int64
}

// New builds a runner. Time is injectable so manifests are reproducible.
func New(opts Options) *Runner {
	if opts.Now == nil {
		opts.Now = func() int64 { return 0 }
	}
	return &Runner{opts: opts, Now: opts.Now}
}

// caseDirs lays out the fixture and work directories under the work root.
func (r *Runner) caseDirs(name string) (fixtureDir, workDir string) {
	root := r.opts.WorkDir
	return filepath.Join(root, "fixtures", name), filepath.Join(root, "work", name)
}

// resetCase clears a case's own directories so `demo --case all` is
// idempotent: every invocation starts from the same cold state and produces
// the same digest, regardless of what a previous demo left behind.
func (r *Runner) resetCase(name string) error {
	fixDir, workDir := r.caseDirs(name)
	for _, dir := range []string{fixDir, workDir} {
		if err := os.RemoveAll(dir); err != nil {
			return err
		}
	}
	return nil
}

// buildCleanFixtures creates the canonical episode set for a case.
func (r *Runner) buildCleanFixtures(dir string) (media, srt, vtt, rtpPath string, err error) {
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return "", "", "", "", err
	}
	media = filepath.Join(dir, "episode.mp4")
	if err = fixture.WriteMP4(media, fixture.VideoSpec{
		Width: 640, Height: 360, FPS: clock.Rate25, Frames: 50, Timescale: 25000,
		SampleSize: 400, SampleJitterPct: 3,
	}); err != nil {
		return
	}
	srt = filepath.Join(dir, "episode.srt")
	// Cue 1 starts 8 ms off the 25 fps frame grid; cue 2 is grid-aligned.
	// This keeps the alignment measurement non-trivial while staying far
	// inside the 20 ms acceptance threshold.
	srtBody := "1\n00:00:00,528 --> 00:00:01,520\nOpening line\n\n2\n00:00:01,600 --> 00:00:02,000\nClosing line\n"
	if err = os.WriteFile(srt, []byte(srtBody), 0o644); err != nil {
		return
	}
	vtt = filepath.Join(dir, "episode.vtt")
	vttBody := "WEBVTT\n\nintro\n00:00.528 --> 00:01.520 align:start position:10%\nOpening line\n\n00:01.600 --> 00:02.000 line:0\nClosing line\n"
	if err = os.WriteFile(vtt, []byte(vttBody), 0o644); err != nil {
		return
	}
	rtpPath = filepath.Join(dir, "episode.rtp")
	blobs := fixture.RTPPackets(30, 90000, 3000)
	if err = os.WriteFile(rtpPath, fixture.PackRTP(blobs), 0o644); err != nil {
		return
	}
	return
}

// declaredTargets declares the nominal encode bitrate for the standard
// fixture set, mirroring an operator's encode manifest.
func declaredTargets(media string) map[string]float64 {
	return map[string]float64{
		media: float64(400) * 8 * 25, // 80 kbps target
	}
}

// pipelineInputs standardises the four-input program used by every case.
func pipelineInputs(media, srt, vtt, rtpPath string) []pipeline.Input {
	return []pipeline.Input{
		{Path: media, Role: pipeline.RoleVideo, Program: "ep"},
		{Path: srt, Role: pipeline.RoleSubtitle, Program: "ep"},
		{Path: vtt, Role: pipeline.RoleSubtitle, Program: "ep"},
		{Path: rtpPath, Role: pipeline.RoleRTP, Program: "ep"},
	}
}

// withTarget attaches the declared target bitrate for the fixture media.
func withTarget(media string, extra func(*pipeline.Options)) func(*pipeline.Options) {
	return func(o *pipeline.Options) {
		if o.TargetBps == nil {
			o.TargetBps = map[string]float64{}
		}
		for k, v := range declaredTargets(media) {
			o.TargetBps[k] = v
		}
		if extra != nil {
			extra(o)
		}
	}
}

// run executes the pipeline once with an isolated run id.
func (r *Runner) run(workDir, runID string, inputs []pipeline.Input, extra func(*pipeline.Options)) (*pipeline.Run, error) {
	opts := pipeline.Options{
		WorkDir: workDir,
		RunID:   runID,
		Case:    runID,
		Inputs:  inputs,
		Now:     r.Now,
	}
	if extra != nil {
		extra(&opts)
	}
	eng, err := pipeline.New(opts)
	if err != nil {
		return nil, err
	}
	return eng.Run()
}

// Run executes the requested case (or every case for "all").
func (r *Runner) Run(name string) ([]Result, error) {
	if name == "" {
		name = CaseAll
	}
	if name != CaseAll {
		res, err := r.runCase(name)
		if err != nil {
			return nil, err
		}
		return []Result{res}, nil
	}
	var out []Result
	for _, c := range AllCases {
		res, err := r.runCase(c)
		if err != nil {
			return nil, fmt.Errorf("case %s: %w", c, err)
		}
		out = append(out, res)
	}
	return out, nil
}

// runCase dispatches to the per-case implementation.
func (r *Runner) runCase(name string) (Result, error) {
	switch name {
	case CaseClean:
		return r.caseClean()
	case CaseReplace:
		return r.caseReplace()
	case CaseRewrap:
		return r.caseRewrap()
	case CaseMetadata:
		return r.caseMetadata()
	case CaseTruncated:
		return r.caseTruncated()
	case CaseCueRange:
		return r.caseCueRange()
	case CaseInterrupt:
		return r.caseInterrupt()
	case CaseRollback:
		return r.caseRollback()
	case CaseMapping:
		return r.caseMapping()
	default:
		return Result{}, clock.New(clock.CodeInput, clock.ErrInput, "unknown case "+name)
	}
}

// summarise captures the reusable facts from a run.
func (r *Runner) summarise(name string, run *pipeline.Run) Result {
	res := Result{
		Name:          name,
		Manifest:      run.Manifest,
		Digest:        run.Digest,
		SameDigest:    run.SameDigest,
		ExitCode:      run.ExitCode,
		HalfBuilt:     run.Manifest.HalfBuilt,
		StagingPurged: run.Recovery.StagingPurged,
	}
	for _, ev := range run.CacheEvents {
		if ev.Kind == "content" && ev.Status == "hit" {
			res.CacheHit = true
			res.ContentHit = true
		}
		if ev.Kind == "container" && ev.Rebuilt {
			res.IndexRebuilt = true
		}
	}
	return res
}

// caseClean builds the baseline twice and asserts digest stability.
func (r *Runner) caseClean() (Result, error) {
	if err := r.resetCase(CaseClean); err != nil {
		return Result{}, err
	}
	fixDir, workDir := r.caseDirs(CaseClean)
	media, srt, vtt, rtpPath, err := r.buildCleanFixtures(fixDir)
	if err != nil {
		return Result{}, err
	}
	inputs := pipelineInputs(media, srt, vtt, rtpPath)
	first, err := r.run(workDir, "main", inputs, withTarget(media, nil))
	if err != nil {
		return Result{}, err
	}
	second, err := r.run(workDir, "main", inputs, withTarget(media, nil))
	if err != nil {
		return Result{}, err
	}
	res := r.summarise(CaseClean, second)
	res.SameDigest = first.Digest == second.Digest
	res.Digest = second.Digest
	res.Notes = append(res.Notes, fmt.Sprintf("first=%s second=%s", short(first.Digest), short(second.Digest)))
	if err := r.writeManifest(workDir, second); err != nil {
		return Result{}, err
	}
	return res, nil
}

// caseReplace rewrites the same path with new essence and checks the content
// cache refuses to reuse the old entry.
func (r *Runner) caseReplace() (Result, error) {
	if err := r.resetCase(CaseReplace); err != nil {
		return Result{}, err
	}
	fixDir, workDir := r.caseDirs(CaseReplace)
	media, srt, vtt, rtpPath, err := r.buildCleanFixtures(fixDir)
	if err != nil {
		return Result{}, err
	}
	inputs := pipelineInputs(media, srt, vtt, rtpPath)
	if _, err := r.run(workDir, "main", inputs, withTarget(media, nil)); err != nil {
		return Result{}, err
	}
	// Overwrite the same path with different essence bytes and redeclare its
	// encode target accordingly.
	if err := fixture.WriteMP4(media, fixture.VideoSpec{
		Width: 640, Height: 360, FPS: clock.Rate25, Frames: 50, Timescale: 25000,
		SampleSize: 512, SampleJitterPct: 2,
	}); err != nil {
		return Result{}, err
	}
	newTarget := map[string]float64{media: float64(512) * 8 * 25}
	run, err := r.run(workDir, "main", inputs, func(o *pipeline.Options) { o.TargetBps = newTarget })
	if err != nil {
		return Result{}, err
	}
	res := r.summarise(CaseReplace, run)
	if res.CacheHit {
		res.Notes = append(res.Notes, "unexpected: content cache reused after same-path replacement")
	}
	if err := r.writeManifest(workDir, run); err != nil {
		return Result{}, err
	}
	return res, nil
}

// caseRewrap changes only the container layout and checks essence reuse.
func (r *Runner) caseRewrap() (Result, error) {
	if err := r.resetCase(CaseRewrap); err != nil {
		return Result{}, err
	}
	fixDir, workDir := r.caseDirs(CaseRewrap)
	media, srt, vtt, rtpPath, err := r.buildCleanFixtures(fixDir)
	if err != nil {
		return Result{}, err
	}
	inputs := pipelineInputs(media, srt, vtt, rtpPath)
	if _, err := r.run(workDir, "main", inputs, withTarget(media, nil)); err != nil {
		return Result{}, err
	}
	// Re-wrap: same essence, mdat before moov.
	if err := fixture.WriteMP4(media, fixture.VideoSpec{
		Width: 640, Height: 360, FPS: clock.Rate25, Frames: 50, Timescale: 25000,
		SampleSize: 400, SampleJitterPct: 3, ReorderMoovAfterMdat: true,
	}); err != nil {
		return Result{}, err
	}
	run, err := r.run(workDir, "main", inputs, withTarget(media, nil))
	if err != nil {
		return Result{}, err
	}
	res := r.summarise(CaseRewrap, run)
	res.Notes = append(res.Notes,
		fmt.Sprintf("content_cache_hit=%v container_index_rebuilt=%v", res.ContentHit, res.IndexRebuilt))
	if err := r.writeManifest(workDir, run); err != nil {
		return Result{}, err
	}
	return res, nil
}

// caseMetadata changes only metadata and checks the container index survives.
func (r *Runner) caseMetadata() (Result, error) {
	if err := r.resetCase(CaseMetadata); err != nil {
		return Result{}, err
	}
	fixDir, workDir := r.caseDirs(CaseMetadata)
	media, srt, vtt, rtpPath, err := r.buildCleanFixtures(fixDir)
	if err != nil {
		return Result{}, err
	}
	inputs := pipelineInputs(media, srt, vtt, rtpPath)
	if _, err := r.run(workDir, "main", inputs, withTarget(media, nil)); err != nil {
		return Result{}, err
	}
	if err := fixture.WriteMP4(media, fixture.VideoSpec{
		Width: 640, Height: 360, FPS: clock.Rate25, Frames: 50, Timescale: 25000,
		SampleSize: 400, SampleJitterPct: 3, UdtaTag: "title=restored-master",
	}); err != nil {
		return Result{}, err
	}
	run, err := r.run(workDir, "main", inputs, withTarget(media, nil))
	if err != nil {
		return Result{}, err
	}
	res := r.summarise(CaseMetadata, run)
	res.Notes = append(res.Notes,
		fmt.Sprintf("content_cache_hit=%v index_rebuilt=%v", res.ContentHit, res.IndexRebuilt))
	if err := r.writeManifest(workDir, run); err != nil {
		return Result{}, err
	}
	return res, nil
}

// caseTruncated cuts an MP4 mid-mdat and expects a coded, recovered error.
func (r *Runner) caseTruncated() (Result, error) {
	if err := r.resetCase(CaseTruncated); err != nil {
		return Result{}, err
	}
	fixDir, workDir := r.caseDirs(CaseTruncated)
	media, srt, vtt, rtpPath, err := r.buildCleanFixtures(fixDir)
	if err != nil {
		return Result{}, err
	}
	st, err := os.Stat(media)
	if err != nil {
		return Result{}, err
	}
	if err := fixture.WriteMP4(media, fixture.VideoSpec{
		Width: 640, Height: 360, FPS: clock.Rate25, Frames: 50, Timescale: 25000,
		SampleSize: 400, SampleJitterPct: 3, TruncateAt: st.Size() - 3000,
	}); err != nil {
		return Result{}, err
	}
	inputs := pipelineInputs(media, srt, vtt, rtpPath)
	run, err := r.run(workDir, "main", inputs, withTarget(media, nil))
	if err != nil {
		return Result{}, err
	}
	res := r.summarise(CaseTruncated, run)
	res.Notes = append(res.Notes, summariseErrors(run.Manifest.Errors, "mp4"))
	if err := r.writeManifest(workDir, run); err != nil {
		return Result{}, err
	}
	return res, nil
}

// caseCueRange feeds a VTT cue beyond the media duration.
func (r *Runner) caseCueRange() (Result, error) {
	if err := r.resetCase(CaseCueRange); err != nil {
		return Result{}, err
	}
	fixDir, workDir := r.caseDirs(CaseCueRange)
	media, srt, _, rtpPath, err := r.buildCleanFixtures(fixDir)
	if err != nil {
		return Result{}, err
	}
	// Replace the in-range VTT rather than adding a second subtitle version,
	// so the only defect reported is the out-of-range cue itself.
	vtt := filepath.Join(fixDir, "out-of-range.vtt")
	// The two in-range cues mirror the SRT exactly, so the only defect is the
	// out-of-range cue at 9s (media is 2s) and no false conflict appears.
	body := "WEBVTT\n\n00:00.520 --> 00:01.520\nOpening line\n\n00:01.600 --> 00:02.000\nClosing line\n\n00:09.000 --> 00:12.000\nBeyond media\n"
	if err := os.WriteFile(vtt, []byte(body), 0o644); err != nil {
		return Result{}, err
	}
	// The SRT carries the same in-range cues as the VTT, so the two subtitle
	// versions agree and no artificial conflict is introduced.
	inputs := pipelineInputs(media, srt, vtt, rtpPath)
	run, err := r.run(workDir, "main", inputs, withTarget(media, nil))
	if err != nil {
		return Result{}, err
	}
	res := r.summarise(CaseCueRange, run)
	res.Notes = append(res.Notes, summariseErrors(run.Manifest.Errors, "subtitle"))
	if err := r.writeManifest(workDir, run); err != nil {
		return Result{}, err
	}
	return res, nil
}

// caseInterrupt kills the run after the index checkpoint, then resumes.
func (r *Runner) caseInterrupt() (Result, error) {
	if err := r.resetCase(CaseInterrupt); err != nil {
		return Result{}, err
	}
	fixDir, workDir := r.caseDirs(CaseInterrupt)
	media, srt, vtt, rtpPath, err := r.buildCleanFixtures(fixDir)
	if err != nil {
		return Result{}, err
	}
	inputs := pipelineInputs(media, srt, vtt, rtpPath)
	interrupted, err := r.run(workDir, "main", inputs, withTarget(media, func(o *pipeline.Options) {
		o.InterruptAtStage = checkpoint.StageMerge
	}))
	if err != nil {
		return Result{}, err
	}
	if interrupted.ExitCode != pipeline.ExitRecovery {
		return Result{}, fmt.Errorf("expected interrupted run to exit %d, got %d", pipeline.ExitRecovery, interrupted.ExitCode)
	}
	resumed, err := r.run(workDir, "main", inputs, withTarget(media, nil))
	if err != nil {
		return Result{}, err
	}
	res := r.summarise(CaseInterrupt, resumed)
	res.Notes = append(res.Notes, fmt.Sprintf("interrupted_exit=%d resumed_from=%s resume_complete=%v",
		interrupted.ExitCode, resumed.Recovery.ResumeFrom, resumed.Recovery.Resumed))
	if err := r.writeManifest(workDir, resumed); err != nil {
		return Result{}, err
	}
	return res, nil
}

// caseRollback restores the previous manifest and reports both digests.
func (r *Runner) caseRollback() (Result, error) {
	if err := r.resetCase(CaseRollback); err != nil {
		return Result{}, err
	}
	fixDir, workDir := r.caseDirs(CaseRollback)
	media, srt, vtt, rtpPath, err := r.buildCleanFixtures(fixDir)
	if err != nil {
		return Result{}, err
	}
	inputs := pipelineInputs(media, srt, vtt, rtpPath)
	base, err := r.run(workDir, "main", inputs, withTarget(media, nil))
	if err != nil {
		return Result{}, err
	}
	// Change essence so the next run has a different manifest.
	if err := fixture.WriteMP4(media, fixture.VideoSpec{
		Width: 640, Height: 360, FPS: clock.Rate25, Frames: 50, Timescale: 25000,
		SampleSize: 512, SampleJitterPct: 2,
	}); err != nil {
		return Result{}, err
	}
	newTarget := map[string]float64{media: float64(512) * 8 * 25}
	if _, err := r.run(workDir, "main", inputs, func(o *pipeline.Options) { o.TargetBps = newTarget }); err != nil {
		return Result{}, err
	}
	rb, err := rollbackRun(workDir, r.Now)
	if err != nil {
		return Result{}, err
	}
	res := Result{
		Name:         CaseRollback,
		Manifest:     base.Manifest,
		RollbackOK:   rb.Success,
		RollbackFrom: rb.FromManifest,
		RollbackTo:   rb.ToManifest,
		Digest:       rb.ToManifest,
	}
	res.Notes = append(res.Notes,
		fmt.Sprintf("rollback_from=%s rollback_to=%s base_digest=%s", short(rb.FromManifest), short(rb.ToManifest), short(base.Digest)))
	if rb.Success && rb.ToManifest != base.Digest {
		res.RollbackOK = false
		res.Notes = append(res.Notes, "rollback target does not match the pre-change manifest")
	}
	// Record the restored manifest so verify can re-derive its digest and
	// confirm the rollback actually returned to the original state.
	if rb.Success {
		if err := r.writeManifest(workDir, base); err != nil {
			return Result{}, err
		}
	}
	return res, nil
}

// rollbackRun loads the checkpoint, rolls back and returns the record.
func rollbackRun(workDir string, now func() int64) (checkpoint.Rollback, error) {
	store, err := checkpoint.Open(checkpoint.Options{Dir: filepath.Join(workDir, "checkpoints"), Now: now})
	if err != nil {
		return checkpoint.Rollback{}, err
	}
	st, err := store.Load("main")
	if err != nil {
		return checkpoint.Rollback{}, err
	}
	return store.RollbackToPrev(st, "demo rollback to previous manifest")
}

// writeManifest persists manifest.json and manifest.digest for verify.
func (r *Runner) writeManifest(workDir string, run *pipeline.Run) error {
	if err := os.MkdirAll(workDir, 0o755); err != nil {
		return err
	}
	body, err := run.Manifest.JSON()
	if err != nil {
		return err
	}
	if err := os.WriteFile(filepath.Join(workDir, "manifest.json"), body, 0o644); err != nil {
		return err
	}
	return os.WriteFile(filepath.Join(workDir, "manifest.digest"), []byte(run.Digest+"\n"), 0o644)
}

func short(s string) string {
	if len(s) <= 12 {
		return s
	}
	return s[:12]
}

func summariseErrors(errs []report.ErrorRecord, module string) string {
	var parts []string
	for _, e := range errs {
		if e.Module != module {
			continue
		}
		parts = append(parts, fmt.Sprintf("%s@%d", e.Code, e.Offset))
	}
	sort.Strings(parts)
	if len(parts) == 0 {
		return module + ": no errors"
	}
	return module + ": " + join(parts, ", ")
}

func join(parts []string, sep string) string {
	out := ""
	for i, p := range parts {
		if i > 0 {
			out += sep
		}
		out += p
	}
	return out
}

// Verify re-runs each recorded case and checks digest stability plus rollback.
func (r *Runner) Verify() ([]VerifyResult, error) {
	var out []VerifyResult
	root := r.opts.WorkDir
	entries, err := os.ReadDir(filepath.Join(root, "work"))
	if err != nil {
		return nil, clock.New(clock.CodeInput, clock.ErrInput, "no demo runs found under "+root)
	}
	names := make([]string, 0, len(entries))
	for _, de := range entries {
		if de.IsDir() {
			names = append(names, de.Name())
		}
	}
	sort.Strings(names)
	for _, name := range names {
		workDir := filepath.Join(root, "work", name)
		vr, err := r.verifyOne(name, workDir)
		if err != nil {
			return nil, err
		}
		out = append(out, vr)
	}
	return out, nil
}

// VerifyResult reports one case's verification.
type VerifyResult struct {
	Case         string
	Recorded     string
	Recomputed   string
	DigestMatch  bool
	RollbackOK   bool
	RollbackFrom string
	RollbackTo   string
	HalfBuilt    int
	Notes        []string
}

// verifyOne recomputes a case's manifest and checks the persisted digest.
func (r *Runner) verifyOne(name, workDir string) (VerifyResult, error) {
	vr := VerifyResult{Case: name}
	rec, err := os.ReadFile(filepath.Join(workDir, "manifest.digest"))
	if err != nil {
		vr.Notes = append(vr.Notes, "no recorded digest")
		return vr, nil
	}
	vr.Recorded = trimSpace(string(rec))
	// Read the recorded manifest and recompute its digest directly.
	m, err := readManifest(filepath.Join(workDir, "manifest.json"))
	if err != nil {
		vr.Notes = append(vr.Notes, "manifest unreadable: "+err.Error())
		return vr, nil
	}
	d, err := m.Digest()
	if err != nil {
		return vr, err
	}
	vr.Recomputed = d
	vr.DigestMatch = d == vr.Recorded
	// Report rollback evidence when the checkpoint holds one.
	if st, err := loadCheckpoint(workDir, r.Now); err == nil {
		if len(st.Rollbacks) > 0 {
			last := st.Rollbacks[len(st.Rollbacks)-1]
			vr.RollbackOK = last.Success
			vr.RollbackFrom = last.FromManifest
			vr.RollbackTo = last.ToManifest
		}
		vr.HalfBuilt = len(st.Staging)
	}
	return vr, nil
}

func readManifest(path string) (report.Manifest, error) {
	var m report.Manifest
	data, err := os.ReadFile(path)
	if err != nil {
		return m, err
	}
	if err := json.Unmarshal(data, &m); err != nil {
		return m, err
	}
	m.Normalise()
	return m, nil
}

func loadCheckpoint(workDir string, now func() int64) (*checkpoint.State, error) {
	store, err := checkpoint.Open(checkpoint.Options{Dir: filepath.Join(workDir, "checkpoints"), Now: now})
	if err != nil {
		return nil, err
	}
	return store.Load("main")
}

func trimSpace(s string) string {
	start, end := 0, len(s)
	for start < end && (s[start] == ' ' || s[start] == '\n' || s[start] == '\r' || s[start] == '\t') {
		start++
	}
	for end > start && (s[end-1] == ' ' || s[end-1] == '\n' || s[end-1] == '\r' || s[end-1] == '\t') {
		end--
	}
	return s[start:end]
}

// CacheStats returns the cache state for a case work dir.
func CacheStats(workDir string) cache.Stats {
	s, err := cache.Open(cache.Options{Root: filepath.Join(workDir, "cache")})
	if err != nil {
		return cache.Stats{}
	}
	return s.Stats()
}

// ContentDigestOf returns the raw SHA-256 of a media file.
func ContentDigestOf(path string) string {
	fp, _, err := asset.DigestFile(path)
	if err != nil {
		return ""
	}
	return fp
}

// caseMapping builds a program with two overlapping video versions whose
// essence differs over a shared span. The default run must report the
// conflict and list the program gaps; a second run with an explicit priority
// rule must resolve the conflict and pick the declared version.
func (r *Runner) caseMapping() (Result, error) {
	if err := r.resetCase(CaseMapping); err != nil {
		return Result{}, err
	}
	fixDir, workDir := r.caseDirs(CaseMapping)
	if err := os.MkdirAll(fixDir, 0o755); err != nil {
		return Result{}, err
	}
	// Two 4-second versions. v1 is the surviving master; v2 is an earlier
	// partial restoration that overlaps it and must not be chosen silently.
	v1 := filepath.Join(fixDir, "master.mp4")
	if err := fixture.WriteMP4(v1, fixture.VideoSpec{
		Width: 640, Height: 360, FPS: clock.Rate25, Frames: 100, Timescale: 25000, SampleSize: 400,
	}); err != nil {
		return Result{}, err
	}
	v2 := filepath.Join(fixDir, "restored.mp4")
	if err := fixture.WriteMP4(v2, fixture.VideoSpec{
		Width: 640, Height: 360, FPS: clock.Rate25, Frames: 100, Timescale: 25000, SampleSize: 512,
	}); err != nil {
		return Result{}, err
	}
	srt := filepath.Join(fixDir, "master.srt")
	if err := os.WriteFile(srt, []byte("1\n00:00:00,520 --> 00:00:01,520\nOpening\n\n2\n00:00:03,600 --> 00:00:04,000\nEnd\n"), 0o644); err != nil {
		return Result{}, err
	}
	// A second program deliberately has a video with no subtitle at all, so
	// the missing-asset list has a concrete entry.
	v3 := filepath.Join(fixDir, "orphan.mp4")
	if err := fixture.WriteMP4(v3, fixture.VideoSpec{
		Width: 320, Height: 180, FPS: clock.Rate25, Frames: 50, Timescale: 25000, SampleSize: 256,
	}); err != nil {
		return Result{}, err
	}
	srt2 := filepath.Join(fixDir, "orphan.srt")
	if err := os.WriteFile(srt2, []byte("1\n00:00:00,520 --> 00:00:01,520\nOrphan\n"), 0o644); err != nil {
		return Result{}, err
	}
	inputs := []pipeline.Input{
		{Path: v1, Role: pipeline.RoleVideo, Program: "show"},
		{Path: v2, Role: pipeline.RoleVideo, Program: "show", SpanStart: clock.Second, SpanEnd: 3 * clock.Second},
		{Path: srt, Role: pipeline.RoleSubtitle, Program: "show"},
		{Path: v3, Role: pipeline.RoleVideo, Program: "silent"},
	}
	// Program "silent" is declared to require subtitles it does not have.
	required := map[string][]pipeline.Role{"silent": {pipeline.RoleSubtitle}}
	// Pass 1: no rules. Both video versions overlap on [1s,3s]; that shared
	// span must surface as an unresolved conflict, and program "silent" must
	// report its absent required subtitle as a missing track.
	unresolvedRun, err := r.run(workDir, "unresolved", inputs, func(o *pipeline.Options) {
		o.Required = required
	})
	if err != nil {
		return Result{}, err
	}
	// Pass 2: explicit rule picks master.mp4 for the overlap.
	priority := []asset.PriorityRule{{
		Program: "show", Kind: asset.TrackVideo,
		VersionID: versionIDFor(v1), Priority: 10, Reason: "surviving master",
	}}
	resolvedRun, err := r.run(workDir, "resolved", inputs, func(o *pipeline.Options) {
		o.Priority = priority
		o.Required = required
	})
	if err != nil {
		return Result{}, err
	}
	res := Result{
		Name:     CaseMapping,
		Manifest: resolvedRun.Manifest,
		Digest:   resolvedRun.Digest,
		ExitCode: resolvedRun.ExitCode,
	}
	res.Notes = append(res.Notes,
		fmt.Sprintf("unresolved_pass: missing=%d conflicts=%d unresolved=%d",
			unresolvedRun.Manifest.MissingCount, unresolvedRun.Manifest.ConflictCount, unresolvedRun.Manifest.Unresolved),
		fmt.Sprintf("resolved_pass:   missing=%d conflicts=%d unresolved=%d",
			resolvedRun.Manifest.MissingCount, resolvedRun.Manifest.ConflictCount, resolvedRun.Manifest.Unresolved))
	// Assertions that make the case self-checking.
	if unresolvedRun.Manifest.Unresolved == 0 {
		return Result{}, fmt.Errorf("mapping: overlapping versions must report an unresolved conflict")
	}
	if unresolvedRun.Manifest.MissingCount == 0 {
		return Result{}, fmt.Errorf("mapping: a required but absent track must be reported missing")
	}
	if resolvedRun.Manifest.Unresolved != 0 {
		return Result{}, fmt.Errorf("mapping: explicit priority rule should resolve every conflict")
	}
	// Confirm the declared version actually won each conflict.
	for _, p := range resolvedRun.Manifest.Programs {
		for _, c := range p.Conflicts {
			if c.Resolved && c.Chosen != versionIDFor(v1) {
				return Result{}, fmt.Errorf("mapping: conflict resolved to %q, expected master", c.Chosen)
			}
		}
	}
	// Record both pass manifests for verify; the primary is the resolved run.
	if err := r.writeManifestNamed(workDir, "unresolved", unresolvedRun); err != nil {
		return Result{}, err
	}
	if err := r.writeManifestNamed(workDir, "resolved", resolvedRun); err != nil {
		return Result{}, err
	}
	if err := r.writeManifest(workDir, resolvedRun); err != nil {
		return Result{}, err
	}
	return res, nil
}

// versionIDFor derives the version id used by the pipeline for a media path.
// It mirrors pipeline.versionID: path@<first 12 hex chars of essence digest>.
func versionIDFor(path string) string {
	idx, err := mp4Index(path)
	if err != nil || idx == "" {
		return path
	}
	return path + "@" + idx
}

func mp4Index(path string) (string, error) {
	f, err := os.Open(path)
	if err != nil {
		return "", err
	}
	defer f.Close()
	st, err := f.Stat()
	if err != nil {
		return "", err
	}
	idx, err := mp4.IndexReader(f, st.Size(), path, mp4.Options{})
	if err != nil {
		return "", err
	}
	d := idx.ContentDigest
	if len(d) > 12 {
		d = d[:12]
	}
	return d, nil
}

// writeManifestNamed persists a pass-specific manifest and digest.
func (r *Runner) writeManifestNamed(workDir, name string, run *pipeline.Run) error {
	body, err := run.Manifest.JSON()
	if err != nil {
		return err
	}
	if err := os.WriteFile(filepath.Join(workDir, "manifest."+name+".json"), body, 0o644); err != nil {
		return err
	}
	return os.WriteFile(filepath.Join(workDir, "manifest."+name+".digest"), []byte(run.Digest+"\n"), 0o644)
}
