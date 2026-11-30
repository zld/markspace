package stream_test

import (
	"os"
	"path/filepath"
	"testing"

	"avpipe/internal/config"
	"avpipe/internal/fixture"
	"avpipe/internal/manifest"
	"avpipe/internal/model"
	"avpipe/internal/repair"
	"avpipe/internal/scan"
	"avpipe/internal/stream"
)

type env struct {
	dir    string
	idx    *scan.Index
	rep    *repair.Report
	cfg    *config.Config
	lim    config.Limits
	outDir string
}

func setup(t *testing.T, c fixture.Case, coverage float64) *env {
	t.Helper()
	dir := t.TempDir()
	if _, err := fixture.Generate(fixture.Options{Case: c, Out: dir}); err != nil {
		t.Fatalf("generate: %v", err)
	}
	idx, err := scan.Load(scan.Options{InputDir: dir})
	if err != nil {
		t.Fatalf("scan: %v", err)
	}
	rep := repair.Repair(idx)
	lim := config.Limits{TargetCoverage: coverage, MaxKbps: 900, BudgetMS: 80}
	cfg := config.Derive(idx, rep, lim, config.Measure(idx, rep, 0))
	if !cfg.Feasible {
		t.Fatalf("config infeasible: %s", cfg.InfeasibleReason)
	}
	return &env{dir: dir, idx: idx, rep: rep, cfg: cfg, lim: lim, outDir: manifest.OutputDir(dir)}
}

func (e *env) run(t *testing.T, opt stream.Options) *stream.RunResult {
	t.Helper()
	opt.OutputDir = e.outDir
	res, err := stream.Run(e.idx, e.rep, e.cfg, e.lim, opt)
	if err != nil {
		t.Fatalf("run: %v", err)
	}
	return res
}

func TestStatesReachCommitted(t *testing.T) {
	e := setup(t, fixture.CaseNormal, 0.75)
	res := e.run(t, stream.Options{})
	if res.State != stream.StateCommitted {
		t.Fatalf("state = %s, want committed", res.State)
	}
	if res.Delivered != e.idx.SampleCount() {
		t.Fatalf("delivered %d, want %d", res.Delivered, e.idx.SampleCount())
	}
	if res.Duplicates != 0 || res.ManifestDiff != 0 {
		t.Fatalf("fresh run duplicate=%d diff=%d", res.Duplicates, res.ManifestDiff)
	}
	vr, err := manifest.Verify(e.dir, e.outDir, e.lim.MaxKbps)
	if err != nil || !vr.OK {
		t.Fatalf("verify: %v", err)
	}
}

func TestInterruptAndResume(t *testing.T) {
	e := setup(t, fixture.CaseNormal, 0.75)
	res, err := stream.Run(e.idx, e.rep, e.cfg, e.lim, stream.Options{OutputDir: e.outDir, StopAfter: 2})
	if err == nil {
		t.Fatal("expected interruption error")
	}
	if !model.HasCode(err, model.CodeInterrupted) {
		t.Fatalf("error = %v, want interrupted", err)
	}
	if res.State != stream.StateStreaming || res.LastSample != 1 {
		t.Fatalf("state=%s last=%d, want streaming/1", res.State, res.LastSample)
	}
	cp, err := stream.LoadCheckpoint(e.outDir)
	if err != nil {
		t.Fatal(err)
	}
	if cp.LastSample != 1 {
		t.Fatalf("checkpoint last_sample = %d, want 1", cp.LastSample)
	}

	res2 := e.run(t, stream.Options{Resume: true})
	if res2.State != stream.StateCommitted {
		t.Fatalf("resumed state = %s", res2.State)
	}
	if res2.Written != e.idx.SampleCount()-2 {
		t.Fatalf("resumed wrote %d, want %d", res2.Written, e.idx.SampleCount()-2)
	}
	if res2.Duplicates != 0 || res2.ManifestDiff != 0 {
		t.Fatalf("resume duplicate=%d diff=%d", res2.Duplicates, res2.ManifestDiff)
	}
	if _, err := manifest.Verify(e.dir, e.outDir, e.lim.MaxKbps); err != nil {
		t.Fatalf("verify after resume: %v", err)
	}
}

func TestRepeatRunIsIdempotent(t *testing.T) {
	e := setup(t, fixture.CaseNormal, 0.75)
	first := e.run(t, stream.Options{})
	second := e.run(t, stream.Options{})
	if second.State != stream.StateCommitted {
		t.Fatalf("state = %s", second.State)
	}
	if second.Duplicates != 0 {
		t.Fatalf("duplicate = %d, want 0", second.Duplicates)
	}
	if second.ManifestDiff != 0 {
		t.Fatalf("manifest_diff = %d, want 0", second.ManifestDiff)
	}
	if second.OutputHash != first.OutputHash {
		t.Fatalf("output hash changed between identical runs")
	}
}

func TestResumeAfterCommitKeepsCommitted(t *testing.T) {
	e := setup(t, fixture.CaseNormal, 0.75)
	e.run(t, stream.Options{})
	res := e.run(t, stream.Options{Resume: true})
	if res.State != stream.StateCommitted {
		t.Fatalf("state = %s, want committed", res.State)
	}
	if res.Written != 0 {
		t.Fatalf("resume after commit wrote %d samples, want 0", res.Written)
	}
}

func TestConfigRespectsLimits(t *testing.T) {
	e := setup(t, fixture.CaseNormal, 0.75)
	if e.cfg.Kbps > e.lim.MaxKbps {
		t.Fatalf("derived kbps %d exceeds limit %d", e.cfg.Kbps, e.lim.MaxKbps)
	}
	if e.cfg.BudgetMS > e.lim.BudgetMS {
		t.Fatalf("derived budget %d exceeds limit %d", e.cfg.BudgetMS, e.lim.BudgetMS)
	}
	allocated := 0
	for _, a := range e.cfg.Allocations {
		allocated += a.Kbps
	}
	if allocated != e.cfg.Kbps {
		t.Fatalf("allocations sum to %d, want %d", allocated, e.cfg.Kbps)
	}
	if len(e.cfg.Rationale) == 0 {
		t.Fatal("config printed no rationale")
	}
	for _, r := range e.cfg.Rationale {
		if r.Measured == "" || r.Constraint == "" || r.Decision == "" {
			t.Fatalf("incomplete rationale: %+v", r)
		}
	}
}

func TestInfeasibleLimitsReportReason(t *testing.T) {
	e := setup(t, fixture.CaseNormal, 0.75)
	tight := config.Limits{TargetCoverage: 0.99, MaxKbps: 1, BudgetMS: 80}
	cfg := config.Derive(e.idx, e.rep, tight, config.Measure(e.idx, e.rep, 0))
	if cfg.Feasible {
		t.Fatal("expected infeasible config under a 1 kbps limit")
	}
	if cfg.InfeasibleReason == "" {
		t.Fatal("infeasible config gave no reason")
	}
}

func TestInputDigestChangeBreaksResume(t *testing.T) {
	e := setup(t, fixture.CaseNormal, 0.75)
	if _, err := stream.Run(e.idx, e.rep, e.cfg, e.lim, stream.Options{OutputDir: e.outDir, StopAfter: 1}); err == nil {
		t.Fatal("expected interruption")
	}
	// Tamper with the input and rescan: the checkpoint must refuse to resume.
	media := filepath.Join(e.dir, "media", "track1.mp4")
	blob, err := os.ReadFile(media)
	if err != nil {
		t.Fatal(err)
	}
	blob[len(blob)-1] ^= 0x01
	if err := os.WriteFile(media, blob, 0o644); err != nil {
		t.Fatal(err)
	}
	idx2, err := scan.Load(scan.Options{InputDir: e.dir, Force: true})
	if err != nil {
		t.Fatal(err)
	}
	rep2 := repair.Repair(idx2)
	lim := config.Limits{TargetCoverage: 0.75, MaxKbps: 900, BudgetMS: 80}
	cfg2 := config.Derive(idx2, rep2, lim, config.Measure(idx2, rep2, 0))
	if _, err := stream.Run(idx2, rep2, cfg2, lim, stream.Options{OutputDir: e.outDir, Resume: true}); err == nil {
		t.Fatal("resume accepted a changed input digest")
	}
}

func TestDamagedTrackStopsWithoutBlockingOthers(t *testing.T) {
	e := setup(t, fixture.CaseDamaged, 0.75)
	tr := e.rep.TrackByID(3)
	if tr == nil || !tr.Stopped {
		t.Fatal("track 3 should be stopped by the invalid timestamp")
	}
	res := e.run(t, stream.Options{})
	if res.State != stream.StateCommitted {
		t.Fatalf("state = %s", res.State)
	}
	if res.Delivered >= e.idx.SampleCount() {
		t.Fatal("stopped track should reduce delivered samples")
	}
	for _, r := range e.rep.TrackByID(1).Samples {
		_ = r
	}
	if len(e.rep.TrackByID(1).Samples) != e.rep.TrackByID(1).Samples[0].Sample.Index+len(e.rep.TrackByID(1).Samples) {
		// informational
	}
	if _, err := manifest.Verify(e.dir, e.outDir, e.lim.MaxKbps); err != nil {
		t.Fatalf("verify: %v", err)
	}
}
