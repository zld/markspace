package budget

import (
	"testing"

	"mediapipeline/internal/model"
)

func goodQuality() Quality {
	return Quality{AVSyncMS: 0.5, BoundaryMS: 0.5, LossRecovery: 1, P95LatencyMS: 500}
}

func defaultGate() Gate {
	return Gate{MaxAVSyncMS: 1, MaxBoundaryMS: 1, MinRecoveryRate: 1, MaxP95LatencyMS: 2000}
}

func defaultBudget() Budget {
	return Budget{MaxProcessingNS: 1_000_000_000, MaxDeliveryBytes: 5_000_000}
}

func TestDecidePicksQualityWithinBudget(t *testing.T) {
	cands := []Candidate{
		{Name: "high", BitrateKbps: 4000, Quality: goodQuality(), ProcessingNS: 8e8, DeliveryBytes: 4_000_000},
		{Name: "low", BitrateKbps: 1000, Quality: Quality{AVSyncMS: 0.9, BoundaryMS: 0.9, LossRecovery: 1, P95LatencyMS: 900},
			ProcessingNS: 2e8, DeliveryBytes: 1_000_000},
	}
	d := Decide(defaultGate(), defaultBudget(), cands)
	if d.Err != nil || d.Selected == nil || d.Selected.Name != "high" {
		t.Fatalf("quality must win: %+v err=%v", d.Selected, d.Err)
	}
	if d.Reason == "" {
		t.Fatal("decision must carry an explainable config_reason")
	}
}

func TestQualityGateFailsFirst(t *testing.T) {
	cands := []Candidate{
		{Name: "cheap", Quality: Quality{AVSyncMS: 5, LossRecovery: 0.5}, ProcessingNS: 1, DeliveryBytes: 1},
	}
	d := Decide(defaultGate(), defaultBudget(), cands)
	if d.Selected != nil || d.Err == nil || d.Err.Code != model.CodeQualityGateFailed {
		t.Fatalf("want gate failure, got %+v", d)
	}
}

func TestProcessingBudgetSecond(t *testing.T) {
	q := goodQuality()
	cands := []Candidate{
		{Name: "over", Quality: q, ProcessingNS: 2_000_000_000, DeliveryBytes: 1000},
		{Name: "ok", Quality: q, ProcessingNS: 1000, DeliveryBytes: 2000},
	}
	d := Decide(defaultGate(), defaultBudget(), cands)
	if d.Err != nil || d.Selected.Name != "ok" {
		t.Fatalf("processing budget should select ok: %+v %v", d.Selected, d.Err)
	}

	onlyOver := cands[:1]
	d = Decide(defaultGate(), defaultBudget(), onlyOver)
	if d.Err == nil || d.Err.Code != model.CodeBudgetExceeded {
		t.Fatalf("want processing budget error, got %v", d.Err)
	}
}

func TestDeliveryBudgetThird(t *testing.T) {
	q := goodQuality()
	cands := []Candidate{
		{Name: "big", Quality: q, ProcessingNS: 100, DeliveryBytes: 9_000_000},
	}
	d := Decide(defaultGate(), defaultBudget(), cands)
	if d.Err == nil || d.Err.Code != model.CodeBudgetExceeded {
		t.Fatalf("want delivery budget error, got %v", d.Err)
	}
}

func TestTieBreaksTowardSmallerDelivery(t *testing.T) {
	q := goodQuality()
	cands := []Candidate{
		{Name: "b", Quality: q, ProcessingNS: 10, DeliveryBytes: 200},
		{Name: "a", Quality: q, ProcessingNS: 10, DeliveryBytes: 100},
	}
	d := Decide(defaultGate(), defaultBudget(), cands)
	if d.Err != nil || d.Selected.Name != "a" {
		t.Fatalf("equal quality should prefer smaller delivery: %+v", d.Selected)
	}
}

func TestNoCandidates(t *testing.T) {
	d := Decide(defaultGate(), defaultBudget(), nil)
	if d.Err == nil || d.Err.Code != model.CodeQualityGateFailed {
		t.Fatalf("want gate failure for empty input, got %v", d.Err)
	}
}
