package pipeline

import (
	"testing"

	"mediapipeline/internal/fixture"
	"mediapipeline/internal/model"
)

func runThree(t *testing.T) *RunResult {
	t.Helper()
	res, err := Run(Config{
		Seed:      7,
		Scenarios: []fixture.Scenario{fixture.Normal, fixture.Damaged, fixture.Recovery},
		Gate:      DefaultGate(),
		Budget:    DefaultBudget(),
	})
	if err != nil {
		t.Fatalf("run error: %v", err)
	}
	return res
}

func find(res *RunResult, name string) *ScenarioResult {
	for _, r := range res.Results {
		if r.Scenario == name {
			return r
		}
	}
	return nil
}

func TestNormalMeetsQualityGate(t *testing.T) {
	res := runThree(t)
	nr := find(res, "normal")
	if nr == nil || !nr.OK {
		t.Fatalf("normal scenario must pass: %+v", nr)
	}
	r := nr.Report
	if r.AVSyncMS > 1 {
		t.Fatalf("normal av_sync_ms=%f > 1", r.AVSyncMS)
	}
	if r.LossRecovery != 1 {
		t.Fatalf("normal recovery=%f, want 1", r.LossRecovery)
	}
	if r.BoundaryMS > 1 {
		t.Fatalf("normal boundary=%f > 1", r.BoundaryMS)
	}
	if r.P95LatencyMS >= 2000 {
		t.Fatalf("normal p95=%f >= 2000", r.P95LatencyMS)
	}
	if r.ErrorCode != model.CodeOK {
		t.Fatalf("normal error code=%s, want OK", r.ErrorCode)
	}
	if r.ConfigReason == "" {
		t.Fatal("normal run must explain its config decision")
	}
}

func TestRecoveryScenarioFullyRecovered(t *testing.T) {
	res := runThree(t)
	rr := find(res, "recovery")
	if rr == nil || !rr.OK {
		t.Fatalf("recovery scenario must pass: %+v", rr)
	}
	r := rr.Report
	if r.LossRecovery != 1 {
		t.Fatalf("recovery rate=%f, want 1.0", r.LossRecovery)
	}
	if r.BoundaryMS > 1 {
		t.Fatalf("recovery boundary=%f > 1", r.BoundaryMS)
	}
	if r.P95LatencyMS >= 2000 {
		t.Fatalf("recovery p95=%f >= 2000", r.P95LatencyMS)
	}
}

func TestDamagedReportsStableErrors(t *testing.T) {
	res := runThree(t)
	dr := find(res, "damaged")
	if dr == nil || dr.OK {
		t.Fatalf("damaged scenario must fail: %+v", dr)
	}
	codes := map[string]bool{}
	var withOffset bool
	for _, e := range dr.Report.TrackErrors {
		codes[e.Code] = true
		if e.Offset >= 0 {
			withOffset = true
		}
	}
	wantAny := []string{model.CodeCropIllegal, model.CodeColorConflict,
		model.CodeMXFTruncatedKLV, model.CodeRTPLossUnrecovered}
	hit := false
	for _, c := range wantAny {
		if codes[c] {
			hit = true
		}
	}
	if !hit {
		t.Fatalf("damaged run must report a stable code, got %v", codes)
	}
	if !withOffset {
		t.Fatal("damaged errors must retain offsets")
	}
	if dr.Report.ErrorCode == model.CodeOK {
		t.Fatal("damaged report error_code must not be OK")
	}
	if len(dr.FailedLayers) == 0 {
		t.Fatal("damaged run must name failed layers for isolated rerun")
	}
}

func TestDigestStableAcrossRuns(t *testing.T) {
	a := runThree(t)
	b := runThree(t)
	if a.Digest == "" || a.Digest != b.Digest {
		t.Fatalf("same seed must yield identical digest: %q vs %q", a.Digest, b.Digest)
	}
	for i := range a.Results {
		if a.Results[i].Report.Digest != b.Results[i].Report.Digest {
			t.Fatal("per-scenario digest must be stable")
		}
	}
}

func TestDigestVariesBySeed(t *testing.T) {
	a, _ := Run(Config{Seed: 7, Scenarios: []fixture.Scenario{fixture.Recovery},
		Gate: DefaultGate(), Budget: DefaultBudget()})
	b, _ := Run(Config{Seed: 9, Scenarios: []fixture.Scenario{fixture.Recovery},
		Gate: DefaultGate(), Budget: DefaultBudget()})
	if a.Digest == b.Digest {
		t.Fatal("different seeds should not collide on the run digest")
	}
}

func TestFailedLayerRerun(t *testing.T) {
	res := runThree(t)
	dr := find(res, "damaged")
	name := dr.FailedLayers[0]
	rerun := dr.RerunLayer(name)
	if rerun == nil {
		t.Fatal("rerun must return a layer result")
	}
	if rerun.OK {
		t.Fatalf("rerun of a damaged layer %s should still fail", name)
	}
}

func TestOverallFlag(t *testing.T) {
	res := runThree(t)
	if res.AllOK {
		t.Fatal("a run containing the damaged scenario must not be all-ok")
	}
}
