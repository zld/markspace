package budget

import (
	"testing"

	"media-check/internal/fault"
)

func TestQualityOutranksBudget(t *testing.T) {
	p := &Policy{
		Quality: []Gate{{Name: "psnr", Value: 30, Limit: 35, HigherIsBetter: true}},
		SpentMS: 9999, BudgetMS: 10, // budget also exhausted
	}
	d := p.Evaluate()
	if !d.Stop || d.Violated != "psnr" {
		t.Fatalf("decision=%+v", d)
	}
	err := p.Enforce()
	fe, _ := fault.From(err)
	if fe == nil || fe.Code != fault.CodeQualityThreshold {
		t.Fatalf("err=%v", err)
	}
}

func TestBudgetStopsWithoutLoweringQuality(t *testing.T) {
	p := &Policy{
		Quality: []Gate{{Name: "psnr", Value: 40, Limit: 35, HigherIsBetter: true}},
		SpentMS: 11, BudgetMS: 10,
	}
	err := p.Enforce()
	fe, _ := fault.From(err)
	if fe == nil || fe.Code != fault.CodeBudgetExceeded {
		t.Fatalf("err=%v", err)
	}
	// Gates themselves were not mutated.
	if p.Quality[0].Limit != 35 {
		t.Fatal("quality gate changed")
	}
}

func TestOptimiseOnlyWhenQualityAndBudgetOk(t *testing.T) {
	p := &Policy{
		Quality: []Gate{{Name: "psnr", Value: 40, Limit: 35, HigherIsBetter: true}},
		SpentMS: 5, BudgetMS: 10,
		Bytes: 200, TargetBytes: 100,
	}
	d := p.Evaluate()
	if d.Stop || !d.Optimise {
		t.Fatalf("decision=%+v", d)
	}
}

func TestOptimiseSuppressedByQuality(t *testing.T) {
	p := &Policy{
		Quality: []Gate{{Name: "psnr", Value: 1, Limit: 35, HigherIsBetter: true}},
		SpentMS: 5, BudgetMS: 10,
		Bytes: 200, TargetBytes: 100,
	}
	d := p.Evaluate()
	if !d.Stop || d.Optimise {
		t.Fatalf("decision=%+v", d)
	}
}

func TestAllClear(t *testing.T) {
	p := &Policy{Quality: []Gate{{Name: "psnr", Value: 40, Limit: 35, HigherIsBetter: true}},
		SpentMS: 5, BudgetMS: 10, Bytes: 50, TargetBytes: 100}
	if err := p.Enforce(); err != nil {
		t.Fatal(err)
	}
	if d := p.Evaluate(); d.Stop || d.Optimise {
		t.Fatalf("decision=%+v", d)
	}
}
